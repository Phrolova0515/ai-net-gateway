package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"golang.org/x/term"
)

func interactiveLinux() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

type consoleMenu struct {
	service userService
	in      *bufio.Scanner
	out     io.Writer
	source  string
}

func linuxMenu(dir string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	s, err := servicePaths(home, config, dir, runSystem)
	if err != nil {
		return err
	}
	src, err := os.Executable()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock := flock.New(filepath.Join(dir, "menu.lock"))
	ok, err := lock.TryLock()
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("另一个终端已打开管理菜单")
	}
	defer lock.Unlock()
	m := consoleMenu{s, bufio.NewScanner(os.Stdin), os.Stdout, src}
	return m.run()
}

func (m *consoleMenu) ask(label, def string) (string, error) {
	fmt.Fprint(m.out, label)
	if def != "" {
		fmt.Fprintf(m.out, " [%s]", safeText(def))
	}
	fmt.Fprint(m.out, " > ")
	if !m.in.Scan() {
		if err := m.in.Err(); err != nil {
			return "", err
		}
		return "", io.EOF
	}
	value := strings.TrimSpace(m.in.Text())
	if value == "" {
		return def, nil
	}
	return value, nil
}

func (m *consoleMenu) pick(label, def, choices string) (string, error) {
	for {
		v, err := m.ask(label, def)
		if err != nil {
			return "", err
		}
		if len(v) == 1 && strings.Contains(choices, v) {
			return v, nil
		}
		fmt.Fprintln(m.out, "请输入菜单中的数字。")
	}
}

func (m *consoleMenu) run() error {
	for {
		installed, err := m.service.installed()
		if err != nil {
			return err
		}
		var saved profile
		if err = loadJSON(filepath.Join(m.service.dir, "profile.json"), &saved); err != nil {
			return fmt.Errorf("无法读取原配置，文件已保留：%w", err)
		}
		if !installed {
			fmt.Fprintf(m.out, "\nAI Net %s · 首次安装\n\n  [1] 安装为设备端    [2] 安装为管理端    [0] 退出\n", appVersion)
			role, err := m.pick("请选择", "1", "012")
			if err != nil || role == "0" {
				return err
			}
			err = m.configure(saved, role, true)
			if errors.Is(err, io.EOF) {
				return err
			}
			if err != nil {
				fmt.Fprintln(m.out, err)
			}
			continue
		}
		st, err := m.service.state()
		if err != nil {
			return err
		}
		m.summary(st, saved)
		fmt.Fprintln(m.out, `
  [1] 连接详情与登录    [2] 修改配置
  [3] 网络诊断          [4] 查看运行日志
  [5] 启动或重启服务    [6] 停止服务
  [7] 检查更新          [8] 卸载服务
  [9] 本地更新或安装 ainet 命令
  [0] 退出菜单，保持服务当前状态`)
		option, err := m.pick("请选择", "1", "0123456789")
		if err != nil || option == "0" {
			return err
		}
		err = m.action(option, st, saved)
		if errors.Is(err, io.EOF) {
			return err
		}
		if err != nil {
			fmt.Fprintln(m.out, err)
		}
	}
}

func (m *consoleMenu) configure(saved profile, role string, install bool) error {
	p := profile{Role: "device"}
	if role == "2" {
		p.Role = "manager"
	}
	fmt.Fprintln(m.out, "\n  [1] 自建 Headscale    [2] Tailscale 官方服务    [0] 返回")
	provider := "1"
	if !install && saved.Control == "" {
		provider = "2"
	}
	network, err := m.pick("选择组网方式", provider, "012")
	if err != nil || network == "0" {
		return err
	}
	if network == "1" {
		for {
			addr, err := m.ask("控制服务器（域名或 IPv4，可带端口，0 返回）", saved.Control)
			if err != nil || addr == "0" {
				return err
			}
			if addr != "" && !strings.Contains(addr, "://") {
				addr = "https://" + addr
			}
			p.Control = addr
			if addr != saved.Control {
				p.Control = strings.TrimRight(addr, "/")
			}
			if validControlURL(p.Control) {
				break
			}
			fmt.Fprintln(m.out, "请输入有效的 HTTPS 地址，例如 https://example.org:8443。")
		}
	}
	name := saved.Name
	if name == "" {
		name = defaultName()
	}
	for {
		p.Name, err = m.ask("设备名称", name)
		if err != nil {
			return err
		}
		p.Name = strings.ToLower(p.Name)
		if err = validateProfile(p); err == nil {
			break
		}
		fmt.Fprintln(m.out, err)
	}
	if p.Role == "device" {
		def := "2"
		if saved.Role == "device" && saved.SSH {
			def = "1"
		}
		ssh, err := m.pick("允许已授权的管理端使用本机 SSH？  [1] 允许  [2] 关闭  [0] 返回", def, "012")
		if err != nil || ssh == "0" {
			return err
		}
		p.SSH = ssh == "1"
	}
	fmt.Fprintln(m.out)
	printProfile(m.out, p)
	if p.Control != "" && p.Role == "device" {
		fmt.Fprintln(m.out, "注册后，Headscale 授权的管理端（"+managerTag+"）可读取系统信息、运行时间和磁盘用量。")
	}
	if saved.Role != "" && (p.Control != saved.Control || saved.Role != p.Role) {
		fmt.Fprintln(m.out, "切换网络或角色需要单独注册，原有身份会保留。")
	}
	if install {
		fmt.Fprintln(m.out, "安装当前用户的 systemd 服务并启用 Linger，用户未登录时也会运行。\n安装 ~/.local/bin/ainet，按需在 Bash 启动文件中添加 PATH。")
	} else {
		fmt.Fprintln(m.out, "保存后将重新连接，正在使用的连接可能中断。")
	}
	confirm, err := m.pick("[1] 保存并启动  [0] 取消", "0", "01")
	if err != nil || confirm == "0" {
		return err
	}
	if install {
		if err = m.service.install(p, m.source); err != nil {
			return err
		}
		m.setupCommand()
		fmt.Fprintln(m.out, "已启用开机自启，正在连接后台服务…")
	} else {
		st, err := m.service.state()
		if err != nil {
			return err
		}
		if st.active != "active" {
			return errors.New("请先用选项 5 启动服务再修改配置")
		}
		c, err := m.service.session(st)
		if err != nil {
			return err
		}
		var d setup
		if err = c.post(edit{Action: "choose", profile: p}, &d); err != nil {
			return err
		}
	}
	return m.connect()
}

func printProfile(w io.Writer, p profile) {
	role := "设备端"
	if p.Role == "manager" {
		role = "管理端"
	}
	fmt.Fprintf(w, "本机        %s · %s\n控制服务器  %s\n", safeText(p.Name), role, controlName(p.Control))
	if p.Role == "device" {
		val := "未允许"
		if p.SSH {
			val = "已允许"
		}
		fmt.Fprintln(w, "SSH 转发   ", val)
	}
}

func (m *consoleMenu) summary(st serviceState, p profile) {
	fmt.Fprintf(m.out, "\nAI Net %s · 服务管理\n\n", appVersion)
	printProfile(m.out, p)
	state := map[string]string{"active": "运行中", "inactive": "已停止", "activating": "启动中", "deactivating": "停止中", "failed": "启动失败"}[st.active]
	if state == "" {
		state = safeText(st.active)
	}
	boot := "未启用"
	if st.enabled == "enabled" {
		on, err := m.service.linger()
		switch {
		case err != nil:
			boot = "无法确认 Linger"
		case on:
			boot = "已启用"
		default:
			boot = "仅登录后启动，未启用 Linger"
		}
	}
	fmt.Fprintf(m.out, "系统服务    %s\n开机自启    %s\n", state, boot)
	if st.active != "active" {
		return
	}
	c, err := m.service.session(st)
	if err == nil {
		var d setup
		d, err = c.status()
		if err == nil {
			if d.Version != appVersion {
				fmt.Fprintln(m.out, "服务版本   ", safeText(d.Version))
				if m.source != m.service.exe {
					fmt.Fprintln(m.out, "当前文件与服务版本不同。使用此文件更新服务请选 9。")
				}
			}
			printNetwork(m.out, d)
			return
		}
	}
	fmt.Fprintln(m.out, err)
}

func (m *consoleMenu) connect() error {
	for {
		var c instance
		var d setup
		var err error
		for i := 0; i < 12; i++ {
			if i > 0 {
				time.Sleep(350 * time.Millisecond)
			}
			st, e := m.service.state()
			if e != nil {
				return e
			}
			if st.active == "inactive" || st.active == "failed" {
				return errors.New("服务未运行，请先选择 5 启动")
			}
			if c, err = m.service.session(st); err != nil {
				continue
			}
			d, err = c.status()
			if err != nil || d.Stage == "Running" || d.Login != "" || d.Stage == "NeedsMachineAuth" {
				break
			}
		}
		if err != nil {
			return err
		}
		printNetwork(m.out, d)
		if d.Stage != "Running" {
			if d.Login != "" {
				width, _, _ := term.GetSize(int(os.Stdout.Fd()))
				printLogin(m.out, d.Login, width, os.Getenv("TERM") != "dumb")
			} else if d.Stage != "NeedsMachineAuth" {
				fmt.Fprintln(m.out, "暂未收到登录地址，服务会继续尝试连接。返回后可按 3 检查网络。")
			}
			v, err := m.ask("回车刷新登录状态，输入 0 返回", "")
			if err != nil || v == "0" {
				return err
			}
			continue
		}
		if d.Managed && d.Role == "device" {
			fmt.Fprintln(m.out, "注册完成，可以关闭终端。")
			return nil
		}
		if d.Role == "manager" {
			fmt.Fprintf(m.out, "仅在本机打开私人管理链接，请勿分享\nhttp://%s/#%s\n", c.Addr, c.Owner)
			if d.Managed {
				return nil
			}
			v, err := m.pick("[1] 生成配对码  [0] 返回", "0", "01")
			if err != nil || v == "0" {
				return err
			}
			if err = c.post(edit{Action: "issue"}, &d); err != nil {
				return err
			}
			fmt.Fprintln(m.out, "一次性配对码（10 分钟内有效）", safeText(d.Code))
			return nil
		}
		if len(d.Paired) > 0 {
			return nil
		}
		code, err := m.ask("粘贴管理端配对码，输入 0 稍后配对", "")
		if err != nil || code == "0" {
			return err
		}
		if code == "" {
			continue
		}
		if err = c.post(edit{Action: "pair", Code: code}, &d); err != nil {
			fmt.Fprintln(m.out, err)
			continue
		}
		fmt.Fprintln(m.out, "配对完成，可以关闭终端。")
		return nil
	}
}

func (m *consoleMenu) action(option string, st serviceState, p profile) error {
	switch option {
	case "1":
		return m.connect()
	case "2":
		def := "1"
		if p.Role == "manager" {
			def = "2"
		}
		role, err := m.pick("[1] 设备端  [2] 管理端  [0] 返回", def, "012")
		if err != nil || role == "0" {
			return err
		}
		return m.configure(p, role, false)
	case "3":
		return m.diagnose(st, p)
	case "4":
		logs, err := m.service.logs()
		if err == nil {
			fmt.Fprintln(m.out, logs)
		}
		return err
	case "5":
		if st.active == "active" {
			ok, err := m.pick("重启将中断当前连接  [1] 确认  [0] 返回", "0", "01")
			if err != nil || ok == "0" {
				return err
			}
		}
		return m.service.startOrRestart(st)
	case "6":
		ok, err := m.pick("停止后本次开机将无法远程访问  [1] 确认  [0] 返回", "0", "01")
		if err != nil || ok == "0" {
			return err
		}
		return m.service.ctl("stop")
	case "7":
		return m.update(st)
	case "9":
		return m.localUpdate(st)
	case "8":
		ok, err := m.pick("卸载服务和快捷命令，保留配置、配对和账户 Linger  [1] 确认  [0] 返回", "0", "01")
		if err != nil || ok == "0" {
			return err
		}
		if err = m.service.uninstall(); err != nil {
			return err
		}
		fmt.Fprintln(m.out, "已卸载后台服务。")
		return io.EOF
	}
	return nil
}
