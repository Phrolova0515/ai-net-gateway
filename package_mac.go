//go:build ignore

// Run go run package_mac.go after cross-compiling the Apple Silicon binary.
package main

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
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

func parseBundleID(data []byte) (string, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	inPlist := false
	dictDepth := 0
	pendingKey := ""
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "plist":
				inPlist = true
			case "dict":
				if inPlist {
					dictDepth++
					if dictDepth > 1 {
						pendingKey = ""
					}
				}
			case "key":
				if inPlist && dictDepth == 1 {
					var k string
					if err := dec.DecodeElement(&k, &t); err != nil {
						return "", err
					}
					pendingKey = k
				}
			case "string":
				if inPlist && dictDepth == 1 && pendingKey != "" {
					var v string
					if err := dec.DecodeElement(&v, &t); err != nil {
						return "", err
					}
					if pendingKey == "CFBundleIdentifier" {
						return v, nil
					}
					pendingKey = ""
				}
			default:
				if inPlist && dictDepth == 1 {
					pendingKey = ""
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "dict":
				if inPlist && dictDepth > 0 {
					dictDepth--
				}
			case "plist":
				inPlist = false
			}
		}
	}
	return "", errors.New("missing CFBundleIdentifier")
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
		if err != nil {
			return "", fmt.Errorf("refusing to overwrite existing directory %q without readable Info.plist", dst)
		}
		id, err := parseBundleID(plist)
		if err != nil || id != "local.ainet.desktop" {
			return "", fmt.Errorf("refusing to overwrite existing directory %q with unexpected CFBundleIdentifier %q", dst, id)
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	return dst, nil
}

func buildAppBundle(dst, inBin, ver string) error {
	return buildAppBundleWithRename(dst, inBin, ver, os.Rename)
}

func buildAppBundleWithRename(dst, inBin, ver string, rename func(string, string) error) error {
	parent := filepath.Dir(dst)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp(parent, ".package-mac-*")
	if err != nil {
		return err
	}
	keepTmp := false
	defer func() {
		if !keepTmp {
			os.RemoveAll(tmpDir)
		}
	}()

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
		if err := rename(dst, backup); err != nil {
			return err
		}
	}
	if err := rename(staged, dst); err != nil {
		if backup != "" {
			if restoreErr := rename(backup, dst); restoreErr != nil {
				keepTmp = true
				return fmt.Errorf("replace %q failed (%v) and restore failed (%w); original app preserved at %q", dst, err, restoreErr, backup)
			}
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
