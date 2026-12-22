package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestSSHConfig(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("OpenSSH unavailable")
	}
	args := append([]string{"-G"}, sshArgs(Device{IP: "100.64.0.11"}, "dev", "uname -smr")...)
	out, err := exec.CommandContext(t.Context(), "ssh", args...).Output()
	if err != nil {
		t.Fatal(err)
	}
	config := strings.ReplaceAll(string(out), "\r", "")
	for _, opt := range []string{"user dev", "hostname 100.64.0.11", "batchmode yes", "clearallforwardings yes", "stricthostkeychecking true", "preferredauthentications publickey", "forwardagent no"} {
		if !strings.Contains(config, opt+"\n") {
			t.Errorf("missing %q", opt)
		}
	}
}

func TestCanceledRefresh(t *testing.T) {
	g := fixtureGateway()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(g.refresh(ctx), context.Canceled) || g.grants["rk3588"].User == "" {
		t.Fatal("request cancellation changed access")
	}
}

func TestLiveWithoutClient(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	g := newGateway()
	h := handler(g, host, "local-only", "", http.NotFoundHandler())
	for key, expected := range map[string]int{"demo": 401, "demo-agent": 401, "local-only": 200} {
		r := httptest.NewRequest("POST", "http://"+host+"/api", strings.NewReader(`{"action":"refresh"}`))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != expected {
			t.Fatal(key, w.Code)
		}
		if expected == 200 && (!strings.Contains(w.Body.String(), "未找到 Tailscale") || !strings.Contains(w.Body.String(), `"devices":[]`)) {
			t.Fatal(w.Body.String())
		}
	}
}

func TestDiscovery(t *testing.T) {
	source := `{"BackendState":"Running","Self":{"ID":"1"},"CurrentTailnet":{"StableID":"net"},
 "Peer":{"nodekey:other":{"ID":"2","Online":true,"DNSName":"board.private.","OS":"linux","TailscaleIPs":["fd7a:115c:a1e0::1","100.77.0.2"]},
 "nodekey:nolabel":{"ID":"3","TailscaleIPs":["127.0.0.1","bad"]},"nodekey:self":{"ID":"1","TailscaleIPs":["100.77.0.1"]}}}`
	ds, err := parseStatus([]byte(source))
	if err != nil || len(ds) != 1 || ds[0].Name != "board.private" || ds[0].IP != "100.77.0.2" || !ds[0].Online {
		t.Fatal(ds, err)
	}
	for before, after := range map[string]string{"nodekey:other": "nodekey:next", "100.77.0.2": "100.77.0.3", "net\"": "second\"", "\"1\"": "\"4\""} {
		other, err := parseStatus([]byte(strings.ReplaceAll(source, before, after)))
		if err != nil || len(other) != 1 || other[0].ID == ds[0].ID {
			t.Fatal("identity should change", before, other, err)
		}
	}
	for _, invalid := range []string{"broken", `{"BackendState":"NeedsLogin"}`, `{"BackendState":"Running"}`} {
		if _, err := parseStatus([]byte(invalid)); err == nil {
			t.Fatal(invalid)
		}
	}
}

func TestGatewayAuthorization(t *testing.T) {
	g := fixtureGateway()
	h := handler(g, host, "admin", "reader", http.NotFoundHandler())
	post := func(key, origin, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest("POST", "http://"+host+"/api", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	refresh := `{"action":"refresh"}`
	post("", "", refresh, 401)
	post("admin", "https://other.invalid", refresh, 403)
	post("admin", "", `{"action":"run","command":"id"}`, 400)
	if s := post("reader", "", refresh, 200); strings.Contains(s, "jetson") || !strings.Contains(s, "rk3588") || strings.Contains(s, "quality") {
		t.Fatal(s)
	}
	grant := `{"action":"grant","device":"jetson","user":"dev"}`
	run := `{"action":"run","device":"jetson","check":"system"}`
	post("reader", "", grant, 403)
	post("reader", "", run, 409)
	post("admin", "", strings.Replace(grant, "dev\"", "-bad\"", 1), 409)
	post("admin", "", strings.Replace(grant, "jetson", "raspberry-pi", 1), 409)
	post("admin", "", grant, 200)
	post("reader", "", strings.Replace(run, "system", "shell", 1), 409)
	g.execute = func(_ context.Context, d Device, user, cmd string) (string, error) {
		if d.ID != "jetson" || user != "dev" || cmd != "uname -smr" {
			t.Fatal(d, user, cmd)
		}
		return "sample output", nil
	}
	post("reader", "", run, 200)
	if s := post("reader", "", refresh, 200); strings.Contains(s, "sample output") {
		t.Fatal("history leaked")
	}
	post("admin", "", refresh, 200)
	deadline := time.Now().Add(2 * time.Second)
	for {
		g.mu.Lock()
		done := g.cancelProbes == nil
		g.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("console probes did not finish")
		}
		time.Sleep(time.Millisecond)
	}
	if s := post("admin", "", `{"action":"state"}`, 200); !strings.Contains(s, "sample output") {
		t.Fatal("no result")
	} else if strings.Count(s, `"rttMs"`) != 4 || !strings.Contains(s, `"route":"derp"`) {
		t.Fatal("missing fixture network measurements", s)
	}
	post("admin", "", `{"action":"revoke","device":"jetson"}`, 200)
	post("reader", "", run, 409)
}

func TestParallelTakeover(t *testing.T) {
	g := fixtureGateway()
	started := make(chan string, 3)
	finish := make(chan struct{})
	g.execute = func(ctx context.Context, d Device, _, _ string) (string, error) {
		started <- d.ID
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-finish:
			return "ok", nil
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan job, 3)
	for _, id := range []string{"rk3588", "gpu-server"} {
		go func() {
			j, err := g.run(ctx, id, "system", "Agent")
			if err != nil {
				t.Error(err)
			}
			done <- j
		}()
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("did not start in parallel")
		}
	}
	if _, err := g.run(ctx, "rk3588", "system", "Agent"); err == nil {
		t.Fatal("duplicate execution")
	}
	if err := g.mode("rk3588", "manual", ""); err != nil {
		t.Fatal(err)
	}
	if j := <-done; j.Device != "rk3588" || j.Status != "stopped" {
		t.Fatal(j)
	}
	if _, err := g.run(ctx, "rk3588", "system", "Agent"); err == nil {
		t.Fatal("manual lock ignored")
	}
	close(finish)
	if j := <-done; j.Device != "gpu-server" || j.Status != "done" {
		t.Fatal(j)
	}
	if err := g.mode("rk3588", "release", ""); err != nil {
		t.Fatal(err)
	}
	if j, err := g.run(ctx, "rk3588", "disk", "Agent"); err != nil || j.Status != "done" {
		t.Fatal(j, err)
	}
}

func TestDiscoveryFailureDiscardsAccess(t *testing.T) {
	g := fixtureGateway()
	g.discover = func(context.Context) ([]Device, error) { return nil, errors.New("offline") }
	if g.refresh(t.Context()) == nil {
		t.Fatal("unexpected success")
	}
	g.discover = fixtureDevices
	if _, err := g.run(t.Context(), "rk3588", "disk", "Agent"); err == nil {
		t.Fatal("stale grant accepted")
	}
}

func TestOutputLimit(t *testing.T) {
	var out cappedOutput
	n, err := out.Write([]byte(strings.Repeat("x", 17000)))
	if err != nil || !out.truncated || out.Len() != 16384 || n != 17000 {
		t.Fatal(out.Len(), n, err)
	}
}

func fixtureGateway() *gateway {
	g := newGateway()
	g.discover = fixtureDevices
	g.probe = func(_ context.Context, d Device) quality { return fixtureQuality(d) }
	g.execute = func(context.Context, Device, string, string) (string, error) {
		return "", errors.New("unexpected fixture command")
	}
	for _, id := range []string{"rk3588", "workstation", "gpu-server"} {
		g.grants[id] = access{User: "dev"}
	}
	return g
}

func fixtureDevices(context.Context) ([]Device, error) {
	return []Device{
		{"rk3588", "RK3588", "Linux", "100.64.0.11", true},
		{"jetson", "Jetson", "Linux", "100.64.0.12", true},
		{"workstation", "Workstation", "Windows", "100.64.0.21", true},
		{"gpu-server", "GPU-Server", "Linux", "100.64.0.22", true},
		{"raspberry-pi", "Raspberry Pi", "Linux", "100.64.0.31", false},
	}, nil
}

func fixtureQuality(d Device) quality {
	switch d.ID {
	case "rk3588":
		return measured("direct", 12)
	case "jetson":
		return measured("direct", 23)
	case "workstation":
		return measured("derp", 86)
	case "gpu-server":
		return measured("peer-relay", 41)
	}
	return quality{Route: "unavailable", Measured: time.Now()}
}

func TestAutoAgentAccess(t *testing.T) {
	g := fixtureGateway()
	g.autoAgent = true
	g.execute = func(_ context.Context, d Device, _, _ string) (string, error) {
		return "ok-" + d.ID, nil
	}
	h := handler(g, host, "admin", "reader", http.NotFoundHandler())
	post := func(key, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest("POST", "http://"+host+"/api", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: got %d (%s), want %d", body, w.Code, w.Body.String(), want)
		}
		return w.Body.String()
	}
	// Agent sees all visible devices including ungranted ones like jetson.
	if s := post("reader", `{"action":"refresh"}`, 200); !strings.Contains(s, "jetson") {
		t.Fatalf("expected jetson visible under autoAgent: %s", s)
	}
	// Agent can run read-only check on ungranted online device without manual pre-grant.
	if s := post("reader", `{"action":"run","device":"jetson","check":"system"}`, 200); !strings.Contains(s, "ok-jetson") {
		t.Fatalf("auto-grant run failed: %s", s)
	}
	// Agent still cannot revoke or bypass manual takeover.
	post("reader", `{"action":"revoke","device":"jetson"}`, 403)
	post("admin", `{"action":"manual","device":"jetson"}`, 200)
	post("reader", `{"action":"run","device":"jetson","check":"system"}`, 409)
}

func TestAutoAgentRevokeBlocksUntilConsoleGrant(t *testing.T) {
	g := fixtureGateway()
	g.autoAgent = true
	calls := 0
	g.execute = func(_ context.Context, d Device, _, _ string) (string, error) {
		calls++
		return "ok-" + d.ID, nil
	}
	h := handler(g, host, "admin", "reader", http.NotFoundHandler())
	post := func(key, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest("POST", "http://"+host+"/api", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s (%s): got %d (%s), want %d", key, body, w.Code, w.Body.String(), want)
		}
		return w.Body.String()
	}

	// Console grants then takes manual control -> Agent blocked.
	post("admin", `{"action":"grant","device":"jetson","user":"local"}`, 200)
	post("admin", `{"action":"manual","device":"jetson"}`, 200)
	post("reader", `{"action":"run","device":"jetson","check":"system"}`, 409)
	if calls != 0 {
		t.Fatalf("expected 0 execute calls under manual lock, got %d", calls)
	}

	// Console releases then explicitly revokes -> Agent must stay blocked for both run and grant.
	post("admin", `{"action":"release","device":"jetson"}`, 200)
	post("admin", `{"action":"revoke","device":"jetson"}`, 200)
	post("reader", `{"action":"run","device":"jetson","check":"system"}`, 409)
	post("reader", `{"action":"grant","device":"jetson","user":"local"}`, 409)
	if calls != 0 {
		t.Fatalf("expected 0 execute calls after revoke, got %d", calls)
	}

	// Refresh and invalid check must not clear revoked state.
	if s := post("reader", `{"action":"refresh"}`, 200); !strings.Contains(s, `"revoked":true`) {
		t.Fatalf("expected revoked flag preserved after refresh: %s", s)
	}
	post("reader", `{"action":"run","device":"jetson","check":"shell"}`, 409)
	post("reader", `{"action":"run","device":"jetson","check":"system"}`, 409)
	post("reader", `{"action":"grant","device":"jetson","user":"local"}`, 409)
	if calls != 0 {
		t.Fatalf("expected 0 execute calls after refresh/invalid check, got %d", calls)
	}

	// Explicit console re-grant restores Agent inspection.
	post("admin", `{"action":"grant","device":"jetson","user":"local"}`, 200)
	if s := post("reader", `{"action":"run","device":"jetson","check":"system"}`, 200); !strings.Contains(s, "ok-jetson") {
		t.Fatalf("expected run to succeed after console re-grant: %s", s)
	}
	if calls != 1 {
		t.Fatalf("expected 1 execute call after console re-grant, got %d", calls)
	}
}

func TestManualTakeoverSurvivesDiscoveryFailure(t *testing.T) {
	g := fixtureGateway()
	g.autoAgent = true
	calls := 0
	g.execute = func(_ context.Context, d Device, _, _ string) (string, error) {
		calls++
		return "ok-" + d.ID, nil
	}
	h := handler(g, host, "admin", "reader", http.NotFoundHandler())
	post := func(key, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest("POST", "http://"+host+"/api", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s (%s): got %d (%s), want %d", key, body, w.Code, w.Body.String(), want)
		}
		return w.Body.String()
	}

	// Refresh device list, then put rk3588 under manual takeover.
	post("admin", `{"action":"refresh"}`, 200)
	post("admin", `{"action":"manual","device":"rk3588"}`, 200)

	// Simulate discovery timeout returning empty list + error.
	g.discover = func(context.Context) ([]Device, error) {
		return nil, context.DeadlineExceeded
	}
	if err := g.refresh(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}

	// Simulate transient empty device list without error.
	g.discover = func(context.Context) ([]Device, error) {
		return []Device{}, nil
	}
	if err := g.refresh(t.Context()); err != nil {
		t.Fatalf("unexpected empty refresh error: %v", err)
	}

	// Restore original device list.
	g.discover = fixtureDevices
	if err := g.refresh(t.Context()); err != nil {
		t.Fatalf("unexpected restore refresh error: %v", err)
	}

	// Without console release, both Agent run and grant must be rejected.
	post("reader", `{"action":"run","device":"rk3588","check":"disk"}`, 409)
	post("reader", `{"action":"grant","device":"rk3588","user":"local"}`, 409)
	post("admin", `{"action":"grant","device":"rk3588","user":"local"}`, 409)
	if calls != 0 {
		t.Fatalf("expected 0 execute calls before release, got %d", calls)
	}

	// Console releases manual control -> Agent can inspect again under autoAgent.
	post("admin", `{"action":"release","device":"rk3588"}`, 200)
	if s := post("reader", `{"action":"run","device":"rk3588","check":"disk"}`, 200); !strings.Contains(s, `"status":"done"`) {
		t.Fatalf("expected run done after release: %s", s)
	}
	if calls != 1 {
		t.Fatalf("expected 1 execute call after release, got %d", calls)
	}
}

func TestDisconnectStopsRunningTaskAndRejectsIdentityReuse(t *testing.T) {
	g := fixtureGateway()
	started := make(chan struct{}, 1)
	g.execute = func(ctx context.Context, _ Device, _, _ string) (string, error) {
		started <- struct{}{}
		<-ctx.Done()
		return "", ctx.Err()
	}
	done := make(chan job, 1)
	go func() {
		j, err := g.run(t.Context(), "rk3588", "system", "Agent")
		if err != nil {
			t.Error(err)
		}
		done <- j
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("task did not start")
	}
	// Device disappears -> running task must be stopped.
	g.discover = func(context.Context) ([]Device, error) { return nil, context.DeadlineExceeded }
	if err := g.refresh(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}
	select {
	case j := <-done:
		if j.Status != "stopped" {
			t.Fatalf("expected stopped status on disconnect, got %+v", j)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("running task was not stopped on disconnect")
	}

	// A new device reusing the same name and IP with a different ID must not inherit prior grants.
	g.discover = func(context.Context) ([]Device, error) {
		return []Device{{ID: "rk3588-new-identity", Name: "RK3588", OS: "Linux", IP: "100.64.0.11", Online: true}}, nil
	}
	g.execute = func(context.Context, Device, string, string) (string, error) {
		t.Fatal("new device inherited stale grant")
		return "", nil
	}
	if _, err := g.run(t.Context(), "rk3588-new-identity", "system", "Agent"); err == nil {
		t.Fatal("expected ungranted new device with reused name/IP to be rejected")
	}
}

func TestOfflineDeviceStopsRunningTask(t *testing.T) {
	g := fixtureGateway()
	started := make(chan struct{}, 1)
	g.execute = func(ctx context.Context, _ Device, _, _ string) (string, error) {
		started <- struct{}{}
		<-ctx.Done()
		return "", ctx.Err()
	}
	done := make(chan job, 1)
	go func() {
		j, err := g.run(t.Context(), "rk3588", "system", "Agent")
		if err != nil {
			t.Error(err)
		}
		done <- j
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("task did not start")
	}
	// Device stays in Headscale peer list, but transitions to online=false.
	g.discover = func(context.Context) ([]Device, error) {
		return []Device{
			{"rk3588", "RK3588", "Linux", "100.64.0.11", false},
			{"jetson", "Jetson", "Linux", "100.64.0.12", true},
		}, nil
	}
	if err := g.refresh(t.Context()); err != nil {
		t.Fatalf("unexpected refresh error: %v", err)
	}
	select {
	case j := <-done:
		if j.Status != "stopped" {
			t.Fatalf("expected stopped status when device goes offline, got %+v", j)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("running task was not stopped when device went offline")
	}
}
