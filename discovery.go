package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"sort"
	"strings"
	"time"
)

type Device struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	OS     string `json:"os"`
	IP     string `json:"ip"`
	Online bool   `json:"online"`
}
type peer struct {
	ID, HostName, DNSName, OS string
	TailscaleIPs              []string
	Online, Expired           bool
}
type status struct {
	BackendState   string
	CurrentTailnet struct{ StableID, MagicDNSSuffix string }
	Self           peer
	Peer           map[string]peer
}
type discover func(context.Context) ([]Device, error)

func tailscale(ctx context.Context) ([]Device, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, "tailscale", "status", "--json").Output()
	if errors.Is(err, exec.ErrNotFound) {
		return nil, errors.New("未找到 Tailscale，请安装客户端并确认 tailscale 在 PATH 中。")
	}
	if err != nil {
		return nil, errors.New("读取设备失败，请检查本机 Tailscale 服务和登录状态。")
	}
	return parseStatus(data)
}

func parseStatus(data []byte) ([]Device, error) {
	var s status
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, errors.New("无法解析 Tailscale 状态。")
	}
	if s.BackendState != "Running" || s.Self.ID == "" {
		return nil, errors.New("请先在本机登录并连接 Tailscale 或 Headscale 网络。")
	}
	devices := []Device{}
	seen := map[string]bool{}
	for key, p := range s.Peer {
		if p.ID == "" || p.ID == s.Self.ID || key == "" {
			continue
		}
		var addr netip.Addr
		for _, ip := range p.TailscaleIPs {
			a, err := netip.ParseAddr(ip)
			if err == nil && a.Zone() == "" && a.IsGlobalUnicast() && !a.Is4In6() && (a.Is4() || !addr.IsValid()) {
				addr = a
			}
		}
		if !addr.IsValid() {
			continue
		}
		name := strings.TrimSuffix(p.DNSName, ".")
		if name == "" {
			name = p.HostName
		}
		if name == "" {
			name = addr.String()
		}
		// Re-approve after a key rotation, address change or profile switch.
		scope, _ := json.Marshal([]string{s.CurrentTailnet.StableID, s.CurrentTailnet.MagicDNSSuffix, s.Self.ID, p.ID, key, name, p.OS, addr.String()})
		sum := sha256.Sum256(scope)
		id := fmt.Sprintf("%x", sum[:12])
		if seen[p.ID] {
			return nil, errors.New("发现重复节点标识，已停止同步。")
		}
		seen[p.ID] = true
		devices = append(devices, Device{id, name, p.OS, addr.String(), p.Online && !p.Expired})
	}
	sort.Slice(devices, func(i, j int) bool { return devices[i].Name < devices[j].Name })
	return devices, nil
}

func demoDevices(context.Context) ([]Device, error) {
	return []Device{
		{"rk3588", "RK3588", "Linux", "100.64.0.11", true},
		{"jetson", "Jetson", "Linux", "100.64.0.12", true},
		{"workstation", "Workstation", "Windows", "100.64.0.21", true},
		{"gpu-server", "GPU-Server", "Linux", "100.64.0.22", true},
		{"raspberry-pi", "Raspberry Pi", "Linux", "100.64.0.31", false},
	}, nil
}
