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

// Attach registers an external endpoint on chip port p and brings its link up (when valid and admin-enabled).
func (s *SoC) Attach(port uint8) *Attachment {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	att := &Attachment{Port: port, RX: make(chan []byte, MaxPortQueueDepth)}
	if int(port) < len(s.attachments) {
		s.attachments[port] = att
	}
	s.ASIC.SetPortAttached(port, true)
	return att
}

// Detach removes port's attachment, if any, and brings its link down.
func (s *SoC) Detach(port uint8) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if int(port) < len(s.attachments) {
		s.attachments[port] = nil
	}
	s.ASIC.SetPortAttached(port, false)
}

// SetPortSpeed configures the simulated link partner speed for chip port p.
func (s *SoC) SetPortSpeed(port uint8, speed PortSpeed) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.ASIC.SetPortPeerSpeed(port, speed)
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

// InputPending reports whether serial input or ingress frames are waiting for the next StepBatch.
func (s *SoC) InputPending() bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	for p := range s.ingress {
		if len(s.ingress[p]) > 0 {
			return true
		}
	}
	s.uartMu.Lock()
	defer s.uartMu.Unlock()
	return len(s.rxBuf) > 0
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
		if s.ingressActive(port) {
			s.ASIC.CountRXDrop(port)
		}
		return
	}
	s.ingress[port] = append(s.ingress[port], bytes.Clone(frame))
}

// ingressActive reports whether Switch.Ingress accepts frames on port: a front port the chip has
// that is not admin-disabled. Only such ports count received frames and receive drops.
func (s *SoC) ingressActive(port uint8) bool {
	return port < CPUPort && s.Switch.activePorts()>>port&1 != 0
}

func (s *SoC) drainIngressLocked() {
	for p := range s.ingress {
		for _, f := range s.ingress[p] {
			s.pcap.Record(uint8(p), PcapInbound, f)
			if _, ok := parseFrame(f); ok && s.ingressActive(uint8(p)) {
				s.ASIC.CountRX(uint8(p), f)
			}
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
	if _, ok := parseFrame(eth); ok {
		s.ASIC.CountRX(CPUPort, eth)
	}
	s.routeEgressLocked(s.Switch.CPUTX(eth, tag, hasTag))
}

func (s *SoC) routeEgressLocked(out []Egress) {
	for _, e := range out {
		if e.Port == CPUPort {
			if s.pcap != nil {
				s.pcap.Record(CPUPort, PcapOutbound, formatCPUTaggedFrame(e.Frame, 0, uint16(e.SrcPort)))
			}
			s.ASIC.CountTX(CPUPort, e.Frame)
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
			s.ASIC.CountTX(e.Port, e.Frame)
		default:
			att.RXDrops.Add(1)
			s.egressDrops[e.Port]++
			s.ASIC.CountTXDrop(e.Port)
		}
	}
}
