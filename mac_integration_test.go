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

func writeFakeMacBundle(t *testing.T, appDir, bundleID string) string {
	t.Helper()
	exe := filepath.Join(appDir, macExecutable)
	if err := os.MkdirAll(filepath.Dir(exe), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if bundleID != "" {
		plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>` + bundleID + `</string>
</dict></plist>`
		if err := os.WriteFile(filepath.Join(appDir, macPlist), []byte(plist), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return exe
}

func TestMacLaunchAgentLifecycleAndOwnership(t *testing.T) {
	home := t.TempDir()
	exeA := filepath.Join(home, "Applications", "AI Net.app", "Contents", "MacOS", "ainet")
	exeB := filepath.Join(home, "Downloads", "AI Net.app", "Contents", "MacOS", "ainet")
	envA := macEnv{home: home, exe: exeA, lookPath: func(string) (string, error) { return "", exec.ErrNotFound }}
	envB := macEnv{home: home, exe: exeB, lookPath: func(string) (string, error) { return "", exec.ErrNotFound }}

	if state, _, err := envA.autostartState(); err != nil || state != "disabled" {
		t.Fatalf("expected disabled initially: state=%q err=%v", state, err)
	}
	if err := envA.enableAutostart(); err != nil {
		t.Fatalf("enableAutostart failed: %v", err)
	}
	if state, target, err := envA.autostartState(); err != nil || state != "enabled" || target != exeA {
		t.Fatalf("expected enabled for A: state=%q target=%q err=%v", state, target, err)
	}
	data, err := os.ReadFile(envA.launchAgentPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{macLaunchAgentMarker, macLaunchAgentLabel, exeA, "<key>RunAtLoad</key>", "<string>Aqua</string>"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("plist missing %q:\n%s", want, data)
		}
	}

	// Moved app (Path B) must distinguish stale managed plist from disabled, and allow both repair and removal.
	if state, target, err := envB.autostartState(); err != nil || state != "stale" || target != exeA {
		t.Fatalf("expected stale for moved app B: state=%q target=%q err=%v", state, target, err)
	}
	stB := envB.status()
	if stB.Autostart || stB.AutostartState != "stale" || stB.AutostartTarget != exeA {
		t.Fatalf("unexpected status for moved app B: %+v", stB)
	}
	// Repair from Path B updates plist to exeB.
	if err := envB.enableAutostart(); err != nil {
		t.Fatalf("repair enableAutostart from B failed: %v", err)
	}
	if state, target, err := envB.autostartState(); err != nil || state != "enabled" || target != exeB {
		t.Fatalf("expected enabled for B after repair: state=%q target=%q err=%v", state, target, err)
	}
	// Disable from Path A (when plist points to B) still cleanly removes managed stale plist.
	if err := envA.disableAutostart(); err != nil {
		t.Fatalf("disableAutostart for stale managed plist failed: %v", err)
	}
	if _, err := os.Lstat(envA.launchAgentPath()); !os.IsNotExist(err) {
		t.Fatalf("plist not removed: %v", err)
	}

	// Foreign LaunchAgent must report conflict and never be overwritten or deleted.
	if err := os.MkdirAll(filepath.Dir(envA.launchAgentPath()), 0755); err != nil {
		t.Fatal(err)
	}
	foreign := []byte("<plist><dict><key>Label</key><string>foreign</string></dict></plist>")
	if err := os.WriteFile(envA.launchAgentPath(), foreign, 0644); err != nil {
		t.Fatal(err)
	}
	if state, _, err := envA.autostartState(); err == nil || state != "conflict" {
		t.Fatalf("expected conflict for foreign plist: state=%q err=%v", state, err)
	}
	if err := envA.enableAutostart(); err == nil {
		t.Fatal("overwrote foreign LaunchAgent")
	}
	if err := envA.disableAutostart(); err == nil {
		t.Fatal("removed foreign LaunchAgent")
	}
	after, err := os.ReadFile(envA.launchAgentPath())
	if err != nil || !bytes.Equal(after, foreign) {
		t.Fatalf("foreign LaunchAgent content altered: %q %v", after, err)
	}
}

func TestMacCLILifecycleAndConflict(t *testing.T) {
	if runtime.GOOS == "windows" {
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

	// 1. Fresh home directory: install creates zsh + bash RC files, idempotent repeat, clean remove.
	home := t.TempDir()
	appA := filepath.Join(home, "Applications", "AI Net.app")
	exeA := writeFakeMacBundle(t, appA, macBundleID)
	env := macEnv{home: home, exe: exeA, lookPath: func(string) (string, error) { return "", exec.ErrNotFound }}

	// Conflicting PATH binary must be preserved.
	conflictEnv := env
	conflictEnv.lookPath = func(string) (string, error) { return "/usr/local/bin/ainet", nil }
	if err := conflictEnv.installCLI(); err == nil {
		t.Fatal("ignored conflicting ainet in PATH")
	}

	for range 2 {
		if err := env.installCLI(); err != nil {
			t.Fatalf("installCLI failed: %v", err)
		}
	}
	st := env.status()
	if !st.CLIInstalled || st.CLIState != "installed" {
		t.Fatalf("expected CLI installed, got %+v", st)
	}
	for _, name := range []string{".zprofile", ".zshrc", ".bash_profile", ".bashrc"} {
		b, err := os.ReadFile(filepath.Join(home, name))
		if err != nil || !strings.Contains(string(b), macPathBlock) {
			t.Fatalf("%s missing PATH block: %q %v", name, b, err)
		}
	}

	// 2. Replacing an owned symlink when app moves must preserve pre-existing .ainet-link-tmp regular file.
	sentinelTmp := filepath.Join(home, ".local", "bin", ".ainet-link-tmp")
	if err := os.WriteFile(sentinelTmp, []byte("keep-me"), 0644); err != nil {
		t.Fatal(err)
	}
	appB := filepath.Join(home, "Moved", "AI Net.app")
	exeB := writeFakeMacBundle(t, appB, macBundleID)
	envB := macEnv{home: home, exe: exeB, lookPath: func(string) (string, error) { return "", exec.ErrNotFound }}
	if stB := envB.status(); stB.CLIInstalled || stB.CLIState != "stale" || stB.CLITarget != exeA {
		t.Fatalf("expected stale CLI for moved app, got %+v", stB)
	}
	if err := envB.installCLI(); err != nil {
		t.Fatalf("installCLI update to moved app failed: %v", err)
	}
	gotSentinel, err := os.ReadFile(sentinelTmp)
	if err != nil || string(gotSentinel) != "keep-me" {
		t.Fatalf(".ainet-link-tmp sentinel was touched: %q %v", gotSentinel, err)
	}
	if err := envB.removeCLI(); err != nil {
		t.Fatalf("removeCLI failed: %v", err)
	}
	if _, err := os.Lstat(envB.cliPath()); !os.IsNotExist(err) {
		t.Fatalf("cli symlink not removed: %v", err)
	}

	// 3. Foreign Else.app/Contents/MacOS/ainet symlink must never be overwritten or deleted.
	homeForeign := t.TempDir()
	exeMine := writeFakeMacBundle(t, filepath.Join(homeForeign, "Applications", "AI Net.app"), macBundleID)
	exeElse := writeFakeMacBundle(t, filepath.Join(homeForeign, "Applications", "Else.app"), "com.other.else")
	envForeign := macEnv{home: homeForeign, exe: exeMine, lookPath: func(string) (string, error) { return "", exec.ErrNotFound }}
	if err := os.MkdirAll(filepath.Dir(envForeign.cliPath()), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exeElse, envForeign.cliPath()); err != nil {
		t.Fatal(err)
	}
	if stF := envForeign.status(); stF.CLIInstalled || stF.CLIState != "conflict" {
		t.Fatalf("expected conflict for Else.app link, got %+v", stF)
	}
	if err := envForeign.installCLI(); err == nil {
		t.Fatal("overwrote symlink pointing to Else.app")
	}
	if err := envForeign.removeCLI(); err == nil {
		t.Fatal("removed symlink pointing to Else.app")
	}
	if target, err := os.Readlink(envForeign.cliPath()); err != nil || target != exeElse {
		t.Fatalf("Else.app symlink was modified: target=%q err=%v", target, err)
	}

	// 4. Symlinked .zshrc must fail atomically without creating CLI link or touching .zprofile.
	homeSym := t.TempDir()
	exeSym := writeFakeMacBundle(t, filepath.Join(homeSym, "Applications", "AI Net.app"), macBundleID)
	envSym := macEnv{home: homeSym, exe: exeSym, lookPath: func(string) (string, error) { return "", exec.ErrNotFound }}
	realRC := filepath.Join(homeSym, "dotfiles-zshrc")
	if err := os.WriteFile(realRC, []byte("# managed externally\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realRC, filepath.Join(homeSym, ".zshrc")); err != nil {
		t.Fatal(err)
	}
	if err := envSym.installCLI(); err == nil {
		t.Fatal("expected installCLI to reject symlinked .zshrc")
	}
	if _, err := os.Lstat(envSym.cliPath()); !os.IsNotExist(err) {
		t.Fatalf("CLI symlink should not exist after failed install: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(homeSym, ".zprofile")); !os.IsNotExist(err) {
		t.Fatalf(".zprofile should not have been created after failed install: %v", err)
	}
	if stS := envSym.status(); stS.CLIInstalled {
		t.Fatalf("CLI must not report installed after failure: %+v", stS)
	}

	// 5. Existing custom .profile (no .bash_profile) updates .profile instead of shadowing it.
	homeProfile := t.TempDir()
	exeProf := writeFakeMacBundle(t, filepath.Join(homeProfile, "Applications", "AI Net.app"), macBundleID)
	envProf := macEnv{home: homeProfile, exe: exeProf, lookPath: func(string) (string, error) { return "", exec.ErrNotFound }}
	profilePath := filepath.Join(homeProfile, ".profile")
	if err := os.WriteFile(profilePath, []byte("# custom profile\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := envProf.installCLI(); err != nil {
		t.Fatalf("installCLI with existing .profile failed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(homeProfile, ".bash_profile")); !os.IsNotExist(err) {
		t.Fatalf(".bash_profile should not be created when .profile exists: %v", err)
	}
	b, err := os.ReadFile(profilePath)
	if err != nil || string(b) != "# custom profile\n"+macPathBlock {
		t.Fatalf("unexpected .profile content: %q %v", b, err)
	}
	if err := envProf.removeCLI(); err != nil {
		t.Fatalf("removeCLI with .profile failed: %v", err)
	}
	b, err = os.ReadFile(profilePath)
	if err != nil || string(b) != "# custom profile\n" {
		t.Fatalf(".profile not cleanly restored: %q %v", b, err)
	}
}

func TestMacCLIRelativeTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("macOS CLI uses POSIX symlinks")
	}
	for _, tc := range []struct{ name, id, state string }{
		{"foreign", "com.example.foreign", "conflict"},
		{"dangling", "", "conflict"},
		{"current", macBundleID, "incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Chdir(home)
			app := filepath.Join(home, ".local", "apps", "AI Net.app")
			relative := filepath.Join("..", "apps", "AI Net.app", macExecutable)
			env := macEnv{home: home, lookPath: func(string) (string, error) { return "", exec.ErrNotFound }}
			env.exe = writeFakeMacBundle(t, filepath.Join(home, "Applications", "AI Net.app"), macBundleID)
			if tc.id != "" {
				exe := writeFakeMacBundle(t, app, tc.id)
				if tc.id == macBundleID {
					env.exe = exe
				}
			}
			cmd := env.cliPath()
			if err := os.MkdirAll(filepath.Dir(cmd), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(relative, cmd); err != nil {
				t.Fatal(err)
			}
			if state, _ := env.cliState(); state != tc.state {
				t.Errorf("state = %q, want %q", state, tc.state)
			}
			managed := tc.id == macBundleID
			if err := env.installCLI(); (err == nil) != managed {
				t.Errorf("installCLI: managed=%t err=%v", managed, err)
			}
			checkLink := func() {
				t.Helper()
				if got, err := os.Readlink(cmd); err != nil || got != relative {
					t.Errorf("relative link changed: target=%q err=%v", got, err)
				}
			}
			checkLink()
			if managed && !env.status().CLIInstalled {
				t.Error("current relative link should be installed")
			}
			if err := env.removeCLI(); (err == nil) != managed {
				t.Errorf("removeCLI: managed=%t err=%v", managed, err)
			}
			if !managed {
				checkLink()
			}
		})
	}
}

func TestSkillReceiptRepair(t *testing.T) {
	home := t.TempDir()
	dst, receipt := skillTargetPath(home), skillReceiptPath(home)
	if err := os.MkdirAll(receipt, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := installSkillAt(home); err == nil {
		t.Fatal("install succeeded with a directory at the receipt path")
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		t.Fatalf("receipt conflict must be detected before writing SKILL.md: %v", err)
	}
	// Simulate a partial install left by an earlier version.
	if err := os.WriteFile(dst, embeddedSkill, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := installSkillAt(home); err == nil {
		t.Error("retry ignored receipt write failure")
	}
	if state := skillStateAt(home); state != "incomplete" || skillInstalledAt(home) {
		t.Errorf("incomplete install reported as %q", state)
	}
	if err := os.Remove(receipt); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := installSkillAt(home); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(dst)
	if err != nil || !os.SameFile(before, after) || !skillReceiptMatches(home, embeddedSkill) || !skillInstalledAt(home) {
		t.Fatalf("expected repair of receipt only: %v", err)
	}
}

func TestInstallSkillCrossPlatform(t *testing.T) {
	home := t.TempDir()
	if skillInstalledAt(home) || skillStateAt(home) != "missing" {
		t.Fatalf("expected missing skill initially, got %q", skillStateAt(home))
	}
	dst, err := installSkillAt(home)
	if err != nil {
		t.Fatalf("installSkillAt failed: %v", err)
	}
	if !skillInstalledAt(home) || skillStateAt(home) != "installed" {
		t.Fatalf("skill not detected as installed: %q", skillStateAt(home))
	}
	b, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(b, embeddedSkill) {
		t.Fatalf("unexpected skill content: %q %v", b, err)
	}
	// Repeat install is idempotent.
	if _, err := installSkillAt(home); err != nil {
		t.Fatalf("idempotent repeat install failed: %v", err)
	}

	// Simulate an older managed AI Net skill (receipt matches existing content): safe upgrade allowed.
	older := []byte("---\nname: ainet-gateway\n---\nold managed version\n")
	if err := os.WriteFile(dst, older, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillReceiptPath(home), []byte(sha256Hex(older)+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if skillStateAt(home) != "outdated" {
		t.Fatalf("expected outdated state for older managed skill, got %q", skillStateAt(home))
	}
	if _, err := installSkillAt(home); err != nil {
		t.Fatalf("upgrade of managed skill failed: %v", err)
	}
	b, err = os.ReadFile(dst)
	if err != nil || !bytes.Equal(b, embeddedSkill) {
		t.Fatalf("managed skill was not upgraded: %v", err)
	}

	// User-customized SKILL.md (both with existing receipt and pre-existing custom without receipt) must NEVER be overwritten.
	custom := []byte("# my custom skill notes\n")
	if err := os.WriteFile(dst, custom, 0644); err != nil {
		t.Fatal(err)
	}
	if skillInstalledAt(home) || skillStateAt(home) != "custom" {
		t.Fatalf("expected custom state, got installed=%v state=%q", skillInstalledAt(home), skillStateAt(home))
	}
	if _, err := installSkillAt(home); err == nil {
		t.Fatal("overwrote user-edited SKILL.md")
	}
	after, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(after, custom) {
		t.Fatalf("custom SKILL.md content lost: %q %v", after, err)
	}

	// Pre-existing custom SKILL.md in a fresh directory (no receipt) must also be preserved.
	homeCustom := t.TempDir()
	customDst := skillTargetPath(homeCustom)
	if err := os.MkdirAll(filepath.Dir(customDst), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(customDst, custom, 0644); err != nil {
		t.Fatal(err)
	}
	if skillStateAt(homeCustom) != "custom" {
		t.Fatalf("expected custom state for pre-existing file, got %q", skillStateAt(homeCustom))
	}
	if _, err := installSkillAt(homeCustom); err == nil {
		t.Fatal("overwrote pre-existing custom SKILL.md")
	}
	after, err = os.ReadFile(customDst)
	if err != nil || !bytes.Equal(after, custom) {
		t.Fatalf("pre-existing custom SKILL.md lost: %q %v", after, err)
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
