package rtl837x

import (
	"bytes"
	"encoding/binary"
	"slices"
	"testing"
	"time"

	"github.com/brennoo/rtl51/pkg/firmware"
)

func newAttachSoC(t *testing.T) *SoC {
	t.Helper()
	s := newLoopSoC(t)
	programVendorRegs(s.ASIC)
	return s
}

func TestAttachDetachLinkState(t *testing.T) {
	s := newAttachSoC(t)
	up := func(bit uint) bool { return s.ASIC.Regs[RegLinksSts]>>bit&1 != 0 }

	// Power-on default: only CPUPort is link-up (10G Full); all front ports start link-down.
	if s.ASIC.Regs[RegLinksSts] != (1<<CPUPort|1<<(16+CPUPort)) ||
		s.ASIC.Regs[RegLinks] != 0 ||
		s.ASIC.Regs[RegLinks89] != linkSpeed10G<<4 ||
		s.ASIC.Regs[RegLinksDuplex] != 1<<CPUPort ||
		s.ASIC.Regs[RegLinksPause] != 0 {
		t.Fatalf("power-on link regs: Sts=0x%08X Links=0x%08X Links89=0x%08X Duplex=0x%08X Pause=0x%08X",
			s.ASIC.Regs[RegLinksSts], s.ASIC.Regs[RegLinks], s.ASIC.Regs[RegLinks89], s.ASIC.Regs[RegLinksDuplex], s.ASIC.Regs[RegLinksPause])
	}

	for _, p := range []uint8{4, 8} {
		s.Attach(p)
		if !up(uint(p)) || !up(16+uint(p)) {
			t.Fatalf("port %d link bit not set after Attach: 0x%08X", p, s.ASIC.Regs[RegLinksSts])
		}
		s.Detach(p)
		if up(uint(p)) || up(16+uint(p)) {
			t.Fatalf("port %d link bit still set after Detach: 0x%08X", p, s.ASIC.Regs[RegLinksSts])
		}
		if p < 8 && (s.ASIC.Regs[RegLinks]>>(4*p))&0xF != 0 {
			t.Fatalf("port %d RegLinks nibble not cleared: 0x%08X", p, s.ASIC.Regs[RegLinks])
		}
		if s.ASIC.Regs[RegLinksDuplex]>>p&1 != 0 {
			t.Fatalf("port %d duplex bit not cleared: 0x%08X", p, s.ASIC.Regs[RegLinksDuplex])
		}
		if p == 8 && s.ASIC.Regs[RegLinks89]&0x0F != 0 {
			t.Fatalf("port 8 RegLinks89 nibble not cleared: 0x%08X", s.ASIC.Regs[RegLinks89])
		}
		s.Attach(p)
		if !up(uint(p)) || !up(16+uint(p)) {
			t.Fatalf("port %d link bit not restored by a second Attach: 0x%08X", p, s.ASIC.Regs[RegLinksSts])
		}
	}
	wantLinks := linkSpeed2500M << (4 * 4)
	wantLinks89 := linkSpeed10G | linkSpeed10G<<4
	wantDuplex := uint32(1<<4 | 1<<8 | 1<<CPUPort)
	if s.ASIC.Regs[RegLinks] != wantLinks || s.ASIC.Regs[RegLinks89]&0xFF != wantLinks89 || s.ASIC.Regs[RegLinksDuplex] != wantDuplex {
		t.Fatalf("RegLinks = 0x%08X (want 0x%08X), RegLinks89 = 0x%08X (want 0x%02X), RegLinksDuplex = 0x%08X (want 0x%08X)",
			s.ASIC.Regs[RegLinks], wantLinks, s.ASIC.Regs[RegLinks89], wantLinks89, s.ASIC.Regs[RegLinksDuplex], wantDuplex)
	}

	s.Detach(CPUPort)
	if !up(CPUPort) || !up(16+CPUPort) {
		t.Fatalf("Detach(CPUPort) cleared the CPU link bit: 0x%08X", s.ASIC.Regs[RegLinksSts])
	}

	// Absent chip ports (0..2 on RTL8372) never report link up even when Attach is called.
	s72 := newLoopSoC(t)
	s72.ASIC = NewASIC(chip8372)
	for _, p := range []uint8{0, 1, 2} {
		s72.Attach(p)
		if s72.ASIC.Regs[RegLinksSts]&(1<<p|1<<(16+p)) != 0 {
			t.Fatalf("RTL8372 absent port %d reported link up: 0x%08X", p, s72.ASIC.Regs[RegLinksSts])
		}
	}
	s72.Attach(4)
	if s72.ASIC.Regs[RegLinksSts]&(1<<4|1<<20) != (1<<4 | 1<<20) {
		t.Fatalf("RTL8372 valid port 4 did not link up: 0x%08X", s72.ASIC.Regs[RegLinksSts])
	}
}

func TestAttachIngressLearnsAndEgresses(t *testing.T) {
	s := newAttachSoC(t)
	att := s.Attach(4)

	src := [6]byte{0x02, 0, 0, 0, 0, 0x55}
	s.IngressFrame(4, eth(bcast, src, -1, 0x0806))
	s.StepBatch(10)

	if i, p := lookup(s.ASIC, src, 1); i != 0 || p != 4 {
		t.Fatalf("source not learned on port 4 at slot 0: idx=%d port=%d", i, p)
	}
	if len(s.NIC.rxQueue) == 0 {
		t.Fatalf("CPU did not receive the flooded frame via NIC.InjectRXFrame")
	}

	other := [6]byte{0x02, 0, 0, 0, 0, 0x22}
	s.IngressFrame(2, eth(src, other, -1, 0x0800))
	s.StepBatch(10)

	select {
	case got := <-att.RX:
		if len(got) == 0 {
			t.Fatalf("empty frame delivered to the attachment")
		}
	case <-time.After(time.Second):
		t.Fatalf("no frame delivered to the attachment")
	}

	for range MaxPortQueueDepth + 5 {
		s.IngressFrame(4, eth(bcast, src, -1, 0x0806))
	}
	if s.ingressDrops[4] != 5 {
		t.Fatalf("ingressDrops[4] = %d, want 5", s.ingressDrops[4])
	}
	s.StepBatch(10)
	for range 5 {
		s.IngressFrame(2, eth(src, other, -1, 0x0800))
	}
	s.StepBatch(1)
	for range MaxPortQueueDepth {
		s.IngressFrame(2, eth(src, other, -1, 0x0800))
	}
	s.StepBatch(1)
	if got := att.RXDrops.Load(); got != 5 {
		t.Fatalf("RXDrops = %d, want 5", got)
	}
}

func TestAttachIngressConcurrentWithStepBatch(t *testing.T) {
	s := newAttachSoC(t)
	s.Attach(4)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 500 {
			s.IngressFrame(4, eth(bcast, macA, -1, 0x0806))
		}
	}()
	for range 50 {
		s.StepBatch(1000)
	}
	<-done
}

func TestBoardProfilesAndParsePortMap(t *testing.T) {
	if got := DefaultBoard(firmware.ImageInfo{ExpectedChipID: chip8373}); !slices.Equal(got.FrontToChip, Board8GT1SFP.FrontToChip) {
		t.Fatalf("RTL8373 default = %v, want %v", got.FrontToChip, Board8GT1SFP.FrontToChip)
	}
	if got := DefaultBoard(firmware.ImageInfo{ExpectedChipID: chip8372}); !slices.Equal(got.FrontToChip, Board4GT2SFP.FrontToChip) {
		t.Fatalf("RTL8372 default = %v, want %v", got.FrontToChip, Board4GT2SFP.FrontToChip)
	}
	if got := DefaultBoard(firmware.ImageInfo{Header: &firmware.RuntimeHeader{PayloadSum: 0x04889A82}}); !slices.Equal(got.FrontToChip, Board4GT2XGT.FrontToChip) {
		t.Fatalf("HRRF board = %v, want %v", got.FrontToChip, Board4GT2XGT.FrontToChip)
	}

	b, err := ParsePortMap("4,5,6,7,8,3", chip8372)
	if err != nil || !slices.Equal(b.FrontToChip, []uint8{4, 5, 6, 7, 8, 3}) {
		t.Fatalf("ParsePortMap valid = %+v, %v", b, err)
	}
	if chip, ok := b.ChipPort(1); !ok || chip != 4 {
		t.Fatalf("ChipPort(1) = %d, %v, want 4, true", chip, ok)
	}
	if front, ok := b.FrontPort(3); !ok || front != 6 {
		t.Fatalf("FrontPort(3) = %d, %v, want 6, true", front, ok)
	}

	for _, bad := range []string{"", "0,4,5", "4,4", "9", "abc"} {
		if _, err := ParsePortMap(bad, chip8372); err == nil {
			t.Fatalf("ParsePortMap(%q) succeeded on RTL8372", bad)
		}
	}
}

func TestCPUMACTracksARPAndIPv4Only(t *testing.T) {
	s := newAttachSoC(t)
	s.handleNICTXFrame(eth(rma(0x02), macA, -1, 0x8809, 0x01), CPUTag{Flags: 0x0020, PortMask: 1 << 2}, true)
	if mac, ok := s.CPUMAC(); ok {
		t.Fatalf("CPUMAC() learned %X from a slow-protocol frame", mac)
	}
	s.handleNICTXFrame(eth(bcast, macSw, -1, 0x0806), CPUTag{}, false)
	s.handleNICTXFrame(eth(rma(0x02), macA, -1, 0x8809, 0x01), CPUTag{Flags: 0x0020, PortMask: 1 << 2}, true)
	if mac, ok := s.CPUMAC(); !ok || mac != macSw {
		t.Fatalf("CPUMAC() = %X, %v, want %X", mac, ok, macSw)
	}
}

func TestPcapSinkRecordsPortsAndCPUTag(t *testing.T) {
	s := newAttachSoC(t)
	var buf bytes.Buffer
	sink, err := NewPcapSink(&buf, nil, s.Board)
	if err != nil {
		t.Fatalf("NewPcapSink: %v", err)
	}
	s.SetPcap(sink)
	s.Attach(2)

	s.IngressFrame(4, eth(bcast, macA, -1, 0x0806))
	s.StepBatch(10)
	s.handleNICTXFrame(eth(rma(0x02), macSw, -1, 0x8809, 0x01), CPUTag{Flags: 0x0020, PortMask: 1 << 2}, true)
	if err := sink.Close(); err != nil {
		t.Fatalf("sink.Close: %v", err)
	}
	sink.Record(4, PcapInbound, eth(bcast, macA, -1, 0x0806)) // no-op after Close

	raw := buf.Bytes()
	if len(raw) < 28 || binary.LittleEndian.Uint32(raw[0:4]) != 0x0A0D0D0A {
		t.Fatalf("missing pcapng SHB")
	}
	type epb struct {
		pkt []byte
		dir PcapDirection
	}
	var idbs int
	epbByIf := make(map[uint32][]epb)
	for off := 0; off+8 <= len(raw); {
		btype := binary.LittleEndian.Uint32(raw[off : off+4])
		blen := int(binary.LittleEndian.Uint32(raw[off+4 : off+8]))
		if blen < 12 || off+blen > len(raw) || binary.LittleEndian.Uint32(raw[off+blen-4:off+blen]) != uint32(blen) {
			t.Fatalf("invalid block len %d at %d", blen, off)
		}
		switch btype {
		case 0x00000001:
			idbs++
		case 0x00000006:
			ifID := binary.LittleEndian.Uint32(raw[off+8 : off+12])
			capLen := int(binary.LittleEndian.Uint32(raw[off+20 : off+24]))
			opt := off + 28 + (capLen+3)&^3
			if binary.LittleEndian.Uint16(raw[opt:]) != 2 || binary.LittleEndian.Uint16(raw[opt+2:]) != 4 {
				t.Fatalf("EPB at %d missing epb_flags option", off)
			}
			dir := PcapDirection(binary.LittleEndian.Uint32(raw[opt+4:]))
			epbByIf[ifID] = append(epbByIf[ifID], epb{bytes.Clone(raw[off+28 : off+28+capLen]), dir})
		}
		off += blen
	}
	if idbs != numChipPorts {
		t.Fatalf("IDB count = %d, want %d", idbs, numChipPorts)
	}
	if len(epbByIf[4]) != 1 || epbByIf[4][0].dir != PcapInbound {
		t.Fatalf("port 4 EPBs = %+v, want one inbound", epbByIf[4])
	}
	if len(epbByIf[3]) != 0 { // flooded but unattached: never left the switch
		t.Fatalf("unattached port 3 has %d EPBs", len(epbByIf[3]))
	}
	if len(epbByIf[2]) != 2 { // broadcast flood from port 4 + ALLOW=0 CPU TX to port 2
		t.Fatalf("port 2 EPBs = %d, want 2", len(epbByIf[2]))
	}
	for _, e := range epbByIf[2] {
		if e.dir != PcapOutbound {
			t.Fatalf("port 2 EPB direction = %d, want outbound", e.dir)
		}
	}
	cpu := epbByIf[CPUPort]
	if len(cpu) != 2 || cpu[0].dir != PcapOutbound || cpu[1].dir != PcapInbound { // flood to CPU, then CPU TX
		t.Fatalf("CPU port EPBs = %+v, want outbound then inbound", cpu)
	}
	for i, e := range cpu {
		if binary.BigEndian.Uint16(e.pkt[12:14]) != RTLTagEtherType {
			t.Fatalf("CPU EPB %d missing 0x8899 tag: %X", i, e.pkt[:20])
		}
	}
}

func TestInputPendingSeesSerialAndIngress(t *testing.T) {
	s := newAttachSoC(t)
	if s.InputPending() {
		t.Fatal("InputPending with nothing queued")
	}
	s.IngressFrame(4, make([]byte, 60))
	if !s.InputPending() {
		t.Fatal("InputPending missed a queued ingress frame")
	}
	s.StepBatch(1)
	if s.InputPending() {
		t.Fatal("InputPending after the ingress queue drained")
	}
	s.SendSerial([]byte{'x'})
	if !s.InputPending() {
		t.Fatal("InputPending missed queued serial input")
	}
}
