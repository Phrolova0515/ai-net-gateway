package main

import (
	"context"
	"encoding/binary"
	"math/bits"
	"time"
)

// Only video gets a sequence number. The reserved GS1 byte is ignored by old
// hosts, which keep sending channel 0. Never wrap, inspect or replay input.
const (
	desktopSeqOK      = 6
	desktopVideoSeq   = 254
	desktopRequestSeq = 1
)

type videoWindow struct {
	high uint32
	seen uint64
}

// Keep the latest 64 datagrams open for reordering. Count gaps as they
// leave the window, without ever holding up delivery or touching the payload.
func (w *videoWindow) observe(seq uint32) uint64 {
	d := int32(seq - w.high)
	if d <= 0 {
		if d > -64 {
			w.seen |= 1 << uint(-d)
		}
		return 0
	}
	w.high = seq
	n := min(d, 64)
	lost := int64(d) - int64(bits.OnesCount64(w.seen>>(64-n)))
	w.seen = w.seen<<uint(d) | 1
	return uint64(lost)
}

type streamHealth struct {
	Rate      int     `json:"rate"`
	RTT       int     `json:"rtt"` // ms, -1 means no echo
	VideoMbps float64 `json:"videoMbps"`
	Sequenced bool    `json:"sequenced"`
	Lost      uint64  `json:"lost"`
	Unstable  bool    `json:"unstable"`
	Next      int     `json:"next"`
}

type recentRate struct {
	id, ip string
	cap    int
	until  time.Time
}

// Echoes have unique IDs so a delayed packet cannot make the next RTT look
// good. Only probe after the host has acknowledged support for tagged packets.
func (p *desktopPackets) measureRTT(ctx context.Context, budget time.Duration) int {
	var packet [desktopHeader + 4]byte
	packet[0] = desktopProbe
	copy(packet[1:], p.s.nonce[:])
	p.probeID++
	binary.BigEndian.PutUint32(packet[desktopHeader:], p.probeID)
	start := time.Now()
	if _, err := p.mesh.WriteTo(packet[:], p.remote); err != nil {
		return -1
	}
	timer := time.NewTimer(budget)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return -1
		case <-p.s.ctx.Done():
			return -1
		case <-timer.C:
			return -1
		case id := <-p.echo:
			if id == p.probeID {
				return int(time.Since(start).Round(time.Millisecond).Milliseconds())
			}
		}
	}
}

// Moonlight Qt accepts bitrate at launch only. A small RTT sample is a
// conservative policy hint, not a bandwidth test. Never restart during input.
func (o streamOptions) initialRate(height int, rtt []int, previous int) int {
	if !o.Adaptive {
		return o.Bitrate
	}
	rate := min(o.Bitrate, 90)
	if height <= 1080 {
		rate = min(rate, 60)
	}
	if previous > 0 {
		rate = min(rate, previous)
	}
	lo, hi := 1000, 0
	missing := 0
	for _, v := range rtt {
		if v < 0 {
			missing++
			continue
		}
		lo, hi = min(lo, v), max(hi, v)
	}
	switch {
	case o.Relay || missing >= 2 || hi >= 100:
		return min(rate, 20)
	case missing > 0 || hi >= 55 || hi-lo >= 30:
		return min(rate, 35)
	case hi >= 30 || hi-lo >= 15:
		return min(rate, 50)
	default:
		return rate
	}
}

func (p *desktopPackets) beginMonitoring(ctx context.Context, o streamOptions, previous int) int {
	height := o.Height
	if o.Native {
		height = p.s.native.height
	}
	var samples []int
	if o.Adaptive && p.s.trackVideo {
		for range 5 {
			samples = append(samples, p.measureRTT(ctx, 150*time.Millisecond))
		}
	}
	rate := o.initialRate(height, samples, previous)
	initial := streamHealth{Rate: rate, RTT: -1, Next: rate}
	if len(samples) > 0 {
		initial.RTT = samples[len(samples)-1]
	}
	p.s.health.Store(&initial)
	go p.monitor(initial)
	return rate
}

func (p *desktopPackets) monitor(h streamHealth) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	last := time.Now()
	var n, bytes uint64
	bad := 0
	for {
		select {
		case <-p.s.ctx.Done():
			return
		case <-tick.C:
		}
		rtt := -1
		if p.s.trackVideo {
			rtt = p.measureRTT(p.s.ctx, 400*time.Millisecond)
		}
		now := time.Now()
		total, b, lost := p.videoPackets.Load(), p.videoBytes.Load(), p.lost.Load()
		h.VideoMbps = float64(b-bytes) * 8 / 1e6 / now.Sub(last).Seconds()
		h.Sequenced = p.sequenced.Load()
		h.Unstable = (p.s.trackVideo && rtt < 0) || rtt >= 80 || (h.RTT >= 0 && rtt-h.RTT >= 40) ||
			(lost > h.Lost && (lost-h.Lost)*200 >= total-n)
		if h.Unstable {
			bad++
			if bad >= 2 || lost-h.Lost >= 10 {
				h.Next = max(10, h.Rate*2/3)
			}
		} else {
			bad = 0
		}
		h.RTT, h.Lost = rtt, lost
		last, n, bytes = now, total, b
		snapshot := h
		p.s.health.Store(&snapshot)
	}
}
