package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDesktopPermissionsAndOptions(t *testing.T) {
	g := newGateway()
	d := Device{ID: "win", OS: "windows", Online: true}
	g.devices = []Device{d}
	g.desktopLink = &link{ctx: t.Context()}
	g.autoAgent = true
	h := handler(g, "localhost", "owner", "agent", nil)
	for _, action := range []string{"desktop-pair", "desktop-start", "desktop-stop"} {
		req := httptest.NewRequest("POST", "http://localhost/api", strings.NewReader(`{"action":"`+action+`","device":"win"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer agent")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s accessible to agent: %d", action, w.Code)
		}
	}
	if err := g.startDesktop(t.Context(), "win", "desktop-pair", streamOptions{}); err == nil || !strings.Contains(err.Error(), "授权") {
		t.Fatal(err)
	}
	o := streamOptions{Height: 1440, Bitrate: 35, Codec: "HEVC"}
	args, err := o.args("desktop-start", displaySize{})
	if err != nil || !slices.Equal(args, strings.Fields("stream 127.0.0.1 Desktop --1440 --fps 60 --bitrate 35000 --video-codec HEVC --absolute-mouse --packet-size 1152 --yuv444")) {
		t.Fatal(args, err)
	}
	o.Codec = "--help"
	if _, err := o.args("desktop-start", displaySize{}); err == nil {
		t.Fatal("arbitrary option accepted")
	}
}

// Mock only the two endpoints. The control stream, TCP channels, and UDP
// multiplexer traverse two real tsnet nodes and the test control plane.
func desktopFixture(t *testing.T, reverse bool) (context.Context, *link, *link, Device) {
	t.Helper()
	ctx, _, node := testNetwork(t, false)
	m := node("manager", t.TempDir())
	t.Cleanup(m.close)
	b := node("device", t.TempDir())
	t.Cleanup(b.close)
	for _, l := range []*link{m, b} {
		for {
			_, peers, err := l.mesh.info(ctx)
			if err == nil && len(peers) == 1 && peers[0].Online {
				l.mu.Lock()
				l.paired[peers[0].ID] = peers[0]
				l.mu.Unlock()
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	if reverse {
		m, b = b, m
		m.Desktop, b.Desktop = true, true
	}
	_, peers, err := m.list(ctx)
	if err != nil || len(peers) != 1 {
		t.Fatal(peers, err)
	}
	var ports desktopPorts
	for i := range ports.tcp {
		ln, err := net.Listen("tcp4", loopback(0))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		ports.tcp[i] = ln.Addr().(*net.TCPAddr).Port
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func() { defer conn.Close(); io.Copy(conn, conn) }()
			}
		}()
	}
	for i := range ports.udp {
		pc, err := net.ListenPacket("udp4", loopback(0))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pc.Close() })
		ports.udp[i] = pc.LocalAddr().(*net.UDPAddr).Port
		go func() {
			var buf [2048]byte
			for {
				n, addr, err := pc.ReadFrom(buf[:])
				if err != nil {
					return
				}
				pc.WriteTo(buf[:n], addr)
			}
		}()
	}
	// Use isolated client ports so a real Moonlight session can keep running.
	m.desktop.clientPorts = testClientPorts(t, m.clientAddress())
	for _, l := range []*link{m, b} {
		l.desktop.display = func(context.Context) displaySize { return displaySize{1920, 1080} }
	}
	ln, err := b.mesh.listen(desktopPort)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go b.serveDesktop(ln, ports)
	return ctx, m, b, peers[0]
}

func testClientPorts(t *testing.T, host string) desktopPorts {
	t.Helper()
	var ports desktopPorts
	for i := range ports.tcp {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		ports.tcp[i] = ln.Addr().(*net.TCPAddr).Port
	}
	for i := range ports.udp {
		pc, err := net.ListenPacket("udp", net.JoinHostPort(host, "0"))
		if err != nil {
			t.Fatal(err)
		}
		defer pc.Close()
		ports.udp[i] = pc.LocalAddr().(*net.UDPAddr).Port
	}
	return ports
}

func TestDesktopDisabledDiagnostic(t *testing.T) {
	ctx, m, device, peer := desktopFixture(t, false)
	// The fixture creates an echo listener on the device, but not the manager.
	status, err := m.peerCall(ctx, peer, "/desktop-status", peerMessage{})
	if err != nil || status != "disabled" {
		t.Fatal(status, err)
	}
	_, ds, err := device.list(ctx)
	if err != nil || len(ds) != 1 {
		t.Fatal(ds, err)
	}
	session := newDesktopSession(ctx, ds[0])
	defer session.cancel()
	if _, err := device.openDesktop(session); err == nil || !strings.Contains(err.Error(), "已关闭远程桌面") {
		t.Fatal(err)
	}
	if err := device.forget(ds[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.peerCall(ctx, peer, "/desktop-status", peerMessage{}); err == nil {
		t.Fatal("unpaired status leaked")
	}
}

func TestDesktopBridge(t *testing.T) {
	ctx, m, b, peer := desktopFixture(t, false)
	s := newDesktopSession(ctx, peer)
	defer s.cancel()
	closeBridge, err := m.openDesktop(s)
	if err != nil {
		t.Fatal(err)
	}
	defer closeBridge()
	for network, ports := range map[string][]int{"tcp4": m.desktop.clientPorts.tcp[:], "udp4": m.desktop.clientPorts.udp[:]} {
		for _, port := range ports {
			c, err := net.DialTimeout(network, loopback(port), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			payload := bytes.Repeat([]byte{byte(port)}, 1168)
			buf := make([]byte, len(payload))
			for attempt := 0; ; attempt++ {
				c.SetDeadline(time.Now().Add(time.Second))
				if _, err := c.Write(payload); err != nil {
					t.Fatal(port, err)
				}
				_, err = io.ReadFull(c, buf)
				if err == nil && bytes.Equal(payload, buf) {
					break
				}
				if network == "tcp4" || attempt >= 3 {
					t.Fatalf("%s %d: %v, session: %v", network, port, err, s.ctx.Err())
				}
			}
		}
	}
	if err := b.forget(firstID(b)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.ctx.Done():
	case <-time.After(4 * time.Second):
		t.Fatal("device revocation did not stop bridge")
	}
}

func TestDesktopLifetime(t *testing.T) {
	for _, action := range []string{"desktop-stop", "manual", "grant-readonly", "revoke", "offline", "new-address", "shutdown"} {
		t.Run(action, func(t *testing.T) {
			g := newGateway()
			d := Device{ID: "win", OS: "windows", IP: "100.64.0.6", Online: true}
			g.devices = []Device{d}
			if err := g.mode("win", "grant-exec", "local"); err != nil {
				t.Fatal(err)
			}
			s := newDesktopSession(t.Context(), d)
			defer s.cancel()
			g.desktop = s
			if !g.isBusy() {
				t.Fatal("desktop must block switching roles and updates")
			}
			if g.stopDesktop("other") == nil || s.ctx.Err() != nil {
				t.Fatal("stopped another session")
			}
			check, stopCheck := context.WithCancel(t.Context())
			defer stopCheck()
			agent, stopAgent := context.WithCancel(t.Context())
			defer stopAgent()
			g.running[d.ID] = stopCheck
			g.sessions[d.ID] = map[uint64]context.CancelFunc{1: stopAgent}
			switch action {
			case "desktop-stop":
				if err := g.stopDesktop(d.ID); err != nil {
					t.Fatal(err)
				}
				if check.Err() != nil || agent.Err() != nil {
					t.Fatal("disconnect killed concurrent task")
				}
			case "offline", "new-address":
				if action == "offline" {
					d.Online = false
				} else {
					d.IP = "100.64.0.8"
				}
				g.discover = func(context.Context) ([]Device, error) { return []Device{d}, nil }
				if err := g.refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
			case "shutdown":
				g.stopAll()
			default:
				if err := g.mode(d.ID, action, ""); err != nil {
					t.Fatal(err)
				}
			}
			if action == "manual" || action == "grant-readonly" {
				if s.ctx.Err() != nil || agent.Err() == nil {
					t.Fatal("Agent permission change must leave desktop running and stop execution")
				}
			} else if s.ctx.Err() == nil {
				t.Fatal("desktop not cancelled")
			}
		})
	}
}

func TestDesktopLauncher(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX mock Moonlight executable")
	}
	ctx, m, b, peer := desktopFixture(t, false)
	dir := t.TempDir()
	script := filepath.Join(dir, "Moonlight")
	if err := os.WriteFile(script, []byte(`#!/bin/sh
echo "$@" > "$MOCK_ARGS"
exec sleep 30
`), 0700); err != nil {
		t.Fatal(err)
	}
	args := filepath.Join(dir, "args")
	t.Setenv("MOCK_ARGS", args)
	t.Setenv("AINET_MOONLIGHT", script)
	g := newGateway()
	g.desktopLink = m
	g.discover = m.discover
	if err := g.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	g.execute = m.execute
	if err := g.mode(peer.ID, "grant-exec", "local"); err != nil {
		t.Fatal(err)
	}
	_, active, end, err := g.beginSession(ctx, peer.ID, true, "Agent", "exec", "test", false)
	if err != nil {
		t.Fatal(err)
	}
	defer end("done", "")
	if err := g.startDesktop(ctx, peer.ID, "desktop-start", streamOptions{Native: true, Bitrate: 500, Codec: "HEVC", Stats: true}); err != nil {
		t.Fatal(err)
	}
	defer g.stopDesktop(peer.ID)
	until := time.Now().Add(4 * time.Second)
	for {
		data, _ := os.ReadFile(args)
		if len(data) > 0 {
			if strings.TrimSpace(string(data)) != "stream 127.0.0.1 Desktop --resolution 1920x1080 --display-mode borderless --no-game-optimization --fps 60 --bitrate 500000 --video-codec HEVC --absolute-mouse --packet-size 1152 --yuv444 --performance-overlay" {
				t.Fatal(string(data))
			}
			break
		}
		if time.Now().After(until) {
			t.Fatal("Moonlight not launched")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if active.Err() != nil {
		t.Fatal("launch killed the existing command")
	}
	end("done", "")
	if _, err := g.run(ctx, peer.ID, "uptime", "Agent"); err != nil {
		t.Fatal("agent check during desktop", err)
	}
	_, tunnel, finish, err := g.beginSession(ctx, peer.ID, true, "Agent", "proxy", "test", false)
	if err != nil {
		t.Fatal(err)
	}
	defer finish("done", "")
	if err := g.mode(peer.ID, "manual", ""); err != nil {
		t.Fatal(err)
	}
	if tunnel.Err() == nil {
		t.Fatal("manual takeover did not pause Agent")
	}
	finish("done", "")
	if err := g.mode(peer.ID, "release", ""); err != nil {
		t.Fatal("release blocked by desktop", err)
	}
	g.mu.Lock()
	session := g.desktop
	g.mu.Unlock()
	if session == nil || session.ctx.Err() != nil {
		t.Fatal("manual takeover or release disconnected desktop")
	}
	_, stillRunning, complete, err := g.beginSession(ctx, peer.ID, true, "Agent", "exec", "test", false)
	if err != nil {
		t.Fatal(err)
	}
	defer complete("done", "")
	a := application{active: b.profile, node: b}
	if _, err := a.setup(ctx, edit{Action: "disconnect-desktop"}); err != nil {
		t.Fatal(err)
	}
	for {
		g.mu.Lock()
		stopped := g.desktop == nil && g.desktopMode == ""
		g.mu.Unlock()
		if stopped {
			break
		}
		if time.Now().After(until) {
			t.Fatal("device disconnect did not stop Moonlight")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if stillRunning.Err() != nil {
		t.Fatal("closing Moonlight stopped Agent")
	}
	complete("done", "")
	if g.isBusy() {
		t.Fatal("stale reservation after desktop and Agent exited")
	}
	for _, port := range m.desktop.clientPorts.tcp {
		ln, err := net.Listen("tcp4", loopback(port))
		if err != nil {
			t.Fatal(err)
		}
		ln.Close()
	}
}

func TestReverseDesktop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX mock Moonlight executable")
	}
	ctx, device, manager, target := desktopFixture(t, true)
	bin := filepath.Join(t.TempDir(), "Moonlight")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n[ \"$2\" = '::1' ] || exit 1\nexec sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AINET_MOONLIGHT", bin)
	controller := application{node: device, active: device.profile, addr: host, owner: "owner", agent: "agent"}
	receiver := application{node: manager, active: manager.profile}
	q := edit{Action: "desktop-pair", ID: target.ID}
	if _, err := controller.setup(ctx, q); err == nil {
		t.Fatal("disabled desktop control accepted")
	}
	device.DesktopControl = true
	controller.active = device.profile
	if _, err := controller.setup(ctx, q); err == nil || !strings.Contains(err.Error(), "允许这台设备") {
		t.Fatal("missing manager consent", err)
	}
	if _, err := receiver.setup(ctx, edit{Action: "permit-desktop", ID: "unknown"}); err == nil {
		t.Fatal("unknown peer permitted")
	}
	id := firstID(manager)
	if _, err := receiver.setup(ctx, edit{Action: "permit-desktop", ID: id}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "http://"+host+"/setup", strings.NewReader(`{"action":"desktop-pair","id":"`+target.ID+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer agent")
	w := httptest.NewRecorder()
	controller.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatal("Agent got owner control", w.Code)
	}
	result, err := controller.setup(ctx, q)
	if err != nil || result.DesktopMode != q.Action || result.DesktopTarget != target.ID || controller.gateway != nil {
		t.Fatal("reverse desktop", result, err)
	}
	defer device.desktop.withdraw(target.ID)
	if err := receiver.selectMode(profile{}); err == nil {
		t.Fatal("switched while receiving")
	}
	for _, network := range []string{"tcp6", "udp6"} {
		addr := fmt.Sprintf("[::1]:%d", device.desktop.clientPorts.tcp[1])
		if network == "udp6" {
			addr = fmt.Sprintf("[::1]:%d", device.desktop.clientPorts.udp[0])
		}
		c, err := net.DialTimeout(network, addr, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err = c.Write([]byte("reverse")); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 7)
		if _, err = io.ReadFull(c, buf); err != nil || string(buf) != "reverse" {
			t.Fatal(network, err)
		}
	}
	if _, err := receiver.setup(ctx, edit{Action: "disconnect-desktop"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for device.desktop.busy() || manager.desktop.busy() {
		if time.Now().After(deadline) {
			t.Fatal("reverse desktop remained open")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := controller.setup(ctx, q); err == nil {
		t.Fatal("permission not revoked")
	}
}

func TestStreamLimitsAndChroma(t *testing.T) {
	for _, rate := range []int{-10, 0, 9, 10, 100, 150, 500, 501, 10000} {
		opts := streamOptions{Height: 1080, Codec: "auto", Bitrate: rate}
		args, err := opts.args("desktop-start", displaySize{})
		if rate < 10 || rate > 500 {
			if err == nil {
				t.Fatal("invalid rate", rate)
			}
			continue
		}
		if err != nil || !slices.Contains(args, "--yuv444") || !slices.Contains(args, "--1080") || !slices.Contains(args, fmt.Sprint(rate*1000)) {
			t.Fatal(rate, args, err)
		}
		off := false
		opts.YUV444 = &off
		args, err = opts.args("desktop-start", displaySize{})
		if err != nil || !slices.Contains(args, "--no-yuv444") || slices.Contains(args, "--yuv444") {
			t.Fatal(rate, args, err)
		}
	}
	opts := streamOptions{Native: true, Codec: "HEVC", Bitrate: 150}
	if _, err := opts.args("desktop-start", displaySize{}); err == nil {
		t.Fatal("unavailable screen accepted")
	}
	if args, err := opts.args("desktop-pair", displaySize{}); err != nil || len(args) != 2 {
		t.Fatal(args, err)
	}
	for _, size := range []displaySize{{2560, 1440}, {3440, 1440}, {3840, 2160}, {1920, 1200}} {
		args, err := opts.args("desktop-start", size)
		if err != nil || !slices.Contains(args, size.String()) || !slices.Contains(args, "borderless") {
			t.Fatal(args, err)
		}
	}
}

func TestNativeDisplayMismatch(t *testing.T) {
	ctx, m, _, peer := desktopFixture(t, false)
	s := newDesktopSession(ctx, peer)
	defer s.cancel()
	s.native = displaySize{2560, 1440}
	closeBridge, err := m.openDesktop(s)
	if err == nil {
		closeBridge()
		t.Fatal("scaled a mismatched screen")
	}
	if !strings.Contains(err.Error(), "1920x1080") || !strings.Contains(err.Error(), "2560x1440") {
		t.Fatal(err)
	}
}

func TestDesktopDisplayRecord(t *testing.T) {
	var buf bytes.Buffer
	for _, size := range []displaySize{{1920, 1080}, {0, 0}, {1921, 1080}, {65536 + 1920, 1080}} {
		if err := writeDisplay(&buf, size); err != nil {
			t.Fatal(err)
		}
		if reply, _ := buf.ReadByte(); reply != desktopDisplayReply {
			t.Fatal(reply)
		}
		err := checkDisplay(&buf, displaySize{1920, 1080})
		if (err == nil) != (size.width == 1920) {
			t.Fatal(size, err)
		}
	}
	if err := checkDisplay(&buf, displaySize{1920, 1080}); err == nil {
		t.Fatal("truncated dimensions")
	}
}
