package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

// Deliberately separate from profile and edit: registration credentials must
// never be written to profile.json or returned to the web UI.
type enrollment struct {
	Name     string `json:"name"`
	Control  string `json:"control"`
	AuthKey  string `json:"authKey"`
	PairCode string `json:"pairCode"`
}

func readEnrollment(r io.Reader) (profile, enrollment, error) {
	const limit = 8192
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	var q enrollment
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err != nil || len(data) > limit || dec.Decode(&q) != nil || dec.Decode(new(any)) != io.EOF {
		return profile{}, enrollment{}, errors.New("入网配置无效，仅支持 name、control、authKey 和 pairCode")
	}
	if q.Name == "" {
		q.Name = defaultName()
	}
	p := profile{Role: "device", Name: q.Name, Control: q.Control}
	if err := validateProfile(p); err != nil {
		return profile{}, enrollment{}, err
	}
	if q.AuthKey == "" || strings.ContainsAny(q.AuthKey, " \t\r\n") {
		return profile{}, enrollment{}, errors.New("请提供有效的设备预授权密钥")
	}
	if p.Control != "" && q.PairCode != "" {
		return profile{}, enrollment{}, errManaged
	}
	if p.Control == "" {
		if _, _, err := parsePairCode(q.PairCode); err != nil {
			return profile{}, enrollment{}, errors.New("官方 Tailscale 入网还需管理端的一次性配对码 pairCode")
		}
	}
	return p, q, nil
}

func enrollDevice(ctx context.Context, dir string, r io.Reader) error {
	p, q, err := readEnrollment(r)
	if err != nil {
		return err
	}
	return registerDevice(ctx, dir, p, q, startNetworkWithKey)
}

type enrollmentStart func(string, profile, string) (*tailnet, error)

func registerDevice(ctx context.Context, dir string, p profile, q enrollment, start enrollmentStart) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock := flock.New(filepath.Join(dir, "session.lock"))
	if ok, err := lock.TryLock(); err != nil || !ok {
		return errors.New("无法锁定配置目录，请先退出正在运行的 AI Net")
	}
	defer lock.Unlock()
	a := application{dir: dir}
	dest := a.networkDir(p)
	for _, path := range []string{a.profileFile(), dest} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return errors.New("已有配置或组网身份，自动入网仅适用于新设备")
		}
	}
	// Stage the identity separately: a failed login must not strand a profile
	// or cause a subsequent attempt to silently reuse an unrelated identity.
	stage, err := os.MkdirTemp(dir, ".enroll-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	m, err := start(stage, p, q.AuthKey)
	if err != nil {
		return errors.New("无法启动内置组网，请检查入网配置")
	}
	_, err = m.server.Up(ctx)
	if err != nil {
		m.close()
		return errors.New("设备注册失败或超时，请检查预授权密钥、协调服务器和设备审批状态")
	}
	// No peer service is exposed during enrollment. Reuse normal single-use
	// pairing and save the identity even if pairing needs to be retried.
	var pairErr error
	if p.Control == "" {
		l := &link{profile: p, ctx: ctx, mesh: m, path: filepath.Join(stage, "pairings.json"), paired: map[string]Device{}}
		pairErr = l.pairWhenOnline(ctx, q.PairCode)
	}
	m.close()
	if err := os.Rename(stage, dest); err != nil {
		return err
	}
	if err := saveJSON(a.profileFile(), p); err != nil {
		return err
	}
	if pairErr != nil {
		return errors.New("已注册并保存设备身份，但配对失败或超时，请正常启动 AI Net 后使用新配对码重试")
	}
	return nil
}

func (l *link) pairWhenOnline(ctx context.Context, code string) error {
	addr, _, err := parsePairCode(code)
	if err != nil {
		return err
	}
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		n, peers, err := l.mesh.info(ctx)
		if err == nil && n.Stage == "Running" {
			for _, p := range peers {
				if p.IP == addr.String() && p.Online {
					return l.pair(ctx, code)
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}
