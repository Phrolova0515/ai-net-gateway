package main

import (
	"context"
	"errors"
	"math"
	"net/netip"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
)

type quality struct {
	Route    string    `json:"route"`
	RTT      *float64  `json:"rttMs,omitempty"`
	Region   string    `json:"region,omitempty"`
	Measured time.Time `json:"measuredAt"`
}

type probe func(context.Context, Device) quality

func measured(route string, ms float64) quality {
	return quality{Route: route, RTT: &ms, Measured: time.Now()}
}

func pingQuality(p *ipnstate.PingResult, err error) quality {
	if errors.Is(err, context.DeadlineExceeded) {
		return quality{Route: "timeout", Measured: time.Now()}
	}
	if err != nil || p == nil || p.IsLocalIP || p.Err != "" || p.LatencySeconds < 0 || math.IsNaN(p.LatencySeconds) || math.IsInf(p.LatencySeconds, 0) {
		return quality{Route: "unavailable", Measured: time.Now()}
	}
	q := measured("unknown", p.LatencySeconds*1000)
	switch {
	case p.PeerRelay != "":
		q.Route = "peer-relay"
	case p.DERPRegionID != 0:
		q.Route = "derp"
		q.Region = p.DERPRegionCode
	case p.Endpoint != "":
		q.Route = "direct"
	case p.LatencySeconds == 0:
		// A valid path can have a zero-duration round trip on loopback.
		return quality{Route: "unavailable", Measured: q.Measured}
	}
	return q
}

func networkProbe(client *local.Client) probe {
	return func(ctx context.Context, d Device) quality {
		ip, err := netip.ParseAddr(d.IP)
		if err != nil {
			return quality{Route: "unavailable", Measured: time.Now()}
		}
		ping := func() quality {
			res, err := client.Ping(ctx, ip, tailcfg.PingDisco)
			return pingQuality(res, err)
		}
		q := ping()
		// An initial relay reply may arrive before the peers establish a direct path.
		if q.Route == "derp" || q.Route == "peer-relay" {
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 1500*time.Millisecond {
				select {
				case <-ctx.Done():
					return q
				case <-time.After(time.Second):
					if next := ping(); next.RTT != nil {
						return next
					}
				}
			}
		}
		return q
	}
}

func demoQuality(d Device) quality {
	switch d.ID {
	case "rk3588":
		return measured("direct", 12)
	case "jetson":
		return measured("direct", 23)
	case "workstation":
		return measured("derp", 86)
	case "gpu-server":
		return measured("peer-relay", 41)
	}
	return quality{Route: "unavailable", Measured: time.Now()}
}

// Only a console refresh schedules probes. Job execution and Agent polling
// can read the results without creating any extra network traffic.
func (g *gateway) measure() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cancelProbes != nil {
		g.pendingMeasure = true
		return
	}
	g.pendingMeasure = false
	var queue []Device
	for _, d := range g.devices {
		if !d.Online {
			continue
		}
		if g.demo {
			q := demoQuality(d)
			g.samples[d] = &q
			continue
		}
		queue = append(queue, d)
	}
	if len(queue) == 0 || g.probe == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	g.cancelProbes = cancel
	next := func() (Device, bool) {
		g.mu.Lock()
		defer g.mu.Unlock()
		for len(queue) > 0 && ctx.Err() == nil {
			d := queue[0]
			queue = queue[1:]
			if now, ok := g.find(d.ID); ok && now == d {
				return d, true
			}
		}
		return Device{}, false
	}
	var wg sync.WaitGroup
	for range min(len(queue), 6) {
		wg.Go(func() {
			for d, ok := next(); ok; d, ok = next() {
				attempt, stop := context.WithTimeout(ctx, 4*time.Second)
				result := g.probe(attempt, d)
				stop()
				g.mu.Lock()
				if current, found := g.find(d.ID); found && current == d && ctx.Err() == nil {
					g.samples[d] = &result
				}
				g.mu.Unlock()
			}
		})
	}
	go func() {
		wg.Wait()
		stopped := ctx.Err() != nil
		cancel()
		g.mu.Lock()
		g.cancelProbes = nil
		rerun := g.pendingMeasure && !stopped
		g.pendingMeasure = false
		g.mu.Unlock()
		if rerun {
			g.measure()
		}
	}()
}
