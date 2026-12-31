package main

import (
	"bytes"
	"fmt"
	"net"
	"slices"
	"testing"
	"time"
)

func TestVideoSequence(t *testing.T) {
	for _, tc := range []struct {
		name string
		high uint32
		seq  []uint32
		want uint64
	}{
		{"reordered and duplicated", 0, []uint32{2, 2, 1, 4, 3}, 0},
		{"gaps", 0, []uint32{4, 6, 7}, 4},
		{"burst", 0, []uint32{1, 102}, 100},
		{"wrap", ^uint32(0) - 1, []uint32{0, ^uint32(0), 1}, 0},
		{"initial loss", 0, []uint32{2}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := videoWindow{high: tc.high, seen: ^uint64(0)}
			var missing uint64
			for _, v := range tc.seq {
				missing += w.observe(v)
			}
			for range 64 {
				missing += w.observe(w.high + 1)
			}
			if missing != tc.want {
				t.Fatalf("missing %d want %d", missing, tc.want)
			}
		})
	}
}

func TestAdaptiveRateAndInputFlags(t *testing.T) {
	o := streamOptions{Height: 1080, Bitrate: 500, Codec: "auto", Adaptive: true, LowLatency: true, SystemKeys: "fullscreen"}
	for _, tc := range []struct {
		rtt                   []int
		height, history, want int
	}{
		{[]int{1, 2, 3}, 1080, 0, 60}, {[]int{1, 2, 3}, 1440, 0, 90},
		{[]int{2, 22, 1}, 1080, 0, 50}, {[]int{2, -1, 1}, 1080, 0, 35},
		{[]int{-1, -1, 3}, 1080, 0, 20}, {[]int{1, 2, 3}, 1080, 25, 25},
	} {
		if got := o.initialRate(tc.height, tc.rtt, tc.history); got != tc.want {
			t.Fatal(tc, got)
		}
	}
	o.Relay = true
	if o.initialRate(1080, nil, 0) != 20 {
		t.Fatal("relay")
	}
	o.Bitrate = 10
	if o.initialRate(1080, nil, 0) != 10 {
		t.Fatal("user cap exceeded")
	}
	o.Adaptive = false
	o.Bitrate = 500
	if o.initialRate(1080, []int{-1}, 20) != 500 {
		t.Fatal("changed manual rate")
	}
	for _, k := range []string{"fullscreen", "never", "inherit"} {
		o.SystemKeys = k
		args, err := o.args("desktop-start", displaySize{})
		if err != nil {
			t.Fatal(err)
		}
		for _, flag := range []string{"--absolute-mouse", "--no-vsync", "--no-frame-pacing", "--yuv444"} {
			if !slices.Contains(args, flag) {
				t.Fatal(args)
			}
		}
		i := slices.Index(args, "--capture-system-keys")
		if k == "inherit" && i >= 0 || k != "inherit" && (i < 0 || args[i+1] != k) {
			t.Fatal(args)
		}
	}
	o.SystemKeys = "--help"
	if _, err := o.args("desktop-start", displaySize{}); err == nil {
		t.Fatal("invalid system key option")
	}
}

// Artificial input records are opaque payloads, not real keyboard events.
// Exercise each channel with live tsnet nodes and tagged video in flight.
// Neither a probe nor the video prefix may reach a local control socket.
func TestDesktopInputIsolation(t *testing.T) {
	ctx, l, _, peer := desktopFixture(t, false)
	s := newDesktopSession(ctx, peer)
	defer s.cancel()
	s.trackVideo = true
	s.native = displaySize{1920, 1080}
	closeBridge, err := l.openDesktop(s)
	if err != nil {
		t.Fatal(err)
	}
	defer closeBridge()
	if !s.trackVideo {
		t.Fatal("missing sequence negotiation")
	}
	if rate := s.path.beginMonitoring(ctx, streamOptions{Adaptive: true, Native: true, Bitrate: 500}, 20); rate != 20 {
		t.Fatal(rate)
	}
	var sockets []*net.UDPConn
	for _, port := range l.desktop.clientPorts.udp {
		c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		sockets = append(sockets, c)
	}
	roundtrip := func(c *net.UDPConn, b []byte) error {
		c.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.Write(b); err != nil {
			return err
		}
		var buf [2048]byte
		n, err := c.Read(buf[:])
		if err != nil {
			return err
		}
		if !bytes.Equal(b, buf[:n]) {
			return fmt.Errorf("changed payload %x => %x", b, buf[:n])
		}
		return nil
	}
	done := make(chan error, 1)
	go func() {
		b := bytes.Repeat([]byte{0xff}, 1168)
		for i := range 80 {
			b[0] = byte(i)
			if err := roundtrip(sockets[0], b); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for _, ev := range []string{"ctrl-down", "shift-down", "left-down@0,0", "drag@1919,1079", "left-up", "shift-up", "ctrl-up", "wheel", "side-button"} {
		for i, c := range sockets[1:] {
			if err := roundtrip(c, append([]byte{byte(i), 0, 254, 255}, ev...)); err != nil {
				t.Fatal(i, ev, err)
			}
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !s.path.sequenced.Load() || s.path.videoPackets.Load() != 80 || s.path.lost.Load() != 0 {
		t.Fatal("control or probe leaked into video count")
	}
	until := time.Now().Add(4 * time.Second)
	for {
		h := s.health.Load()
		if h.Sequenced && h.RTT >= 0 {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("no metrics: %+v", h)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
