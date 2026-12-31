package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

type streamOptions struct {
	Adaptive   bool   `json:"adaptive,omitempty"`
	Relay      bool   `json:"relay,omitempty"`
	LowLatency bool   `json:"lowLatency,omitempty"`
	SystemKeys string `json:"systemKeys,omitempty"`
	Height     int    `json:"height"`
	Bitrate    int    `json:"bitrate"`
	Codec      string `json:"codec"`
	YUV444     *bool  `json:"yuv444,omitempty"`
	Native     bool   `json:"native,omitempty"`
	Stats      bool   `json:"stats,omitempty"`
}

func (o streamOptions) args(action string, local displaySize) ([]string, error) {
	if action == "desktop-pair" {
		return []string{"pair", "127.0.0.1"}, nil
	}
	if action != "desktop-start" || (!o.Native && o.Height != 1080 && o.Height != 1440) || o.Bitrate < 10 || o.Bitrate > 500 ||
		(o.Codec != "auto" && o.Codec != "H.264" && o.Codec != "HEVC") {
		return nil, errors.New("请选择原生、1080p 或 1440p、10–500 Mbps 和支持的编码")
	}
	args := []string{"stream", "127.0.0.1", "Desktop"}
	if o.Native {
		if !local.valid() {
			return nil, errors.New("无法确认本机主屏的像素尺寸，请选择固定分辨率")
		}
		args = append(args, "--resolution", local.String(), "--display-mode", "borderless", "--no-game-optimization")
	} else {
		args = append(args, "--"+strconv.Itoa(o.Height))
	}
	chroma := "--yuv444"
	if o.YUV444 != nil && !*o.YUV444 {
		chroma = "--no-yuv444"
	}
	args = append(args, "--fps", "60", "--bitrate", strconv.Itoa(o.Bitrate*1000), "--video-codec", o.Codec,
		"--absolute-mouse", "--packet-size", "1152", chroma)
	if o.LowLatency {
		args = append(args, "--no-vsync", "--no-frame-pacing")
	}
	switch o.SystemKeys {
	case "", "inherit":
	case "fullscreen", "never":
		args = append(args, "--capture-system-keys", o.SystemKeys)
	default:
		return nil, errors.New("请选择有效的系统快捷键模式")
	}
	if o.Stats {
		args = append(args, "--performance-overlay")
	}
	return args, nil
}

func moonlightPath() (string, error) {
	paths := []string{}
	if custom := os.Getenv("AINET_MOONLIGHT"); custom != "" {
		if !filepath.IsAbs(custom) {
			return "", errors.New("AINET_MOONLIGHT 必须是可执行文件的绝对路径")
		}
		paths = append(paths, custom)
	} else {
		switch runtime.GOOS {
		case "darwin":
			const app = "Applications/Moonlight.app/Contents/MacOS/Moonlight"
			paths = append(paths, "/"+app)
			if home, err := os.UserHomeDir(); err == nil {
				paths = append(paths, filepath.Join(home, app))
			}
		case "windows":
			for _, key := range []string{"ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
				if dir := os.Getenv(key); filepath.IsAbs(dir) {
					paths = append(paths, filepath.Join(dir, "Moonlight Game Streaming", "Moonlight.exe"), filepath.Join(dir, "Moonlight", "Moonlight.exe"))
				}
			}
		}
		paths = append(paths, "moonlight", "moonlight-qt")
	}
	for _, path := range paths {
		if bin, err := exec.LookPath(path); err == nil && filepath.IsAbs(bin) {
			return bin, nil
		}
	}
	return "", errors.New("未找到 Moonlight，请在本机安装 Moonlight Qt，或通过 AINET_MOONLIGHT 指定可执行文件")
}

// The owner desktop has its own lifetime. Only one bridge can bind the local
// GameStream ports, but it never reserves an Agent task or SSH slot.
func (g *gateway) startDesktop(ctx context.Context, id, action string, opts streamOptions) error {
	l := g.desktopLink
	if l == nil {
		return errors.New("远程桌面需要内置组网管理端")
	}
	g.mu.Lock()
	d, ok := g.find(id)
	if !ok || !d.Online || g.grants[id].User == "" || g.revoked[id] {
		g.mu.Unlock()
		return errors.New("请先为在线设备授权")
	}
	if g.desktop != nil {
		g.mu.Unlock()
		return errors.New("请先断开已有的远程桌面")
	}
	s := newDesktopSession(l.ctx, d)
	g.desktop = s
	g.desktopID, g.desktopMode, g.desktopError = id, action, ""
	g.mu.Unlock()
	finish := func(msg string) {
		s.cancel()
		g.mu.Lock()
		g.desktop = nil
		g.desktopMode, g.desktopError = "", msg
		g.mu.Unlock()
	}
	return l.launchDesktop(ctx, s, action, opts, finish)
}

// Device owners only get a desktop client. No Agent gateway or execution
// privileges are created on the device.
func (l *link) controlDesktop(ctx context.Context, q edit) error {
	if l.Role != "device" || !l.DesktopControl {
		return errors.New("设备端未启用控制管理端桌面")
	}
	h := &l.desktop
	if q.Action == "desktop-stop" {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.outgoing == nil || h.outgoing.peer.ID != q.ID {
			return errors.New("未找到桌面会话")
		}
		h.outgoing.cancel()
		return nil
	}
	_, peers, err := l.list(ctx)
	if err != nil {
		return err
	}
	for _, d := range peers {
		if d.ID == q.ID && d.Online {
			s := newDesktopSession(l.ctx, d)
			return l.launchDesktop(ctx, s, q.Action, q.Stream, func(string) { s.cancel() })
		}
	}
	return errors.New("请选择在线且已授权的管理端")
}

func (l *link) launchDesktop(ctx context.Context, s *desktopSession, action string, opts streamOptions, done func(string)) error {
	h := &l.desktop
	h.mu.Lock()
	if h.outgoing != nil || h.active != nil {
		h.mu.Unlock()
		done("")
		return errors.New("请先断开已有的远程桌面")
	}
	h.outgoing, h.target, h.mode, h.lastError = s, s.peer.ID, action, ""
	previous := 0
	if h.recent.id == s.peer.ID && h.recent.ip == s.peer.IP && time.Now().Before(h.recent.until) {
		previous = h.recent.cap
	}
	h.mu.Unlock()
	finish := func(msg string) {
		h.mu.Lock()
		h.outgoing, h.mode, h.lastError = nil, "", msg
		if v := s.health.Load(); v != nil && v.Next < v.Rate {
			h.recent = recentRate{s.peer.ID, s.peer.IP, v.Next, time.Now().Add(10 * time.Minute)}
		}
		h.mu.Unlock()
		done(msg)
	}
	started := false
	defer func() {
		if !started {
			finish("")
		}
	}()
	s.trackVideo = action == "desktop-start"
	if s.trackVideo && opts.Native {
		s.native = h.display(ctx)
	}
	args, err := opts.args(action, s.native)
	if err != nil {
		return err
	}

	bin, err := moonlightPath()
	if err != nil {
		return err
	}
	release, err := l.gate.enter()
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, s.cancel)
	closeBridge, err := l.openDesktop(s)
	if err == nil && action == "desktop-start" {
		opts.Bitrate = s.path.beginMonitoring(ctx, opts, previous)
		args, err = opts.args(action, s.native)
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			closeBridge()
		}
	}
	stop()
	if err != nil {
		release()
		return err
	}
	args[1] = l.clientAddress()
	cmd := exec.CommandContext(s.ctx, bin, args...)
	if err := cmd.Start(); err != nil {
		closeBridge()
		release()
		return errors.New("无法启动 Moonlight，请检查安装路径和运行权限")
	}
	started = true
	go func() {
		err := cmd.Wait()
		msg := ""
		if err != nil && s.ctx.Err() == nil {
			msg = "Moonlight 已退出，请检查配对、Desktop 应用和串流参数。"
		}
		closeBridge()
		release()
		finish(msg)
	}()
	return nil
}

func (g *gateway) stopDesktop(id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.desktop == nil || g.desktop.peer.ID != id {
		return errors.New("未找到桌面会话")
	}
	g.desktop.cancel()
	return nil
}
