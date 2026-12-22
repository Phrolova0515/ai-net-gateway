package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	macExecutable       = "Contents/MacOS/ainet"
	macPlist            = "Contents/Info.plist"
	macIcon             = "Contents/Resources/AppIcon.icns"
	macCodeResources    = "Contents/CodeResources"
	macCodeSignatureDir = "Contents/_CodeSignature"
	macBundleID         = "local.ainet.desktop"
	maxMacSigBytes      = 2 << 20
	maxMacSigFiles      = 16
	maxMacMetaEntries   = 64
	maxMacMetaBytes     = 64 << 10
)

var safeMacSigName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func macInstallTarget(exe string) string {
	app := filepath.Dir(filepath.Dir(filepath.Dir(exe)))
	if filepath.Ext(app) == ".app" && filepath.Join(app, macExecutable) == exe {
		return app
	}
	return exe
}

func allowedMacDir(rel string) bool {
	switch rel {
	case "", "Contents", "Contents/MacOS", "Contents/Resources", macCodeSignatureDir:
		return true
	default:
		return false
	}
}

func macFileLimit(rel string) (int64, bool) {
	switch rel {
	case macExecutable:
		return maxBinaryBytes, true
	case macPlist:
		return 64 << 10, true
	case macIcon:
		return 4 << 20, true
	case macCodeResources:
		return maxMacSigBytes, true
	}
	if name, ok := strings.CutPrefix(rel, macCodeSignatureDir+"/"); ok {
		if name != "." && name != ".." && !strings.ContainsAny(name, `/\`) && safeMacSigName.MatchString(name) {
			return maxMacSigBytes, true
		}
	}
	return 0, false
}

// parsePlistStrings extracts top-level key/string pairs from a macOS XML Info.plist,
// tolerating arbitrary whitespace, indentation, DOCTYPE declarations, and nested dicts.
func parsePlistStrings(data []byte) (map[string]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	out := make(map[string]string)
	inPlist := false
	dictDepth := 0
	var pendingKey string
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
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
						return nil, err
					}
					pendingKey = k
				}
			case "string":
				if inPlist && dictDepth == 1 && pendingKey != "" {
					var v string
					if err := dec.DecodeElement(&v, &t); err != nil {
						return nil, err
					}
					out[pendingKey] = v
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
	if len(out) == 0 {
		return nil, errors.New("Info.plist 缺少有效键值")
	}
	return out, nil
}

func hasUnsafeZipPath(name string) bool {
	if strings.Contains(name, `\`) || strings.HasPrefix(name, "/") {
		return true
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

// Accept the core app files plus Apple code signing / notarization resources
// (Contents/_CodeSignature/*, Contents/CodeResources), standard ditto directory
// entries, and safely ignore bounded __MACOSX/ AppleDouble metadata entries.
func unpackMacBundle(archive, stage, version string) error {
	r, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer r.Close()
	required := map[string]bool{macExecutable: true, macPlist: true, macIcon: true}
	seen := make(map[string]bool)
	sigFiles := 0
	metaEntries := 0
	for _, entry := range r.File {
		if hasUnsafeZipPath(entry.Name) || entry.Mode()&os.ModeSymlink != 0 {
			return errors.New("Mac 应用包内容异常")
		}
		if entry.Name == "__MACOSX" || entry.Name == "__MACOSX/" || strings.HasPrefix(entry.Name, "__MACOSX/") {
			metaEntries++
			if metaEntries > maxMacMetaEntries || entry.UncompressedSize64 > maxMacMetaBytes {
				return errors.New("Mac 应用包内容异常")
			}
			continue
		}
		rel, ok := strings.CutPrefix(entry.Name, "AI Net.app/")
		if !ok {
			if entry.Name == "AI Net.app" && entry.FileInfo().IsDir() {
				continue
			}
			return errors.New("Mac 应用包内容异常")
		}
		if entry.FileInfo().IsDir() {
			dirRel := strings.TrimSuffix(rel, "/")
			if !allowedMacDir(dirRel) {
				return errors.New("Mac 应用包内容异常")
			}
			continue
		}
		limit, allowed := macFileLimit(rel)
		if !allowed || seen[rel] || !entry.Mode().IsRegular() || entry.UncompressedSize64 == 0 || entry.UncompressedSize64 > uint64(limit) {
			return errors.New("Mac 应用包内容异常")
		}
		if strings.HasPrefix(rel, macCodeSignatureDir+"/") {
			sigFiles++
			if sigFiles > maxMacSigFiles {
				return errors.New("Mac 应用包内容异常")
			}
		}
		seen[rel] = true
		delete(required, rel)
		dest := filepath.Join(stage, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		if err := writeMacFile(entry, dest, limit, rel == macExecutable); err != nil {
			return err
		}
	}
	if len(required) != 0 {
		return errors.New("Mac 应用包缺少程序、版本信息或图标")
	}
	plistBytes, err := os.ReadFile(filepath.Join(stage, filepath.FromSlash(macPlist)))
	if err != nil {
		return err
	}
	fields, err := parsePlistStrings(plistBytes)
	if err != nil {
		return errors.New("Mac 应用版本信息格式无效")
	}
	v := strings.TrimPrefix(version, "v")
	iconOK := fields["CFBundleIconFile"] == "AppIcon" || fields["CFBundleIconFile"] == "AppIcon.icns"
	execOK := fields["CFBundleExecutable"] == "" || fields["CFBundleExecutable"] == "ainet"
	verOK := fields["CFBundleShortVersionString"] == v && (fields["CFBundleVersion"] == "" || fields["CFBundleVersion"] == v)
	if fields["CFBundleIdentifier"] != macBundleID || !iconOK || !execOK || !verOK {
		return errors.New("Mac 应用标识、图标或版本与发布信息不符")
	}
	return nil
}

func writeMacFile(entry *zip.File, dest string, limit int64, executable bool) error {
	src, err := entry.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	mode := os.FileMode(0644)
	if executable {
		mode = 0755
	}
	dst, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	n, err := io.Copy(dst, io.LimitReader(src, limit+1))
	closeErr := dst.Close()
	if err != nil {
		return err
	}
	if n > limit || uint64(n) != entry.UncompressedSize64 {
		return errors.New("Mac 更新包文件长度不符")
	}
	return closeErr
}

// removeStagedBundle cleans known app bundle files and signature resources via os.OpenRoot
// without following symlinks or deleting arbitrary files outside the bundle structure.
func removeStagedBundle(stage string) {
	root, err := os.OpenRoot(stage)
	if err != nil {
		return
	}
	if sigDir, err := root.Open(macCodeSignatureDir); err == nil {
		if entries, err := sigDir.ReadDir(-1); err == nil {
			for _, e := range entries {
				if safeMacSigName.MatchString(e.Name()) {
					_ = root.Remove(macCodeSignatureDir + "/" + e.Name())
				}
			}
		}
		sigDir.Close()
	}
	for _, name := range []string{
		macExecutable,
		macIcon,
		macPlist,
		macCodeResources,
		"Contents/PkgInfo",
		"Contents/.DS_Store",
		".DS_Store",
		macCodeSignatureDir,
		"Contents/Resources",
		"Contents/MacOS",
		"Contents",
	} {
		_ = root.Remove(name)
	}
	root.Close()
	_ = os.Remove(stage)
}

func installMacArchive(ctx context.Context, archive, target, version string, exchange func(string, string) error) error {
	return installMacArchiveWithVerify(ctx, archive, target, version, verifyMacBundle, exchange)
}

func installMacArchiveWithVerify(
	ctx context.Context,
	archive, target, version string,
	verify func(context.Context, string, string) error,
	exchange func(string, string) error,
) error {
	dir, err := os.MkdirTemp(filepath.Dir(target), ".ainet-update-*")
	if err != nil {
		return err
	}
	stage := filepath.Join(dir, "AI Net.app")
	defer os.Remove(dir)
	defer removeStagedBundle(stage)
	if err := unpackMacBundle(archive, stage, version); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	st, err := os.Lstat(target)
	if err != nil {
		return err
	}
	if st.Mode().IsRegular() {
		return os.Rename(filepath.Join(stage, filepath.FromSlash(macExecutable)), target)
	}
	if !st.IsDir() || filepath.Ext(target) != ".app" {
		return errors.New("无法识别 Mac 安装目录")
	}
	oldBytes, err := os.ReadFile(filepath.Join(target, filepath.FromSlash(macPlist)))
	if err != nil {
		return errors.New("当前应用标识不符，请手动更新")
	}
	oldFields, err := parsePlistStrings(oldBytes)
	if err != nil || oldFields["CFBundleIdentifier"] != macBundleID {
		return errors.New("当前应用标识不符，请手动更新")
	}
	if verify != nil {
		if err := verify(ctx, stage, target); err != nil {
			return err
		}
	}
	if err := exchange(stage, target); err != nil {
		return fmt.Errorf("无法替换 Mac 应用，旧版已保留，请手动更新：%w", err)
	}
	return nil
}
