package rtl837x

import "testing"

const (
	tblExec  = 0x01
	tblWrite = 0x02
)

func tblCmd(entry, tblType uint32, write bool) uint32 {
	cmd := (entry << 16) | (tblType << 8) | tblExec
	if write {
		cmd |= tblWrite
	}
	return cmd
}

func writeL2(t *testing.T, a *ASIC, entry uint32, rec [3]uint32) uint32 {
	t.Helper()
	a.Regs[RegTblDataInA], a.Regs[RegTblDataInB], a.Regs[RegTblDataInC] = rec[0], rec[1], rec[2]
	a.WriteReg(RegTblCtrl, tblCmd(entry, 0x04, true))
	out := a.Regs[RegTblData0]
	if out&(1<<12) == 0 {
		t.Fatalf("L2 write to %d not acknowledged: RegTblData0 = 0x%08X", entry, out)
	}
	return out & 0x0FFF
}

// readL2 issues an L2 read with the given LUT read method and returns RegTblData0.
func readL2(a *ASIC, method, entry uint32) uint32 {
	a.Regs[RegTblData0] = method << 14
	a.WriteReg(RegTblCtrl, tblCmd(entry, 0x04, false))
	return a.Regs[RegTblData0]
}

func TestVLANTableWriteReadUsesDataRegisters(t *testing.T) {
	a := NewASIC(0)
	const l2Ctrl = 3 << 14 // L2 READ_MTHD left in 0x5CB0 by an earlier LUT access
	a.Regs[RegTblData0] = l2Ctrl
	a.Regs[RegTblDataInA] = 0x0207FFFF
	a.WriteReg(RegTblCtrl, tblCmd(1, 0x03, true))
	if got := a.VLANTable[1]; got != 0x0207FFFF {
		t.Fatalf("VLANTable[1] = 0x%08X, want 0x0207FFFF", got)
	}

	a.Regs[RegL2DataOutA] = 0
	a.WriteReg(RegTblCtrl, tblCmd(1, 0x03, false))
	if got := a.Regs[RegL2DataOutA]; got != 0x0207FFFF {
		t.Fatalf("READ_DATA0 = 0x%08X, want 0x0207FFFF", got)
	}
	if got := a.Regs[RegTblData0]; got != l2Ctrl {
		t.Fatalf("VLAN access clobbered 0x5CB0: 0x%08X, want 0x%08X", got, l2Ctrl)
	}
}

func TestL2ReadByAddressCAMAlwaysMisses(t *testing.T) {
	a := NewASIC(0)
	// Fill the SRAM slots that CAM indexes alias to under a 12-bit mask.
	for i := uint32(1); i < 64; i++ {
		mac := [6]byte{0x02, 0, 0, 0, 0, byte(i)}
		writeL2(t, a, i, EncodeL2Unicast(mac, 1, 2, false, 7))
	}
	for idx := uint32(4096); idx < 4160; idx++ {
		out := readL2(a, 1, idx)
		if out&(1<<12) != 0 {
			t.Fatalf("read of CAM index %d reported a hit: RegTblData0 = 0x%08X", idx, out)
		}
		if a.Regs[RegL2DataOutA]|a.Regs[RegL2DataOutB]|a.Regs[RegL2DataOutC] != 0 {
			t.Fatalf("read of CAM index %d returned data", idx)
		}
	}
}

func TestL2EntryFieldIs13Bits(t *testing.T) {
	a := NewASIC(0)
	rec := EncodeL2Unicast([6]byte{0x02, 0, 0, 0, 0, 0x05}, 1, 2, false, 7)
	writeL2(t, a, 5, rec)
	// Bit 29 lies outside TBL_ADDR (28:16) and must be ignored.
	out := readL2(a, 1, 0x2000|5)
	if out&(1<<12) == 0 || out&0x0FFF != 5 {
		t.Fatalf("read of entry 0x2005 = 0x%08X, want hit at 5", out)
	}
}

func TestL2WriteToCAMLandsInSRAM(t *testing.T) {
	a := NewASIC(0)
	for i, entry := range []uint32{4096, 4159} {
		rec := EncodeL2Unicast([6]byte{0x02, 0, 0, 0, 0x10, byte(i)}, 1, 2, false, 7)
		idx := writeL2(t, a, entry, rec)
		if a.L2Table[idx] != rec {
			t.Fatalf("CAM write %d: L2Table[%d] = %08X, want %08X", entry, idx, a.L2Table[idx], rec)
		}
		if got := a.Regs[RegL2LearnCnt]; got != uint32(i+1) {
			t.Fatalf("CAM write %d: RegL2LearnCnt = %d, want %d", entry, got, i+1)
		}
		if out := readL2(a, 1, entry); out&(1<<12) != 0 {
			t.Fatalf("CAM index %d readable after write: RegTblData0 = 0x%08X", entry, out)
		}
	}
}

// The firmware's NEXT_L2UC walk restarts at (index+1) and stops once the returned index drops below it.
func TestL2NextAddressWrapsAtEndOfTable(t *testing.T) {
	a := NewASIC(0)
	for _, idx := range []uint32{5, 300} {
		mac := [6]byte{0x02, 0, 0, 0, byte(idx >> 8), byte(idx)}
		writeL2(t, a, idx, EncodeL2Unicast(mac, 1, 2, false, 7))
	}
	for _, method := range []uint32{2, 3} {
		var walked []uint32
		start := uint32(0)
		for range 10 {
			out := readL2(a, method, start)
			if out&(1<<12) == 0 {
				t.Fatalf("method %d: unexpected miss from %d", method, start)
			}
			idx := out & 0x0FFF
			if idx < start {
				break
			}
			walked = append(walked, idx)
			start = idx + 1
		}
		if len(walked) != 2 || walked[0] != 5 || walked[1] != 300 {
			t.Fatalf("method %d: walk = %v, want [5 300]", method, walked)
		}
		if start != 301 {
			t.Fatalf("method %d: walk ended at %d, want 301", method, start)
		}
	}
	// A start inside CAM wraps to the first valid SRAM entry.
	if out := readL2(a, 3, 4096); out&(1<<12) == 0 || out&0x0FFF != 5 {
		t.Fatalf("NEXT_L2UC from 4096 = 0x%08X, want hit at 5", out)
	}
}

// findL2's key must include the L3MC kind bit (28), or an L3MC entry can alias and overwrite an
// unrelated unicast entry whose word A and low 28 bits of word B happen to coincide.
func TestFindL2DistinguishesL3MCFromUnicastByKind(t *testing.T) {
	a := NewASIC(0)
	uc := EncodeL2Unicast([6]byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF}, 1, 2, false, 7)
	writeL2(t, a, 1, uc)

	mc := [3]uint32{uc[0], uc[1]&0x1FFFFFFF | 1<<28, 0} // same A and low 28 bits of B, bit 28 set (L3MC)
	writeL2(t, a, 2, mc)

	if a.L2Table[1] != uc {
		t.Fatalf("L3MC write at 2 clobbered the unicast entry at 1: %08X, want %08X", a.L2Table[1], uc)
	}
	if got := a.findL2(uc[0], uc[1]); got != 1 {
		t.Fatalf("findL2(unicast key) = %d, want 1", got)
	}
	if got := a.findL2(mc[0], mc[1]); got != 2 {
		t.Fatalf("findL2(L3MC key) = %d, want 2", got)
	}
}
