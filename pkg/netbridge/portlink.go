package netbridge

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/brennoo/rtl51/pkg/rtl837x"
)

const (
	MinFrameBytes = 14
	MaxFrameBytes = 1522
)

// PortSpec describes a -port CLI binding (<front>=<bind host:port>[,peer=<host:port>][,speed=<rate>]).
type PortSpec struct {
	FrontPort int
	BindAddr  string
	PeerAddr  string
	Speed     rtl837x.PortSpeed
}

// ParsePortSpec parses "<front>=<bind [host]:port>[,peer=<[host]:port>][,speed=<rate>]". An empty bind host defaults to
// 127.0.0.1 and an empty peer host to the bind host (loopback if the bind host is unspecified).
func ParsePortSpec(spec string) (PortSpec, error) {
	frontStr, rest, ok := strings.Cut(spec, "=")
	if !ok || frontStr == "" || rest == "" {
		return PortSpec{}, fmt.Errorf("invalid port spec %q (want <front>=<host:port>[,peer=<host:port>][,speed=<rate>])", spec)
	}
	front, err := strconv.Atoi(strings.TrimSpace(frontStr))
	if err != nil || front < 1 {
		return PortSpec{}, fmt.Errorf("invalid front port %q in %q", frontStr, spec)
	}

	parts := strings.Split(rest, ",")
	bindAddr, err := normalizeHostPort(parts[0], "127.0.0.1", true)
	if err != nil {
		return PortSpec{}, fmt.Errorf("invalid bind address %q: %w", parts[0], err)
	}
	peerHost, _, _ := net.SplitHostPort(bindAddr)
	if ip := net.ParseIP(peerHost); ip != nil && ip.IsUnspecified() {
		peerHost = "127.0.0.1"
		if ip.To4() == nil {
			peerHost = "::1"
		}
	}

	var peerAddr string
	var speed rtl837x.PortSpeed
	var hasSpeed bool
	for _, opt := range parts[1:] {
		k, v, ok := strings.Cut(strings.TrimSpace(opt), "=")
		if !ok || v == "" {
			return PortSpec{}, fmt.Errorf("invalid option %q in %q (expected peer=<host:port> or speed=<rate>)", opt, spec)
		}
		switch k {
		case "peer":
			if peerAddr != "" {
				return PortSpec{}, fmt.Errorf("duplicate peer option in %q", spec)
			}
			peerAddr, err = normalizeHostPort(v, peerHost, false)
			if err != nil {
				return PortSpec{}, fmt.Errorf("invalid peer address %q: %w", v, err)
			}
		case "speed":
			if hasSpeed {
				return PortSpec{}, fmt.Errorf("duplicate speed option in %q", spec)
			}
			speed, err = rtl837x.ParsePortSpeed(v)
			if err != nil {
				return PortSpec{}, fmt.Errorf("invalid speed in %q: %w", spec, err)
			}
			hasSpeed = true
		default:
			return PortSpec{}, fmt.Errorf("invalid option %q in %q (expected peer=<host:port> or speed=<rate>)", opt, spec)
		}
	}
	return PortSpec{FrontPort: front, BindAddr: bindAddr, PeerAddr: peerAddr, Speed: speed}, nil
}

func normalizeHostPort(addr, defaultHost string, allowZero bool) (string, error) {
	addr = strings.TrimSpace(addr)
	if !strings.Contains(addr, ":") {
		addr = ":" + addr
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	port, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || (port == 0 && !allowZero) {
		return "", fmt.Errorf("invalid port %q", portStr)
	}
	if host == "" {
		host = defaultHost
	}
	return net.JoinHostPort(host, strconv.FormatUint(port, 10)), nil
}

// PortLink bridges a switch chip port to a datagram transport (GNS3/QEMU NIO_UDP: one datagram = one Ethernet frame).
// When fixedPeer is nil, the peer address is learned from the last valid incoming datagram.
// Caveat: without a fixed peer, any sender that can reach the bound socket can redirect egress traffic to itself.
type PortLink struct {
	soc       *rtl837x.SoC
	chipPort  uint8
	attach    *rtl837x.Attachment
	conn      net.PacketConn
	fixedPeer bool
	peerMu    sync.RWMutex
	peer      net.Addr
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	once      sync.Once

	DroppedRX atomic.Uint64 // datagrams outside MinFrameBytes..MaxFrameBytes
}

// StartUDPLink binds a UDP socket at bindAddr (and optional fixed peerAddr) and attaches it to chipPort on soc.
func StartUDPLink(ctx context.Context, soc *rtl837x.SoC, chipPort uint8, bindAddr, peerAddr string) (*PortLink, error) {
	laddr, err := net.ResolveUDPAddr("udp", bindAddr)
	if err != nil {
		return nil, err
	}
	var raddr net.Addr
	if peerAddr != "" {
		uaddr, err := net.ResolveUDPAddr("udp", peerAddr)
		if err != nil {
			return nil, err
		}
		raddr = uaddr
	}
	conn, err := net.ListenUDP("udp", laddr)
	if err != nil {
		return nil, err
	}
	return StartPacketLink(ctx, soc, chipPort, conn, raddr), nil
}

// StartPacketLink attaches a PacketConn (e.g. *net.UDPConn) to chipPort on soc.
func StartPacketLink(ctx context.Context, soc *rtl837x.SoC, chipPort uint8, conn net.PacketConn, fixedPeer net.Addr) *PortLink {
	ctx, cancel := context.WithCancel(ctx)
	l := &PortLink{
		soc:       soc,
		chipPort:  chipPort,
		attach:    soc.Attach(chipPort),
		conn:      conn,
		fixedPeer: fixedPeer != nil,
		peer:      fixedPeer,
		cancel:    cancel,
	}
	context.AfterFunc(ctx, func() { _ = conn.Close() })
	l.wg.Go(func() {
		l.rxLoop(ctx)
	})
	l.wg.Go(func() {
		l.txLoop(ctx)
	})
	return l
}

// Addr returns the local bound address of the underlying PacketConn.
func (l *PortLink) Addr() net.Addr { return l.conn.LocalAddr() }

// Peer returns the current fixed or dynamically learned peer address.
func (l *PortLink) Peer() net.Addr {
	l.peerMu.RLock()
	defer l.peerMu.RUnlock()
	return l.peer
}

// Close shuts down the link and detaches its port from the switch.
func (l *PortLink) Close() {
	l.once.Do(func() {
		l.cancel()
		_ = l.conn.Close() // synchronously, so the port can be rebound as soon as Close returns
		l.wg.Wait()
		l.soc.Detach(l.chipPort)
	})
}

func (l *PortLink) rxLoop(ctx context.Context) {
	buf := make([]byte, 2048)
	for {
		n, addr, err := l.conn.ReadFrom(buf)
		if n > 0 {
			if n < MinFrameBytes || n > MaxFrameBytes {
				l.DroppedRX.Add(1)
			} else {
				if !l.fixedPeer && addr != nil {
					l.peerMu.Lock()
					l.peer = addr
					l.peerMu.Unlock()
				}
				l.soc.IngressFrame(l.chipPort, buf[:n])
			}
		}
		if err != nil {
			// Transient errors (e.g. an ICMP port-unreachable surfacing as WSAECONNRESET) keep the link up.
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}
}

func (l *PortLink) txLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case frame := <-l.attach.RX:
			l.peerMu.RLock()
			peer := l.peer
			l.peerMu.RUnlock()
			if peer != nil {
				_, _ = l.conn.WriteTo(frame, peer)
			}
		}
	}
}

// ConnectPorts wires chip portA on socA to chip portB on socB in-process (or loops a port to itself when
// socA == socB and portA == portB) and returns a function that detaches the cable.
func ConnectPorts(ctx context.Context, socA *rtl837x.SoC, portA uint8, socB *rtl837x.SoC, portB uint8) func() {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	pump := func(rx <-chan []byte, dst *rtl837x.SoC, port uint8) {
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case f := <-rx:
					dst.IngressFrame(port, f)
				}
			}
		})
	}
	loop := socA == socB && portA == portB
	attA := socA.Attach(portA)
	if loop {
		pump(attA.RX, socA, portA)
	} else {
		attB := socB.Attach(portB)
		pump(attA.RX, socB, portB)
		pump(attB.RX, socA, portA)
	}
	return sync.OnceFunc(func() {
		cancel()
		wg.Wait()
		socA.Detach(portA)
		if !loop {
			socB.Detach(portB)
		}
	})
}
