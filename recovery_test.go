package main

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type recoveryStubMesh struct {
	mesh
	mu           sync.Mutex
	stage        string
	ip           string
	infoErr      error
	peers        []Device
	managers     map[string]bool
	rebinds      []string
	linkCallback func()
}

func (m *recoveryStubMesh) info(context.Context) (networkInfo, []Device, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.infoErr != nil {
		return networkInfo{}, nil, m.infoErr
	}
	return networkInfo{
		Stage:             m.stage,
		IP:                m.ip,
		Managed:           true,
		ManagerAuthorized: true,
		managers:          m.managers,
	}, append([]Device(nil), m.peers...), nil
}

func (m *recoveryStubMesh) rebind(_ context.Context, reason string) {
	m.mu.Lock()
	m.rebinds = append(m.rebinds, reason)
	m.mu.Unlock()
}

func (m *recoveryStubMesh) watchLinkChange(cb func()) func() {
	m.mu.Lock()
	m.linkCallback = cb
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		m.linkCallback = nil
		m.mu.Unlock()
	}
}

func (m *recoveryStubMesh) rebindCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.rebinds)
}

func TestRecoveryOnWakeSleepJumpAndReconnect(t *testing.T) {
	mgr := Device{ID: "mgr-1", Name: "MacMini", OS: "darwin", IP: "100.64.0.1", Online: true}
	m := &recoveryStubMesh{
		stage:    "Running",
		ip:       "100.64.0.3",
		peers:    []Device{mgr},
		managers: map[string]bool{mgr.ID: true},
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var pings atomic.Int32
	var recovers atomic.Int32
	l := &link{
		profile: profile{Role: "device", Name: "rm10", Control: "https://hs.example.test"},
		mesh:    m,
		paired:  map[string]Device{},
		ctx:     ctx,
		cancel:  cancel,
		wakeCh:  make(chan string, 1),
		pingPeer: func(_ context.Context, ip netip.Addr) error {
			if ip.String() == mgr.IP {
				pings.Add(1)
			}
			return nil
		},
		onRecover: func(context.Context) {
			recovers.Add(1)
		},
	}
	l.managerSample = &managerSample{peer: mgr, result: &quality{Route: "timeout"}}

	var clockMu sync.Mutex
	fakeNow := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return fakeNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		fakeNow = fakeNow.Add(d)
		clockMu.Unlock()
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		l.watchRecovery(15*time.Millisecond, 50*time.Millisecond, 0, nowFn)
	}()

	waitFor := func(cond func() bool, msg string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal(msg)
	}

	// 1. Explicit OS wake trigger clears stale managerSample, rebinds mesh, pings manager, invokes callback.
	l.triggerRecovery("system-wake")
	waitFor(func() bool { return recovers.Load() >= 1 && pings.Load() >= 1 && m.rebindCount() >= 1 }, "explicit wake did not trigger recovery")
	l.mu.Lock()
	if l.managerSample != nil {
		l.mu.Unlock()
		t.Fatal("stale managerSample was not cleared on wake")
	}
	l.mu.Unlock()

	// 2. Wall-clock sleep jump triggers sleep-wake recovery automatically.
	prevRecovers := recovers.Load()
	advance(5 * time.Minute)
	waitFor(func() bool { return recovers.Load() > prevRecovers }, "wall-clock sleep jump did not trigger recovery")

	// 3. Offline -> Online transition triggers reconnect recovery automatically.
	m.mu.Lock()
	m.infoErr = errors.New("network down")
	m.mu.Unlock()
	time.Sleep(40 * time.Millisecond)

	prevRecovers = recovers.Load()
	m.mu.Lock()
	m.infoErr = nil
	m.stage = "Running"
	m.mu.Unlock()
	waitFor(func() bool { return recovers.Load() > prevRecovers }, "offline->online transition did not trigger recovery")

	// 4. OS netmon link-change callback triggers recovery.
	prevRecovers = recovers.Load()
	m.mu.Lock()
	cb := m.linkCallback
	m.mu.Unlock()
	if cb == nil {
		t.Fatal("netmon link-change callback was not registered")
	}
	cb()
	waitFor(func() bool { return recovers.Load() > prevRecovers }, "link-change callback did not trigger recovery")

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watchRecovery did not exit on cancel")
	}
}

func TestManagerRecoveryPreservesManualLockAndRefreshesSamples(t *testing.T) {
	g := fixtureGateway()
	g.autoAgent = true
	if err := g.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := g.mode("rk3588", "manual", ""); err != nil {
		t.Fatal(err)
	}
	if err := g.mode("jetson", "revoke", ""); err != nil {
		t.Fatal(err)
	}
	stale := quality{Route: "timeout", Measured: time.Now()}
	g.mu.Lock()
	g.samples[Device{"rk3588", "RK3588", "Linux", "100.64.0.11", true}] = &stale
	g.mu.Unlock()

	var probed atomic.Int32
	g.probe = func(_ context.Context, d Device) quality {
		probed.Add(1)
		return fixtureQuality(d)
	}

	g.recoverAfterWake(t.Context())

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if probed.Load() >= 4 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if probed.Load() == 0 {
		t.Fatal("expected manager recovery to re-probe online devices")
	}
	if _, err := g.run(t.Context(), "rk3588", "system", "Agent"); err == nil {
		t.Fatal("manual lock lost after wake recovery")
	}
	if _, err := g.run(t.Context(), "jetson", "system", "Agent"); err == nil {
		t.Fatal("revoked status lost after wake recovery")
	}
}

func TestRecoveryLinkEventsAndPolling(t *testing.T) {
	for _, tc := range []struct {
		name              string
		onlineBeforeSleep bool
		delay             time.Duration
	}{
		{"offline-at-wake", true, time.Second},
		{"link-before-poll", false, 9 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				mgr := Device{ID: "mgr", IP: "100.64.0.1", Online: true}
				m := &recoveryStubMesh{
					stage:    "Running",
					ip:       "100.64.0.7",
					peers:    []Device{mgr},
					managers: map[string]bool{mgr.ID: true},
				}
				offline := errors.New("offline")
				if !tc.onlineBeforeSleep {
					m.infoErr = offline
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var probes atomic.Int32
				l := &link{
					ctx:      ctx,
					profile:  profile{Role: "device", Control: "https://hs.example.test"},
					mesh:     m,
					wakeCh:   make(chan string, 1),
					pingPeer: func(context.Context, netip.Addr) error { probes.Add(1); return nil },
				}
				go l.watchRecovery(10*time.Second, 15*time.Second, 2*time.Second, time.Now)
				synctest.Wait()
				if tc.onlineBeforeSleep {
					m.infoErr = offline
					l.triggerRecovery("system-wake")
					synctest.Wait()
				}
				time.Sleep(tc.delay)
				m.infoErr = nil
				m.linkCallback()
				synctest.Wait()
				if got := probes.Load(); got != 1 {
					t.Errorf("online event: got %d probes, want 1", got)
				}
				time.Sleep(22 * time.Second)
				synctest.Wait()
				if got := probes.Load(); got != 1 {
					t.Errorf("after polling: got %d probes, want 1, reasons=%v", got, m.rebinds)
				}

				// A second real transition inside the debounce window should
				// run at the deadline, without waiting for the next 10s poll.
				l.triggerRecovery("system-wake")
				synctest.Wait()
				m.infoErr = offline
				m.linkCallback()
				synctest.Wait()
				time.Sleep(time.Second)
				m.infoErr = nil
				m.linkCallback()
				synctest.Wait()
				if got := probes.Load(); got != 2 {
					t.Fatalf("during debounce: got %d probes, want 2", got)
				}
				time.Sleep(time.Second)
				synctest.Wait()
				if got := probes.Load(); got != 3 {
					t.Fatalf("at debounce deadline: got %d probes, want 3", got)
				}
			})
		})
	}
}

func TestRecoveryOfflineWakeThenFastReconnectWithProductionDebounce(t *testing.T) {
	synctest.Test(t, checkOfflineWakeThenFastReconnect)
}

func checkOfflineWakeThenFastReconnect(t *testing.T) {
	mgr := Device{ID: "mgr-1", Name: "MacMini", OS: "darwin", IP: "100.64.0.1", Online: true}
	m := &recoveryStubMesh{
		stage:    "NoState",
		ip:       "",
		infoErr:  errors.New("network offline"),
		peers:    []Device{mgr},
		managers: map[string]bool{mgr.ID: true},
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var pings atomic.Int32
	l := &link{
		profile: profile{Role: "device", Name: "rm10", Control: "https://hs.example.test"},
		mesh:    m,
		paired:  map[string]Device{},
		ctx:     ctx,
		cancel:  cancel,
		wakeCh:  make(chan string, 1),
		pingPeer: func(_ context.Context, ip netip.Addr) error {
			if ip.String() == mgr.IP {
				pings.Add(1)
			}
			return nil
		},
	}

	// Keep the production debounce and let polling observe the transitions.
	// Waiting for rebind alone races the subsequent manager lookup: the stub
	// could go online halfway through a recovery intended to run offline.
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.watchRecovery(250*time.Millisecond, 15*time.Second, 2*time.Second, time.Now)
	}()
	check := func(d time.Duration, want int32) {
		t.Helper()
		time.Sleep(d)
		synctest.Wait()
		if got := pings.Load(); got != want {
			t.Fatalf("after %s: got %d manager probes, want %d, reasons=%v", d, got, want, m.rebinds)
		}
	}
	synctest.Wait()
	l.triggerRecovery("system-wake")
	check(0, 0)
	if m.rebindCount() != 1 {
		t.Fatal("initial offline wake recovery did not run")
	}

	// The first online poll must probe even inside the offline wake's debounce.
	check(time.Second, 0)
	setNetwork := func(err error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.infoErr = err
		m.stage = "Running"
		m.ip = "100.64.0.3"
	}
	setNetwork(nil)
	check(250*time.Millisecond, 1)
	check(9*time.Second-250*time.Millisecond, 1)

	// After an online wake, a rapid flap must instead wait until the deadline.
	check(3*time.Second, 1)
	l.triggerRecovery("system-wake")
	check(0, 2)
	check(500*time.Millisecond, 2)
	setNetwork(errors.New("brief drop"))
	check(500*time.Millisecond, 2)
	setNetwork(nil)
	check(time.Second-time.Nanosecond, 2)
	check(time.Nanosecond, 3)
	check(5*time.Second, 3)

	cancel()
	synctest.Wait()
	select {
	case <-done:
	default:
		t.Fatal("watchRecovery did not exit on cancel")
	}
}
