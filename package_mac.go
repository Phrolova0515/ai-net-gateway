//go:build ignore

// Run go run package_mac.go after cross-compiling the Apple Silicon binary.
package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/mod/semver"
)

const info = `<?xml version="1.0" encoding="UTF-8"?>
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
	<string>%[1]s</string>
	<key>CFBundleShortVersionString</key>
	<string>%[1]s</string>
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

// Legacy compact plist format kept when creating the v0.2.0-compatible unsigned ZIP
// so existing v0.2.0 clients can still self-update to a transitional release.
const legacyInfo = `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
 <key>CFBundleExecutable</key><string>ainet</string>
 <key>CFBundleIconFile</key><string>AppIcon</string>
 <key>CFBundleIdentifier</key><string>local.ainet.desktop</string>
 <key>CFBundleName</key><string>AI Net</string>
 <key>CFBundlePackageType</key><string>APPL</string>
 <key>CFBundleVersion</key><string>%[1]s</string>
 <key>CFBundleShortVersionString</key><string>%[1]s</string>
 <key>NSHighResolutionCapable</key><true/>
 <key>NSAppTransportSecurity</key>
 <dict><key>NSAllowsLocalNetworking</key><true/></dict>
</dict>
</plist>
`

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func copyFile(dst, src string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	return err
}

func validateOutAppPath(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", errors.New("empty -out-app path")
	}
	dst := filepath.Clean(raw)
	base := filepath.Base(dst)
	if dst == "." || dst == ".." || dst == string(filepath.Separator) || filepath.Ext(base) != ".app" || base == ".app" {
		return "", fmt.Errorf("invalid -out-app path %q: must be a named .app bundle path", raw)
	}
	if st, err := os.Lstat(dst); err == nil {
		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("refusing to replace non-directory or symlink %q", dst)
		}
		plist, err := os.ReadFile(filepath.Join(dst, "Contents", "Info.plist"))
		if err != nil || !bytes.Contains(plist, []byte("<string>local.ainet.desktop</string>")) {
			return "", fmt.Errorf("refusing to overwrite existing directory %q without AI Net Info.plist", dst)
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	return dst, nil
}

func buildAppBundle(dst, inBin, ver string) error {
	parent := filepath.Dir(dst)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp(parent, ".package-mac-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	staged := filepath.Join(tmpDir, filepath.Base(dst))
	plistPath := filepath.Join(staged, "Contents", "Info.plist")
	if err := os.MkdirAll(filepath.Dir(plistPath), 0755); err != nil {
		return err
	}
	if err := os.WriteFile(plistPath, []byte(fmt.Sprintf(info, ver)), 0644); err != nil {
		return err
	}
	if err := copyFile(filepath.Join(staged, "Contents", "MacOS", "ainet"), inBin, 0755); err != nil {
		return err
	}
	if err := copyFile(filepath.Join(staged, "Contents", "Resources", "AppIcon.icns"), "assets/AppIcon.icns", 0644); err != nil {
		return err
	}

	backup := ""
	if _, err := os.Lstat(dst); err == nil {
		backup = filepath.Join(tmpDir, "previous.app")
		if err := os.Rename(dst, backup); err != nil {
			return err
		}
	}
	if err := os.Rename(staged, dst); err != nil {
		if backup != "" {
			_ = os.Rename(backup, dst)
		}
		return err
	}
	return nil
}

func main() {
	version := flag.String("version", "v0.0.0", "stable release tag")
	inBin := flag.String("in", "bin/ainet-macos-arm64", "compiled darwin/arm64 binary path")
	outZip := flag.String("out", "bin/AI-Net-macOS-arm64.zip", "output zip archive path")
	outApp := flag.String("out-app", "", "output .app bundle directory (for codesign/notarization on macOS)")
	flag.Parse()
	if !semver.IsValid(*version) || semver.Canonical(*version) != *version || semver.Prerelease(*version) != "" {
		log.Fatal("invalid stable version")
	}
	ver := strings.TrimPrefix(*version, "v")
	if *outApp != "" {
		dst, err := validateOutAppPath(*outApp)
		must(err)
		must(buildAppBundle(dst, *inBin, ver))
		return
	}
	icns, err := os.Open("assets/AppIcon.icns")
	must(err)
	defer icns.Close()
	b, err := os.Open(*inBin)
	must(err)
	defer b.Close()
	f, err := os.Create(*outZip)
	must(err)
	z := zip.NewWriter(f)
	pl, err := z.Create("AI Net.app/Contents/Info.plist")
	must(err)
	_, err = fmt.Fprintf(pl, legacyInfo, ver)
	must(err)
	h := zip.FileHeader{Name: "AI Net.app/Contents/MacOS/ainet", Method: zip.Deflate}
	h.SetMode(0755)
	ex, err := z.CreateHeader(&h)
	must(err)
	_, err = io.Copy(ex, b)
	must(err)
	ic, err := z.Create("AI Net.app/Contents/Resources/AppIcon.icns")
	must(err)
	_, err = io.Copy(ic, icns)
	must(err)
	must(z.Close())
	must(f.Close())
}
