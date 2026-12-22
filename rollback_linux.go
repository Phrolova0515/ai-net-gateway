package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func rollbackMarker(exe string) string { return filepath.Join(exe+".ainet-rollback", "update.json") }

func pendingRecord(exe string) (rec rollbackRecord, err error) {
	dir := exe + ".ainet-rollback"
	st, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return rec, nil
	}
	if err != nil {
		return rec, err
	}
	if !st.IsDir() {
		return rec, fmt.Errorf("回滚路径不是目录：%s", dir)
	}
	if err = loadJSON(rollbackMarker(exe), &rec); err != nil {
		return rec, err
	}
	if rec.Before == "" || rec.After == "" {
		// The last unlink in a completed cleanup can be interrupted.
		if files, e := os.ReadDir(dir); e == nil && len(files) == 0 {
			return rec, nil
		}
		return rec, fmt.Errorf("回滚记录不完整，已保留 %s", dir)
	}
	return rec, nil
}

func matchesBinary(path, want string) bool {
	got, err := binaryHash(path)
	return err == nil && got == want
}

// A crash can leave the old executable in place either side of a rename.
// Discard only files belonging to the interrupted update.
func discardInterrupted(exe string, rec rollbackRecord) error {
	dir := exe + ".ainet-rollback"
	backup := filepath.Join(dir, "previous")
	if _, err := os.Lstat(backup); !os.IsNotExist(err) {
		if !matchesBinary(backup, rec.Before) {
			return fmt.Errorf("旧程序备份校验失败，已保留 %s", backup)
		}
		if err = os.Remove(backup); err != nil {
			return err
		}
	}
	return errors.Join(os.Remove(rollbackMarker(exe)), os.Remove(dir))
}

// Publish the recovery information before replacing the executable. Repeated
// upgrades while stopped must retain the last version that actually ran.
func stageRollback(exe, next, oldVersion, version string) (rollbackRecord, error) {
	rec, err := pendingRecord(exe)
	if err != nil {
		return rec, err
	}
	after, err := binaryHash(next)
	if err != nil {
		return rec, err
	}
	before, err := binaryHash(exe)
	if err != nil {
		return rec, err
	}
	dir := exe + ".ainet-rollback"
	marker, backup := rollbackMarker(exe), filepath.Join(dir, "previous")
	prior := rec
	rec.After, rec.Version, rec.Invocation = after, version, ""
	if prior.After != "" {
		if prior.After != before || !matchesBinary(backup, prior.Before) {
			return rec, fmt.Errorf("回滚备份与当前安装不符：%s", dir)
		}
		err = saveJSON(marker, rec)
	} else {
		// Never expose a half-created rollback directory to a booting service.
		tmp, e := os.MkdirTemp(filepath.Dir(exe), ".rollback-*")
		if e != nil {
			return rec, e
		}
		defer os.Remove(tmp)
		prev := filepath.Join(tmp, "previous")
		if err = os.Link(exe, prev); err != nil {
			return rec, err
		}
		defer os.Remove(prev)
		rec.Before, rec.OldVersion = before, oldVersion
		record := filepath.Join(tmp, "update.json")
		if err = saveJSON(record, rec); err != nil {
			return rec, err
		}
		defer os.Remove(record)
		err = os.Rename(tmp, dir)
	}
	if err != nil {
		return rec, err
	}
	if err = os.Rename(next, exe); err != nil {
		if prior.After != "" {
			return rec, errors.Join(err, saveJSON(marker, prior))
		}
		return rec, errors.Join(err, os.Remove(marker), os.Remove(backup), os.Remove(dir))
	}
	return rec, err
}

func restorePending(exe string, rec rollbackRecord, rename func(string, string) error) error {
	dir := exe + ".ainet-rollback"
	backup := filepath.Join(dir, "previous")
	current, err := pendingRecord(exe)
	if err != nil {
		return err
	}
	// ExecStopPost may have completed recovery before systemctl returns.
	if current.After == "" && matchesBinary(exe, rec.Before) {
		return nil
	}
	if current.Before != rec.Before || current.After != rec.After {
		return fmt.Errorf("回滚记录或备份校验不符：%s", backup)
	}
	actual, err := binaryHash(exe)
	if err != nil {
		return err
	}
	if actual != rec.After {
		if actual == rec.Before {
			return discardInterrupted(exe, rec)
		}
		return fmt.Errorf("程序已被替换，拒绝覆盖 %s，原备份保留在 %s", exe, backup)
	}
	if !matchesBinary(backup, rec.Before) {
		return fmt.Errorf("回滚备份校验失败：%s", backup)
	}
	if err := rename(backup, exe); err != nil {
		return fmt.Errorf("旧程序保留在 %s：%w", backup, err)
	}
	// rename is a no-op if a crash left the old executable at both paths.
	if err := os.Remove(backup); err != nil && !os.IsNotExist(err) {
		return err
	}
	return errors.Join(os.Remove(rollbackMarker(exe)), os.Remove(dir))
}
