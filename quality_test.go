package main

import (
	"context"
	"testing"
	"time"

	"tailscale.com/ipn/ipnstate"
)

func TestPingQuality(t *testing.T) {
	zero := pingQuality(&ipnstate.PingResult{Endpoint: "127.0.0.1:1234"}, nil)
	if zero.Route != "direct" || zero.RTT == nil || *zero.RTT != 0 {
		t.Fatal("lost sub-tick loopback response")
	}
	for _, tc := range []struct {
		route  string
		result *ipnstate.PingResult
		err    error
		hasRTT bool
	}{
		{"direct", &ipnstate.PingResult{Endpoint: "127.0.0.1:1234", LatencySeconds: .0125}, nil, true},
		{"derp", &ipnstate.PingResult{DERPRegionID: 1, DERPRegionCode: "test", LatencySeconds: .0125}, nil, true},
		{"peer-relay", &ipnstate.PingResult{PeerRelay: "relay", LatencySeconds: .0125}, nil, true},
		{"unknown", &ipnstate.PingResult{LatencySeconds: .0125}, nil, true},
		{"unavailable", &ipnstate.PingResult{Err: "unknown peer"}, nil, false},
		{"unavailable", nil, nil, false},
		{"unavailable", &ipnstate.PingResult{}, nil, false},
		{"timeout", nil, context.DeadlineExceeded, false},
	} {
		q := pingQuality(tc.result, tc.err)
		if q.Route != tc.route || (q.RTT != nil) != tc.hasRTT || (q.RTT != nil && *q.RTT != 12.5) || q.Measured.IsZero() {
			t.Errorf("want %s, got %+v", tc.route, q)
		}
		if tc.route == "derp" && q.Region != "test" {
			t.Error("missing relay region")
		}
	}
}

func TestProbeLifecycle(t *testing.T) {
	g := newGateway(false)
	online := Device{ID: "board", Online: true}
	g.devices = []Device{online, {ID: "offline"}}
	started := make(chan Device, 4)
	release := make(chan struct{})
	g.probe = func(ctx context.Context, d Device) quality {
		started <- d
		select {
		case <-release:
		case <-ctx.Done():
		}
		return measured("direct", 8)
	}
	g.measure()
	select {
	case d := <-started:
		if d != online {
			t.Fatal(d)
		}
	case <-time.After(time.Second):
		t.Fatal("probe did not start")
	}
	g.measure()
	g.discover = func(context.Context) ([]Device, error) { return []Device{{ID: "board", Online: false}}, nil }
	if err := g.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for {
		g.mu.Lock()
		done := g.cancelProbes == nil
		g.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("probe did not stop")
		}
		time.Sleep(time.Millisecond)
	}
	if len(g.samples) != 0 || len(started) != 0 {
		t.Fatal("stale result or redundant probe")
	}
}

func TestPendingMeasureCoversNewDevice(t *testing.T) {
	g := newGateway(false)
	first := Device{ID: "board-1", Online: true}
	second := Device{ID: "board-2", Online: true}
	g.devices = []Device{first}
	firstStarted := make(chan struct{}, 1)
	secondDone := make(chan struct{}, 1)
	release := make(chan struct{})
	g.probe = func(ctx context.Context, d Device) quality {
		if d.ID == first.ID {
			select {
			case firstStarted <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-ctx.Done():
			}
		} else if d.ID == second.ID {
			select {
			case secondDone <- struct{}{}:
			default:
			}
		}
		return measured("direct", 5)
	}
	g.measure()
	select {
	case <-firstStarted:
	case <-time.After(time.Second):
		t.Fatal("first probe did not start")
	}
	g.mu.Lock()
	g.devices = []Device{first, second}
	g.mu.Unlock()
	g.measure()
	close(release)
	select {
	case <-secondDone:
	case <-time.After(time.Second):
		t.Fatal("pending measure did not probe newly appeared device")
	}
}
