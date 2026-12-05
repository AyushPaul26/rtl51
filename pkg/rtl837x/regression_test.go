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

// The 1 Hz clock ticks once per 125 MHz / 4 cycles, on every boundary even when a multi-cycle instruction
// steps over the exact multiple, and does not touch the firmware's scratch register 0x06F4.
func TestSecondTicksOnEveryPeriodBoundary(t *testing.T) {
	s := newLoopSoC(t)
	a := s.ASIC
	a.Regs[RegL2AgeCtrl] = 1 // AGE_UNIT: one age step per second
	a.putL2(0, EncodeL2Unicast([6]byte{2, 0, 0, 0, 0, 1}, 1, 2, false, 7))
	const periods = 3
	for s.CPU.Cycles < periods*CyclesPerSecond {
		s.StepBatch(100_000)
	}
	want := 7 - uint32(s.CPU.Cycles/CyclesPerSecond)
	if got := (a.L2Table[0][2] >> 2) & 0x07; got != want {
		t.Fatalf("L2 entry age = %d after %d cycles, want %d", got, s.CPU.Cycles, want)
	}
	if got := a.Regs[RegSecCounter]; got != 0 {
		t.Fatalf("RegSecCounter = %d, want 0: only firmware writes it", got)
	}
}
