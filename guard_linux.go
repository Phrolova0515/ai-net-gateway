package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Keep the hook executable independent of the path being updated. A drop-in
// preserves the original unit, which older menus also check byte-for-byte.
const guardUnit = `# Managed by AI Net
[Service]
ExecStartPre="%h/.local/share/ai-net/ainet.guard" -guard-arm
ExecStartPost="%h/.local/share/ai-net/ainet.guard" -guard-check
ExecStopPost="%h/.local/share/ai-net/ainet.guard" -guard-recover
`

func (s userService) guardUnitPath() string { return filepath.Join(s.unit+".d", "ainet-guard.conf") }

func (s userService) guardInstalled() (bool, error) {
	path := s.guardUnitPath()
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !st.Mode().IsRegular() {
		return false, fmt.Errorf("同名配置已存在：%s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	if string(data) != guardUnit {
		return false, fmt.Errorf("保留已有的同名配置：%s", path)
	}
	st, err = os.Lstat(s.exe + ".guard")
	if err != nil {
		return false, err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0100 == 0 {
		return false, errors.New("启动检查程序不是可执行文件")
	}
	return true, nil
}

func (s userService) installGuard(fresh bool) error {
	path, guard := s.guardUnitPath(), s.exe+".guard"
	if fresh {
		if err := os.Link(s.exe, guard); err != nil {
			return err
		}
	} else {
		// Upgrade from a pre-guard installation using this menu, not the old binary.
		f, err := os.Open("/proc/self/exe")
		if err != nil {
			return err
		}
		defer f.Close()
		if err := writeExclusive(guard, f, 0700); err != nil {
			return err
		}
	}
	if err := writeExclusive(path, strings.NewReader(guardUnit), 0600); err != nil {
		os.Remove(guard)
		return err
	}
	return nil
}

func (s userService) removeGuard() error {
	path := s.guardUnitPath()
	if err := os.Remove(path); err != nil {
		return err
	}
	os.Remove(filepath.Dir(path)) // remove only if empty
	return os.Remove(s.exe + ".guard")
}

func (s userService) ensureGuard() error {
	if ok, err := s.guardInstalled(); err != nil || ok {
		return err
	}
	if ok, err := s.installed(); err != nil || !ok {
		return errors.Join(errors.New("无法确认后台服务配置"), err)
	}
	if err := s.installGuard(false); err != nil {
		return err
	}
	if err := s.reload(); err != nil {
		return errors.Join(err, s.removeGuard())
	}
	return nil
}

// ExecStartPost and the menu may both confirm the same update. Never publish
// a guard while an older executable is still needed for rollback.
func (s userService) confirmUpgrade(rec rollbackRecord) error {
	current, err := pendingRecord(s.exe)
	if err != nil {
		return err
	}
	if current.After != "" {
		if current.Before != rec.Before || current.After != rec.After {
			return errors.New("回滚记录已变化，未更新启动检查程序")
		}
		cleanupRollback(s.exe)
	}
	if _, err := os.Lstat(s.exe + ".ainet-rollback"); !os.IsNotExist(err) {
		return errors.New("回滚目录未清理，保留原启动检查程序")
	}
	guard := s.exe + ".guard"
	old, err := os.Lstat(guard)
	if err != nil {
		return err
	}
	if !old.Mode().IsRegular() {
		return fmt.Errorf("启动检查程序路径异常：%s", guard)
	}
	exe, err := os.Lstat(s.exe)
	if err != nil {
		return err
	}
	if os.SameFile(old, exe) {
		return nil
	}
	dir, err := os.MkdirTemp(filepath.Dir(s.exe), ".guard-*")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	next := filepath.Join(dir, "guard")
	if err = os.Link(s.exe, next); err != nil {
		return err
	}
	defer os.Remove(next)
	if !matchesBinary(next, rec.After) {
		return errors.New("待同步程序与已验证版本不符")
	}
	return os.Rename(next, guard)
}

func serviceGuard(action string) error {
	path, err := os.Executable()
	if err != nil {
		return err
	}
	exe, ok := strings.CutSuffix(path, ".guard")
	id, dir := os.Getenv("INVOCATION_ID"), os.Getenv("AINET_HOME")
	if !ok || id == "" || !filepath.IsAbs(dir) {
		return errors.New("启动检查只能由 systemd 服务调用")
	}
	pid, _ := strconv.Atoi(os.Getenv("MAINPID"))
	s := userService{exe: exe, dir: dir, run: runSystem}
	return s.guard(action, id, pid)
}

func (s userService) guard(action, id string, pid int) error {
	rec, err := pendingRecord(s.exe)
	if err != nil || rec.After == "" {
		return err
	}
	switch action {
	case "-guard-arm":
		actual, err := binaryHash(s.exe)
		if err != nil {
			return err
		}
		if actual == rec.Before && actual != rec.After {
			return discardInterrupted(s.exe, rec)
		}
		if actual != rec.After {
			return fmt.Errorf("程序与更新记录不符，保留当前程序和备份：%s", s.exe)
		}
		backup := filepath.Join(s.exe+".ainet-rollback", "previous")
		if !matchesBinary(backup, rec.Before) {
			if _, e := os.Lstat(backup); os.IsNotExist(e) && actual == rec.Before {
				return discardInterrupted(s.exe, rec)
			}
			return fmt.Errorf("回滚备份校验失败：%s", backup)
		}
		// Restarting first stops the old invocation. Its stop hook must never
		// consume the backup for the invocation that is about to start.
		rec.Invocation = id
		if err = saveJSON(rollbackMarker(s.exe), rec); err != nil {
			return err
		}
		if rec.Version == "" {
			// Older stopped upgrades stored hashes only.
			rec.Version, err = s.binaryVersion(s.exe)
			if err != nil {
				return err
			}
			return saveJSON(rollbackMarker(s.exe), rec)
		}
		return nil
	case "-guard-check":
		if rec.Invocation != id || pid <= 0 || rec.Version == "" {
			return errors.New("无法确认本次服务启动进程")
		}
		proc := fmt.Sprintf("/proc/%d/exe", pid)
		if err = s.waitReady(0, rec.Version, func() (serviceState, error) {
			_, err := os.Stat(proc)
			return serviceState{active: "active", pid: pid}, err
		}); err != nil {
			return err
		}
		running, err := os.Stat(proc)
		if err != nil {
			return err
		}
		expected, err := os.Stat(s.exe)
		if err != nil {
			return err
		}
		if !os.SameFile(running, expected) {
			return errors.New("响应进程与安装程序不符")
		}
		return s.confirmUpgrade(rec)
	case "-guard-recover":
		if rec.Invocation != id {
			return nil
		}
		if err = restorePending(s.exe, rec, os.Rename); err != nil {
			return err
		}
		// An early clean exit also needs to trigger Restart=on-failure.
		return errors.New("新服务未通过启动检查，已恢复旧程序")
	}
	return errors.New("未知的启动检查操作")
}
