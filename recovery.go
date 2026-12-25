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
	lastRecoverReady := false
	var retry <-chan time.Time

	checkReady := func() bool {
		checkCtx, cancel := context.WithTimeout(l.ctx, 4*time.Second)
		n, _, err := l.mesh.info(checkCtx)
		cancel()
		return err == nil && n.Stage == "Running" && n.IP != ""
	}
	wasReady := checkReady()

	for {
		var reason string
		select {
		case <-l.ctx.Done():
			return
		case reason = <-l.wakeCh:
		case <-tick.C:
		case <-retry:
		}
		wall := now().Round(0)
		if reason == "" && wall.Sub(lastWall) > tickInterval+sleepThreshold {
			reason = "sleep-wake"
		}
		lastWall = wall

		// Events and polls consume the same transition. A wake while offline
		// cannot satisfy the first recovery after the network becomes ready.
		ready := checkReady()
		reconnect := ready && (!wasReady || retry != nil)
		wasReady = ready
		retry = nil
		if reconnect {
			reason = "reconnect"
		}
		if reason == "" {
			continue
		}
		current := now()
		if !lastRecover.IsZero() && debounce > 0 && (!reconnect || lastRecoverReady) {
			if remaining := debounce - current.Sub(lastRecover); remaining > 0 {
				if reconnect {
					retry = time.After(remaining)
				}
				continue
			}
		}
		lastRecover = current
		lastRecoverReady = ready
		rCtx, cancel := context.WithTimeout(l.ctx, 10*time.Second)
		l.recover(rCtx, reason)
		cancel()
	}
}
