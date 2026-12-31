package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

// One control connection leases the bridge. Each TCP channel and UDP datagram
// carries the lease nonce inside the encrypted tailnet. Neither side accepts
// arbitrary destination addresses or ports (in particular, no Sunshine admin UI).
const (
	desktopPort      = "17812"
	desktopProbe     = 255
	desktopHello     = "AINET-GS1"
	desktopNonceSize = 16
	desktopHeader    = 1 + desktopNonceSize
)

type desktopPorts struct {
	tcp [3]int
	udp [5]int
}

var gameStream = desktopPorts{tcp: [3]int{47984, 47989, 48010}, udp: [5]int{47998, 47999, 48000, 48002, 48010}}

type desktopHost struct {
	clientPorts             desktopPorts
	display                 func(context.Context) displaySize
	mu                      sync.Mutex
	listener                net.Listener
	active                  *desktopSession
	permitted               string // manager's temporary, single-device inbound permission
	outgoing                *desktopSession
	target, mode, lastError string
	recent                  recentRate
}

func (h *desktopHost) busy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.active != nil || h.outgoing != nil
}

func (h *desktopHost) withdraw(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.permitted == id {
		h.permitted = ""
	}
	if s := h.active; s != nil && s.peer.ID == id {
		s.cancel()
	}
	if s := h.outgoing; s != nil && s.peer.ID == id {
		s.cancel()
	}
}

func (l *link) clientAddress() string {
	// Leave the IPv4 loopback ports to local Sunshine on dual-role nodes.
	if l.Desktop {
		return "::1"
	}
	return "127.0.0.1"
}

type desktopSession struct {
	native     displaySize
	trackVideo bool
	path       *desktopPackets
	health     atomic.Pointer[streamHealth]
	ctx        context.Context
	cancel     context.CancelFunc
	peer       Device
	nonce      [desktopNonceSize]byte
	limit      chan struct{}
}

func newDesktopSession(parent context.Context, peer Device) *desktopSession {
	ctx, cancel := context.WithCancel(parent)
	return &desktopSession{ctx: ctx, cancel: cancel, peer: peer, limit: make(chan struct{}, 24)}
}

func loopback(port int) string { return fmt.Sprintf("127.0.0.1:%d", port) }

func (l *link) serveDesktop(ln net.Listener, ports desktopPorts) {
	limit := make(chan struct{}, 32)
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		select {
		case limit <- struct{}{}:
			go func() {
				defer func() { <-limit }()
				defer conn.Close()
				l.acceptDesktop(conn, ports)
			}()
		default:
			conn.Close()
		}
	}
}

func (l *link) acceptDesktop(conn net.Conn, ports desktopPorts) {
	conn.SetDeadline(time.Now().Add(8 * time.Second))
	ctx, cancel := context.WithTimeout(l.ctx, 5*time.Second)
	defer cancel()
	peer, err := l.mesh.identify(ctx, conn.RemoteAddr().String())
	if err != nil || !l.allowed(ctx, peer) {
		return
	}
	var hdr [desktopHeader]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return
	}
	host := &l.desktop
	if hdr[0] != 0 {
		idx := int(hdr[0]) - 1
		host.mu.Lock()
		s := host.active
		host.mu.Unlock()
		if idx >= len(ports.tcp) || s == nil || peer.ID != s.peer.ID || peer.IP != s.peer.IP || !bytes.Equal(hdr[1:], s.nonce[:]) {
			return
		}
		local, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(s.ctx, "tcp4", loopback(ports.tcp[idx]))
		if err != nil {
			return
		}
		defer local.Close()
		conn.SetDeadline(time.Time{})
		pipeDesktop(s.ctx, conn, local)
		return
	}
	if string(hdr[1:1+len(desktopHello)]) != desktopHello {
		return
	}
	release, err := l.gate.enter()
	if err != nil {
		conn.Write([]byte{3})
		return
	}
	defer release()
	s := newDesktopSession(l.ctx, peer)
	defer s.cancel()
	rand.Read(s.nonce[:])
	host.mu.Lock()
	if l.Role == "manager" && (!l.Desktop || host.permitted != peer.ID) {
		host.mu.Unlock()
		conn.Write([]byte{4})
		return
	}
	if host.active != nil || host.outgoing != nil {
		host.mu.Unlock()
		conn.Write([]byte{1})
		return
	}
	host.active = s
	host.mu.Unlock()
	defer func() {
		s.cancel()
		host.mu.Lock()
		host.active = nil
		host.mu.Unlock()
	}()
	probe, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(s.ctx, "tcp4", loopback(ports.tcp[1]))
	if err != nil {
		conn.Write([]byte{2})
		return
	}
	probe.Close()
	if hdr[1+len(desktopHello)] == desktopRequestDisplay {
		if err := writeDisplay(conn, host.display(ctx)); err != nil {
			return
		}
	}
	s.trackVideo = hdr[2+len(desktopHello)] == desktopRequestSeq
	udp, err := l.desktopPackets(s, ports, false)
	if err != nil {
		conn.Write([]byte{3})
		return
	}
	defer udp.close()
	status := byte(0)
	if s.trackVideo {
		status = desktopSeqOK
	}
	if _, err := conn.Write(append([]byte{status}, s.nonce[:]...)); err != nil {
		return
	}
	s.watch(l, conn, false)
}

// Both ends revalidate authorization even on a completely idle desktop.
// Loss of the control stream tears down all data sockets.
func (s *desktopSession) watch(l *link, conn net.Conn, initiator bool) {
	defer s.cancel()
	stop := context.AfterFunc(s.ctx, func() { conn.Close() })
	defer stop()
	var beat [1]byte
	for {
		if !l.allowed(s.ctx, s.peer) {
			return
		}
		conn.SetDeadline(time.Now().Add(8 * time.Second))
		if initiator {
			if _, err := conn.Write(beat[:]); err != nil {
				return
			}
		}
		if _, err := io.ReadFull(conn, beat[:]); err != nil || beat[0] != 0 {
			return
		}
		if !initiator {
			if _, err := conn.Write(beat[:]); err != nil {
				return
			}
		} else {
			select {
			case <-s.ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
}

func pipeDesktop(ctx context.Context, a, b net.Conn) {
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) { io.Copy(dst, src); done <- struct{}{} }
	go pipe(a, b)
	go pipe(b, a)
	select {
	case <-ctx.Done():
	case <-done:
	}
}

func (l *link) openDesktop(s *desktopSession) (func(), error) {
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	if !l.allowed(ctx, s.peer) {
		return nil, errors.New("远程桌面授权已失效")
	}
	conn, err := l.mesh.dial(ctx, s.peer, desktopPort)
	if err != nil {
		// The desktop listener is intentionally absent when disabled. Use
		// the paired control channel only for diagnosis, including on dial timeout.
		probe, stop := context.WithTimeout(s.ctx, 2*time.Second)
		defer stop()
		status, _ := l.peerCall(probe, s.peer, "/desktop-status", peerMessage{})
		switch status {
		case "disabled":
			return nil, errors.New("对端已关闭远程桌面，请在对端 AI Net 的「切换模式」中重新选择当前角色并允许控制本机桌面")
		case "enabled":
			return nil, errors.New("对端已启用桌面，但组网 TCP 17812 不通，请检查网络策略")
		}
		return nil, errors.New("无法连接对端桌面，请检查对端 AI Net 版本、桌面开关和组网 TCP 17812")
	}
	success := false
	var listeners []net.Listener
	var udp *desktopPackets
	closeBridge := func() {
		s.cancel()
		for _, ln := range listeners {
			ln.Close()
		}
		if udp != nil {
			udp.close()
		}
		conn.Close()
	}
	defer func() {
		if !success {
			closeBridge()
		}
	}()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	var hdr [desktopHeader]byte
	copy(hdr[1:], desktopHello)
	if s.trackVideo {
		hdr[2+len(desktopHello)] = desktopRequestSeq
	}
	native := s.native.valid()
	if native {
		hdr[1+len(desktopHello)] = desktopRequestDisplay
	}
	if _, err := conn.Write(hdr[:]); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(conn, hdr[:1]); err != nil {
		return nil, errors.New("对端拒绝连接，请检查授权和版本")
	}
	if native && hdr[0] == desktopDisplayReply {
		if err := checkDisplay(conn, s.native); err != nil {
			return nil, err
		}
		if _, err := io.ReadFull(conn, hdr[:1]); err != nil {
			return nil, err
		}
	} else if native && (hdr[0] == 0 || hdr[0] == desktopSeqOK) {
		return nil, errors.New("对端不支持原生 1:1，请升级对端 AI Net 或选择固定分辨率")
	}
	switch hdr[0] {
	case 1:
		return nil, errors.New("设备已有远程桌面会话")
	case 2:
		return nil, errors.New("对端未检测到 Sunshine，请启动服务并使用默认端口")
	case 4:
		return nil, errors.New("请先在管理端允许这台设备连接本机桌面")
	case 0:
		s.trackVideo = false // older host
	case desktopSeqOK:
		if !s.trackVideo {
			return nil, errors.New("对端桌面协议不匹配")
		}
	default:
		return nil, errors.New("对端无法建立桌面通道，请检查组网或更新状态")
	}
	if _, err := io.ReadFull(conn, s.nonce[:]); err != nil {
		return nil, err
	}
	for _, port := range l.desktop.clientPorts.tcp {
		ln, err := net.Listen("tcp", net.JoinHostPort(l.clientAddress(), fmt.Sprint(port)))
		if err != nil {
			return nil, fmt.Errorf("本机 TCP %d 已占用，请检查 Sunshine 是否在本机运行", port)
		}
		listeners = append(listeners, ln)
	}
	udp, err = l.desktopPackets(s, l.desktop.clientPorts, true)
	if err != nil {
		return nil, err
	}
	if err := udp.checkPath(ctx); err != nil {
		return nil, err
	}
	for i, ln := range listeners {
		go l.forwardDesktop(s, ln, byte(i+1))
	}
	s.path = udp
	go s.watch(l, conn, true)
	success = true
	return closeBridge, nil
}

func (l *link) forwardDesktop(s *desktopSession, ln net.Listener, channel byte) {
	for {
		local, err := ln.Accept()
		if err != nil {
			s.cancel()
			return
		}
		select {
		case s.limit <- struct{}{}:
		default:
			local.Close()
			continue
		}
		go func() {
			defer func() { <-s.limit }()
			defer local.Close()
			ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
			defer cancel()
			remote, err := l.mesh.dial(ctx, s.peer, desktopPort)
			if err != nil {
				return
			}
			defer remote.Close()
			remote.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err := remote.Write(append([]byte{channel}, s.nonce[:]...)); err != nil {
				return
			}
			remote.SetWriteDeadline(time.Time{})
			pipeDesktop(s.ctx, local, remote)
		}()
	}
}

// Multiplex GameStream datagrams without putting video behind TCP retransmits.
// The initiator learns Moonlight's ephemeral source port per channel. On the
// host each channel has its own connected socket to Sunshine.
type desktopPackets struct {
	s         *desktopSession
	mesh      net.PacketConn
	remote    *net.UDPAddr
	local     [len(gameStream.udp)]*net.UDPConn
	client    [len(gameStream.udp)]atomic.Pointer[net.UDPAddr]
	initiator bool
	ready     chan struct{}
	echo      chan uint32
	probeID   uint32
	sequenced atomic.Bool

	videoPackets atomic.Uint64
	videoBytes   atomic.Uint64
	lost         atomic.Uint64
}

func (p *desktopPackets) close() {
	p.mesh.Close()
	for _, c := range p.local {
		if c != nil {
			c.Close()
		}
	}
}

func (l *link) desktopPackets(s *desktopSession, ports desktopPorts, initiator bool) (*desktopPackets, error) {
	t, ok := l.mesh.(*tailnet)
	if !ok {
		return nil, errors.New("远程桌面需要内置组网")
	}
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	info, peers, err := t.info(ctx)
	if err != nil {
		return nil, err
	}
	ip, err := netip.ParseAddrPort(net.JoinHostPort(s.peer.IP, desktopPort))
	if err != nil || !onlinePeer(info, peers, s.peer) {
		return nil, errors.New("组网设备已变更")
	}
	pc, err := t.server.ListenPacket("udp", net.JoinHostPort(info.IP, desktopPort))
	if err != nil {
		return nil, fmt.Errorf("组网 UDP 17812 不可用：%w", err)
	}
	remote := net.UDPAddrFromAddrPort(ip)
	p := &desktopPackets{s: s, mesh: pc, initiator: initiator, remote: remote, ready: make(chan struct{}, 1), echo: make(chan uint32, 8)}
	for i, port := range ports.udp {
		addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
		if p.initiator {
			addr.IP = net.ParseIP(l.clientAddress())
			p.local[i], err = net.ListenUDP("udp", addr)
		} else {
			p.local[i], err = net.DialUDP("udp4", nil, addr)
		}
		if err != nil {
			p.close()
			return nil, fmt.Errorf("本机 UDP %d 不可用：%w", port, err)
		}
	}
	for i := range p.local {
		// Leave room for bursts of packets from the encoder on key frames.
		_ = p.local[i].SetReadBuffer(2 << 20)
		go p.toMesh(i)
	}
	go p.fromMesh()
	return p, nil
}

// A successful TCP pairing alone does not mean the video path is usable.
func (p *desktopPackets) checkPath(ctx context.Context) error {
	probe := append([]byte{desktopProbe}, p.s.nonce[:]...)
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		if _, err := p.mesh.WriteTo(probe, p.remote); err != nil {
			return err
		}
		select {
		case <-p.ready:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errors.New("串流通道未响应，请检查组网 UDP 17812 是否放行")
		case <-tick.C:
		}
	}
}

func (p *desktopPackets) toMesh(i int) {
	defer p.s.cancel()
	var packet [65536]byte
	packet[0] = byte(i)
	copy(packet[1:], p.s.nonce[:])
	offset := desktopHeader
	var seq uint32
	if !p.initiator && i == 0 && p.s.trackVideo {
		packet[0] = desktopVideoSeq
		offset += 4
	}
	for p.s.ctx.Err() == nil {
		n, addr, err := p.local[i].ReadFromUDP(packet[offset:])
		if err != nil {
			return
		}
		if p.initiator {
			if !addr.IP.IsLoopback() {
				continue
			}
			p.client[i].Store(addr)
		}
		if offset > desktopHeader {
			seq++
			binary.BigEndian.PutUint32(packet[desktopHeader:], seq)
		}
		if _, err := p.mesh.WriteTo(packet[:offset+n], p.remote); err != nil {
			return
		}
	}
}

func (p *desktopPackets) fromMesh() {
	window := videoWindow{seen: ^uint64(0)}
	defer p.s.cancel()
	var packet [65536]byte
	for p.s.ctx.Err() == nil {
		n, src, err := p.mesh.ReadFrom(packet[:])
		if err != nil {
			return
		}
		addr, ok := src.(*net.UDPAddr)
		if !ok || addr.Port != p.remote.Port || !addr.IP.Equal(p.remote.IP) || n < desktopHeader || !bytes.Equal(packet[1:desktopHeader], p.s.nonce[:]) {
			continue
		}
		if packet[0] == desktopProbe && (n == desktopHeader || (p.s.trackVideo && n == desktopHeader+4)) {
			if p.initiator && n == desktopHeader+4 {
				select {
				case p.echo <- binary.BigEndian.Uint32(packet[desktopHeader:]):
				default:
				}
			} else if p.initiator {
				select {
				case p.ready <- struct{}{}:
				default:
				}
			} else {
				p.mesh.WriteTo(packet[:n], p.remote)
			}
			continue
		}
		i := int(packet[0])
		offset := desktopHeader
		if i == desktopVideoSeq && p.initiator && p.s.trackVideo && n > desktopHeader+4 {
			i = 0
			offset += 4
			p.sequenced.Store(true)
			if lost := window.observe(binary.BigEndian.Uint32(packet[desktopHeader:])); lost > 0 {
				p.lost.Add(lost)
			}
		}
		if i >= len(p.local) || n == desktopHeader {
			continue
		}
		if p.initiator {
			if i == 0 {
				p.videoPackets.Add(1)
				p.videoBytes.Add(uint64(n - offset))
			}
			if client := p.client[i].Load(); client != nil {
				p.local[i].WriteToUDP(packet[offset:n], client)
			}
		} else {
			p.local[i].Write(packet[desktopHeader:n])
		}
	}
}
