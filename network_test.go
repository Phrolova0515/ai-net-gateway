package main

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tailscale.com/net/netns"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"
)

func TestTwoNodes(t *testing.T) {
	netns.SetEnabled(false)
	defer netns.SetEnabled(true)
	t.Setenv("TS_AUTHKEY", "")
	t.Setenv("TS_AUTH_KEY", "")
	t.Setenv("TS_NO_LOGS_NO_SUPPORT", "true")
	// The test control server does not track active sessions by default.
	control := &testcontrol.Server{AllOnline: true, DERPMap: integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"), MagicDNSDomain: "test.invalid", Logf: logger.Discard}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.Start()
	defer control.HTTPTestServer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	newNode := func(role string) *link {
		t.Helper()
		p := profile{Role: role, Name: "ainet-" + role, Control: control.HTTPTestServer.URL}
		dir := t.TempDir()
		m, err := startNetwork(dir, p)
		if err != nil {
			t.Fatal(err)
		}
		node, err := newLink(p, m, filepath.Join(dir, "paired.json"))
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
	manager := newNode("manager")
	defer manager.close()
	board := newNode("device")
	defer board.close()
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
	g := newGateway(false)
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
	send("/setup", "private", `{"action":"choose","role":"demo"}`, 200)
	send("/api", "private", `{"action":"refresh"}`, 200)
	send("/setup", "private", `{"action":"choose","role":"device","name":"test","control":"http://invalid"}`, 409)
	send("/setup", "private", `{"action":"choose","role":""}`, 200)
	send("/api", "private", `{"action":"refresh"}`, 409)
}
