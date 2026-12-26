package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	maxExecOutputBytes = 256 << 10
	defaultExecTimeout = 60 * time.Second
	maxExecTimeout     = 10 * time.Minute
	maxDeviceExecs     = 6
	maxDeviceTunnels   = 16
	defaultFSReadLimit = 256 << 10
	maxFSReadLimit     = 4 << 20
	maxFSWriteBytes    = 16 << 20
	maxFSEntries       = 2000
)

type execRequest struct {
	Command    string   `json:"command,omitempty"`
	Args       []string `json:"args,omitempty"`
	Cwd        string   `json:"cwd,omitempty"`
	Shell      string   `json:"shell,omitempty"`
	TimeoutSec int      `json:"timeoutSec,omitempty"`
}

type execResult struct {
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exitCode"`
	Cwd        string `json:"cwd,omitempty"`
	DurationMs int64  `json:"durationMs"`
	Truncated  bool   `json:"truncated,omitempty"`
	Error      string `json:"error,omitempty"`
}

type fsRequest struct {
	Op     string `json:"op"`
	Path   string `json:"path,omitempty"`
	Offset int64  `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Mkdir  bool   `json:"mkdir,omitempty"`
	Data   []byte `json:"data,omitempty"`
}

type fsEntry struct {
	Name    string    `json:"name"`
	IsDir   bool      `json:"isDir"`
	Size    int64     `json:"size"`
	Mode    string    `json:"mode"`
	ModTime time.Time `json:"modTime"`
}

type fsResult struct {
	Path      string    `json:"path,omitempty"`
	Entries   []fsEntry `json:"entries,omitempty"`
	Truncated bool      `json:"truncated,omitempty"`
	Data      []byte    `json:"data,omitempty"`
	Size      int64     `json:"size,omitempty"`
	Offset    int64     `json:"offset,omitempty"`
	Written   int       `json:"written,omitempty"`
	EOF       bool      `json:"eof,omitempty"`
	Error     string    `json:"error,omitempty"`
}

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if left := b.limit - b.buf.Len(); left <= 0 {
		b.truncated = true
		return n, nil
	} else if len(p) > left {
		p = p[:left]
		b.truncated = true
	}
	_, err := b.buf.Write(p)
	return n, err
}

func resolveRemotePath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if strings.ContainsRune(p, '\x00') {
		return "", errors.New("路径包含非法字符")
	}
	if p == "" || p == "~" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return home, nil
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, p[2:]), nil
	}
	return filepath.Clean(p), nil
}

func clampExecTimeout(sec int) time.Duration {
	if sec <= 0 {
		return defaultExecTimeout
	}
	d := time.Duration(sec) * time.Second
	if d < time.Second {
		return time.Second
	}
	if d > maxExecTimeout {
		return maxExecTimeout
	}
	return d
}

func buildExecCmd(ctx context.Context, req execRequest) (*exec.Cmd, error) {
	shell := strings.ToLower(strings.TrimSpace(req.Shell))
	if shell == "" && len(req.Args) > 0 && req.Command == "" {
		if strings.TrimSpace(req.Args[0]) == "" {
			return nil, errors.New("缺少要执行的命令")
		}
		return exec.CommandContext(ctx, req.Args[0], req.Args[1:]...), nil
	}
	cmdStr := req.Command
	if cmdStr == "" && len(req.Args) > 0 {
		cmdStr = strings.Join(req.Args, " ")
	}
	if strings.TrimSpace(cmdStr) == "" {
		return nil, errors.New("缺少要执行的命令")
	}
	if runtime.GOOS == "windows" {
		switch shell {
		case "", "auto", "powershell", "ps":
			wrapped := "[Console]::OutputEncoding=[Text.UTF8Encoding]::new(); $OutputEncoding=[Text.UTF8Encoding]::new(); " + cmdStr
			return exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", wrapped), nil
		case "pwsh":
			wrapped := "[Console]::OutputEncoding=[Text.UTF8Encoding]::new(); $OutputEncoding=[Text.UTF8Encoding]::new(); " + cmdStr
			return exec.CommandContext(ctx, "pwsh", "-NoProfile", "-NonInteractive", "-Command", wrapped), nil
		case "cmd":
			return exec.CommandContext(ctx, "cmd.exe", "/d", "/s", "/c", cmdStr), nil
		default:
			return nil, fmt.Errorf("Windows 不支持指定的 shell: %s", req.Shell)
		}
	}
	switch shell {
	case "", "auto", "sh":
		return exec.CommandContext(ctx, "/bin/sh", "-c", cmdStr), nil
	case "bash":
		return exec.CommandContext(ctx, "bash", "-c", cmdStr), nil
	case "zsh":
		return exec.CommandContext(ctx, "zsh", "-c", cmdStr), nil
	default:
		return nil, fmt.Errorf("不支持指定的 shell: %s", req.Shell)
	}
}

func localExec(parent context.Context, req execRequest) execResult {
	start := time.Now()
	cwd, err := resolveRemotePath(req.Cwd)
	if err != nil {
		return execResult{ExitCode: -1, Error: err.Error(), DurationMs: time.Since(start).Milliseconds()}
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return execResult{ExitCode: -1, Cwd: cwd, Error: fmt.Sprintf("工作目录不存在或不是目录：%s", cwd), DurationMs: time.Since(start).Milliseconds()}
	}
	timeout := clampExecTimeout(req.TimeoutSec)
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	c, err := buildExecCmd(ctx, req)
	if err != nil {
		return execResult{ExitCode: -1, Cwd: cwd, Error: err.Error(), DurationMs: time.Since(start).Milliseconds()}
	}
	c.Dir = cwd
	configureExecProcess(c)
	stdout := &limitedBuffer{limit: maxExecOutputBytes}
	stderr := &limitedBuffer{limit: maxExecOutputBytes}
	c.Stdout = stdout
	c.Stderr = stderr
	c.WaitDelay = 2 * time.Second

	runErr := c.Run()
	res := execResult{
		Stdout:     stdout.buf.String(),
		Stderr:     stderr.buf.String(),
		Cwd:        cwd,
		DurationMs: time.Since(start).Milliseconds(),
		Truncated:  stdout.truncated || stderr.truncated,
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			res.ExitCode = -1
			res.Error = fmt.Sprintf("命令执行超时（超过 %s）", timeout)
		case errors.Is(ctx.Err(), context.Canceled):
			res.ExitCode = -1
			res.Error = "命令已被管理端中止"
		case errors.As(runErr, &exitErr):
			res.ExitCode = exitErr.ExitCode()
		default:
			res.ExitCode = -1
			res.Error = runErr.Error()
		}
	}
	return res
}

func localFS(req fsRequest) fsResult {
	target, err := resolveRemotePath(req.Path)
	if err != nil {
		return fsResult{Error: err.Error()}
	}
	switch req.Op {
	case "ls":
		items, err := os.ReadDir(target)
		if err != nil {
			return fsResult{Path: target, Error: err.Error()}
		}
		entries := make([]fsEntry, 0, min(len(items), maxFSEntries))
		truncated := false
		for _, item := range items {
			info, err := item.Info()
			if err != nil {
				continue
			}
			entries = append(entries, fsEntry{
				Name:    item.Name(),
				IsDir:   item.IsDir(),
				Size:    info.Size(),
				Mode:    info.Mode().String(),
				ModTime: info.ModTime(),
			})
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].IsDir != entries[j].IsDir {
				return entries[i].IsDir
			}
			return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
		})
		if len(entries) > maxFSEntries {
			entries = entries[:maxFSEntries]
			truncated = true
		}
		return fsResult{Path: target, Entries: entries, Truncated: truncated}

	case "read":
		if strings.TrimSpace(req.Path) == "" {
			return fsResult{Error: "请指定要读取的文件路径"}
		}
		f, err := os.Open(target)
		if err != nil {
			return fsResult{Path: target, Error: err.Error()}
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return fsResult{Path: target, Error: err.Error()}
		}
		if st.IsDir() {
			return fsResult{Path: target, Error: "目标路径是目录，请使用 ls 查看"}
		}
		offset := req.Offset
		if offset < 0 {
			offset = 0
		}
		limit := req.Limit
		if limit <= 0 {
			limit = defaultFSReadLimit
		}
		if limit > maxFSReadLimit {
			limit = maxFSReadLimit
		}
		if offset >= st.Size() {
			return fsResult{Path: target, Size: st.Size(), Offset: offset, EOF: true}
		}
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return fsResult{Path: target, Error: err.Error()}
		}
		buf := make([]byte, limit)
		n, rErr := io.ReadFull(f, buf)
		if rErr != nil && !errors.Is(rErr, io.EOF) && !errors.Is(rErr, io.ErrUnexpectedEOF) {
			return fsResult{Path: target, Error: rErr.Error()}
		}
		buf = buf[:n]
		eof := offset+int64(n) >= st.Size() || errors.Is(rErr, io.EOF) || errors.Is(rErr, io.ErrUnexpectedEOF)
		return fsResult{Path: target, Data: buf, Size: st.Size(), Offset: offset, EOF: eof}

	case "write":
		if strings.TrimSpace(req.Path) == "" {
			return fsResult{Error: "请指定要写入的文件路径"}
		}
		if len(req.Data) > maxFSWriteBytes {
			return fsResult{Path: target, Error: fmt.Sprintf("单次写入不能超过 %d 字节", maxFSWriteBytes)}
		}
		dir := filepath.Dir(target)
		if req.Mkdir {
			if err := os.MkdirAll(dir, 0755); err != nil {
				return fsResult{Path: target, Error: err.Error()}
			}
		}
		perm := os.FileMode(0644)
		if st, err := os.Lstat(target); err == nil {
			if !st.Mode().IsRegular() {
				return fsResult{Path: target, Error: "目标路径不是普通文件，拒绝覆盖"}
			}
			perm = st.Mode().Perm()
		} else if !os.IsNotExist(err) {
			return fsResult{Path: target, Error: err.Error()}
		}
		if err := writeAtomicFile(target, req.Data, perm, ".ainet-write-*"); err != nil {
			return fsResult{Path: target, Error: err.Error()}
		}
		return fsResult{Path: target, Written: len(req.Data)}

	default:
		return fsResult{Error: "不支持的文件操作"}
	}
}

func dialLocalLoopback(ctx context.Context, port int) (net.Conn, error) {
	if port < 1 || port > 65535 {
		return nil, errors.New("端口号无效")
	}
	d := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err == nil {
		return conn, nil
	}
	conn6, err6 := d.DialContext(ctx, "tcp6", net.JoinHostPort("::1", strconv.Itoa(port)))
	if err6 == nil {
		return conn6, nil
	}
	return nil, err
}

func bridgeWebSocketTCP(ctx context.Context, ws *websocket.Conn, conn net.Conn) {
	ws.SetReadLimit(1 << 20)
	bCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer cancel()
		buf := make([]byte, 32<<10)
		for {
			n, err := conn.Read(buf)
			if n > 0 {
				if wErr := ws.Write(bCtx, websocket.MessageBinary, buf[:n]); wErr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		defer cancel()
		for {
			typ, data, err := ws.Read(bCtx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary && len(data) > 0 {
				if _, wErr := conn.Write(data); wErr != nil {
					return
				}
			}
		}
	}()

	<-bCtx.Done()
	_ = conn.Close()
	_ = ws.Close(websocket.StatusNormalClosure, "")
	wg.Wait()
}

func bridgeWebSockets(ctx context.Context, a, b *websocket.Conn) {
	a.SetReadLimit(1 << 20)
	b.SetReadLimit(1 << 20)
	bCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	pump := func(src, dst *websocket.Conn) {
		defer cancel()
		for {
			typ, data, err := src.Read(bCtx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary && len(data) > 0 {
				if wErr := dst.Write(bCtx, websocket.MessageBinary, data); wErr != nil {
					return
				}
			}
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); pump(a, b) }()
	go func() { defer wg.Done(); pump(b, a) }()

	<-bCtx.Done()
	_ = a.Close(websocket.StatusNormalClosure, "")
	_ = b.Close(websocket.StatusNormalClosure, "")
	wg.Wait()
}

// Device-side HTTP handlers for /exec, /fs, /tunnel on peerPort (17810).
func (l *link) peerExecRequest(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" || l.Role != "device" {
		http.NotFound(w, r)
		return
	}
	d, err := l.mesh.identify(r.Context(), r.RemoteAddr)
	if err != nil || !l.allowed(r.Context(), d) {
		http.Error(w, "设备未授权", 403)
		return
	}
	var req execRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req) != nil {
		http.Error(w, "无效执行请求", 400)
		return
	}
	done, err := l.gate.enter()
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	defer done()
	if l.execSem != nil {
		select {
		case l.execSem <- struct{}{}:
			defer func() { <-l.execSem }()
		default:
			http.Error(w, "设备执行并发已满，请稍后重试", 429)
			return
		}
	}
	timeout := clampExecTimeout(req.TimeoutSec)
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(timeout + 15*time.Second))
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if l.ctx != nil {
		go func() {
			select {
			case <-l.ctx.Done():
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	res := localExec(ctx, req)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}

func (l *link) peerFSRequest(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" || l.Role != "device" {
		http.NotFound(w, r)
		return
	}
	d, err := l.mesh.identify(r.Context(), r.RemoteAddr)
	if err != nil || !l.allowed(r.Context(), d) {
		http.Error(w, "设备未授权", 403)
		return
	}
	// JSON base64 of 16 MiB is ~22 MiB; cap body at 24 MiB.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(60 * time.Second))
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(60 * time.Second))
	var req fsRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 24<<20)).Decode(&req) != nil {
		http.Error(w, "无效文件请求", 400)
		return
	}
	done, err := l.gate.enter()
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	defer done()
	res := localFS(req)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}

func (l *link) peerTunnelRequest(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" || l.Role != "device" {
		http.NotFound(w, r)
		return
	}
	d, err := l.mesh.identify(r.Context(), r.RemoteAddr)
	if err != nil || !l.allowed(r.Context(), d) {
		http.Error(w, "设备未授权", 403)
		return
	}
	port, err := strconv.Atoi(r.URL.Query().Get("port"))
	if err != nil || port < 1 || port > 65535 {
		http.Error(w, "无效端口号", 400)
		return
	}
	done, err := l.gate.enter()
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	defer done()
	if l.tunnelSem != nil {
		select {
		case l.tunnelSem <- struct{}{}:
			defer func() { <-l.tunnelSem }()
		default:
			http.Error(w, "设备隧道并发已满", 429)
			return
		}
	}
	targetConn, err := dialLocalLoopback(r.Context(), port)
	if err != nil {
		http.Error(w, fmt.Sprintf("无法连接设备本机端口 %d：%v", port, err), http.StatusBadGateway)
		return
	}
	defer targetConn.Close()

	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer ws.CloseNow()

	tCtx := r.Context()
	if l.ctx != nil {
		var cancel context.CancelFunc
		tCtx, cancel = context.WithCancel(tCtx)
		defer cancel()
		go func() {
			select {
			case <-l.ctx.Done():
				cancel()
			case <-tCtx.Done():
			}
		}()
	}
	bridgeWebSocketTCP(tCtx, ws, targetConn)
}

// Manager-side client helpers to call device /exec, /fs, /tunnel over peerPort (17810).
func (l *link) callExec(ctx context.Context, d Device, req execRequest) (execResult, error) {
	if !l.allowed(ctx, d) {
		return execResult{}, errors.New("设备未授权")
	}
	timeout := clampExecTimeout(req.TimeoutSec) + 20*time.Second
	client := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return l.mesh.dial(ctx, d, peerPort)
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	b, _ := json.Marshal(req)
	httpReq, _ := http.NewRequestWithContext(ctx, "POST", "http://ainet.internal/exec", bytes.NewReader(b))
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return execResult{ExitCode: -1, Error: "命令已被管理端中止"}, nil
		}
		return execResult{}, errors.New("设备连接失败，请检查两端的网络状态和访问权限")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return execResult{}, errors.New("设备端版本较旧，请升级该设备至最新版本以支持远端命令执行")
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return execResult{}, errors.New("设备执行并发已满，请稍后重试")
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if s := strings.TrimSpace(string(msg)); s != "" {
			return execResult{}, errors.New(s)
		}
		return execResult{}, errors.New("对端拒绝执行请求")
	}
	var res execResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&res); err != nil {
		return execResult{}, errors.New("设备执行响应无效")
	}
	return res, nil
}

func (l *link) callFS(ctx context.Context, d Device, req fsRequest) (fsResult, error) {
	if !l.allowed(ctx, d) {
		return fsResult{}, errors.New("设备未授权")
	}
	client := &http.Client{
		Timeout: 65 * time.Second,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return l.mesh.dial(ctx, d, peerPort)
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	b, _ := json.Marshal(req)
	httpReq, _ := http.NewRequestWithContext(ctx, "POST", "http://ainet.internal/fs", bytes.NewReader(b))
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		return fsResult{}, errors.New("设备连接失败，请检查两端的网络状态和访问权限")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return fsResult{}, errors.New("设备端版本较旧，请升级该设备至最新版本以支持文件操作")
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if s := strings.TrimSpace(string(msg)); s != "" {
			return fsResult{}, errors.New(s)
		}
		return fsResult{}, errors.New("对端拒绝文件请求")
	}
	var res fsResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&res); err != nil {
		return fsResult{}, errors.New("设备文件响应无效")
	}
	return res, nil
}

func (l *link) dialTunnel(ctx context.Context, d Device, port int) (*websocket.Conn, error) {
	if !l.allowed(ctx, d) {
		return nil, errors.New("设备未授权")
	}
	httpClient := &http.Client{
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return l.mesh.dial(ctx, d, peerPort)
			},
		},
	}
	ws, resp, err := websocket.Dial(ctx, fmt.Sprintf("ws://ainet.internal/tunnel?port=%d", port), &websocket.DialOptions{
		HTTPClient: httpClient,
	})
	if err != nil {
		if resp != nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusNotFound {
				return nil, errors.New("设备端版本较旧，请升级该设备至最新版本以支持端口透传")
			}
			if body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048)); len(bytes.TrimSpace(body)) > 0 {
				return nil, errors.New(strings.TrimSpace(string(body)))
			}
		}
		return nil, err
	}
	return ws, nil
}

// Manager-side local /tunnel WebSocket handler for `ainet proxy` and `ainet forward`.
func (l *link) tunnelSession(w http.ResponseWriter, r *http.Request, g *gateway, owner, agent string) {
	if r.Method != "GET" {
		http.Error(w, "请求格式错误", 400)
		return
	}
	key := r.Header.Get("Authorization")
	isAgent := equalBearer(key, agent)
	if !isAgent && !equalBearer(key, owner) {
		http.Error(w, "请检查 Agent 令牌", 401)
		return
	}
	devID := strings.TrimSpace(r.URL.Query().Get("device"))
	port, err := strconv.Atoi(r.URL.Query().Get("port"))
	if devID == "" || err != nil || port < 1 || port > 65535 {
		http.Error(w, "无效的设备或端口参数", 400)
		return
	}
	actor := "控制台"
	if isAgent {
		actor = "Agent"
	}
	d, sCtx, finish, err := g.beginSession(r.Context(), devID, true, actor, "tunnel", fmt.Sprintf("tunnel 127.0.0.1:%d", port), false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	defer finish("done", "")

	remoteWS, err := l.dialTunnel(sCtx, d, port)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer remoteWS.CloseNow()

	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	localWS, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer localWS.CloseNow()

	bridgeWebSockets(sCtx, localWS, remoteWS)
}
