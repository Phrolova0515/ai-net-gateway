package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Bash reads one login profile and, independently, .bashrc for interactive
// non-login shells. Both may run, so only append the directory once.
const pathBlock = `
# AI Net: ainet
case ":$PATH:" in
  *":$HOME/.local/bin:"*) ;;
  *) export PATH="$PATH:$HOME/.local/bin" ;;
esac
# End AI Net
`

func (s userService) shortcut() string { return filepath.Join(s.home, ".local/bin/ainet") }

func (s userService) bashFiles() []string {
	files := []string{filepath.Join(s.home, ".bashrc")}
	for _, name := range []string{".bash_profile", ".bash_login", ".profile"} {
		path := filepath.Join(s.home, name)
		if _, err := os.Lstat(path); !os.IsNotExist(err) || name == ".profile" {
			return append(files, path)
		}
	}
	return files
}

// Only touch plain, user-owned files. Never follow a symlink to a shared
// dotfile or truncate a file another program has changed.
func changePath(path string, install bool) error {
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if !install {
			return nil
		}
		return writeExclusive(path, strings.NewReader(pathBlock), 0600)
	}
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || int(st.Sys().(*syscall.Stat_t).Uid) != os.Getuid() || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		if !install {
			return nil
		}
		return fmt.Errorf("保留共享或非普通文件 %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	block := []byte(pathBlock)
	if install {
		if bytes.Contains(data, block) {
			return nil
		}
		if bytes.Contains(data, []byte("# AI Net: ainet")) {
			return fmt.Errorf("保留已修改的 AI Net 配置 %s", path)
		}
		data = append(data, block...)
	} else {
		if !bytes.Contains(data, block) {
			return nil
		}
		data = bytes.Replace(data, block, nil, 1)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".ainet-path-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Chmod(st.Mode().Perm()), tmp.Close()); err != nil {
		return err
	}
	now, err := os.Lstat(path)
	if err != nil || !os.SameFile(now, st) || now.ModTime() != st.ModTime() || now.Size() != st.Size() {
		return fmt.Errorf("%s 已变更，跳过写入", path)
	}
	return os.Rename(tmp.Name(), path)
}

func (s userService) installCommand() error {
	cmd := s.shortcut()
	if other, err := exec.LookPath("ainet"); (err == nil || errors.Is(err, exec.ErrDot)) && other != cmd && other != s.exe {
		return fmt.Errorf("已存在同名命令 %s，保留原命令", other)
	}
	if err := os.MkdirAll(filepath.Dir(cmd), 0700); err != nil {
		return err
	}
	if target, _ := os.Readlink(cmd); target != s.exe {
		if err := os.Symlink(s.exe, cmd); err != nil {
			return err
		}
	}
	if bin, err := exec.LookPath("ainet"); err == nil && (bin == cmd || bin == s.exe) {
		return nil
	}
	var result error
	for _, path := range s.bashFiles() {
		result = errors.Join(result, changePath(path, true))
	}
	return result
}

func (s userService) removeCommand() error {
	cmd := s.shortcut()
	if target, _ := os.Readlink(cmd); target != s.exe {
		return nil
	}
	if err := os.Remove(cmd); err != nil {
		return err
	}
	var result error
	for _, name := range []string{".bashrc", ".bash_profile", ".bash_login", ".profile"} {
		result = errors.Join(result, changePath(filepath.Join(s.home, name), false))
	}
	return result
}

func (m *consoleMenu) setupCommand() {
	if err := m.service.installCommand(); err != nil {
		fmt.Fprintln(m.out, "快捷命令未完全安装，可用 ~/.local/share/ai-net/ainet 打开菜单。", safeText(err.Error()))
		return
	}
	fmt.Fprintln(m.out, "以后在任意目录输入 ainet 即可打开菜单。")
	if _, err := exec.LookPath("ainet"); err != nil {
		fmt.Fprintln(m.out, `重新登录后生效。当前终端可先执行一次 export PATH="$PATH:$HOME/.local/bin"`)
	}
}

func (m *consoleMenu) localUpdate(st serviceState) error {
	s := m.service
	if filepath.Clean(m.source) != s.exe {
		before, err := binaryHash(s.exe)
		if err != nil {
			return err
		}
		after, err := binaryHash(m.source)
		if err != nil {
			return err
		}
		if before != after {
			v, err := m.pick("用当前文件 "+safeText(appVersion)+" 替换服务程序，保留配置，运行中的服务将重启。请确认文件来源可信。\n[1] 更新并安装 ainet 命令（按需配置 Bash PATH）  [0] 返回", "0", "01")
			if err != nil || v == "0" {
				return err
			}
			if err = s.upgrade(st, "/proc/self/exe"); err != nil {
				return err
			}
			fmt.Fprintln(m.out, "服务已更新。")
			m.setupCommand()
			return nil
		}
	}
	v, err := m.pick("安装 ainet 命令，按需配置 Bash PATH，服务保持当前状态  [1] 确认  [0] 返回", "0", "01")
	if err == nil && v == "1" {
		m.setupCommand()
	}
	return err
}

var (
	upgradeWaitTimeout  = 12 * time.Second
	upgradePollInterval = 300 * time.Millisecond
)

func (s userService) upgrade(st serviceState, source string) error {
	oldVersion := ""
	if st.active == "active" {
		if c, err := s.session(st); err == nil {
			if d, err := c.status(); err == nil {
				oldVersion = d.Version
			}
		}
	}
	dir, err := os.MkdirTemp(filepath.Dir(s.exe), ".stage-*")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()
	next := filepath.Join(dir, "new")
	if err = writeExclusive(next, src, 0700); err != nil {
		return err
	}
	defer os.Remove(next)
	return s.swapAndVerify(st, oldVersion, appVersion, func() error {
		return os.Rename(next, s.exe)
	})
}

func parseBinaryVersion(out string) (string, bool) {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	fields := strings.Fields(line)
	if len(fields) < 3 || fields[0] != "AI" || fields[1] != "Net" {
		return "", false
	}
	return fields[2], true
}

func (s userService) verifyOfflineBinary(wantVersion string) error {
	out, err := s.run(s.exe, "-version")
	if err != nil {
		return fmt.Errorf("新程序自检失败：%w", err)
	}
	if wantVersion != "" {
		got, ok := parseBinaryVersion(out)
		if !ok || got != wantVersion {
			return fmt.Errorf("新程序版本不符（期望 %s，输出 %s）", safeText(wantVersion), safeText(out))
		}
	}
	return nil
}

func (s userService) startOrRestart(st serviceState) error {
	if !hasPendingRollback(s.exe) {
		return s.ctl("restart")
	}
	err := s.ctl("restart")
	if err == nil {
		err = s.waitForVersion(st.pid, "")
	}
	if err != nil {
		failedPID := 0
		if cur, sErr := s.state(); sErr == nil && cur.pid != st.pid {
			failedPID = cur.pid
		}
		backup, rErr := restorePendingRollback(s.exe)
		if rErr != nil {
			return fmt.Errorf("启动新版本失败（%v），自动恢复失败，旧程序保留在 %s：%w", err, backup, rErr)
		}
		if restartErr := s.ctl("restart"); restartErr != nil {
			return fmt.Errorf("启动新版本失败（%v），已恢复旧程序到 %s，但重启旧服务失败：%w", err, s.exe, restartErr)
		}
		if verifyErr := s.waitForVersion(failedPID, ""); verifyErr != nil {
			return fmt.Errorf("启动新版本失败（%v），已恢复旧程序到 %s，但未能确认旧服务恢复就绪：%w", err, s.exe, verifyErr)
		}
		return fmt.Errorf("启动新版本失败，已恢复原程序并确认旧服务恢复就绪：%w", err)
	}
	cleanupRollback(s.exe)
	return nil
}

func (s userService) swapAndVerify(st serviceState, oldVersion, wantVersion string, installFn func() error) error {
	return s.swapAndVerifyWithRestore(st, oldVersion, wantVersion, installFn, os.Rename)
}

func (s userService) swapAndVerifyWithRestore(
	st serviceState,
	oldVersion, wantVersion string,
	installFn func() error,
	restoreRename func(string, string) error,
) error {
	if st.active != "active" && st.active != "inactive" && st.active != "failed" {
		return errors.New("服务正在切换状态，请稍后重试")
	}
	dir, err := os.MkdirTemp(filepath.Dir(s.exe), ".upgrade-*")
	if err != nil {
		return err
	}
	keepDir := false
	defer func() {
		if !keepDir {
			os.Remove(dir)
		}
	}()
	prev := filepath.Join(dir, "previous")
	if err = os.Link(s.exe, prev); err != nil {
		return err
	}
	if err = installFn(); err != nil {
		curSt, curErr := os.Lstat(s.exe)
		prevSt, prevErr := os.Lstat(prev)
		if curErr != nil || (prevErr == nil && !os.SameFile(curSt, prevSt)) {
			if restore := restoreRename(prev, s.exe); restore != nil {
				keepDir = true
				return fmt.Errorf("更新失败（%v），恢复失败，旧程序保留在 %s：%w", err, prev, restore)
			}
			return fmt.Errorf("更新失败，已恢复原程序：%w", err)
		}
		os.Remove(prev)
		return err
	}
	if st.active == "active" {
		err = s.ctl("restart")
		if err == nil {
			err = s.waitForVersion(st.pid, wantVersion)
		}
		if err != nil {
			failedPID := 0
			if cur, sErr := s.state(); sErr == nil && cur.pid != st.pid {
				failedPID = cur.pid
			}
			if restore := restoreRename(prev, s.exe); restore != nil {
				keepDir = true
				return fmt.Errorf("更新失败（%v），恢复失败，旧程序保留在 %s：%w", err, prev, restore)
			}
			if restartErr := s.ctl("restart"); restartErr != nil {
				return fmt.Errorf("更新失败（%v），已恢复旧程序到 %s，但重启旧服务失败：%w", err, s.exe, restartErr)
			}
			if verifyErr := s.waitForVersion(failedPID, oldVersion); verifyErr != nil {
				return fmt.Errorf("更新失败（%v），已恢复旧程序到 %s，但未能确认旧服务恢复就绪：%w", err, s.exe, verifyErr)
			}
			return fmt.Errorf("更新失败，已恢复原程序并确认旧服务恢复就绪：%w", err)
		}
		cleanupRollback(s.exe)
		return os.Remove(prev)
	}
	// Stopped/failed service: verify exact version first, then keep the rollback
	// backup until the service actually starts and confirms readiness.
	if err = s.verifyOfflineBinary(wantVersion); err != nil {
		if restore := restoreRename(prev, s.exe); restore != nil {
			keepDir = true
			return fmt.Errorf("更新失败（%v），恢复失败，旧程序保留在 %s：%w", err, prev, restore)
		}
		return fmt.Errorf("更新失败，已恢复原程序：%w", err)
	}
	if err = savePendingRollback(s.exe, prev); err != nil {
		if restore := restoreRename(prev, s.exe); restore != nil {
			keepDir = true
			return fmt.Errorf("保存回滚备份失败（%v），恢复失败，旧程序保留在 %s：%w", err, prev, restore)
		}
		return fmt.Errorf("保存回滚备份失败，已恢复原程序：%w", err)
	}
	return nil
}

func (s userService) waitForVersion(avoidPID int, wantVersion string) error {
	deadline := time.Now().Add(upgradeWaitTimeout)
	for time.Now().Before(deadline) {
		st, err := s.state()
		if err != nil {
			return err
		}
		if st.active == "failed" {
			return errors.New("服务启动失败并已退出")
		}
		if st.active == "active" && st.pid > 0 && st.pid != avoidPID {
			if c, err := s.session(st); err == nil {
				if d, err := c.status(); err == nil {
					if wantVersion == "" || d.Version == wantVersion {
						return nil
					}
					return fmt.Errorf("服务版本不符（期望 %s，实际 %s）", safeText(wantVersion), safeText(d.Version))
				}
			}
		}
		time.Sleep(upgradePollInterval)
	}
	return errors.New("等待服务就绪超时")
}
