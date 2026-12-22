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
