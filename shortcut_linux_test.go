package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommandLifecycle(t *testing.T) {
	s, _, source := newServiceTest(t)
	t.Setenv("PATH", "/usr/bin:/bin")
	if err := s.install(profile{Role: "device", Name: "rm10"}, source); err != nil {
		t.Fatal(err)
	}
	rc := filepath.Join(s.home, ".bashrc")
	profilePath := filepath.Join(s.home, ".bash_profile")
	for _, path := range []string{rc, profilePath} {
		if err := os.WriteFile(path, []byte("# custom"), 0640); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := s.installCommand(); err != nil {
			t.Fatal(err)
		}
	}
	if target, err := os.Readlink(s.shortcut()); err != nil || target != s.exe {
		t.Fatal(target, err)
	}
	for _, path := range []string{rc, profilePath} {
		b, err := os.ReadFile(path)
		if err != nil || string(b) != "# custom"+pathBlock {
			t.Fatal(string(b), err)
		}
		if err = os.WriteFile(path, append(b, []byte("\n# later")...), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.uninstall(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(s.shortcut()); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, path := range []string{rc, profilePath} {
		b, err := os.ReadFile(path)
		if err != nil || string(b) != "# custom\n# later" {
			t.Fatal(string(b), err)
		}
	}
}

func TestCommandConflict(t *testing.T) {
	s, _, src := newServiceTest(t)
	t.Setenv("PATH", filepath.Dir(s.shortcut()))
	if err := writeExclusive(s.shortcut(), strings.NewReader("other"), 0700); err != nil {
		t.Fatal(err)
	}
	if s.installCommand() == nil {
		t.Fatal("accepted unrelated command")
	}
	if err := s.removeCommand(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(s.shortcut()); err != nil || string(b) != "other" {
		t.Fatal(string(b), err)
	}
	rc := filepath.Join(s.home, ".bashrc")
	if err := os.Symlink(src, rc); err != nil {
		t.Fatal(err)
	}
	if changePath(rc, true) == nil {
		t.Fatal("modified symlink")
	}
}

func TestLocalUpdateRollback(t *testing.T) {
	s, sys, src := newServiceTest(t)
	if err := s.install(profile{Role: "device", Name: "rm10"}, src); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("new"), 0700); err != nil {
		t.Fatal(err)
	}
	sys.deny = "--user restart"
	if s.upgrade(serviceState{active: "active"}, src) == nil {
		t.Fatal("restart failure ignored")
	}
	if b, err := os.ReadFile(s.exe); err != nil || string(b) != "executable" {
		t.Fatal(string(b), err)
	}
	if err := s.upgrade(serviceState{active: "inactive"}, src); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(s.exe); err != nil || string(b) != "new" {
		t.Fatal(string(b), err)
	}
}
