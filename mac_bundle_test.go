package main

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func macFixture(t *testing.T, omit, extra string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "update.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	files := map[string]string{
		macExecutable: "updated",
		macIcon:       "icon",
		macPlist:      `<string>local.ainet.desktop</string><key>CFBundleIconFile</key><string>AppIcon</string><key>CFBundleShortVersionString</key><string>1.2.3</string>`,
	}
	delete(files, omit)
	if extra != "" {
		files[extra] = "unexpected"
	}
	for name, body := range files {
		out, err := z.Create("AI Net.app/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = out.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMacBundleUpdate(t *testing.T) {
	if releaseAssetName("darwin", "arm64") != "AI-Net-macOS-arm64.zip" {
		t.Fatal("expected complete Mac archive")
	}
	app := filepath.Join(t.TempDir(), "Renamed.app")
	exe := filepath.Join(app, macExecutable)
	if macInstallTarget(exe) != app {
		t.Fatal("could not locate app")
	}
	if err := os.MkdirAll(filepath.Dir(exe), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, macPlist), []byte("<string>local.ainet.desktop</string>"), 0644); err != nil {
		t.Fatal(err)
	}
	valid := macFixture(t, "", "")
	for _, test := range []struct{ file, tag string }{
		{macFixture(t, macIcon, ""), "v1.2.3"},
		{macFixture(t, "", "../other"), "v1.2.3"},
		{valid, "v1.2.4"},
	} {
		if err := installMacArchive(t.Context(), test.file, app, test.tag, func(string, string) error { t.Fatal("invalid package reached swap"); return nil }); err == nil {
			t.Fatal("bad package accepted")
		}
	}
	fail := errors.New("cannot exchange")
	if err := installMacArchive(t.Context(), valid, app, "v1.2.3", func(string, string) error { return fail }); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(exe); err != nil || string(data) != "old" {
		t.Fatal("original missing", err)
	}
	// Stand in for the single macOS syscall when running on other platforms.
	exchange := func(stage, target string) error {
		temp := target + ".previous"
		if err := os.Rename(target, temp); err != nil {
			return err
		}
		if err := os.Rename(stage, target); err != nil {
			return err
		}
		return os.Rename(temp, stage)
	}
	if err := installMacArchive(t.Context(), valid, app, "v1.2.3", exchange); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{macExecutable: "updated", macIcon: "icon"} {
		if b, err := os.ReadFile(filepath.Join(app, name)); err != nil || string(b) != want {
			t.Fatal(name, err)
		}
	}
	if entries, err := os.ReadDir(filepath.Dir(app)); err != nil || len(entries) != 1 {
		t.Fatal("staging left behind", entries, err)
	}
}
func TestStandaloneMacUpdate(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "ainet")
	if macInstallTarget(exe) != exe {
		t.Fatal("standalone mistaken for bundle")
	}
	if err := os.WriteFile(exe, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := installMacArchive(t.Context(), macFixture(t, "", ""), exe, "v1.2.3", nil); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(exe); err != nil || string(b) != "updated" {
		t.Fatal(err)
	}
}
