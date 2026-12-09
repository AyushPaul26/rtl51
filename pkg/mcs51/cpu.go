package mcs51

import (
	"encoding/binary"
	"math/bits"
)

// Standard 8051 & DW8051 SFR addresses.
const (
	SFR_P0     byte = 0x80 // On RTL837x: SFR_FLASH_EXEC
	SFR_SP     byte = 0x81
	SFR_DPL    byte = 0x82
	SFR_DPH    byte = 0x83
	SFR_DPL1   byte = 0x84
	SFR_DPH1   byte = 0x85
	SFR_DPS    byte = 0x86 // selects DPTR0 or DPTR1
	SFR_PCON   byte = 0x87
	SFR_TCON   byte = 0x88
	SFR_TMOD   byte = 0x89
	SFR_TL0    byte = 0x8A
	SFR_TL1    byte = 0x8B
	SFR_TH0    byte = 0x8C
	SFR_TH1    byte = 0x8D
	SFR_CKCON  byte = 0x8E
	SFR_P1     byte = 0x90
	SFR_EXIF   byte = 0x91
	SFR_MPAGE  byte = 0x92 // _XPAGE for MOVX @Ri
	SFR_PSBANK byte = 0x96 // Code bank selector on RTL837x
	SFR_SCON   byte = 0x98
	SFR_SBUF   byte = 0x99
	SFR_P2     byte = 0xA0 // On RTL837x: SFR_EXEC_GO
	SFR_IE     byte = 0xA8
	SFR_P3     byte = 0xB0
	SFR_IP     byte = 0xB8
	SFR_T2CON  byte = 0xC8
	SFR_RCAP2L byte = 0xCA
	SFR_RCAP2H byte = 0xCB
	SFR_TL2    byte = 0xCC
	SFR_TH2    byte = 0xCD
	SFR_PSW    byte = 0xD0
	SFR_ACC    byte = 0xE0
	SFR_EIE    byte = 0xE8
	SFR_B      byte = 0xF0
	SFR_EIP    byte = 0xF8
)

// PSW bit masks.
const (
	PSW_P   byte = 1 << 0
	PSW_F1  byte = 1 << 1
	PSW_OV  byte = 1 << 2
	PSW_RS0 byte = 1 << 3
	PSW_RS1 byte = 1 << 4
	PSW_F0  byte = 1 << 5
	PSW_AC  byte = 1 << 6
	PSW_CY  byte = 1 << 7
)

// Interrupt vector addresses.
const (
	VecReset  uint16 = 0x0000
	VecExt0   uint16 = 0x0003
	VecTimer0 uint16 = 0x000B
	VecExt1   uint16 = 0x0013
	VecTimer1 uint16 = 0x001B
	VecSerial uint16 = 0x0023
	VecTimer2 uint16 = 0x002B
	VecExt2   uint16 = 0x0043 // INT3..INT5 follow at 0x4B, 0x53, 0x5B
)

// DW8051 control bits and timing.
const (
	ckconStretch byte = 0x07   // CKCON MD2:0: cycles added to MOVX
	ckconT0M     byte = 1 << 3 // CKCON TxM: timer x counts clk/4 instead of clk/12
	ckconT1M     byte = 1 << 4
	ckconT2M     byte = 1 << 5
	ckconReset   byte = 0x01   // stretch 1, every timer on clk/12
	dpsSel       byte = 1 << 0 // DPS SEL: the only bit that exists
	tmodCounter0 byte = 1 << 2 // TMOD C/T0 selects the external input
	tmodCounter1 byte = 1 << 6 // TMOD C/T1 selects the external input
	t2conCounter byte = 1 << 1 // T2CON C/T2 selects the external input
	t2conCapture byte = 1 << 0 // T2CON CP/RL2: capture mode unless overridden by RCLK or TCLK
	t2conBaudGen byte = 0x30   // T2CON RCLK | TCLK: Timer 2 is a baud-rate generator

	movxBaseCycles = 2 // MOVX takes these plus the CKCON stretch
	vectorCycles   = 4 // the LCALL the core inserts to reach an interrupt vector
	cyclesPerClk12 = 3 // instruction cycles (four clocks each) per clk/12 timer tick
	extInterrupts  = 4 // INT2..INT5
	exifFlagShift  = 4 // EXIF.4..7 hold their flags
	extVectorStep  = 8 // spacing of their vectors from VecExt2
)

// SFRReadHook is invoked when the CPU reads an SFR in 0x80..0xFF.
type SFRReadHook func(cpu *CPU, addr byte) byte

// SFRWriteHook is invoked when the CPU writes an SFR in 0x80..0xFF.
type SFRWriteHook func(cpu *CPU, addr byte, val byte)

// CodeBankReader translates a 16-bit PC into a code byte.
type CodeBankReader func(pc uint16) byte

// CPU models a Synopsys DesignWare DW8051 core with 256B IRAM, 64KB XDATA, and hookable SFRs/code banking.
type CPU struct {
	PC     uint16
	Cycles uint64

	IRAM  [256]byte
	SFR   [128]byte // Mapped at direct addresses 0x80..0xFF (index = addr - 0x80)
	XDATA [65536]byte

	ReadCode CodeBankReader

	sfrReadHooks  [128]SFRReadHook
	sfrWriteHooks [128]SFRWriteHook

	// Interrupt service priority tracking (bit 0 = low prio active, bit 1 = high prio active)
	irqActiveMask byte
	irqInhibit    bool   // one instruction runs after RETI or an IE/IP/EIE/EIP write before vectoring
	clk12         uint32 // phase of the clk/12 timer prescaler, in instruction cycles (0..2)
	// serialTIPending latches a one-shot UART TX interrupt when SBUF is written.
	serialTIPending bool
}

// NewCPU creates and resets a DW8051 CPU instance.
func NewCPU(codeReader CodeBankReader) *CPU {
	c := &CPU{
		ReadCode: codeReader,
	}
	c.Reset()
	return c
}

// Reset initializes the CPU registers to hardware reset defaults without clearing IRAM.
func (c *CPU) Reset() {
	c.PC = VecReset
	c.irqActiveMask, c.irqInhibit, c.clk12 = 0, false, 0
	c.serialTIPending = false
	clear(c.SFR[:])
	c.SFR[SFR_SP-0x80] = 0x07
	c.SFR[SFR_P0-0x80] = 0xFF
	c.SFR[SFR_P1-0x80] = 0xFF
	c.SFR[SFR_P2-0x80] = 0xFF
	c.SFR[SFR_P3-0x80] = 0xFF
	c.SFR[SFR_PSBANK-0x80] = 0x01
	c.SFR[SFR_CKCON-0x80] = ckconReset
}

// SetSFRHooks registers optional read and write callbacks for a specific SFR (0x80..0xFF).
func (c *CPU) SetSFRHooks(addr byte, onRead SFRReadHook, onWrite SFRWriteHook) {
	if addr < 0x80 {
		return
	}
	idx := addr - 0x80
	c.sfrReadHooks[idx] = onRead
	c.sfrWriteHooks[idx] = onWrite
}

// RawSFR returns the raw backing byte for an SFR without invoking read hooks.
func (c *CPU) RawSFR(addr byte) byte {
	return c.SFR[addr-0x80]
}

// SetRawSFR sets the raw backing byte for an SFR without invoking write hooks.
func (c *CPU) SetRawSFR(addr, val byte) {
	c.SFR[addr-0x80] = val
}

// SetSerialTIPending sets or clears the latched one-shot UART TX interrupt flag.
func (c *CPU) SetSerialTIPending(v bool) {
	c.serialTIPending = v
}

func (c *CPU) updateParity() {
	acc := c.SFR[SFR_ACC-0x80]
	if bits.OnesCount8(acc)&1 == 1 {
		c.SFR[SFR_PSW-0x80] |= PSW_P
	} else {
		c.SFR[SFR_PSW-0x80] &^= PSW_P
	}
}

// ReadDirect reads from direct address 0x00..0xFF (IRAM for 0x00..0x7F, SFR for 0x80..0xFF).
func (c *CPU) ReadDirect(addr byte) byte {
	if addr < 0x80 {
		return c.IRAM[addr]
	}
	if addr == SFR_PSW {
		c.updateParity()
	}
	idx := addr - 0x80
	if h := c.sfrReadHooks[idx]; h != nil {
		return h(c, addr)
	}
	return c.SFR[idx]
}

// WriteDirect writes to direct address 0x00..0xFF (IRAM for 0x00..0x7F, SFR for 0x80..0xFF).
func (c *CPU) WriteDirect(addr, val byte) {
	if addr < 0x80 {
		c.IRAM[addr] = val
		return
	}
	idx := addr - 0x80
	if h := c.sfrWriteHooks[idx]; h != nil {
		h(c, addr, val)
	} else {
		c.SFR[idx] = val
	}
	switch addr {
	case SFR_ACC, SFR_PSW:
		c.updateParity()
	case SFR_IE, SFR_IP, SFR_EIE, SFR_EIP:
		c.irqInhibit = true
	case SFR_DPS:
		c.SFR[idx] &= dpsSel // so INC DPS toggles the pointer
	}
}

// ReadIndirect reads from indirect IRAM address 0x00..0xFF (@R0, @R1, stack).
func (c *CPU) ReadIndirect(addr byte) byte {
	return c.IRAM[addr]
}

// WriteIndirect writes to indirect IRAM address 0x00..0xFF (@R0, @R1, stack).
func (c *CPU) WriteIndirect(addr, val byte) {
	c.IRAM[addr] = val
}

// ReadX reads from 16-bit XDATA memory.
func (c *CPU) ReadX(addr uint16) byte {
	return c.XDATA[addr]
}

// WriteX writes to 16-bit XDATA memory.
func (c *CPU) WriteX(addr uint16, val byte) {
	c.XDATA[addr] = val
}

// ReadBit reads a bit from bit-addressable IRAM (0x00..0x7F -> IRAM 0x20..0x2F) or SFR (0x80..0xFF).
func (c *CPU) ReadBit(bitAddr byte) bool {
	mask := byte(1 << (bitAddr & 7))
	if bitAddr < 0x80 {
		byteAddr := 0x20 + (bitAddr >> 3)
		return (c.IRAM[byteAddr] & mask) != 0
	}
	sfrAddr := bitAddr & 0xF8
	return (c.ReadDirect(sfrAddr) & mask) != 0
}

// WriteBit writes a bit to bit-addressable IRAM (0x00..0x7F) or SFR (0x80..0xFF), triggering SFR write hooks.
func (c *CPU) WriteBit(bitAddr byte, set bool) {
	mask := byte(1 << (bitAddr & 7))
	if bitAddr < 0x80 {
		byteAddr := 0x20 + (bitAddr >> 3)
		if set {
			c.IRAM[byteAddr] |= mask
		} else {
			c.IRAM[byteAddr] &^= mask
		}
		return
	}
	sfrAddr := bitAddr & 0xF8
	val := c.ReadDirect(sfrAddr)
	if set {
		val |= mask
	} else {
		val &^= mask
	}
	c.WriteDirect(sfrAddr, val)
}

// Convenience register accessors.
func (c *CPU) A() byte { return c.SFR[SFR_ACC-0x80] }
func (c *CPU) SetA(v byte) {
	c.SFR[SFR_ACC-0x80] = v
	c.updateParity()
}

func (c *CPU) B() byte     { return c.SFR[SFR_B-0x80] }
func (c *CPU) SetB(v byte) { c.SFR[SFR_B-0x80] = v }

func (c *CPU) SP() byte     { return c.SFR[SFR_SP-0x80] }
func (c *CPU) SetSP(v byte) { c.SFR[SFR_SP-0x80] = v }

func (c *CPU) PSW() byte {
	c.updateParity()
	return c.SFR[SFR_PSW-0x80]
}

// dpl is the SFR index of the selected data pointer's low byte; its high byte follows.
func (c *CPU) dpl() byte {
	if c.SFR[SFR_DPS-0x80]&dpsSel != 0 {
		return SFR_DPL1 - 0x80
	}
	return SFR_DPL - 0x80
}

func (c *CPU) DPTR() uint16 {
	return binary.LittleEndian.Uint16(c.SFR[c.dpl():])
}
func (c *CPU) SetDPTR(v uint16) {
	binary.LittleEndian.PutUint16(c.SFR[c.dpl():], v)
}

func (c *CPU) regBankBase() byte {
	return (c.SFR[SFR_PSW-0x80] & (PSW_RS1 | PSW_RS0))
}

func (c *CPU) R(idx byte) byte {
	return c.IRAM[c.regBankBase()+(idx&7)]
}

func (c *CPU) SetR(idx, val byte) {
	c.IRAM[c.regBankBase()+(idx&7)] = val
}

func (c *CPU) CY() bool     { return (c.SFR[SFR_PSW-0x80] & PSW_CY) != 0 }
func (c *CPU) SetCY(v bool) { c.setPSWFlag(PSW_CY, v) }

func (c *CPU) AC() bool     { return (c.SFR[SFR_PSW-0x80] & PSW_AC) != 0 }
func (c *CPU) SetAC(v bool) { c.setPSWFlag(PSW_AC, v) }

func (c *CPU) OV() bool     { return (c.SFR[SFR_PSW-0x80] & PSW_OV) != 0 }
func (c *CPU) SetOV(v bool) { c.setPSWFlag(PSW_OV, v) }

func (c *CPU) setPSWFlag(mask byte, v bool) {
	if v {
		c.SFR[SFR_PSW-0x80] |= mask
	} else {
		c.SFR[SFR_PSW-0x80] &^= mask
	}
}

func (c *CPU) PushByte(v byte) {
	sp := c.SP() + 1
	c.SetSP(sp)
	c.IRAM[sp] = v
}

func (c *CPU) PopByte() byte {
	sp := c.SP()
	v := c.IRAM[sp]
	c.SetSP(sp - 1)
	return v
}

func (c *CPU) PushPC() {
	c.PushByte(byte(c.PC))
	c.PushByte(byte(c.PC >> 8))
}

func (c *CPU) PopPC() {
	hi := c.PopByte()
	lo := c.PopByte()
	c.PC = (uint16(hi) << 8) | uint16(lo)
}

func (c *CPU) fetch8() byte {
	b := c.ReadCode(c.PC)
	c.PC++
	return b
}

func (c *CPU) fetch16() uint16 {
	hi := uint16(c.fetch8())
	lo := uint16(c.fetch8())
	return (hi << 8) | lo
}

// StepTimersAndInterrupts advances Timer 0, Timer 1, and Timer 2 and dispatches any pending enabled interrupts.
// cycles is in instruction cycles of four clocks each.
func (c *CPU) StepTimersAndInterrupts(cycles uint32) {
	c.advanceTimers(cycles)
	if c.irqInhibit {
		return
	}
	c.checkInterrupts()
}

func (c *CPU) advanceTimers(cycles uint32) {
	tcon := c.SFR[SFR_TCON-0x80]
	tmod := c.SFR[SFR_TMOD-0x80]

	// A timer counts clk/12 (one tick per three cycles) unless its CKCON TxM bit selects clk/4.
	c.clk12 += cycles
	div12 := c.clk12 / cyclesPerClk12
	c.clk12 %= cyclesPerClk12
	rate := func(txm byte) uint32 {
		if c.SFR[SFR_CKCON-0x80]&txm != 0 {
			return cycles
		}
		return div12
	}
	ticks := rate(ckconT0M)

	// No external counter edges are modeled.
	// Timer 0 (TR0 = TCON.4)
	mode0 := tmod & 0x03
	if tcon&(1<<4) != 0 && tmod&tmodCounter0 == 0 {
		switch mode0 {
		case 0: // 13-bit timer (TL0[4:0] + TH0[7:0])
			tl0 := uint32(c.SFR[SFR_TL0-0x80] & 0x1F)
			th0 := uint32(c.SFR[SFR_TH0-0x80])
			val := (th0 << 5) | tl0
			if val+ticks >= 0x2000 {
				c.SFR[SFR_TCON-0x80] |= (1 << 5) // TF0
			}
			val = (val + ticks) & 0x1FFF
			c.SFR[SFR_TL0-0x80] = (c.SFR[SFR_TL0-0x80] & 0xE0) | byte(val&0x1F)
			c.SFR[SFR_TH0-0x80] = byte(val >> 5)
		case 1: // 16-bit timer
			tl0 := uint32(c.SFR[SFR_TL0-0x80])
			th0 := uint32(c.SFR[SFR_TH0-0x80])
			val := (th0 << 8) | tl0
			if val+ticks >= 0x10000 {
				c.SFR[SFR_TCON-0x80] |= (1 << 5) // TF0
			}
			val = (val + ticks) & 0xFFFF
			c.SFR[SFR_TL0-0x80] = byte(val)
			c.SFR[SFR_TH0-0x80] = byte(val >> 8)
		case 2: // 8-bit auto-reload
			tl0 := uint32(c.SFR[SFR_TL0-0x80]) + ticks
			if tl0 >= 0x100 {
				c.SFR[SFR_TCON-0x80] |= (1 << 5) // TF0
				th0 := uint32(c.SFR[SFR_TH0-0x80])
				tl0 = th0 + (tl0-0x100)%(0x100-th0) // every overflow in the step reloads, not only the first
			}
			c.SFR[SFR_TL0-0x80] = byte(tl0)
		case 3: // Split timer mode: TL0 is an 8-bit timer controlled by TR0 -> TF0
			tl0 := uint32(c.SFR[SFR_TL0-0x80]) + ticks
			if tl0 >= 0x100 {
				c.SFR[SFR_TCON-0x80] |= (1 << 5) // TF0
			}
			c.SFR[SFR_TL0-0x80] = byte(tl0)
		}
	}
	if mode0 == 3 && (tcon&(1<<6)) != 0 {
		// In Timer 0 Mode 3, TH0 always uses the internal clock when TR1 (TCON.6) is set.
		th0 := uint32(c.SFR[SFR_TH0-0x80]) + ticks
		if th0 >= 0x100 {
			c.SFR[SFR_TCON-0x80] |= (1 << 7) // TF1
		}
		c.SFR[SFR_TH0-0x80] = byte(th0)
	}

	// Split Timer 0 owns TR1 and TF1; Timer 1 can still count in its modes 0–2.
	ticks = rate(ckconT1M)
	mode1 := (tmod >> 4) & 0x03
	splitTimer0 := mode0 == 3
	if (splitTimer0 || tcon&(1<<6) != 0) && tmod&tmodCounter1 == 0 {
		switch mode1 {
		case 0: // 13-bit timer (TL1[4:0] + TH1[7:0])
			tl1 := uint32(c.SFR[SFR_TL1-0x80] & 0x1F)
			th1 := uint32(c.SFR[SFR_TH1-0x80])
			val := (th1 << 5) | tl1
			if !splitTimer0 && val+ticks >= 0x2000 {
				c.SFR[SFR_TCON-0x80] |= (1 << 7) // TF1
			}
			val = (val + ticks) & 0x1FFF
			c.SFR[SFR_TL1-0x80] = (c.SFR[SFR_TL1-0x80] & 0xE0) | byte(val&0x1F)
			c.SFR[SFR_TH1-0x80] = byte(val >> 5)
		case 1: // 16-bit timer
			tl1 := uint32(c.SFR[SFR_TL1-0x80])
			th1 := uint32(c.SFR[SFR_TH1-0x80])
			val := (th1 << 8) | tl1
			if !splitTimer0 && val+ticks >= 0x10000 {
				c.SFR[SFR_TCON-0x80] |= (1 << 7) // TF1
			}
			val = (val + ticks) & 0xFFFF
			c.SFR[SFR_TL1-0x80] = byte(val)
			c.SFR[SFR_TH1-0x80] = byte(val >> 8)
		case 2: // 8-bit auto-reload
			tl1 := uint32(c.SFR[SFR_TL1-0x80]) + ticks
			if tl1 >= 0x100 {
				if !splitTimer0 {
					c.SFR[SFR_TCON-0x80] |= (1 << 7) // TF1
				}
				th1 := uint32(c.SFR[SFR_TH1-0x80])
				tl1 = th1 + (tl1-0x100)%(0x100-th1)
			}
			c.SFR[SFR_TL1-0x80] = byte(tl1)
		}
	}

	// Timer 2 (TR2 = T2CON.2): free-running capture, auto-reload, or baud-rate generation.
	t2con := c.SFR[SFR_T2CON-0x80]
	ticks = rate(ckconT2M)
	baudGen := (t2con & t2conBaudGen) != 0 // counts clk/2, two ticks per cycle, and never sets TF2
	if baudGen {
		ticks = 2 * cycles
	}
	if t2con&(1<<2) != 0 && t2con&t2conCounter == 0 {
		// In capture mode RCAP2 is a latch; overflow wraps to zero.
		// Baud generation forces auto-reload regardless of CP/RL2.
		var reload uint32
		if baudGen || t2con&t2conCapture == 0 {
			reload = (uint32(c.SFR[SFR_RCAP2H-0x80]) << 8) | uint32(c.SFR[SFR_RCAP2L-0x80])
		}
		val := (uint32(c.SFR[SFR_TH2-0x80]) << 8) | uint32(c.SFR[SFR_TL2-0x80])
		remaining := ticks
		for remaining > 0 {
			room := 0x10000 - val
			if remaining < room {
				val += remaining
				remaining = 0
			} else {
				if !baudGen {
					c.SFR[SFR_T2CON-0x80] |= (1 << 7) // TF2
				}
				remaining -= room
				val = reload
			}
		}
		c.SFR[SFR_TL2-0x80] = byte(val)
		c.SFR[SFR_TH2-0x80] = byte(val >> 8)
	}
}

func (c *CPU) checkInterrupts() {
	ie := c.SFR[SFR_IE-0x80]
	if (ie & 0x80) == 0 { // EA == 0
		return
	}
	// If a high-priority ISR (bit 1) is already active, nothing can preempt it.
	if (c.irqActiveMask & 0x02) != 0 {
		return
	}

	ip := c.SFR[SFR_IP-0x80]

	// First pass: check high-priority interrupt sources (IP bit == 1).
	// High-priority interrupts can preempt an active low-priority ISR (irqActiveMask == 0x01).
	if c.tryDispatchPriorityLevel(ie, ip, true) {
		return
	}

	// Second pass: if no ISR is currently active (irqActiveMask == 0), check low-priority sources (IP bit == 0).
	if c.irqActiveMask == 0 {
		c.tryDispatchPriorityLevel(ie, ^ip, false)
	}
}

func (c *CPU) tryDispatchPriorityLevel(ie, prioMask byte, highPrio bool) bool {
	mask := ie & prioMask
	tcon := c.SFR[SFR_TCON-0x80]
	scon := c.SFR[SFR_SCON-0x80]
	t2con := c.SFR[SFR_T2CON-0x80]

	// Check interrupt sources in natural priority order:
	// 0: EX0 (IE.0, TCON.1 IE0)
	if (mask&(1<<0)) != 0 && (tcon&(1<<1)) != 0 {
		// Cleared for level-triggered INT0 too: its flag follows the pin, and no pin is modelled to hold it.
		c.SFR[SFR_TCON-0x80] &^= (1 << 1)
		c.dispatchISR(VecExt0, highPrio)
		return true
	}
	// 1: ET0 (IE.1, TCON.5 TF0)
	if (mask&(1<<1)) != 0 && (tcon&(1<<5)) != 0 {
		c.SFR[SFR_TCON-0x80] &^= (1 << 5)
		c.dispatchISR(VecTimer0, highPrio)
		return true
	}
	// 2: EX1 (IE.2, TCON.3 IE1)
	if (mask&(1<<2)) != 0 && (tcon&(1<<3)) != 0 {
		c.SFR[SFR_TCON-0x80] &^= (1 << 3)
		c.dispatchISR(VecExt1, highPrio)
		return true
	}
	// 3: ET1 (IE.3, TCON.7 TF1)
	if (mask&(1<<3)) != 0 && (tcon&(1<<7)) != 0 {
		c.SFR[SFR_TCON-0x80] &^= (1 << 7)
		c.dispatchISR(VecTimer1, highPrio)
		return true
	}
	// 4: ES (IE.4, SCON.0 RI; plus one-shot SCON.1 TI only when explicitly latched via SetSerialTIPending,
	// preserving polling-only TX for HRUI/vendor firmwares that never latch serialTIPending).
	if (mask & (1 << 4)) != 0 {
		if (scon & (1 << 0)) != 0 {
			c.dispatchISR(VecSerial, highPrio)
			return true
		}
		if c.serialTIPending && (scon&(1<<1)) != 0 {
			c.serialTIPending = false
			c.dispatchISR(VecSerial, highPrio)
			return true
		}
	}
	// 5: ET2 (IE.5, T2CON.7 TF2 or T2CON.6 EXF2)
	if (mask&(1<<5)) != 0 && (t2con&0xC0) != 0 {
		c.dispatchISR(VecTimer2, highPrio)
		return true
	}
	// 8..11: INT2..INT5 (EIE.0..3, EXIF.4..7, priority EIP.0..3); software clears the EXIF flags.
	eip := c.SFR[SFR_EIP-0x80]
	if !highPrio {
		eip = ^eip
	}
	ext := c.SFR[SFR_EIE-0x80] & eip & (c.SFR[SFR_EXIF-0x80] >> exifFlagShift)
	for n := range uint16(extInterrupts) {
		if (ext>>n)&1 != 0 {
			c.dispatchISR(VecExt2+extVectorStep*n, highPrio)
			return true
		}
	}
	return false
}

func (c *CPU) dispatchISR(vec uint16, highPrio bool) {
	c.SFR[SFR_PCON-0x80] &^= 0x01 // Any enabled interrupt wakes the CPU from Idle Mode (PCON.0).
	if highPrio {
		c.irqActiveMask |= 0x02
	} else {
		c.irqActiveMask |= 0x01
	}
	c.PushPC()
	c.PC = vec
	c.Cycles += vectorCycles
	c.advanceTimers(vectorCycles)
}
