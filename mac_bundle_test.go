package main

import (
	"archive/zip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const testPlistXML = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleExecutable</key>
	<string>ainet</string>
	<key>CFBundleIconFile</key>
	<string>AppIcon</string>
	<key>CFBundleIdentifier</key>
	<string>local.ainet.desktop</string>
	<key>CFBundleName</key>
	<string>AI Net</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleVersion</key>
	<string>1.2.3</string>
	<key>CFBundleShortVersionString</key>
	<string>1.2.3</string>
	<key>NSHighResolutionCapable</key>
	<true/>
	<key>NSAppTransportSecurity</key>
	<dict>
		<key>NSAllowsLocalNetworking</key>
		<true/>
	</dict>
</dict>
</plist>
`

const testCodeResourcesXML = `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>files</key><dict/></dict></plist>
`

func macFixture(t *testing.T, omit, extra string) string {
	t.Helper()
	return macCustomFixture(t, omit, extra, nil, false, nil)
}

func macCustomFixture(t *testing.T, omit, extra string, extraFiles map[string]string, withDirs bool, rootEntries map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "update.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	if withDirs {
		for _, dir := range []string{
			"AI Net.app/",
			"AI Net.app/Contents/",
			"AI Net.app/Contents/MacOS/",
			"AI Net.app/Contents/Resources/",
			"AI Net.app/Contents/_CodeSignature/",
		} {
			hdr := &zip.FileHeader{Name: dir}
			hdr.SetMode(os.ModeDir | 0755)
			if _, err := z.CreateHeader(hdr); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, body := range rootEntries {
		if body == "" && len(name) > 0 && name[len(name)-1] == '/' {
			hdr := &zip.FileHeader{Name: name}
			hdr.SetMode(os.ModeDir | 0755)
			if _, err := z.CreateHeader(hdr); err != nil {
				t.Fatal(err)
			}
			continue
		}
		out, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = out.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		macExecutable: "updated",
		macIcon:       "icon",
		macPlist:      testPlistXML,
	}
	delete(files, omit)
	if extra != "" {
		files[extra] = "unexpected"
	}
	for k, v := range extraFiles {
		files[k] = v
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
	exe := filepath.Join(app, filepath.FromSlash(macExecutable))
	if macInstallTarget(exe) != app {
		t.Fatal("could not locate app")
	}
	if err := os.MkdirAll(filepath.Dir(exe), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, filepath.FromSlash(macPlist)), []byte(testPlistXML), 0644); err != nil {
		t.Fatal(err)
	}
	valid := macFixture(t, "", "")
	for _, test := range []struct{ file, tag string }{
		{macFixture(t, macIcon, ""), "v1.2.3"},
		{macFixture(t, "", "../other"), "v1.2.3"},
		{macFixture(t, "", "Contents/evil.sh"), "v1.2.3"},
		{macFixture(t, "", "Contents/_CodeSignature/../../evil"), "v1.2.3"},
		{valid, "v1.2.4"},
	} {
		if err := installMacArchive(t.Context(), test.file, app, test.tag, func(string, string) error { t.Fatal("invalid package reached swap"); return nil }); err == nil {
			t.Fatal("bad package accepted")
		}
		if entries, err := os.ReadDir(filepath.Dir(app)); err != nil || len(entries) != 1 {
			t.Fatalf("staging left behind on invalid package: %v %v", entries, err)
		}
	}
	fail := errors.New("cannot exchange")
	if err := installMacArchive(t.Context(), valid, app, "v1.2.3", func(string, string) error { return fail }); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(exe); err != nil || string(data) != "old" {
		t.Fatal("original missing", err)
	}
	if entries, err := os.ReadDir(filepath.Dir(app)); err != nil || len(entries) != 1 {
		t.Fatal("staging left behind on failed exchange", entries, err)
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
		if b, err := os.ReadFile(filepath.Join(app, filepath.FromSlash(name))); err != nil || string(b) != want {
			t.Fatal(name, err)
		}
	}
	if entries, err := os.ReadDir(filepath.Dir(app)); err != nil || len(entries) != 1 {
		t.Fatal("staging left behind", entries, err)
	}
}

func TestMacSignedBundleUpgradeAndCleanup(t *testing.T) {
	app := filepath.Join(t.TempDir(), "AI Net.app")
	exe := filepath.Join(app, filepath.FromSlash(macExecutable))
	oldSig := filepath.Join(app, filepath.FromSlash(macCodeSignatureDir+"/CodeResources"))
	oldTicket := filepath.Join(app, filepath.FromSlash(macCodeResources))
	for _, p := range []string{exe, oldSig} {
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(exe, []byte("old-signed"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, filepath.FromSlash(macPlist)), []byte(testPlistXML), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldSig, []byte(testCodeResourcesXML), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldTicket, []byte("old-ticket"), 0644); err != nil {
		t.Fatal(err)
	}

	signedArchive := macCustomFixture(t, "", "", map[string]string{
		macCodeSignatureDir + "/CodeResources": testCodeResourcesXML,
		macCodeResources:                       "new-notarization-ticket",
	}, true, map[string]string{
		"__MACOSX/":                              "",
		"__MACOSX/AI Net.app/._Contents":         "appledouble",
		"__MACOSX/AI Net.app/Contents/._Info.plist": "appledouble",
	})

	// Traversal inside __MACOSX must still be rejected.
	badMeta := macCustomFixture(t, "", "", nil, true, map[string]string{
		"__MACOSX/../evil": "bad",
	})
	if err := installMacArchiveWithVerify(t.Context(), badMeta, app, "v1.2.3",
		func(context.Context, string, string) error { return nil },
		func(string, string) error { t.Fatal("bad metadata reached swap"); return nil },
	); err == nil {
		t.Fatal("accepted traversal inside __MACOSX")
	}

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

	// Signature verification failure must keep the old app and clean all staging files.
	sigErr := errors.New("codesign verify failed")
	err := installMacArchiveWithVerify(t.Context(), signedArchive, app, "v1.2.3",
		func(context.Context, string, string) error { return sigErr },
		func(string, string) error { t.Fatal("unverified bundle reached swap"); return nil },
	)
	if !errors.Is(err, sigErr) {
		t.Fatalf("expected signature verification error, got %v", err)
	}
	if data, err := os.ReadFile(exe); err != nil || string(data) != "old-signed" {
		t.Fatalf("old app not preserved after failed verification: %q %v", data, err)
	}
	if entries, err := os.ReadDir(filepath.Dir(app)); err != nil || len(entries) != 1 {
		t.Fatalf("staging not cleaned after verification failure: %v %v", entries, err)
	}

	// Successful mock signed upgrade preserves signature & notarization resources,
	// ignores __MACOSX metadata, and cleans up swapped old signed app.
	// Native macOS codesign verification is tested separately in mac_verify_darwin_test.go.
	verified := false
	err = installMacArchiveWithVerify(t.Context(), signedArchive, app, "v1.2.3",
		func(_ context.Context, stage, target string) error {
			verified = true
			if target != app {
				t.Fatalf("unexpected target %q", target)
			}
			if _, err := os.Stat(filepath.Join(stage, filepath.FromSlash(macCodeSignatureDir+"/CodeResources"))); err != nil {
				return err
			}
			if _, err := os.Stat(filepath.Join(stage, "__MACOSX")); !os.IsNotExist(err) {
				t.Fatalf("__MACOSX must not be extracted into stage: %v", err)
			}
			return nil
		},
		exchange,
	)
	if err != nil || !verified {
		t.Fatalf("signed upgrade failed: err=%v verified=%v", err, verified)
	}
	for name, want := range map[string]string{
		macExecutable:                          "updated",
		macCodeSignatureDir + "/CodeResources": testCodeResourcesXML,
		macCodeResources:                       "new-notarization-ticket",
	} {
		if b, err := os.ReadFile(filepath.Join(app, filepath.FromSlash(name))); err != nil || string(b) != want {
			t.Fatalf("%s mismatch: got %q err=%v", name, b, err)
		}
	}
	if entries, err := os.ReadDir(filepath.Dir(app)); err != nil || len(entries) != 1 {
		t.Fatalf("staging left behind after signed upgrade: %v %v", entries, err)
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
