package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type loopPeerMesh struct {
	mesh
	mu      sync.Mutex
	peers   []Device
	peerURL string // tcp host:port of device peerPort server
	caller  Device // manager identity returned by identify()
}

func (m *loopPeerMesh) info(context.Context) (networkInfo, []Device, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return networkInfo{
		Stage:             "Running",
		IP:                "100.64.0.1",
		Managed:           true,
		ManagerAuthorized: true,
		managers:          map[string]bool{m.caller.ID: true},
	}, append([]Device(nil), m.peers...), nil
}

func (m *loopPeerMesh) dial(ctx context.Context, _ Device, port string) (net.Conn, error) {
	if port != peerPort {
		return nil, io.ErrUnexpectedEOF
	}
	return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", m.peerURL)
}

func (m *loopPeerMesh) identify(context.Context, string) (Device, error) {
	return m.caller, nil
}

func TestSplitRemoteSpec(t *testing.T) {
	cases := []struct {
		in     string
		dev    string
		remote string
		ok     bool
	}{
		{`7:E:\kakaki-workspace\rm10-thor\README.md`, "7", `E:\kakaki-workspace\rm10-thor\README.md`, true},
		{`n123:/tmp/a.txt`, "n123", `/tmp/a.txt`, true},
		{`E:\kakaki-workspace\file.txt`, "", "", false},
		{`C:/Users/test/a.txt`, "", "", false},
		{`/tmp/local.txt`, "", "", false},
		{`7:`, "", "", false},
	}
	for _, tc := range cases {
		dev, rem, ok := splitRemoteSpec(tc.in)
		if dev != tc.dev || rem != tc.remote || ok != tc.ok {
			t.Errorf("splitRemoteSpec(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.in, dev, rem, ok, tc.dev, tc.remote, tc.ok)
		}
	}
}

func TestLocalExecAndCancel(t *testing.T) {
	dir := t.TempDir()
	// 1. Basic shell execution with cwd.
	var cmd string
	if runtime.GOOS == "windows" {
		cmd = "Write-Output 'hello-ainet'; (Get-Location).Path"
	} else {
		cmd = "echo hello-ainet && pwd"
	}
	res := localExec(t.Context(), execRequest{Command: cmd, Cwd: dir, TimeoutSec: 15})
	if res.Error != "" || res.ExitCode != 0 {
		t.Fatalf("basic localExec failed: %+v", res)
	}
	if !strings.Contains(res.Stdout, "hello-ainet") {
		t.Fatalf("unexpected stdout: %q", res.Stdout)
	}

	// 2. Non-zero exit code is preserved without breaking protocol.
	failCmd := "exit 7"
	res = localExec(t.Context(), execRequest{Command: failCmd, Cwd: dir, TimeoutSec: 10})
	if res.ExitCode != 7 {
		t.Fatalf("expected exitCode 7, got %+v", res)
	}

	// 3. Context cancellation terminates running process promptly.
	ctx, cancel := context.WithCancel(t.Context())
	var sleepCmd string
	if runtime.GOOS == "windows" {
		sleepCmd = "Start-Sleep -Seconds 30"
	} else {
		sleepCmd = "sleep 30"
	}
	go func() {
		time.Sleep(250 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	res = localExec(ctx, execRequest{Command: sleepCmd, Cwd: dir, TimeoutSec: 30})
	elapsed := time.Since(start)
	if res.ExitCode != -1 || res.Error == "" {
		t.Fatalf("expected canceled error result, got %+v", res)
	}
	if elapsed > 6*time.Second {
		t.Fatalf("canceled command took too long to exit: %v", elapsed)
	}
}

func TestLocalFSOperationsAndSafety(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "nested", "hello.txt")
	payload := []byte("line1\nline2\nline3\n")

	// Write with mkdir.
	wRes := localFS(fsRequest{Op: "write", Path: sub, Mkdir: true, Data: payload})
	if wRes.Error != "" || wRes.Written != len(payload) {
		t.Fatalf("write failed: %+v", wRes)
	}

	// List nested dir.
	lsRes := localFS(fsRequest{Op: "ls", Path: filepath.Dir(sub)})
	if lsRes.Error != "" || len(lsRes.Entries) != 1 || lsRes.Entries[0].Name != "hello.txt" {
		t.Fatalf("ls failed: %+v", lsRes)
	}

	// Chunked read with offset & limit.
	r1 := localFS(fsRequest{Op: "read", Path: sub, Offset: 0, Limit: 6})
	if r1.Error != "" || string(r1.Data) != "line1\n" || r1.EOF {
		t.Fatalf("read chunk 1 failed: %+v", r1)
	}
	r2 := localFS(fsRequest{Op: "read", Path: sub, Offset: 6, Limit: 64})
	if r2.Error != "" || string(r2.Data) != "line2\nline3\n" || !r2.EOF {
		t.Fatalf("read chunk 2 failed: %+v", r2)
	}

	// Refuse overwriting a directory.
	dirRes := localFS(fsRequest{Op: "write", Path: filepath.Dir(sub), Data: []byte("nope")})
	if dirRes.Error == "" {
		t.Fatal("expected error when writing over directory")
	}

	// On POSIX, refuse overwriting a symlink.
	if runtime.GOOS != "windows" {
		sym := filepath.Join(dir, "sym.txt")
		if err := os.Symlink(sub, sym); err != nil {
			t.Fatal(err)
		}
		symRes := localFS(fsRequest{Op: "write", Path: sym, Data: []byte("overwrite")})
		if symRes.Error == "" {
			t.Fatal("expected error when writing over symlink")
		}
	}
}

func TestManagerPermissionsExecFSTunnelAndRevocation(t *testing.T) {
	// 1. Start a local TCP echo server on loopback to test /tunnel end-to-end.
	echoLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echoLn.Close()
	echoPort := echoLn.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	// 2. Start a real device-side peer HTTP server (peerPort) using loopPeerMesh.
	mgrDev := Device{ID: "mgr-1", Name: "mac-mini", OS: "darwin", IP: "100.64.0.1", Online: true}
	targetDev := Device{ID: "7", Name: "dev-server", OS: runtime.GOOS, IP: "100.64.0.7", Online: true}

	devMesh := &loopPeerMesh{
		caller: mgrDev,
		peers:  []Device{mgrDev},
	}
	devLink := &link{
		profile:   profile{Role: "device", Name: "dev-server", Control: "https://hs.example.test"},
		mesh:      devMesh,
		paired:    map[string]Device{},
		ctx:       t.Context(),
		checkSem:  make(chan struct{}, maxDeviceChecks),
		execSem:   make(chan struct{}, maxDeviceExecs),
		tunnelSem: make(chan struct{}, maxDeviceTunnels),
	}
	devSrv := httptest.NewServer(http.HandlerFunc(devLink.peerRequest))
	defer devSrv.Close()

	// 3. Start manager-side application pointing at devSrv.
	mgrMesh := &loopPeerMesh{
		caller:  mgrDev,
		peers:   []Device{targetDev},
		peerURL: strings.TrimPrefix(devSrv.URL, "http://"),
	}
	mgrLink := &link{
		profile: profile{Role: "manager", Name: "mac-mini", Control: "https://hs.example.test"},
		mesh:    mgrMesh,
		paired:  map[string]Device{},
		ctx:     t.Context(),
	}
	g := newGateway()
	g.autoAgent = true
	g.gate = serviceGate(t.TempDir())
	g.discover = mgrLink.discover
	g.execute = mgrLink.execute

	a := &application{
		owner:   "owner-tok",
		agent:   "agent-tok",
		node:    mgrLink,
		gateway: g,
	}
	mgrSrv := httptest.NewServer(a)
	defer mgrSrv.Close()
	a.addr = strings.TrimPrefix(mgrSrv.URL, "http://")

	postJSON := func(token, path string, body any) (int, []byte) {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest("POST", mgrSrv.URL+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, out
	}

	// A. Agent CANNOT self-escalate to exec (HTTP 403).
	if code, out := postJSON(a.agent, "/api", request{Action: "grant-exec", Device: "7"}); code != http.StatusForbidden {
		t.Fatalf("expected 403 when agent calls grant-exec, got %d (%s)", code, out)
	}

	// B. In default readonly mode, Agent CAN ls & read, but CANNOT exec, write, or tunnel.
	workDir := t.TempDir()
	sampleFile := filepath.Join(workDir, "readme.txt")
	if err := os.WriteFile(sampleFile, []byte("hello-readonly"), 0644); err != nil {
		t.Fatal(err)
	}
	if code, out := postJSON(a.agent, "/fs", apiFSRequest{Device: "7", fsRequest: fsRequest{Op: "ls", Path: workDir}}); code != 200 || !strings.Contains(string(out), "readme.txt") {
		t.Fatalf("readonly ls failed: %d %s", code, out)
	}
	if code, out := postJSON(a.agent, "/fs", apiFSRequest{Device: "7", fsRequest: fsRequest{Op: "read", Path: sampleFile}}); code != 200 {
		t.Fatalf("readonly read failed: %d %s", code, out)
	}
	if code, _ := postJSON(a.agent, "/exec", apiExecRequest{Device: "7", execRequest: execRequest{Command: "echo hi"}}); code != http.StatusConflict {
		t.Fatalf("exec must be blocked in readonly mode, got %d", code)
	}
	if code, _ := postJSON(a.agent, "/fs", apiFSRequest{Device: "7", fsRequest: fsRequest{Op: "write", Path: filepath.Join(workDir, "w.txt"), Data: []byte("x")}}); code != http.StatusConflict {
		t.Fatalf("write must be blocked in readonly mode, got %d", code)
	}
	if _, err := dialManagerTunnel(t.Context(), a.addr, a.agent, "7", echoPort); err == nil {
		t.Fatal("tunnel must be blocked in readonly mode")
	}

	// C. Owner grants exec -> exec, write, and tunnel ALL succeed & record audit jobs!
	if code, out := postJSON(a.owner, "/api", request{Action: "grant-exec", Device: "7"}); code != 200 {
		t.Fatalf("owner grant-exec failed: %d %s", code, out)
	}
	var echoCmd string
	if runtime.GOOS == "windows" {
		echoCmd = "Write-Output 'exec-ok'"
	} else {
		echoCmd = "echo exec-ok"
	}
	code, out := postJSON(a.agent, "/exec", apiExecRequest{Device: "7", execRequest: execRequest{Command: echoCmd, Cwd: workDir}})
	if code != 200 || !strings.Contains(string(out), "exec-ok") {
		t.Fatalf("agent exec after grant-exec failed: %d %s", code, out)
	}

	writtenPath := filepath.Join(workDir, "sub", "agent.txt")
	if code, out := postJSON(a.agent, "/fs", apiFSRequest{Device: "7", fsRequest: fsRequest{Op: "write", Path: writtenPath, Mkdir: true, Data: []byte("written-by-agent")}}); code != 200 {
		t.Fatalf("agent write after grant-exec failed: %d %s", code, out)
	}
	if got, err := os.ReadFile(writtenPath); err != nil || string(got) != "written-by-agent" {
		t.Fatalf("written file mismatch: %q %v", got, err)
	}

	// Verify audit history recorded both exec and write!
	g.mu.Lock()
	var sawExec, sawWrite bool
	for _, j := range g.history {
		if j.Check == "exec" && j.Actor == "Agent" && j.Status == "done" {
			sawExec = true
		}
		if j.Check == "write" && j.Actor == "Agent" && j.Status == "done" {
			sawWrite = true
		}
	}
	g.mu.Unlock()
	if !sawExec || !sawWrite {
		t.Fatalf("expected audit history for exec=%v write=%v", sawExec, sawWrite)
	}

	// D. Tunnel works end-to-end AND blocks update gate AND immediately terminates on manual takeover!
	ws, err := dialManagerTunnel(t.Context(), a.addr, a.agent, "7", echoPort)
	if err != nil {
		t.Fatalf("dialManagerTunnel failed: %v", err)
	}
	defer ws.CloseNow()

	if err := ws.Write(t.Context(), websocket.MessageBinary, []byte("ping-tunnel")); err != nil {
		t.Fatal(err)
	}
	typ, data, err := ws.Read(t.Context())
	if err != nil || typ != websocket.MessageBinary || string(data) != "ping-tunnel" {
		t.Fatalf("tunnel echo mismatch: typ=%v data=%q err=%v", typ, data, err)
	}
	// Update gate must be locked while tunnel is open.
	if release, err := g.gate.acquire(true); err == nil {
		release()
		t.Fatal("update gate allowed exclusive lock while tunnel was active")
	}

	// Owner clicks Manual Takeover -> active tunnel MUST drop immediately!
	if code, out := postJSON(a.owner, "/api", request{Action: "manual", Device: "7"}); code != 200 {
		t.Fatalf("manual takeover failed: %d %s", code, out)
	}
	readCtx, readCancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer readCancel()
	if _, _, err := ws.Read(readCtx); err == nil {
		t.Fatal("active tunnel was not terminated on manual takeover")
	}

	// Wait briefly for session teardown and confirm update gate is released.
	deadline := time.Now().Add(3 * time.Second)
	for {
		if release, err := g.gate.acquire(true); err == nil {
			release()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("update gate stayed locked after tunnel termination")
		}
		time.Sleep(25 * time.Millisecond)
	}

	// E. Release manual, verify exec still works, then downgrade to readonly -> kills active tunnel & blocks new exec!
	if code, out := postJSON(a.owner, "/api", request{Action: "release", Device: "7"}); code != 200 {
		t.Fatalf("release failed: %d %s", code, out)
	}
	ws2, err := dialManagerTunnel(t.Context(), a.addr, a.agent, "7", echoPort)
	if err != nil {
		t.Fatalf("second dialManagerTunnel failed: %v", err)
	}
	defer ws2.CloseNow()
	if code, out := postJSON(a.owner, "/api", request{Action: "grant-readonly", Device: "7"}); code != 200 {
		t.Fatalf("downgrade to readonly failed: %d %s", code, out)
	}
	rCtx2, rCancel2 := context.WithTimeout(t.Context(), 3*time.Second)
	defer rCancel2()
	if _, _, err := ws2.Read(rCtx2); err == nil {
		t.Fatal("active tunnel was not terminated when downgraded to readonly")
	}
	if code, _ := postJSON(a.agent, "/exec", apiExecRequest{Device: "7", execRequest: execRequest{Command: echoCmd}}); code != http.StatusConflict {
		t.Fatalf("exec must be blocked after downgrade to readonly, got %d", code)
	}

	// F. Re-grant exec, start a long-running exec, and verify Manual Takeover cancels it mid-flight!
	if code, out := postJSON(a.owner, "/api", request{Action: "grant-exec", Device: "7"}); code != 200 {
		t.Fatalf("re-grant exec failed: %d %s", code, out)
	}
	var longCmd string
	if runtime.GOOS == "windows" {
		longCmd = "Start-Sleep -Seconds 30"
	} else {
		longCmd = "sleep 30"
	}
	execDone := make(chan struct {
		code int
		out  []byte
	}, 1)
	go func() {
		c, o := postJSON(a.agent, "/exec", apiExecRequest{Device: "7", execRequest: execRequest{Command: longCmd, Cwd: workDir, TimeoutSec: 30}})
		execDone <- struct {
			code int
			out  []byte
		}{c, o}
	}()
	// Wait until session is registered in gateway.
	waitBusy := time.Now().Add(3 * time.Second)
	for !g.isBusy() {
		if time.Now().After(waitBusy) {
			t.Fatal("long exec session did not become active")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Trigger manual takeover while exec is running!
	if code, out := postJSON(a.owner, "/api", request{Action: "manual", Device: "7"}); code != 200 {
		t.Fatalf("manual takeover during exec failed: %d %s", code, out)
	}
	select {
	case res := <-execDone:
		if res.code == 200 && !strings.Contains(string(res.out), "中止") {
			t.Fatalf("expected stopped/canceled exec result, got %d %s", res.code, res.out)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("manual takeover did not terminate in-flight exec promptly")
	}
	g.mu.Lock()
	lastJob := g.history[len(g.history)-1]
	g.mu.Unlock()
	if lastJob.Check != "exec" || lastJob.Status != "stopped" {
		t.Fatalf("expected last job status 'stopped', got %+v", lastJob)
	}
}
