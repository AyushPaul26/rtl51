package rtl837x

import (
	"github.com/brennoo/rtl51/pkg/mcs51"
)

// Switchcore / SDS / PHY SFR addresses (from rtl837x_sfr.h).
const (
	SFR_SDS_REG     byte = 0x93
	SFR_SDS_PAGE    byte = 0x94
	SFR_EXEC_GO     byte = 0xA0
	SFR_EXEC_STATUS byte = 0xA1
	SFR_REG_ADDRH   byte = 0xA2
	SFR_REG_ADDRL   byte = 0xA3
	SFR_DATA_24     byte = 0xA4
	SFR_DATA_16     byte = 0xA5
	SFR_DATA_8      byte = 0xA6
	SFR_DATA_0      byte = 0xA7
	SFR_SMI_REG_H   byte = 0xC2
	SFR_SMI_REG_L   byte = 0xC3
	SFR_SMI_DEV     byte = 0xC4
	SFR_SMI_PHYMASK byte = 0xC5
)

// SFR_EXEC_GO command values.
const (
	ExecReadReg  byte = 1
	ExecWriteReg byte = 3
	ExecReadSDS  byte = 5
	ExecWriteSDS byte = 7
	ExecReadSMI  byte = 9
	ExecWriteSMI byte = 11
)

// Key RTL8372/RTL8373 Switchcore register addresses (from rtl8373_reg_definition.h & rtl837x_regs.h).
const (
	RegModelNameInfo  uint16 = 0x0004
	RegChipInfo       uint16 = 0x000C
	RegReset          uint16 = 0x0024
	RegGPIOOut0       uint16 = 0x003C
	RegGPIOOut1       uint16 = 0x0040
	RegGPIOIn0        uint16 = 0x0044
	RegGPIOIn1        uint16 = 0x0048
	RegTMResult       uint16 = 0x0340
	RegSDSIndacsCmd   uint16 = 0x03F8
	RegSDSIndacsRD    uint16 = 0x03FC
	RegSDSIndacsWD    uint16 = 0x0400
	RegI2CCtrl        uint16 = 0x0418
	RegI2CRegAddr     uint16 = 0x0420
	RegI2CData        uint16 = 0x0424
	RegSecCounter     uint16 = 0x06F4
	RegSecCounter2    uint16 = 0x06F8
	RegStatGet        uint16 = 0x0F60
	RegStatVHigh      uint16 = 0x0F64
	RegStatVLow       uint16 = 0x0F68
	RegL2LearnCnt     uint16 = 0x537C
	RegL2PortLearnCnt uint16 = 0x53AC // + 4*port
	RegL2FlushCtrl    uint16 = 0x53D4
	RegL2FlushMode    uint16 = 0x53DC
	RegL2FlushXID     uint16 = 0x53E0
	RegTblCtrl        uint16 = 0x5CAC
	RegTblData0       uint16 = 0x5CB0
	RegTblDataInA     uint16 = 0x5CB8
	RegTblDataInB     uint16 = 0x5CBC
	RegTblDataInC     uint16 = 0x5CC0
	RegL2DataOutA     uint16 = 0x5CCC
	RegL2DataOutB     uint16 = 0x5CD0
	RegL2DataOutC     uint16 = 0x5CD4
	RegLinksSts       uint16 = 0x63E8
	RegLinks          uint16 = 0x63F0
	RegLinks89        uint16 = 0x63F4
	RegSMICtrl        uint16 = 0x6454
	RegNICBuffSizeTX  uint16 = 0x7844
	RegNICRXBuffRX    uint16 = 0x7848
	RegNICRXCmd       uint16 = 0x784C
	RegNICTXCmd       uint16 = 0x7850
	RegNICIntSts      uint16 = 0x7854
	RegNICIntMsk      uint16 = 0x7858
	RegNICRXCtrl      uint16 = 0x785C
	RegNICTXCtrl      uint16 = 0x7860
	RegNICRXBuffData  uint16 = 0x7874
	RegCPURXCurrPkt   uint16 = 0x787C
	RegNICTXBuffAvail uint16 = 0x7880
	RegNICTXCurrPkt   uint16 = 0x7884
	RegCPUTXCurrPkt   uint16 = 0x7890
	RegBondInfo       uint16 = 0x7F60
)

// ASIC models the RTL8372/RTL8373 Switchcore registers, VLAN/L2 tables, SerDes pages, Clause 45 MDIO PHYs, and I2C PSE controller.
type ASIC struct {
	Regs      [65536]uint32
	VLANTable [4096]uint32
	L2Table   [4096][3]uint32   // hashed SRAM only; the 64 CAM slots (4096..4159) are never allocated and always miss
	SDSRegs   map[uint32]uint16 // key: (sdsID<<16) | (page<<8) | reg
	PHYRegs   map[uint32]uint16 // key: (phyID<<24) | (dev<<16) | reg
	PHYSRAM   map[uint32]uint16 // key: (phyID<<16) | sramAddr
	PSERegs   [256]byte         // 4-port IEEE 802.3af/at/bt I2C PSE controller registers (slave 0x0D, Device ID 0x91)

	highestL2Idx int // highest valid L2Table index, bounds L2 scans; maintained by putL2

	OnRegWrite  func(reg uint16, val uint32)
	OnRegRead   func(reg uint16) (uint32, bool)
	OnSoftReset func()
}

// NewASIC initializes the Switchcore register file with RTL8372/RTL8373 Rev C power-on defaults.
func NewASIC(chipID uint32) *ASIC {
	if chipID == 0 {
		chipID = 0x83730000 // RTL8373 (required by dal_rtl8373_switch_init to run rtl8373_8224_init and set CHIP_TYPE)
	}
	a := &ASIC{
		SDSRegs: make(map[uint32]uint16),
		PHYRegs: make(map[uint32]uint16),
		PHYSRAM: make(map[uint32]uint16),
	}
	a.ResetDefaults(chipID)
	return a
}

// ResetDefaults populates the initial register values required by dal_rtl8373_switch_init().
func (a *ASIC) ResetDefaults(chipID uint32) {
	clear(a.Regs[:])
	a.Regs[RegModelNameInfo] = chipID
	// RTL8373_CHIP_INFO_ADDR (0x000C): RL_VID (bits 31:28) = 2 (Rev C), RL_ID = 0x6818
	a.Regs[RegChipInfo] = 0x20006818
	// RTL8373_BOND_INFO_ADDR (0x7F60): chip_mode = 0x3
	a.Regs[RegBondInfo] = 0x00000003
	// GPIO Inputs: all high (reset button not pressed, SFP MOD_DEF0 high = no module or ready)
	a.Regs[RegGPIOIn0] = 0xFFFFFFFF
	a.Regs[RegGPIOIn1] = 0xFFFFFFFF
	// Temperature sensor (~42 C)
	a.Regs[RegTMResult] = 0x00002A00
	// Port link states: all ports 0..9 up (2.5G on 0..7, 10G on 8..9)
	a.Regs[RegLinksSts] = 0x000003FF
	a.Regs[RegLinks] = 0x55555555
	a.Regs[RegLinks89] = 0x00000066

	// Pre-populate Clause 45 PHY registers for ports 0..9:
	// - dev=1, reg=2/3 and dev=30, reg=2/3 -> 0xC849 ("Not rtl8221b and skip init flow...id = c849")
	// - dev=31, reg=0xA600 -> 0x0001 (pcs_state == 1 so RL6818_rls_lockmain doesn't spin)
	// - dev=31, reg=0xB800 -> 0x0040 (patch_rdy == 1<<6 so RL6818_pwr_on_patch doesn't spin)
	for phy := range uint32(16) {
		for _, dev := range []uint32{1, 7, 30, 31} {
			a.PHYRegs[(phy<<24)|(dev<<16)|0x0002] = 0x001C
			a.PHYRegs[(phy<<24)|(dev<<16)|0x0003] = 0xC849
		}
		a.PHYRegs[(phy<<24)|(31<<16)|0xA600] = 0x0001
		a.PHYRegs[(phy<<24)|(31<<16)|0xB800] = 0x0040
		// SerDes link status OK (SYNC_OK = bit 0, LINK_OK = bit 12)
		a.SDSRegs[(phy<<16)|(0x05<<8)|0x00] = 0x1001
		a.SDSRegs[(phy<<16)|(0x1F<<8)|0x15] = 0x0080 // RXIDLE=1, NSQ=0
	}

	// Pre-populate 4-port IEEE 802.3af/at/bt I2C PSE controller registers:
	clear(a.PSERegs[:])
	a.PSERegs[0x0C] = 0x91 // Device ID expected by POE_MSG_GET_DEV_ALIVE (0xCB86)
	a.PSERegs[0x14] = 0x0F // Port Enable mask (bits 3..0 = ports 0..3 enabled)
	a.PSERegs[0x01] = 0x4F // Port Power Good status (0x40 = Vmain OK, bits 3..0 = ports 0..3 delivering power)
	a.PSERegs[0x19] = 0x2A // PSE Type per port (2 bits/port: port 0 = BT, ports 1..3 = AT)
	a.PSERegs[0x02] = 0x14 // Supply voltage high byte (5320 = 53.20 V, read by 0xCFF5)
	a.PSERegs[0x03] = 0xC8 // Supply voltage low byte
	a.PSERegs[0x1D] = 0x14 // System voltage high byte (5320 = 53.20 V)
	a.PSERegs[0x1E] = 0xC8 // System voltage low byte
	// Per-port PD Class (0x0D..0x10): 4=AT(Class4), 3=AF(Class3), 2=AF(Class2), 0=AF(Class0)
	a.PSERegs[0x0D] = 4
	a.PSERegs[0x0E] = 3
	a.PSERegs[0x0F] = 2
	a.PSERegs[0x10] = 0
	// Per-port Voltage (0x21..0x28, in 0.01 V -> 5320 = 53.20 V) and Current (0x04..0x0B, in mA)
	portCurrents := [4]uint16{250, 150, 100, 80} // 13.30 W, 7.98 W, 5.32 W, 4.25 W
	for p, mA := range portCurrents {
		a.PSERegs[0x04+p*2] = byte(mA >> 8)
		a.PSERegs[0x05+p*2] = byte(mA)
		a.PSERegs[0x21+p*2] = 0x14
		a.PSERegs[0x22+p*2] = 0xC8
	}

	// Pre-populate L2 unicast forwarding table with the management host entry on Port 0, VLAN 1.
	clear(a.L2Table[:])
	a.highestL2Idx = 0
	a.ensureDefaultL2Entry()
}

// EncodeL2Unicast packs an RTL8373 96-bit L2 unicast LUT entry ([3]uint32 for 0x5CCC..0x5CD4).
func EncodeL2Unicast(mac [6]byte, vid uint16, port uint8, isStatic, auth bool, age uint8) [3]uint32 {
	w0 := (uint32(mac[2]) << 24) | (uint32(mac[3]) << 16) | (uint32(mac[4]) << 8) | uint32(mac[5])
	w1 := ((uint32(port) & 0x03) << 30) | (1 << 29) | ((uint32(vid) & 0x0FFF) << 16) | (uint32(mac[0]) << 8) | uint32(mac[1])
	w2 := ((uint32(age) & 0x07) << 2) | ((uint32(port) >> 2) & 0x03)
	if isStatic {
		w2 |= (1 << 16)
	}
	if auth {
		w2 |= (1 << 5)
	}
	return [3]uint32{w0, w1, w2}
}

// l2Kind classifies a LUT record [RP][RS]. Unicast and L2MC: A = MAC[2..5], B = MAC[0..1] | VID<<16 |
// valid<<29 | port/mask[1:0]<<30. Unicast C = static<<16 | age<<2 | port[3:2]; multicast C[7:0] = mask[9:2].
// L3MC: A = SIP, B[27:0] = DIP, bit 28 set and bit 29 clear.
type l2Kind uint8

const (
	l2Unicast l2Kind = iota
	l2Multicast
	l3Multicast
)

func l2KindOf(rec [3]uint32) l2Kind {
	switch {
	case (rec[1]>>28)&3 == 1:
		return l3Multicast
	case rec[1]&0x100 != 0: // MAC[0] bit 0
		return l2Multicast
	}
	return l2Unicast
}

// l2RecValid: unicast needs a key and a nonzero age or the static bit; multicast entries have no age and
// are valid on bit 29 (L2MC) or bit 28 (L3MC) [RP][RS].
func l2RecValid(rec [3]uint32) bool {
	switch l2KindOf(rec) {
	case l3Multicast:
		return true
	case l2Multicast:
		return rec[1]&(1<<29) != 0
	}
	if rec[0] == 0 && (rec[1]&0xFFFF) == 0 {
		return false
	}
	return (rec[2]>>2)&0x07 != 0 || (rec[2]>>16)&0x01 != 0
}

func l2EntryPort(rec [3]uint32) uint8 { return uint8(rec[1]>>30 | (rec[2]&0x03)<<2) }

func l2McastMask(rec [3]uint32) uint16 { return uint16(rec[1]>>30 | (rec[2]&0xFF)<<2) }

// l2LearnPort reports the port a dynamic unicast entry counts against ("auto learning number" [SDK]).
func l2LearnPort(rec [3]uint32) (uint8, bool) {
	if !l2RecValid(rec) || l2KindOf(rec) != l2Unicast || (rec[2]>>16)&0x01 != 0 {
		return 0, false
	}
	return l2EntryPort(rec), true
}

func (a *ASIC) isL2EntryValid(idx int) bool {
	return idx >= 0 && idx < len(a.L2Table) && l2RecValid(a.L2Table[idx])
}

func (a *ASIC) countL2(rec [3]uint32, delta int) {
	p, ok := l2LearnPort(rec)
	if !ok {
		return
	}
	a.Regs[RegL2LearnCnt] += uint32(delta)
	if p <= CPUPort { // 0x53AC+4*10 would be L2_TBL_FLUSH_CMD
		a.Regs[RegL2PortLearnCnt+4*uint16(p)] += uint32(delta)
	}
}

// putL2 is the only L2Table mutation: it stores rec at idx (an invalid rec frees the slot) and keeps
// highestL2Idx, RegL2LearnCnt and the per-port counts 0x53AC+4p in sync.
func (a *ASIC) putL2(idx int, rec [3]uint32) {
	if !l2RecValid(rec) {
		rec = [3]uint32{}
	}
	a.countL2(a.L2Table[idx], -1)
	a.L2Table[idx] = rec
	a.countL2(rec, 1)
	if rec != ([3]uint32{}) {
		a.highestL2Idx = max(a.highestL2Idx, idx)
	}
	for a.highestL2Idx > 0 && !a.isL2EntryValid(a.highestL2Idx) {
		a.highestL2Idx--
	}
}

// findL2 returns the valid entry whose key (word A, word B bits 28:0) matches, or -1.
func (a *ASIC) findL2(keyA, keyB uint32) int {
	for i := range a.highestL2Idx + 1 {
		if a.L2Table[i][0] == keyA && (a.L2Table[i][1]^keyB)&0x1FFFFFFF == 0 && a.isL2EntryValid(i) {
			return i
		}
	}
	return -1
}

// freeL2Slot returns the first free SRAM slot from 1, or -1 when SRAM is full (CAM is never allocated).
func (a *ASIC) freeL2Slot() int {
	for i := 1; i < len(a.L2Table); i++ {
		if !a.isL2EntryValid(i) {
			return i
		}
	}
	return -1
}

func (a *ASIC) ensureDefaultL2Entry() {
	if a.highestL2Idx == 0 && !a.isL2EntryValid(0) {
		// Seed learned management host MAC (52:54:00:12:34:56) on VLAN 1, physical switchcore Port 4 (spa=4,
		// valid across all 4/5/6/8/9/10-port RTL8372/8372N/8373 boards), age=7.
		a.putL2(0, EncodeL2Unicast([6]byte{0x52, 0x54, 0x00, 0x12, 0x34, 0x56}, 1, 4, false, false, 7))
	}
}

// flushL2 runs L2_TBL_FLUSH_CMD on the ports in pmask: dynamic unicast entries, static ones too with
// FLUSH_TYPE (0x53DC bit 2), narrowed by FLUSH_MODE 1 (VID) or 2 (FID) from 0x53E0 [SDK][RS].
func (a *ASIC) flushL2(pmask uint32) {
	mode, xid := a.Regs[RegL2FlushMode], a.Regs[RegL2FlushXID]
	for i := range a.highestL2Idx + 1 {
		rec := a.L2Table[i]
		if !l2RecValid(rec) || l2KindOf(rec) != l2Unicast || ((rec[2]>>16)&1 != 0 && mode&4 == 0) {
			continue
		}
		vid := (rec[1] >> 16) & 0x0FFF
		switch {
		case pmask>>l2EntryPort(rec)&1 == 0:
		case mode&3 == 1 && vid != xid&0x0FFF:
		case mode&3 == 2 && (a.VLANTable[vid]>>20)&0x0F != (xid>>16)&0x0F:
		default:
			a.putL2(i, [3]uint32{})
		}
	}
	a.ensureDefaultL2Entry()
}

// AttachSFRs hooks SFR_EXEC_GO (0xA0) and SFR_EXEC_STATUS (0xA1) onto the DW8051 CPU.
func (a *ASIC) AttachSFRs(cpu *mcs51.CPU) {
	cpu.SetSFRHooks(SFR_EXEC_STATUS, func(c *mcs51.CPU, addr byte) byte {
		return 0 // Always ready
	}, nil)

	cpu.SetSFRHooks(SFR_EXEC_GO, nil, func(c *mcs51.CPU, addr, cmd byte) {
		c.SetRawSFR(SFR_EXEC_GO, 0)
		c.SetRawSFR(SFR_EXEC_STATUS, 0)

		switch cmd {
		case ExecReadReg:
			regAddr := (uint16(c.RawSFR(SFR_REG_ADDRH)) << 8) | uint16(c.RawSFR(SFR_REG_ADDRL))
			val := a.ReadReg(regAddr)
			c.SetRawSFR(SFR_DATA_24, byte(val>>24))
			c.SetRawSFR(SFR_DATA_16, byte(val>>16))
			c.SetRawSFR(SFR_DATA_8, byte(val>>8))
			c.SetRawSFR(SFR_DATA_0, byte(val))

		case ExecWriteReg:
			regAddr := (uint16(c.RawSFR(SFR_REG_ADDRH)) << 8) | uint16(c.RawSFR(SFR_REG_ADDRL))
			val := (uint32(c.RawSFR(SFR_DATA_24)) << 24) |
				(uint32(c.RawSFR(SFR_DATA_16)) << 16) |
				(uint32(c.RawSFR(SFR_DATA_8)) << 8) |
				uint32(c.RawSFR(SFR_DATA_0))
			a.WriteReg(regAddr, val)

		case ExecReadSDS:
			sdsPage := uint32(c.RawSFR(SFR_SDS_PAGE))
			sdsReg := uint32(c.RawSFR(SFR_SDS_REG))
			sdsID := sdsPage & 1
			page := sdsPage >> 1
			val := a.SDSRegs[(sdsID<<16)|(page<<8)|sdsReg]
			c.SetRawSFR(SFR_DATA_8, byte(val>>8))
			c.SetRawSFR(SFR_DATA_0, byte(val))

		case ExecWriteSDS:
			sdsPage := uint32(c.RawSFR(SFR_SDS_PAGE))
			sdsReg := uint32(c.RawSFR(SFR_SDS_REG))
			sdsID := sdsPage & 1
			page := sdsPage >> 1
			val := (uint16(c.RawSFR(SFR_DATA_8)) << 8) | uint16(c.RawSFR(SFR_DATA_0))
			a.SDSRegs[(sdsID<<16)|(page<<8)|sdsReg] = val

		case ExecReadSMI:
			phyID := uint32(c.RawSFR(SFR_DATA_16)) & 0x1F
			dev := uint32(c.RawSFR(SFR_SMI_DEV)) & 0x1F
			reg := (uint32(c.RawSFR(SFR_SMI_REG_H)) << 8) | uint32(c.RawSFR(SFR_SMI_REG_L))
			val := a.readPHY(phyID, dev, reg)
			c.SetRawSFR(SFR_DATA_8, byte(val>>8))
			c.SetRawSFR(SFR_DATA_0, byte(val))

		case ExecWriteSMI:
			phyMask := uint16(c.RawSFR(SFR_SMI_PHYMASK)) | (uint16(c.RawSFR(SFR_DATA_24)&1) << 8)
			dev := uint32(c.RawSFR(SFR_SMI_DEV)) & 0x1F
			reg := (uint32(c.RawSFR(SFR_SMI_REG_H)) << 8) | uint32(c.RawSFR(SFR_SMI_REG_L))
			val := (uint16(c.RawSFR(SFR_DATA_8)) << 8) | uint16(c.RawSFR(SFR_DATA_0))
			for p := range uint32(10) {
				if (phyMask & (1 << p)) != 0 {
					a.writePHY(p, dev, reg, val)
				}
			}
		}
	})
}

func (a *ASIC) readPHY(phyID, dev, reg uint32) uint16 {
	// Handle indirect PHY SRAM reads via dev=31, reg=0xA438 (addr in 0xA436)
	if dev == 31 && reg == 0xA438 {
		sramAddr := uint32(a.PHYRegs[(phyID<<24)|(31<<16)|0xA436])
		if v, ok := a.PHYSRAM[(phyID<<16)|sramAddr]; ok {
			return v
		}
	}
	if v, ok := a.PHYRegs[(phyID<<24)|(dev<<16)|reg]; ok {
		return v
	}
	// If reading MMD30 reg 0x000D or unknown PHY ID register, return 0xC849 so rtl8221b check skips
	if reg == 0x0003 || (dev == 30 && reg == 0x0000) {
		return 0xC849
	}
	return 0
}

func (a *ASIC) writePHY(phyID, dev, reg uint32, val uint16) {
	// Handle RTL8224 top-level SDS indirect access (reg 0x03F8 = SDS_INDACS_CMD, 0x03FC = RD, 0x0400 = WD)
	if reg == uint32(RegSDSIndacsCmd) && (val&0x8000) != 0 {
		sdsID := uint32(val & 1)
		page := uint32((val >> 1) & 0x3F)
		sdsReg := uint32((val >> 7) & 0x1F)
		key := ((phyID + 2) << 16) | (sdsID << 15) | (page << 8) | sdsReg
		if (val & 0x4000) != 0 {
			wd := a.PHYRegs[(phyID<<24)|(dev<<16)|uint32(RegSDSIndacsWD)]
			a.SDSRegs[key] = wd
		} else {
			rd := a.SDSRegs[key]
			if page == 0x05 && sdsReg == 0x00 && rd == 0 {
				rd = 0x1001 // LINK_OK | SYNC_OK
			} else if page == 0x1F && sdsReg == 0x15 && rd == 0 {
				rd = 0x0080 // RXIDLE=1, NSQ=0
			}
			a.PHYRegs[(phyID<<24)|(dev<<16)|uint32(RegSDSIndacsRD)] = rd
		}
		val &^= 0x8000 // Auto-clear bit 15 (SDS_CMD execute bit)
	}

	a.PHYRegs[(phyID<<24)|(dev<<16)|reg] = val
	if dev == 31 && reg == 0xA438 {
		sramAddr := uint32(a.PHYRegs[(phyID<<24)|(31<<16)|0xA436])
		a.PHYSRAM[(phyID<<16)|sramAddr] = val
	}
	// Keep pcs_state and patch_rdy asserted
	if dev == 31 && reg == 0xB820 && (val&(1<<4)) != 0 {
		a.PHYRegs[(phyID<<24)|(31<<16)|0xB800] |= (1 << 6)
	}
}

// ReadReg reads a 32-bit Switchcore register.
func (a *ASIC) ReadReg(reg uint16) uint32 {
	if a.OnRegRead != nil {
		if v, ok := a.OnRegRead(reg); ok {
			return v
		}
	}
	if reg == RegChipInfo {
		// Always preserve RL_VID=2 (Rev C) in bits 31:28 and RL_ID=0x6818 in bits 15:0
		return (a.Regs[RegChipInfo] & 0x0FFF0000) | 0x20006818
	}
	return a.Regs[reg]
}

// WriteReg writes a 32-bit Switchcore register and executes any hardware table/reset state machines.
func (a *ASIC) WriteReg(reg uint16, val uint32) {
	a.Regs[reg] = val

	switch reg {
	case RegReset:
		// All bits in 0x0024 (RESET_SOC_BIT bit 0, RESET_NIC_BIT bit 2, etc.) are self-clearing reset triggers.
		a.Regs[RegReset] = 0
		if (val&1) != 0 && a.OnSoftReset != nil {
			a.OnSoftReset()
		}

	case RegSDSIndacsCmd:
		// Bit 15: SDS_CMD execute, Bit 14: RWOP (1=write, 0=read), Bits 11:7: reg, Bits 6:1: page, Bit 0: sds_idx
		if (val & 0x8000) != 0 {
			sdsID := val & 1
			page := (val >> 1) & 0x3F
			sdsReg := (val >> 7) & 0x1F
			key := (sdsID << 16) | (page << 8) | sdsReg
			if (val & 0x4000) != 0 {
				a.SDSRegs[key] = uint16(a.Regs[RegSDSIndacsWD])
			} else {
				a.Regs[RegSDSIndacsRD] = uint32(a.SDSRegs[key])
			}
			a.Regs[RegSDSIndacsCmd] = val &^ 0x8000
		}

	case RegI2CCtrl:
		// Bit 0: I2C_TRIG execute, Bit 2: RWOP (0=read, 1=write), RegI2CRegAddr (0x0420) = register, RegI2CData (0x0424) = data.
		if (val & 0x01) != 0 {
			regAddr := byte(a.Regs[RegI2CRegAddr])
			if (val & 0x04) != 0 {
				data := byte(a.Regs[RegI2CData])
				switch regAddr {
				case 0x14: // Port Enable mask (bits 3..0 = ports 0..3; bit 6 = write commit strobe)
					a.PSERegs[0x14] = data & 0x0F
					a.PSERegs[0x01] = 0x40 | (data & 0x0F)
				case 0x1F: // Port Reset strobe (self-clearing)
					a.PSERegs[0x1F] = 0
				default:
					a.PSERegs[regAddr] = data
				}
			} else {
				data := a.PSERegs[regAddr]
				if regAddr == 0x01 {
					data = 0x40 | (a.PSERegs[0x14] & 0x0F)
				}
				a.Regs[RegI2CData] = uint32(data)
			}
			a.Regs[RegI2CCtrl] = val &^ 1
		}

	case RegStatGet:
		// Clear busy/execute bit
		a.Regs[RegStatGet] = val &^ 1
		a.Regs[RegStatVHigh] = 0
		a.Regs[RegStatVLow] = 0

	case RegL2FlushCtrl:
		// FLUSH_ACT (bit 16) self-clears; FLUSH_PMSK is bits 9:0 (vendor firmware flushes 0x1FF/0x1F8).
		if (val & 0x10000) != 0 {
			a.flushL2(val & 0x3FF)
		}
		a.Regs[RegL2FlushCtrl] = val &^ 0x10000

	case RegTblCtrl:
		// Entry: bits 28:16, Table: bits 15:8, Cmd: bits 7:0 (bit 0 = EXEC, bit 1 = WRITE)
		if (val & 0x01) != 0 {
			entry := (val >> 16) & 0x1FFF
			tblType := (val >> 8) & 0xFF
			isWrite := (val & 0x02) != 0
			switch tblType {
			case 0x03: // TBL_VLAN
				vlanIdx := entry & 0x0FFF
				// Entry word goes in via WRITE_DATA0 (0x5CB8) and out via READ_DATA0 (0x5CCC); 0x5CB0 is L2-only.
				if isWrite {
					a.VLANTable[vlanIdx] = a.Regs[RegTblDataInA]
				} else {
					a.Regs[RegL2DataOutA] = a.VLANTable[vlanIdx]
				}
			case 0x04: // TBL_L2_UNICAST
				a.handleL2TableAccess(int(entry), isWrite)
			}
			a.Regs[RegTblCtrl] = val &^ 0x01
		}
	}

	if a.OnRegWrite != nil {
		a.OnRegWrite(reg, val)
	}
}

func (a *ASIC) handleL2TableAccess(entry int, isWrite bool) {
	readMethodBits := a.Regs[RegTblData0] & 0x0003C000
	if isWrite {
		inA := a.Regs[RegTblDataInA]
		inB := a.Regs[RegTblDataInB]
		inC := a.Regs[RegTblDataInC]
		target := a.findL2(inA, inB)
		if target < 0 {
			// entry is 13 bits wide; CAM and out-of-range slots fall back to the first free SRAM one.
			if entry >= 0 && entry < len(a.L2Table) && !a.isL2EntryValid(entry) {
				target = entry
			} else {
				target = a.freeL2Slot()
			}
		}
		if target >= 0 {
			a.putL2(target, [3]uint32{inA, inB, inC})
			a.ensureDefaultL2Entry()
			a.Regs[RegTblData0] = readMethodBits | (1 << 12) | uint32(target)
		} else {
			a.Regs[RegTblData0] = readMethodBits
		}
		return
	}

	readMethod := (a.Regs[RegTblData0] >> 14) & 0x0F
	switch readMethod {
	case 0: // LUT_READ_METHOD_MAC
		if i := a.findL2(a.Regs[RegTblDataInA], a.Regs[RegTblDataInB]); i >= 0 {
			rec := a.L2Table[i]
			a.Regs[RegL2DataOutA] = rec[0]
			a.Regs[RegL2DataOutB] = rec[1]
			a.Regs[RegL2DataOutC] = rec[2]
			a.Regs[RegTblData0] = readMethodBits | (1 << 12) | uint32(i)
			return
		}
		a.Regs[RegTblData0] = readMethodBits

	case 1: // LUT_READ_METHOD_ADDRESS
		if a.isL2EntryValid(entry) {
			rec := a.L2Table[entry]
			a.Regs[RegL2DataOutA] = rec[0]
			a.Regs[RegL2DataOutB] = rec[1]
			a.Regs[RegL2DataOutC] = rec[2]
			a.Regs[RegTblData0] = readMethodBits | (1 << 12) | uint32(entry)
		} else {
			a.Regs[RegL2DataOutA] = 0
			a.Regs[RegL2DataOutB] = 0
			a.Regs[RegL2DataOutC] = 0
			// TBL_ADDR is 12 bits, so a CAM index must not leak into the hit bit.
			a.Regs[RegTblData0] = readMethodBits | (uint32(entry) & 0x0FFF)
		}

	case 2, 3: // LUT_READ_METHOD_NEXT_ADDRESS, LUT_READ_METHOD_NEXT_L2UC
		// Wraps like HW: end-of-table is an index below start (SDK dal_rtl8373_l2_addr_next_get, vendor mac.cgi).
		// NEXT_L2UC skips multicast entries (SDK name; RS measured the L3MC skip).
		limit := a.highestL2Idx + 1
		start := entry
		if start >= limit {
			start = 0
		}
		for offset := range limit {
			idx := (start + offset) % limit
			if a.isL2EntryValid(idx) && (readMethod == 2 || l2KindOf(a.L2Table[idx]) == l2Unicast) {
				rec := a.L2Table[idx]
				a.Regs[RegL2DataOutA] = rec[0]
				a.Regs[RegL2DataOutB] = rec[1]
				a.Regs[RegL2DataOutC] = rec[2]
				a.Regs[RegTblData0] = readMethodBits | (1 << 12) | uint32(idx)
				return
			}
		}
		a.Regs[RegTblData0] = readMethodBits

	default: // Multicast / L3 table searches
		a.Regs[RegTblData0] = readMethodBits
	}
}
