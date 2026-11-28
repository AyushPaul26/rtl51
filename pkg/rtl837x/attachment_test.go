package rtl837x

import (
	"testing"
	"time"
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

	if !up(CPUPort) || !up(16+CPUPort) {
		t.Fatalf("CPU link bit not up before any attach: 0x%08X", s.ASIC.Regs[RegLinksSts])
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
		if p < 8 && (s.ASIC.Regs[RegLinks]>>(2*p))&3 != 0 {
			t.Fatalf("port %d RegLinks bits not cleared: 0x%08X", p, s.ASIC.Regs[RegLinks])
		}
		if p == 8 && s.ASIC.Regs[RegLinks89]&0x0F != 0 {
			t.Fatalf("port 8 RegLinks89 nibble not cleared: 0x%08X", s.ASIC.Regs[RegLinks89])
		}
		s.Attach(p)
		if !up(uint(p)) || !up(16+uint(p)) {
			t.Fatalf("port %d link bit not restored by a second Attach: 0x%08X", p, s.ASIC.Regs[RegLinksSts])
		}
	}
	if (s.ASIC.Regs[RegLinks]>>(2*4))&3 != 1 || s.ASIC.Regs[RegLinks89]&0xFF != 0x66 {
		t.Fatalf("RegLinks = 0x%08X, RegLinks89 = 0x%08X", s.ASIC.Regs[RegLinks], s.ASIC.Regs[RegLinks89])
	}

	s.Detach(CPUPort)
	if !up(CPUPort) || !up(16+CPUPort) {
		t.Fatalf("Detach(CPUPort) cleared the CPU link bit: 0x%08X", s.ASIC.Regs[RegLinksSts])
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

	for range maxPortQueueDepth + 5 {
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
	for range maxPortQueueDepth {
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
