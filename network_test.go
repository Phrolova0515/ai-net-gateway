package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tailscale.com/net/netns"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"
)

func testNetwork(t *testing.T, managed bool) (context.Context, *testcontrol.Server, func(string, string) *link) {
	t.Helper()
	netns.SetEnabled(false)
	t.Cleanup(func() { netns.SetEnabled(true) })
	t.Setenv("TS_AUTHKEY", "")
	t.Setenv("TS_AUTH_KEY", "")
	t.Setenv("TS_NO_LOGS_NO_SUPPORT", "true")
	// The test control server does not track active sessions by default.
	control := &testcontrol.Server{AllOnline: true, DERPMap: integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"), MagicDNSDomain: "test.invalid", Logf: logger.Discard}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.Start()
	t.Cleanup(control.HTTPTestServer.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	t.Cleanup(cancel)
	newNode := func(role, dir string) *link {
		t.Helper()
		p := profile{Role: role, Name: "ainet-" + role}
		if managed {
			p.Control = control.HTTPTestServer.URL
		}
		// Both policies use the local test control server for transport.
		transport := p
		transport.Control = control.HTTPTestServer.URL
		m, err := startNetwork(dir, transport)
		if err != nil {
			t.Fatal(err)
		}
		node, err := newLink(p, m, filepath.Join(dir, "paired.json"), "")
		if err != nil {
			m.close()
			t.Fatal(err)
		}
		if _, err := m.server.Up(ctx); err != nil {
			node.close()
			t.Fatal(err)
		}
		return node
	}
	return ctx, control, newNode
}
func TestTwoNodes(t *testing.T) {
	ctx, _, newNode := testNetwork(t, false)
	manager := newNode("manager", t.TempDir())
	defer manager.close()
	boardDir := t.TempDir()
	board := newNode("device", boardDir)
	defer func() {
		if board != nil {
			board.close()
		}
	}()
	for _, l := range []*link{board, manager} {
		for {
			info, ds, err := l.mesh.info(ctx)
			if err == nil && len(ds) == 1 && ds[0].Online {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("peer discovery timeout", info.Stage, ds, err)
			case <-time.After(80 * time.Millisecond):
			}
		}
	}
	code, err := manager.issue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := board.pair(ctx, code); err != nil {
		t.Fatal(err)
	}
	manager.mu.Lock()
	consumed := manager.invite == ""
	manager.mu.Unlock()
	if !consumed {
		t.Fatal("code not consumed")
	}
	// A power cycle must preserve both the node identity and the pairing.
	peerID := firstID(board)
	board.close()
	board = nil
	board = newNode("device", boardDir)
	if peerID == "" || firstID(board) != peerID {
		t.Fatal("device lost its paired manager on restart")
	}
	deviceApp := application{node: board, active: board.profile}
	limit := time.Now().Add(6 * time.Second)
	for {
		state, err := deviceApp.setup(ctx, edit{Action: "status"})
		if err != nil {
			t.Fatal(err)
		}
		if q := state.ManagerQuality; q != nil {
			if q.RTT == nil || q.Route == "unknown" {
				t.Fatalf("missing device-side measurement: %+v", q)
			}
			break
		}
		if time.Now().After(limit) {
			t.Fatal("missing manager probe")
		}
		time.Sleep(30 * time.Millisecond)
	}
	if _, err := deviceApp.setup(ctx, edit{Action: "check-ssh"}); err == nil {
		t.Fatal("SSH check allowed when disabled")
	}
	g := newGateway()
	g.discover = manager.discover
	g.execute = manager.execute
	if err := g.refresh(ctx); err != nil || len(g.devices) != 1 {
		t.Fatal(g.devices, err)
	}
	d := g.devices[0]
	probeCtx, stop := context.WithTimeout(ctx, 5*time.Second)
	q := networkProbe(manager.mesh.(*tailnet).local)(probeCtx, d)
	stop()
	if q.RTT == nil || *q.RTT < 0 || (q.Route != "direct" && q.Route != "derp" && q.Route != "peer-relay") {
		t.Fatalf("unexpected network sample %+v", q)
	}
	t.Logf("%s %.2f ms", q.Route, *q.RTT)
	if err := g.mode(d.ID, "grant", "local"); err != nil {
		t.Fatal(err, d)
	}
	for _, key := range []string{"system", "uptime", "disk"} {
		if j, err := g.run(ctx, d.ID, key, "Agent"); err != nil || j.Status != "done" || j.Output == "" || strings.ContainsRune(j.Output, '\uFFFD') {
			t.Fatal(err, j)
		}
	}
	if _, err := manager.call(ctx, d, peerMessage{Check: "other"}); err == nil {
		t.Fatal("unexpected check")
	}
	if err := board.forget(firstID(board)); err != nil {
		t.Fatal(err)
	}
	if state, err := deviceApp.setup(ctx, edit{Action: "status"}); err != nil || state.ManagerQuality != nil {
		t.Fatal("stale manager sample", state, err)
	}
	if _, err := manager.call(ctx, d, peerMessage{Check: "system"}); err == nil {
		t.Fatal("device revocation ignored")
	}
	if err := board.pair(ctx, code); err == nil {
		t.Fatal("pairing code reused")
	}
}
func firstID(l *link) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id := range l.paired {
		return id
	}
	return ""
}

func TestLocalUI(t *testing.T) {
	a := &application{dir: t.TempDir(), addr: host, owner: "private", wakeKey: "wake", wake: make(chan struct{}, 1)}
	send := func(path, key, body string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "http://"+host+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+key)
		a.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	send("/wake", "wake", "", 204)
	select {
	case <-a.wake:
	default:
		t.Fatal("window not notified")
	}
	send("/setup", "wake", `{"action":"choose","role":"demo"}`, 401)
	send("/setup", "private", `{"action":"choose","role":"demo"}`, 409)
	send("/setup", "private", `{"action":"choose","role":"external"}`, 200)
	if a.gateway == nil {
		t.Fatal("manager console not started")
	}
	a.gateway.discover = fixtureDevices
	a.gateway.probe = nil
	send("/api", "private", `{"action":"refresh"}`, 200)
	send("/setup", "private", `{"action":"choose","role":"device","name":"test","control":"http://invalid"}`, 409)
	send("/setup", "private", `{"action":"choose","role":""}`, 200)
	send("/api", "private", `{"action":"refresh"}`, 409)
}

func TestPickAddrPrefersIPv4(t *testing.T) {
	got := pickAddr([]netip.Addr{
		netip.MustParseAddr("fd7a:115c:a1e0::1"),
		netip.MustParseAddr("127.0.0.1"),
		netip.MustParseAddr("100.64.0.9"),
	})
	if got != "100.64.0.9" {
		t.Fatalf("want 100.64.0.9, got %q", got)
	}
	v6Only := pickAddr([]netip.Addr{netip.MustParseAddr("fd7a:115c:a1e0::2")})
	if v6Only != "fd7a:115c:a1e0::2" {
		t.Fatalf("want IPv6 fallback, got %q", v6Only)
	}
}

type stubMesh struct {
	mesh
	peer Device
}

type pairingMesh struct {
	mesh
	manager Device
	address string
}

func (m pairingMesh) info(context.Context) (networkInfo, []Device, error) {
	return networkInfo{Stage: "Running"}, []Device{m.manager}, nil
}
func (m pairingMesh) dial(ctx context.Context, _ Device, _ string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", m.address)
}
func (m pairingMesh) close() {}

func TestModeChangeWaitsForPairing(t *testing.T) {
	dir := t.TempDir()
	manager := Device{ID: "manager", IP: "100.64.0.11", Online: true}
	board := Device{ID: "board", IP: "100.64.0.12", Online: true}
	code := "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	server := &link{profile: profile{Role: "manager"}, mesh: stubMesh{peer: board}, paired: map[string]Device{}, invite: code, expires: time.Now().Add(time.Minute), path: filepath.Join(dir, "manager.json")}
	saved, reply := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := httptest.NewRecorder()
		server.peerRequest(buf, r)
		close(saved)
		select {
		case <-reply:
		case <-ctx.Done():
			return
		}
		w.WriteHeader(buf.Code)
		w.Write(buf.Body.Bytes())
	}))
	defer s.Close()
	life, stop := context.WithCancel(t.Context())
	defer stop()
	dev := &link{profile: profile{Role: "device"}, path: filepath.Join(dir, "device.json"), mesh: pairingMesh{manager: manager, address: s.Listener.Addr().String()}, ctx: life, cancel: stop, paired: map[string]Device{}, httpServer: &http.Server{}}
	a := application{dir: dir, node: dev, active: dev.profile}
	done := make(chan error, 1)
	go func() { _, err := a.setup(ctx, edit{Action: "pair", Code: manager.IP + "/" + code}); done <- err }()
	select {
	case <-saved:
	case <-ctx.Done():
		t.Fatal("manager did not receive pairing request")
	}
	switched := make(chan error, 1)
	go func() { switched <- a.selectMode(profile{}) }()
	select {
	case err := <-switched:
		close(reply)
		<-done
		t.Fatalf("mode changed before device saved its pairing: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(reply)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-switched; err != nil {
		t.Fatal(err)
	}
	for path, peer := range map[string]Device{server.path: board, dev.path: manager} {
		var persisted map[string]Device
		if err := loadJSON(path, &persisted); err != nil || persisted[peer.ID] != peer {
			t.Fatalf("missing pairing in %s: %v", path, err)
		}
	}
}

func TestRetiredLinkCannotPersist(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	d := Device{ID: "old", IP: "100.64.0.4"}
	l := &link{ctx: ctx, path: filepath.Join(t.TempDir(), "pairings.json"), paired: map[string]Device{d.ID: d}}
	cancel()
	if l.allowed(t.Context(), d) || l.forget(d.ID) == nil {
		t.Fatal("retired link still active")
	}
	if _, err := os.Stat(l.path); !os.IsNotExist(err) {
		t.Fatal("stale pairing persisted", err)
	}
}

type busyMesh struct {
	mesh
	address string
}

func (m busyMesh) dial(ctx context.Context, _ Device, _ string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", m.address)
}
func TestBusyDeviceMessage(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }))
	defer s.Close()
	l := link{mesh: busyMesh{address: s.Listener.Addr().String()}}
	if _, err := l.call(t.Context(), Device{}, peerMessage{Check: "system"}); err == nil || !strings.Contains(err.Error(), "设备正忙") {
		t.Fatal(err)
	}
}

func (s stubMesh) identify(context.Context, string) (Device, error) { return s.peer, nil }

func TestInviteInvalidatedAfterFailures(t *testing.T) {
	l := &link{
		profile: profile{Role: "manager"},
		mesh:    stubMesh{peer: Device{ID: "peer-1", IP: "100.64.0.2", Online: true}},
		paired:  map[string]Device{},
		invite:  "ABCDEFGHIJKLMNOPQRSTUVWXYZ",
		expires: time.Now().Add(time.Minute),
	}
	for range maxInviteFailures {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "http://ainet.internal/", strings.NewReader(`{"code":"WRONG"}`))
		r.RemoteAddr = "100.64.0.2:12345"
		l.peerRequest(w, r)
		if w.Code != 403 {
			t.Fatalf("want 403, got %d", w.Code)
		}
	}
	if l.invite != "" {
		t.Fatal("invite code should be cleared after repeated failures")
	}
}

func TestHeadscaleManagers(t *testing.T) {
	ctx, control, newNode := testNetwork(t, true)
	board := newNode("device", t.TempDir())
	defer board.close()
	first := newNode("manager", t.TempDir())
	defer first.close()
	second := newNode("manager", t.TempDir())
	defer second.close()
	tag := func(node *link, tags ...string) {
		t.Helper()
		status, err := node.mesh.(*tailnet).local.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		peer := control.Node(status.Self.PublicKey)
		peer.Tags = tags
		control.UpdateNode(peer)
	}
	wait := func(node *link, count int, auth bool) []Device {
		t.Helper()
		for {
			n, peers, err := node.list(ctx)
			if err == nil && n.Managed && n.ManagerAuthorized == auth && len(peers) == count && (count == 0 || peers[0].Online) {
				return peers
			}
			select {
			case <-ctx.Done():
				t.Fatal("discovery timeout", n, peers, err)
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	wait(board, 0, false)
	wait(first, 0, false)
	if _, err := first.issue(ctx); err == nil || board.pair(ctx, "") == nil {
		t.Fatal("manual pairing allowed")
	}
	tag(first, managerTag)
	tag(second, managerTag)
	managers := wait(board, 2, false)
	target := wait(first, 1, true)[0]
	if target.IP != wait(second, 1, true)[0].IP {
		t.Fatal("different device lists")
	}
	for _, manager := range []*link{first, second} {
		if _, err := manager.call(ctx, target, peerMessage{Check: "system"}); err != nil {
			t.Fatal(err)
		}
	}
	tag(first, "tag:other")
	active := wait(board, 1, false)[0]
	wait(first, 0, false)
	retired := managers[0]
	if retired.ID == active.ID {
		retired = managers[1]
	}
	if board.allowed(ctx, retired) || !board.allowed(ctx, active) || first.allowed(ctx, target) {
		t.Fatal("tag removal ignored")
	}
	if _, err := first.call(ctx, target, peerMessage{Check: "system"}); err == nil {
		t.Fatal("untagged manager accepted")
	}
	if _, err := second.call(ctx, target, peerMessage{Check: "system"}); err != nil {
		t.Fatal(err)
	}
}
