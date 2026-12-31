package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"tailscale.com/client/local"
)

type access struct {
	User    string `json:"user"`
	Level   string `json:"level,omitempty"`
	Manual  bool   `json:"manual"`
	Revoked bool   `json:"revoked,omitempty"`
}

func effectiveLevel(a access) string {
	if a.User == "" {
		return ""
	}
	if a.Level == "exec" {
		return "exec"
	}
	return "readonly"
}

type entry struct {
	Device
	access
	Desktop       string        `json:"desktop,omitempty"`
	DesktopError  string        `json:"desktopError,omitempty"`
	DesktopHealth *streamHealth `json:"desktopHealth,omitempty"`
	Busy          bool          `json:"busy"`
	Supported     bool          `json:"supported"`
	Quality       *quality      `json:"quality,omitempty"`
}
type job struct {
	Seq     int       `json:"seq"`
	Device  string    `json:"device"`
	Name    string    `json:"name"`
	Actor   string    `json:"actor"`
	Check   string    `json:"check"`
	Command string    `json:"command"`
	Status  string    `json:"status"`
	Output  string    `json:"output"`
	Time    time.Time `json:"time"`
}
type gateway struct {
	gate           workGate
	discover       discover
	execute        execute
	autoAgent      bool
	refreshMu      sync.Mutex
	mu             sync.Mutex
	devices        []Device
	probe          probe
	samples        map[Device]*quality
	cancelProbes   context.CancelFunc
	pendingMeasure bool
	grants         map[string]access
	revoked        map[string]bool
	manualLocks    map[string]bool
	running        map[string]context.CancelFunc
	sessions       map[string]map[uint64]context.CancelFunc
	nextSession    uint64
	history        []*job
	seq            int
	warning        string
	desktopLink    *link
	desktop        *desktopSession
	desktopID      string
	desktopMode    string
	desktopError   string
}

func newGateway() *gateway {
	g := &gateway{
		discover: tailscale, execute: ssh,
		grants: map[string]access{}, revoked: map[string]bool{}, manualLocks: map[string]bool{},
		running:  map[string]context.CancelFunc{},
		sessions: map[string]map[uint64]context.CancelFunc{},
		probe:    networkProbe(&local.Client{}), samples: map[Device]*quality{},
	}
	return g
}

func (g *gateway) refresh(ctx context.Context) error {
	g.refreshMu.Lock()
	defer g.refreshMu.Unlock()
	devices, err := g.discover(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.devices = devices
	for d := range g.samples {
		if current, ok := g.find(d.ID); !ok || current != d {
			delete(g.samples, d)
		}
	}
	g.warning = ""
	if err != nil {
		g.warning = err.Error()
		if len(g.grants) > 0 {
			g.warning += " 设备授权已清除，请在重新连接后再次授权。"
		}
	}
	if s := g.desktop; s != nil {
		if current, ok := g.find(s.peer.ID); !ok || !current.Online || current.IP != s.peer.IP {
			s.cancel()
		}
	}
	for id := range g.grants {
		if _, ok := g.find(id); !ok {
			g.stop(id)
			delete(g.grants, id)
		}
	}
	for id := range g.running {
		if d, ok := g.find(id); !ok || !d.Online {
			g.stop(id)
		}
	}
	for id := range g.sessions {
		if d, ok := g.find(id); !ok || !d.Online {
			g.stop(id)
		}
	}
	return err
}

func (g *gateway) find(id string) (Device, bool) {
	for _, d := range g.devices {
		if d.ID == id {
			return d, true
		}
	}
	return Device{}, false
}

func (g *gateway) stopSessions(id string) {
	for _, cancel := range g.sessions[id] {
		cancel()
	}
}

func (g *gateway) stop(id string) {
	if cancel, ok := g.running[id]; ok {
		cancel()
	}
	g.stopSessions(id)
}

func (g *gateway) isBusy() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.desktop != nil || len(g.running) > 0 {
		return true
	}
	for _, m := range g.sessions {
		if len(m) > 0 {
			return true
		}
	}
	return false
}

func (g *gateway) stopAll() {
	if g.desktop != nil {
		g.desktop.cancel()
	}
	for id := range g.running {
		g.stop(id)
	}
	for id := range g.sessions {
		g.stop(id)
	}
}

func (g *gateway) recoverAfterWake(ctx context.Context) {
	g.mu.Lock()
	clear(g.samples)
	g.mu.Unlock()
	if g.refresh(ctx) == nil {
		g.measure()
	}
}

func (g *gateway) snapshot(agent bool) any {
	g.mu.Lock()
	defer g.mu.Unlock()
	devices := []entry{}
	jobs := []job{}
	for _, d := range g.devices {
		a := g.grants[d.ID]
		a.Level = effectiveLevel(a)
		if g.manualLocks[d.ID] {
			a.Manual = true
		}
		if g.revoked[d.ID] {
			a.Revoked = true
		}
		if agent && !g.autoAgent && (a.User == "" || a.Manual) {
			continue
		}
		busy := g.running[d.ID] != nil || len(g.sessions[d.ID]) > 0
		row := entry{Device: d, access: a, Busy: busy, Supported: command(d.OS, "system") != ""}
		if !agent && d.ID == g.desktopID {
			row.Desktop, row.DesktopError = g.desktopMode, g.desktopError
			if g.desktop != nil {
				row.DesktopHealth = g.desktop.health.Load()
			}
		}
		if q := g.samples[d]; d.Online && q != nil && time.Since(q.Measured) < time.Minute {
			copyQ := *q
			row.Quality = &copyQ
		}
		devices = append(devices, row)
	}
	if !agent {
		for i := len(g.history) - 1; i >= 0; i-- {
			jobs = append(jobs, *g.history[i])
		}
	}
	return struct {
		Devices []entry `json:"devices"`
		Jobs    []job   `json:"jobs"`
		Warning string  `json:"warning"`
	}{devices, jobs, g.warning}
}

func (g *gateway) mode(id, action, user string) error {
	return g.modeFor(id, action, user, false)
}

func (g *gateway) modeFor(id, action, user string, byAgent bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	d, ok := g.find(id)
	if !ok {
		return errors.New("设备已变更，请刷新列表")
	}
	a := g.grants[id]
	switch action {
	case "grant":
		if g.manualLocks[id] || a.Manual {
			return errors.New("设备处于人工接管状态，请先交还控制")
		}
		if byAgent {
			if !g.autoAgent {
				return errors.New("Agent 无权操作")
			}
			if g.revoked[id] {
				return errors.New("设备授权已被控制台撤销，请先在控制台重新授权")
			}
		}
		if !username.MatchString(user) || a.User != "" || command(d.OS, "system") == "" || !d.Online {
			return errors.New("请检查在线状态、授权状态和 SSH 用户名")
		}
		if !byAgent {
			delete(g.revoked, id)
		}
		g.grants[id] = access{User: user, Level: "readonly"}
	case "grant-exec":
		if byAgent {
			return errors.New("Agent 无权提升为完整执行权限，请在 AI Net 管理端控制台授权")
		}
		if g.manualLocks[id] || a.Manual {
			return errors.New("设备处于人工接管状态，请先交还控制")
		}
		if !d.Online || command(d.OS, "system") == "" {
			return errors.New("请确认设备在线且受支持")
		}
		if a.User == "" {
			if user == "" {
				user = "local"
			}
			if !username.MatchString(user) {
				return errors.New("请检查 SSH 用户名")
			}
			a.User = user
		}
		delete(g.revoked, id)
		a.Level = "exec"
		g.grants[id] = a
	case "grant-readonly":
		if byAgent {
			return errors.New("Agent 无权修改权限等级")
		}
		if g.manualLocks[id] || a.Manual {
			return errors.New("设备处于人工接管状态，请先交还控制")
		}
		if a.User == "" {
			if user == "" {
				user = "local"
			}
			if !username.MatchString(user) || !d.Online || command(d.OS, "system") == "" {
				return errors.New("请检查在线状态、授权状态和 SSH 用户名")
			}
			a.User = user
		}
		delete(g.revoked, id)
		g.stopSessions(id)
		a.Level = "readonly"
		g.grants[id] = a
	case "revoke":
		if g.desktopLink != nil {
			g.desktopLink.desktop.withdraw(id)
		}
		if s := g.desktop; s != nil && s.peer.ID == id {
			s.cancel()
		}
		g.stop(id)
		delete(g.grants, id)
		delete(g.manualLocks, id)
		g.revoked[id] = true
	case "manual":
		if a.User == "" {
			return errors.New("设备尚未授权")
		}
		a.Manual = true
		g.stop(id)
		g.grants[id] = a
		g.manualLocks[id] = true
	case "release":
		if a.User == "" && !g.manualLocks[id] {
			return errors.New("设备尚未授权")
		}
		if g.running[id] != nil || len(g.sessions[id]) > 0 {
			return errors.New("请先关闭终端或等待任务结束")
		}
		delete(g.manualLocks, id)
		if a.User != "" {
			a.Manual = false
			g.grants[id] = a
		}
	default:
		return errors.New("无效操作")
	}
	return nil
}

func (g *gateway) run(ctx context.Context, id, check, actor string) (job, error) {
	done, err := g.gate.enter()
	if err != nil {
		return job{}, err
	}
	defer done()
	if err := g.refresh(ctx); err != nil {
		return job{}, err
	}
	g.mu.Lock()
	d, ok := g.find(id)
	a := g.grants[id]
	cmd := command(d.OS, check)
	if ok && d.Online && cmd != "" && !a.Manual && !g.manualLocks[id] && !g.revoked[id] && a.User == "" && g.autoAgent && actor == "Agent" {
		a = access{User: "local", Level: "readonly"}
		g.grants[id] = a
	}
	if !ok || !d.Online || a.User == "" || a.Manual || g.manualLocks[id] || g.revoked[id] || cmd == "" || g.running[id] != nil || len(g.running) >= 12 {
		g.mu.Unlock()
		return job{}, errors.New("请确认设备在线、已授权且空闲，并选择支持的检查项")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	g.running[id] = cancel
	g.seq++
	j := &job{
		Seq: g.seq, Device: id, Name: d.Name, Actor: actor,
		Check: check, Command: cmd, Time: time.Now(), Status: "running",
	}
	g.history = append(g.history, j)
	if len(g.history) > 100 {
		for i, v := range g.history {
			if v.Status != "running" {
				g.history = append(g.history[:i], g.history[i+1:]...)
				break
			}
		}
	}
	g.mu.Unlock()
	output, err := g.execute(ctx, d, a.User, cmd)
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.running, id)
	j.Output = output
	switch ctx.Err() {
	case context.Canceled:
		j.Status = "stopped"
		j.Output = "网关已停止等待执行结果。"
	case context.DeadlineExceeded:
		j.Status = "failed"
		j.Output = "连接或执行超时。"
	default:
		j.Status = "done"
		if err != nil {
			j.Status = "failed"
			j.Output = fmt.Sprintf("%s\n执行失败 (%v)", output, err)
		}
	}
	return *j, nil
}

func (g *gateway) appendJobLocked(id, name, actor, check, cmd string) *job {
	g.seq++
	j := &job{
		Seq: g.seq, Device: id, Name: name, Actor: actor,
		Check: check, Command: cmd, Time: time.Now(), Status: "running",
	}
	g.history = append(g.history, j)
	if len(g.history) > 100 {
		for i, v := range g.history {
			if v.Status != "running" {
				g.history = append(g.history[:i], g.history[i+1:]...)
				break
			}
		}
	}
	return j
}

func (g *gateway) totalSessionsLocked() int {
	n := 0
	for _, m := range g.sessions {
		n += len(m)
	}
	return n
}

func (g *gateway) beginSession(ctx context.Context, id string, needExec bool, actor, checkName, cmdSummary string, trackJob bool) (Device, context.Context, func(status, output string), error) {
	gateDone, err := g.gate.enter()
	if err != nil {
		return Device{}, nil, nil, err
	}
	if err := g.refresh(ctx); err != nil {
		gateDone()
		return Device{}, nil, nil, err
	}
	g.mu.Lock()
	d, ok := g.find(id)
	if !ok || !d.Online {
		g.mu.Unlock()
		gateDone()
		return Device{}, nil, nil, errors.New("设备离线或不存在，请刷新设备列表")
	}
	a := g.grants[id]
	if a.Manual || g.manualLocks[id] {
		g.mu.Unlock()
		gateDone()
		return Device{}, nil, nil, errors.New("设备处于人工接管状态，请先在控制台交还控制")
	}
	if g.revoked[id] {
		g.mu.Unlock()
		gateDone()
		return Device{}, nil, nil, errors.New("设备授权已被控制台撤销，请先在控制台重新授权")
	}
	if !needExec && a.User == "" && g.autoAgent && actor == "Agent" {
		a = access{User: "local", Level: "readonly"}
		g.grants[id] = a
	}
	level := effectiveLevel(a)
	if level == "" {
		g.mu.Unlock()
		gateDone()
		return Device{}, nil, nil, errors.New("设备尚未授权，请先在 AI Net 管理端控制台授权")
	}
	if needExec && level != "exec" {
		g.mu.Unlock()
		gateDone()
		return Device{}, nil, nil, errors.New("该设备当前仅为只读权限，请在 AI Net 管理端控制台为其开启「完整执行」权限")
	}
	if len(g.sessions[id]) >= 8 || g.totalSessionsLocked() >= 24 {
		g.mu.Unlock()
		gateDone()
		return Device{}, nil, nil, errors.New("当前并发任务或隧道数量已达上限，请稍后重试")
	}
	sCtx, cancel := context.WithCancel(ctx)
	g.nextSession++
	sid := g.nextSession
	if g.sessions[id] == nil {
		g.sessions[id] = map[uint64]context.CancelFunc{}
	}
	g.sessions[id][sid] = cancel
	var j *job
	if trackJob {
		j = g.appendJobLocked(id, d.Name, actor, checkName, cmdSummary)
	}
	g.mu.Unlock()

	var once sync.Once
	finish := func(status, output string) {
		once.Do(func() {
			cancel()
			g.mu.Lock()
			if m := g.sessions[id]; m != nil {
				delete(m, sid)
				if len(m) == 0 {
					delete(g.sessions, id)
				}
			}
			if j != nil {
				if status == "" {
					status = "done"
				}
				j.Status = status
				j.Output = output
			}
			g.mu.Unlock()
			gateDone()
		})
	}
	return d, sCtx, finish, nil
}
