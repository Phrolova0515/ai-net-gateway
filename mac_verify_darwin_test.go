//go:build darwin

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestMacNativeCodesignVerification(t *testing.T) {
	if _, err := exec.LookPath("codesign"); err != nil {
		t.Skip("codesign unavailable")
	}
	trueBin, err := os.ReadFile("/usr/bin/true")
	if err != nil {
		t.Skip("/usr/bin/true unavailable")
	}

	app := filepath.Join(t.TempDir(), "AI Net.app")
	exe := filepath.Join(app, filepath.FromSlash(macExecutable))
	icon := filepath.Join(app, filepath.FromSlash(macIcon))
	plist := filepath.Join(app, filepath.FromSlash(macPlist))
	for _, p := range []string{exe, icon, plist} {
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(exe, trueBin, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(icon, []byte("icon"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plist, []byte(testPlistXML), 0644); err != nil {
		t.Fatal(err)
	}

	if out, err := exec.CommandContext(t.Context(), "codesign", "--force", "--sign", "-", app).CombinedOutput(); err != nil {
		t.Fatalf("codesign ad-hoc failed: %v (%s)", err, out)
	}
	if err := verifyMacBundle(t.Context(), app, ""); err != nil {
		t.Fatalf("verifyMacBundle rejected valid signed bundle: %v", err)
	}

	// Tamper with an app resource after signing -> native codesign verification must fail.
	if err := os.WriteFile(icon, []byte("tampered"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := verifyMacBundle(t.Context(), app, ""); err == nil {
		t.Fatal("verifyMacBundle accepted tampered signed bundle")
	}
}
