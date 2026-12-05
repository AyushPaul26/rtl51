package rtl837x

import (
	"testing"

	"github.com/brennoo/rtl51/pkg/mcs51"
)

func TestPowerOnLinkState(t *testing.T) {
	for _, chipID := range []uint32{chip8373, chip8372} {
		a := NewASIC(chipID)
		if got := a.Regs[RegLinksSts]; got != 0x02000200 {
			t.Fatalf("chip 0x%08X: RegLinksSts = 0x%08X, want 0x02000200", chipID, got)
		}
		if got := a.Regs[RegLinks]; got != 0 {
			t.Fatalf("chip 0x%08X: RegLinks = 0x%08X, want 0", chipID, got)
		}
		if got := a.Regs[RegLinks89]; got != linkSpeed10G<<4 {
			t.Fatalf("chip 0x%08X: RegLinks89 = 0x%08X, want 0x%08X", chipID, got, linkSpeed10G<<4)
		}
		if got := a.Regs[RegLinksDuplex]; got != 1<<CPUPort {
			t.Fatalf("chip 0x%08X: RegLinksDuplex = 0x%08X, want 0x%08X", chipID, got, uint32(1<<CPUPort))
		}
		if got := a.Regs[RegLinksPause]; got != 0 {
			t.Fatalf("chip 0x%08X: RegLinksPause = 0x%08X, want 0", chipID, got)
		}
	}

	// Absent ports 0..2 on RTL8372 never come up even after Attach + PHY writes.
	a72 := NewASIC(chip8372)
	for _, p := range []uint8{0, 1, 2} {
		a72.SetPortAttached(p, true)
		a72.writePHY(uint32(p), 7, 0x0000, 0x1200)
		a72.writePHY(uint32(p), 7, 0x0010, 0x0DE0)
		if a72.Regs[RegLinksSts]&(1<<p|1<<(16+p)) != 0 {
			t.Fatalf("RTL8372 absent port %d came up: RegLinksSts=0x%08X", p, a72.Regs[RegLinksSts])
		}
		if a72.Regs[RegLinks]&(0xF<<(4*p)) != 0 || a72.Regs[RegLinksDuplex]&(1<<p) != 0 || a72.Regs[RegLinksPause]&(1<<p|1<<(16+p)) != 0 {
			t.Fatalf("RTL8372 absent port %d polluted status regs", p)
		}
	}
}

func TestCopperPHYConfigReflection(t *testing.T) {
	a := NewASIC(chip8373)
	a.WriteReg(RegSMIPortMask, 0xFF)
	const p = uint8(1)
	a.SetPortAttached(p, true)

	checkPort := func(wantUp bool, wantSpd uint32, wantFull, wantFlow bool) {
		t.Helper()
		bit := uint32(1) << p
		up := a.Regs[RegLinksSts]&(bit|bit<<16) == (bit | bit<<16)
		if up != wantUp {
			t.Fatalf("link up = %v, want %v (RegLinksSts=0x%08X)", up, wantUp, a.Regs[RegLinksSts])
		}
		if !wantUp {
			if a.Regs[RegLinksSts]&(bit|bit<<16) != 0 || a.Regs[RegLinks]>>(4*p)&0xF != 0 || a.Regs[RegLinksDuplex]&bit != 0 || a.Regs[RegLinksPause]&(bit|bit<<16) != 0 {
				t.Fatalf("link-down port %d left stale bits: Sts=0x%08X Links=0x%08X Duplex=0x%08X Pause=0x%08X",
					p, a.Regs[RegLinksSts], a.Regs[RegLinks], a.Regs[RegLinksDuplex], a.Regs[RegLinksPause])
			}
			return
		}
		if got := (a.Regs[RegLinks] >> (4 * p)) & 0xF; got != wantSpd {
			t.Fatalf("speed nibble = 0x%X, want 0x%X", got, wantSpd)
		}
		if got := a.Regs[RegLinksDuplex]&bit != 0; got != wantFull {
			t.Fatalf("fullDuplex = %v, want %v", got, wantFull)
		}
		wantPause := uint32(0)
		if wantFlow {
			wantPause = bit | bit<<16
		}
		if got := a.Regs[RegLinksPause] & (bit | bit<<16); got != wantPause {
			t.Fatalf("pause bits = 0x%08X, want 0x%08X", got, wantPause)
		}
	}

	// Default attached copper port: 2.5G Full, flow off.
	checkPort(true, linkSpeed2500M, true, false)

	// Admin disable via MMD 31 reg 0xA610 bit 11 drops link and clears AdminEnabledMask.
	a.writePHY(uint32(p), 31, 0xA610, 0x2858)
	if a.AdminEnabledMask()>>p&1 != 0 {
		t.Fatalf("port %d still in AdminEnabledMask after power-down", p)
	}
	checkPort(false, 0, false, false)

	// Admin re-enable restores link.
	a.writePHY(uint32(p), 31, 0xA610, 0x2058)
	if a.AdminEnabledMask()>>p&1 == 0 {
		t.Fatalf("port %d missing from AdminEnabledMask after power-up", p)
	}
	checkPort(true, linkSpeed2500M, true, false)

	// AN with flow control on.
	a.writePHY(uint32(p), 7, 0x0000, 0x1200)
	a.writePHY(uint32(p), 7, 0x0020, 0x0080)
	a.writePHY(uint32(p), 31, 0xA412, 0x0200)
	a.writePHY(uint32(p), 7, 0x0010, 0x0DE0)
	checkPort(true, linkSpeed2500M, true, true)

	// Forced 10M/Half, 10M/Full, 100M/Half, 100M/Full (AN disabled clears pause status even if anAdv retains 0x0C00).
	a.writePHY(uint32(p), 7, 0x0000, 0x0000)
	a.writePHY(uint32(p), 1, 0x0000, 0x0000)
	a.writePHY(uint32(p), 31, 0xA400, 0x0000)
	checkPort(true, linkSpeed10M, false, false)

	a.writePHY(uint32(p), 31, 0xA400, 0x0100)
	checkPort(true, linkSpeed10M, true, false)

	a.writePHY(uint32(p), 1, 0x0000, 0x2000)
	a.writePHY(uint32(p), 31, 0xA400, 0x0000)
	checkPort(true, linkSpeed100M, false, false)

	a.writePHY(uint32(p), 31, 0xA400, 0x0100)
	checkPort(true, linkSpeed100M, true, false)

	// AN restricted to 1000M Full with flow off, then flow on.
	a.writePHY(uint32(p), 7, 0x0020, 0x0000)
	a.writePHY(uint32(p), 31, 0xA412, 0x0200)
	a.writePHY(uint32(p), 7, 0x0010, 0x0000)
	a.writePHY(uint32(p), 7, 0x0000, 0x1200)
	checkPort(true, linkSpeed1000M, true, false)

	a.writePHY(uint32(p), 7, 0x0010, 0x0C00)
	checkPort(true, linkSpeed1000M, true, true)

	// RTL8372 port 3 supports 5G/10GBASE-T while ports 4..7 cap at 2.5G even if 0x1180 is broadcast.
	a72 := NewASIC(chip8372)
	a72.WriteReg(RegSMIPortMask, 0xF8)
	a72.WriteReg(RegSDSModeSel, 0x034D) // SDS 0 = USXGMII (0x0D), SDS 1 = 10G (0x1A)
	a72.SetPortAttached(3, true)
	a72.SetPortAttached(4, true)
	a72.writePHY(3, 7, 0x0000, 0x1200)
	a72.writePHY(3, 7, 0x0020, 0x1180)
	a72.writePHY(4, 7, 0x0000, 0x1200)
	a72.writePHY(4, 7, 0x0020, 0x1180)
	if got := (a72.Regs[RegLinks] >> (4 * 3)) & 0xF; got != linkSpeed10G {
		t.Fatalf("RTL8372 port 3 10GBASE-T speed = 0x%X, want 0x%X", got, linkSpeed10G)
	}
	if got := (a72.Regs[RegLinks] >> (4 * 4)) & 0xF; got != linkSpeed2500M {
		t.Fatalf("RTL8372 port 4 2.5G PHY speed = 0x%X, want 0x%X", got, linkSpeed2500M)
	}
	a72.writePHY(3, 7, 0x0020, 0x0100) // 5G only
	if got := (a72.Regs[RegLinks] >> (4 * 3)) & 0xF; got != linkSpeed5G {
		t.Fatalf("RTL8372 port 3 5G speed = 0x%X, want 0x%X", got, linkSpeed5G)
	}
}

func TestSFPSerDesConfigReflection(t *testing.T) {
	// RTL8372 dual-SFP board: port 3 = SDS 0, port 8 = SDS 1, copper PHYs on 4..7 (0xF0).
	a := NewASIC(chip8372)
	a.WriteReg(RegSMIPortMask, 0xF0)
	a.WriteReg(RegSDSModeSel, sdsMode10GBaseR|sdsMode10GBaseR<<5)
	a.SetPortAttached(3, true)
	a.SetPortAttached(8, true)

	writeSDS := func(sdsID, page, reg uint32, val uint16) {
		a.WriteReg(RegSDSIndacsWD, uint32(val))
		a.WriteReg(RegSDSIndacsCmd, 0xC000|(reg<<7)|(page<<1)|sdsID)
	}

	if got := a.Regs[RegLinks] >> (4 * 3) & 0xF; got != linkSpeed10G {
		t.Fatalf("SDS 0 initial speed = 0x%X, want 10G", got)
	}
	if got := a.Regs[RegLinks89] & 0xF; got != linkSpeed10G {
		t.Fatalf("SDS 1 initial speed = 0x%X, want 10G", got)
	}

	// Disable SDS 1 (port 8), keep SDS 0 (port 3) at 10G.
	a.WriteReg(RegSDSModeSel, sdsMode10GBaseR|sdsModeOff<<5)
	if a.AdminEnabledMask()>>8&1 != 0 || a.Regs[RegLinksSts]&(1<<8|1<<24) != 0 {
		t.Fatalf("port 8 not disabled: mask=0x%03X sts=0x%08X", a.AdminEnabledMask(), a.Regs[RegLinksSts])
	}
	if a.AdminEnabledMask()>>3&1 == 0 || a.Regs[RegLinksSts]&(1<<3|1<<19) != (1<<3|1<<19) {
		t.Fatalf("port 3 unexpectedly affected: mask=0x%03X sts=0x%08X", a.AdminEnabledMask(), a.Regs[RegLinksSts])
	}

	// Switch SDS 1 through 100M/1000M/2500M/10G and toggle flow control in each mode.
	a.WriteReg(RegSDSModeSel, sdsMode10GBaseR|sdsMode100BaseFX<<5)
	writeSDS(1, 0x02, 0x04, 0x0C00)
	if got := a.Regs[RegLinks89] & 0xF; got != linkSpeed100M {
		t.Fatalf("SDS 1 100BASE-FX speed = 0x%X, want 0x%X", got, linkSpeed100M)
	}
	if a.Regs[RegLinksPause]&(1<<8|1<<24) != (1<<8 | 1<<24) {
		t.Fatalf("SDS 1 100M flow control not set: 0x%08X", a.Regs[RegLinksPause])
	}

	a.WriteReg(RegSDSModeSel, sdsMode10GBaseR|sdsMode1000BaseX<<5)
	writeSDS(1, 0x02, 0x04, 0x0180)
	if got := a.Regs[RegLinks89] & 0xF; got != linkSpeed1000M {
		t.Fatalf("SDS 1 1000BASE-X speed = 0x%X, want 0x%X", got, linkSpeed1000M)
	}
	if a.Regs[RegLinksPause]&(1<<8|1<<24) != (1<<8 | 1<<24) {
		t.Fatalf("SDS 1 1000M flow control not set: 0x%08X", a.Regs[RegLinksPause])
	}

	a.WriteReg(RegSDSModeSel, sdsMode10GBaseR|sdsMode2500BaseX<<5)
	writeSDS(1, 0x02, 0x04, 0x0000)
	if got := a.Regs[RegLinks89] & 0xF; got != linkSpeed2500M {
		t.Fatalf("SDS 1 2500BASE-X speed = 0x%X, want 0x%X", got, linkSpeed2500M)
	}
	if a.Regs[RegLinksPause]&(1<<8|1<<24) != 0 {
		t.Fatalf("SDS 1 2500M flow control not cleared: 0x%08X", a.Regs[RegLinksPause])
	}

	a.WriteReg(RegSDSModeSel, sdsMode10GBaseR|sdsMode10GBaseR<<5)
	writeSDS(1, 0x1F, 0x0B, 0x000F)
	if got := a.Regs[RegLinks89] & 0xF; got != linkSpeed10G {
		t.Fatalf("SDS 1 10GBASE-R speed = 0x%X, want 0x%X", got, linkSpeed10G)
	}
	if a.Regs[RegLinksPause]&(1<<8|1<<24) != (1<<8 | 1<<24) {
		t.Fatalf("SDS 1 10G flow control not set: 0x%08X", a.Regs[RegLinksPause])
	}

	// Disable SDS 0 (port 3).
	a.WriteReg(RegSDSModeSel, sdsModeOff|sdsMode10GBaseR<<5)
	if a.AdminEnabledMask()>>3&1 != 0 || a.Regs[RegLinksSts]&(1<<3|1<<19) != 0 {
		t.Fatalf("port 3 not disabled via SDS 0: mask=0x%03X sts=0x%08X", a.AdminEnabledMask(), a.Regs[RegLinksSts])
	}

	// On a 5GT+1SFP board (SWTG115AS), RegSMIPortMask has bit 3 set and SDS 0 is off (0x1F);
	// port 3 is a copper PHY and must remain admin-enabled.
	a5 := NewASIC(chip8372)
	a5.WriteReg(RegSMIPortMask, 0xF8)
	a5.WriteReg(RegSDSModeSel, 0x0020035F)
	a5.SetPortAttached(3, true)
	if a5.AdminEnabledMask()>>3&1 == 0 || a5.Regs[RegLinksSts]&(1<<3|1<<19) != (1<<3|1<<19) {
		t.Fatalf("RTL8372 copper port 3 disabled by unused SDS 0: mask=0x%03X sts=0x%08X", a5.AdminEnabledMask(), a5.Regs[RegLinksSts])
	}
}

func TestSFRSMIDevDecoding(t *testing.T) {
	a := NewASIC(chip8373)
	code := []byte{0x75, SFR_EXEC_GO, ExecWriteSMI, 0x75, SFR_EXEC_GO, ExecReadSMI} // MOV 0xA0, #cmd
	cpu := mcs51.NewCPU(func(pc uint16) byte { return code[pc] })
	a.AttachSFRs(cpu)
	a.SetPortAttached(2, true)

	// Firmware encodes Clause 45 MMD in SFR_SMI_DEV bits 7:3 (e.g. 0xFA -> MMD 31, 0x3A -> MMD 7).
	cpu.SetRawSFR(SFR_SMI_DEV, 0xFA) // MMD 31
	cpu.SetRawSFR(SFR_SMI_REG_H, 0xA6)
	cpu.SetRawSFR(SFR_SMI_REG_L, 0x10)
	cpu.SetRawSFR(SFR_SMI_PHYMASK, 1<<2)
	cpu.SetRawSFR(SFR_DATA_8, 0x28)
	cpu.SetRawSFR(SFR_DATA_0, 0x58)
	cpu.Step()

	if got := a.PHYRegs[(2<<24)|(31<<16)|0xA610]; got != 0x2858 {
		t.Fatalf("MMD 31 reg 0xA610 = 0x%04X, want 0x2858", got)
	}
	if a.AdminEnabledMask()>>2&1 != 0 {
		t.Fatalf("port 2 not disabled after SMI write to MMD 31 0xA610")
	}

	// Reading MMD 7 reg 0x0010 must not collide with MMD 31.
	a.PHYRegs[(2<<24)|(7<<16)|0x0010] = 0x0DE0
	cpu.SetRawSFR(SFR_SMI_DEV, 0x3A) // MMD 7
	cpu.SetRawSFR(SFR_SMI_REG_H, 0x00)
	cpu.SetRawSFR(SFR_SMI_REG_L, 0x10)
	cpu.SetRawSFR(SFR_DATA_16, 2)
	cpu.Step()
	got := uint16(cpu.RawSFR(SFR_DATA_8))<<8 | uint16(cpu.RawSFR(SFR_DATA_0))
	if got != 0x0DE0 {
		t.Fatalf("MMD 7 read = 0x%04X, want 0x0DE0", got)
	}

	// Port 8 is selected via SFR_SMI_DEV bit 0 (not stale SFR_DATA_24 bit 0) [SDK/RP].
	codePort8 := []byte{0x75, SFR_EXEC_GO, ExecWriteSMI, 0x75, SFR_EXEC_GO, ExecWriteSMI}
	cpu8 := mcs51.NewCPU(func(pc uint16) byte { return codePort8[pc] })
	a.AttachSFRs(cpu8)
	cpu8.SetRawSFR(SFR_SMI_REG_H, 0x00)
	cpu8.SetRawSFR(SFR_SMI_REG_L, 0x20)
	// Stale SFR_DATA_24=0x01 with SFR_SMI_DEV bit 0 clear must NOT write to port 8.
	cpu8.SetRawSFR(SFR_DATA_24, 0x01)
	cpu8.SetRawSFR(SFR_SMI_DEV, 0x3A) // MMD 7, port 8 bit clear
	cpu8.SetRawSFR(SFR_SMI_PHYMASK, 1<<3)
	cpu8.SetRawSFR(SFR_DATA_8, 0x12)
	cpu8.SetRawSFR(SFR_DATA_0, 0x34)
	cpu8.Step()
	if got := a.PHYRegs[(3<<24)|(7<<16)|0x0020]; got != 0x1234 {
		t.Fatalf("port 3 MMD 7 reg 0x0020 = 0x%04X, want 0x1234", got)
	}
	if got := a.PHYRegs[(8<<24)|(7<<16)|0x0020]; got != 0 {
		t.Fatalf("stale SFR_DATA_24 leaked into port 8: reg 0x0020 = 0x%04X, want 0", got)
	}
	// Setting SFR_SMI_DEV bit 0 targets port 8.
	cpu8.SetRawSFR(SFR_DATA_24, 0x00)
	cpu8.SetRawSFR(SFR_SMI_DEV, 0x3B) // MMD 7, port 8 bit set
	cpu8.SetRawSFR(SFR_SMI_PHYMASK, 0x00)
	cpu8.SetRawSFR(SFR_DATA_8, 0x56)
	cpu8.SetRawSFR(SFR_DATA_0, 0x78)
	cpu8.Step()
	if got := a.PHYRegs[(8<<24)|(7<<16)|0x0020]; got != 0x5678 {
		t.Fatalf("port 8 MMD 7 reg 0x0020 = 0x%04X, want 0x5678", got)
	}
}

func TestSimulatedPeerSpeedAndParsePortSpeed(t *testing.T) {
	valid := []struct {
		in   string
		want PortSpeed
	}{
		{"auto", SpeedAuto},
		{"10M", Speed10M},
		{"100", Speed100M},
		{"1g", Speed1000M},
		{"1000M", Speed1000M},
		{"2.5G", Speed2500M},
		{"2500m", Speed2500M},
		{"5G", Speed5G},
		{"10G", Speed10G},
		{"10000", Speed10G},
	}
	for _, tc := range valid {
		got, err := ParsePortSpeed(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("ParsePortSpeed(%q) = %v, %v; want %v", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"200M", "40G", "fast", "0"} {
		if _, err := ParsePortSpeed(bad); err == nil {
			t.Fatalf("ParsePortSpeed(%q) succeeded, want error", bad)
		}
	}

	a := NewASIC(chip8373)
	a.WriteReg(RegSMIPortMask, 0xFF)
	a.SetPortAttached(1, true)
	a.writePHY(1, 7, 0x0000, 0x1200)
	a.writePHY(1, 7, 0x0020, 0x0080)
	a.writePHY(1, 31, 0xA412, 0x0200)
	a.writePHY(1, 7, 0x0010, 0x01E0)

	// Auto port with 1000M peer negotiates 1000M Full.
	a.SetPortPeerSpeed(1, Speed1000M)
	if got := (a.Regs[RegLinks] >> 4) & 0xF; got != linkSpeed1000M {
		t.Fatalf("Auto + 1G peer speed = 0x%X, want 1000M", got)
	}

	// Restricting advertisement to 2.5G only while peer is 1G drops link (AN mismatch).
	a.writePHY(1, 31, 0xA412, 0x0000)
	a.writePHY(1, 7, 0x0010, 0x0000)
	if a.Regs[RegLinksSts]&(1<<1|1<<17) != 0 {
		t.Fatalf("AN mismatch did not drop link: RegLinksSts=0x%08X", a.Regs[RegLinksSts])
	}

	// Raising peer speed back to auto brings 2.5G link up.
	a.SetPortPeerSpeed(1, SpeedAuto)
	if got := (a.Regs[RegLinks] >> 4) & 0xF; got != linkSpeed2500M {
		t.Fatalf("2.5G + auto peer speed = 0x%X, want 2.5G", got)
	}

	// SFP port in 10G/Auto mode reflects simulated peer speed.
	a.WriteReg(RegSDSModeSel, sdsMode10GBaseR<<5)
	a.SetPortAttached(8, true)
	a.SetPortPeerSpeed(8, Speed2500M)
	if got := a.Regs[RegLinks89] & 0xF; got != linkSpeed2500M {
		t.Fatalf("SFP port 8 with 2.5G peer = 0x%X, want 2.5G", got)
	}
}

func TestSwitchAdminDisabledDropsTraffic(t *testing.T) {
	sw, a := newVendorSwitch(t, chip8373)
	sw.MAC = macSw
	for p := range uint8(CPUPort) {
		a.SetPortAttached(p, true)
	}
	a.WriteReg(RegSMIPortMask, 0xFF)
	a.Regs[RegTrkMbrCtrl] = 1<<1 | 1<<2
	a.Regs[RegTrkHashCtrl] = 0x7E
	enableRLDP(a)

	// Admin-disable port 1 via PHY power-down.
	a.writePHY(1, 31, 0xA610, 0x2858)

	// Ingress frames (normal + BPDU) on disabled port 1 are dropped and never learned.
	if out := sw.Ingress(1, eth(bcast, macA, -1, 0x0806)); out != nil {
		t.Fatalf("disabled port 1 forwarded broadcast: %v", out)
	}
	if out := sw.Ingress(1, eth(rma(0x00), macA, -1, 0x0026, 0x42, 0x42, 0x03)); out != nil {
		t.Fatalf("disabled port 1 trapped BPDU: %v", out)
	}
	if i, _ := lookup(a, macA, 1); i >= 0 {
		t.Fatalf("disabled port 1 learned MAC at slot %d", i)
	}

	// Floods from another port exclude disabled port 1.
	if got := egressMask(sw.Ingress(4, eth(bcast, macB, -1, 0x0806))); got&(1<<1) != 0 {
		t.Fatalf("broadcast egressed disabled port 1: 0x%03X", got)
	}

	// Known unicast pointing to disabled port 1 drops (and LAG selects only enabled port 2).
	a.putL2(a.freeL2Slot(), EncodeL2Unicast(macC, 1, 1, true, 7))
	if got := egressMask(sw.Ingress(4, eth(macC, macB, -1, 0x0800))); got != 1<<2 {
		t.Fatalf("LAG unicast to disabled port 1 = 0x%03X, want port 2 only", got)
	}
	a.Regs[RegTrkMbrCtrl] = 0
	if out := sw.Ingress(4, eth(macC, macB, -1, 0x0800)); out != nil {
		t.Fatalf("direct unicast egressed disabled port 1: %v", out)
	}

	// CPU TX (ALLOW=0, ALLOW=1, untagged) never egresses disabled port 1.
	if out := sw.CPUTX(eth(rma(0x02), macSw, -1, 0x8809), CPUTag{PortMask: 1 << 1}, true); out != nil {
		t.Fatalf("CPU TX ALLOW=0 egressed disabled port 1: %v", out)
	}
	if got := egressMask(sw.CPUTX(eth(bcast, macSw, -1, 0x0806), CPUTag{Allow: true, PortMask: 1<<1 | 1<<2}, true)); got != 1<<2 {
		t.Fatalf("CPU TX ALLOW=1 = 0x%03X, want port 2 only", got)
	}
	if got := egressMask(sw.CPUTX(eth(bcast, macSw, -1, 0x0806), CPUTag{}, false)); got&(1<<1) != 0 {
		t.Fatalf("untagged CPU TX egressed disabled port 1: 0x%03X", got)
	}

	// RLDP probes skip disabled port 1.
	if got := egressMask(sw.RLDPTick()); got&(1<<1) != 0 {
		t.Fatalf("RLDP probe sent on disabled port 1: 0x%03X", got)
	}

	// Re-enabling port 1 restores ingress and egress.
	a.writePHY(1, 31, 0xA610, 0x2058)
	if out := sw.Ingress(1, eth(bcast, macA, -1, 0x0806)); out == nil {
		t.Fatalf("re-enabled port 1 still dropping ingress")
	}
	if got := egressMask(sw.Ingress(4, eth(macC, macB, -1, 0x0800))); got != 1<<1 {
		t.Fatalf("unicast to re-enabled port 1 = 0x%03X, want port 1", got)
	}
}
