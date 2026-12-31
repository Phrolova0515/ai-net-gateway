package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type application struct {
	dir, addr, owner, agent, wakeKey string
	serviceMode                      bool
	files                            http.Handler
	mu                               sync.RWMutex
	active                           profile
	node                             *link
	gateway                          *gateway
	notice                           string
	updating                         atomic.Bool
	installed                        atomic.Pointer[updateInfo]
	onReady                          func()
	wake                             chan struct{}
	quit                             chan struct{}
}
type setup struct {
	profile
	networkInfo
	DefaultName    string        `json:"defaultName"`
	Version        string        `json:"version"`
	Repo           string        `json:"repo"`
	UpdateGuard    bool          `json:"updateGuard,omitempty"`
	Busy           bool          `json:"busy,omitempty"`
	ConfirmStartup bool          `json:"confirmStartup,omitempty"`
	Paired         []Device      `json:"paired"`
	ManagerQuality *quality      `json:"managerQuality,omitempty"`
	SSHService     string        `json:"sshService,omitempty"`
	Code           string        `json:"code,omitempty"`
	Mac            *macTools     `json:"mac,omitempty"`
	DesktopPeer    string        `json:"desktopPeer,omitempty"`
	DesktopPermit  string        `json:"desktopPermit,omitempty"`
	DesktopTarget  string        `json:"desktopTarget,omitempty"`
	DesktopMode    string        `json:"desktopMode,omitempty"`
	DesktopError   string        `json:"desktopError,omitempty"`
	DesktopHealth  *streamHealth `json:"desktopHealth,omitempty"`
}
type edit struct {
	profile
	Action    string        `json:"action"`
	Code      string        `json:"code"`
	ID        string        `json:"id"`
	URL       string        `json:"url"`
	Selection string        `json:"selection"`
	Stream    streamOptions `json:"stream"`
}

var invalidName = regexp.MustCompile("[^a-z0-9-]+")

func defaultName() string {
	name, _ := os.Hostname()
	name = strings.Trim(invalidName.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if name == "" {
		return "ainet"
	}
	return strings.TrimRight(name[:min(len(name), 50)], "-")
}
func validateProfile(p profile) error {
	if p.Role != "device" && p.Role != "manager" {
		return errors.New("请选择管理端或设备端")
	}
	if len(p.Name) < 1 || len(p.Name) > 63 || invalidName.MatchString(p.Name) || strings.Trim(p.Name, "-") != p.Name {
		return errors.New("设备名限 1 至 63 位小写字母、数字和中间的短横线")
	}
	if p.Control != "" && !validControlURL(p.Control) {
		return errors.New("请输入有效的 Headscale HTTPS 地址")
	}
	return nil
}

func validControlURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(raw, "?#") || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if u.Port() == "" {
		return true
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	return err == nil && port > 0
}
func (a *application) profileFile() string { return filepath.Join(a.dir, "profile.json") }
func (a *application) networkDir(p profile) string {
	return filepath.Join(a.dir, fmt.Sprintf("%s-%x", p.Role, sha256.Sum256([]byte(p.Control))))
}
func (a *application) stop() {
	if g := a.gateway; g != nil {
		g.mu.Lock()
		g.pendingMeasure = false
		if g.cancelProbes != nil {
			g.cancelProbes()
		}
		g.stopAll()
		clear(g.grants)
		clear(g.revoked)
		clear(g.manualLocks)
		g.mu.Unlock()
	}
	if a.node != nil {
		a.node.close()
	}
	a.active = profile{}
	a.gateway = nil
	a.node = nil
	a.notice = ""
}
func (a *application) busyLocked() bool {
	return (a.gateway != nil && a.gateway.isBusy()) || (a.node != nil && a.node.desktop.busy())
}

func (a *application) selectMode(p profile) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p.Role != "" && p.Role != "external" {
		if err := validateProfile(p); err != nil {
			return err
		}
	}
	if a.busyLocked() {
		return errors.New("请先结束任务、终端和远程桌面会话")
	}
	a.stop()
	var gate workGate
	if a.serviceMode {
		gate = serviceGate(a.dir)
	}
	switch p.Role {
	case "":
	case "external":
		a.gateway = newGateway()
	default:
		dir := a.networkDir(p)
		m, err := startNetwork(dir, p)
		if err != nil {
			return fmt.Errorf("无法启动内置组网：%w", err)
		}
		l, err := newLink(p, m, filepath.Join(dir, "pairings.json"), gate)
		if err != nil {
			m.close()
			return fmt.Errorf("无法启动组网服务：%w", err)
		}
		a.node = l
		if p.Role == "manager" {
			a.gateway = newGateway()
			a.gateway.autoAgent = true
			a.gateway.discover = l.discover
			a.gateway.execute = l.execute
			a.gateway.desktopLink = l
			a.gateway.probe = l.probe
			gw := a.gateway
			l.mu.Lock()
			l.onRecover = gw.recoverAfterWake
			l.mu.Unlock()
		}
	}
	if a.gateway != nil {
		a.gateway.gate = gate
	}
	a.active = p
	if p.Role == "external" {
		return nil
	}
	if err := saveJSON(a.profileFile(), p); err != nil {
		a.stop()
		return err
	}
	return nil
}
func (a *application) notifySystemWake() {
	a.mu.RLock()
	l := a.node
	g := a.gateway
	a.mu.RUnlock()
	if l != nil {
		l.triggerRecovery("system-wake")
		return
	}
	if g != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			g.recoverAfterWake(ctx)
		}()
	}
}

func (a *application) setup(ctx context.Context, q edit) (setup, error) {
	result := setup{DefaultName: defaultName(), Version: appVersion, Repo: releaseRepo, Paired: []Device{}}
	result.ConfirmStartup = q.Action == "status" && a.onReady != nil
	switch q.Action {
	case "choose":
		if a.serviceMode {
			release, err := serviceGate(a.dir).enter()
			if err != nil {
				return result, err
			}
			defer release()
		}
		if err := a.selectMode(q.profile); err != nil {
			return result, err
		}
	case "mac-autostart-on", "mac-autostart-off", "mac-install-cli", "mac-remove-cli", "mac-install-skill":
		if runtime.GOOS != "darwin" {
			return result, errors.New("仅 macOS 支持该系统集成操作")
		}
		env, err := currentMacEnv()
		if err != nil {
			return result, err
		}
		switch q.Action {
		case "mac-autostart-on":
			err = env.enableAutostart()
		case "mac-autostart-off":
			err = env.disableAutostart()
		case "mac-install-cli":
			err = env.installCLI()
		case "mac-remove-cli":
			err = env.removeCLI()
		case "mac-install-skill":
			_, err = installSkillAt(env.home)
		}
		if err != nil {
			return result, err
		}
	}
	result.Mac = currentMacStatus()
	a.mu.RLock()
	result.profile = a.active
	result.Message = a.notice
	l, g := a.node, a.gateway
	if a.serviceMode && q.Action == "status" {
		result.UpdateGuard = true
		result.Busy = a.busyLocked()
	}
	// Keep the selected network alive until both sides have saved the pairing.
	switch q.Action {
	case "pair", "forget", "issue", "cancel", "desktop-pair", "desktop-start", "desktop-stop", "permit-desktop", "disconnect-desktop":
		defer a.mu.RUnlock()
	default:
		a.mu.RUnlock()
	}
	if l == nil {
		return result, nil
	}
	var err error
	switch q.Action {
	case "issue":
		result.Code, err = l.issue(ctx)
	case "pair":
		err = l.pair(ctx, q.Code)
	case "check-ssh":
		if l.Role != "device" || !l.SSH {
			return result, errors.New("设备端未允许 SSH")
		}
		result.SSHService = localSSHStatus(ctx, "127.0.0.1:22")
	case "desktop-pair", "desktop-start", "desktop-stop":
		err = l.controlDesktop(ctx, q)
	case "permit-desktop":
		if l.Role != "manager" || !l.Desktop || q.ID == "" {
			return result, errors.New("请在管理端启用本机桌面并选择设备")
		}
		_, peers, e := l.list(ctx)
		if e != nil {
			return result, e
		}
		var target Device
		for _, d := range peers {
			if d.ID == q.ID && d.Online {
				target = d
				break
			}
		}
		if target.ID == "" || !l.allowed(ctx, target) {
			return result, errors.New("请选择已配对或可见的在线设备")
		}
		l.desktop.mu.Lock()
		if l.desktop.permitted != "" && l.desktop.permitted != q.ID {
			l.desktop.mu.Unlock()
			return result, errors.New("请先撤回另一台设备的桌面授权")
		}
		l.desktop.permitted = q.ID
		l.desktop.mu.Unlock()
	case "disconnect-desktop":
		l.desktop.mu.Lock()
		l.desktop.permitted = ""
		if s := l.desktop.active; s != nil {
			s.cancel()
		}
		l.desktop.mu.Unlock()
	case "forget":
		err = l.forget(q.ID)
		if err == nil && g != nil {
			g.refresh(ctx)
		}
	case "cancel":
		l.mu.Lock()
		l.invite = ""
		l.inviteFails = 0
		l.mu.Unlock()
	}
	if err != nil {
		return result, err
	}
	result.networkInfo, result.Paired, err = l.list(ctx)
	if err != nil {
		return result, err
	}
	if l.Role == "device" {
		result.ManagerQuality = l.managerQuality(result.Paired)
	}
	l.desktop.mu.Lock()
	result.DesktopPermit = l.desktop.permitted
	if l.desktop.outgoing != nil {
		result.DesktopHealth = l.desktop.outgoing.health.Load()
	}
	result.DesktopTarget, result.DesktopMode, result.DesktopError = l.desktop.target, l.desktop.mode, l.desktop.lastError
	if s := l.desktop.active; s != nil && s.ctx.Err() == nil {
		result.DesktopPeer = s.peer.IP
	}
	l.desktop.mu.Unlock()
	l.mu.Lock()
	if l.invite != "" && time.Now().Before(l.expires) {
		result.Code = result.IP + "/" + l.invite
	}
	l.mu.Unlock()
	if q.Action == "login" {
		u, e := url.Parse(result.Login)
		if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return result, errors.New("等待认证链接")
		}
		err = openLogin(result.Login)
	}
	return result, err
}
func notifyUI(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (a *application) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self' ws://"+a.addr+"; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Host != a.addr || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+a.addr) {
		http.Error(w, "仅限本机", 403)
		return
	}
	switch r.URL.Path {
	case "/setup", "/wake":
		token := a.owner
		if r.URL.Path == "/wake" {
			token = a.wakeKey
		}
		if r.Method != "POST" || !equalBearer(r.Header.Get("Authorization"), token) || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "请重新打开 AI Net。", 401)
			return
		}
		if r.URL.Path == "/wake" {
			notifyUI(a.wake)
			w.WriteHeader(204)
			return
		}
		var q edit
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&q) != nil {
			http.Error(w, "请求无效", 400)
			return
		}
		if q.Action == "ready" {
			if a.onReady != nil && !a.updating.Load() && a.installed.Load() == nil {
				a.onReady()
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if q.Action == "quit" {
			if a.serviceMode {
				http.Error(w, "当前以 Linux 后台服务运行，请使用终端菜单 ainet 或 systemctl --user 管理服务", 409)
				return
			}
			notifyUI(a.quit)
			w.WriteHeader(204)
			return
		}
		if q.Action == "open-release" {
			target := q.URL
			if target == "" {
				target = "https://github.com/" + releaseRepo + "/releases"
			}
			if !allowedRepoHTMLURL(target, releaseRepo) {
				http.Error(w, "无效的发布页地址", 400)
				return
			}
			if err := openLogin(target); err != nil {
				http.Error(w, err.Error(), 409)
				return
			}
			w.WriteHeader(204)
			return
		}
		if q.Action == "check-update" {
			if installed := a.installed.Load(); installed != nil {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(installed)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
			defer cancel()
			info, err := releaseUpdater().check(ctx)
			if err != nil {
				http.Error(w, err.Error(), 409)
				return
			}
			if a.serviceMode && info.Available {
				info.CanInstall = false
				info.Selection = ""
				info.Message = "当前以 Linux 后台服务运行，请使用终端菜单 ainet（选项 7）执行带回滚保护的在线更新。"
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(info)
			return
		}
		if q.Action == "apply-update" {
			if a.serviceMode {
				http.Error(w, "当前以 Linux 后台服务运行，请使用终端菜单 ainet（选项 7）执行带回滚保护的在线更新", 409)
				return
			}
			a.mu.RLock()
			busy := a.busyLocked()
			a.mu.RUnlock()
			if busy {
				http.Error(w, "请先结束任务、终端和远程桌面会话后再更新", 409)
				return
			}
			if !a.updating.CompareAndSwap(false, true) {
				http.Error(w, "正在下载更新，请稍候", 409)
				return
			}
			defer a.updating.Store(false)
			if a.installed.Load() != nil {
				http.Error(w, "更新已安装，请重启 AI Net", 409)
				return
			}
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(3 * time.Minute))
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
			defer cancel()
			info, err := releaseUpdater().apply(ctx, q.Selection, "")
			if err != nil {
				http.Error(w, err.Error(), 409)
				return
			}
			a.installed.Store(&info)
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(info)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 16*time.Second)
		defer cancel()
		res, err := a.setup(ctx, q)
		if err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(res)
	case "/api", "/terminal", "/exec", "/fs", "/tunnel":
		a.mu.RLock()
		g, node := a.gateway, a.node
		a.mu.RUnlock()
		if g == nil {
			http.Error(w, "请先选择管理端模式", 409)
			return
		}
		switch r.URL.Path {
		case "/terminal":
			if node == nil {
				http.NotFound(w, r)
				return
			}
			node.terminalSession(w, r, g, a.owner)
			return
		case "/exec":
			if node == nil {
				http.Error(w, "仅内置管理端模式支持远端命令执行", 409)
				return
			}
			a.handleExec(w, r, g, node)
			return
		case "/fs":
			if node == nil {
				http.Error(w, "仅内置管理端模式支持远端文件操作", 409)
				return
			}
			a.handleFS(w, r, g, node)
			return
		case "/tunnel":
			if node == nil {
				http.Error(w, "仅内置管理端模式支持端口透传", 409)
				return
			}
			node.tunnelSession(w, r, g, a.owner, a.agent)
			return
		}
		handler(g, a.addr, a.owner, a.agent, a.files).ServeHTTP(w, r)
	default:
		a.files.ServeHTTP(w, r)
	}
}
