package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type userManager struct {
	calls   []string
	linger  bool
	deny    string
	pid     int
	stopped bool
}

func (u *userManager) run(name string, args ...string) (string, error) {
	line := name + " " + strings.Join(args, " ")
	u.calls = append(u.calls, line)
	if u.deny != "" && strings.Contains(line, u.deny) {
		return "", errors.New("injected error")
	}
	switch {
	case strings.HasPrefix(line, "loginctl enable-linger "):
		u.linger = true
	case strings.HasPrefix(line, "loginctl show-user "):
		if u.linger {
			return "yes", nil
		}
		return "no", nil
	case strings.HasPrefix(line, "systemctl --user show "):
		if u.stopped {
			return "ActiveState=inactive\nUnitFileState=enabled\nMainPID=0", nil
		}
		return fmt.Sprintf("ActiveState=active\nUnitFileState=enabled\nMainPID=%d", u.pid), nil
	case len(args) == 1 && args[0] == "-version":
		return fmt.Sprintf("AI Net %s (test)", appVersion), nil
	}
	return "", nil
}

func newServiceTest(t *testing.T) (userService, *userManager, string) {
	t.Helper()
	home := t.TempDir()
	sys := &userManager{pid: 42}
	service, err := servicePaths(home, filepath.Join(home, ".config"), filepath.Join(home, ".config", "AI Net"), sys.run)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(service.dir, 0700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(home, "download")
	if err = os.WriteFile(source, []byte("executable"), 0700); err != nil {
		t.Fatal(err)
	}
	return service, sys, source
}

func TestUserServiceLifecycle(t *testing.T) {
	s, sys, source := newServiceTest(t)
	pairing := filepath.Join(s.dir, "pairings.json")
	if err := os.WriteFile(pairing, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	p := profile{Role: "device", Name: "rm10", Control: "https://192.0.2.1:8443", SSH: true}
	if err := s.install(p, source); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	if on, err := s.installed(); err != nil || !on || !sys.linger {
		t.Fatal(on, err, sys.calls)
	}
	unit, err := os.ReadFile(s.unit)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`ExecStart="%h/.local/share/ai-net/ainet" -service`, "Restart=on-failure", "WantedBy=default.target", "AINET_HOME=" + s.dir} {
		if !bytes.Contains(unit, []byte(want)) {
			t.Fatalf("missing %q in %s", want, unit)
		}
	}
	if bytes.Contains(unit, []byte(p.Control)) || bytes.Contains(unit, []byte(source)) {
		t.Fatal("unit contains profile or download path")
	}
	if st, err := os.Stat(s.exe); err != nil || st.Mode().Perm() != 0700 {
		t.Fatal(st, err)
	}
	var out bytes.Buffer
	m := consoleMenu{s, bufio.NewScanner(strings.NewReader("0\n")), &out, source}
	if err := m.run(); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(sys.calls, "\n")
	for _, want := range []string{"systemctl --user enable ai-net.service", "systemctl --user start ai-net.service", "loginctl enable-linger "} {
		if !strings.Contains(calls, want) {
			t.Fatal(want, calls)
		}
	}
	if strings.Contains(calls, "stop") || strings.Contains(calls, "disable") || !strings.Contains(out.String(), "开机自启    已启用") {
		t.Fatal(calls, out.String())
	}
	if err := s.uninstall(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(pairing); err != nil || string(b) != "original" {
		t.Fatal("pairing removed", err)
	}
	var saved profile
	if err := loadJSON(filepath.Join(s.dir, "profile.json"), &saved); err != nil || saved != p {
		t.Fatal("profile lost", err)
	}
	for _, path := range []string{s.unit, s.exe, s.guardUnitPath(), s.exe + ".guard"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("installation left behind", path)
		}
	}
	if !sys.linger || !strings.Contains(strings.Join(sys.calls, "\n"), "disable --now ai-net.service") {
		t.Fatal(sys.calls)
	}
}

func TestServiceRollback(t *testing.T) {
	for _, step := range []string{"daemon-reload", "--user enable", "--user start", "enable-linger"} {
		t.Run(step, func(t *testing.T) {
			s, sys, src := newServiceTest(t)
			sys.deny = step
			old := profile{Role: "manager", Name: "old"}
			path := filepath.Join(s.dir, "profile.json")
			if err := saveJSON(path, old); err != nil {
				t.Fatal(err)
			}
			if err := s.install(profile{Role: "device", Name: "new"}, src); err == nil {
				t.Fatal("expected failure")
			}
			var saved profile
			if err := loadJSON(path, &saved); err != nil || saved != old {
				t.Fatal(saved, err)
			}
			for _, path := range []string{s.unit, s.exe, s.guardUnitPath(), s.exe + ".guard"} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal(path, err)
				}
			}
		})
	}
}

func TestServiceOwnership(t *testing.T) {
	s, sys, src := newServiceTest(t)
	if err := writeExclusive(s.unit, strings.NewReader("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	if s.install(profile{Role: "device", Name: "rm10"}, src) == nil || s.uninstall() == nil {
		t.Fatal("modified another unit")
	}
	if len(sys.calls) > 0 {
		t.Fatal(sys.calls)
	}
	if b, err := os.ReadFile(s.unit); err != nil || string(b) != "foreign" {
		t.Fatal("unit not preserved", err)
	}
}

func TestMenuInstallAndReconnect(t *testing.T) {
	s, sys, src := newServiceTest(t)
	sys.linger = true
	a := &application{owner: "private", active: profile{Role: "device", Name: "rm10"}}
	server := httptest.NewUnstartedServer(a)
	a.addr = server.Listener.Addr().String()
	server.Start()
	defer server.Close()
	c := instance{Addr: a.addr, Wake: "wake", Owner: a.owner, PID: sys.pid}
	path := filepath.Join(s.dir, "instance.json")
	if err := saveJSON(path, c); err != nil {
		t.Fatal(err)
	}
	if _, err := s.session(serviceState{pid: 123}); err == nil {
		t.Fatal("accepted stale instance")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.session(serviceState{pid: sys.pid}); err == nil {
		t.Fatal("accepted readable token")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	input := "1\n1\nhttp://invalid\n192.0.2.1:8443/\nRM10\n1\n1\n0\n0\n"
	var out bytes.Buffer
	m := consoleMenu{s, bufio.NewScanner(strings.NewReader(input)), &out, src}
	a.node = &link{mesh: menuMesh{}, profile: a.active}
	if err := m.run(); err != nil {
		t.Fatal(err)
	}
	var p profile
	if err := loadJSON(filepath.Join(s.dir, "profile.json"), &p); err != nil || p.Control != "https://192.0.2.1:8443" || p.Name != "rm10" || !p.SSH || p.Role != "device" {
		t.Fatal(p, err)
	}
	for _, want := range []string{"请输入有效的 HTTPS", "https://example.org/register/test", "等待登录", "服务管理"} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(want, out.String())
		}
	}
	if strings.Contains(out.String(), "private") || strings.Contains(strings.Join(sys.calls, " "), "enable-linger") {
		t.Fatal("leaked secret or changed linger unnecessarily")
	}
}

type menuMesh struct{ mesh }

func (menuMesh) info(context.Context) (networkInfo, []Device, error) {
	return networkInfo{Stage: "NeedsLogin", Login: "https://example.org/register/test"}, nil, nil
}

func TestMenuCancelAndLogin(t *testing.T) {
	for _, in := range []string{"0\n", "1\n1\n", "2\n2\nmgr\n0\n0\n"} {
		s, sys, src := newServiceTest(t)
		m := consoleMenu{s, bufio.NewScanner(strings.NewReader(in)), io.Discard, src}
		if err := m.run(); err != nil && !errors.Is(err, io.EOF) {
			t.Fatal(err)
		}
		if len(sys.calls) > 0 {
			t.Fatal("changed system before confirmation", sys.calls)
		}
	}
	var out bytes.Buffer
	link := "https://example.org/register/test"
	printLogin(&out, link, 80, true)
	if !strings.Contains(out.String(), "\x1b]8;;"+link) || strings.Count(out.String(), "\n") < 12 {
		t.Fatal("missing QR or link")
	}
	out.Reset()
	printLogin(&out, link, 18, false)
	if !strings.Contains(out.String(), link) || strings.Contains(out.String(), "\x1b") || !strings.Contains(out.String(), "较窄") {
		t.Fatal(out.String())
	}
	out.Reset()
	printLogin(&out, link+"\x1b[2J", 80, true)
	if strings.Contains(out.String(), "\x1b") {
		t.Fatal("unsafe control sequence rendered")
	}
}

func TestManagedMenuSkipsPairing(t *testing.T) {
	s, sys, src := newServiceTest(t)
	p := profile{Role: "device", Name: "rm10", Control: "https://192.0.2.1:8443"}
	a := &application{owner: "private", active: p, node: &link{mesh: managedMenuMesh{}, profile: p}}
	server := httptest.NewUnstartedServer(a)
	a.addr = server.Listener.Addr().String()
	server.Start()
	defer server.Close()
	c := instance{Addr: a.addr, Wake: "wake", Owner: a.owner, PID: sys.pid}
	if err := saveJSON(filepath.Join(s.dir, "instance.json"), c); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	m := consoleMenu{s, bufio.NewScanner(strings.NewReader("")), &out, src}
	if err := m.connect(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "注册完成") || strings.Contains(out.String(), "配对码") {
		t.Fatal(out.String())
	}
}

type managedMenuMesh struct{ mesh }

func (managedMenuMesh) info(context.Context) (networkInfo, []Device, error) {
	return networkInfo{Stage: "Running", IP: "100.64.0.3"}, nil, nil
}
