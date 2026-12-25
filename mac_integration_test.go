package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMacLaunchAgentLifecycleAndOwnership(t *testing.T) {
	home := t.TempDir()
	exe := filepath.Join(home, "Applications", "AI Net.app", "Contents", "MacOS", "ainet")
	env := macEnv{home: home, exe: exe, lookPath: func(string) (string, error) { return "", exec.ErrNotFound }}

	if on, err := env.autostartEnabled(); err != nil || on {
		t.Fatalf("expected disabled initially: on=%v err=%v", on, err)
	}
	if err := env.enableAutostart(); err != nil {
		t.Fatalf("enableAutostart failed: %v", err)
	}
	if on, err := env.autostartEnabled(); err != nil || !on {
		t.Fatalf("expected enabled after install: on=%v err=%v", on, err)
	}
	data, err := os.ReadFile(env.launchAgentPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{macLaunchAgentMarker, macLaunchAgentLabel, exe, "<key>RunAtLoad</key>", "<string>Aqua</string>"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("plist missing %q:\n%s", want, data)
		}
	}
	// Idempotent second enable.
	if err := env.enableAutostart(); err != nil {
		t.Fatalf("second enableAutostart failed: %v", err)
	}
	if err := env.disableAutostart(); err != nil {
		t.Fatalf("disableAutostart failed: %v", err)
	}
	if _, err := os.Lstat(env.launchAgentPath()); !os.IsNotExist(err) {
		t.Fatalf("plist not removed: %v", err)
	}

	// Foreign LaunchAgent must never be overwritten or deleted.
	if err := os.MkdirAll(filepath.Dir(env.launchAgentPath()), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env.launchAgentPath(), []byte("<plist><dict><key>Label</key><string>foreign</string></dict></plist>"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := env.enableAutostart(); err == nil {
		t.Fatal("overwrote foreign LaunchAgent")
	}
	if err := env.disableAutostart(); err == nil {
		t.Fatal("removed foreign LaunchAgent")
	}
}

func TestMacCLILifecycleAndConflict(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Symlink creation on Windows may require developer mode/elevation; verify shell RC + Skill directly.
		home := t.TempDir()
		rc := filepath.Join(home, ".zshrc")
		if err := os.WriteFile(rc, []byte("# existing zshrc\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := changeShellRC(rc, true); err != nil {
			t.Fatal(err)
		}
		if err := changeShellRC(rc, true); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(rc)
		if err != nil || string(b) != "# existing zshrc\n"+macPathBlock {
			t.Fatalf("unexpected zshrc: %q err=%v", b, err)
		}
		if err := changeShellRC(rc, false); err != nil {
			t.Fatal(err)
		}
		b, err = os.ReadFile(rc)
		if err != nil || string(b) != "# existing zshrc\n" {
			t.Fatalf("zshrc not cleanly restored: %q err=%v", b, err)
		}
		return
	}

	home := t.TempDir()
	exe := filepath.Join(home, "Applications", "AI Net.app", "Contents", "MacOS", "ainet")
	if err := os.MkdirAll(filepath.Dir(exe), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("bin"), 0755); err != nil {
		t.Fatal(err)
	}
	env := macEnv{home: home, exe: exe, lookPath: func(string) (string, error) { return "", exec.ErrNotFound }}

	// Conflicting PATH binary must be preserved.
	conflictEnv := env
	conflictEnv.lookPath = func(string) (string, error) { return "/usr/local/bin/ainet", nil }
	if err := conflictEnv.installCLI(); err == nil {
		t.Fatal("ignored conflicting ainet in PATH")
	}

	// Normal install creates symlink and updates .zprofile + .zshrc idempotently.
	zprofile := filepath.Join(home, ".zprofile")
	zshrc := filepath.Join(home, ".zshrc")
	if err := os.WriteFile(zshrc, []byte("# custom\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := env.installCLI(); err != nil {
			t.Fatalf("installCLI failed: %v", err)
		}
	}
	if !env.cliLinked() {
		t.Fatal("cli symlink missing or wrong target")
	}
	for _, rc := range []string{zprofile, zshrc} {
		b, err := os.ReadFile(rc)
		if err != nil || !strings.Contains(string(b), macPathBlock) {
			t.Fatalf("%s missing PATH block: %q %v", rc, b, err)
		}
	}

	// Remove cleans symlink and exact PATH blocks without losing custom lines.
	if err := env.removeCLI(); err != nil {
		t.Fatalf("removeCLI failed: %v", err)
	}
	if _, err := os.Lstat(env.cliPath()); !os.IsNotExist(err) {
		t.Fatalf("cli symlink not removed: %v", err)
	}
	b, err := os.ReadFile(zshrc)
	if err != nil || string(b) != "# custom\n" {
		t.Fatalf("zshrc not cleanly restored: %q %v", b, err)
	}
}

func TestInstallSkillCrossPlatform(t *testing.T) {
	home := t.TempDir()
	if skillInstalledAt(home) {
		t.Fatal("skill reported installed before install")
	}
	dst, err := installSkillAt(home)
	if err != nil {
		t.Fatalf("installSkillAt failed: %v", err)
	}
	if !skillInstalledAt(home) {
		t.Fatal("skill not detected after install")
	}
	b, err := os.ReadFile(dst)
	if err != nil || !strings.Contains(string(b), "name: ainet-gateway") {
		t.Fatalf("unexpected skill content: %q %v", b, err)
	}
}

func TestMacSetupActionGuardAndWake(t *testing.T) {
	a := &application{addr: "127.0.0.1:17800", owner: "owner-secret"}
	// Safe no-op when node is nil.
	a.notifySystemWake()

	// Triggers wake channel on active node.
	wakeCh := make(chan string, 1)
	a.node = &link{wakeCh: wakeCh}
	a.notifySystemWake()
	select {
	case reason := <-wakeCh:
		if reason == "" {
			t.Fatal("notifySystemWake sent empty reason")
		}
	default:
		t.Fatal("notifySystemWake did not signal active link")
	}

	if runtime.GOOS != "darwin" {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:17800/setup", bytes.NewBufferString(`{"action":"mac-autostart-on"}`))
		req.Host = a.addr
		req.Header.Set("Authorization", "Bearer owner-secret")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("expected 409 for mac action on %s, got %d (%s)", runtime.GOOS, rec.Code, rec.Body.String())
		}
	}
}
