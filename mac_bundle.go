package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	macExecutable = "Contents/MacOS/ainet"
	macPlist      = "Contents/Info.plist"
	macIcon       = "Contents/Resources/AppIcon.icns"
)

func macInstallTarget(exe string) string {
	app := filepath.Dir(filepath.Dir(filepath.Dir(exe)))
	if filepath.Ext(app) == ".app" && filepath.Join(app, macExecutable) == exe {
		return app
	}
	return exe
}

// Only accept the fixed file set produced by package_mac.go. Archive paths are
// never used as destinations, and each stream has a separate expansion limit.
func unpackMacBundle(archive, stage, version string) error {
	r, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer r.Close()
	files := map[string]int64{macExecutable: maxBinaryBytes, macPlist: 64 << 10, macIcon: 4 << 20}
	for _, entry := range r.File {
		rel, ok := strings.CutPrefix(entry.Name, "AI Net.app/")
		limit := files[rel]
		if !ok || limit == 0 || !entry.Mode().IsRegular() || entry.UncompressedSize64 == 0 || entry.UncompressedSize64 > uint64(limit) {
			return errors.New("Mac 应用包内容异常")
		}
		delete(files, rel)
		dest := filepath.Join(stage, rel)
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		if err := writeMacFile(entry, dest, limit, rel == macExecutable); err != nil {
			return err
		}
	}
	if len(files) != 0 {
		return errors.New("Mac 应用包缺少程序、版本信息或图标")
	}
	plist, err := os.ReadFile(filepath.Join(stage, macPlist))
	if err != nil {
		return err
	}
	v := strings.TrimPrefix(version, "v")
	if !bytes.Contains(plist, []byte("<string>local.ainet.desktop</string>")) ||
		!bytes.Contains(plist, []byte("<key>CFBundleShortVersionString</key><string>"+v+"</string>")) ||
		!bytes.Contains(plist, []byte("<key>CFBundleIconFile</key><string>AppIcon</string>")) {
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

func installMacArchive(ctx context.Context, archive, target, version string, exchange func(string, string) error) error {
	dir, err := os.MkdirTemp(filepath.Dir(target), ".ainet-update-*")
	if err != nil {
		return err
	}
	stage := filepath.Join(dir, "AI Net.app")
	defer os.Remove(dir)
	// Avoid deleting anything outside the known app files after an exchange.
	defer func() {
		root, err := os.OpenRoot(stage)
		if err != nil {
			return
		}
		for _, name := range []string{macExecutable, macIcon, macPlist, "Contents/Resources", "Contents/MacOS", "Contents"} {
			root.Remove(name)
		}
		root.Close()
		os.Remove(stage)
	}()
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
		return os.Rename(filepath.Join(stage, macExecutable), target)
	}
	if !st.IsDir() || filepath.Ext(target) != ".app" {
		return errors.New("无法识别 Mac 安装目录")
	}
	old, err := os.ReadFile(filepath.Join(target, macPlist))
	if err != nil || !bytes.Contains(old, []byte("<string>local.ainet.desktop</string>")) {
		return errors.New("当前应用标识不符，请手动更新")
	}
	if err := exchange(stage, target); err != nil {
		return fmt.Errorf("无法替换 Mac 应用，旧版已保留，请手动更新：%w", err)
	}
	return nil
}
