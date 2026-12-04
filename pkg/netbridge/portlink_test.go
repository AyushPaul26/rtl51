package netbridge

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/brennoo/rtl51/internal/testfw"
	"github.com/brennoo/rtl51/pkg/firmware"
	"github.com/brennoo/rtl51/pkg/rtl837x"
)

type memAddr string

func (a memAddr) Network() string { return "udp" }
func (a memAddr) String() string  { return string(a) }

type memPacket struct {
	from net.Addr
	data []byte
}

type memPacketConn struct {
	local  net.Addr
	rx     chan memPacket
	closed chan struct{}
	once   sync.Once
	hub    *memHub
}

type memHub struct {
	mu    sync.RWMutex
	conns map[string]*memPacketConn
}

func newMemHub() *memHub {
	return &memHub{conns: make(map[string]*memPacketConn)}
}

func (h *memHub) listen(addr string) *memPacketConn {
	c := &memPacketConn{
		local:  memAddr(addr),
		rx:     make(chan memPacket, 512),
		closed: make(chan struct{}),
		hub:    h,
	}
	h.mu.Lock()
	h.conns[addr] = c
	h.mu.Unlock()
	return c
}

func (c *memPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	select {
	case <-c.closed:
		return 0, nil, net.ErrClosed
	case pkt := <-c.rx:
		n := copy(p, pkt.data)
		return n, pkt.from, nil
	}
}

func (c *memPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	default:
	}
	c.hub.mu.RLock()
	dst := c.hub.conns[addr.String()]
	c.hub.mu.RUnlock()
	if dst != nil {
		select {
		case dst.rx <- memPacket{from: c.local, data: bytes.Clone(p)}:
		default:
		}
	}
	return len(p), nil
}

func (c *memPacketConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func (c *memPacketConn) LocalAddr() net.Addr                { return c.local }
func (c *memPacketConn) SetDeadline(t time.Time) error      { return nil }
func (c *memPacketConn) SetReadDeadline(t time.Time) error  { return nil }
func (c *memPacketConn) SetWriteDeadline(t time.Time) error { return nil }

func newSyntheticSoC(t *testing.T) *rtl837x.SoC {
	t.Helper()
	raw := make([]byte, 0x80000)
	for i := range raw {
		raw[i] = 0xFF
	}
	raw[0], raw[1] = 0x00, 0x40
	copy(raw[2:], []byte{0x80, 0xFE}) // SJMP $
	s, err := rtl837x.NewSoC(raw, firmware.ImageInfo{Kind: firmware.ImageKindFullUnmanaged}, nil)
	if err != nil {
		t.Fatalf("NewSoC: %v", err)
	}
	a := s.ASIC
	a.VLANTable[1] = 0x0207FFFF
	a.Regs[rtl837x.RegVLANCtrl] = 1 << 2
	a.Regs[rtl837x.RegVLANPortIgrFltr] = 0x3FF
	for p := range uint16(5) {
		a.Regs[rtl837x.RegVLANPortPVID+4*p] = 0x001001
	}
	for p := range uint16(rtl837x.CPUPort) {
		a.Regs[rtl837x.RegPortIsolation+4*p] = 0x3FF
		a.Regs[rtl837x.RegMSTPState] |= 3 << (2 * p)
		a.Regs[rtl837x.RegL2PortLearnLimit+4*p] = 0x1040
	}
	for _, r := range []uint16{rtl837x.RegL2UnknUCFloodMsk, rtl837x.RegL2UnknMCFloodMsk, rtl837x.RegIPv4UnknMCFloodMsk, rtl837x.RegL2BCFloodMsk} {
		a.Regs[r] = 0x1FF
	}
	a.Regs[rtl837x.RegL2PortLimitAct] = 1
	return s
}

func buildFrame(dst, src [6]byte, etype uint16, payloadLen int) []byte {
	b := make([]byte, 14+payloadLen)
	copy(b[0:6], dst[:])
	copy(b[6:12], src[:])
	binary.BigEndian.PutUint16(b[12:14], etype)
	return b
}

func TestParsePortSpec(t *testing.T) {
	cases := []struct {
		in   string
		want PortSpec
	}{
		{"1=127.0.0.1:9001", PortSpec{FrontPort: 1, BindAddr: "127.0.0.1:9001"}},
		{"2=:9002", PortSpec{FrontPort: 2, BindAddr: "127.0.0.1:9002"}},
		{"2=9002,peer=9003", PortSpec{FrontPort: 2, BindAddr: "127.0.0.1:9002", PeerAddr: "127.0.0.1:9003"}},
		{"3=[::1]:9004,peer=[::1]:9005", PortSpec{FrontPort: 3, BindAddr: "[::1]:9004", PeerAddr: "[::1]:9005"}},
		{"3=[::1]:9004,peer=9005", PortSpec{FrontPort: 3, BindAddr: "[::1]:9004", PeerAddr: "[::1]:9005"}},
		{"4=0.0.0.0:9006,peer=9007", PortSpec{FrontPort: 4, BindAddr: "0.0.0.0:9006", PeerAddr: "127.0.0.1:9007"}},
		{"4=[::]:9006,peer=9007", PortSpec{FrontPort: 4, BindAddr: "[::]:9006", PeerAddr: "[::1]:9007"}},
		{"5=:00", PortSpec{FrontPort: 5, BindAddr: "127.0.0.1:0"}},
		{"2=:9002,speed=1G", PortSpec{FrontPort: 2, BindAddr: "127.0.0.1:9002", Speed: rtl837x.Speed1000M}},
		{"2=9002,peer=9003,speed=2.5G", PortSpec{FrontPort: 2, BindAddr: "127.0.0.1:9002", PeerAddr: "127.0.0.1:9003", Speed: rtl837x.Speed2500M}},
		{"6=:9006,speed=10g,peer=9007", PortSpec{FrontPort: 6, BindAddr: "127.0.0.1:9006", PeerAddr: "127.0.0.1:9007", Speed: rtl837x.Speed10G}},
		{"7=:9007,speed=auto", PortSpec{FrontPort: 7, BindAddr: "127.0.0.1:9007", Speed: rtl837x.SpeedAuto}},
	}
	for _, tc := range cases {
		got, err := ParsePortSpec(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("ParsePortSpec(%q) = %+v, %v, want %+v", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "0=:9000", "1=", "1=:abc", "1=:9000,foo=bar", "1=:9000,peer=9001,peer=9002", "1=:9000,peer=0", "1=:9000,peer=10.0.0.1:0", "1=:9000,speed=40G", "1=:9000,speed=", "1=:9000,speed=1G,speed=10G"} {
		if _, err := ParsePortSpec(bad); err == nil {
			t.Fatalf("ParsePortSpec(%q) succeeded", bad)
		}
	}
}

func TestPortLinkFramingAndPeerLearning(t *testing.T) {
	hub := newMemHub()
	swConn := hub.listen("127.0.0.1:10001")
	scapyA := hub.listen("127.0.0.1:20001")
	scapyB := hub.listen("127.0.0.1:20002")
	defer scapyA.Close()
	defer scapyB.Close()

	soc := newSyntheticSoC(t)
	link := StartPacketLink(t.Context(), soc, 1, swConn, nil)
	defer link.Close()

	// Undersize (<14B) and oversize (>1522B) datagrams are dropped and do not learn a peer.
	_, _ = scapyA.WriteTo(make([]byte, 13), swConn.LocalAddr())
	_, _ = scapyA.WriteTo(make([]byte, 1523), swConn.LocalAddr())
	for link.DroppedRX.Load() < 2 {
		time.Sleep(time.Millisecond)
	}
	if link.Peer() != nil {
		t.Fatalf("learned peer from invalid datagram: %v", link.Peer())
	}

	// Valid frame from scapyA learns scapyA as peer and ingresses on port 1.
	mac1 := [6]byte{0x02, 0, 0, 0, 0, 1}
	mac2 := [6]byte{0x02, 0, 0, 0, 0, 2}
	bcast := [6]byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}
	_, _ = scapyA.WriteTo(buildFrame(bcast, mac1, 0x0806, 46), swConn.LocalAddr())
	for link.Peer() == nil {
		time.Sleep(time.Millisecond)
	}
	if link.Peer().String() != scapyA.LocalAddr().String() {
		t.Fatalf("Peer() = %v, want %v", link.Peer(), scapyA.LocalAddr())
	}
	soc.StepBatch(10)

	// Frame from port 2 to mac1 egresses port 1 back to learned peer scapyA.
	soc.IngressFrame(2, buildFrame(mac1, mac2, 0x0800, 46))
	soc.StepBatch(10)
	buf := make([]byte, 2048)
	n, _, err := scapyA.ReadFrom(buf)
	if err != nil || n < 60 {
		t.Fatalf("scapyA ReadFrom = %d, %v", n, err)
	}

	// Fixed peer ignores sender address changes.
	fixedConn := hub.listen("127.0.0.1:10002")
	fixedLink := StartPacketLink(t.Context(), soc, 3, fixedConn, scapyA.LocalAddr())
	defer fixedLink.Close()
	_, _ = scapyB.WriteTo(buildFrame(bcast, mac2, 0x0806, 46), fixedConn.LocalAddr())
	time.Sleep(5 * time.Millisecond)
	if fixedLink.Peer().String() != scapyA.LocalAddr().String() {
		t.Fatalf("fixed Peer() changed to %v", fixedLink.Peer())
	}
}

func TestTwoSwitchesTunnelARPAndHTTP(t *testing.T) {
	hub := newMemHub()
	socA := newSyntheticSoC(t)
	socB := newSyntheticSoC(t)

	// Join Switch A port 2 <-> Switch B port 2 via a PacketConn tunnel.
	connA := hub.listen("127.0.0.1:30001")
	connB := hub.listen("127.0.0.1:30002")
	linkA := StartPacketLink(t.Context(), socA, 2, connA, connB.LocalAddr())
	defer linkA.Close()
	linkB := StartPacketLink(t.Context(), socB, 2, connB, connA.LocalAddr())
	defer linkB.Close()

	attA := socA.Attach(0) // host A on Switch A port 0
	attB := socB.Attach(0) // host B on Switch B port 0

	macA := [6]byte{0x02, 0, 0, 0, 0xAA, 0x01}
	macB := [6]byte{0x02, 0, 0, 0, 0xBB, 0x02}
	bcast := [6]byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}

	// Host A broadcasts an ARP request; it crosses the tunnel and arrives at Host B.
	socA.IngressFrame(0, buildFrame(bcast, macA, 0x0806, 46))
	socA.StepBatch(10)
	for len(attB.RX) == 0 {
		socB.StepBatch(10)
		time.Sleep(time.Millisecond)
	}
	arpReq := <-attB.RX
	if !bytes.Equal(arpReq[6:12], macA[:]) {
		t.Fatalf("Host B received unexpected frame: %X", arpReq[:14])
	}

	// Host B replies unicast to macA; both switches have learned macA on their respective ports.
	socB.IngressFrame(0, buildFrame(macA, macB, 0x0806, 46))
	socB.StepBatch(10)
	for len(attA.RX) == 0 {
		socA.StepBatch(10)
		time.Sleep(time.Millisecond)
	}
	arpReply := <-attA.RX
	if !bytes.Equal(arpReply[0:6], macA[:]) || !bytes.Equal(arpReply[6:12], macB[:]) {
		t.Fatalf("Host A received unexpected ARP reply: %X", arpReply[:14])
	}

	if testing.Short() || !testfw.Available("../../firmwares/SWTG118AS-v2.0.bin") {
		return
	}

	// Full firmware HTTP check across two switches: gVisor attaches to peer Switch B port 1,
	// while Switch B port 2 is cabled to firmware Switch C port 2.
	raw, info, err := firmware.LoadReadOnly("../../firmwares/SWTG118AS-v2.0.bin")
	if err != nil {
		t.Fatalf("LoadReadOnly: %v", err)
	}
	var serialLog bytes.Buffer
	socC, err := rtl837x.NewSoC(raw, info, &serialLog)
	if err != nil {
		t.Fatalf("NewSoC: %v", err)
	}
	for range 1500 {
		socC.StepBatch(100_000)
		if strings.Contains(serialLog.String(), "Please input uboot password") {
			break
		}
	}

	peerSw := newSyntheticSoC(t)
	peerSw.Info.IP = socC.Info.IP
	disconnect := ConnectPorts(t.Context(), socC, 2, peerSw, 2)
	defer disconnect()

	bridge, err := NewBridgeOnPort(peerSw, 1)
	if err != nil {
		t.Fatalf("NewBridgeOnPort: %v", err)
	}
	defer bridge.Close()

	var stopCPU atomic.Bool
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		for !stopCPU.Load() {
			peerSw.StepBatch(10)
			socC.StepBatch(25_000)
			time.Sleep(50 * time.Microsecond)
		}
	}()
	defer func() {
		stopCPU.Store(true)
		<-doneCh
	}()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return bridge.DialSwitchTCP(ctx, 80)
			},
			DisableKeepAlives: true,
		},
		Timeout: httpClientTimeout,
	}
	resp, err := client.Get("http://10.10.1.34/login.cgi")
	if err != nil {
		t.Fatalf("GET /login.cgi across two switches failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(strings.ToLower(string(body)), "login") {
		t.Fatalf("unexpected /login.cgi response: status=%d, len=%d", resp.StatusCode, len(body))
	}
}

func TestLoopbackStormStaysBounded(t *testing.T) {
	soc := newSyntheticSoC(t)
	// Cables 1<->2 and 3<->4 on one switch: each broadcast multiplies on every pass through the fabric.
	defer ConnectPorts(t.Context(), soc, 1, soc, 2)()
	defer ConnectPorts(t.Context(), soc, 3, soc, 4)()
	looped := []uint8{1, 2, 3, 4}
	drops := func() (n uint64) {
		for _, p := range looped {
			n += soc.IngressDrops(p) + soc.EgressDrops(p)
		}
		return n
	}
	step := func() {
		soc.StepBatch(10)
		for _, p := range looped {
			if q := soc.IngressQueueLen(p); q > rtl837x.MaxPortQueueDepth {
				t.Fatalf("port %d ingress queue = %d, exceeds %d", p, q, rtl837x.MaxPortQueueDepth)
			}
		}
		time.Sleep(100 * time.Microsecond)
	}

	bcast := [6]byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}
	mac := [6]byte{0x02, 0, 0, 0, 0, 0x01}
	for range 4 {
		soc.IngressFrame(0, buildFrame(bcast, mac, 0x0806, 46))
	}
	deadline := time.Now().Add(5 * time.Second)
	for drops() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("loop never saturated a port queue")
		}
		step()
	}
	if soc.IngressDrops(0) != 0 {
		t.Fatalf("injection port 0 dropped %d frames", soc.IngressDrops(0))
	}

	// The storm keeps circulating while staying bounded.
	before := drops()
	for range 200 {
		step()
	}
	if drops() == before {
		t.Fatal("storm died out")
	}

	// Single-port self-loopback also terminates cleanly on disconnect.
	disconnectSelf := ConnectPorts(t.Context(), soc, 5, soc, 5)
	soc.IngressFrame(0, buildFrame(bcast, mac, 0x0806, 46))
	for range 20 {
		soc.StepBatch(100)
	}
	disconnectSelf()
}

func arpRequest(src [6]byte, senderIP, targetIP [4]byte) []byte {
	f := buildFrame([6]byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}, src, 0x0806, 28)
	p := f[14:]
	binary.BigEndian.PutUint16(p[0:], 1)
	binary.BigEndian.PutUint16(p[2:], 0x0800)
	p[4], p[5] = 6, 4
	binary.BigEndian.PutUint16(p[6:], 1)
	copy(p[8:14], src[:])
	copy(p[14:18], senderIP[:])
	copy(p[24:28], targetIP[:])
	return f
}

func dhcpDiscover(src [6]byte) []byte {
	f := buildFrame([6]byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}, src, 0x0800, 20+8+300)
	ip := f[14:]
	ip[0], ip[8], ip[9] = 0x45, 64, 17
	binary.BigEndian.PutUint16(ip[2:], 20+8+300)
	copy(ip[16:20], []byte{255, 255, 255, 255})
	udp := ip[20:]
	binary.BigEndian.PutUint16(udp[0:], 68)
	binary.BigEndian.PutUint16(udp[2:], 67)
	binary.BigEndian.PutUint16(udp[4:], 8+300)
	bootp := udp[8:]
	bootp[0], bootp[1], bootp[2] = 1, 1, 6
	copy(bootp[28:34], src[:])
	binary.BigEndian.PutUint32(bootp[236:], 0x63825363)
	copy(bootp[240:], []byte{53, 1, 1, 255})
	return f
}

func tcpSYN(src, dst [6]byte, srcIP, dstIP [4]byte) []byte {
	f := buildFrame(dst, src, 0x0800, 40)
	ip := f[14:]
	ip[0], ip[8], ip[9] = 0x45, 64, 6
	binary.BigEndian.PutUint16(ip[2:], 40)
	copy(ip[12:16], srcIP[:])
	copy(ip[16:20], dstIP[:])
	tcp := ip[20:]
	binary.BigEndian.PutUint16(tcp[0:], 40000)
	binary.BigEndian.PutUint16(tcp[2:], 80)
	binary.BigEndian.PutUint32(tcp[4:], 1)
	tcp[12], tcp[13] = 5<<4, 0x02 // SYN
	binary.BigEndian.PutUint16(tcp[14:], 65535)
	recomputeIPv4TCPChecksum(f)
	return f
}

func TestBridgeSwitchHelpersIgnoreOtherHosts(t *testing.T) {
	soc := newSyntheticSoC(t)
	bridge, err := NewBridgeOnPort(soc, 1)
	if err != nil {
		t.Fatalf("NewBridgeOnPort: %v", err)
	}
	defer bridge.Close()
	host := soc.Attach(0)

	peerMAC := [6]byte{0x02, 0, 0, 0, 0, 0x50}
	peerIP := [4]byte{192, 168, 2, 50}
	gvisorIP := [4]byte{192, 168, 2, 254}
	// gVisor's ARP reply for its own .254 comes after it has handled every earlier frame.
	syncReply := func() {
		t.Helper()
		soc.IngressFrame(0, arpRequest(peerMAC, peerIP, gvisorIP))
		deadline := time.Now().Add(5 * time.Second)
		for {
			if time.Now().After(deadline) {
				t.Fatal("no ARP reply for gVisor's own address")
			}
			soc.StepBatch(10)
			select {
			case f := <-host.RX:
				switch binary.BigEndian.Uint16(f[12:14]) {
				case 0x0806:
					if binary.BigEndian.Uint16(f[20:22]) != 2 {
						continue
					}
					if sender := [4]byte(f[28:32]); sender != gvisorIP {
						t.Fatalf("ARP reply for %v sent to another host", sender)
					}
					return
				case 0x0800:
					t.Fatalf("gVisor answered IPv4 meant for another host: %X", f[:min(len(f), 54)])
				}
			default:
				time.Sleep(time.Millisecond)
			}
		}
	}

	syncReply() // gVisor now knows peerMAC, so any reply below would go out at once
	otherMAC := [6]byte{0x02, 0, 0, 0, 0, 0x60}
	soc.IngressFrame(0, arpRequest(peerMAC, peerIP, [4]byte{192, 168, 2, 77}))
	soc.IngressFrame(0, dhcpDiscover(peerMAC))
	soc.IngressFrame(0, tcpSYN(peerMAC, otherMAC, peerIP, [4]byte{192, 168, 2, 60})) // flooded: otherMAC unlearned
	soc.IngressFrame(0, tcpSYN(peerMAC, [6]byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}, peerIP, [4]byte{192, 168, 2, 61}))
	syncReply()
	bridge.mu.RLock()
	swIP := bridge.switchIP
	bridge.mu.RUnlock()
	if swIP != netip.MustParseAddr("192.168.2.1") {
		t.Fatalf("switch IP learned from another host: %v", swIP)
	}
}
