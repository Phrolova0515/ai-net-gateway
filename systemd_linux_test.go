package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// After a successful update the fixture binary also runs the real guard hooks.
func TestMain(m *testing.M) {
	if os.Getenv("AINET_GUARD_FIXTURE") == "1" && len(os.Args) == 2 && strings.HasPrefix(os.Args[1], "-guard-") {
		main()
		return
	}
	os.Exit(m.Run())
}

// This fixture is a standalone local status server. It never joins a network.
func TestGuardFixture(t *testing.T) {
	if os.Getenv("AINET_GUARD_FIXTURE") != "1" {
		t.Skip("systemd test helper")
	}
	if os.Remove(filepath.Join(os.Getenv("AINET_HOME"), "slow-start")) == nil {
		time.Sleep(13 * time.Second)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := &application{addr: ln.Addr().String(), owner: "fixture", serviceMode: true}
	if err = saveJSON(filepath.Join(os.Getenv("AINET_HOME"), "instance.json"), instance{Addr: a.addr, PID: os.Getpid(), Wake: "test", Owner: a.owner}); err != nil {
		t.Fatal(err)
	}
	t.Fatal(http.Serve(ln, a))
}

// Set AINET_TEST_GUARD to a Linux AI Net binary to run against a disposable
// systemd user unit. No user login, Headscale or SSH credentials are needed.
func TestSystemdStartupGuard(t *testing.T) {
	binary := os.Getenv("AINET_TEST_GUARD")
	if binary == "" {
		t.Skip("requires a systemd user manager and AINET_TEST_GUARD")
	}
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if !filepath.IsAbs(runtimeDir) {
		t.Fatal("missing XDG_RUNTIME_DIR")
	}
	dir := t.TempDir()
	unit := fmt.Sprintf("ainet-test-%d.service", os.Getpid())
	s := userService{dir: dir, exe: filepath.Join(dir, "ainet"), unit: filepath.Join(runtimeDir, "systemd/user", unit), run: runSystem}
	manager := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("systemctl %v: %s %v", args, out, err)
		}
		return strings.TrimSpace(string(out))
	}
	copyBin := func(src, dst string) {
		f, err := os.Open(src)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err = writeExclusive(dst, f, 0700); err != nil {
			t.Fatal(err)
		}
	}
	copyBin(binary, s.exe+".guard")
	testExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	copyBin(testExe, s.exe)
	data := strings.ReplaceAll(string(s.unitData()), "%h/.local/share/ai-net/ainet", s.exe)
	data = strings.Replace(data, " -service", " -test.run=^TestGuardFixture", 1)
	data = strings.Replace(data, "RestartSec=10s", "RestartSec=250ms", 1)
	dropIn := strings.ReplaceAll(guardUnit, "%h/.local/share/ai-net/ainet", s.exe) + "Environment=AINET_GUARD_FIXTURE=1\n"
	if err = writeExclusive(s.unit, strings.NewReader(data), 0600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		exec.Command("systemctl", "--user", "stop", unit).Run()
		exec.Command("systemctl", "--user", "reset-failed", unit).Run()
		os.Remove(s.unit)
		manager("daemon-reload")
	}()
	if err = writeExclusive(s.guardUnitPath(), strings.NewReader(dropIn), 0600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(filepath.Dir(s.guardUnitPath()))
	defer os.Remove(s.guardUnitPath())
	manager("daemon-reload")
	s.run = func(name string, args ...string) (string, error) {
		for i, v := range args {
			if v == serviceName {
				args[i] = unit
			}
		}
		return runSystem(name, args...)
	}
	for _, scenario := range []string{"exit", "clean-exit", "wrong-version", "success", "slow-start"} {
		wantSuccess := scenario == "success" || scenario == "slow-start"
		previousGuard, err := os.Stat(s.exe + ".guard")
		if err != nil {
			t.Fatal(err)
		}
		if scenario == "slow-start" {
			if err := os.WriteFile(filepath.Join(dir, scenario), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		next := filepath.Join(dir, "next")
		version := appVersion
		switch scenario {
		case "exit", "clean-exit":
			code := "7"
			if scenario == "clean-exit" {
				code = "0"
			}
			if err := os.WriteFile(next, []byte("#!/bin/sh\nexit "+code+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
		default:
			copyBin(testExe, next)
			if scenario == "wrong-version" {
				version = "v9.9.9"
			}
		}
		original, err := os.Stat(s.exe)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = stageRollback(s.exe, next, appVersion, version); err != nil {
			t.Fatal(err)
		}
		manager("start", "--no-block", unit)
		deadline := time.Now().Add(25 * time.Second)
		for {
			state := manager("show", unit, "--property=ActiveState", "--value")
			if state == "active" {
				if _, err = os.Stat(rollbackMarker(s.exe)); os.IsNotExist(err) {
					count := manager("show", unit, "--property=NRestarts", "--value")
					if (count == "0") != wantSuccess {
						t.Fatalf("%s: unexpected restarts %s", scenario, count)
					}
					current, e := os.Stat(s.exe)
					if e != nil || os.SameFile(original, current) == wantSuccess {
						t.Fatal("unexpected service binary", scenario, e)
					}
					guard, e := os.Stat(s.exe + ".guard")
					if e != nil || wantSuccess && !os.SameFile(current, guard) || !wantSuccess && !os.SameFile(previousGuard, guard) {
						t.Fatal("unexpected guard binary", scenario, e)
					}
					if e = s.waitForVersion(0, appVersion); e != nil {
						t.Fatal(e)
					}
					t.Logf("%s: active, restart count %s", scenario, count)
					break
				}
			}
			if time.Now().After(deadline) {
				logs, _ := exec.Command("journalctl", "--user", "-u", unit, "--no-pager", "-n", "15").CombinedOutput()
				t.Fatalf("%s: %s %s", scenario, state, logs)
			}
			time.Sleep(100 * time.Millisecond)
		}
		if scenario == "success" {
			st, e := s.state()
			if e != nil {
				t.Fatal(e)
			}
			if e = os.WriteFile(next, []byte("#!/bin/sh\nexit 7\n"), 0700); e != nil {
				t.Fatal(e)
			}
			rec, e := stageRollback(s.exe, next, appVersion, "broken")
			if e != nil {
				t.Fatal(e)
			}
			err = s.restartPending(st, rec, os.Rename)
			if err == nil || !strings.Contains(err.Error(), "确认旧服务恢复就绪") {
				t.Fatalf("live rollback: %v", err)
			}
			t.Log("live upgrade failed and old service confirmed ready")
		}
		manager("stop", unit)
	}
}
