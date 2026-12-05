package mcs51

// dwCycles is the DW8051 instruction-cycle count of each opcode (one cycle is four clocks): the row is
// the opcode's high hex digit and the column its low digit, so 0xA4 (MUL AB) is row A, column 4.
// MOVX is 0 here: it takes 2 cycles plus the CKCON stretch.
var dwCycles = [256]uint8{
	//       0  1  2  3  4  5  6  7  8  9  A  B  C  D  E  F
	/* 0x */ 1, 3, 4, 1, 1, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
	/* 1x */ 4, 3, 4, 1, 1, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
	/* 2x */ 4, 3, 4, 1, 2, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
	/* 3x */ 4, 3, 4, 1, 2, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
	/* 4x */ 3, 3, 2, 3, 2, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
	/* 5x */ 3, 3, 2, 3, 2, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
	/* 6x */ 3, 3, 2, 3, 2, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
	/* 7x */ 3, 3, 2, 3, 2, 3, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2,
	/* 8x */ 3, 3, 2, 3, 5, 3, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2,
	/* 9x */ 3, 3, 2, 3, 2, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
	/* Ax */ 2, 3, 2, 3, 5, 1, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2,
	/* Bx */ 2, 3, 2, 1, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4,
	/* Cx */ 2, 3, 2, 1, 1, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
	/* Dx */ 2, 3, 2, 1, 1, 4, 1, 1, 3, 3, 3, 3, 3, 3, 3, 3,
	/* Ex */ 0, 3, 0, 0, 1, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
	/* Fx */ 0, 3, 0, 0, 1, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
}

// Step executes a single 8051 instruction at c.PC, updates flags/registers, and advances timers/interrupts.
func (c *CPU) Step() uint32 {
	before := c.Cycles
	c.irqInhibit = false
	if (c.SFR[SFR_PCON-0x80] & 0x01) != 0 {
		// 8051 Idle Mode: CPU core halted until an enabled interrupt clears PCON.0; timers keep running.
		c.Cycles++
		c.StepTimersAndInterrupts(1)
		return uint32(c.Cycles - before)
	}
	op := c.fetch8()
	cyc := uint32(dwCycles[op])
	if cyc == 0 { // MOVX
		cyc = movxBaseCycles + uint32(c.SFR[SFR_CKCON-0x80]&ckconStretch)
	}

	switch op {
	case 0x00: // NOP
	case 0x01, 0x21, 0x41, 0x61, 0x81, 0xA1, 0xC1, 0xE1: // AJMP addr11
		lo := uint16(c.fetch8())
		c.PC = (c.PC & 0xF800) | (uint16(op&0xE0) << 3) | lo
	case 0x02: // LJMP addr16
		c.PC = c.fetch16()
	case 0x03: // RR A
		a := c.A()
		c.SetA((a >> 1) | (a << 7))
	case 0x04: // INC A
		c.SetA(c.A() + 1)
	case 0x05: // INC direct
		addr := c.fetch8()
		c.WriteDirect(addr, c.ReadDirect(addr)+1)
	case 0x06, 0x07: // INC @Ri
		addr := c.R(op & 1)
		c.WriteIndirect(addr, c.ReadIndirect(addr)+1)
	case 0x08, 0x09, 0x0A, 0x0B, 0x0C, 0x0D, 0x0E, 0x0F: // INC Rn
		r := op & 7
		c.SetR(r, c.R(r)+1)

	case 0x10: // JBC bit, rel
		bit := c.fetch8()
		rel := int8(c.fetch8())
		if c.ReadBit(bit) {
			c.WriteBit(bit, false)
			c.jumpRel(rel)
		}
	case 0x11, 0x31, 0x51, 0x71, 0x91, 0xB1, 0xD1, 0xF1: // ACALL addr11
		lo := uint16(c.fetch8())
		target := (c.PC & 0xF800) | (uint16(op&0xE0) << 3) | lo
		c.PushPC()
		c.PC = target
	case 0x12: // LCALL addr16
		target := c.fetch16()
		c.PushPC()
		c.PC = target
	case 0x13: // RRC A
		a := c.A()
		oldCY := c.CY()
		c.SetCY((a & 1) != 0)
		res := a >> 1
		if oldCY {
			res |= 0x80
		}
		c.SetA(res)
	case 0x14: // DEC A
		c.SetA(c.A() - 1)
	case 0x15: // DEC direct
		addr := c.fetch8()
		c.WriteDirect(addr, c.ReadDirect(addr)-1)
	case 0x16, 0x17: // DEC @Ri
		addr := c.R(op & 1)
		c.WriteIndirect(addr, c.ReadIndirect(addr)-1)
	case 0x18, 0x19, 0x1A, 0x1B, 0x1C, 0x1D, 0x1E, 0x1F: // DEC Rn
		r := op & 7
		c.SetR(r, c.R(r)-1)

	case 0x20: // JB bit, rel
		bit := c.fetch8()
		rel := int8(c.fetch8())
		if c.ReadBit(bit) {
			c.jumpRel(rel)
		}
	case 0x22: // RET
		c.PopPC()
	case 0x23: // RL A
		a := c.A()
		c.SetA((a << 1) | (a >> 7))
	case 0x24: // ADD A, #imm
		c.add(c.fetch8(), false)
	case 0x25: // ADD A, direct
		c.add(c.ReadDirect(c.fetch8()), false)
	case 0x26, 0x27: // ADD A, @Ri
		c.add(c.ReadIndirect(c.R(op&1)), false)
	case 0x28, 0x29, 0x2A, 0x2B, 0x2C, 0x2D, 0x2E, 0x2F: // ADD A, Rn
		c.add(c.R(op&7), false)

	case 0x30: // JNB bit, rel
		bit := c.fetch8()
		rel := int8(c.fetch8())
		if !c.ReadBit(bit) {
			c.jumpRel(rel)
		}
	case 0x32: // RETI
		c.irqInhibit = true
		c.PopPC()
		if (c.irqActiveMask & 0x02) != 0 {
			c.irqActiveMask &^= 0x02
		} else {
			c.irqActiveMask &^= 0x01
		}
	case 0x33: // RLC A
		a := c.A()
		oldCY := c.CY()
		c.SetCY((a & 0x80) != 0)
		res := a << 1
		if oldCY {
			res |= 1
		}
		c.SetA(res)
	case 0x34: // ADDC A, #imm
		c.add(c.fetch8(), true)
	case 0x35: // ADDC A, direct
		c.add(c.ReadDirect(c.fetch8()), true)
	case 0x36, 0x37: // ADDC A, @Ri
		c.add(c.ReadIndirect(c.R(op&1)), true)
	case 0x38, 0x39, 0x3A, 0x3B, 0x3C, 0x3D, 0x3E, 0x3F: // ADDC A, Rn
		c.add(c.R(op&7), true)

	case 0x40: // JC rel
		rel := int8(c.fetch8())
		if c.CY() {
			c.jumpRel(rel)
		}
	case 0x42: // ORL direct, A
		addr := c.fetch8()
		c.WriteDirect(addr, c.ReadDirect(addr)|c.A())
	case 0x43: // ORL direct, #imm
		addr := c.fetch8()
		imm := c.fetch8()
		c.WriteDirect(addr, c.ReadDirect(addr)|imm)
	case 0x44: // ORL A, #imm
		c.SetA(c.A() | c.fetch8())
	case 0x45: // ORL A, direct
		c.SetA(c.A() | c.ReadDirect(c.fetch8()))
	case 0x46, 0x47: // ORL A, @Ri
		c.SetA(c.A() | c.ReadIndirect(c.R(op&1)))
	case 0x48, 0x49, 0x4A, 0x4B, 0x4C, 0x4D, 0x4E, 0x4F: // ORL A, Rn
		c.SetA(c.A() | c.R(op&7))

	case 0x50: // JNC rel
		rel := int8(c.fetch8())
		if !c.CY() {
			c.jumpRel(rel)
		}
	case 0x52: // ANL direct, A
		addr := c.fetch8()
		c.WriteDirect(addr, c.ReadDirect(addr)&c.A())
	case 0x53: // ANL direct, #imm
		addr := c.fetch8()
		imm := c.fetch8()
		c.WriteDirect(addr, c.ReadDirect(addr)&imm)
	case 0x54: // ANL A, #imm
		c.SetA(c.A() & c.fetch8())
	case 0x55: // ANL A, direct
		c.SetA(c.A() & c.ReadDirect(c.fetch8()))
	case 0x56, 0x57: // ANL A, @Ri
		c.SetA(c.A() & c.ReadIndirect(c.R(op&1)))
	case 0x58, 0x59, 0x5A, 0x5B, 0x5C, 0x5D, 0x5E, 0x5F: // ANL A, Rn
		c.SetA(c.A() & c.R(op&7))

	case 0x60: // JZ rel
		rel := int8(c.fetch8())
		if c.A() == 0 {
			c.jumpRel(rel)
		}
	case 0x62: // XRL direct, A
		addr := c.fetch8()
		c.WriteDirect(addr, c.ReadDirect(addr)^c.A())
	case 0x63: // XRL direct, #imm
		addr := c.fetch8()
		imm := c.fetch8()
		c.WriteDirect(addr, c.ReadDirect(addr)^imm)
	case 0x64: // XRL A, #imm
		c.SetA(c.A() ^ c.fetch8())
	case 0x65: // XRL A, direct
		c.SetA(c.A() ^ c.ReadDirect(c.fetch8()))
	case 0x66, 0x67: // XRL A, @Ri
		c.SetA(c.A() ^ c.ReadIndirect(c.R(op&1)))
	case 0x68, 0x69, 0x6A, 0x6B, 0x6C, 0x6D, 0x6E, 0x6F: // XRL A, Rn
		c.SetA(c.A() ^ c.R(op&7))

	case 0x70: // JNZ rel
		rel := int8(c.fetch8())
		if c.A() != 0 {
			c.jumpRel(rel)
		}
	case 0x72: // ORL C, bit
		bit := c.fetch8()
		if c.ReadBit(bit) {
			c.SetCY(true)
		}
	case 0x73: // JMP @A+DPTR
		c.PC = uint16(c.A()) + c.DPTR()
	case 0x74: // MOV A, #imm
		c.SetA(c.fetch8())
	case 0x75: // MOV direct, #imm
		addr := c.fetch8()
		imm := c.fetch8()
		c.WriteDirect(addr, imm)
	case 0x76, 0x77: // MOV @Ri, #imm
		c.WriteIndirect(c.R(op&1), c.fetch8())
	case 0x78, 0x79, 0x7A, 0x7B, 0x7C, 0x7D, 0x7E, 0x7F: // MOV Rn, #imm
		c.SetR(op&7, c.fetch8())

	case 0x80: // SJMP rel
		rel := int8(c.fetch8())
		c.jumpRel(rel)
	case 0x82: // ANL C, bit
		bit := c.fetch8()
		if !c.ReadBit(bit) {
			c.SetCY(false)
		}
	case 0x83: // MOVC A, @A+PC
		c.SetA(c.ReadCode(c.PC + uint16(c.A())))
	case 0x84: // DIV AB
		b := c.B()
		if b == 0 {
			c.SetCY(false)
			c.SetOV(true)
		} else {
			a := c.A()
			c.SetA(a / b)
			c.SetB(a % b)
			c.SetCY(false)
			c.SetOV(false)
		}
	case 0x85: // MOV direct_dst, direct_src (NOTE: src is first byte, dst is second byte!)
		src := c.fetch8()
		dst := c.fetch8()
		c.WriteDirect(dst, c.ReadDirect(src))
	case 0x86, 0x87: // MOV direct, @Ri
		addr := c.fetch8()
		c.WriteDirect(addr, c.ReadIndirect(c.R(op&1)))
	case 0x88, 0x89, 0x8A, 0x8B, 0x8C, 0x8D, 0x8E, 0x8F: // MOV direct, Rn
		addr := c.fetch8()
		c.WriteDirect(addr, c.R(op&7))

	case 0x90: // MOV DPTR, #imm16
		c.SetDPTR(c.fetch16())
	case 0x92: // MOV bit, C
		bit := c.fetch8()
		c.WriteBit(bit, c.CY())
	case 0x93: // MOVC A, @A+DPTR
		c.SetA(c.ReadCode(c.DPTR() + uint16(c.A())))
	case 0x94: // SUBB A, #imm
		c.subb(c.fetch8())
	case 0x95: // SUBB A, direct
		c.subb(c.ReadDirect(c.fetch8()))
	case 0x96, 0x97: // SUBB A, @Ri
		c.subb(c.ReadIndirect(c.R(op & 1)))
	case 0x98, 0x99, 0x9A, 0x9B, 0x9C, 0x9D, 0x9E, 0x9F: // SUBB A, Rn
		c.subb(c.R(op & 7))

	case 0xA0: // ORL C, /bit
		bit := c.fetch8()
		if !c.ReadBit(bit) {
			c.SetCY(true)
		}
	case 0xA2: // MOV C, bit
		bit := c.fetch8()
		c.SetCY(c.ReadBit(bit))
	case 0xA3: // INC DPTR
		c.SetDPTR(c.DPTR() + 1)
	case 0xA4: // MUL AB
		prod := uint16(c.A()) * uint16(c.B())
		c.SetA(byte(prod))
		c.SetB(byte(prod >> 8))
		c.SetCY(false)
		c.SetOV(prod > 0xFF)
	case 0xA5: // Reserved opcode
	case 0xA6, 0xA7: // MOV @Ri, direct
		src := c.fetch8()
		c.WriteIndirect(c.R(op&1), c.ReadDirect(src))
	case 0xA8, 0xA9, 0xAA, 0xAB, 0xAC, 0xAD, 0xAE, 0xAF: // MOV Rn, direct
		src := c.fetch8()
		c.SetR(op&7, c.ReadDirect(src))

	case 0xB0: // ANL C, /bit
		bit := c.fetch8()
		if c.ReadBit(bit) {
			c.SetCY(false)
		}
	case 0xB2: // CPL bit
		bit := c.fetch8()
		c.WriteBit(bit, !c.ReadBit(bit))
	case 0xB3: // CPL C
		c.SetCY(!c.CY())
	case 0xB4: // CJNE A, #imm, rel
		imm := c.fetch8()
		c.cjne(c.A(), imm, int8(c.fetch8()))
	case 0xB5: // CJNE A, direct, rel
		val := c.ReadDirect(c.fetch8())
		c.cjne(c.A(), val, int8(c.fetch8()))
	case 0xB6, 0xB7: // CJNE @Ri, #imm, rel
		imm := c.fetch8()
		rel := int8(c.fetch8())
		c.cjne(c.ReadIndirect(c.R(op&1)), imm, rel)
	case 0xB8, 0xB9, 0xBA, 0xBB, 0xBC, 0xBD, 0xBE, 0xBF: // CJNE Rn, #imm, rel
		imm := c.fetch8()
		rel := int8(c.fetch8())
		c.cjne(c.R(op&7), imm, rel)

	case 0xC0: // PUSH direct
		addr := c.fetch8()
		c.PushByte(c.ReadDirect(addr))
	case 0xC2: // CLR bit
		c.WriteBit(c.fetch8(), false)
	case 0xC3: // CLR C
		c.SetCY(false)
	case 0xC4: // SWAP A
		a := c.A()
		c.SetA((a << 4) | (a >> 4))
	case 0xC5: // XCH A, direct
		addr := c.fetch8()
		a := c.A()
		c.SetA(c.ReadDirect(addr))
		c.WriteDirect(addr, a)
	case 0xC6, 0xC7: // XCH A, @Ri
		addr := c.R(op & 1)
		a := c.A()
		c.SetA(c.ReadIndirect(addr))
		c.WriteIndirect(addr, a)
	case 0xC8, 0xC9, 0xCA, 0xCB, 0xCC, 0xCD, 0xCE, 0xCF: // XCH A, Rn
		r := op & 7
		a := c.A()
		c.SetA(c.R(r))
		c.SetR(r, a)

	case 0xD0: // POP direct
		addr := c.fetch8()
		c.WriteDirect(addr, c.PopByte())
	case 0xD2: // SETB bit
		c.WriteBit(c.fetch8(), true)
	case 0xD3: // SETB C
		c.SetCY(true)
	case 0xD4: // DA A
		a := uint16(c.A())
		if (a&0x0F) > 9 || c.AC() {
			a += 0x06
		}
		if a > 0xFF {
			c.SetCY(true)
		}
		if (a&0xF0) > 0x90 || c.CY() {
			a += 0x60
		}
		if a > 0xFF {
			c.SetCY(true)
		}
		c.SetA(byte(a))
	case 0xD5: // DJNZ direct, rel
		addr := c.fetch8()
		rel := int8(c.fetch8())
		val := c.ReadDirect(addr) - 1
		c.WriteDirect(addr, val)
		if val != 0 {
			c.jumpRel(rel)
		}
	case 0xD6, 0xD7: // XCHD A, @Ri
		addr := c.R(op & 1)
		a := c.A()
		m := c.ReadIndirect(addr)
		c.SetA((a & 0xF0) | (m & 0x0F))
		c.WriteIndirect(addr, (m&0xF0)|(a&0x0F))
	case 0xD8, 0xD9, 0xDA, 0xDB, 0xDC, 0xDD, 0xDE, 0xDF: // DJNZ Rn, rel
		r := op & 7
		rel := int8(c.fetch8())
		val := c.R(r) - 1
		c.SetR(r, val)
		if val != 0 {
			c.jumpRel(rel)
		}

	case 0xE0: // MOVX A, @DPTR
		c.SetA(c.ReadX(c.DPTR()))
	case 0xE2, 0xE3: // MOVX A, @Ri
		hi := uint16(c.ReadDirect(SFR_MPAGE))
		lo := uint16(c.R(op & 1))
		c.SetA(c.ReadX((hi << 8) | lo))
	case 0xE4: // CLR A
		c.SetA(0)
	case 0xE5: // MOV A, direct
		c.SetA(c.ReadDirect(c.fetch8()))
	case 0xE6, 0xE7: // MOV A, @Ri
		c.SetA(c.ReadIndirect(c.R(op & 1)))
	case 0xE8, 0xE9, 0xEA, 0xEB, 0xEC, 0xED, 0xEE, 0xEF: // MOV A, Rn
		c.SetA(c.R(op & 7))

	case 0xF0: // MOVX @DPTR, A
		c.WriteX(c.DPTR(), c.A())
	case 0xF2, 0xF3: // MOVX @Ri, A
		hi := uint16(c.ReadDirect(SFR_MPAGE))
		lo := uint16(c.R(op & 1))
		c.WriteX((hi<<8)|lo, c.A())
	case 0xF4: // CPL A
		c.SetA(^c.A())
	case 0xF5: // MOV direct, A
		c.WriteDirect(c.fetch8(), c.A())
	case 0xF6, 0xF7: // MOV @Ri, A
		c.WriteIndirect(c.R(op&1), c.A())
	case 0xF8, 0xF9, 0xFA, 0xFB, 0xFC, 0xFD, 0xFE, 0xFF: // MOV Rn, A
		c.SetR(op&7, c.A())
	}

	c.Cycles += uint64(cyc)
	c.StepTimersAndInterrupts(cyc)
	return uint32(c.Cycles - before) // includes the vectoring LCALL when an interrupt was taken
}

func (c *CPU) jumpRel(rel int8) {
	c.PC = uint16(int32(c.PC) + int32(rel))
}

func (c *CPU) cjne(a, b byte, rel int8) {
	c.SetCY(a < b)
	if a != b {
		c.jumpRel(rel)
	}
}

func (c *CPU) add(src byte, withCarry bool) {
	a := c.A()
	var cyIn uint16
	if withCarry && c.CY() {
		cyIn = 1
	}
	res16 := uint16(a) + uint16(src) + cyIn
	res := byte(res16)
	c.SetCY(res16 > 0xFF)
	c.SetAC(((a & 0x0F) + (src & 0x0F) + byte(cyIn)) > 0x0F)
	c.SetOV(((^(a ^ src) & (a ^ res)) & 0x80) != 0)
	c.SetA(res)
}

func (c *CPU) subb(src byte) {
	a := c.A()
	var cyIn uint16
	if c.CY() {
		cyIn = 1
	}
	res16 := uint16(a) - uint16(src) - cyIn
	res := byte(res16)
	c.SetCY(res16 > 0xFF)
	c.SetAC((int(a&0x0F) - int(src&0x0F) - int(cyIn)) < 0)
	c.SetOV((((a ^ src) & (a ^ res)) & 0x80) != 0)
	c.SetA(res)
}
