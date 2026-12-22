package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func hasPendingRollback(exe string) bool {
	rec, err := pendingRecord(exe)
	return err == nil && rec.After != "" && matchesBinary(exe, rec.After) && matchesBinary(filepath.Join(exe+".ainet-rollback", "previous"), rec.Before)
}

func serveMenuStatus(t *testing.T, s userService, pid int, a *application) {
	t.Helper()
	srv := httptest.NewUnstartedServer(a)
	a.serviceMode = true
	a.owner = "test-owner"
	a.addr = srv.Listener.Addr().String()
	srv.Start()
	t.Cleanup(srv.Close)
	if err := saveJSON(filepath.Join(s.dir, "instance.json"), instance{PID: pid, Addr: a.addr, Owner: a.owner, Wake: "test"}); err != nil {
		t.Fatal(err)
	}
}

func TestServiceWorkExclusion(t *testing.T) {
	s, sys, src := newServiceTest(t)
	if err := s.install(profile{Role: "manager", Name: "manager"}, src); err != nil {
		t.Fatal(err)
	}
	gate := serviceGate(s.dir)
	g := fixtureGateway()
	g.gate = gate
	g.running["rm10"] = func() {}
	serveMenuStatus(t, s, sys.pid, &application{gateway: g})
	st := serviceState{active: "active", pid: sys.pid}
	if err := s.upgrade(st, src); err == nil || !strings.Contains(err.Error(), "终端会话") {
		t.Fatalf("busy manager: %v", err)
	}
	g.mu.Lock()
	delete(g.running, "rm10")
	g.mu.Unlock()
	end1, err := gate.enter()
	if err != nil {
		t.Fatal(err)
	}
	end2, err := gate.enter()
	if err != nil {
		t.Fatal(err)
	}
	end1()
	if err := s.upgrade(st, src); err == nil {
		t.Fatal("allowed update with active session")
	}
	end2()
	release, err := gate.acquire(true)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err = gate.acquire(true); err == nil {
		t.Fatal("concurrent update")
	}
	if _, err = g.run(t.Context(), "rm10", "system", "Agent"); err == nil || !strings.Contains(err.Error(), "正在更新") {
		t.Fatal("job was not gated", err)
	}
	if _, err = gate.enter(); err == nil {
		t.Fatal("terminal was not gated")
	}
	if strings.Contains(strings.Join(sys.calls, " "), "--user restart") {
		t.Fatal("busy update reached restart")
	}
}

func TestStoppedUpgradeRejectsWrongRunningVersion(t *testing.T) {
	s, sys, src := newServiceTest(t)
	if err := s.install(profile{Role: "device", Name: "rm10"}, src); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("new"), 0700); err != nil {
		t.Fatal(err)
	}
	rec, err := stageRollback(s.exe, src, appVersion, "v9.9.9")
	if err != nil {
		t.Fatal(err)
	}
	serveMenuStatus(t, s, sys.pid, &application{})
	restarts := 0
	s.run = func(name string, args ...string) (string, error) {
		if len(args) > 1 && args[1] == "restart" {
			restarts++
			if restarts == 2 {
				sys.pid++
				serveMenuStatus(t, s, sys.pid, &application{})
			}
		}
		return sys.run(name, args...)
	}
	err = s.startOrRestart(serviceState{active: "inactive"})
	if err == nil || !strings.Contains(err.Error(), "版本不符") || !strings.Contains(err.Error(), "确认旧服务恢复就绪") || restarts != 2 || !matchesBinary(s.exe, rec.Before) {
		t.Fatal(err, restarts)
	}
}

func TestGuardLifecycle(t *testing.T) {
	s, _, src := newServiceTest(t)
	if err := s.install(profile{Role: "device", Name: "rm10"}, src); err != nil {
		t.Fatal(err)
	}
	if err := s.removeGuard(); err != nil {
		t.Fatal(err)
	}
	if err := s.ensureGuard(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("new"), 0700); err != nil {
		t.Fatal(err)
	}
	rec, err := stageRollback(s.exe, src, "old", "new")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.guard("-guard-recover", "old-invocation", 0); err != nil || !hasPendingRollback(s.exe) {
		t.Fatal("old stop consumed backup", err)
	}
	if err = s.guard("-guard-arm", "boot", 0); err != nil {
		t.Fatal(err)
	}
	if err = s.guard("-guard-check", "boot", 0); err == nil || !hasPendingRollback(s.exe) {
		t.Fatal("accepted missing PID")
	}
	prev := upgradeWaitTimeout
	upgradeWaitTimeout = time.Millisecond
	defer func() { upgradeWaitTimeout = prev }()
	if err = s.guard("-guard-check", "boot", os.Getpid()); err == nil || !hasPendingRollback(s.exe) {
		t.Fatal("unresponsive service lost backup")
	}
	if err = s.guard("-guard-recover", "boot", 0); err == nil || !matchesBinary(s.exe, rec.Before) {
		t.Fatal("no recovery", err)
	}
	if _, err = os.Stat(rollbackMarker(s.exe)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestGuardRefresh(t *testing.T) {
	s, _, src := newServiceTest(t)
	if err := s.install(profile{Role: "device", Name: "rm10"}, src); err != nil {
		t.Fatal(err)
	}
	guard := s.exe + ".guard"
	for _, v := range []string{"first", "second"} {
		if err := os.WriteFile(src, []byte(v), 0700); err != nil {
			t.Fatal(err)
		}
		rec, err := stageRollback(s.exe, src, "old", v)
		if err != nil {
			t.Fatal(err)
		}
		if !matchesBinary(guard, rec.Before) {
			t.Fatal("guard changed during staging")
		}
		if err = s.guard("-guard-arm", v, 0); err != nil {
			t.Fatal(err)
		}
		if !matchesBinary(guard, rec.Before) {
			t.Fatal("guard changed before confirmation")
		}
		if v == "first" {
			if err = s.guard("-guard-recover", v, 0); err == nil || !matchesBinary(guard, rec.Before) {
				t.Fatal("rollback replaced guard", err)
			}
			continue
		}
		for range 2 {
			if err = s.confirmUpgrade(rec); err != nil {
				t.Fatal(err)
			}
			exe, e := os.Stat(s.exe)
			if e != nil {
				t.Fatal(e)
			}
			g, e := os.Stat(guard)
			if e != nil || !os.SameFile(exe, g) {
				t.Fatal("guard not refreshed", e)
			}
		}
		if _, e := os.Stat(s.exe + ".ainet-rollback"); !os.IsNotExist(e) {
			t.Fatal("rollback not retired")
		}
	}
}

func TestInterruptedAndRepeatedUpgrade(t *testing.T) {
	for _, scenario := range []string{"before-swap", "during-restore", "repeated"} {
		t.Run(scenario, func(t *testing.T) {
			s, _, src := newServiceTest(t)
			if err := s.install(profile{Role: "device", Name: "rm10"}, src); err != nil {
				t.Fatal(err)
			}
			stage := func(version string) rollbackRecord {
				t.Helper()
				if err := os.WriteFile(src, []byte(version), 0700); err != nil {
					t.Fatal(err)
				}
				rec, err := stageRollback(s.exe, src, "old", version)
				if err != nil {
					t.Fatal(err)
				}
				return rec
			}
			rec := stage("candidate")
			backup := filepath.Join(s.exe+".ainet-rollback", "previous")
			switch scenario {
			case "before-swap":
				if err := os.Remove(s.exe); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(backup, s.exe); err != nil {
					t.Fatal(err)
				}
			case "during-restore":
				if err := os.Rename(backup, s.exe); err != nil {
					t.Fatal(err)
				}
			case "repeated":
				second := stage("second")
				if second.Before != rec.Before || second.Version != "second" {
					t.Fatal("lost prior version")
				}
			}
			err := s.guard("-guard-arm", "boot", 0)
			if err != nil {
				t.Fatalf("unexpected pre-start result: %v", err)
			}
			if scenario == "repeated" {
				if err = s.guard("-guard-recover", "boot", 0); err == nil {
					t.Fatal("expected retry")
				}
			}
			if !matchesBinary(s.exe, rec.Before) {
				t.Fatal("original binary not restored")
			}
			if _, err = os.Stat(s.exe + ".ainet-rollback"); !os.IsNotExist(err) {
				t.Fatal("leftover recovery state", err)
			}
		})
	}
}

func TestGuardPreservesManualReplacement(t *testing.T) {
	for _, phase := range []string{"before-arm", "after-arm", "menu"} {
		t.Run(phase, func(t *testing.T) {
			s, _, src := newServiceTest(t)
			if err := s.install(profile{Role: "device", Name: "rm10"}, src); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(src, []byte("candidate"), 0700); err != nil {
				t.Fatal(err)
			}
			rec, err := stageRollback(s.exe, src, "old", "candidate")
			if err != nil {
				t.Fatal(err)
			}
			if phase == "after-arm" {
				if err := s.guard("-guard-arm", "boot", 0); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(src, []byte("manual"), 0700); err != nil {
				t.Fatal(err)
			}
			if err = os.Rename(src, s.exe); err != nil {
				t.Fatal(err)
			}
			if phase == "before-arm" {
				if err = s.guard("-guard-arm", "boot", 0); err == nil {
					t.Fatal("unexpected candidate accepted")
				}
				if got, e := pendingRecord(s.exe); e != nil || got != rec {
					t.Error("record changed before validation", got, e)
				}
			}
			if phase == "menu" {
				if err = restorePending(s.exe, rec, os.Rename); err == nil {
					t.Error("menu accepted foreign executable")
				}
			} else {
				_ = s.guard("-guard-recover", "boot", 0)
			}
			if data, err := os.ReadFile(s.exe); err != nil || string(data) != "manual" {
				t.Error("manual replacement overwritten", err)
			}
			if !matchesBinary(filepath.Join(s.exe+".ainet-rollback", "previous"), rec.Before) {
				t.Fatal("lost backup")
			}
		})
	}
}

func TestUpdatePreflight(t *testing.T) {
	var requests atomic.Int32
	releases := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); http.NotFound(w, r) }))
	defer releases.Close()
	previous := linuxUpdater
	defer func() { linuxUpdater = previous }()
	linuxUpdater = func() updater { return updater{api: releases.URL, repo: "owner/repo"} }
	for _, tc := range []struct {
		name   string
		status setup
		reason string
	}{
		{"legacy", setup{Version: "v0.2.0"}, "旧服务"},
		{"busy", setup{Version: "v0.2.1", UpdateGuard: true, Busy: true}, "终端会话"},
		{"forwarding", setup{Version: "v0.2.1", UpdateGuard: true}, "终端会话"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, sys, src := newServiceTest(t)
			if err := s.install(profile{Role: "manager", Name: "manager"}, src); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(src, []byte("candidate"), 0700); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(tc.status) }))
			defer srv.Close()
			if err := saveJSON(filepath.Join(s.dir, "instance.json"), instance{Addr: srv.Listener.Addr().String(), PID: sys.pid, Owner: "owner", Wake: "wake"}); err != nil {
				t.Fatal(err)
			}
			if tc.name == "forwarding" {
				release, err := serviceGate(s.dir).enter()
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			}
			for _, option := range []string{"7", "9"} {
				var out bytes.Buffer
				m := consoleMenu{s, bufio.NewScanner(strings.NewReader("0\n")), &out, src}
				err := m.action(option, serviceState{active: "active", pid: sys.pid}, profile{})
				if err == nil || !strings.Contains(err.Error(), tc.reason) || out.Len() != 0 {
					t.Errorf("option %s: %v, output %q", option, err, out.String())
				}
			}
			if requests.Load() != 0 {
				t.Error("unexpected release requests", requests.Load())
			}
		})
	}
}
