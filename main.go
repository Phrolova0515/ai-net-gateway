package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"
)

//go:embed dist
var assets embed.FS

const host = "127.0.0.1:7810"

func init() { runtime.LockOSThread() }

type instance struct {
	Addr, Wake string
	// Local CLI clients read the session agent token from this 0600 file.
	Agent string `json:",omitempty"`
	// Only systemd instances expose a menu session, in the 0600 instance file.
	Owner string `json:",omitempty"`
	PID   int    `json:",omitempty"`
}

type launchOptions struct {
	headless, agents, service bool
}

func (s instance) valid() bool {
	ip, port, err := net.SplitHostPort(s.Addr)
	return err == nil && ip == "127.0.0.1" && port != "" && s.Wake != ""
}
func focus(path string) error {
	c := http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for range 30 {
		var prev instance
		if loadJSON(path, &prev) == nil && prev.valid() {
			req, err := http.NewRequest("POST", "http://"+prev.Addr+"/wake", nil)
			if err != nil {
				return err
			}
			req.Header.Set("Authorization", "Bearer "+prev.Wake)
			req.Header.Set("Content-Type", "application/json")
			resp, err := c.Do(req)
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == 204 {
					return nil
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("已有 AI Net 实例正在启动或未响应，请稍后重试。")
}

func main() {
	if len(os.Args) == 2 && strings.HasPrefix(os.Args[1], "-guard-") {
		if err := serviceGuard(os.Args[1]); err != nil {
			log.Fatal(err)
		}
		return
	}
	// Use only the network chosen in AI Net, never another CLI's unattended login.
	for _, key := range []string{"TS_CONTROL_URL", "TS_AUTHKEY", "TS_AUTH_KEY", "TS_CLIENT_SECRET", "TS_CLIENT_ID", "TS_ID_TOKEN", "TS_AUDIENCE"} {
		os.Unsetenv(key)
	}
	if len(os.Args) > 1 {
		attachConsole()
	}
	headless := flag.Bool("headless", runtime.GOOS == "linux", "在前台运行无窗口控制台")
	var service bool
	if runtime.GOOS == "linux" {
		flag.BoolVar(&service, "service", false, "由 systemd 使用已保存的配置启动")
	}
	enroll := flag.Bool("enroll", false, "从标准输入读取 JSON，首次自动注册设备后退出")
	role := flag.String("mode", "", "manager / device")
	name := flag.String("name", defaultName(), "组网名称")
	control := flag.String("control", "", "Headscale HTTPS 地址")
	desktop := flag.Bool("desktop", false, "允许通过 Sunshine 控制本机桌面，管理端还需指定设备")
	desktopControl := flag.Bool("desktop-control", false, "允许设备端通过 Moonlight 连接管理端桌面")
	terminal := flag.Bool("ssh", false, "允许已授权的管理端连接本机 SSH 服务")
	live := flag.Bool("live", false, "使用外部 Tailscale 客户端")
	agents := flag.Bool("agents", false, "生成 Agent 会话令牌")
	showVer := flag.Bool("version", false, "显示版本信息")
	flag.Parse()
	if *showVer {
		fmt.Printf("AI Net %s (%s)\n", appVersion, releaseRepo)
		return
	}
	dir := os.Getenv("AINET_HOME")
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			showError(err)
			return
		}
		dir = filepath.Join(base, "AI Net")
	}
	if *enroll {
		if flag.NFlag() != 1 || flag.NArg() != 0 {
			log.Fatal("-enroll 需单独使用，请通过标准输入提供注册信息")
		}
		ctx, stop := signal.NotifyContext(context.Background(), shutdownSignals()...)
		defer stop()
		if err := enrollDevice(ctx, dir, os.Stdin); err != nil {
			log.Fatal(err)
		}
		fmt.Println("设备入网成功，后续启动 AI Net 将复用已保存的设备身份")
		return
	}
	path := filepath.Join(dir, "instance.json")
	if service && (flag.NFlag() != 1 || flag.NArg() != 0) {
		log.Fatal("服务模式只使用已保存的配置")
	}
	if len(os.Args) == 1 && interactiveLinux() {
		if err := linuxMenu(dir); err != nil && !errors.Is(err, io.EOF) {
			log.Fatal(err)
		}
		return
	}
	if flag.NArg() > 0 {
		if handleLocalCLI(flag.Args()) {
			return
		}
		var current instance
		if loadJSON(path, &current) != nil || !current.valid() {
			log.Fatal("请先启动 AI Net")
		}
		client(flag.Args(), current)
		return
	}
	var p profile
	if *role != "" {
		p = profile{Role: *role, Name: *name, Control: *control, SSH: *terminal, Desktop: *desktop, DesktopControl: *desktopControl}
	}
	if *live {
		p = profile{Role: "external"}
	}
	if err := launch(dir, path, p, launchOptions{headless: *headless, agents: *agents, service: service}); err != nil {
		if *headless {
			log.Fatal(err)
		}
		showError(err)
	}
}

func listenUI() (net.Listener, error) {
	ln, err := net.Listen("tcp4", host)
	if err != nil {
		return net.Listen("tcp4", "127.0.0.1:0")
	}
	return ln, nil
}
func launch(dir, path string, p profile, opts launchOptions) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock := flock.New(filepath.Join(dir, "session.lock"))
	ok, err := lock.TryLock()
	if err != nil {
		return err
	}
	if !ok {
		if opts.service {
			return errors.New("已有前台实例，请先退出该实例")
		}
		return focus(path)
	}
	defer lock.Unlock()
	ln, err := listenUI()
	if err != nil {
		return err
	}
	defer ln.Close()
	ui, _ := fs.Sub(assets, "dist")
	a := &application{dir: dir, addr: ln.Addr().String(), owner: rand.Text(), agent: rand.Text(), wakeKey: rand.Text(), serviceMode: opts.service, files: http.FileServer(http.FS(ui)), wake: make(chan struct{}, 1), quit: make(chan struct{}, 1)}
	if opts.agents {
		fmt.Println("AINET_AGENT_TOKEN =", a.agent)
	}
	if p.Role == "" {
		if err := loadJSON(a.profileFile(), &p); err != nil {
			a.notice = "无法读取上次设置，请重新选择模式。"
			p = profile{}
		}
	}
	if opts.service {
		if err := validateProfile(p); err != nil {
			return fmt.Errorf("请在菜单中重新配置服务：%w", err)
		}
	}
	if p.Role != "" {
		if err := a.selectMode(p); err != nil {
			if opts.service {
				return err
			}
			a.notice = err.Error()
		}
	}
	server := http.Server{Handler: a, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	defer func() {
		server.Close()
		a.mu.Lock()
		a.stop()
		a.mu.Unlock()
	}()
	current := instance{Addr: a.addr, Wake: a.wakeKey, Agent: a.agent}
	if opts.service {
		current.Owner, current.PID = a.owner, os.Getpid()
	}
	if err := saveJSON(path, current); err != nil {
		return err
	}
	defer os.Remove(path)
	defer setSystemWakeHandler(a.notifySystemWake)()
	initialNotice, initialNode := a.notice, a.node
	if runtime.GOOS == "windows" && initialNotice == "" {
		if exe, err := executablePath(); err == nil {
			if _, err := os.Lstat(exe + ".ainet-rollback"); err == nil {
				a.onReady = sync.OnceFunc(func() { cleanupRollback(exe) })
			}
		}
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(ln) }()
	address := "http://" + a.addr + "/#" + a.owner
	if opts.headless {
		if opts.service {
			fmt.Println("AI Net", appVersion, "服务已启动", p.Role, p.Name)
		} else {
			fmt.Println("AI Net · 私人管理链接", address)
		}
		if a.onReady != nil {
			a.onReady()
		}
		ctx, done := signal.NotifyContext(context.Background(), shutdownSignals()...)
		defer done()
		if initialNotice != "" {
			fmt.Println(initialNotice)
		}
		if initialNode != nil && !opts.service {
			go a.deviceSetup(ctx, initialNode)
		}
		for {
			select {
			case err := <-served:
				return err
			case <-ctx.Done():
				return nil
			case <-a.quit:
				return nil
			case <-a.wake:
				if runtime.GOOS == "linux" {
					continue
				}
				return desktop(dir, address, a.wake, a.quit)
			}
		}
	}
	return desktop(dir, address, a.wake, a.quit)
}

// On a headless board the first login and pairing can be completed via the terminal.
func (a *application) deviceSetup(ctx context.Context, l *link) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	last := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.ctx.Done():
			return
		case <-tick.C:
		}
		n, ds, err := l.list(ctx)
		if err != nil {
			continue
		}
		if n.Login != "" && n.Login != last {
			last = n.Login
			fmt.Println("请在浏览器中完成组网登录", last)
		}
		if n.Stage != "Running" {
			continue
		}
		if l.Role != "device" || n.Managed || len(ds) > 0 {
			fmt.Println("网络已连接", n.IP)
			return
		}
		fmt.Print("请输入管理端配对码并回车：")
		var code string
		if _, err := fmt.Scanln(&code); err != nil {
			return
		}
		a.mu.RLock()
		if a.node != l {
			a.mu.RUnlock()
			return
		}
		err = l.pair(ctx, code)
		a.mu.RUnlock()
		if err != nil {
			fmt.Println(err)
			continue
		}
		fmt.Println("已配对，设备端正在运行")
		return
	}
}

func client(args []string, current instance) {
	if len(args) == 1 && args[0] == "token" {
		if current.Agent == "" {
			log.Fatal("当前运行中的 AI Net 未提供 Agent 令牌，请使用 -agents 启动或更新版本")
		}
		fmt.Println(current.Agent)
		return
	}
	key := resolveAgentToken(current)
	if key == "" {
		log.Fatal("请设置本次会话的 AINET_AGENT_TOKEN")
	}
	switch args[0] {
	case "exec":
		if err := runCLIExec(args[1:], current, key); err != nil {
			log.Fatal(err)
		}
		return
	case "ls":
		if err := runCLILS(args[1:], current, key); err != nil {
			log.Fatal(err)
		}
		return
	case "read":
		if err := runCLIRead(args[1:], current, key); err != nil {
			log.Fatal(err)
		}
		return
	case "write":
		if err := runCLIWrite(args[1:], current, key); err != nil {
			log.Fatal(err)
		}
		return
	case "cp":
		if err := runCLICp(args[1:], current, key); err != nil {
			log.Fatal(err)
		}
		return
	case "proxy":
		if err := runCLIProxy(args[1:], current, key); err != nil {
			log.Fatal(err)
		}
		return
	case "forward":
		if err := runCLIForward(args[1:], current, key); err != nil {
			log.Fatal(err)
		}
		return
	}
	var r request
	switch {
	case len(args) == 1 && args[0] == "devices":
		r.Action = "refresh"
	case len(args) == 2 && args[0] == "grant":
		r = request{Action: "grant", Device: args[1], User: "local"}
	case len(args) == 3 && args[0] == "check":
		r = request{Action: "run", Device: args[1], Check: args[2]}
	default:
		log.Fatal("ainet token | devices | grant <id> | check <id> system|uptime|disk | exec <id> [--cwd ...] [--] <cmd...> | ls <id> [path] | read <id> <path> | write <id> <path> | cp <src> <dst> | proxy <id> <port> | forward <id> <local>:<remote> | install-skill")
	}
	data, err := postManagerJSON(current.Addr, key, "/api", r, 30*time.Second)
	if err != nil {
		log.Fatal(err)
	}
	var result struct{ Status, Warning string }
	if json.Unmarshal(data, &result) != nil {
		log.Fatal("网关响应格式错误")
	}
	os.Stdout.Write(data)
	if result.Warning != "" || (r.Action == "run" && result.Status != "done") {
		os.Exit(1)
	}
}

func handleLocalCLI(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "install-skill":
		home, err := os.UserHomeDir()
		if err != nil {
			log.Fatal(err)
		}
		dst, err := installSkillAt(home)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println("已安装 AI Net Agent Skill：", dst)
		return true
	case "install-cli", "remove-cli", "autostart":
		if runtime.GOOS != "darwin" {
			log.Fatal("该命令仅用于 macOS（Linux 请直接运行 ainet 进入管理菜单）")
		}
		env, err := currentMacEnv()
		if err != nil {
			log.Fatal(err)
		}
		switch args[0] {
		case "install-cli":
			if err := env.installCLI(); err != nil {
				log.Fatal(err)
			}
			fmt.Println("已安装全局命令：", env.cliPath())
			fmt.Println(`新终端自动生效；当前终端可执行一次：export PATH="$PATH:$HOME/.local/bin"`)
		case "remove-cli":
			if err := env.removeCLI(); err != nil {
				log.Fatal(err)
			}
			fmt.Println("已卸载全局 ainet 命令及 PATH 配置。")
		case "autostart":
			if len(args) != 2 {
				log.Fatal("用法：ainet autostart on | off | status")
			}
			switch args[1] {
			case "on":
				if err := env.enableAutostart(); err != nil {
					log.Fatal(err)
				}
				fmt.Println("已开启登录后自动启动：", env.launchAgentPath())
			case "off":
				if err := env.disableAutostart(); err != nil {
					log.Fatal(err)
				}
				fmt.Println("已关闭登录后自动启动。")
			case "status":
				state, target, err := env.autostartState()
				switch state {
				case "enabled":
					fmt.Println("已开启：", env.launchAgentPath())
				case "stale":
					fmt.Printf("路径已失效（当前指向 %s），请运行 ainet autostart on 修复或 ainet autostart off 移除。\n", target)
				case "conflict":
					log.Fatal(err)
				default:
					if err != nil {
						log.Fatal(err)
					}
					fmt.Println("未开启")
				}
			default:
				log.Fatal("用法：ainet autostart on | off | status")
			}
		}
		return true
	}
	return false
}
