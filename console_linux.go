package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"tailscale.com/util/qrcodes"
)

// Use the existing loopback-only owner API. Never print the owner token or
// a registration URL into the service journal.
func (s userService) session(st serviceState) (instance, error) {
	var c instance
	path := filepath.Join(s.dir, "instance.json")
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 ||
		loadJSON(path, &c) != nil || !c.valid() || c.Owner == "" || st.pid <= 0 || c.PID != st.pid {
		return instance{}, errors.New("后台服务尚未就绪，请刷新或查看运行日志")
	}
	return c, nil
}

func (c instance) post(q edit, result any) error {
	if !c.valid() || c.Owner == "" {
		return errors.New("本机管理会话不可用")
	}
	body, err := json.Marshal(q)
	if err != nil {
		return err
	}
	timeout := 5 * time.Second
	switch q.Action {
	case "apply-update":
		timeout = 3*time.Minute + 5*time.Second
	case "check-update", "choose", "pair":
		timeout = 25 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+c.Addr+"/setup", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Owner)
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return errors.New("无法连接本机服务，请刷新或查看日志")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		return fmt.Errorf("服务返回 %d：%s", res.StatusCode, safeText(strings.TrimSpace(string(msg))))
	}
	return json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(result)
}

func (c instance) status() (setup, error) {
	var data setup
	err := c.post(edit{Action: "status"}, &data)
	return data, err
}

func safeText(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s)
}

func controlName(control string) string {
	if control == "" {
		return "Tailscale 官方服务"
	}
	return "Headscale · " + safeText(control)
}

func printLogin(w io.Writer, raw string, width int, links bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || safeText(raw) != raw {
		fmt.Fprintln(w, "认证地址无效，请检查控制服务器的 HTTPS 配置。")
		return
	}
	fmt.Fprintln(w, "在可信设备上打开下方地址，按页面提示完成注册。请勿转发此链接。")
	if links {
		fmt.Fprintf(w, "\x1b]8;;%s\x1b\\%s\x1b]8;;\x1b\\\n", raw, raw)
	} else {
		fmt.Fprintln(w, raw)
	}
	var qr bytes.Buffer
	if _, err := qrcodes.Fprintln(&qr, qrcodes.FormatSmall, raw); err != nil {
		return
	}
	row, _, _ := strings.Cut(qr.String(), "\n")
	if width <= 0 || len([]rune(row)) <= width {
		fmt.Fprint(w, qr.String())
	} else {
		fmt.Fprintln(w, "当前窗口较窄，可加宽后按回车重新显示二维码。")
	}
}

func stageLabel(stage string) string {
	switch stage {
	case "Running":
		return "已加入网络"
	case "NeedsLogin":
		return "等待登录"
	case "NeedsMachineAuth":
		return "等待管理员批准"
	case "Starting":
		return "正在连接"
	case "Stopped":
		return "组网已停止"
	default:
		return "等待网络"
	}
}

func (m *consoleMenu) diagnose(st serviceState, p profile) error {
	if p.Control != "" {
		u, err := url.Parse(p.Control)
		if err != nil || validateProfile(p) != nil {
			return errors.New("控制服务器配置无效")
		}
		u.Path = strings.TrimRight(u.Path, "/") + "/health"
		u.RawPath = ""
		client := http.Client{Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := client.Get(u.String())
		if err != nil {
			fmt.Fprintln(m.out, "Headscale 健康检查失败，检查网络、系统时间和证书。", safeText(err.Error()))
		} else {
			res.Body.Close()
			fmt.Fprintf(m.out, "Headscale   HTTP %d，TLS 证书有效至 %s\n", res.StatusCode, res.TLS.PeerCertificates[0].NotAfter.Local().Format("2006-01-02 15:04 MST"))
		}
	}
	if p.Role == "device" && p.SSH {
		status := localSSHStatus(context.Background(), "127.0.0.1:22")
		fmt.Fprintln(m.out, "本机 SSH   ", map[string]string{"responding": "已响应", "unreachable": "无法连接 127.0.0.1:22", "unknown": "未收到 SSH 服务标识"}[status])
	}
	c, err := m.service.session(st)
	if err != nil {
		return err
	}
	d, err := c.status()
	if err != nil {
		return err
	}
	printNetwork(m.out, d)
	return nil
}

var linuxUpdater = releaseUpdater

func (s userService) updateStatus(st serviceState) (setup, error) {
	c, err := s.session(st)
	if err != nil {
		return setup{}, err
	}
	d, err := c.status()
	if err != nil {
		return setup{}, err
	}
	if d.Busy {
		return setup{}, errors.New("请先结束运行中的任务和终端会话后再更新")
	}
	if !d.UpdateGuard {
		return setup{}, errors.New("旧服务不支持更新互斥，请确认空闲后用菜单 6 停止，再用新版程序的菜单 9 本地更新")
	}
	if d.Version == "" {
		return setup{}, errors.New("无法确认当前服务版本")
	}
	return d, nil
}

// Device-side SSH forwarding holds a shared lock, outside the manager's job list.
// Don't keep the exclusive lock while waiting for input or downloading.
func (s userService) preflightUpdate(st serviceState) (setup, error) {
	d, err := s.updateStatus(st)
	if err != nil {
		return setup{}, err
	}
	release, err := serviceGate(s.dir).acquire(true)
	if err != nil {
		return setup{}, err
	}
	release()
	return d, nil
}

func (m *consoleMenu) update(st serviceState) error {
	d, err := m.service.preflightUpdate(st)
	if err != nil {
		return err
	}
	u := linuxUpdater()
	u.current = d.Version
	checkCtx, cancelCheck := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancelCheck()
	info, err := u.check(checkCtx)
	if err != nil {
		return err
	}
	fmt.Fprintf(m.out, "服务版本 %s · 最新版本 %s\n%s\n", safeText(info.Current), safeText(info.Latest), safeText(info.Message))
	if !info.CanInstall || info.Selection == "" || info.Applied {
		return nil
	}
	answer, err := m.pick("[1] 校验并安装，完成后重启服务  [0] 返回", "0", "01")
	if err != nil || answer == "0" {
		return err
	}
	return m.service.swapAndVerify(st, info.Current, info.Latest, func(target string) error {
		applyCtx, cancelApply := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancelApply()
		installed, err := u.apply(applyCtx, info.Selection, target)
		if err != nil {
			return err
		}
		if !installed.Applied {
			return errors.New("更新尚未安装")
		}
		return nil
	})
}

func printNetwork(w io.Writer, d setup) {
	fmt.Fprintf(w, "组网状态    %s  %s\n", stageLabel(d.Stage), safeText(d.IP))
	if d.Message != "" {
		fmt.Fprintln(w, safeText(d.Message))
	}
	if d.Managed {
		if d.Stage != "Running" {
			return
		}
		if d.Role == "manager" {
			if !d.ManagerAuthorized {
				fmt.Fprintln(w, "管理权限    请在 Headscale 为本机分配 "+managerTag)
			} else {
				fmt.Fprintf(w, "可见节点    %d 台（以组网状态为准）\n", len(d.Paired))
			}
			return
		}
		fmt.Fprintln(w, "管理权限    Headscale 统一授权，无需配对")
		if len(d.Paired) == 0 {
			fmt.Fprintln(w, "管理端      暂无可见的 "+managerTag+" 节点")
			return
		}
	}
	if d.Role == "manager" {
		fmt.Fprintf(w, "已配对设备  %d 台\n", len(d.Paired))
		return
	}
	if len(d.Paired) == 0 {
		fmt.Fprintln(w, "管理端      未配对")
		return
	}
	peer := d.Paired[0]
	for _, manager := range d.Paired {
		online := "离线"
		if manager.Online {
			online = "在线"
		}
		fmt.Fprintf(w, "管理端      %s · %s\n", safeText(manager.Name), online)
	}
	if q := d.ManagerQuality; peer.Online && q != nil {
		label := map[string]string{"direct": "P2P 直连", "derp": "DERP 中继", "peer-relay": "节点中继", "timeout": "探测超时", "unavailable": "无法测量", "unknown": "路径未知"}[q.Route]
		if q.Region != "" {
			label += " · " + safeText(q.Region)
		}
		if q.RTT != nil {
			label += fmt.Sprintf(" · %.1f ms", *q.RTT)
		}
		fmt.Fprintln(w, "最近探测   ", safeText(peer.Name), "·", label)
	}
}
