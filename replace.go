package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

type rollbackRecord struct {
	Before string
	After  string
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

func rollbackBackupName(goos string) string {
	if goos == "windows" {
		return "previous.exe"
	}
	return "previous"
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

// savePendingRollback persists a previous binary until the upgraded stopped
// service actually boots and confirms readiness. If a matching rollback backup
// already exists from an earlier unstarted upgrade, it keeps that original
// known-good backup and updates the expected After hash.
func savePendingRollback(exe, prev string) error {
	before, err := binaryHash(prev)
	if err != nil {
		return err
	}
	after, err := binaryHash(exe)
	if err != nil {
		return err
	}
	dir := exe + ".ainet-rollback"
	marker := filepath.Join(dir, "update.json")
	backup := filepath.Join(dir, rollbackBackupName(runtime.GOOS))

	if st, err := os.Lstat(dir); err == nil {
		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("无法使用备份目录 %s：存在非目录或符号链接", dir)
		}
		var rec rollbackRecord
		existingBackup := findRollbackBackup(dir)
		if existingBackup == "" || loadJSON(marker, &rec) != nil || rec.Before == "" || rec.After != before {
			return fmt.Errorf("存在未清理的旧备份目录 %s，请先确认后重试", dir)
		}
		if sum, err := binaryHash(existingBackup); err != nil || sum != rec.Before {
			return fmt.Errorf("已有备份目录 %s 校验不符，已保留原备份", dir)
		}
		rec.After = after
		if err := saveJSON(marker, rec); err != nil {
			return err
		}
		return os.Remove(prev)
	} else if !os.IsNotExist(err) {
		return err
	}

	if err := os.Mkdir(dir, 0700); err != nil {
		return fmt.Errorf("无法创建独立备份目录 %s：%w", dir, err)
	}
	keep := false
	defer func() {
		if !keep {
			os.Remove(marker)
			os.Remove(dir)
		}
	}()
	if err := saveJSON(marker, rollbackRecord{Before: before, After: after}); err != nil {
		return err
	}
	if err := os.Rename(prev, backup); err != nil {
		return err
	}
	keep = true
	return nil
}

func hasPendingRollback(exe string) bool {
	dir := exe + ".ainet-rollback"
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return false
	}
	var rec rollbackRecord
	backup := findRollbackBackup(dir)
	if backup == "" || loadJSON(filepath.Join(dir, "update.json"), &rec) != nil || rec.Before == "" || rec.After == "" {
		return false
	}
	cur, err := binaryHash(exe)
	if err != nil || cur != rec.After {
		return false
	}
	prev, err := binaryHash(backup)
	return err == nil && prev == rec.Before
}

func restorePendingRollback(exe string) (string, error) {
	dir := exe + ".ainet-rollback"
	marker := filepath.Join(dir, "update.json")
	backup := findRollbackBackup(dir)
	var rec rollbackRecord
	if backup == "" || loadJSON(marker, &rec) != nil || rec.Before == "" || rec.After == "" {
		return backup, errors.New("未找到有效的回滚备份记录")
	}
	if sum, err := binaryHash(backup); err != nil || sum != rec.Before {
		return backup, errors.New("回滚备份校验失败")
	}
	if err := os.Rename(backup, exe); err != nil {
		return backup, err
	}
	os.Remove(marker)
	os.Remove(dir)
	return backup, nil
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
