package rtl837x

import (
	"bytes"
	"encoding/binary"
	"hash/fnv"
	"math/bits"
)

// Forwarding registers (addresses and fields from the RTL8373 SDK register map; facts only).
const (
	RegRLDPCtrl           uint16 = 0x106C // bit 0: RLDP_EN
	RegRLDPTimeCtrl       uint16 = 0x1074 // bits 15:0: check period, ms
	RegRLDPMagic0         uint16 = 0x1084
	RegRLDPMagic1         uint16 = 0x1088
	RegRLDPLoopedState    uint16 = 0x1090 // LOOPED_STATE, 1 bit/port
	RegACLActCtrl         uint16 = 0x4848 // + 4*rule; bit 5: FWD
	RegVLANPortAFT        uint16 = 0x4E10 // accepted frame type, 2 bits/port: 0 all, 1 tagged, 2 untagged/priority
	RegVLANCtrl           uint16 = 0x4E14 // bit 2: CVLAN_FILTER
	RegVLANPortIgrFltr    uint16 = 0x4E18 // ingress filter, 1 bit/port
	RegVLANPortPVID       uint16 = 0x4E1C // + 4*(port>>1); even ports bits 11:0, odd ports 23:12
	RegRMACtrl00          uint16 = 0x4ECC // RMA_OP_CTRL_xx, action in bits 5:4
	RegRMACtrlCDP         uint16 = 0x4F10
	RegRMACtrlCSSTP       uint16 = 0x4F14
	RegRMACtrlLLDP        uint16 = 0x4F18
	RegRMACfg             uint16 = 0x4F1C // bit 3: LLDP_EN
	RegTrkMbrCtrl         uint16 = 0x4F38 // TRK_MBR_CTRL + 4*group (4 groups), member chip ports
	RegTrkHashCtrl        uint16 = 0x4F48 // TRK_HASH_CTRL + 4*group, bits 6:0: SPA SMAC DMAC SIP DIP SPORT DPORT
	RegL2PortLimitAct     uint16 = 0x4F80 // bit 0: over-limit frames are forwarded (RP; the SDK maps 1 to drop)
	RegPortIsolation      uint16 = 0x50C0 // + 4*port, allowed egress ports
	RegIGMPPortCtrl       uint16 = 0x52A0 // + 4*port, 2-bit ops: IGMPv1/v2/v3 at 0/2/4, MLDv1/v2 at 6/8
	RegMSTPState          uint16 = 0x5310 // MSTI 0, 2 bits/port
	RegL2Ctrl             uint16 = 0x5350 // bit 3: LUT_IPMC_HASH (IPv4 multicast looked up by DIP)
	RegL2AgeCtrl          uint16 = 0x5354 // bits 15:0: AGE_UNIT
	RegL2PortAgeCtrl      uint16 = 0x5358 // DIS_AGE, 1 bit/port
	RegL2UnknUCFloodMsk   uint16 = 0x5360
	RegL2UnknMCFloodMsk   uint16 = 0x5364
	RegIPv4UnknMCFloodMsk uint16 = 0x5368
	RegIPv6UnknMCFloodMsk uint16 = 0x536C
	RegL2BCFloodMsk       uint16 = 0x5370
	RegL2PortLearnLimit   uint16 = 0x5384 // + 4*port
)

const (
	stpLearning   = 2 // RegMSTPState: 0 disabled, 1 blocking, 2 learning, 3 forwarding
	stpForwarding = 3

	rmaForward      = 0 // RMA_OP_CTRL actions
	rmaTrap         = 1
	rmaDrop         = 2
	rmaForwardNoCPU = 3

	igmpTrap = 2 // IGMP_PORT_CTRL: 0 ASIC (snooping engine, not modelled), 1 flood, 2 trap, 3 drop
	igmpDrop = 3

	aclRuleLACP = 58     // vendor ACL rule trapping DA 01:80:C2:00:00:02 + EtherType 0x8809 [PROBE]
	cpuTagKeep  = 1 << 7 // CPU TX flags: KEEP
	cpuMask     = uint16(1) << CPUPort
	allPorts    = uint16(0x3FF)
	frontPorts  = allPorts &^ cpuMask

	trkGroups = 4
	rldpProto = 0x03 // RLDP protocol byte after EtherType 0x8899 [assumed]
)

var (
	bpduDA  = []byte{0x01, 0x80, 0xC2, 0x00, 0x00, 0x00}
	cdpDA   = []byte{0x01, 0x00, 0x0C, 0xCC, 0xCC, 0xCC}
	csstpDA = []byte{0x01, 0x00, 0x0C, 0xCC, 0xCC, 0xCD}
	bcastDA = []byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}
	ipv4MC  = []byte{0x01, 0x00, 0x5E} // IPv4-mapped multicast DA prefix
)

// CPUTag is the 0x8899 protocol-4 tag on CPU TX: 88 99 | 04 | reason | flags | port word, big-endian [K][RP].
type CPUTag struct {
	Flags    uint16 // EFID_EN[15] EFID[14:12] PRI_EN[11] PRI[10:8] KEEP[7] VSEL[6] LEARN_DIS[5] VIDX[4:0]
	PortMask uint16 // port word bits 14:0
	Allow    bool   // port word bit 15: look up within PortMask instead of sending to exactly PortMask
}

// parseCPUTag splits a CPU TX frame into its Ethernet frame and 0x8899 tag, if it carries one.
func parseCPUTag(raw []byte) (eth []byte, tag CPUTag, ok bool) {
	if len(raw) < 22 || binary.BigEndian.Uint16(raw[12:14]) != RTLTagEtherType || raw[14] != RTLTagVersion {
		return raw, CPUTag{}, false
	}
	pw := binary.BigEndian.Uint16(raw[18:20])
	tag = CPUTag{Flags: binary.BigEndian.Uint16(raw[16:18]), PortMask: pw & 0x7FFF, Allow: pw&0x8000 != 0}
	return append(raw[:12:12], raw[20:]...), tag, true
}

// formatCPUTaggedFrame inserts a 0x8899 v4 tag (reason 0) after eth's MAC addresses.
func formatCPUTaggedFrame(eth []byte, flags, portWord uint16) []byte {
	if len(eth) < 12 {
		return eth
	}
	out := make([]byte, len(eth)+8)
	copy(out, eth[:12])
	binary.BigEndian.PutUint16(out[12:14], RTLTagEtherType)
	out[14] = RTLTagVersion
	binary.BigEndian.PutUint16(out[16:18], flags)
	binary.BigEndian.PutUint16(out[18:20], portWord)
	copy(out[20:], eth[12:])
	return out
}

// Egress is one frame leaving the switch on chip port Port. CPUPort frames go to
// NIC.InjectRXFrame(Frame, SrcPort), which adds the RX descriptor and 0x8899 tag.
type Egress struct {
	Port    uint8
	SrcPort uint8
	Frame   []byte // as on the wire: 802.1Q-tagged or not
}

// Switch is the RTL837x forwarding engine; all forwarding state lives in the ASIC's registers and tables.
// It reads Regs directly (ReadReg hooks take the NIC lock) and must run serialised with the CPU.
type Switch struct {
	MAC       [6]byte // switch MAC: RLDP probe SA
	asic      *ASIC
	ageTicks  uint32 // AgeTick calls since the last aging pass
	rldpTicks uint32 // RLDPTick calls since the last probe round
	rldpSeen  uint16 // ports that received an own probe this period
}

// NewSwitch creates a forwarding engine over asic's tables and registers.
func NewSwitch(asic *ASIC) *Switch {
	return &Switch{asic: asic}
}

// Reset clears volatile forwarding-engine timer and RLDP loop-detection state.
func (s *Switch) Reset() {
	s.ageTicks = 0
	s.rldpTicks = 0
	s.rldpSeen = 0
}

// frame is a parsed Ethernet frame; tagged includes priority tags (VID 0).
type frame struct {
	raw    []byte
	tagged bool
	tci    uint16
	etype  uint16 // EtherType after any 802.1Q tag
	body   []byte // EtherType onwards, after any 802.1Q tag
}

func parseFrame(raw []byte) (frame, bool) {
	if len(raw) < 14 {
		return frame{}, false
	}
	f := frame{raw: raw, body: raw[12:]}
	if binary.BigEndian.Uint16(raw[12:14]) == 0x8100 {
		if len(raw) < 18 {
			return frame{}, false
		}
		f.tagged, f.tci, f.body = true, binary.BigEndian.Uint16(raw[14:16]), raw[16:]
	}
	f.etype = binary.BigEndian.Uint16(f.body)
	return f, true
}

func (f *frame) dst() []byte { return f.raw[0:6] }
func (f *frame) src() []byte { return f.raw[6:12] }

// encode rebuilds f untagged or tagged with vid, keeping the ingress PCP/DEI, padded to 60 bytes like the MAC.
func (f *frame) encode(tagged bool, vid uint16) []byte {
	out := make([]byte, 0, len(f.body)+16)
	out = append(out, f.raw[:12]...)
	if tagged {
		out = binary.BigEndian.AppendUint16(out, 0x8100)
		out = binary.BigEndian.AppendUint16(out, f.tci&0xF000|vid)
	}
	out = append(out, f.body...)
	if len(out) < 60 {
		out = append(out, make([]byte, 60-len(out))...)
	}
	return out
}

func (s *Switch) reg(r uint16) uint32 { return s.asic.Regs[r] }

func (s *Switch) ports() uint16 { return ChipPortMask(s.asic.Regs[RegModelNameInfo]) }

func (s *Switch) activePorts() uint16 { return s.ports() & s.asic.AdminEnabledMask() }

func (s *Switch) vlan(vid uint16) (members, untag uint16) {
	v := s.asic.VLANTable[vid&0x0FFF]
	return uint16(v & 0x3FF), uint16(v>>10) & 0x3FF
}

// stpState reads MSTI 0; the CPU always forwards (firmware leaves its bits 00) [PROBE].
func (s *Switch) stpState(p uint8) uint32 {
	if p == CPUPort {
		return stpForwarding
	}
	return s.reg(RegMSTPState) >> (2 * p) & 3
}

func (s *Switch) forwardingMask() uint16 {
	m := cpuMask
	for q := range uint8(CPUPort) {
		if s.stpState(q) == stpForwarding {
			m |= 1 << q
		}
	}
	return m
}

// Ingress switches a frame received on a front chip port and returns the frames that leave the switch.
func (s *Switch) Ingress(port uint8, raw []byte) []Egress {
	f, ok := parseFrame(raw)
	if !ok || port == CPUPort || s.activePorts()>>port&1 == 0 {
		return nil
	}
	s.asic.CountRX(port, raw)
	if s.rldpReceive(port, &f) {
		return nil
	}
	st := s.stpState(port)
	if st != stpForwarding {
		// Only BPDUs get past a port that isn't forwarding; LACP and the rest drop [RP measured][RS].
		if bytes.Equal(f.dst(), bpduDA) {
			return s.trap(&f, port)
		}
		if st != stpLearning {
			return nil
		}
	}
	limit := allPorts
	if st == stpForwarding {
		switch s.rmaAction(&f) {
		case rmaTrap:
			return s.trap(&f, port)
		case rmaDrop:
			return nil
		case rmaForwardNoCPU:
			limit &^= cpuMask
		}
	}
	vid, ok := s.classify(port, &f, true)
	if !ok || !s.learn(port, &f, vid) || st == stpLearning {
		return nil
	}
	return s.forward(port, &f, vid, limit, false)
}

// CPUTX switches a CPU TX frame; hasTag says the NIC stripped a 0x8899 tag. ALLOW=0 goes to exactly PortMask,
// unfiltered. ALLOW=1 and untagged frames enter on port 9 with no learning, ingress filter or isolation [RS];
// firmware never sets port 9's isolation mask [PROBE]. EFID, PRI, VSEL and LEARN_DIS are ignored.
func (s *Switch) CPUTX(raw []byte, tag CPUTag, hasTag bool) []Egress {
	f, ok := parseFrame(raw)
	if !ok {
		return nil
	}
	s.asic.CountRX(CPUPort, raw)
	keep := hasTag && tag.Flags&cpuTagKeep != 0
	if hasTag && !tag.Allow {
		vid, _ := s.frameVID(CPUPort, &f)
		return s.emit(&f, vid, tag.PortMask&s.activePorts()&^cpuMask, CPUPort, keep)
	}
	vid, ok := s.classify(CPUPort, &f, false)
	if !ok {
		return nil
	}
	limit := allPorts
	if hasTag {
		limit = tag.PortMask
	}
	return s.forward(CPUPort, &f, vid, limit, keep)
}

// AgeTick is one tick of the emulated 1 Hz clock (SoC.StepBatch). Every AGE_UNIT ticks, dynamic entries on
// ports without DIS_AGE lose an age step and die at 0 (assumed Realtek convention; AGE_UNIT 0 disables aging).
func (s *Switch) AgeTick() {
	unit := s.reg(RegL2AgeCtrl) & 0xFFFF
	if unit == 0 {
		return
	}
	if s.ageTicks++; s.ageTicks < unit {
		return
	}
	s.ageTicks = 0
	a := s.asic
	for i := range a.highestL2Idx + 1 {
		rec := a.L2Table[i]
		if p, ok := l2LearnPort(rec); ok && s.reg(RegL2PortAgeCtrl)>>p&1 == 0 {
			rec[2] -= 1 << 2
			a.putL2(i, rec)
		}
	}
}

// trap sends a frame to the CPU alone, in its ingress tag format [RP measured][RS].
func (s *Switch) trap(f *frame, p uint8) []Egress {
	return []Egress{{Port: CPUPort, SrcPort: p, Frame: bytes.Clone(f.raw)}}
}

// rmaReg maps 01:80:C2:00:00:xx to its RMA_OP_CTRL register [SDK dal_rtl8373_asicRma_set].
func rmaReg(xx byte) (uint16, bool) {
	var n uint16
	switch {
	case xx <= 0x03:
		n = uint16(xx)
	case xx == 0x08:
		n = 0x05
	case xx == 0x0D:
		n = 0x06
	case xx == 0x0E:
		n = 0x07
	case xx <= 0x0F:
		n = 0x04
	case xx <= 0x12:
		n = 0x08 + uint16(xx-0x10)
	case xx == 0x18:
		n = 0x0C
	case xx == 0x1A:
		n = 0x0D
	case xx <= 0x1F:
		n = 0x0B
	case xx <= 0x21:
		n = 0x0E + uint16(xx-0x20)
	case xx <= 0x2F:
		n = 0x10
	default:
		return 0, false
	}
	return RegRMACtrl00 + 4*n, true
}

// rmaAction returns the RMA_OP_CTRL action (bits 5:4) for a reserved-multicast destination.
func (s *Switch) rmaAction(f *frame) uint32 {
	dst := f.dst()
	var r uint16
	switch {
	case bytes.Equal(dst[:5], bpduDA[:5]):
		// Vendor firmware traps LACP with ACL rule 58 and never writes RMA2 [PROBE]; ACL isn't modelled otherwise.
		if dst[5] == 0x02 && f.etype == 0x8809 && s.reg(RegACLActCtrl+4*aclRuleLACP)&(1<<5) != 0 {
			return rmaTrap
		}
		n, ok := rmaReg(dst[5])
		if !ok {
			return rmaForward
		}
		r = n
		if f.etype == 0x88CC && s.reg(RegRMACfg)&(1<<3) != 0 {
			r = RegRMACtrlLLDP // LLDP_EN: LLDP picked by EtherType (assumed)
		}
	case bytes.Equal(dst, cdpDA):
		r = RegRMACtrlCDP
	case bytes.Equal(dst, csstpDA):
		r = RegRMACtrlCSSTP
	default:
		return rmaForward
	}
	return s.reg(r) >> 4 & 3
}

// frameVID classifies the VID: a tag's nonzero VID, else the port's PVID [SDK][RP][PROBE: boot ARP has VID 0].
func (s *Switch) frameVID(p uint8, f *frame) (vid uint16, tagged bool) {
	if f.tagged && f.tci&0x0FFF != 0 {
		return f.tci & 0x0FFF, true
	}
	return uint16(s.reg(RegVLANPortPVID+4*uint16(p>>1))>>(12*(p&1))) & 0x0FFF, false
}

// classify picks the VID and applies the accepted frame type and, with filter, the ingress filter.
func (s *Switch) classify(p uint8, f *frame, filter bool) (uint16, bool) {
	vid, tagged := s.frameVID(p, f)
	switch s.reg(RegVLANPortAFT) >> (2 * p) & 3 {
	case 1:
		if !tagged {
			return 0, false
		}
	case 2:
		if tagged {
			return 0, false
		}
	}
	if filter && s.reg(RegVLANCtrl)&(1<<2) != 0 && s.reg(RegVLANPortIgrFltr)>>p&1 != 0 {
		if members, _ := s.vlan(vid); members>>p&1 == 0 {
			return 0, false
		}
	}
	return vid, true
}

// learn upserts (SA, VID) -> p with age 7, never over a static entry [RS] and never for the switch's
// own MAC (so a looped CPU frame can't hijack unicast traffic away from CPUPort). It returns false when
// the port's learn limit or a full SRAM makes RegL2PortLimitAct drop the frame [RP].
func (s *Switch) learn(p uint8, f *frame, vid uint16) bool {
	sa := [6]byte(f.src())
	if sa[0]&1 != 0 || sa == [6]byte{} || sa == s.MAC {
		return true
	}
	a := s.asic
	rec := EncodeL2Unicast(sa, vid, p, false, 7)
	idx := a.findL2(rec[0], rec[1])
	if idx >= 0 {
		old := a.L2Table[idx]
		if l2KindOf(old) != l2Unicast || (old[2]>>16)&1 != 0 {
			return true
		}
		if q := l2EntryPort(old); q == p || s.trunkOf(q)>>p&1 != 0 {
			// Refresh the age; a move within one trunk keeps the entry where it is [assumed].
			a.putL2(idx, EncodeL2Unicast(sa, vid, q, false, 7))
			return true
		}
	} else {
		idx = a.freeL2Slot()
	}
	if idx < 0 || s.reg(RegL2PortLearnCnt+4*uint16(p))&0x1FFF >= s.reg(RegL2PortLearnLimit+4*uint16(p))&0x1FFF {
		return s.reg(RegL2PortLimitAct)&1 != 0
	}
	a.putL2(idx, rec) // new entry, or a station move off another port
	return true
}

// forward decides the egress set of a classified frame from p; limit is the ALLOW=1 pmask or excludes the CPU.
func (s *Switch) forward(p uint8, f *frame, vid, limit uint16, keep bool) []Egress {
	if p != CPUPort {
		if shift, ok := igmpShift(f); ok {
			switch s.reg(RegIGMPPortCtrl+4*uint16(p)) >> shift & 3 {
			case igmpTrap:
				return s.trap(f, p)
			case igmpDrop:
				return nil
			}
		}
	}
	members, _ := s.vlan(vid)
	var set, allow uint16 // allow: ports a trunk may swap its copy to
	if mask, hit := s.mcastLookup(f, vid); hit {
		set = mask & members // VLAN-scoped, L3MC included [RS measured]
		allow = set
	} else if q, hit := s.ucastLookup(f, vid); hit {
		set = 1 << q // no egress VLAN check for known unicast [RS]; an isolated destination drops below
		allow = set | members
	} else {
		// Unknown destinations, 224.0.0.0/24 included, flood. The CPU joins every flood of a VLAN it is a
		// member of: vendor flood masks exclude it, yet ARP must reach it [PROBE].
		set = members&s.floodMask(f) | members&cpuMask
		allow = set
	}
	elig := s.activePorts() & limit & s.forwardingMask() &^ (1 << p)
	if p != CPUPort {
		elig &= uint16(s.reg(RegPortIsolation + 4*uint16(p)))
	}
	return s.emit(f, vid, s.lagSelect(p, f, set, elig&allow)&elig, p, keep)
}

func (s *Switch) trunkMembers(g uint16) uint16 { return uint16(s.reg(RegTrkMbrCtrl+4*g)) & frontPorts }

// trunkOf returns the member mask of the trunk group holding p, or 0.
func (s *Switch) trunkOf(p uint8) uint16 {
	for g := range uint16(trkGroups) {
		if m := s.trunkMembers(g); m>>p&1 != 0 {
			return m
		}
	}
	return 0
}

// lagSelect sends nothing back into the ingress trunk and replaces the copies for each other trunk with
// one hash-picked member of cands, preferring link-up members [assumed: SDK gives no hash or flood rule].
// Non-trunk bits in set are left unchanged (the caller masks them with elig); trunk copies with no
// eligible member in cands are dropped.
func (s *Switch) lagSelect(p uint8, f *frame, set, cands uint16) uint16 {
	up := uint16(s.reg(RegLinksSts)) & allPorts
	for g := range uint16(trkGroups) {
		m := s.trunkMembers(g)
		switch {
		case m == 0:
		case m>>p&1 != 0:
			set &^= m
		case set&m != 0:
			c := m & cands
			if c == 0 {
				set &^= m
				continue
			}
			if c&up != 0 {
				c &= up
			}
			set = set&^m | nthBit(c, lagHash(p, f, s.reg(RegTrkHashCtrl+4*g))%uint32(bits.OnesCount16(c)))
		}
	}
	return set
}

// nthBit returns the n-th lowest set bit of m.
func nthBit(m uint16, n uint32) uint16 {
	for ; n > 0; n-- {
		m &= m - 1
	}
	return m & -m
}

// lagHash is FNV-1a over the TRK_HASH_CTRL-selected fields [assumed function; bit order per SDK field list].
func lagHash(p uint8, f *frame, sel uint32) uint32 {
	h := fnv.New32a()
	var sip, dip, sport, dport []byte
	if l3 := f.body[2:]; f.etype == 0x0800 && len(l3) >= 20 {
		sip, dip = l3[12:16], l3[16:20]
		if ihl := int(l3[0]&0x0F) * 4; (l3[9] == 6 || l3[9] == 17) && ihl >= 20 && len(l3) >= ihl+4 {
			sport, dport = l3[ihl:ihl+2], l3[ihl+2:ihl+4]
		}
	}
	for i, field := range [][]byte{{p}, f.src(), f.dst(), sip, dip, sport, dport} {
		if sel>>i&1 != 0 {
			h.Write(field)
		}
	}
	return h.Sum32()
}

// RLDPTick is one tick of the emulated 1 Hz clock. With RLDP_EN, every check period it publishes the
// ports that saw an own probe since the last round to LOOPED_STATE and sends an untagged probe out of
// every link-up front port, regardless of STP and VLAN. Probe: broadcast, SA switch MAC, 0x8899,
// proto 3, magic, tx port [assumed format].
func (s *Switch) RLDPTick() []Egress {
	if s.reg(RegRLDPCtrl)&1 == 0 {
		s.asic.Regs[RegRLDPLoopedState], s.rldpSeen, s.rldpTicks = 0, 0, 0
		return nil
	}
	period := max(1, (s.reg(RegRLDPTimeCtrl)&0xFFFF+999)/1000)
	if s.rldpTicks++; s.rldpTicks < period {
		return nil
	}
	s.rldpTicks = 0
	s.asic.Regs[RegRLDPLoopedState] = uint32(s.rldpSeen)
	s.rldpSeen = 0
	probe := append(bytes.Clone(bcastDA), s.MAC[:]...)
	probe = append(probe, 0x88, 0x99, rldpProto)
	probe = binary.BigEndian.AppendUint32(probe, s.reg(RegRLDPMagic0))
	probe = binary.BigEndian.AppendUint32(probe, s.reg(RegRLDPMagic1))
	portOff := len(probe)
	probe = append(probe, make([]byte, 60-portOff)...)
	var out []Egress
	up := s.activePorts() & uint16(s.reg(RegLinksSts))
	for q := range uint8(CPUPort) {
		if up>>q&1 == 0 {
			continue
		}
		b := bytes.Clone(probe)
		b[portOff] = q
		out = append(out, Egress{Port: q, SrcPort: CPUPort, Frame: b})
	}
	return out
}

// rldpReceive consumes an own probe (SA switch MAC, matching magic), marking the receive and transmit
// ports looped.
func (s *Switch) rldpReceive(p uint8, f *frame) bool {
	b := f.body
	if s.reg(RegRLDPCtrl)&1 == 0 || f.tagged || f.etype != RTLTagEtherType || len(b) < 12 || b[2] != rldpProto ||
		!bytes.Equal(f.src(), s.MAC[:]) ||
		binary.BigEndian.Uint32(b[3:7]) != s.reg(RegRLDPMagic0) || binary.BigEndian.Uint32(b[7:11]) != s.reg(RegRLDPMagic1) {
		return false
	}
	looped := uint16(1)<<p | (uint16(1)<<(b[11]&0x0F))&frontPorts
	s.rldpSeen |= looped
	s.asic.Regs[RegRLDPLoopedState] |= uint32(looped)
	return true
}

// ucastLookup finds a known unicast destination (IVL key MAC+VID).
func (s *Switch) ucastLookup(f *frame, vid uint16) (uint8, bool) {
	dst := [6]byte(f.dst())
	if dst[0]&1 != 0 {
		return 0, false
	}
	k := EncodeL2Unicast(dst, vid, 0, false, 0)
	rec, ok := s.lookupKind(k[0], k[1], l2Unicast)
	return l2EntryPort(rec), ok
}

// lookupKind returns the valid entry keyed (keyA, keyB) if it is of kind want.
func (s *Switch) lookupKind(keyA, keyB uint32, want l2Kind) ([3]uint32, bool) {
	a := s.asic
	if i := a.findL2(keyA, keyB); i >= 0 && l2KindOf(a.L2Table[i]) == want {
		return a.L2Table[i], true
	}
	return [3]uint32{}, false
}

// mcastLookup finds a multicast entry: IPv4 by (SIP 0, DIP) with LUT_IPMC_HASH [SDK][RS], else by (MAC, VID).
func (s *Switch) mcastLookup(f *frame, vid uint16) (uint16, bool) {
	dst := [6]byte(f.dst())
	if dst[0]&1 == 0 || bytes.Equal(dst[:], bcastDA) {
		return 0, false
	}
	want, keyA, keyB := l2Multicast, uint32(0), uint32(0)
	ipv4Mapped := f.etype == 0x0800 && len(f.body) >= 22 && bytes.Equal(dst[:3], ipv4MC)
	if s.reg(RegL2Ctrl)&(1<<3) != 0 && ipv4Mapped {
		want, keyB = l3Multicast, binary.BigEndian.Uint32(f.body[18:22])&0x0FFFFFFF|1<<28
	} else {
		k := EncodeL2Unicast(dst, vid, 0, false, 0)
		keyA, keyB = k[0], k[1]
	}
	rec, ok := s.lookupKind(keyA, keyB, want)
	return l2McastMask(rec), ok
}

// floodMask picks the unknown-destination flood mask for the frame's class [SDK].
func (s *Switch) floodMask(f *frame) uint16 {
	dst := f.dst()
	r := RegL2UnknMCFloodMsk
	switch {
	case dst[0]&1 == 0:
		r = RegL2UnknUCFloodMsk
	case bytes.Equal(dst, bcastDA):
		r = RegL2BCFloodMsk
	case f.etype == 0x0800 && bytes.Equal(dst[:3], ipv4MC):
		r = RegIPv4UnknMCFloodMsk
	case f.etype == 0x86DD && dst[0] == 0x33 && dst[1] == 0x33:
		r = RegIPv6UnknMCFloodMsk
	}
	return uint16(s.reg(r)) & allPorts
}

// emit builds one frame per port in set: untagged where the VLAN untag bit is set, else tagged with vid; KEEP
// sends it as given [SDK][RP][RS]. Only VLAN_PORT_EGR_TAG (0x6738) mode 0 is modelled; firmware sets no other [PROBE].
func (s *Switch) emit(f *frame, vid, set uint16, src uint8, keep bool) []Egress {
	if set == 0 {
		return nil
	}
	_, untag := s.vlan(vid)
	var out []Egress
	for q := range uint8(CPUPort + 1) {
		if set>>q&1 == 0 {
			continue
		}
		var b []byte
		if keep {
			b = bytes.Clone(f.raw)
		} else {
			b = f.encode(untag>>q&1 == 0, vid)
		}
		out = append(out, Egress{Port: q, SrcPort: src, Frame: b})
	}
	return out
}

// igmpShift returns the IGMP_PORT_CTRL field offset of an IGMPv1/v2/v3 (0/2/4) or MLDv1/v2 (6/8) message.
func igmpShift(f *frame) (uint, bool) {
	l3 := f.body[2:]
	switch f.etype {
	case 0x0800:
		if len(l3) < 20 || l3[9] != 2 {
			return 0, false
		}
		ihl, total := int(l3[0]&0x0F)*4, int(binary.BigEndian.Uint16(l3[2:4]))
		if ihl < 20 || len(l3) < ihl+8 {
			return 0, false
		}
		switch igmp := l3[ihl:]; igmp[0] {
		case 0x12:
			return 0, true
		case 0x16, 0x17:
			return 2, true
		case 0x22:
			return 4, true
		case 0x11: // query: v3 is 12+ bytes, v1 has a zero max-response code [RFC 3376 7.1]
			switch {
			case total-ihl >= 12:
				return 4, true
			case igmp[1] == 0:
				return 0, true
			}
			return 2, true
		}
	case 0x86DD:
		if len(l3) < 40 {
			return 0, false
		}
		next, off, end := l3[6], 40, 40+int(binary.BigEndian.Uint16(l3[4:6]))
		if next == 0 && len(l3) >= off+8 { // hop-by-hop router alert
			next, off = l3[off], off+(int(l3[off+1])+1)*8
		}
		if next != 58 || len(l3) < off+4 {
			return 0, false
		}
		switch l3[off] {
		case 131, 132:
			return 6, true
		case 143:
			return 8, true
		case 130: // query: MLDv2 is 28+ bytes [RFC 3810 8.1]
			if end-off >= 28 {
				return 8, true
			}
			return 6, true
		}
	}
	return 0, false
}
