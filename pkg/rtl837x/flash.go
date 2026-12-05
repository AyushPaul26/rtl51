package rtl837x

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"log"

	"github.com/brennoo/rtl51/pkg/firmware"
	"github.com/brennoo/rtl51/pkg/mcs51"
)

// RTL837x Flash Controller SFR addresses.
const (
	SFR_FLASH_EXEC        byte = 0x80 // bit 0: BUSY, bit 2: GO
	SFR_FLASH_MODEB       byte = 0x9A
	SFR_FLASH_CONF_DIV    byte = 0x9B
	SFR_FLASH_CONF_RCMD   byte = 0x9C
	SFR_FLASH_DUMMYCYCLES byte = 0x9D
	SFR_FLASH_TCONF       byte = 0x9E
	SFR_FLASH_ADDR0       byte = 0xA9
	SFR_FLASH_ADDR8       byte = 0xAA
	SFR_FLASH_ADDR16      byte = 0xAB
	SFR_FLASH_DATA0       byte = 0xAC
	SFR_FLASH_DATA8       byte = 0xAD
	SFR_FLASH_DATA16      byte = 0xAE
	SFR_FLASH_DATA24      byte = 0xAF
	SFR_FLASH_CMD_R       byte = 0xB1
	SFR_FLASH_CMD         byte = 0xB2
	SFR_FLASH_CONFIG      byte = 0xBC
)

// SPI Flash command opcodes.
const (
	SPICmdWriteStatus  byte = 0x01
	SPICmdPageProgram  byte = 0x02
	SPICmdReadData     byte = 0x03
	SPICmdReadStatus   byte = 0x05
	SPICmdWriteEnable  byte = 0x06
	SPICmdFastRead     byte = 0x0B
	SPICmdSectorErase  byte = 0x20
	SPICmdProgSecReg   byte = 0x42
	SPICmdEraseSecReg  byte = 0x44
	SPICmdReadSecReg   byte = 0x48
	SPICmdReadUniqueID byte = 0x4B
	SPICmdBlockErase32 byte = 0x52
	SPICmdChipErase    byte = 0x60
	SPICmdReadJEDECID  byte = 0x9F
	SPICmdFastReadDIO  byte = 0xBB
	SPICmdChipErase2   byte = 0xC7
	SPICmdBlockErase64 byte = 0xD8
)

// FlashController emulates the RTL837x SPI NOR flash controller + 64-bit Unique ID + 1KB OTP Security Sector.
// All writes mutate only the in-memory copy-on-write buffer.
type FlashController struct {
	Data       []byte
	UID        [8]byte
	OTP        [1024]byte
	StatusReg  byte
	CommonCode *[0x4000]byte
	unhandled  map[[3]byte]bool // unmodelled commands already logged
}

// NewFlashController creates an in-memory copy-on-write FlashController and pre-populates the UID and OTP Security Sector.
func NewFlashController(rawImage []byte, info firmware.ImageInfo, commonCode *[0x4000]byte) (*FlashController, error) {
	fc := &FlashController{
		Data:       bytes.Clone(rawImage),
		CommonCode: commonCode,
	}
	for i := range fc.OTP {
		fc.OTP[i] = 0xFF
	}

	fc.UID = firmware.DefaultUIDV1
	v2 := false
	switch info.OTPAlgo {
	case firmware.OTPAlgoV1, firmware.OTPAlgoSirivision:
	case firmware.OTPAlgoV2_1, firmware.OTPAlgoV2_2:
		fc.UID = firmware.DefaultUIDV2
		v2 = true
	default:
		return fc, nil
	}
	otpBytes, err := firmware.GenerateOTP(info.OTPAlgo, fc.UID)
	if err != nil {
		return nil, err
	}
	if v2 {
		// v100.x/v200.x firmware formats the 32 encrypted bytes as 64 lowercase ASCII hex characters
		// and compares them against the 64 bytes at offset 0 of the Security Sector (command 0x48).
		hex.Encode(fc.OTP[:64], otpBytes)
	} else {
		copy(fc.OTP[:], otpBytes)
	}
	return fc, nil
}

// Reset clears volatile SPI flash controller state while preserving flash contents, UID, and OTP.
func (fc *FlashController) Reset() {
	fc.StatusReg = 0
}

// AttachSFRs hooks the SPI flash SFRs (0x80) onto the DW8051 CPU.
func (fc *FlashController) AttachSFRs(cpu *mcs51.CPU) {
	cpu.SetSFRHooks(SFR_FLASH_EXEC, func(c *mcs51.CPU, addr byte) byte {
		// Always report not busy (bit 0 = 0).
		return c.RawSFR(addr) &^ 0x05
	}, func(c *mcs51.CPU, addr, val byte) {
		if (val & 0x04) != 0 { // SFR_FLASH_EXEC_GO (bit 2, 0x82)
			fc.execCommand(c)
		}
		c.SetRawSFR(addr, val&^0x05)
	})
}

func (fc *FlashController) flashAddr(cpu *mcs51.CPU) uint32 {
	a0 := uint32(cpu.RawSFR(SFR_FLASH_ADDR0))
	a8 := uint32(cpu.RawSFR(SFR_FLASH_ADDR8))
	a16 := uint32(cpu.RawSFR(SFR_FLASH_ADDR16))
	return (a16 << 16) | (a8 << 8) | a0
}

func (fc *FlashController) setData32(cpu *mcs51.CPU, b [4]byte) {
	cpu.SetRawSFR(SFR_FLASH_DATA0, b[0])
	cpu.SetRawSFR(SFR_FLASH_DATA8, b[1])
	cpu.SetRawSFR(SFR_FLASH_DATA16, b[2])
	cpu.SetRawSFR(SFR_FLASH_DATA24, b[3])
}

func (fc *FlashController) getDataBytes(cpu *mcs51.CPU) [4]byte {
	return [4]byte{
		cpu.RawSFR(SFR_FLASH_DATA0),
		cpu.RawSFR(SFR_FLASH_DATA8),
		cpu.RawSFR(SFR_FLASH_DATA16),
		cpu.RawSFR(SFR_FLASH_DATA24),
	}
}

func (fc *FlashController) execCommand(cpu *mcs51.CPU) {
	tconf := cpu.RawSFR(SFR_FLASH_TCONF)
	cmdR := cpu.RawSFR(SFR_FLASH_CMD_R)
	cmdW := cpu.RawSFR(SFR_FLASH_CMD)
	addr := fc.flashAddr(cpu)
	wel := (fc.StatusReg & 0x02) != 0 // Program, erase and status writes are ignored without Write Enable

	// In RTL837x flash controller (TCONF bit 4 suppresses the 24-bit address phase):
	// - TCONF == 0x11: Read Status Register via CMD_R (0x05)
	// - TCONF == 0x18: Single-byte command via CMD (0x06 Write Enable, 0x60/0xC7 Chip Erase)
	// - TCONF == 0x19: Write Status Register via CMD (0x01)
	// - TCONF == 0x08: Erase command via CMD (0x20 Sector Erase, 0x52/0xD8 Block Erase, 0x60/0xC7 Chip Erase,
	//   0x44 Security Sector Erase)
	// - TCONF == 0x09..0x0C or 0x48..0x4C: Write 1..4 bytes via CMD (0x02 Page Program, 0x42 Security Sector Program)
	// - TCONF == 0x03 or 0x04: Read 3..4 bytes via CMD_R (0x03/0x0B/0xBB Flash Read, 0x4B UID Read, 0x48 Security Sector Read, 0x9F JEDEC ID)
	switch {
	case tconf == 0x11 || (tconf < 0x08 && cmdR == SPICmdReadStatus):
		fc.setData32(cpu, [4]byte{fc.StatusReg})

	case tconf == 0x18:
		switch cmdW {
		case SPICmdWriteEnable:
			fc.StatusReg |= 0x02 // Set WEL bit
		case SPICmdChipErase, SPICmdChipErase2:
			fc.erase(0, len(fc.Data))
		default:
			fc.logUnhandled(tconf, cmdW, cmdR)
		}

	case tconf == 0x19:
		switch {
		case cmdW != SPICmdWriteStatus:
			fc.logUnhandled(tconf, cmdW, cmdR)
		case wel:
			fc.StatusReg = cpu.RawSFR(SFR_FLASH_DATA0) &^ 0x03
		}

	case tconf == 0x08:
		switch cmdW {
		case SPICmdSectorErase: // 4 KB
			fc.erase(int(addr&0xFFF000), 0x1000)
		case SPICmdBlockErase32: // 32 KB
			fc.erase(int(addr&0xFF8000), 0x8000)
		case SPICmdBlockErase64: // 64 KB
			fc.erase(int(addr&0xFF0000), 0x10000)
		case SPICmdChipErase, SPICmdChipErase2:
			fc.erase(0, len(fc.Data))
		case SPICmdEraseSecReg:
			if wel {
				for i := range fc.OTP {
					fc.OTP[i] = 0xFF
				}
				fc.StatusReg &^= 0x03
			}
		default:
			fc.logUnhandled(tconf, cmdW, cmdR)
		}

	case (tconf >= 0x09 && tconf <= 0x0C) || (tconf >= 0x48 && tconf <= 0x4C):
		if cmdW != SPICmdPageProgram && cmdW != SPICmdProgSecReg {
			fc.logUnhandled(tconf, cmdW, cmdR)
			break
		}
		if !wel {
			break
		}
		count := int(tconf & 0x07)
		if count == 0 {
			count = 4
		}
		in := fc.getDataBytes(cpu)
		switch cmdW {
		case SPICmdPageProgram:
			for i := range count {
				idx := int(addr) + i
				if idx >= 0 && idx < len(fc.Data) {
					fc.Data[idx] &= in[i]
					fc.syncCommonCode(idx, fc.Data[idx])
				}
			}
		case SPICmdProgSecReg:
			for i := range count {
				idx := int(addr&0x3FF) + i
				if idx >= 0 && idx < len(fc.OTP) {
					fc.OTP[idx] &= in[i]
				}
			}
		}
		fc.StatusReg &^= 0x03

	default:
		// Read operation using CMD_R
		switch cmdR {
		case SPICmdReadUniqueID:
			// On RTL837x SPI controller, DUMMYCYCLES (0x9D) == 0x08 (default) shifts 32 dummy bits -> uint32(uid64 >> 32).
			// DUMMYCYCLES (0x9D) == 0x0E (v100.x/v200.x) shifts 6 extra dummy bits -> uint32(uid64 >> 26).
			u64 := binary.BigEndian.Uint64(fc.UID[:])
			shr := uint(32)
			if cpu.RawSFR(SFR_FLASH_DUMMYCYCLES) == 0x0E {
				shr = 26
			}
			var out [4]byte
			binary.BigEndian.PutUint32(out[:], uint32(u64>>shr))
			fc.setData32(cpu, out)

		case SPICmdReadSecReg:
			var out [4]byte
			for i := range 4 {
				idx := (int(addr) + i) & 0x3FF
				out[i] = fc.OTP[idx]
			}
			fc.setData32(cpu, out)

		case SPICmdReadJEDECID:
			// Winbond W25Q16JV (0xEF 0x40 0x15 for 2MB, 0x16 for 4MB, 0x13 for 512KB)
			capCode := byte(0x15)
			switch len(fc.Data) {
			case 0x80000:
				capCode = 0x13
			case 0x400000:
				capCode = 0x16
			}
			fc.setData32(cpu, [4]byte{0xEF, 0x40, capCode, 0x00})

		default: // SPICmdFastRead (0x0B), SPICmdFastReadDIO (0xBB), SPICmdReadData (0x03)
			var out [4]byte
			for i := range 4 {
				idx := int(addr) + i
				if idx >= 0 && idx < len(fc.Data) {
					out[i] = fc.Data[idx]
				} else {
					out[i] = 0xFF
				}
			}
			fc.setData32(cpu, out)
		}
	}
}

// erase sets n bytes from base to 0xFF, clipped to the flash size. It needs Write Enable and clears it.
func (fc *FlashController) erase(base, n int) {
	if (fc.StatusReg & 0x02) == 0 {
		return
	}
	for idx := base; idx < base+n && idx < len(fc.Data); idx++ {
		fc.Data[idx] = 0xFF
		fc.syncCommonCode(idx, 0xFF)
	}
	fc.StatusReg &^= 0x03
}

// logUnhandled reports an erase or program opcode the controller does not model, once per unique command.
func (fc *FlashController) logUnhandled(tconf, cmdW, cmdR byte) {
	key := [3]byte{tconf, cmdW, cmdR}
	if fc.unhandled[key] {
		return
	}
	if fc.unhandled == nil {
		fc.unhandled = make(map[[3]byte]bool)
	}
	fc.unhandled[key] = true
	log.Printf("[rtl51] unhandled flash command: TCONF=0x%02X CMD=0x%02X CMD_R=0x%02X", tconf, cmdW, cmdR)
}

func (fc *FlashController) syncCommonCode(flashIdx int, val byte) {
	if fc.CommonCode != nil && flashIdx >= 2 && flashIdx < 2+0x4000 {
		fc.CommonCode[flashIdx-2] = val
	}
}
