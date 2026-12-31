package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEnrollmentValidation(t *testing.T) {
	for _, body := range []string{
		`{}`,
		`{"authKey":"sensitive"}`,
		`{"control":"http://bad.invalid","authKey":"sensitive"}`,
		`{"control":"https://test.invalid","authKey":"sensitive","role":"manager"}`,
		`{"control":"https://test.invalid","authKey":"sensitive","desktop":true}`,
		`{"control":"https://test.invalid","authKey":"sensitive","pairCode":"invalid"}`,
		`{"control":"https://test.invalid","authKey":"sensitive"}{}`,
		strings.Repeat(" ", 8193),
	} {
		if _, _, err := readEnrollment(strings.NewReader(body)); err == nil || strings.Contains(err.Error(), "sensitive") {
			t.Fatal("bad input accepted or leaked", err)
		}
	}
	p, q, err := readEnrollment(strings.NewReader(`{"control":"https://test.invalid","authKey":"sensitive"}`))
	if err != nil || p.Role != "device" || p.Name == "" || p.Desktop || p.DesktopControl || p.SSH {
		t.Fatal(p, err)
	}
	dir := t.TempDir()
	failed := func(string, profile, string) (*tailnet, error) { return nil, errors.New("sensitive") }
	if err := registerDevice(t.Context(), dir, p, q, failed); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatal(err)
	}
	a := application{dir: dir}
	for _, path := range []string{a.profileFile(), a.networkDir(p)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("failed enrollment left state", err)
		}
	}
	if err := saveJSON(a.profileFile(), profile{Role: "manager"}); err != nil {
		t.Fatal(err)
	}
	if err := registerDevice(t.Context(), dir, p, q, func(string, profile, string) (*tailnet, error) { t.Fatal("ignored existing profile"); return nil, nil }); err == nil {
		t.Fatal("overwrote profile")
	}
}

func TestEnrollmentWithControlServer(t *testing.T) {
	for _, managed := range []bool{true, false} {
		name := "paired"
		if managed {
			name = "managed"
		}
		t.Run(name, func(t *testing.T) {
			ctx, control, node := testNetwork(t, managed)
			const key = "tskey-auth-test-device-private"
			body := `{"name":"new-device","authKey":"` + key + `"`
			var code string
			var manager *link
			if managed {
				control.RequireAuthKey = key
				body += `,"control":"https://test.invalid"}`
			} else {
				manager = node("manager", t.TempDir())
				defer manager.close()
				var err error
				code, err = manager.issue(ctx)
				if err != nil {
					t.Fatal(err)
				}
				body += `,"pairCode":"` + code + `"}`
			}
			p, q, err := readEnrollment(strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			start := func(path string, p profile, auth string) (*tailnet, error) {
				p.Control = control.HTTPTestServer.URL
				return startNetworkWithKey(path, p, auth)
			}
			if err := registerDevice(ctx, dir, p, q, start); err != nil {
				t.Fatal(err)
			}
			a := application{dir: dir}
			var got profile
			if err := loadJSON(a.profileFile(), &got); err != nil || got != p {
				t.Fatal(got, err)
			}
			if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				data, err := os.ReadFile(path)
				if bytes.Contains(data, []byte(key)) || (code != "" && bytes.Contains(data, []byte(strings.Split(code, "/")[1]))) {
					t.Fatal("credential persisted", path)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if !managed {
				var paired map[string]Device
				if err := loadJSON(filepath.Join(a.networkDir(p), "pairings.json"), &paired); err != nil || len(paired) != 1 || firstID(manager) == "" {
					t.Fatal("missing pairing", err)
				}
				// A fresh tsnet process must be able to resume the saved identity without a key.
				m, err := start(a.networkDir(p), p, "")
				if err != nil {
					t.Fatal(err)
				}
				defer m.close()
				resume, cancel := context.WithTimeout(ctx, 8*time.Second)
				defer cancel()
				state, err := m.server.Up(resume)
				if err != nil || state.Self == nil || string(state.Self.ID) != firstID(manager) {
					t.Fatal("changed identity on restart", err)
				}
			}
		})
	}
}
