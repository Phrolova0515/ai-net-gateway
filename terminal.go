package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	sshlib "golang.org/x/crypto/ssh"
)

// Read only the server identification. Never submit a username or credentials.
func localSSHStatus(ctx context.Context, address string) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return "unreachable"
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if conn.SetDeadline(deadline) != nil {
		return "unknown"
	}
	scan := bufio.NewScanner(io.LimitReader(conn, 4096))
	for scan.Scan() {
		line := scan.Text()
		if strings.HasPrefix(line, "SSH-2.0-") || strings.HasPrefix(line, "SSH-1.99-") {
			return "responding"
		}
	}
	return "unknown"
}

// The only SSH destination is this device's existing OpenSSH service.
// Authorization here does not replace the SSH server's own authentication.
func (l *link) forwardSSH() {
	for {
		remote, err := l.terminal.Accept()
		if err != nil {
			return
		}
		if l.sshSem != nil {
			select {
			case l.sshSem <- struct{}{}:
			default:
				remote.Close()
				continue
			}
		}
		go func() {
			if l.sshSem != nil {
				defer func() { <-l.sshSem }()
			}
			l.forwardSSHSession(remote, net.DialTimeout)
		}()
	}
}

func (l *link) forwardSSHSession(remote net.Conn, dial func(string, string, time.Duration) (net.Conn, error)) {
	defer remote.Close()
	idCtx, idCancel := context.WithTimeout(l.ctx, 5*time.Second)
	d, err := l.mesh.identify(idCtx, remote.RemoteAddr().String())
	idCancel()
	if err != nil || !l.allowed(l.ctx, d) {
		return
	}
	release, err := l.gate.enter()
	if err != nil {
		return
	}
	defer release()
	local, err := dial("tcp", "127.0.0.1:22", 4*time.Second)
	if err != nil {
		return
	}
	defer local.Close()
	done := make(chan struct{}, 2)
	pipe := func(a, b net.Conn) { io.Copy(a, b); done <- struct{}{} }
	go pipe(local, remote)
	go pipe(remote, local)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-l.ctx.Done():
			return
		case <-tick.C:
			if !l.allowed(l.ctx, d) {
				return
			}
		}
	}
}

type terminalMessage struct {
	Token, Device, User, Password, Confirm, Input string
	Answers                                       []string
	Cols, Rows                                    int
}

type screen struct {
	ctx     context.Context
	c       *websocket.Conn
	mu      sync.Mutex
	ready   bool
	pending []byte
}

func (s *screen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ready {
		if len(s.pending)+len(p) <= 65536 {
			s.pending = append(s.pending, p...)
		}
		return len(p), nil
	}
	if err := s.c.Write(s.ctx, websocket.MessageBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *screen) start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := wsjson.Write(s.ctx, s.c, map[string]bool{"ready": true}); err != nil {
		return err
	}
	if len(s.pending) > 0 {
		if err := s.c.Write(s.ctx, websocket.MessageBinary, s.pending); err != nil {
			return err
		}
		s.pending = nil
	}
	s.ready = true
	return nil
}
func (l *link) terminalSession(w http.ResponseWriter, r *http.Request, g *gateway, owner string) {
	if r.Header.Get("Origin") != "http://"+r.Host {
		http.Error(w, "禁止访问", 403)
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(65536)
	ctx, cancel := context.WithCancel(l.ctx)
	defer cancel()
	timeout, end := context.WithTimeout(ctx, 10*time.Second)
	defer end()
	var hello terminalMessage
	if wsjson.Read(timeout, c, &hello) != nil || !equalSecret(hello.Token, owner) || !username.MatchString(hello.User) {
		return
	}
	fail := func(s string) { wsjson.Write(ctx, c, map[string]string{"error": s}) }
	release, err := g.gate.enter()
	if err != nil {
		fail(err.Error())
		return
	}
	defer release()
	id := hello.Device
	g.mu.Lock()
	d, ok := g.find(id)
	if !ok || !d.Online || !g.grants[id].Manual || g.running[id] != nil {
		g.mu.Unlock()
		fail("请先接管在线设备，并关闭已有终端。")
		return
	}
	g.running[id] = cancel
	g.mu.Unlock()
	defer func() { g.mu.Lock(); delete(g.running, id); g.mu.Unlock() }()
	if !l.allowed(ctx, d) {
		return
	}
	conn, err := l.mesh.dial(timeout, d, terminalPort)
	if err != nil {
		fail("无法连接，请检查设备端是否已启用 SSH 终端。")
		return
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	conn.SetDeadline(time.Now().Add(90 * time.Second))
	auth, finish := context.WithTimeout(ctx, 90*time.Second)
	defer finish()
	var response terminalMessage
	// Only a single password request may consume the confirmed secret.
	takePassword := func() (string, error) {
		p := response.Password
		response.Password = ""
		if p == "" {
			return "", errors.New("需要重新确认 SSH 密码")
		}
		return p, nil
	}
	rounds := 0
	cfg := &sshlib.ClientConfig{User: hello.User,
		HostKeyCallback: func(_ string, _ net.Addr, key sshlib.PublicKey) error {
			fingerprint := sshlib.FingerprintSHA256(key)
			if wsjson.Write(auth, c, map[string]string{"fingerprint": fingerprint}) != nil || wsjson.Read(auth, c, &response) != nil || response.Confirm != fingerprint || response.Password == "" {
				return errors.New("未确认主机指纹")
			}
			return nil
		},
		Auth: []sshlib.AuthMethod{
			sshlib.PasswordCallback(takePassword),
			sshlib.KeyboardInteractive(func(_, instruction string, questions []string, echo []bool) ([]string, error) {
				if len(questions) == 0 {
					return nil, nil
				}
				rounds++
				if rounds > 8 || len(questions) > 8 || len(echo) != len(questions) {
					return nil, errors.New("SSH 认证请求无效")
				}
				if rounds == 1 && len(questions) == 1 && !echo[0] && instruction == "" &&
					strings.EqualFold(strings.TrimSpace(questions[0]), "Password:") && response.Password != "" {
					p, err := takePassword()
					return []string{p}, err
				}
				response.Password = ""
				var reply terminalMessage
				if wsjson.Write(auth, c, map[string]any{"prompts": questions, "instruction": instruction}) != nil ||
					wsjson.Read(auth, c, &reply) != nil || len(reply.Answers) != len(questions) {
					return nil, errors.New("未完成 SSH 交互认证")
				}
				return reply.Answers, nil
			}),
		}}
	raw, chans, reqs, err := sshlib.NewClientConn(conn, d.IP, cfg)
	response = terminalMessage{}
	if err != nil {
		fail("SSH 连接失败，请核对主机指纹、登录凭证及设备的 SSH 服务。")
		return
	}
	conn.SetDeadline(time.Time{})
	client := sshlib.NewClient(raw, chans, reqs)
	defer client.Close()
	shell, err := client.NewSession()
	if err != nil {
		fail("无法启动会话")
		return
	}
	defer shell.Close()
	out := &screen{ctx: ctx, c: c}
	shell.Stdout = out
	shell.Stderr = out
	cols, rows := 80, 24
	if hello.Cols > 0 && hello.Cols < 1000 && hello.Rows > 0 && hello.Rows < 500 {
		cols, rows = hello.Cols, hello.Rows
	}
	input, err := shell.StdinPipe()
	if err != nil || shell.RequestPty("xterm-256color", rows, cols, sshlib.TerminalModes{}) != nil || shell.Shell() != nil {
		fail("无法启动交互终端")
		return
	}
	if out.start() != nil {
		return
	}
	go func() { shell.Wait(); cancel() }()
	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		var msg terminalMessage
		if json.Unmarshal(data, &msg) != nil {
			return
		}
		if msg.Cols > 0 && msg.Cols < 1000 && msg.Rows > 0 && msg.Rows < 500 {
			shell.WindowChange(msg.Rows, msg.Cols)
		}
		if msg.Input != "" {
			if _, err := io.WriteString(input, msg.Input); err != nil {
				return
			}
		}
	}
}
