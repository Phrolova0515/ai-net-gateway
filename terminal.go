package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	sshlib "golang.org/x/crypto/ssh"
)

// The only SSH destination is this device's existing OpenSSH service.
// Authorization here does not replace the SSH server's own authentication.
func (l *link) forwardSSH() {
	for {
		remote, err := l.terminal.Accept()
		if err != nil {
			return
		}
		go func() {
			defer remote.Close()
			d, err := l.mesh.identify(l.ctx, remote.RemoteAddr().String())
			if err != nil || !l.allowed(d) {
				return
			}
			local, err := net.DialTimeout("tcp", "127.0.0.1:22", 4*time.Second)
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
					if !l.allowed(d) {
						return
					}
				}
			}
		}()
	}
}

type terminalMessage struct {
	Token, Device, User, Password, Confirm, Input string
	Cols, Rows                                    int
}

type screen struct {
	ctx context.Context
	c   *websocket.Conn
}

func (s screen) Write(p []byte) (int, error) {
	if err := s.c.Write(s.ctx, websocket.MessageBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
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
	if wsjson.Read(timeout, c, &hello) != nil || hello.Token != owner || !username.MatchString(hello.User) {
		return
	}
	fail := func(s string) { wsjson.Write(ctx, c, map[string]string{"error": s}) }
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
	if !l.allowed(d) {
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
	cfg := &sshlib.ClientConfig{User: hello.User,
		HostKeyCallback: func(_ string, _ net.Addr, key sshlib.PublicKey) error {
			fingerprint := sshlib.FingerprintSHA256(key)
			if wsjson.Write(auth, c, map[string]string{"fingerprint": fingerprint}) != nil || wsjson.Read(auth, c, &response) != nil || response.Confirm != fingerprint || response.Password == "" {
				return errors.New("未确认主机指纹")
			}
			return nil
		},
		Auth: []sshlib.AuthMethod{sshlib.PasswordCallback(func() (string, error) { return response.Password, nil })}}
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
	shell.Stdout = screen{ctx, c}
	shell.Stderr = shell.Stdout
	input, err := shell.StdinPipe()
	if err != nil || shell.RequestPty("xterm-256color", 24, 80, sshlib.TerminalModes{}) != nil || shell.Shell() != nil {
		fail("无法启动交互终端")
		return
	}
	if wsjson.Write(ctx, c, map[string]bool{"ready": true}) != nil {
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
