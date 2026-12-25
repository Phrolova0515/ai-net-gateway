package main

import (
	"context"
	"net/netip"
	"sync"
	"time"

	"tailscale.com/net/netmon"
)

type wakeableMesh interface {
	rebind(ctx context.Context, reason string)
	watchLinkChange(cb func()) (unregister func())
}

func (t *tailnet) rebind(_ context.Context, reason string) {
	if t == nil || t.server == nil {
		return
	}
	sys := t.server.Sys()
	if sys == nil {
		return
	}
	if mon, ok := sys.NetMon.GetOK(); ok && mon != nil {
		mon.InjectEvent()
	}
	if ms, ok := sys.MagicSock.GetOK(); ok && ms != nil {
		ms.Rebind()
		ms.ReSTUN(reason)
	}
}

func (t *tailnet) watchLinkChange(cb func()) func() {
	if t == nil || t.server == nil || cb == nil {
		return func() {}
	}
	sys := t.server.Sys()
	if sys == nil {
		return func() {}
	}
	if mon, ok := sys.NetMon.GetOK(); ok && mon != nil {
		return mon.RegisterChangeCallback(func(delta *netmon.ChangeDelta) {
			if delta != nil && !delta.IsInitialState && (delta.RebindLikelyRequired || delta.TimeJumped()) {
				cb()
			}
		})
	}
	return func() {}
}

var (
	systemWakeMu sync.RWMutex
	systemWakeFn func()
)

func setSystemWakeHandler(fn func()) func() {
	systemWakeMu.Lock()
	prev := systemWakeFn
	systemWakeFn = fn
	systemWakeMu.Unlock()
	return func() {
		systemWakeMu.Lock()
		systemWakeFn = prev
		systemWakeMu.Unlock()
	}
}

func triggerSystemWake() {
	systemWakeMu.RLock()
	fn := systemWakeFn
	systemWakeMu.RUnlock()
	if fn != nil {
		fn()
	}
}

func (l *link) triggerRecovery(reason string) {
	if l == nil || l.wakeCh == nil {
		return
	}
	select {
	case l.wakeCh <- reason:
	default:
	}
}

func (l *link) resumeManagerOnce(ctx context.Context) {
	if l.Role != "device" || l.pingPeer == nil {
		return
	}
	_, peers, err := l.list(ctx)
	if err != nil {
		return
	}
	for _, peer := range peers {
		if !peer.Online || !l.allowed(ctx, peer) {
			continue
		}
		ip, err := netip.ParseAddr(peer.IP)
		if err != nil {
			continue
		}
		pingCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		_ = l.pingPeer(pingCtx, ip)
		cancel()
	}
}

func (l *link) recover(ctx context.Context, reason string) {
	if ctx.Err() != nil {
		return
	}
	l.mu.Lock()
	l.managerSample = nil
	cb := l.onRecover
	l.mu.Unlock()

	if wm, ok := l.mesh.(wakeableMesh); ok {
		wm.rebind(ctx, reason)
	}
	if l.Role == "device" {
		l.resumeManagerOnce(ctx)
	}
	if cb != nil {
		cb(ctx)
	}
}

// watchRecovery handles sleep/wake transitions, OS link changes, and offline-to-online
// reconnects so long-running Mac mini and desktop nodes recover promptly without stale state.
func (l *link) watchRecovery(tickInterval, sleepThreshold, debounce time.Duration, now func() time.Time) {
	if tickInterval <= 0 {
		tickInterval = 10 * time.Second
	}
	if sleepThreshold <= 0 {
		sleepThreshold = 15 * time.Second
	}
	if now == nil {
		now = time.Now
	}

	unregister := func() {}
	if wm, ok := l.mesh.(wakeableMesh); ok {
		unregister = wm.watchLinkChange(func() {
			l.triggerRecovery("link-change")
		})
	}
	defer unregister()

	tick := time.NewTicker(tickInterval)
	defer tick.Stop()

	lastWall := now().Round(0)
	var lastRecover time.Time
	seenInitial := false
	wasReady := false

	runRecover := func(reason string) {
		current := now()
		if !lastRecover.IsZero() && debounce > 0 && current.Sub(lastRecover) < debounce {
			return
		}
		lastRecover = current
		rCtx, cancel := context.WithTimeout(l.ctx, 10*time.Second)
		l.recover(rCtx, reason)
		cancel()
	}

	for {
		select {
		case <-l.ctx.Done():
			return
		case reason := <-l.wakeCh:
			lastWall = now().Round(0)
			runRecover(reason)
		case <-tick.C:
			wall := now().Round(0)
			jumped := wall.Sub(lastWall) > tickInterval+sleepThreshold
			lastWall = wall
			if jumped {
				runRecover("sleep-wake")
			}

			checkCtx, cancel := context.WithTimeout(l.ctx, 4*time.Second)
			n, _, err := l.mesh.info(checkCtx)
			cancel()
			ready := err == nil && n.Stage == "Running" && n.IP != ""
			if seenInitial && !wasReady && ready {
				runRecover("reconnect")
			}
			seenInitial = true
			wasReady = ready
		}
	}
}
