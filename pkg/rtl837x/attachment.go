package rtl837x

import (
	"bytes"
	"sync/atomic"
)

// numChipPorts covers every chip port, CPU included (0..CPUPort).
const numChipPorts = CPUPort + 1

// MaxPortQueueDepth bounds the per-port ingress and egress queues; frames past it are dropped.
const MaxPortQueueDepth = 256

// Attachment is an external endpoint on a front chip port. RX delivers frames leaving Port without blocking.
type Attachment struct {
	Port    uint8
	RX      chan []byte
	RXDrops atomic.Uint64
}

// Attach registers an external endpoint on chip port p and brings its link up.
func (s *SoC) Attach(port uint8) *Attachment {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	att := &Attachment{Port: port, RX: make(chan []byte, MaxPortQueueDepth)}
	if int(port) < len(s.attachments) {
		s.attachments[port] = att
	}
	s.setLinkLocked(port, true)
	return att
}

// Detach removes port's attachment, if any, and brings its link down.
func (s *SoC) Detach(port uint8) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if int(port) < len(s.attachments) {
		s.attachments[port] = nil
	}
	s.setLinkLocked(port, false)
}

// setLinkLocked updates RegLinksSts (bits 9:0 LINK_STS and 25:16 MAC_LINK_STS [SDK]), RegLinksDuplex and the
// port's speed nibble in RegLinks (ports 0-7) or RegLinks89 (ports 8-9); the CPU port stays permanently up.
func (s *SoC) setLinkLocked(port uint8, up bool) {
	if port == CPUPort || port >= numChipPorts {
		return
	}
	bit := uint32(1) << port
	reg, shift, speed := RegLinks, 4*uint32(port), uint32(0x5) // 2.5G
	if port >= 8 {
		reg, shift, speed = RegLinks89, 4*uint32(port-8), 0x6 // 10G
	}
	r := s.ASIC.Regs[:]
	r[reg] &^= 0xF << shift
	if up {
		r[RegLinksSts] |= bit | bit<<16
		r[RegLinksDuplex] |= bit
		r[reg] |= speed << shift
	} else {
		r[RegLinksSts] &^= bit | bit<<16
		r[RegLinksDuplex] &^= bit
	}
}

// SetBoard overrides the SoC's front-panel to chip-port mapping.
func (s *SoC) SetBoard(b BoardProfile) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.Board = b
}

// SetPcap attaches or detaches a pcapng capture sink across all chip ports.
func (s *SoC) SetPcap(p *PcapSink) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.pcap = p
}

// IngressDrops returns the number of ingress frames dropped on chip port p due to a full queue.
func (s *SoC) IngressDrops(port uint8) uint64 {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if int(port) >= len(s.ingressDrops) {
		return 0
	}
	return s.ingressDrops[port]
}

// EgressDrops returns the number of frames dropped leaving chip port p because its attachment's RX was full.
func (s *SoC) EgressDrops(port uint8) uint64 {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if int(port) >= len(s.egressDrops) {
		return 0
	}
	return s.egressDrops[port]
}

// IngressQueueLen returns the number of frames waiting on chip port p for the next StepBatch.
func (s *SoC) IngressQueueLen(port uint8) int {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if int(port) >= len(s.ingress) {
		return 0
	}
	return len(s.ingress[port])
}

// Reg reads an ASIC register, serialised with StepBatch.
func (s *SoC) Reg(r uint16) uint32 {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.ASIC.Regs[r]
}

// SwitchMAC returns the switch's current MAC address, serialised with StepBatch.
func (s *SoC) SwitchMAC() [6]byte {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.Switch.MAC
}

// CPUMAC returns the source MAC of the most recent ARP or IPv4 frame the switch CPU transmitted.
func (s *SoC) CPUMAC() ([6]byte, bool) {
	v := s.cpuMAC.Load()
	if v == 0 {
		return [6]byte{}, false
	}
	var mac [6]byte
	for i := range mac {
		mac[i] = byte(v >> (8 * (5 - i)))
	}
	return mac, true
}

// IngressFrame queues frame as arriving on chip port p for the next StepBatch.
func (s *SoC) IngressFrame(port uint8, frame []byte) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if int(port) >= len(s.ingress) {
		return
	}
	if len(s.ingress[port]) >= MaxPortQueueDepth {
		s.ingressDrops[port]++
		return
	}
	s.ingress[port] = append(s.ingress[port], bytes.Clone(frame))
}

func (s *SoC) drainIngressLocked() {
	for p := range s.ingress {
		for _, f := range s.ingress[p] {
			s.pcap.Record(uint8(p), PcapInbound, f)
			s.routeEgressLocked(s.Switch.Ingress(uint8(p), f))
		}
		s.ingress[p] = s.ingress[p][:0]
	}
}

func isARPOrIPv4(eth []byte) bool {
	f, ok := parseFrame(eth)
	return ok && (f.etype == 0x0806 || f.etype == 0x0800)
}

func (s *SoC) handleNICTXFrame(eth []byte, tag CPUTag, hasTag bool) {
	if isARPOrIPv4(eth) {
		var v uint64
		for _, b := range eth[6:12] {
			v = v<<8 | uint64(b)
		}
		s.cpuMAC.Store(1<<48 | v) // valid bit, so an all-zero MAC still reads as known
		s.Switch.MAC = [6]byte(eth[6:12])
	}
	if s.pcap != nil {
		if hasTag {
			pw := tag.PortMask
			if tag.Allow {
				pw |= 0x8000
			}
			s.pcap.Record(CPUPort, PcapInbound, formatCPUTaggedFrame(eth, tag.Flags, pw))
		} else {
			s.pcap.Record(CPUPort, PcapInbound, eth)
		}
	}
	s.routeEgressLocked(s.Switch.CPUTX(eth, tag, hasTag))
}

func (s *SoC) routeEgressLocked(out []Egress) {
	for _, e := range out {
		if e.Port == CPUPort {
			if s.pcap != nil {
				s.pcap.Record(CPUPort, PcapOutbound, formatCPUTaggedFrame(e.Frame, 0, uint16(e.SrcPort)))
			}
			s.NIC.InjectRXFrame(e.Frame, e.SrcPort)
			continue
		}
		att := s.attachments[e.Port]
		if att == nil {
			continue
		}
		select {
		case att.RX <- e.Frame:
			s.pcap.Record(e.Port, PcapOutbound, e.Frame)
		default:
			att.RXDrops.Add(1)
			s.egressDrops[e.Port]++
		}
	}
}
