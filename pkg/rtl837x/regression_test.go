package rtl837x

import (
	"testing"

	"github.com/brennoo/rtl51/pkg/firmware"
)

// newLoopSoC runs "NOP; SJMP $-2", which keeps CPU.Cycles odd.
func newLoopSoC(t *testing.T) *SoC {
	t.Helper()
	raw := make([]byte, 0x80000)
	for i := range raw {
		raw[i] = 0xFF
	}
	raw[0], raw[1] = 0x00, 0x40
	copy(raw[2:], []byte{0x00, 0x80, 0xFE})
	s, err := NewSoC(raw, firmware.ImageInfo{Kind: firmware.ImageKindFullUnmanaged}, nil)
	if err != nil {
		t.Fatalf("NewSoC: %v", err)
	}
	return s
}

func TestSecCounterTicksOnEveryPeriodBoundary(t *testing.T) {
	s := newLoopSoC(t)
	const periods = 3
	for s.CPU.Cycles < periods<<secCounterShift {
		s.StepBatch(100_000)
	}
	want := uint32(s.CPU.Cycles >> secCounterShift)
	if got := s.ASIC.Regs[RegSecCounter]; got != want {
		t.Fatalf("RegSecCounter = %d after %d cycles, want %d", got, s.CPU.Cycles, want)
	}
}
