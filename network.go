package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
)

type profile struct {
	Role    string `json:"role"`
	Name    string `json:"name"`
	Control string `json:"control"`
	SSH     bool   `json:"ssh"`
}
type networkInfo struct {
	Stage   string `json:"stage"`
	Login   string `json:"login"`
	IP      string `json:"ip"`
	Message string `json:"message"`
}

type mesh interface {
	info(context.Context) (networkInfo, []Device, error)
	listen(string) (net.Listener, error)
	dial(context.Context, Device, string) (net.Conn, error)
	identify(context.Context, string) (Device, error)
	close()
}

type tailnet struct {
	server *tsnet.Server
	local  *local.Client
}

func startNetwork(dir string, p profile) (*tailnet, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	s := &tsnet.Server{Dir: dir, Hostname: p.Name, ControlURL: p.Control, UserLogf: func(string, ...any) {}}
	lc, err := s.LocalClient()
	if err != nil {
		return nil, err
	}
	return &tailnet{s, lc}, nil
}

func pickAddr(ips []netip.Addr) string {
	var best netip.Addr
	for _, a := range ips {
		if a.IsValid() && a.Zone() == "" && a.IsGlobalUnicast() && !a.Is4In6() && (a.Is4() || !best.IsValid()) {
			best = a
		}
	}
	if !best.IsValid() {
		return ""
	}
	return best.String()
}

func (t *tailnet) info(ctx context.Context) (networkInfo, []Device, error) {
	st, err := t.local.Status(ctx)
	if err != nil {
		return networkInfo{}, nil, err
	}
	n := networkInfo{Stage: st.BackendState, Login: st.AuthURL, IP: pickAddr(st.TailscaleIPs)}
	var devices []Device
	for _, p := range st.Peer {
		if p == nil || p.ID == "" || p.Expired {
			continue
		}
		ip := pickAddr(p.TailscaleIPs)
		if ip == "" {
			continue
		}
		devices = append(devices, Device{string(p.ID), p.HostName, p.OS, ip, p.Online})
	}
	return n, devices, nil
}
func (t *tailnet) identify(ctx context.Context, addr string) (Device, error) {
	w, err := t.local.WhoIs(ctx, addr)
	if err != nil || w.Node == nil || w.Node.StableID == "" || !w.Node.Hostinfo.Valid() {
		return Device{}, errors.New("无法核实对端身份")
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return Device{}, err
	}
	remoteIP, err := netip.ParseAddr(host)
	if err != nil {
		return Device{}, err
	}
	var addrs []netip.Addr
	matched := false
	for _, pfx := range w.Node.Addresses {
		a := pfx.Addr()
		if a == remoteIP {
			matched = true
		}
		addrs = append(addrs, a)
	}
	ip := remoteIP.String()
	if len(addrs) > 0 {
		if !matched {
			return Device{}, errors.New("无法核实对端地址")
		}
		if primary := pickAddr(addrs); primary != "" {
			ip = primary
		}
	}
	return Device{string(w.Node.StableID), strings.TrimSuffix(w.Node.Name, "."), w.Node.Hostinfo.OS(), ip, true}, nil
}
func (t *tailnet) listen(port string) (net.Listener, error) { return t.server.Listen("tcp", ":"+port) }
func (t *tailnet) dial(ctx context.Context, d Device, port string) (net.Conn, error) {
	// tsnet can dial non-tailnet destinations. Only dial a current, exact peer.
	n, peers, err := t.info(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range peers {
		if n.Stage == "Running" && p.ID == d.ID && p.IP == d.IP && p.Online {
			return t.server.Dial(ctx, "tcp", net.JoinHostPort(p.IP, port))
		}
	}
	return nil, errors.New("组网身份或在线状态已变更，请刷新")
}
func (t *tailnet) close() { t.server.Close() }

func saveJSON(path string, data any) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
func loadJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

const (
	peerPort          = "17810"
	terminalPort      = "17811"
	maxDeviceChecks   = 4
	maxSSHForwards    = 8
	maxInviteFailures = 5
)

type link struct {
	profile
	mesh          mesh
	path          string
	mu            sync.Mutex
	paired        map[string]Device
	probe         probe
	managerSample *managerSample
	pairing       bool
	invite        string
	inviteFails   int
	expires       time.Time
	checkSem      chan struct{}
	sshSem        chan struct{}
	httpServer    *http.Server
	terminal      net.Listener
	ctx           context.Context
	cancel        context.CancelFunc
}

func newLink(p profile, m *tailnet, path string) (*link, error) {
	l := &link{
		profile:  p,
		mesh:     m,
		probe:    networkProbe(m.local),
		path:     path,
		paired:   map[string]Device{},
		checkSem: make(chan struct{}, maxDeviceChecks),
		sshSem:   make(chan struct{}, maxSSHForwards),
	}
	if err := loadJSON(path, &l.paired); err != nil {
		return nil, err
	}
	ln, err := m.listen(peerPort)
	if err != nil {
		return nil, err
	}
	l.ctx, l.cancel = context.WithCancel(context.Background())
	l.httpServer = &http.Server{Handler: http.HandlerFunc(l.peerRequest), ReadTimeout: 8 * time.Second, WriteTimeout: 16 * time.Second, MaxHeaderBytes: 8192}
	if p.Role == "device" && p.SSH {
		l.terminal, err = m.listen(terminalPort)
		if err != nil {
			ln.Close()
			l.cancel()
			return nil, err
		}
		go l.forwardSSH()
	}
	if p.Role == "device" && len(l.paired) == 1 {
		go l.resumeManager(m.local)
	}
	go l.httpServer.Serve(ln)
	return l, nil
}

// On a quick reboot the manager can still be sending to a previous session.
// Initiate traffic from the restarted device once the saved peer is online.
// DISCO measures the path but does not exercise the IP layer.
func (l *link) resumeManager(client *local.Client) {
	delay := 200 * time.Millisecond
	for attempts := 0; attempts < 3; {
		_, peers, err := l.list(l.ctx)
		if err == nil {
			if len(peers) != 1 || !l.allowed(peers[0]) {
				return
			}
			if peers[0].Online {
				ip, err := netip.ParseAddr(peers[0].IP)
				if err != nil {
					return
				}
				attempts++
				ctx, cancel := context.WithTimeout(l.ctx, 4*time.Second)
				reply, err := client.Ping(ctx, ip, tailcfg.PingTSMP)
				cancel()
				if err == nil && reply != nil && reply.Err == "" {
					return
				}
			}
		}
		select {
		case <-l.ctx.Done():
			return
		case <-time.After(delay):
			delay = min(2*delay, 15*time.Second)
		}
	}
}
func (l *link) close() {
	l.mu.Lock()
	l.cancel()
	l.mu.Unlock()
	l.httpServer.Close()
	if l.terminal != nil {
		l.terminal.Close()
	}
	l.mesh.close()
}
func (l *link) allowed(d Device) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	p, ok := l.paired[d.ID]
	return ok && p.IP == d.IP && (l.ctx == nil || l.ctx.Err() == nil)
}

// The caller holds l.mu so retirement and persistence cannot cross.
func (l *link) update(d Device, remove bool) error {
	if l.ctx != nil && l.ctx.Err() != nil {
		return errors.New("组网已切换，请刷新后重试")
	}
	next := make(map[string]Device)
	for id, p := range l.paired {
		if id != d.ID {
			next[id] = p
		}
	}
	if !remove {
		next[d.ID] = d
	}
	if err := saveJSON(l.path, next); err != nil {
		return err
	}
	l.paired = next
	l.managerSample = nil
	return nil
}
func (l *link) forget(id string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	d, ok := l.paired[id]
	if !ok {
		return errors.New("没有该配对")
	}
	return l.update(d, true)
}
func (l *link) list(ctx context.Context) (networkInfo, []Device, error) {
	n, peers, err := l.mesh.info(ctx)
	if err != nil {
		return n, nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	result := []Device{}
	for _, d := range l.paired {
		d.Online = false
		for _, p := range peers {
			if p.ID == d.ID && p.IP == d.IP && n.Stage == "Running" {
				d = p
				break
			}
		}
		result = append(result, d)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return n, result, nil
}
func (l *link) discover(ctx context.Context) ([]Device, error) {
	_, ds, err := l.list(ctx)
	return ds, err
}
func (l *link) issue(ctx context.Context) (string, error) {
	n, _, err := l.mesh.info(ctx)
	if err != nil || l.Role != "manager" || n.IP == "" || n.Stage != "Running" {
		return "", errors.New("请先连接管理端网络")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.invite = rand.Text()
	l.inviteFails = 0
	l.expires = time.Now().Add(10 * time.Minute)
	return n.IP + "/" + l.invite, nil
}

type peerMessage struct {
	Code  string `json:"code,omitempty"`
	Check string `json:"check,omitempty"`
}
type peerResult struct {
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
}

func (l *link) peerRequest(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" || r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	d, err := l.mesh.identify(r.Context(), r.RemoteAddr)
	var msg peerMessage
	if err != nil || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&msg) != nil {
		http.Error(w, "禁止访问", 403)
		return
	}
	if l.Role == "manager" {
		l.mu.Lock()
		defer l.mu.Unlock()
		if !equalSecret(msg.Code, l.invite) || !time.Now().Before(l.expires) {
			if l.invite != "" {
				l.inviteFails++
				if l.inviteFails >= maxInviteFailures {
					l.invite = ""
					l.inviteFails = 0
				}
			}
			http.Error(w, "配对码无效或已过期", 403)
			return
		}
		if err = l.update(d, false); err != nil {
			http.Error(w, "无法保存配对", 500)
			return
		}
		l.invite = ""
		l.inviteFails = 0
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(peerResult{})
		return
	}
	if !l.allowed(d) || msg.Check == "" {
		http.Error(w, "设备未授权", 403)
		return
	}
	if l.checkSem != nil {
		select {
		case l.checkSem <- struct{}{}:
			defer func() { <-l.checkSem }()
		default:
			http.Error(w, "设备正忙，请稍后重试", 429)
			return
		}
	}
	out, err := localCheck(r.Context(), msg.Check)
	result := peerResult{Output: out}
	if err != nil {
		result.Error = err.Error()
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func (l *link) call(ctx context.Context, d Device, msg peerMessage) (string, error) {
	client := &http.Client{Timeout: 14 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return l.mesh.dial(ctx, d, peerPort)
	}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	b, _ := json.Marshal(msg)
	req, _ := http.NewRequestWithContext(ctx, "POST", "http://ainet.internal/", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New("设备连接失败，请检查两端的网络状态和访问权限")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		return "", errors.New("设备正忙，请稍后重试")
	}
	if resp.StatusCode != 200 {
		return "", errors.New("对端拒绝请求，请检查配对码、配对状态和权限")
	}
	var result peerResult
	if err = json.NewDecoder(io.LimitReader(resp.Body, 128<<10)).Decode(&result); err != nil {
		return "", errors.New("设备响应无效")
	}
	if result.Error != "" {
		return result.Output, errors.New(result.Error)
	}
	return result.Output, nil
}

func (l *link) pair(ctx context.Context, code string) error {
	if l.Role != "device" {
		return errors.New("请在设备端输入配对码")
	}
	ip, secret, ok := strings.Cut(strings.TrimSpace(code), "/")
	addr, err := netip.ParseAddr(ip)
	if !ok || err != nil || len(secret) != 26 {
		return errors.New("请粘贴完整配对码")
	}
	_, peers, err := l.mesh.info(ctx)
	if err != nil {
		return err
	}
	l.mu.Lock()
	if len(l.paired) > 0 {
		l.mu.Unlock()
		return errors.New("请先解除已有配对")
	}
	if l.pairing {
		l.mu.Unlock()
		return errors.New("正在配对中，请稍候")
	}
	l.pairing = true
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.pairing = false
		l.mu.Unlock()
	}()
	var target Device
	found := false
	for _, p := range peers {
		if p.IP == addr.String() && p.Online {
			target = p
			found = true
			break
		}
	}
	if !found {
		return errors.New("当前网络中没有找到在线的管理端")
	}
	if _, err := l.call(ctx, target, peerMessage{Code: secret}); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.paired) > 0 {
		return errors.New("请先解除已有配对")
	}
	return l.update(target, false)
}

func (l *link) execute(ctx context.Context, d Device, user, cmd string) (string, error) {
	if l.allowed(d) {
		for _, key := range []string{"system", "disk", "uptime"} {
			if cmd != "" && cmd == command(d.OS, key) {
				return l.call(ctx, d, peerMessage{Check: key})
			}
		}
	}
	return "", errors.New("设备未配对或检查项不受支持")
}
