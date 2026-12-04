package rtl837x

import (
	"bytes"
	"encoding/binary"
	"math/bits"
	"testing"
)

const (
	chip8373 = 0x83730000
	chip8372 = 0x83720000
)

var (
	macA  = [6]byte{0x02, 0, 0, 0, 0, 0x0A}
	macB  = [6]byte{0x02, 0, 0, 0, 0, 0x0B}
	macC  = [6]byte{0x02, 0, 0, 0, 0, 0x0C}
	macD  = [6]byte{0x02, 0, 0, 0, 0, 0x0D}
	macSw = [6]byte{0x02, 0, 0, 0, 0, 0x99} // the switch's own MAC, on CPU TX
	bcast = [6]byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}
)

func rma(xx byte) [6]byte { return [6]byte{0x01, 0x80, 0xC2, 0x00, 0x00, xx} }

// programVendorRegs sets a's forwarding registers the way vendor firmware leaves them after boot [PROBE].
func programVendorRegs(a *ASIC) {
	chipID := a.Regs[RegModelNameInfo]
	ports := ChipPortMask(chipID)
	front := ports &^ cpuMask
	a.VLANTable[1] = 0x0207FFFF
	if chipID>>16 == 0x8372 {
		a.VLANTable[1] = 0x0207E3F8
	}
	a.Regs[RegVLANCtrl] = 1 << 2
	a.Regs[RegVLANPortIgrFltr] = uint32(ports)
	for p := range uint16(5) {
		a.Regs[RegVLANPortPVID+4*p] = 0x001001
	}
	for p := range uint16(CPUPort) {
		if front>>p&1 != 0 {
			a.Regs[RegPortIsolation+4*p] = uint32(ports) // port 9's mask is never written
			a.Regs[RegMSTPState] |= 3 << (2 * p)
			a.Regs[RegL2PortLearnLimit+4*p] = 0x1040
		}
	}
	for _, r := range []uint16{RegL2UnknUCFloodMsk, RegL2UnknMCFloodMsk, RegIPv4UnknMCFloodMsk, RegL2BCFloodMsk} {
		a.Regs[r] = uint32(front) // IPv6 (0x536C) is never written
	}
	a.Regs[RegL2PortLimitAct] = 1
	a.Regs[RegACLActCtrl+4*aclRuleLACP] = 0x24
}

// newVendorSwitch programs the forwarding registers as vendor firmware leaves them after boot [PROBE].
func newVendorSwitch(t *testing.T, chipID uint32) (*Switch, *ASIC) {
	t.Helper()
	a := NewASIC(chipID)
	programVendorRegs(a)
	return NewSwitch(a), a
}

// eth builds a frame padded to 60 bytes; tci < 0 means untagged, otherwise an 802.1Q tag with that TCI.
func eth(dst, src [6]byte, tci int, etype uint16, payload ...byte) []byte {
	b := make([]byte, 0, 64)
	b = append(b, dst[:]...)
	b = append(b, src[:]...)
	if tci >= 0 {
		b = binary.BigEndian.AppendUint16(b, 0x8100)
		b = binary.BigEndian.AppendUint16(b, uint16(tci))
	}
	b = binary.BigEndian.AppendUint16(b, etype)
	b = append(b, payload...)
	for len(b) < 60 {
		b = append(b, 0)
	}
	return b
}

// untag strips the 802.1Q tag eth added, keeping the 60-byte padded length.
func untag(b []byte) []byte {
	out := append(bytes.Clone(b[:12]), b[16:]...)
	for len(out) < 60 {
		out = append(out, 0)
	}
	return out
}

// withTag inserts an 802.1Q tag into an untagged frame, keeping its padding.
func withTag(b []byte, tci uint16) []byte {
	out := append(bytes.Clone(b[:12]), 0x81, 0x00, byte(tci>>8), byte(tci))
	return append(out, b[12:]...)
}

func egressMask(out []Egress) uint16 {
	var m uint16
	for _, e := range out {
		m |= 1 << e.Port
	}
	return m
}

func egressTo(t *testing.T, out []Egress, port uint8) Egress {
	t.Helper()
	for _, e := range out {
		if e.Port == port {
			return e
		}
	}
	t.Fatalf("no egress on port %d in %v", port, out)
	return Egress{}
}

func tagOf(b []byte) int {
	if binary.BigEndian.Uint16(b[12:14]) != 0x8100 {
		return -1
	}
	return int(binary.BigEndian.Uint16(b[14:16]))
}

func lookup(a *ASIC, mac [6]byte, vid uint16) (int, uint8) {
	k := EncodeL2Unicast(mac, vid, 0, false, 0)
	i := a.findL2(k[0], k[1])
	if i < 0 {
		return -1, 0
	}
	return i, l2EntryPort(a.L2Table[i])
}

// checkL2Counters recomputes highestL2Idx and the learn counters from L2Table and compares them.
func checkL2Counters(t *testing.T, a *ASIC) {
	t.Helper()
	var total uint32
	var per [16]uint32
	highest := 0
	for i := range a.L2Table {
		rec := a.L2Table[i]
		if !l2RecValid(rec) {
			if rec != ([3]uint32{}) {
				t.Errorf("L2Table[%d] holds invalid record %08X", i, rec)
			}
			continue
		}
		highest = i
		if p, ok := l2LearnPort(rec); ok {
			total++
			per[p]++
		}
	}
	if a.highestL2Idx != highest {
		t.Errorf("highestL2Idx = %d, want %d", a.highestL2Idx, highest)
	}
	if got := a.Regs[RegL2LearnCnt]; got != total {
		t.Errorf("RegL2LearnCnt = %d, want %d", got, total)
	}
	for p := range uint16(CPUPort + 1) {
		if got := a.Regs[RegL2PortLearnCnt+4*p]; got != per[p] {
			t.Errorf("port %d learn count = %d, want %d", p, got, per[p])
		}
	}
}

// wantLearnCounts checks the counters against the table and against explicit per-port values.
func wantLearnCounts(t *testing.T, a *ASIC, want map[uint16]uint32) {
	t.Helper()
	checkL2Counters(t, a)
	var total uint32
	for p := range uint16(CPUPort + 1) {
		total += want[p]
		if got := a.Regs[RegL2PortLearnCnt+4*p]; got != want[p] {
			t.Errorf("0x%04X = %d, want %d", RegL2PortLearnCnt+4*p, got, want[p])
		}
	}
	if got := a.Regs[RegL2LearnCnt]; got != total {
		t.Errorf("RegL2LearnCnt = %d, want %d", got, total)
	}
}

func TestSwitchClassifyAndIngressFilter(t *testing.T) {
	cases := []struct {
		name    string
		port    uint8
		tci     int
		setup   func(a *ASIC)
		want    uint16
		wantCPU int // TCI on the CPU copy
	}{
		{"untagged takes the PVID", 1, -1, nil, 0x204, 5},
		{"priority tag takes the PVID and keeps PCP", 1, 0xA000, nil, 0x204, 0xA005},
		{"tagged keeps its VID", 1, 0xA001, nil, 0x3FD, 0xA001},
		{"tagged-only drops untagged", 1, -1, aft(1, 1), 0, 0},
		{"tagged-only drops priority tag", 1, 0xA000, aft(1, 1), 0, 0},
		{"tagged-only accepts tagged", 1, 0xA001, aft(1, 1), 0x3FD, 0xA001},
		{"untagged-only drops tagged", 1, 0xA001, aft(1, 2), 0, 0},
		{"untagged-only accepts priority tag", 1, 0xA000, aft(1, 2), 0x204, 0xA005},
		{"filter drops VID without entry", 1, 0x0007, nil, 0, 0},
		{"filter drops non-member", 3, 0x0005, nil, 0, 0},
		{"port filter off forwards non-member", 3, 0x0005, func(a *ASIC) { a.Regs[RegVLANPortIgrFltr] &^= 1 << 3 }, 0x206, 5},
		{"global filter off forwards non-member", 3, 0x0005, func(a *ASIC) { a.Regs[RegVLANCtrl] = 0 }, 0x206, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sw, a := newVendorSwitch(t, chip8373)
			a.VLANTable[5] = 1<<25 | 1<<(10+1) | 1<<1 | 1<<2 | 1<<9 // ports 1 (untagged), 2, CPU
			a.Regs[RegVLANPortPVID] = 0x005001                      // port 1 PVID 5
			if tc.setup != nil {
				tc.setup(a)
			}
			out := sw.Ingress(tc.port, eth(bcast, macA, tc.tci, 0x0806))
			if got := egressMask(out); got != tc.want {
				t.Fatalf("egress = 0x%03X, want 0x%03X", got, tc.want)
			}
			if tc.want != 0 {
				if got := tagOf(egressTo(t, out, CPUPort).Frame); got != tc.wantCPU {
					t.Fatalf("CPU copy TCI = 0x%04X, want 0x%04X", got, tc.wantCPU)
				}
			}
		})
	}
}

func aft(port uint8, mode uint32) func(a *ASIC) {
	return func(a *ASIC) { a.Regs[RegVLANPortAFT] = mode << (2 * port) }
}

func TestSwitchLearnStationMoveAndUnicast(t *testing.T) {
	sw, a := newVendorSwitch(t, chip8373)

	if got := egressMask(sw.Ingress(1, eth(bcast, macA, -1, 0x0806))); got != 0x3FD {
		t.Fatalf("broadcast egress = 0x%03X, want 0x3FD", got)
	}
	if _, p := lookup(a, macA, 1); p != 1 {
		t.Fatalf("A learned on port %d, want 1", p)
	}
	wantLearnCounts(t, a, map[uint16]uint32{1: 1})

	in := eth(macA, macB, -1, 0x0800)
	out := sw.Ingress(2, in)
	if got := egressMask(out); got != 0x002 || !bytes.Equal(out[0].Frame, in) {
		t.Fatalf("known unicast egress = 0x%03X %X, want port 1 unchanged", got, out)
	}
	if got := egressMask(sw.Ingress(2, eth(macC, macB, -1, 0x0800))); got != 0x3FB {
		t.Fatalf("unknown unicast egress = 0x%03X, want 0x3FB", got)
	}

	// A moves from port 1 to port 3.
	if got := egressMask(sw.Ingress(3, eth(macB, macA, -1, 0x0800))); got != 0x004 {
		t.Fatalf("unicast to B = 0x%03X, want port 2", got)
	}
	if _, p := lookup(a, macA, 1); p != 3 {
		t.Fatalf("A on port %d after move, want 3", p)
	}
	wantLearnCounts(t, a, map[uint16]uint32{2: 1, 3: 1})
	if got := egressMask(sw.Ingress(2, eth(macA, macB, -1, 0x0800))); got != 0x008 {
		t.Fatalf("unicast to moved A = 0x%03X, want port 3", got)
	}
	if out := sw.Ingress(3, eth(macA, macC, -1, 0x0800)); out != nil {
		t.Fatalf("frame to A sent back out its ingress port: %v", out)
	}

	// Static entries are never overwritten, nor counted.
	idx := a.freeL2Slot()
	a.putL2(idx, EncodeL2Unicast(macD, 1, 5, true, 7))
	sw.Ingress(6, eth(bcast, macD, -1, 0x0806))
	if a.L2Table[idx] != EncodeL2Unicast(macD, 1, 5, true, 7) {
		t.Fatalf("static entry rewritten: %08X", a.L2Table[idx])
	}
	if got := egressMask(sw.Ingress(2, eth(macD, macB, -1, 0x0800))); got != 0x020 {
		t.Fatalf("unicast to static D = 0x%03X, want port 5", got)
	}
	wantLearnCounts(t, a, map[uint16]uint32{2: 1, 3: 2})
}

func TestSwitchNeverLearnsOwnMAC(t *testing.T) {
	sw, a := newVendorSwitch(t, chip8373)
	sw.MAC = macSw

	// A CPU-sourced frame looping back onto a front port must not learn sw.MAC on that port,
	// otherwise unicast frames addressed to the switch CPU would be forwarded back out the front port.
	sw.Ingress(1, eth(bcast, macSw, -1, 0x0806))
	if idx, p := lookup(a, macSw, 1); idx >= 0 {
		t.Fatalf("sw.MAC learned on port %d at slot %d", p, idx)
	}
	if got := egressMask(sw.Ingress(0, eth(macSw, macA, -1, 0x0800))); got&cpuMask == 0 {
		t.Fatalf("unicast to sw.MAC egress = 0x%03X, missing CPU port", got)
	}
}

func TestSwitchFloodTypeMasks(t *testing.T) {
	regs := []uint16{RegL2UnknUCFloodMsk, RegL2UnknMCFloodMsk, RegIPv4UnknMCFloodMsk, RegIPv6UnknMCFloodMsk, RegL2BCFloodMsk}
	cases := []struct {
		name  string
		reg   uint16
		dst   [6]byte
		etype uint16
	}{
		{"unknown unicast", RegL2UnknUCFloodMsk, macC, 0x0800},
		{"L2 multicast", RegL2UnknMCFloodMsk, [6]byte{0x01, 0x11, 0x22, 0x33, 0x44, 0x55}, 0x88B5},
		{"IPv4 multicast", RegIPv4UnknMCFloodMsk, [6]byte{0x01, 0x00, 0x5E, 0x00, 0x00, 0xFB}, 0x0800},
		{"IPv6 multicast", RegIPv6UnknMCFloodMsk, [6]byte{0x33, 0x33, 0x00, 0x00, 0x00, 0xFB}, 0x86DD},
		{"broadcast", RegL2BCFloodMsk, bcast, 0x0806},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sw, a := newVendorSwitch(t, chip8373)
			for _, r := range regs {
				a.Regs[r] = 1 << 5
			}
			a.Regs[tc.reg] = 1<<2 | 1<<3
			if got := egressMask(sw.Ingress(1, eth(tc.dst, macA, -1, tc.etype))); got != 0x20C {
				t.Fatalf("egress = 0x%03X, want 0x20C", got)
			}
			a.Regs[tc.reg] = 0
			if got := egressMask(sw.Ingress(1, eth(tc.dst, macA, -1, tc.etype))); got != cpuMask {
				t.Fatalf("egress with empty mask = 0x%03X, want CPU only", got)
			}
		})
	}
}

// Vendor flood masks exclude the CPU, yet VLAN membership must still deliver floods to it.
func TestSwitchFloodReachesCPUDespiteVendorMasks(t *testing.T) {
	for _, tc := range []struct {
		chip     uint32
		port     uint8
		bcMask   uint32
		wantMask uint16
	}{
		{chip8373, 0, 0x1FF, 0x3FE},
		{chip8372, 3, 0x1F8, 0x3F0},
	} {
		sw, a := newVendorSwitch(t, tc.chip)
		if a.Regs[RegL2BCFloodMsk] != tc.bcMask || a.Regs[RegL2UnknUCFloodMsk]&uint32(cpuMask) != 0 {
			t.Fatalf("chip %08X: flood masks not vendor values", tc.chip)
		}
		out := sw.Ingress(tc.port, eth(bcast, macA, -1, 0x0806))
		if got := egressMask(out); got != tc.wantMask {
			t.Fatalf("chip %08X: broadcast egress = 0x%03X, want 0x%03X", tc.chip, got, tc.wantMask)
		}
		if got := tagOf(egressTo(t, out, CPUPort).Frame); got != 1 {
			t.Fatalf("chip %08X: CPU copy TCI = %d, want VID 1", tc.chip, got)
		}
		if got := egressMask(sw.Ingress(tc.port, eth(macSw, macA, -1, 0x0800))); got != tc.wantMask {
			t.Fatalf("chip %08X: unknown unicast egress = 0x%03X, want 0x%03X", tc.chip, got, tc.wantMask)
		}
	}
}

func TestSwitchRTL8372SkipsUnusedPorts(t *testing.T) {
	sw, a := newVendorSwitch(t, chip8372)
	a.VLANTable[1] = 0x0207FFFF
	for _, r := range []uint16{RegL2BCFloodMsk, RegPortIsolation + 4*3} {
		a.Regs[r] = 0x3FF
	}
	a.Regs[RegMSTPState] = 0x3FFFF
	if got := egressMask(sw.Ingress(3, eth(bcast, macA, -1, 0x0806))); got != 0x3F0 {
		t.Fatalf("egress = 0x%03X, want 0x3F0 (ports 0-2 never used)", got)
	}
	if out := sw.Ingress(0, eth(bcast, macB, -1, 0x0806)); out != nil {
		t.Fatalf("ingress on unused port 0 forwarded: %v", out)
	}
	if got := egressMask(sw.CPUTX(eth(bcast, macSw, -1, 0x0806), CPUTag{PortMask: 0x3FF}, true)); got != 0x1F8 {
		t.Fatalf("ALLOW=0 to every port = 0x%03X, want 0x1F8", got)
	}
}

func TestSwitchIsolation(t *testing.T) {
	sw, a := newVendorSwitch(t, chip8373)
	a.Regs[RegPortIsolation+4*1] = 1<<2 | uint32(cpuMask)
	if got := egressMask(sw.Ingress(1, eth(bcast, macA, -1, 0x0806))); got != 0x204 {
		t.Fatalf("broadcast from isolated port = 0x%03X, want 0x204", got)
	}
	sw.Ingress(3, eth(bcast, macC, -1, 0x0806))
	if out := sw.Ingress(1, eth(macC, macA, -1, 0x0800)); out != nil {
		t.Fatalf("unicast to an isolated destination wasn't dropped: %v", out)
	}
	if got := egressMask(sw.Ingress(2, eth(macC, macB, -1, 0x0800))); got != 0x008 {
		t.Fatalf("unicast from port 2 = 0x%03X, want port 3", got)
	}
}

func TestSwitchSTP(t *testing.T) {
	bpdu := eth(rma(0x00), macA, -1, 0x0026, 0x42, 0x42, 0x03)
	for _, st := range []uint32{0, 1} { // disabled, blocking
		sw, a := newVendorSwitch(t, chip8373)
		a.Regs[RegMSTPState] = a.Regs[RegMSTPState]&^(3<<2) | st<<2
		for _, in := range [][]byte{bpdu, eth(rma(0x00), macA, 0x0001, 0x0026, 0x42, 0x42, 0x03)} {
			out := sw.Ingress(1, in)
			if len(out) != 1 || out[0].Port != CPUPort || out[0].SrcPort != 1 || !bytes.Equal(out[0].Frame, in) {
				t.Fatalf("state %d: BPDU egress = %v, want trapped to the CPU unchanged", st, out)
			}
		}
		for _, in := range [][]byte{eth(rma(0x02), macA, -1, 0x8809, 0x01), eth(bcast, macA, -1, 0x0806)} {
			if out := sw.Ingress(1, in); out != nil {
				t.Fatalf("state %d: frame passed a non-forwarding port: %v", st, out)
			}
		}
		if i, _ := lookup(a, macA, 1); i >= 0 {
			t.Fatalf("state %d: blocked port learned", st)
		}
		if got := egressMask(sw.Ingress(2, eth(bcast, macB, -1, 0x0806))); got != 0x3F9 {
			t.Fatalf("state %d: flood = 0x%03X, want 0x3F9 (no blocked port)", st, got)
		}
		a.putL2(a.freeL2Slot(), EncodeL2Unicast(macD, 1, 1, true, 7))
		if out := sw.Ingress(2, eth(macD, macB, -1, 0x0800)); out != nil {
			t.Fatalf("state %d: unicast egressed a blocked port: %v", st, out)
		}
	}

	sw, a := newVendorSwitch(t, chip8373)
	a.Regs[RegMSTPState] = a.Regs[RegMSTPState]&^(3<<6) | stpLearning<<6
	if out := sw.Ingress(3, eth(bcast, macB, -1, 0x0806)); out != nil {
		t.Fatalf("learning port forwarded: %v", out)
	}
	if _, p := lookup(a, macB, 1); p != 3 {
		t.Fatalf("learning port didn't learn B (port %d)", p)
	}
	wantLearnCounts(t, a, map[uint16]uint32{3: 1})
	if out := sw.Ingress(3, bpdu); egressMask(out) != cpuMask {
		t.Fatalf("BPDU on learning port = %v, want CPU", out)
	}
	if out := sw.Ingress(2, eth(macB, macA, -1, 0x0800)); out != nil {
		t.Fatalf("unicast egressed a learning port: %v", out)
	}
}

func TestSwitchRMA(t *testing.T) {
	cases := []struct {
		name  string
		regs  map[uint16]uint32
		dst   [6]byte
		etype uint16
		tci   int
		want  uint16
		trap  bool
	}{
		{"BPDU trapped in STP mode", map[uint16]uint32{RegRMACtrl00: 0x1F, RegRMACfg: 7}, rma(0x00), 0x0026, -1, cpuMask, true},
		{"trapped BPDU keeps its tag", map[uint16]uint32{RegRMACtrl00: 0x1F}, rma(0x00), 0x0026, 0x0001, cpuMask, true},
		{"BPDU floods with RMA0 forward", nil, rma(0x00), 0x0026, -1, 0x3FD, false},
		{"0E dropped", map[uint16]uint32{RegRMACtrl00 + 4*7: 0x20}, rma(0x0E), 0x88CC, -1, 0, false},
		{"03 forwarded excluding CPU", map[uint16]uint32{RegRMACtrl00 + 4*3: 0x30}, rma(0x03), 0x888E, -1, 0x1FD, false},
		{"05 shares RMA_OP_CTRL_04", map[uint16]uint32{RegRMACtrl00 + 4*4: 0x10}, rma(0x05), 0x0026, -1, cpuMask, true},
		{"LLDP_EN uses the LLDP register", map[uint16]uint32{RegRMACtrl00 + 4*7: 0x20, RegRMACfg: 8, RegRMACtrlLLDP: 0x10}, rma(0x0E), 0x88CC, -1, cpuMask, true},
		{"LACP trapped by ACL rule 58 over RMA2", map[uint16]uint32{RegRMACtrl00 + 4*2: 0x20}, rma(0x02), 0x8809, -1, cpuMask, true},
		{"LACP follows RMA2 without rule 58", map[uint16]uint32{RegACLActCtrl + 4*aclRuleLACP: 0, RegRMACtrl00 + 4*2: 0x20}, rma(0x02), 0x8809, -1, 0, false},
		{"LACP floods without rule 58 or RMA2", map[uint16]uint32{RegACLActCtrl + 4*aclRuleLACP: 0}, rma(0x02), 0x8809, -1, 0x3FD, false},
		{"CDP trapped", map[uint16]uint32{RegRMACtrlCDP: 0x10}, [6]byte{0x01, 0x00, 0x0C, 0xCC, 0xCC, 0xCC}, 0x0026, -1, cpuMask, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sw, a := newVendorSwitch(t, chip8373)
			for r, v := range tc.regs {
				a.Regs[r] = v
			}
			in := eth(tc.dst, macA, tc.tci, tc.etype, 0x01)
			out := sw.Ingress(1, in)
			if got := egressMask(out); got != tc.want {
				t.Fatalf("egress = 0x%03X, want 0x%03X", got, tc.want)
			}
			if tc.want&cpuMask == 0 {
				return
			}
			cpu := egressTo(t, out, CPUPort).Frame
			if tc.trap && !bytes.Equal(cpu, in) {
				t.Fatalf("trapped frame changed: %X, want %X", cpu, in)
			}
			if !tc.trap && tagOf(cpu) != 1 {
				t.Fatalf("flooded CPU copy TCI = %d, want VID 1", tagOf(cpu))
			}
		})
	}
}

func TestSwitchCPUTXAllow0(t *testing.T) {
	sw, a := newVendorSwitch(t, chip8373)
	a.Regs[RegMSTPState] = a.Regs[RegMSTPState]&^(3<<2) | 1<<2 // port 1 blocking
	for p := range uint16(CPUPort + 1) {
		a.Regs[RegPortIsolation+4*p] &^= 1 << 2 // port 2 isolated from every port
	}
	a.VLANTable[1] &^= 1 << 4 // port 4 not a member
	lacp := eth(rma(0x02), macSw, -1, 0x8809, 0x01)
	for _, tc := range []struct {
		name string
		mask uint16
		want uint16
	}{
		{"blocked port", 1 << 1, 1 << 1},
		{"isolated port", 1 << 2, 1 << 2},
		{"non-member port", 1 << 4, 1 << 4},
		{"mask 0 drops", 0, 0},
		{"CPU bit ignored", cpuMask | 1<<3, 1 << 3},
	} {
		out := sw.CPUTX(lacp, CPUTag{Flags: 0x0020, PortMask: tc.mask}, true)
		if got := egressMask(out); got != tc.want {
			t.Fatalf("%s: egress = 0x%03X, want 0x%03X", tc.name, got, tc.want)
		}
		for _, e := range out {
			if !bytes.Equal(e.Frame, lacp) {
				t.Fatalf("%s: frame changed on port %d", tc.name, e.Port)
			}
		}
	}
	// Switched CPU TX honours STP and VLAN membership, but not port 9's (unprogrammed) isolation mask.
	if got := egressMask(sw.CPUTX(eth(bcast, macSw, -1, 0x0806), CPUTag{}, false)); got != 0x1ED {
		t.Fatalf("untagged CPU broadcast = 0x%03X, want 0x1ED", got)
	}
	wantLearnCounts(t, a, nil)
}

func TestSwitchCPUTXAllow1(t *testing.T) {
	sw, a := newVendorSwitch(t, chip8373)
	a.Regs[RegL2PortLearnLimit+4*CPUPort] = 0x1040 // only the CPU-port rule may stop learning
	sw.Ingress(2, eth(bcast, macA, -1, 0x0806))
	in := eth(macA, macSw, -1, 0x0800)
	if got := egressMask(sw.CPUTX(in, CPUTag{Allow: true, PortMask: 1<<2 | 1<<3}, true)); got != 1<<2 {
		t.Fatalf("lookup within pmask = 0x%03X, want port 2", got)
	}
	if out := sw.CPUTX(in, CPUTag{Allow: true, PortMask: 1 << 3}, true); out != nil {
		t.Fatalf("known unicast outside pmask wasn't dropped: %v", out)
	}
	a.Regs[RegMSTPState] = a.Regs[RegMSTPState]&^(3<<2) | 1<<2 // port 1 blocking
	if got := egressMask(sw.CPUTX(eth(bcast, macSw, -1, 0x0806), CPUTag{Allow: true, PortMask: 0x20F}, true)); got != 0x00D {
		t.Fatalf("flood within pmask = 0x%03X, want 0x00D", got)
	}
	if i, _ := lookup(a, macSw, 1); i >= 0 {
		t.Fatalf("CPU TX learned its source")
	}
	wantLearnCounts(t, a, map[uint16]uint32{2: 1})
}

func TestSwitchUntaggedCPUTXLookupWithoutLearning(t *testing.T) {
	sw, a := newVendorSwitch(t, chip8373)
	a.Regs[RegL2PortLearnLimit+4*CPUPort] = 0x1040 // only the CPU-port rule may stop learning
	sw.Ingress(2, eth(bcast, macA, -1, 0x0806))
	in := eth(macA, macSw, -1, 0x0800)
	out := sw.CPUTX(in, CPUTag{}, false)
	if got := egressMask(out); got != 1<<2 || !bytes.Equal(out[0].Frame, in) {
		t.Fatalf("untagged CPU TX = %v, want port 2 unchanged", out)
	}
	// uIP tags its replies with the request's VID; the egress port is an untagged member.
	out = sw.CPUTX(eth(macA, macSw, 0x0001, 0x0800), CPUTag{}, false)
	if got := egressMask(out); got != 1<<2 || !bytes.Equal(out[0].Frame, in) {
		t.Fatalf("VID 1 CPU TX = %v, want port 2 untagged", out)
	}
	// Boot-time ARP carries VID 0 and classifies to the CPU PVID.
	out = sw.CPUTX(eth(bcast, macSw, 0x0000, 0x0806), CPUTag{}, false)
	if got := egressMask(out); got != 0x1FF {
		t.Fatalf("VID 0 broadcast = 0x%03X, want 0x1FF", got)
	}
	for _, e := range out {
		if tagOf(e.Frame) != -1 {
			t.Fatalf("port %d got a tagged frame", e.Port)
		}
	}
	for i := range a.L2Table {
		if a.isL2EntryValid(i) && (a.L2Table[i][0] == 0x00000099 || l2EntryPort(a.L2Table[i]) == CPUPort) {
			t.Fatalf("CPU TX created L2Table[%d] = %08X", i, a.L2Table[i])
		}
	}
	wantLearnCounts(t, a, map[uint16]uint32{2: 1})
}

func TestSwitchEgressTagging(t *testing.T) {
	sw, a := newVendorSwitch(t, chip8373)
	a.VLANTable[5] = 1<<25 | 1<<(10+1) | 1<<1 | 1<<2 | 1<<9 // port 1 untagged, port 2 and CPU tagged
	a.Regs[RegVLANPortPVID] = 0x005001

	in := eth(bcast, macA, -1, 0x0800, 0xAB)
	out := sw.Ingress(1, in)
	for _, q := range []uint8{2, CPUPort} {
		if got, want := egressTo(t, out, q).Frame, withTag(in, 0x0005); !bytes.Equal(got, want) {
			t.Fatalf("untagged in, port %d out: %X, want %X", q, got, want)
		}
	}
	in = eth(bcast, macB, 0xA005, 0x0800, 0xAB)
	out = sw.Ingress(2, in)
	if got, want := egressTo(t, out, 1).Frame, untag(in); !bytes.Equal(got, want) {
		t.Fatalf("tagged in, untagged port out: %X, want %X", got, want)
	}
	if got := egressTo(t, out, CPUPort).Frame; !bytes.Equal(got, in) {
		t.Fatalf("tagged in, CPU out: %X, want %X", got, in)
	}

	// CPU TX KEEP sends the frame exactly as given, even to an untagged member.
	tagged := eth(bcast, macSw, 0x0001, 0x0806)
	if got := sw.CPUTX(tagged, CPUTag{Flags: cpuTagKeep | 0x0020, PortMask: 1 << 3}, true); !bytes.Equal(got[0].Frame, tagged) {
		t.Fatalf("KEEP egress = %X, want %X", got[0].Frame, tagged)
	}
	if got := sw.CPUTX(tagged, CPUTag{Flags: 0x0020, PortMask: 1 << 3}, true); !bytes.Equal(got[0].Frame, untag(tagged)) {
		t.Fatalf("no-KEEP egress = %X, want untagged", got[0].Frame)
	}
}

func TestSwitchAging(t *testing.T) {
	sw, a := newVendorSwitch(t, chip8373)
	a.Regs[RegL2AgeCtrl] = 3
	a.Regs[RegL2PortAgeCtrl] = 1 << 2 // DIS_AGE on port 2
	sw.Ingress(1, eth(bcast, macA, -1, 0x0806))
	sw.Ingress(2, eth(bcast, macB, -1, 0x0806))
	static := EncodeL2Unicast(macD, 1, 3, true, 0)
	sIdx := a.freeL2Slot()
	a.putL2(sIdx, static)
	age := func(mac [6]byte) uint32 {
		i, _ := lookup(a, mac, 1)
		if i < 0 {
			return 0
		}
		return (a.L2Table[i][2] >> 2) & 7
	}

	for range 18 {
		sw.AgeTick()
	}
	if age(macA) != 1 || age(macB) != 7 {
		t.Fatalf("after 18 ticks: ages A=%d B=%d, want 1 and 7", age(macA), age(macB))
	}
	sw.Ingress(1, eth(bcast, macA, -1, 0x0806)) // refresh
	if age(macA) != 7 {
		t.Fatalf("refresh left A at age %d", age(macA))
	}
	for range 20 {
		sw.AgeTick()
	}
	if age(macA) != 1 {
		t.Fatalf("after 20 more ticks: A age %d, want 1", age(macA))
	}
	sw.AgeTick()
	if i, _ := lookup(a, macA, 1); i >= 0 {
		t.Fatalf("A not aged out")
	}
	wantLearnCounts(t, a, map[uint16]uint32{2: 1})
	if got := egressMask(sw.Ingress(2, eth(macA, macB, -1, 0x0800))); got != 0x3FB {
		t.Fatalf("unicast to aged-out A = 0x%03X, want flood 0x3FB", got)
	}
	for range 300 {
		sw.AgeTick()
	}
	if a.L2Table[sIdx] != static || age(macB) != 7 {
		t.Fatalf("static entry or DIS_AGE port aged: %08X, B age %d", a.L2Table[sIdx], age(macB))
	}

	a.Regs[RegL2AgeCtrl] = 0
	sw.Ingress(1, eth(bcast, macA, -1, 0x0806))
	for range 100 {
		sw.AgeTick()
	}
	if age(macA) != 7 {
		t.Fatalf("AGE_UNIT 0 aged A to %d", age(macA))
	}
}

func TestSwitchL2Counters(t *testing.T) {
	sw, a := newVendorSwitch(t, chip8373)
	for _, l := range []struct {
		port uint8
		mac  [6]byte
	}{{1, macA}, {1, macB}, {2, macC}} {
		sw.Ingress(l.port, eth(bcast, l.mac, -1, 0x0806))
	}
	cIdx, _ := lookup(a, macC, 1)
	if a.highestL2Idx != cIdx {
		t.Fatalf("highestL2Idx = %d, want %d", a.highestL2Idx, cIdx)
	}
	wantLearnCounts(t, a, map[uint16]uint32{1: 2, 2: 1})

	sw.Ingress(3, eth(bcast, macA, -1, 0x0806)) // move
	wantLearnCounts(t, a, map[uint16]uint32{1: 1, 2: 1, 3: 1})

	// Age A out alone: B and C are refreshed before every pass.
	a.Regs[RegL2AgeCtrl] = 1
	for range 7 {
		sw.Ingress(1, eth(bcast, macB, -1, 0x0806))
		sw.Ingress(2, eth(bcast, macC, -1, 0x0806))
		sw.AgeTick()
	}
	if i, _ := lookup(a, macA, 1); i >= 0 {
		t.Fatalf("A not aged out")
	}
	wantLearnCounts(t, a, map[uint16]uint32{1: 1, 2: 1})
	a.Regs[RegL2AgeCtrl] = 0

	// Firmware table writes count too; static ones don't.
	writeL2(t, a, 0, EncodeL2Unicast(macD, 1, 2, false, 7))
	sIdx := writeL2(t, a, 0, EncodeL2Unicast(macSw, 1, 2, true, 7))
	wantLearnCounts(t, a, map[uint16]uint32{1: 1, 2: 2})
	if a.highestL2Idx < int(sIdx) {
		t.Fatalf("highestL2Idx = %d below written entry %d", a.highestL2Idx, sIdx)
	}

	// Flush port 2: dynamic only, then static too (FLUSH_TYPE).
	a.WriteReg(RegL2FlushCtrl, 0x10000|1<<2)
	if a.Regs[RegL2FlushCtrl]&0x10000 != 0 || !a.isL2EntryValid(int(sIdx)) {
		t.Fatalf("dynamic flush: FLUSH_ACT stuck or static entry removed")
	}
	wantLearnCounts(t, a, map[uint16]uint32{1: 1})
	a.Regs[RegL2FlushMode] = 1 << 2
	a.WriteReg(RegL2FlushCtrl, 0x10000|1<<2)
	if a.isL2EntryValid(int(sIdx)) {
		t.Fatalf("FLUSH_TYPE flush kept the static entry")
	}

	// Flush by VID only touches that VLAN.
	a.Regs[RegL2FlushMode] = 1
	a.Regs[RegL2FlushXID] = 7
	writeL2(t, a, 0, EncodeL2Unicast(macD, 7, 1, false, 7))
	a.WriteReg(RegL2FlushCtrl, 0x10000|1<<1)
	if i, _ := lookup(a, macD, 7); i >= 0 {
		t.Fatalf("VID 7 entry survived a VID 7 flush")
	}
	if i, _ := lookup(a, macB, 1); i < 0 {
		t.Fatalf("VID 1 entry removed by a VID 7 flush")
	}
	wantLearnCounts(t, a, map[uint16]uint32{1: 1})
	bIdx, _ := lookup(a, macB, 1)
	if a.highestL2Idx != bIdx {
		t.Fatalf("highestL2Idx = %d, want %d", a.highestL2Idx, bIdx)
	}
}

func TestSwitchLearnLimit(t *testing.T) {
	for _, act := range []uint32{0, 1} {
		sw, a := newVendorSwitch(t, chip8373)
		a.Regs[RegL2PortLimitAct] = act
		a.Regs[RegL2PortLearnLimit+4*1] = 1
		sw.Ingress(1, eth(bcast, macA, -1, 0x0806))
		out := sw.Ingress(1, eth(bcast, macB, -1, 0x0806))
		if i, _ := lookup(a, macB, 1); i >= 0 {
			t.Fatalf("act %d: learned past the port limit", act)
		}
		if forwarded := out != nil; forwarded != (act == 1) {
			t.Fatalf("act %d: over-limit frame forwarded = %v", act, forwarded)
		}
		wantLearnCounts(t, a, map[uint16]uint32{1: 1})

		// SRAM full: CAM is never allocated.
		for i := range a.L2Table {
			if !a.isL2EntryValid(i) {
				a.putL2(i, EncodeL2Unicast([6]byte{0x02, 0x10, 0, 0, byte(i >> 8), byte(i)}, 1, 5, true, 7))
			}
		}
		out = sw.Ingress(2, eth(bcast, macC, -1, 0x0806))
		if i, _ := lookup(a, macC, 1); i >= 0 {
			t.Fatalf("act %d: learned into a full table", act)
		}
		if forwarded := out != nil; forwarded != (act == 1) {
			t.Fatalf("act %d: frame with a full table forwarded = %v", act, forwarded)
		}
	}
}

// ipv4 builds an IPv4 header (no options) around l4.
func ipv4(dst [4]byte, proto byte, l4 ...byte) []byte {
	h := make([]byte, 20, 20+len(l4))
	h[0], h[8], h[9] = 0x45, 1, proto
	binary.BigEndian.PutUint16(h[2:4], uint16(20+len(l4)))
	copy(h[16:20], dst[:])
	return append(h, l4...)
}

func TestSwitchMulticastEntries(t *testing.T) {
	group := [6]byte{0x01, 0x00, 0x5E, 0x01, 0x02, 0x03}
	dip := [4]byte{239, 1, 2, 3}
	mcast := func(mask uint16, b uint32) [3]uint32 {
		return [3]uint32{0, uint32(mask&3)<<30 | b, uint32(mask >> 2)}
	}

	sw, a := newVendorSwitch(t, chip8373)
	a.VLANTable[1] &^= 1 << 7
	// No mask bit lands in the unicast age field (C[4:2]), so only multicast validity keeps the entry.
	l2mc := mcast(1<<2|1<<3|1<<7|cpuMask, 1<<29|1<<16|0x0100)
	l2mc[0] = 0x5E010203
	idx := writeL2(t, a, 0, l2mc)
	data := eth(group, macA, -1, 0x0800, ipv4(dip, 17, make([]byte, 8)...)...)
	if got := egressMask(sw.Ingress(1, data)); got != 0x20C {
		t.Fatalf("L2MC hit = 0x%03X, want 0x20C (entry mask within VLAN 1)", got)
	}
	if out := readL2(a, 3, 0); out&(1<<12) != 0 && out&0xFFF == idx {
		t.Fatalf("NEXT_L2UC returned multicast entry %d", idx)
	}
	if out := readL2(a, 2, 0); out&(1<<12) == 0 || out&0xFFF != idx {
		t.Fatalf("NEXT_ADDRESS = 0x%08X, want the L2MC entry at %d", out, idx)
	}
	checkL2Counters(t, a)

	// LUT_IPMC_HASH: IPv4 multicast is looked up by (SIP 0, DIP) in an L3MC entry instead.
	a.Regs[RegL2Ctrl] = 1 << 3
	if got := egressMask(sw.Ingress(1, data)); got != 0x37D {
		t.Fatalf("L3MC miss = 0x%03X, want flood 0x37D", got)
	}
	writeL2(t, a, 0, mcast(1<<5|1<<6, 1<<28|binary.BigEndian.Uint32(dip[:])&0x0FFFFFFF))
	if got := egressMask(sw.Ingress(1, data)); got != 0x060 {
		t.Fatalf("L3MC hit = 0x%03X, want 0x060", got)
	}
	// Non-01:00:5E multicast with an IPv4 payload still uses L2MC, not the DIP's L3MC entry.
	writeL2(t, a, 0, mcast(1<<4, 1<<29|1<<16|0x0300))
	nonIPMC := eth([6]byte{0x03, 0, 0, 0, 0, 0}, macA, -1, 0x0800, ipv4(dip, 17, make([]byte, 8)...)...)
	if got := egressMask(sw.Ingress(1, nonIPMC)); got != 1<<4 {
		t.Fatalf("non-01:00:5E L2MC hit = 0x%03X, want port 4", got)
	}
	checkL2Counters(t, a)

	// IGMP_PORT_CTRL trap sends reports to the CPU alone, as received; flood leaves them to the lookup.
	report := eth(group, macA, -1, 0x0800, ipv4(dip, 2, 0x16, 0, 0, 0, 239, 1, 2, 3)...)
	a.Regs[RegL2Ctrl] = 0
	a.Regs[RegIGMPPortCtrl+4*1] = 0x15
	if got := egressMask(sw.Ingress(1, report)); got != 0x20C {
		t.Fatalf("IGMP flood mode = 0x%03X, want the L2MC members 0x20C", got)
	}
	a.Regs[RegIGMPPortCtrl+4*1] = 0x2A
	if out := sw.Ingress(1, report); egressMask(out) != cpuMask || !bytes.Equal(out[0].Frame, report) {
		t.Fatalf("IGMPv2 report not trapped: %v", out)
	}
	a.Regs[RegIGMPPortCtrl+4*1] = 2 << 8 // MLDv2 trap
	mld := []byte{0x60, 0, 0, 0, 0, 16, 0, 1, 0xFE, 0x80, 15: 1, 24: 0xFF, 0x02, 39: 0x16,
		58, 0, 5, 2, 0, 0, 1, 0, 143, 0, 0, 0, 0, 0, 0, 0}
	if out := sw.Ingress(1, eth([6]byte{0x33, 0x33, 0, 0, 0, 0x16}, macA, -1, 0x86DD, mld...)); egressMask(out) != cpuMask {
		t.Fatalf("MLDv2 report not trapped: %v", out)
	}
}

// Port 9 egress feeds NIC.InjectRXFrame, which wraps it in the RX descriptor and 0x8899 tag.
func TestSwitchCPUEgressThroughNIC(t *testing.T) {
	sw, a := newVendorSwitch(t, chip8373)
	nic := NewNIC(a)
	e := egressTo(t, sw.Ingress(2, eth(bcast, macA, -1, 0x0806)), CPUPort)
	nic.InjectRXFrame(e.Frame, e.SrcPort)
	pkt := nic.rxQueue[0]
	if pkt[3] != 2 || binary.BigEndian.Uint16(pkt[20:22]) != RTLTagEtherType || binary.BigEndian.Uint16(pkt[26:28]) != 2 {
		t.Fatalf("RX descriptor/CPU tag don't carry source port 2: % X", pkt[:28])
	}
	if binary.BigEndian.Uint16(pkt[28:30]) != 0x8100 || binary.BigEndian.Uint16(pkt[30:32]) != 1 || binary.BigEndian.Uint16(pkt[32:34]) != 0x0806 {
		t.Fatalf("CPU RX frame lacks the VID 1 tag after the CPU tag: % X", pkt[28:34])
	}
}

func TestParseCPUTag(t *testing.T) {
	lacp := eth(rma(0x02), macSw, -1, 0x8809, 0x01)
	raw := append(bytes.Clone(lacp[:12]), 0x88, 0x99, 0x04, 0x00, 0x00, 0x20, 0x00, 0x02)
	raw = append(raw, lacp[12:]...)
	got, tag, ok := parseCPUTag(raw)
	if !ok || !bytes.Equal(got, lacp) || tag != (CPUTag{Flags: 0x0020, PortMask: 0x0002}) {
		t.Fatalf("parseCPUTag = %X %+v %v", got, tag, ok)
	}
	raw[18] = 0x80
	if _, tag, _ := parseCPUTag(raw); !tag.Allow || tag.PortMask != 2 {
		t.Fatalf("ALLOW not parsed: %+v", tag)
	}
	if _, _, ok := parseCPUTag(lacp); ok {
		t.Fatalf("untagged frame parsed as tagged")
	}
}

func TestSwitchLAG(t *testing.T) {
	sw, a := newVendorSwitch(t, chip8373)
	a.SetPortAttached(1, true)
	a.SetPortAttached(2, true)
	a.Regs[RegTrkMbrCtrl] = 1<<1 | 1<<2
	a.Regs[RegTrkHashCtrl] = 0x7E
	const lag = uint16(1<<1 | 1<<2)

	out := sw.Ingress(4, eth(bcast, macA, -1, 0x0806))
	if got := egressMask(out); bits.OnesCount16(got&lag) != 1 || got&^lag != 0x3FF&^lag&^(1<<4) {
		t.Fatalf("flood = 0x%03X, want one LAG member plus the other ports", got)
	}
	if got := egressMask(sw.Ingress(1, eth(bcast, macB, -1, 0x0806))); got&lag != 0 {
		t.Fatalf("flood from a member = 0x%03X, went back into the LAG", got)
	}
	if _, p := lookup(a, macB, 1); p != 1 {
		t.Fatalf("B learned on port %d, want member port 1", p)
	}
	sw.Ingress(2, eth(bcast, macB, -1, 0x0806))
	if _, p := lookup(a, macB, 1); p != 1 {
		t.Fatalf("B moved to port %d within the trunk, want it kept on port 1", p)
	}
	wantLearnCounts(t, a, map[uint16]uint32{1: 1, 4: 1})
	if out := sw.Ingress(2, eth(macB, macC, -1, 0x0800)); out != nil {
		t.Fatalf("unicast between members of one LAG egressed: %v", out)
	}

	var used uint16
	for i := range byte(32) {
		f := eth(macB, [6]byte{0x02, 0, 0, 0, 1, i}, -1, 0x0800)
		got := egressMask(sw.Ingress(4, f))
		if got != 1<<1 && got != 1<<2 {
			t.Fatalf("unicast to B = 0x%03X, want one LAG member", got)
		}
		if again := egressMask(sw.Ingress(4, f)); again != got {
			t.Fatalf("hash not deterministic: 0x%03X then 0x%03X", got, again)
		}
		used |= got
	}
	if used != lag {
		t.Fatalf("32 SMACs used members 0x%03X, want both", used)
	}

	a.SetPortAttached(1, false)
	for i := range byte(16) {
		if got := egressMask(sw.Ingress(4, eth(macB, [6]byte{0x02, 0, 0, 0, 1, i}, -1, 0x0800))); got != 1<<2 {
			t.Fatalf("link-down member: unicast to B = 0x%03X, want port 2", got)
		}
	}
	if got := egressMask(sw.CPUTX(eth(rma(0x02), macSw, -1, 0x8809), CPUTag{PortMask: lag}, true)); got != lag {
		t.Fatalf("ALLOW=0 CPU TX = 0x%03X, want both members", got)
	}
	sw.Ingress(4, eth(bcast, macB, -1, 0x0806))
	if _, p := lookup(a, macB, 1); p != 4 {
		t.Fatalf("B on port %d after moving off the trunk, want 4", p)
	}
}

func TestSwitchLAGUnevenVLAN(t *testing.T) {
	sw, a := newVendorSwitch(t, chip8373)
	a.Regs[RegTrkMbrCtrl] = 1<<1 | 1<<2
	a.Regs[RegTrkHashCtrl] = 0x7E
	a.VLANTable[5] = 1<<1 | 1<<4 | 1<<9 // port 2 isn't in VLAN 5
	for i := range byte(32) {
		src := [6]byte{0x02, 0, 0, 0, 1, i}
		if got := egressMask(sw.Ingress(4, eth(bcast, src, 5, 0x0806))); got != 1<<1|cpuMask {
			t.Fatalf("VLAN 5 flood = 0x%03X, want member port 1 and the CPU only", got)
		}
	}
}

func TestSwitchLAGHashSelectors(t *testing.T) {
	sw, a := newVendorSwitch(t, chip8373)
	a.Regs[RegTrkMbrCtrl] = 1<<1 | 1<<2
	const lag = uint16(1<<1 | 1<<2)
	sw.Ingress(1, eth(bcast, macB, -1, 0x0806))
	spread := func(sel uint32) (used uint16) {
		a.Regs[RegTrkHashCtrl] = sel
		for i := range byte(32) {
			used |= egressMask(sw.Ingress(4, eth(macB, [6]byte{0x02, 0, 0, 0, 1, i}, -1, 0x0800)))
		}
		return used
	}
	for _, c := range []struct {
		sel  uint32
		want int
	}{{0, 1}, {1 << 2, 1}, {1 << 1, 2}} {
		if got := spread(c.sel); got&^lag != 0 || bits.OnesCount16(got) != c.want {
			t.Fatalf("TRK_HASH_CTRL 0x%02X: 32 SMACs used 0x%03X, want %d member(s)", c.sel, got, c.want)
		}
	}
}

func TestSwitchRLDP(t *testing.T) {
	sw, a := newVendorSwitch(t, chip8373)
	for p := range uint8(CPUPort) {
		a.SetPortAttached(p, true)
	}
	sw.MAC = macSw
	tick := func(n int) (out []Egress) {
		for range n {
			out = append(out, sw.RLDPTick()...)
		}
		return out
	}
	if out := tick(5); out != nil {
		t.Fatalf("RLDP off sent %v", out)
	}
	a.Regs[RegRLDPCtrl] = 0x21
	a.Regs[RegRLDPTimeCtrl] = 0x07D007D0
	a.Regs[RegRLDPMagic0], a.Regs[RegRLDPMagic1] = 0xFFFFBBAA, 0xFFFFFFEE
	a.Regs[RegMSTPState] &^= 3 << 10 // port 5 disabled: probes ignore STP

	if out := tick(1); out != nil {
		t.Fatalf("probe before the 2 s period: %v", out)
	}
	probes := tick(1)
	if egressMask(probes) != 0x1FF || len(probes[3].Frame) != 60 {
		t.Fatalf("probes = %v, want one 60-byte probe per front port", probes)
	}
	if out := sw.Ingress(5, probes[3].Frame); out != nil {
		t.Fatalf("own probe forwarded: %v", out)
	}
	if got := a.Regs[RegRLDPLoopedState]; got != 1<<3|1<<5 {
		t.Fatalf("LOOPED_STATE = 0x%03X, want ports 3 and 5", got)
	}
	foreign := bytes.Clone(probes[3].Frame)
	foreign[17] ^= 1
	if out := sw.Ingress(4, foreign); out == nil || a.Regs[RegRLDPLoopedState] != 1<<3|1<<5 {
		t.Fatalf("foreign probe consumed or marked a loop: %v, 0x%03X", out, a.Regs[RegRLDPLoopedState])
	}
	tick(2)
	if got := a.Regs[RegRLDPLoopedState]; got != 1<<3|1<<5 {
		t.Fatalf("LOOPED_STATE after a period = 0x%03X, want it kept", got)
	}
	tick(2)
	if got := a.Regs[RegRLDPLoopedState]; got != 0 {
		t.Fatalf("LOOPED_STATE after a period without probes = 0x%03X, want 0", got)
	}
}

// enableRLDP turns RLDP on with a 1 s period and the magic firmware derives from AA:BB:CC:DD:EE:FF.
func enableRLDP(a *ASIC) {
	a.Regs[RegRLDPCtrl] = 0x21
	a.Regs[RegRLDPTimeCtrl] = 0x03E803E8
	a.Regs[RegRLDPMagic0], a.Regs[RegRLDPMagic1] = 0xFFFFBBAA, 0xFFFFFFEE
}

func TestSwitchRLDPLinkDownAndClones(t *testing.T) {
	swA, a := newVendorSwitch(t, chip8373)
	swB, b := newVendorSwitch(t, chip8373)
	for p := range uint8(CPUPort) {
		a.SetPortAttached(p, true)
		b.SetPortAttached(p, true)
	}
	swA.MAC, swB.MAC = macSw, macD
	enableRLDP(a)
	enableRLDP(b) // a clone: same magic, different MAC
	a.SetPortAttached(7, false)

	probes := swA.RLDPTick()
	if got := egressMask(probes); got != 0x17F {
		t.Fatalf("probes on 0x%03X, want every link-up front port (0x17F)", got)
	}
	for _, e := range probes {
		if [6]byte(e.Frame[6:12]) != macSw || tagOf(e.Frame) != -1 {
			t.Fatalf("probe on port %d: SA %X, tag %d; want switch MAC, untagged", e.Port, e.Frame[6:12], tagOf(e.Frame))
		}
	}
	// A's probe out of port 3 reaches B's port 1: B forwards it and marks nothing.
	if out := swB.Ingress(1, egressTo(t, probes, 3).Frame); out == nil {
		t.Fatalf("clone consumed a foreign probe")
	}
	swB.RLDPTick()
	if got := b.Regs[RegRLDPLoopedState]; got != 0 {
		t.Fatalf("clone LOOPED_STATE = 0x%03X, want 0", got)
	}
}
