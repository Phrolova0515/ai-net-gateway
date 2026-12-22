package main

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCommandLifecycle(t *testing.T) {
	s, _, source := newServiceTest(t)
	t.Setenv("PATH", "/usr/bin:/bin")
	if err := s.install(profile{Role: "device", Name: "rm10"}, source); err != nil {
		t.Fatal(err)
	}
	rc := filepath.Join(s.home, ".bashrc")
	profilePath := filepath.Join(s.home, ".bash_profile")
	for _, path := range []string{rc, profilePath} {
		if err := os.WriteFile(path, []byte("# custom"), 0640); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := s.installCommand(); err != nil {
			t.Fatal(err)
		}
	}
	if target, err := os.Readlink(s.shortcut()); err != nil || target != s.exe {
		t.Fatal(target, err)
	}
	for _, path := range []string{rc, profilePath} {
		b, err := os.ReadFile(path)
		if err != nil || string(b) != "# custom"+pathBlock {
			t.Fatal(string(b), err)
		}
		if err = os.WriteFile(path, append(b, []byte("\n# later")...), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.uninstall(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(s.shortcut()); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, path := range []string{rc, profilePath} {
		b, err := os.ReadFile(path)
		if err != nil || string(b) != "# custom\n# later" {
			t.Fatal(string(b), err)
		}
	}
}

func TestCommandConflict(t *testing.T) {
	s, _, src := newServiceTest(t)
	t.Setenv("PATH", filepath.Dir(s.shortcut()))
	if err := writeExclusive(s.shortcut(), strings.NewReader("other"), 0700); err != nil {
		t.Fatal(err)
	}
	if s.installCommand() == nil {
		t.Fatal("accepted unrelated command")
	}
	if err := s.removeCommand(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(s.shortcut()); err != nil || string(b) != "other" {
		t.Fatal(string(b), err)
	}
	rc := filepath.Join(s.home, ".bashrc")
	if err := os.Symlink(src, rc); err != nil {
		t.Fatal(err)
	}
	if changePath(rc, true) == nil {
		t.Fatal("modified symlink")
	}
}

func TestLocalUpdateRollback(t *testing.T) {
	s, sys, src := newServiceTest(t)
	if err := s.install(profile{Role: "device", Name: "rm10"}, src); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("new"), 0700); err != nil {
		t.Fatal(err)
	}
	serveMenuStatus(t, s, sys.pid, &application{gateway: fixtureGateway()})
	sys.deny = "--user restart"
	if s.upgrade(serviceState{active: "active", pid: sys.pid}, src) == nil || !strings.Contains(strings.Join(sys.calls, " "), "--user restart") {
		t.Fatal("restart failure ignored")
	}
	if b, err := os.ReadFile(s.exe); err != nil || string(b) != "executable" {
		t.Fatal(string(b), err)
	}
	// Stopped upgrade must verify the new binary before deleting backup.
	sys.stopped = true
	sys.deny = "-version"
	if s.upgrade(serviceState{active: "inactive"}, src) == nil {
		t.Fatal("stopped upgrade accepted unverified binary")
	}
	if b, err := os.ReadFile(s.exe); err != nil || string(b) != "executable" {
		t.Fatalf("stopped upgrade did not roll back failed binary: %q %v", b, err)
	}
	sys.deny = ""
	if err := s.upgrade(serviceState{active: "inactive"}, src); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(s.exe); err != nil || string(b) != "new" {
		t.Fatal(string(b), err)
	}
	// Stopped upgrade must retain rollback backup until the service actually starts and confirms readiness.
	if !hasPendingRollback(s.exe) {
		t.Fatal("stopped upgrade deleted backup before service startup confirmation")
	}
	cleanupRollback(s.exe)
	if hasPendingRollback(s.exe) {
		t.Fatal("cleanupRollback did not retire verified backup")
	}
}

func TestStoppedUpgradeVersionPrecisionAndStartupRollback(t *testing.T) {
	origTimeout, origPoll, origAppVer := upgradeWaitTimeout, upgradePollInterval, appVersion
	upgradeWaitTimeout = 150 * time.Millisecond
	upgradePollInterval = 10 * time.Millisecond
	appVersion = "v0.2.1"
	defer func() {
		upgradeWaitTimeout = origTimeout
		upgradePollInterval = origPoll
		appVersion = origAppVer
	}()

	// Exact version parsing must NOT confuse v0.2.10 with v0.2.1.
	if got, ok := parseBinaryVersion("AI Net v0.2.10 (Phrolova0515/ai-net-gateway)\n"); !ok || got != "v0.2.10" {
		t.Fatalf("unexpected parseBinaryVersion: %q %v", got, ok)
	}

	home := t.TempDir()
	var mu sync.Mutex
	versionOut := "AI Net v0.2.10 (test)" // substring traps v0.2.1 if using strings.Contains
	activeState := "inactive"
	currentPID := 0
	servedVersion := "v0.2.0"
	restarts := 0
	ownerToken := "owner-secret"

	var srv *httptest.Server
	var svc userService
	writeInst := func(pid int) {
		inst := instance{Addr: srv.Listener.Addr().String(), Wake: "wake", Owner: ownerToken, PID: pid}
		if err := saveJSON(filepath.Join(svc.dir, "instance.json"), inst); err != nil {
			t.Fatal(err)
		}
	}

	runCmd := func(name string, args ...string) (string, error) {
		line := name + " " + strings.Join(args, " ")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case len(args) == 1 && args[0] == "-version":
			return versionOut, nil
		case strings.HasPrefix(line, "loginctl show-user "):
			return "yes", nil
		case strings.HasPrefix(line, "systemctl --user show "):
			return fmt.Sprintf("ActiveState=%s\nUnitFileState=enabled\nMainPID=%d", activeState, currentPID), nil
		case strings.HasPrefix(line, "systemctl --user restart "):
			restarts++
			if restarts == 1 {
				// New binary passed -version, but fails when started as a service!
				activeState = "failed"
				currentPID = 0
				return "", nil
			}
			// Rollback restart brings old service up.
			activeState = "active"
			currentPID = 500
			servedVersion = "v0.2.0"
			writeInst(currentPID)
			return "", nil
		}
		return "", nil
	}

	var err error
	svc, err = servicePaths(home, filepath.Join(home, ".config"), filepath.Join(home, ".config", "AI Net"), runCmd)
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(home, "download")
	if err := os.WriteFile(src, []byte("old-v0.2.0"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := svc.install(profile{Role: "device", Name: "rm10"}, src); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("new-v0.2.1"), 0700); err != nil {
		t.Fatal(err)
	}

	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ver := servedVersion
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(setup{Version: ver})
	}))
	defer srv.Close()

	// 1. Substring trap: v0.2.10 output must be rejected when expecting v0.2.1, rolling back immediately.
	if err := svc.upgrade(serviceState{active: "inactive"}, src); err == nil {
		t.Fatal("accepted v0.2.10 when expecting v0.2.1")
	}
	if b, err := os.ReadFile(svc.exe); err != nil || string(b) != "old-v0.2.0" {
		t.Fatalf("exe not restored after version mismatch: %q %v", b, err)
	}

	// 2. Exact version passes -version check while stopped -> backup MUST remain until service starts.
	mu.Lock()
	versionOut = "AI Net v0.2.1 (test)"
	mu.Unlock()
	if err := svc.upgrade(serviceState{active: "inactive"}, src); err != nil {
		t.Fatalf("stopped upgrade failed: %v", err)
	}
	if b, err := os.ReadFile(svc.exe); err != nil || string(b) != "new-v0.2.1" {
		t.Fatalf("unexpected exe after stopped upgrade: %q %v", b, err)
	}
	if !hasPendingRollback(svc.exe) {
		t.Fatal("expected rollback backup preserved after stopped upgrade")
	}

	// 3. Subsequent start fails -> startOrRestart automatically restores old-v0.2.0 and confirms recovery.
	err = svc.startOrRestart(serviceState{active: "inactive"})
	if err == nil || !strings.Contains(err.Error(), "已恢复原程序并确认旧服务恢复就绪") {
		t.Fatalf("expected automatic startup rollback error, got %v", err)
	}
	if b, err := os.ReadFile(svc.exe); err != nil || string(b) != "old-v0.2.0" {
		t.Fatalf("old binary not restored after startup failure: %q %v", b, err)
	}
	if hasPendingRollback(svc.exe) {
		t.Fatal("pending rollback dir should be retired after restore")
	}
}

func TestOnlineUpdateVerificationAndRollback(t *testing.T) {
	origTimeout, origPoll, origAppVer, origUpdater := upgradeWaitTimeout, upgradePollInterval, appVersion, linuxUpdater
	upgradeWaitTimeout = 150 * time.Millisecond
	upgradePollInterval = 10 * time.Millisecond
	appVersion = "v0.2.0"
	defer func() {
		upgradeWaitTimeout = origTimeout
		upgradePollInterval = origPoll
		appVersion = origAppVer
		linuxUpdater = origUpdater
	}()

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	asset := releaseAssetName("linux", runtime.GOARCH)
	newPayload := []byte("new-v0.3.0-binary")
	sum := sha256.Sum256(newPayload)
	sumsText := hex.EncodeToString(sum[:]) + "  " + asset + "\n"
	sigBytes := ed25519.Sign(priv, []byte("owner/repo\nv0.3.0\n"+sumsText))

	releaseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host + "/"
		switch r.URL.Path {
		case "/repos/owner/repo/releases/latest":
			json.NewEncoder(w).Encode(githubRelease{
				TagName: "v0.3.0",
				Assets: []releaseAsset{
					{ID: 1, Name: asset, BrowserDownloadURL: base + asset},
					{ID: 2, Name: checksumAssetName, BrowserDownloadURL: base + checksumAssetName},
					{ID: 3, Name: signatureAssetName, BrowserDownloadURL: base + signatureAssetName},
				},
			})
		case "/" + asset:
			w.Write(newPayload)
		case "/" + checksumAssetName:
			w.Write([]byte(sumsText))
		case "/" + signatureAssetName:
			w.Write(sigBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer releaseSrv.Close()

	linuxUpdater = func() updater {
		return updater{
			api:       releaseSrv.URL,
			repo:      "owner/repo",
			current:   appVersion,
			osName:    "linux",
			arch:      runtime.GOARCH,
			publicKey: pub,
		}
	}

	type scenario struct {
		busy            bool
		name            string
		failFirstStart  bool
		postRestartSt   string // "active", "failed"
		writeInstance   bool
		newVersion      string
		rollbackFails   bool
		wantErr         bool
		wantErrContains string
		wantExe         string
	}
	cases := []scenario{
		{name: "busy_manager", busy: true, wantErr: true, wantErrContains: "终端会话", wantExe: "executable"},
		{
			name:          "success_target_version",
			postRestartSt: "active",
			writeInstance: true,
			newVersion:    "v0.3.0",
			wantErr:       false,
			wantExe:       "new-v0.3.0-binary",
		},
		{
			name:            "restart_failure",
			failFirstStart:  true,
			postRestartSt:   "active",
			writeInstance:   true,
			newVersion:      "v0.3.0",
			wantErr:         true,
			wantErrContains: "确认旧服务恢复就绪",
			wantExe:         "executable",
		},
		{
			name:            "immediate_exit",
			postRestartSt:   "failed",
			writeInstance:   false,
			newVersion:      "v0.3.0",
			wantErr:         true,
			wantErrContains: "确认旧服务恢复就绪",
			wantExe:         "executable",
		},
		{
			name:            "readiness_timeout",
			postRestartSt:   "active",
			writeInstance:   false,
			newVersion:      "v0.3.0",
			wantErr:         true,
			wantErrContains: "确认旧服务恢复就绪",
			wantExe:         "executable",
		},
		{
			name:            "version_mismatch_against_target_not_menu_appVersion",
			postRestartSt:   "active",
			writeInstance:   true,
			newVersion:      "v0.2.0", // matches menu appVersion, NOT target v0.3.0!
			wantErr:         true,
			wantErrContains: "确认旧服务恢复就绪",
			wantExe:         "executable",
		},
		{
			name:            "rollback_recovery_unconfirmed",
			postRestartSt:   "failed",
			writeInstance:   false,
			newVersion:      "v0.3.0",
			rollbackFails:   true,
			wantErr:         true,
			wantErrContains: "未能确认旧服务恢复就绪",
			wantExe:         "executable",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			var mu sync.Mutex
			activeState := "active"
			currentPID := 100
			servedVersion := "v0.2.0"
			restarts := 0
			statusRequests := 0
			ownerToken := "owner-secret"

			var srv *httptest.Server
			var svc userService
			writeInst := func(pid int) {
				inst := instance{Addr: srv.Listener.Addr().String(), Wake: "wake", Owner: ownerToken, PID: pid}
				if err := saveJSON(filepath.Join(svc.dir, "instance.json"), inst); err != nil {
					t.Fatal(err)
				}
			}

			runCmd := func(name string, args ...string) (string, error) {
				line := name + " " + strings.Join(args, " ")
				mu.Lock()
				defer mu.Unlock()
				switch {
				case strings.HasPrefix(line, "loginctl show-user "):
					return "yes", nil
				case strings.HasPrefix(line, "systemctl --user show "):
					return fmt.Sprintf("ActiveState=%s\nUnitFileState=enabled\nMainPID=%d", activeState, currentPID), nil
				case strings.HasPrefix(line, "systemctl --user restart "):
					restarts++
					if restarts == 1 {
						if tc.failFirstStart {
							return "", errors.New("restart failed")
						}
						currentPID = 200
						activeState = tc.postRestartSt
						servedVersion = tc.newVersion
						if tc.writeInstance {
							writeInst(currentPID)
						}
						return "", nil
					}
					// Rollback restart: restore old running process serving v0.2.0 (or fail recovery if tested).
					if tc.rollbackFails {
						currentPID = 0
						activeState = "failed"
						return "", nil
					}
					currentPID = 300
					activeState = "active"
					servedVersion = "v0.2.0"
					writeInst(currentPID)
					return "", nil
				}
				return "", nil
			}

			var err error
			svc, err = servicePaths(home, filepath.Join(home, ".config"), filepath.Join(home, ".config", "AI Net"), runCmd)
			if err != nil {
				t.Fatal(err)
			}
			src := filepath.Join(home, "download")
			if err := os.WriteFile(src, []byte("executable"), 0700); err != nil {
				t.Fatal(err)
			}
			p := profile{Role: "device", Name: "rm10", Control: "https://192.0.2.1:8443", SSH: true}
			if err := svc.install(p, src); err != nil {
				t.Fatal(err)
			}
			pairPath := filepath.Join(svc.dir, "pairings.json")
			if err := os.WriteFile(pairPath, []byte(`{"id":"mgr-1"}`), 0600); err != nil {
				t.Fatal(err)
			}

			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var q edit
				if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
					http.Error(w, "bad json", 400)
					return
				}
				mu.Lock()
				ver := servedVersion
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch q.Action {
				case "status":
					mu.Lock()
					statusRequests++
					busy := tc.busy && statusRequests > 1 // task started during download
					mu.Unlock()
					json.NewEncoder(w).Encode(setup{Version: ver, UpdateGuard: true, Busy: busy})
				default:
					http.Error(w, "service mode forbids direct update", 409)
				}
			}))
			defer srv.Close()
			writeInst(currentPID)

			var out bytes.Buffer
			m := consoleMenu{svc, bufio.NewScanner(strings.NewReader("1\n")), &out, src}
			err = m.update(serviceState{active: "active", pid: 100})
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.name, err)
			}
			if tc.wantErrContains != "" && !strings.Contains(err.Error(), tc.wantErrContains) {
				t.Fatalf("error %q missing expected %q", err, tc.wantErrContains)
			}

			if tc.busy && restarts != 0 {
				t.Fatal("restarted a busy manager")
			}
			// Verify executable content matches expected (either upgraded or rolled back).
			guard, e := os.Stat(svc.exe + ".guard")
			if e != nil {
				t.Fatal(e)
			}
			current, e := os.Stat(svc.exe)
			if e != nil || !os.SameFile(guard, current) {
				t.Fatalf("guard must track the confirmed executable: %v", e)
			}
			if b, err := os.ReadFile(svc.exe); err != nil || string(b) != tc.wantExe {
				t.Fatalf("exe content = %q (err=%v), want %q", b, err, tc.wantExe)
			}
			// Verify profile and node pairing files are intact.
			var gotProfile profile
			if err := loadJSON(filepath.Join(svc.dir, "profile.json"), &gotProfile); err != nil || gotProfile != p {
				t.Fatalf("profile altered: %+v %v", gotProfile, err)
			}
			if b, err := os.ReadFile(pairPath); err != nil || string(b) != `{"id":"mgr-1"}` {
				t.Fatalf("pairings altered: %q %v", b, err)
			}
			// Verify no stray .upgrade-* directories remain.
			entries, err := os.ReadDir(filepath.Dir(svc.exe))
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), ".upgrade-") {
					t.Fatalf("backup dir left behind: %s", e.Name())
				}
			}
			// On rollback, verify the restored old service responds again with old version (unless rollback failure was injected).
			if tc.wantErr && !tc.rollbackFails {
				st, err := svc.state()
				if err != nil || st.active != "active" {
					t.Fatalf("restored service not active: %+v %v", st, err)
				}
				c, err := svc.session(st)
				if err != nil {
					t.Fatalf("restored session unavailable: %v", err)
				}
				d, err := c.status()
				if err != nil || d.Version != "v0.2.0" {
					t.Fatalf("restored service status invalid: %+v %v", d, err)
				}
			}
		})
	}
}

func TestUpgradeRestoreFailureReportsBackupPath(t *testing.T) {
	s, sys, src := newServiceTest(t)
	if err := s.install(profile{Role: "device", Name: "rm10"}, src); err != nil {
		t.Fatal(err)
	}
	sys.deny = "--user restart"
	var backupPath string
	tmp := filepath.Join(filepath.Dir(s.exe), ".broken-new")
	if err := os.WriteFile(tmp, []byte("broken-new"), 0700); err != nil {
		t.Fatal(err)
	}
	rec, err := stageRollback(s.exe, tmp, "v0.2.0", "v0.3.0")
	if err != nil {
		t.Fatal(err)
	}
	err = s.restartPending(serviceState{active: "active", pid: 42}, rec,
		func(from, _ string) error {
			backupPath = from
			return errors.New("injected restore error")
		},
	)
	if err == nil {
		t.Fatal("expected error when both restart and restore fail")
	}
	if backupPath == "" || !strings.Contains(err.Error(), backupPath) || !strings.Contains(err.Error(), "injected restore error") {
		t.Fatalf("error missing backup path or restore reason: %v (backup=%q)", err, backupPath)
	}
	if b, err := os.ReadFile(backupPath); err != nil || string(b) != "executable" {
		t.Fatalf("backup binary missing or corrupted at %s: %q %v", backupPath, b, err)
	}
}
