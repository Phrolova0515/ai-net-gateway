package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

type rollbackRecord struct {
	Before     string
	After      string
	Version    string `json:",omitempty"`
	OldVersion string `json:",omitempty"`
	Invocation string `json:",omitempty"`
}

func binaryHash(path string) (string, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("程序文件类型无效")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func replaceExecutable(exe, tmp, goos string) error {
	if goos != "windows" {
		mode := os.FileMode(0755)
		if st, err := os.Lstat(exe); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0100 != 0 {
			mode = st.Mode().Perm()
		}
		if err := os.Chmod(tmp, mode); err != nil {
			return err
		}
		return os.Rename(tmp, exe)
	}
	return replaceWindows(exe, tmp, os.Rename)
}

func findRollbackBackup(dir string) string {
	for _, name := range []string{"previous.exe", "previous"} {
		p := filepath.Join(dir, name)
		if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() {
			return p
		}
	}
	return ""
}

func replaceWindows(exe, tmp string, rename func(string, string) error) error {
	// A running Windows image must be renamed before installing its replacement.
	record := rollbackRecord{}
	var err error
	if record.Before, err = binaryHash(exe); err != nil {
		return err
	}
	if record.After, err = binaryHash(tmp); err != nil {
		return err
	}
	dir := exe + ".ainet-rollback"
	if err := os.Mkdir(dir, 0700); err != nil {
		return fmt.Errorf("无法创建独立备份目录 %s，请检查已有备份：%w", dir, err)
	}
	marker, backup := filepath.Join(dir, "update.json"), filepath.Join(dir, "previous.exe")
	keep := false
	defer func() {
		if !keep {
			os.Remove(marker)
			os.Remove(dir)
		}
	}()
	if err := saveJSON(marker, record); err != nil {
		return err
	}
	if err := rename(exe, backup); err != nil {
		return fmt.Errorf("无法备份当前程序：%w", err)
	}
	keep = true
	if err := rename(tmp, exe); err != nil {
		if restoreErr := rename(backup, exe); restoreErr != nil {
			return fmt.Errorf("安装失败（%v），恢复失败，原程序保留在 %s：%w", err, backup, restoreErr)
		}
		keep = false
		return fmt.Errorf("写入新版本失败，已恢复原文件：%w", err)
	}
	return nil
}

// Only retire a recorded backup if both files still match this installation.
func cleanupRollback(exe string) {
	dir := exe + ".ainet-rollback"
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return
	}
	marker := filepath.Join(dir, "update.json")
	backup := findRollbackBackup(dir)
	if backup == "" {
		return
	}
	var rec rollbackRecord
	if loadJSON(marker, &rec) != nil || rec.Before == "" || rec.After == "" {
		return
	}
	if sum, err := binaryHash(exe); err != nil || sum != rec.After {
		return
	}
	if sum, err := binaryHash(backup); err != nil || sum != rec.Before {
		return
	}
	if os.Remove(backup) == nil {
		os.Remove(marker)
		os.Remove(dir)
	}
}
