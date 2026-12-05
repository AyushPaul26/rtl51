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

// i2cRead reads PSE-style register reg from 7-bit slave dev (I2C_MST1_CTRL1 DEV_ADDR bits 9:3) and
// returns the data byte and the I2C_FAIL bit.
func i2cRead(a *ASIC, dev, reg uint32) (data uint32, failed bool) {
	a.Regs[RegI2CRegAddr] = reg
	a.WriteReg(RegI2CCtrl, dev<<3|1)
	return a.Regs[RegI2CData], a.Regs[RegI2CCtrl]&0x02 != 0
}

func TestI2CAnswersOnlyAtPSEAddress(t *testing.T) {
	a := NewASIC(0)
	if got, failed := i2cRead(a, 0x0D, 0x0C); failed || got != 0x91 {
		t.Fatalf("PSE device ID at 0x0D = 0x%02X (failed=%v), want 0x91", got, failed)
	}
	// SWTG124AS and ZX310S firmware poll their SFP cages at 0x50, register 0x0C.
	if got, failed := i2cRead(a, 0x50, 0x0C); !failed || got != 0xFF {
		t.Fatalf("read at 0x50 = 0x%02X (failed=%v), want 0xFF with I2C_FAIL", got, failed)
	}
	if a.Regs[RegI2CCtrl]&1 != 0 {
		t.Fatal("I2C_TRIG did not self-clear on a failed transfer")
	}
	a.Regs[RegI2CRegAddr], a.Regs[RegI2CData] = 0x14, 0x00
	a.WriteReg(RegI2CCtrl, 0x50<<3|0x04|1)
	if a.PSERegs[0x14] != 0x0F {
		t.Fatalf("write to slave 0x50 reached the PSE: PSERegs[0x14] = 0x%02X", a.PSERegs[0x14])
	}
	if _, failed := i2cRead(a, 0x0D, 0x0C); failed {
		t.Fatal("I2C_FAIL not cleared by the next good transfer")
	}
}

// i2cReadBus is i2cRead on the bus selected by SDA line sda (I2C_MST1_CTRL1 bits 12:10).
func i2cReadBus(a *ASIC, dev, sda, reg uint32) (data uint32, failed bool) {
	a.Regs[RegI2CRegAddr] = reg
	// Firmware writes back the control register as it last read it, stale I2C_FAIL included.
	a.WriteReg(RegI2CCtrl, a.Regs[RegI2CCtrl]&0x02|sda<<10|dev<<3|1)
	return a.Regs[RegI2CData], a.Regs[RegI2CCtrl]&0x02 != 0
}

func TestSFPModuleAnswersWhileItsPortIsAttached(t *testing.T) {
	a := NewASIC(0)
	const port8Bus, port3Bus = 4, 3 // SDA4 serves SerDes 1 (chip port 8), SDA3 SerDes 0 (chip port 3)

	if _, failed := i2cReadBus(a, 0x50, port8Bus, 0); !failed {
		t.Fatal("empty cage answered at 0x50")
	}
	a.SetPortAttached(8, true)
	for _, tc := range []struct {
		name     string
		dev, reg uint32
		want     uint32
	}{
		{"identifier (SFP/SFP+)", 0x50, 0, 0x03},
		{"connector (LC)", 0x50, 2, 0x07},
		{"10GBASE-SR", 0x50, 3, 0x10},
		{"nominal bit rate", 0x50, 12, 0x67},
		{"diagnostic monitoring type", 0x50, 92, 0x68},
		{"temperature MSB (35 C)", 0x51, 96, 35},
	} {
		if got, failed := i2cReadBus(a, tc.dev, port8Bus, tc.reg); failed || got != tc.want {
			t.Errorf("%s: 0x%02X[%d] = 0x%02X (failed=%v), want 0x%02X", tc.name, tc.dev, tc.reg, got, failed, tc.want)
		}
	}
	// On RTL8373 chip port 3 is a copper PHY, so its bus has no cage; other slaves stay silent.
	a.SetPortAttached(3, true)
	if _, failed := i2cReadBus(a, 0x50, port3Bus, 0); !failed {
		t.Error("copper port 3 answered as an SFP cage")
	}
	if _, failed := i2cReadBus(a, 0x52, port8Bus, 0); !failed {
		t.Error("slave 0x52 answered in the SFP cage")
	}
	if got, failed := i2cReadBus(a, 0x50, port8Bus, 0); failed || got != 0x03 {
		t.Errorf("read after a failed transfer = 0x%02X (failed=%v), want 0x03 with I2C_FAIL cleared", got, failed)
	}
	a.SetPortAttached(8, false)
	if got, failed := i2cReadBus(a, 0x50, port8Bus, 0); !failed || got != 0xFF {
		t.Errorf("read after detach = 0x%02X (failed=%v), want 0xFF with I2C_FAIL", got, failed)
	}
}

func TestSFPPageChecksums(t *testing.T) {
	sum := func(b []byte) (s byte) {
		for _, v := range b {
			s += v
		}
		return s
	}
	if sfpID[63] != sum(sfpID[:63]) || sfpID[95] != sum(sfpID[64:95]) {
		t.Errorf("A0h checksums: CC_BASE = 0x%02X (want 0x%02X), CC_EXT = 0x%02X (want 0x%02X)",
			sfpID[63], sum(sfpID[:63]), sfpID[95], sum(sfpID[64:95]))
	}
	if sfpDiag[95] != sum(sfpDiag[:95]) {
		t.Errorf("A2h checksum = 0x%02X, want 0x%02X", sfpDiag[95], sum(sfpDiag[:95]))
	}
}

func TestASICPowerOnDefaultsAndRNG(t *testing.T) {
	a := NewASIC(chip8372)
	// RTL8372 valid ports are 3..9 (ChipPortMask = 0x3F8); ports 0..2 must remain uninitialized.
	if a.Regs[RegMSTPState] != 0x000FFFC0 {
		t.Fatalf("RegMSTPState = 0x%08X, want 0x000FFFC0", a.Regs[RegMSTPState])
	}
	if a.Regs[RegL2PortLimitAct] != 1 {
		t.Fatalf("RegL2PortLimitAct = %d, want 1", a.Regs[RegL2PortLimitAct])
	}
	if a.Regs[RegL2BCFloodMsk] != 0x3F8 {
		t.Fatalf("RegL2BCFloodMsk = 0x%08X, want 0x3F8", a.Regs[RegL2BCFloodMsk])
	}
	if a.Regs[RegL2PortLearnLimit+4*0] != 0 || a.Regs[RegMACL2PortMaxLen] != 0 {
		t.Fatalf("RTL8372 invalid port 0 initialized: learnLimit=0x%X maxLen=0x%X",
			a.Regs[RegL2PortLearnLimit], a.Regs[RegMACL2PortMaxLen])
	}
	if a.Regs[RegL2PortLearnLimit+4*4] != 0x1040 {
		t.Fatalf("RegL2PortLearnLimit[4] = 0x%08X, want 0x1040", a.Regs[RegL2PortLearnLimit+4*4])
	}
	if a.Regs[RegMACL2PortMaxLen+(4<<8)] != 0x0600 {
		t.Fatalf("RegMACL2PortMaxLen[4] = 0x%08X, want 0x0600", a.Regs[RegMACL2PortMaxLen+(4<<8)])
	}
	if a.Regs[RegChipUUID] == 0 || a.Regs[RegChipLotNo] == 0 {
		t.Fatalf("expected non-zero UUID/LotNo, got 0x%08X / 0x%08X", a.Regs[RegChipUUID], a.Regs[RegChipLotNo])
	}

	// Hardware RNG refreshes RAND_NUM0/1 when RLDP_RND_EN (bit 3) is written to RegRLDPCtrl.
	r0 := a.Regs[RegRandNum0]
	a.WriteReg(RegRLDPCtrl, 1<<3)
	r1 := a.Regs[RegRandNum0]
	a.WriteReg(RegRLDPCtrl, 1<<3)
	r2 := a.Regs[RegRandNum0]
	if r1 == r0 || r2 == r1 || r1 == 0 || r2 == 0 {
		t.Fatalf("RNG did not advance: r0=0x%08X r1=0x%08X r2=0x%08X", r0, r1, r2)
	}

	// L2 miss on NEXT_L2UC must clear stale L2DataOut registers so empty-table walks terminate.
	a.Regs[RegL2DataOutA], a.Regs[RegL2DataOutB], a.Regs[RegL2DataOutC] = 1, 1<<29, 1
	out := readL2(a, 3, 0)
	if out&(1<<12) != 0 {
		t.Fatalf("empty table NEXT_L2UC hit: 0x%08X", out)
	}
	if a.Regs[RegL2DataOutA]|a.Regs[RegL2DataOutB]|a.Regs[RegL2DataOutC] != 0 {
		t.Fatalf("empty table NEXT_L2UC left stale output: %08X %08X %08X",
			a.Regs[RegL2DataOutA], a.Regs[RegL2DataOutB], a.Regs[RegL2DataOutC])
	}
}
