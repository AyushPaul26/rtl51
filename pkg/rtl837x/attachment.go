package rtl837x

import (
	"bytes"
	"sync/atomic"
)

// numChipPorts covers every chip port, CPU included (0..CPUPort).
const numChipPorts = CPUPort + 1

// maxPortQueueDepth bounds the per-port ingress and egress queues; frames past it are dropped.
const maxPortQueueDepth = 256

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
	att := &Attachment{Port: port, RX: make(chan []byte, maxPortQueueDepth)}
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

// setLinkLocked updates RegLinksSts (bits 9:0 LINK_STS and 25:16 MAC_LINK_STS [SDK]) and RegLinks/RegLinks89
// for a front port; the CPU port stays permanently up.
func (s *SoC) setLinkLocked(port uint8, up bool) {
	if port == CPUPort || port >= numChipPorts {
		return
	}
	bit := uint32(1) << port
	if up {
		s.ASIC.Regs[RegLinksSts] |= bit | bit<<16
	} else {
		s.ASIC.Regs[RegLinksSts] &^= bit | bit<<16
	}
	if port < 8 {
		if up {
			s.ASIC.Regs[RegLinks] |= uint32(0b01) << (2 * port)
		} else {
			s.ASIC.Regs[RegLinks] &^= uint32(0b11) << (2 * port)
		}
		return
	}
	shift := 4 * uint32(port-8) // ports 8-9 only; RegLinks89's existing default nibble is 0b0110
	if up {
		s.ASIC.Regs[RegLinks89] |= uint32(0b0110) << shift
	} else {
		s.ASIC.Regs[RegLinks89] &^= uint32(0b1111) << shift
	}
}

// IngressFrame queues frame as arriving on chip port p for the next StepBatch.
func (s *SoC) IngressFrame(port uint8, frame []byte) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if int(port) >= len(s.ingress) {
		return
	}
	if len(s.ingress[port]) >= maxPortQueueDepth {
		s.ingressDrops[port]++
		return
	}
	s.ingress[port] = append(s.ingress[port], bytes.Clone(frame))
}

func (s *SoC) drainIngressLocked() {
	for p := range s.ingress {
		for _, f := range s.ingress[p] {
			s.routeEgressLocked(s.Switch.Ingress(uint8(p), f))
		}
		s.ingress[p] = s.ingress[p][:0]
	}
}

func (s *SoC) handleNICTXFrame(eth []byte, tag CPUTag, hasTag bool) {
	s.routeEgressLocked(s.Switch.CPUTX(eth, tag, hasTag))
}

func (s *SoC) routeEgressLocked(out []Egress) {
	for _, e := range out {
		if e.Port == CPUPort {
			s.NIC.InjectRXFrame(e.Frame, e.SrcPort)
			continue
		}
		att := s.attachments[e.Port]
		if att == nil {
			continue
		}
		select {
		case att.RX <- e.Frame:
		default:
			att.RXDrops.Add(1)
		}
	}
}
