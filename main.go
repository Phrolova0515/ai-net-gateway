package main

import (
	"bytes"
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
	"sync"
	"time"

	"github.com/gofrs/flock"
)

//go:embed dist
var assets embed.FS

const host = "127.0.0.1:7810"

func init() { runtime.LockOSThread() }

type instance struct{ Addr, Wake string }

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
	// Use only the network chosen in AI Net, never another CLI's unattended login.
	for _, key := range []string{"TS_CONTROL_URL", "TS_AUTHKEY", "TS_AUTH_KEY", "TS_CLIENT_SECRET", "TS_CLIENT_ID", "TS_ID_TOKEN", "TS_AUDIENCE"} {
		os.Unsetenv(key)
	}
	if len(os.Args) > 1 {
		attachConsole()
	}
	headless := flag.Bool("headless", runtime.GOOS == "linux", "在后台运行本地服务")
	role := flag.String("mode", "", "manager / device")
	name := flag.String("name", defaultName(), "组网名称")
	control := flag.String("control", "", "Headscale HTTPS 地址")
	terminal := flag.Bool("ssh", false, "允许已配对的管理端连接本机 SSH 服务")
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
	path := filepath.Join(dir, "instance.json")
	if flag.NArg() > 0 {
		var current instance
		if loadJSON(path, &current) != nil || !current.valid() {
			log.Fatal("请先启动 AI Net")
		}
		client(flag.Args(), current.Addr)
		return
	}
	var p profile
	if *role != "" {
		p = profile{*role, *name, *control, *terminal}
	}
	if *live {
		p = profile{Role: "external"}
	}
	if err := launch(dir, path, p, *headless, *agents); err != nil {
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
func launch(dir, path string, p profile, headless, agents bool) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock := flock.New(filepath.Join(dir, "session.lock"))
	ok, err := lock.TryLock()
	if err != nil {
		return err
	}
	if !ok {
		return focus(path)
	}
	defer lock.Unlock()
	ln, err := listenUI()
	if err != nil {
		return err
	}
	defer ln.Close()
	ui, _ := fs.Sub(assets, "dist")
	a := &application{dir: dir, addr: ln.Addr().String(), owner: rand.Text(), wakeKey: rand.Text(), files: http.FileServer(http.FS(ui)), wake: make(chan struct{}, 1), quit: make(chan struct{}, 1)}
	if agents {
		a.agent = rand.Text()
		fmt.Println("AINET_AGENT_TOKEN =", a.agent)
	}
	if p.Role == "" {
		if err := loadJSON(a.profileFile(), &p); err != nil {
			a.notice = "无法读取上次设置，请重新选择模式。"
			p = profile{}
		}
	}
	if p.Role != "" {
		if err := a.selectMode(p); err != nil {
			a.notice = err.Error()
		}
	}
	server := http.Server{Handler: a, ReadTimeout: 10 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 60 * time.Second}
	if err := saveJSON(path, instance{a.addr, a.wakeKey}); err != nil {
		return err
	}
	defer os.Remove(path)
	initialNotice, initialNode := a.notice, a.node
	if runtime.GOOS == "windows" && initialNotice == "" {
		if exe, err := executablePath(); err == nil {
			if _, err := os.Lstat(exe + ".ainet-rollback"); err == nil {
				a.onReady = sync.OnceFunc(func() { cleanupRollback(exe) })
			}
		}
	}
	go server.Serve(ln)
	defer func() {
		server.Close()
		a.mu.Lock()
		a.stop()
		a.mu.Unlock()
	}()
	address := "http://" + a.addr + "/#" + a.owner
	if headless {
		fmt.Println("AI Net · 私人管理链接", address)
		if a.onReady != nil {
			a.onReady()
		}
		ctx, done := signal.NotifyContext(context.Background(), shutdownSignals()...)
		defer done()
		if initialNotice != "" {
			fmt.Println(initialNotice)
		}
		if initialNode != nil {
			go a.deviceSetup(ctx, initialNode)
		}
		for {
			select {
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
		if l.Role != "device" || len(ds) > 0 {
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

func client(args []string, host string) {
	var r request
	switch {
	case len(args) == 1 && args[0] == "devices":
		r.Action = "refresh"
	case len(args) == 3 && args[0] == "check":
		r = request{Action: "run", Device: args[1], Check: args[2]}
	default:
		log.Fatal("ainet devices | ainet check <id> system|uptime|disk")
	}
	key := os.Getenv("AINET_AGENT_TOKEN")
	if key == "" {
		log.Fatal("请设置本次会话的 AINET_AGENT_TOKEN")
	}
	body, _ := json.Marshal(r)
	req, _ := http.NewRequest("POST", "http://"+host+"/api", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	c := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		log.Fatal("无法连接本机网关，请先启动 AI Net")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		if resp.StatusCode == 401 {
			log.Fatal("请检查本次会话的 AINET_AGENT_TOKEN")
		}
		io.Copy(os.Stderr, resp.Body)
		os.Exit(1)
	}
	data, err := io.ReadAll(resp.Body)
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
