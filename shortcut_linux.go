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
			if st.active == "active" {
				if _, err := s.preflightUpdate(st); err != nil {
					return err
				}
			}
			v, err := m.pick("用当前文件 "+safeText(appVersion)+" 替换服务程序，保留配置，运行中的服务将重启。请确认文件来源可信。\n[1] 更新并安装 ainet 命令（按需配置 Bash PATH）  [0] 返回", "0", "01")
			if err != nil || v == "0" {
				return err
			}
			if err = s.upgrade(st, "/proc/self/exe"); err != nil {
				return err
			}
			if st.active == "active" {
				fmt.Fprintln(m.out, "服务已更新。")
			} else {
				fmt.Fprintln(m.out, "新程序已安装，下次启动时将验证服务，失败会自动恢复旧版。")
			}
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
	upgradeWaitTimeout  = 30 * time.Second
	upgradePollInterval = 300 * time.Millisecond
)

func (s userService) upgrade(st serviceState, source string) error {
	return s.swapAndVerify(st, "", appVersion, func(target string) error {
		src, err := os.Open(source)
		if err != nil {
			return err
		}
		defer src.Close()
		return writeExclusive(target, src, 0700)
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

func (s userService) binaryVersion(path string) (string, error) {
	out, err := s.run(path, "-version")
	if err != nil {
		return "", fmt.Errorf("程序自检失败：%w", err)
	}
	v, ok := parseBinaryVersion(out)
	if !ok {
		return "", fmt.Errorf("无法识别版本号：%s", safeText(out))
	}
	return v, nil
}

func (s userService) startOrRestart(st serviceState) error {
	rec, err := pendingRecord(s.exe)
	if err != nil {
		return err
	}
	if rec.After == "" {
		return s.ctl("restart")
	}
	release, err := serviceGate(s.dir).acquire(true)
	if err != nil {
		return err
	}
	defer release()
	if err = s.ensureGuard(); err != nil {
		return err
	}
	return s.restartPending(st, rec, os.Rename)
}

func (s userService) restartPending(st serviceState, rec rollbackRecord, restore func(string, string) error) error {
	err := s.ctl("restart")
	if err == nil {
		// systemctl returns after the post-start check. Also verify the PID and
		// version when using a manager that hasn't loaded the new hooks yet.
		if rec.Version == "" {
			rec.Version, err = s.binaryVersion(s.exe)
		}
		if err == nil {
			err = s.waitForVersion(st.pid, rec.Version)
		}
	}
	if err == nil {
		return s.confirmUpgrade(rec)
	}
	failedPID := 0
	if cur, e := s.state(); e == nil && cur.pid != st.pid {
		failedPID = cur.pid
	}
	if e := restorePending(s.exe, rec, restore); e != nil {
		return fmt.Errorf("更新失败（%v），自动恢复失败：%w", err, e)
	}
	if e := s.ctl("restart"); e != nil {
		return fmt.Errorf("更新失败（%v），已恢复旧程序到 %s，但重启旧服务失败：%w", err, s.exe, e)
	}
	if e := s.waitForVersion(failedPID, rec.OldVersion); e != nil {
		return fmt.Errorf("更新失败（%v），已恢复旧程序到 %s，但未能确认旧服务恢复就绪：%w", err, s.exe, e)
	}
	return fmt.Errorf("更新失败，已恢复原程序并确认旧服务恢复就绪：%w", err)
}

func (s userService) swapAndVerify(st serviceState, oldVersion, wantVersion string, stage func(string) error) error {
	if st.active != "active" && st.active != "inactive" && st.active != "failed" {
		return errors.New("服务正在切换状态，请稍后重试")
	}
	dir, err := os.MkdirTemp(filepath.Dir(s.exe), ".stage-*")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	next := filepath.Join(dir, "next")
	defer os.Remove(next)
	if err = stage(next); err != nil {
		return err
	}
	if err = os.Chmod(next, 0700); err != nil {
		return err
	}
	if st.active != "active" {
		got, err := s.binaryVersion(next)
		if err != nil {
			return err
		}
		if got != wantVersion {
			return fmt.Errorf("新程序版本不符（期望 %s，实际 %s）", safeText(wantVersion), safeText(got))
		}
	}
	// Downloading can take minutes. Recheck under the lock after staging so
	// sessions begun during the download are protected too.
	release, err := serviceGate(s.dir).acquire(true)
	if err != nil {
		return err
	}
	defer release()
	now, err := s.state()
	if err != nil {
		return err
	}
	if now.active != st.active || now.pid != st.pid {
		return errors.New("服务状态已变化，请重新检查更新")
	}
	if st.active == "active" {
		d, err := s.updateStatus(st)
		if err != nil {
			return err
		}
		if oldVersion != "" && d.Version != oldVersion {
			return errors.New("服务版本已变化，请重新检查更新")
		}
		oldVersion = d.Version
	}
	if err = s.ensureGuard(); err != nil {
		return err
	}
	rec, err := stageRollback(s.exe, next, oldVersion, wantVersion)
	if err != nil {
		return err
	}
	if st.active != "active" {
		return nil
	}
	return s.restartPending(st, rec, os.Rename)
}

func (s userService) waitForVersion(avoidPID int, wantVersion string) error {
	return s.waitReady(avoidPID, wantVersion, s.state)
}

func (s userService) waitReady(avoidPID int, wantVersion string, state func() (serviceState, error)) error {
	deadline := time.Now().Add(upgradeWaitTimeout)
	for time.Now().Before(deadline) {
		st, err := state()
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
