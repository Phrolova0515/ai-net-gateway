package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	sshlib "golang.org/x/crypto/ssh"
)

func TestForwardSSHUpdateLock(t *testing.T) {
	for _, authorized := range []bool{false, true} {
		t.Run(map[bool]string{false: "denied", true: "allowed"}[authorized], func(t *testing.T) {
			peer := Device{ID: "mgr", IP: "100.64.0.2", Online: true}
			l := &link{ctx: t.Context(), mesh: stubMesh{peer: peer}, gate: serviceGate(t.TempDir()), paired: map[string]Device{}}
			if authorized {
				l.paired[peer.ID] = peer
			}
			remote, client := net.Pipe()
			defer client.Close()
			local, server := net.Pipe()
			defer server.Close()
			defer local.Close()
			dialed := make(chan bool, 1)
			done := make(chan struct{})
			go func() {
				defer close(done)
				l.forwardSSHSession(remote, func(_, addr string, _ time.Duration) (net.Conn, error) {
					release, err := l.gate.acquire(true)
					if err == nil {
						release()
					}
					dialed <- err != nil && addr == "127.0.0.1:22"
					return local, nil
				})
			}()
			select {
			case locked := <-dialed:
				if !authorized || !locked {
					t.Fatal("unexpected dial or lock missing")
				}
				if release, err := l.gate.acquire(true); err == nil {
					release()
					t.Fatal("update during forwarding")
				}
				client.Close()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Fatal("forward did not stop")
				}
			case <-done:
				if authorized {
					t.Fatal("authorized peer rejected")
				}
				if _, err := os.Stat(string(l.gate)); !os.IsNotExist(err) {
					t.Fatalf("denied peer touched update.lock: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("forward timed out")
			}
			release, err := l.gate.acquire(true)
			if err != nil {
				t.Fatal(err)
			}
			release()
		})
	}
}

// The test endpoint echoes bytes over a real SSH session, without invoking a shell.
type echoEndpoint struct {
	mesh
	addr string
}

func (e echoEndpoint) dial(ctx context.Context, _ Device, port string) (net.Conn, error) {
	if port != terminalPort {
		return nil, errors.New("unexpected port")
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", e.addr)
}
func echoSSHConn(conn net.Conn, cfg *sshlib.ServerConfig) {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	server, chans, reqs, err := sshlib.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	defer server.Close()
	go sshlib.DiscardRequests(reqs)
	for next := range chans {
		stream, requests, err := next.Accept()
		if err != nil {
			return
		}
		defer stream.Close()
		for r := range requests {
			r.Reply(r.Type == "pty-req" || r.Type == "shell", nil)
			if r.Type == "shell" {
				io.Copy(stream, stream)
				return
			}
		}
	}
}

func echoSSH(ln net.Listener, cfg *sshlib.ServerConfig) {
	conn, err := ln.Accept()
	if err != nil {
		return
	}
	echoSSHConn(conn, cfg)
}

func TestLocalSSHStatus(t *testing.T) {
	for banner, want := range map[string]string{"SSH-2.0-test\r\n": "responding", "HTTP/1.1 200 OK\r\n": "unknown"} {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			conn, err := ln.Accept()
			if err == nil {
				defer conn.Close()
				io.WriteString(conn, banner)
			}
		}()
		got := localSSHStatus(t.Context(), ln.Addr().String())
		ln.Close()
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

func TestTerminal(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := sshlib.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &sshlib.ServerConfig{PasswordCallback: func(c sshlib.ConnMetadata, p []byte) (*sshlib.Permissions, error) {
		if c.User() == "dev" && string(p) == "fixture" {
			return nil, nil
		}
		return nil, errors.New("not authorized")
	}}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go echoSSH(ln, cfg)
	g := fixtureGateway()
	g.gate = serviceGate(t.TempDir())
	if err := g.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	d := g.devices[0]
	l := &link{ctx: ctx, mesh: echoEndpoint{addr: ln.Addr().String()}, paired: map[string]Device{d.ID: d}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { l.terminalSession(w, r, g, "owner") }))
	defer srv.Close()
	connect := func() *websocket.Conn {
		c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {srv.URL}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := wsjson.Write(ctx, c, terminalMessage{Token: "owner", User: "dev", Device: d.ID}); err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := connect()
	var msg struct {
		Error, Fingerprint string
		Ready              bool
	}
	if err = wsjson.Read(ctx, c, &msg); err != nil || msg.Error == "" {
		t.Fatal("manual control required", err)
	}
	c.CloseNow()
	if err = g.mode(d.ID, "manual", ""); err != nil {
		t.Fatal(err)
	}
	c = connect()
	defer c.CloseNow()
	if err = wsjson.Read(ctx, c, &msg); err != nil || msg.Fingerprint != sshlib.FingerprintSHA256(signer.PublicKey()) {
		t.Fatal("host identity", err)
	}
	if err = wsjson.Write(ctx, c, terminalMessage{Confirm: msg.Fingerprint, Password: "fixture"}); err != nil {
		t.Fatal(err)
	}
	if err = wsjson.Read(ctx, c, &msg); err != nil || !msg.Ready {
		t.Fatal("login", msg.Error, err)
	}
	if release, e := g.gate.acquire(true); e == nil {
		release()
		t.Fatal("allowed an update during an SSH terminal session")
	}
	if err = wsjson.Write(ctx, c, terminalMessage{Input: "hello"}); err != nil {
		t.Fatal(err)
	}
	typ, out, err := c.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || string(out) != "hello" {
		t.Fatal("echo", err)
	}
	if err = g.mode(d.ID, "revoke", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err = c.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("revocation must close the terminal immediately")
	}
}

func TestTerminalKeyboardInteractive(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := sshlib.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &sshlib.ServerConfig{
		KeyboardInteractiveCallback: func(c sshlib.ConnMetadata, client sshlib.KeyboardInteractiveChallenge) (*sshlib.Permissions, error) {
			answers, err := client(c.User(), "", []string{"Password: "}, []bool{false})
			if err != nil || len(answers) != 1 || answers[0] != "fixture" {
				return nil, errors.New("not authorized")
			}
			answers, err = client(c.User(), "Second factor", []string{"Verification code:"}, []bool{false})
			if err != nil || len(answers) != 1 || answers[0] != "one-time" {
				return nil, errors.New("missing second factor")
			}
			return nil, nil
		},
	}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go echoSSH(ln, cfg)
	g := fixtureGateway()
	if err := g.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	d := g.devices[0]
	if err := g.mode(d.ID, "manual", ""); err != nil {
		t.Fatal(err)
	}
	l := &link{ctx: ctx, mesh: echoEndpoint{addr: ln.Addr().String()}, paired: map[string]Device{d.ID: d}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { l.terminalSession(w, r, g, "owner") }))
	defer srv.Close()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {srv.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	if err := wsjson.Write(ctx, c, terminalMessage{Token: "owner", User: "dev", Device: d.ID, Cols: 120, Rows: 40}); err != nil {
		t.Fatal(err)
	}
	var msg struct {
		Error, Fingerprint string
		Ready              bool
	}
	if err := wsjson.Read(ctx, c, &msg); err != nil || msg.Fingerprint != sshlib.FingerprintSHA256(signer.PublicKey()) {
		t.Fatal("host identity", err)
	}
	if err := wsjson.Write(ctx, c, terminalMessage{Confirm: msg.Fingerprint, Password: "fixture"}); err != nil {
		t.Fatal(err)
	}
	var challenge struct {
		Prompts     []string
		Instruction string
	}
	if err := wsjson.Read(ctx, c, &challenge); err != nil || len(challenge.Prompts) != 1 || challenge.Prompts[0] != "Verification code:" || challenge.Instruction != "Second factor" {
		t.Fatal("unexpected SSH prompt", err, challenge)
	}
	if err := wsjson.Write(ctx, c, terminalMessage{Answers: []string{"one-time"}}); err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Read(ctx, c, &msg); err != nil || !msg.Ready {
		t.Fatal("keyboard-interactive login failed", msg.Error, err)
	}
}

func TestConcurrentMultiDeviceTerminals(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := sshlib.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &sshlib.ServerConfig{PasswordCallback: func(c sshlib.ConnMetadata, p []byte) (*sshlib.Permissions, error) {
		if c.User() == "dev" && string(p) == "fixture" {
			return nil, nil
		}
		return nil, errors.New("not authorized")
	}}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go echoSSHConn(conn, cfg)
		}
	}()

	g := fixtureGateway()
	g.gate = serviceGate(t.TempDir())
	if err := g.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	var online []Device
	for _, d := range g.devices {
		if d.Online {
			online = append(online, d)
		}
	}
	if len(online) < 2 {
		t.Fatalf("expected at least 2 online fixture devices, got %d", len(online))
	}
	d1, d2 := online[0], online[1]
	for _, dev := range []Device{d1, d2} {
		if g.grants[dev.ID].User == "" {
			if err := g.mode(dev.ID, "grant", "dev"); err != nil {
				t.Fatal(err)
			}
		}
		if err := g.mode(dev.ID, "manual", ""); err != nil {
			t.Fatal(err)
		}
	}
	l := &link{
		ctx:    ctx,
		mesh:   echoEndpoint{addr: ln.Addr().String()},
		paired: map[string]Device{d1.ID: d1, d2.ID: d2},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { l.terminalSession(w, r, g, "owner") }))
	defer srv.Close()

	openReady := func(dev Device) *websocket.Conn {
		c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {srv.URL}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := wsjson.Write(ctx, c, terminalMessage{Token: "owner", User: "dev", Device: dev.ID}); err != nil {
			t.Fatal(err)
		}
		var msg struct {
			Error, Fingerprint string
			Ready              bool
		}
		if err := wsjson.Read(ctx, c, &msg); err != nil || msg.Fingerprint != sshlib.FingerprintSHA256(signer.PublicKey()) {
			t.Fatalf("%s host identity failed: err=%v msg=%+v", dev.ID, err, msg)
		}
		if err := wsjson.Write(ctx, c, terminalMessage{Confirm: msg.Fingerprint, Password: "fixture"}); err != nil {
			t.Fatal(err)
		}
		if err := wsjson.Read(ctx, c, &msg); err != nil || !msg.Ready {
			t.Fatalf("%s login failed: err=%v msg=%+v", dev.ID, err, msg)
		}
		return c
	}

	c1 := openReady(d1)
	defer c1.CloseNow()
	c2 := openReady(d2)
	defer c2.CloseNow()

	// Duplicate terminal to the same device must be rejected while active.
	dup, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {srv.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	defer dup.CloseNow()
	if err := wsjson.Write(ctx, dup, terminalMessage{Token: "owner", User: "dev", Device: d1.ID}); err != nil {
		t.Fatal(err)
	}
	var dupMsg struct{ Error string }
	if err := wsjson.Read(ctx, dup, &dupMsg); err != nil || dupMsg.Error == "" {
		t.Fatalf("expected duplicate terminal error, got err=%v msg=%+v", err, dupMsg)
	}

	// Both terminals echo independently.
	if err := wsjson.Write(ctx, c1, terminalMessage{Input: "ping-one"}); err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Write(ctx, c2, terminalMessage{Input: "ping-two"}); err != nil {
		t.Fatal(err)
	}
	typ, out1, err := c1.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || string(out1) != "ping-one" {
		t.Fatalf("c1 echo failed: typ=%v out=%q err=%v", typ, out1, err)
	}
	typ, out2, err := c2.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || string(out2) != "ping-two" {
		t.Fatalf("c2 echo failed: typ=%v out=%q err=%v", typ, out2, err)
	}

	// Revoking d1 closes c1 while keeping c2 alive and echoing.
	if err := g.mode(d1.ID, "revoke", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c1.Read(ctx); err == nil {
		t.Fatal("c1 must close when d1 is revoked")
	}
	if err := wsjson.Write(ctx, c2, terminalMessage{Input: "still-alive"}); err != nil {
		t.Fatal(err)
	}
	typ, out2, err = c2.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || string(out2) != "still-alive" {
		t.Fatalf("c2 must stay alive after d1 revoked: typ=%v out=%q err=%v", typ, out2, err)
	}

	// Revoking d2 closes c2 and releases the update lock.
	if err := g.mode(d2.ID, "revoke", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c2.Read(ctx); err == nil {
		t.Fatal("c2 must close when d2 is revoked")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if release, err := g.gate.acquire(true); err == nil {
			release()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("service update gate remained locked after all terminals closed")
		}
		time.Sleep(25 * time.Millisecond)
	}
}
