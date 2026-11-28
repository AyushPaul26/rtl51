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

func TestL2WriteOutOfRangeEntryDoesNotPanic(t *testing.T) {
	a := NewASIC(0)
	mac := [6]byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55}
	rec := EncodeL2Unicast(mac, 1, 2, false, false, 7)
	a.Regs[RegTblDataInA] = rec[0]
	a.Regs[RegTblDataInB] = rec[1]
	a.Regs[RegTblDataInC] = rec[2]

	const entry = 4100 // past the 4096-entry table
	a.WriteReg(RegTblCtrl, (entry<<16)|(0x04<<8)|0x03)

	out := a.Regs[RegTblData0]
	if out&(1<<12) == 0 {
		t.Fatalf("write not acknowledged: RegTblData0 = 0x%08X", out)
	}
	idx := int(out & 0x0FFF)
	if a.L2Table[idx] != rec {
		t.Fatalf("L2Table[%d] = %08X, want %08X", idx, a.L2Table[idx], rec)
	}
	if a.Regs[RegL2LearnCnt] != 1 {
		t.Fatalf("RegL2LearnCnt = %d, want 1", a.Regs[RegL2LearnCnt])
	}
}
