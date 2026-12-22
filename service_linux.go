package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

const serviceName = "ai-net.service"

// The service and the menu run as the same user. Keep the executable outside
// the download directory and keep the original state directory across upgrades.
const serviceTemplate = `# Managed by AI Net
[Unit]
Description=AI Net
StartLimitIntervalSec=0

[Service]
Type=exec
Environment=%s
ExecStart="%%h/.local/share/ai-net/ainet" -service
Restart=on-failure
RestartSec=10s
TimeoutStopSec=30s
UMask=0077
NoNewPrivileges=yes

[Install]
WantedBy=default.target
`

type systemCommand func(string, ...string) (string, error)

func runSystem(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	if name == "loginctl" && len(args) > 0 && args[0] == "enable-linger" {
		cmd.Stdin = os.Stdin
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return "", fmt.Errorf("%s 执行失败：%s", name, detail)
	}
	return strings.TrimSpace(string(out)), nil
}

type userService struct {
	home, dir, unit, exe string
	run                  systemCommand
}

func servicePaths(home, config, dir string, run systemCommand) (userService, error) {
	if !filepath.IsAbs(dir) || !filepath.IsAbs(home) || !filepath.IsAbs(config) || strings.ContainsAny(dir, "\r\n\x00") {
		return userService{}, errors.New("后台服务需要绝对路径，请检查 HOME、XDG_CONFIG_HOME 和 AINET_HOME")
	}
	return userService{
		home: home, dir: dir, unit: filepath.Join(config, "systemd/user", serviceName),
		exe: filepath.Join(home, ".local/share/ai-net/ainet"), run: run,
	}, nil
}
func (s userService) unitData() []byte {
	env := strconv.Quote("AINET_HOME=" + strings.ReplaceAll(s.dir, "%", "%%"))
	return fmt.Appendf(nil, serviceTemplate, env)
}

func (s userService) installed() (bool, error) {
	st, err := os.Lstat(s.unit)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !st.Mode().IsRegular() {
		return false, errors.New("发现同名服务，请先检查 " + s.unit)
	}
	b, err := os.ReadFile(s.unit)
	if err != nil {
		return false, err
	}
	if !bytes.Equal(b, s.unitData()) {
		return false, errors.New("同名服务的配置或数据目录不同，已保留原文件：" + s.unit)
	}
	return true, nil
}

func (s userService) ctl(action string, options ...string) error {
	args := append([]string{"--user", action}, options...)
	_, err := s.run("systemctl", append(args, serviceName)...)
	return err
}

func (s userService) reload() error {
	_, err := s.run("systemctl", "--user", "daemon-reload")
	return err
}

func (s userService) linger() (bool, error) {
	out, err := s.run("loginctl", "show-user", strconv.Itoa(os.Getuid()), "--property=Linger", "--value")
	return out == "yes", err
}

type serviceState struct {
	active, enabled string
	pid             int
}

func (s userService) state() (serviceState, error) {
	out, err := s.run("systemctl", "--user", "show", serviceName, "--property=ActiveState,UnitFileState,MainPID,FragmentPath")
	var st serviceState
	if err != nil {
		return st, err
	}
	for line := range strings.SplitSeq(out, "\n") {
		k, v, _ := strings.Cut(line, "=")
		switch k {
		case "MainPID":
			st.pid, _ = strconv.Atoi(v)
		case "ActiveState":
			st.active = v
		case "UnitFileState":
			st.enabled = v
		case "FragmentPath":
			if v != "" && v != s.unit {
				return st, errors.New("systemd 加载了其他同名服务")
			}
		}
	}
	if st.active == "" {
		return st, errors.New("无法读取服务状态")
	}
	return st, nil
}

func writeExclusive(path string, src io.Reader, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, writeErr := io.Copy(f, src)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

// Only install in an unused slot. In particular, never copy over another
// executable or change the profile of an already running foreground process.
func (s userService) install(p profile, source string) (err error) {
	if err = validateProfile(p); err != nil {
		return err
	}
	if present, e := s.installed(); e != nil {
		return e
	} else if present {
		return errors.New("服务已安装")
	}
	files, err := s.run("systemctl", "--user", "list-unit-files", "--no-legend", "--no-pager")
	if err != nil {
		return fmt.Errorf("无法连接 systemd 用户服务，请使用已登录的普通用户运行：%w", err)
	}
	for line := range strings.SplitSeq(files, "\n") {
		if f := strings.Fields(line); len(f) > 0 && f[0] == serviceName {
			return errors.New("已有同名 systemd 服务，已取消安装")
		}
	}
	if err = os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	lock := flock.New(filepath.Join(s.dir, "session.lock"))
	ok, err := lock.TryLock()
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("请先退出正在运行的 AI Net 前台实例")
	}
	defer lock.Unlock()
	profilePath := filepath.Join(s.dir, "profile.json")
	prior, err := os.ReadFile(profilePath)
	hadProfile := err == nil
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()
	if err = writeExclusive(s.exe, src, 0700); err != nil {
		return fmt.Errorf("无法安装程序，已有文件不会被覆盖：%w", err)
	}
	defer func() {
		if err != nil {
			os.Remove(s.exe)
		}
	}()
	if err = s.installGuard(true); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			s.removeGuard()
		}
	}()
	if err = writeExclusive(s.unit, bytes.NewReader(s.unitData()), 0600); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.Remove(s.unit)
			s.reload()
		}
	}()
	if err = s.reload(); err != nil {
		return err
	}
	if err = saveJSON(profilePath, p); err != nil {
		return err
	}
	defer func() {
		if err == nil {
			return
		}
		if hadProfile {
			err = errors.Join(err, os.WriteFile(profilePath, prior, 0600))
		} else {
			err = errors.Join(err, os.Remove(profilePath))
		}
	}()
	defer func() {
		if err != nil {
			s.ctl("disable", "--now")
		}
	}()
	if err = s.ctl("enable"); err != nil {
		return err
	}
	st, err := s.state()
	if err != nil {
		return err
	}
	if st.enabled != "enabled" {
		return errors.New("systemd 未确认服务已启用，请检查用户服务目录")
	}
	if on, e := s.linger(); e != nil {
		return fmt.Errorf("无法确认该账号能否开机常驻：%w", e)
	} else if !on {
		if _, err = s.run("loginctl", "enable-linger", strconv.Itoa(os.Getuid())); err != nil {
			return fmt.Errorf("未能开启常驻。请管理员执行 sudo loginctl enable-linger %d，然后以原账号重试：%w", os.Getuid(), err)
		}
		if on, e = s.linger(); e != nil || !on {
			return errors.New("未能确认当前账户的 Linger 状态")
		}
	}
	if err = lock.Unlock(); err != nil {
		return err
	}
	return s.ctl("start")
}

func (s userService) uninstall() error {
	ok, err := s.installed()
	if err != nil || !ok {
		return err
	}
	guarded, err := s.guardInstalled()
	if err != nil {
		return err
	}
	if err = s.ctl("disable", "--now"); err != nil {
		return err
	}
	if err = os.Remove(s.unit); err != nil {
		return err
	}
	if guarded {
		if err = s.removeGuard(); err != nil {
			return err
		}
	}
	cleanupRollback(s.exe)
	if err = os.Remove(s.exe); err != nil && !os.IsNotExist(err) {
		return err
	}
	return errors.Join(s.reload(), s.removeCommand())
}

func (s userService) logs() (string, error) {
	return s.run("journalctl", "--user", "--unit="+serviceName, "--lines=30", "--no-pager", "--output=short-iso")
}
