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
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	sshlib "golang.org/x/crypto/ssh"
)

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
func echoSSH(ln net.Listener, cfg *sshlib.ServerConfig) {
	conn, err := ln.Accept()
	if err != nil {
		return
	}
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
	g := newGateway(true)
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
	g := newGateway(true)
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
