package mcs51

import (
	"testing"
)

func newFlatCPU(code []byte) *CPU {
	var rom [65536]byte
	copy(rom[:], code)
	return NewCPU(func(pc uint16) byte {
		return rom[pc]
	})
}

func TestArithmeticAndFlags(t *testing.T) {
	t.Run("ADD_ADDC_Flags", func(t *testing.T) {
		// MOV A, #0x7F; ADD A, #0x01 -> A=0x80, CY=0, AC=1, OV=1, P=1
		// ADDC A, #0x80 -> A=0x00, CY=1, AC=0, OV=1, P=0
		// ADDC A, #0x05 -> A=0x06 (includes CY=1), CY=0, AC=0, OV=0, P=0
		cpu := newFlatCPU([]byte{
			0x74, 0x7F, // MOV A, #0x7F
			0x24, 0x01, // ADD A, #0x01
			0x34, 0x80, // ADDC A, #0x80
			0x34, 0x05, // ADDC A, #0x05
		})
		cpu.Step() // MOV
		cpu.Step() // ADD
		if cpu.A() != 0x80 || cpu.CY() || !cpu.AC() || !cpu.OV() || (cpu.PSW()&PSW_P) == 0 {
			t.Fatalf("after 0x7F+0x01: A=0x%02x CY=%v AC=%v OV=%v PSW=0x%02x", cpu.A(), cpu.CY(), cpu.AC(), cpu.OV(), cpu.PSW())
		}
		cpu.Step() // ADDC A, #0x80
		if cpu.A() != 0x00 || !cpu.CY() || cpu.AC() || !cpu.OV() || (cpu.PSW()&PSW_P) != 0 {
			t.Fatalf("after 0x80+0x80: A=0x%02x CY=%v AC=%v OV=%v PSW=0x%02x", cpu.A(), cpu.CY(), cpu.AC(), cpu.OV(), cpu.PSW())
		}
		cpu.Step() // ADDC A, #0x05 (with CY=1)
		if cpu.A() != 0x06 || cpu.CY() || cpu.AC() || cpu.OV() || (cpu.PSW()&PSW_P) != 0 {
			t.Fatalf("after 0x00+0x05+1: A=0x%02x CY=%v AC=%v OV=%v PSW=0x%02x", cpu.A(), cpu.CY(), cpu.AC(), cpu.OV(), cpu.PSW())
		}
	})

	t.Run("SUBB_Flags", func(t *testing.T) {
		// CLR C; MOV A, #0x80; SUBB A, #0x01 -> A=0x7F, CY=0, AC=1, OV=1
		// SUBB A, #0x80 -> A=0xFF, CY=1, AC=0, OV=0
		cpu := newFlatCPU([]byte{
			0xC3,       // CLR C
			0x74, 0x80, // MOV A, #0x80
			0x94, 0x01, // SUBB A, #0x01
			0x94, 0x80, // SUBB A, #0x80
		})
		for range 3 {
			cpu.Step()
		}
		if cpu.A() != 0x7F || cpu.CY() || !cpu.AC() || !cpu.OV() {
			t.Fatalf("after 0x80-0x01: A=0x%02x CY=%v AC=%v OV=%v", cpu.A(), cpu.CY(), cpu.AC(), cpu.OV())
		}
		cpu.Step()
		if cpu.A() != 0xFF || !cpu.CY() || cpu.AC() || !cpu.OV() {
			t.Fatalf("after 0x7F-0x80: A=0x%02x CY=%v AC=%v OV=%v", cpu.A(), cpu.CY(), cpu.AC(), cpu.OV())
		}
	})

	t.Run("DA_A_BCD", func(t *testing.T) {
		// BCD 0x58 + 0x47 = 105 (0x05 with CY=1)
		cpu := newFlatCPU([]byte{
			0x74, 0x58, // MOV A, #0x58
			0x24, 0x47, // ADD A, #0x47
			0xD4, // DA A
		})
		for range 3 {
			cpu.Step()
		}
		if cpu.A() != 0x05 || !cpu.CY() {
			t.Fatalf("DA A failed: got A=0x%02x CY=%v, want A=0x05 CY=true", cpu.A(), cpu.CY())
		}
	})

	t.Run("MUL_DIV_AB", func(t *testing.T) {
		cpu := newFlatCPU([]byte{
			0x74, 0x41, // MOV A, #0x41
			0x75, 0xF0, 0x05, // MOV B, #0x05
			0xA4,             // MUL AB -> 0x0145 (A=0x45, B=0x01, OV=1, CY=0)
			0x75, 0xF0, 0x0A, // MOV B, #0x0A
			0x84, // DIV AB -> 0x45 / 10 = 6 rem 9 (A=6, B=9, OV=0, CY=0)
		})
		for range 3 {
			cpu.Step()
		}
		if cpu.A() != 0x45 || cpu.B() != 0x01 || !cpu.OV() || cpu.CY() {
			t.Fatalf("MUL AB failed: A=0x%02x B=0x%02x OV=%v CY=%v", cpu.A(), cpu.B(), cpu.OV(), cpu.CY())
		}
		for range 2 {
			cpu.Step()
		}
		if cpu.A() != 6 || cpu.B() != 9 || cpu.OV() || cpu.CY() {
			t.Fatalf("DIV AB failed: A=%d B=%d OV=%v CY=%v", cpu.A(), cpu.B(), cpu.OV(), cpu.CY())
		}
	})
}

func TestMOVDirectSrcDstAndBankTrampoline(t *testing.T) {
	// Test Keil C51 bank switch trampoline sequence from SWTG118AS-v2.bin CODE 0x0103:
	// 85 96 bb  MOV 0xBB, 0x96  (src=0x96 PSBANK, dst=0xBB SFR_BANK_RET)
	// 75 96 03  MOV 0x96, #0x03
	// 85 bb 96  MOV 0x96, 0xBB  (src=0xBB, dst=0x96)
	cpu := newFlatCPU([]byte{
		0x85, 0x96, 0xBB,
		0x75, 0x96, 0x03,
		0x85, 0xBB, 0x96,
	})
	cpu.WriteDirect(0x96, 0x01)
	cpu.Step() // MOV 0xBB, 0x96
	if got := cpu.ReadDirect(0xBB); got != 0x01 {
		t.Fatalf("after MOV 0xBB, 0x96: 0xBB = 0x%02x, want 0x01", got)
	}
	cpu.Step() // MOV 0x96, #0x03
	if got := cpu.ReadDirect(0x96); got != 0x03 {
		t.Fatalf("after MOV 0x96, #3: 0x96 = 0x%02x, want 0x03", got)
	}
	cpu.Step() // MOV 0x96, 0xBB
	if got := cpu.ReadDirect(0x96); got != 0x01 {
		t.Fatalf("after MOV 0x96, 0xBB: 0x96 = 0x%02x, want 0x01", got)
	}
}

func TestBitOperationsAndSFRHook(t *testing.T) {
	var triggered bool
	cpu := newFlatCPU([]byte{
		0xD2, 0x82, // SETB 0x82 (SFR 0x80 bit 2 = SFR_FLASH_EXEC_GO)
		0x20, 0x80, 0xFD, // JB 0x80, $ (wait while SFR 0x80 bit 0 == 1)
		0x74, 0x42, // MOV A, #0x42
	})
	cpu.SetSFRHooks(0x80, nil, func(c *CPU, addr, val byte) {
		if (val & (1 << 2)) != 0 {
			triggered = true
			// Clear busy bit 0 and go bit 2
			c.SetRawSFR(0x80, val&^0x05)
		} else {
			c.SetRawSFR(0x80, val)
		}
	})
	for range 3 {
		cpu.Step()
	}
	if !triggered || cpu.A() != 0x42 {
		t.Fatalf("SFR bit hook failed: triggered=%v, A=0x%02x", triggered, cpu.A())
	}
}

func TestTimer1AndInterruptPriorityPreemption(t *testing.T) {
	// Layout:
	// 0x0000: SJMP 0x0040 (main loop)
	// 0x000B (VecTimer0, low-priority):
	//   INC 0x30 (record Timer0 ISR entry)
	//   ; While inside low-priority Timer0 ISR, Timer1 overflows and preempts Timer0 ISR!
	//   NOP
	//   NOP
	//   MOV 0x32, 0x31 (copy Timer1 ISR counter into 0x32 BEFORE Timer0 ISR exits, proving preemption!)
	//   RETI
	// 0x001B (VecTimer1, high-priority via IP.3 = PT1):
	//   INC 0x31 (record Timer1 ISR entry)
	//   RETI
	var rom [256]byte
	rom[0x0000] = 0x80
	rom[0x0001] = 0x3E // SJMP 0x0040

	// 0x000B: Timer 0 ISR vector -> jump to 0x0050
	rom[0x000B] = 0x02
	rom[0x000C] = 0x00
	rom[0x000D] = 0x50 // LJMP 0x0050

	// 0x001B: Timer 1 ISR (high priority)
	rom[0x001B] = 0x05
	rom[0x001C] = 0x31 // INC 0x31
	rom[0x001D] = 0x32 // RETI

	// 0x0040: Main loop
	rom[0x0040] = 0x80
	rom[0x0041] = 0xFE // SJMP $

	// 0x0050: Timer 0 ISR body (low priority)
	rom[0x0050] = 0x05
	rom[0x0051] = 0x30 // INC 0x30
	// Burn 12 cycles (12 NOPs) so Timer 1 ticks and overflows while still inside Timer 0 ISR
	for i := range 12 {
		rom[0x0052+i] = 0x00 // NOP
	}
	rom[0x005E] = 0x85
	rom[0x005F] = 0x31
	rom[0x0060] = 0x32 // MOV 0x32, 0x31 (src=0x31, dst=0x32)
	rom[0x0061] = 0x32 // RETI

	cpu := newFlatCPU(rom[:])
	// Enable EA (IE.7), ET1 (IE.3), ET0 (IE.1) -> 0x8A
	cpu.SetRawSFR(SFR_IE, 0x8A)
	// Set PT1 (IP.3 = 1) high priority, PT0 (IP.1 = 0) low priority -> 0x08
	cpu.SetRawSFR(SFR_IP, 0x08)
	// TMOD: Timer 1 in Mode 1 (16-bit, 0x10), Timer 0 in Mode 1 (16-bit, 0x01) -> 0x11
	cpu.SetRawSFR(SFR_TMOD, 0x11)
	// Timer 0 about to overflow in 1 tick (0xFFFF), Timer 1 about to overflow in 2 ticks (0xFFFE)
	cpu.SetRawSFR(SFR_TH0, 0xFF)
	cpu.SetRawSFR(SFR_TL0, 0xFF)
	cpu.SetRawSFR(SFR_TH1, 0xFF)
	cpu.SetRawSFR(SFR_TL1, 0xFE)
	// Start TR0 (TCON.4) and TR1 (TCON.6) -> 0x50
	cpu.SetRawSFR(SFR_TCON, 0x50)

	for range 30 {
		cpu.Step()
	}

	if cpu.IRAM[0x30] != 1 {
		t.Fatalf("Timer 0 ISR count = %d, want 1", cpu.IRAM[0x30])
	}
	if cpu.IRAM[0x31] != 1 {
		t.Fatalf("Timer 1 ISR count = %d, want 1", cpu.IRAM[0x31])
	}
	if cpu.IRAM[0x32] != 1 {
		t.Fatalf("High-priority Timer 1 ISR did not preempt low-priority Timer 0 ISR (0x32 = %d, want 1)", cpu.IRAM[0x32])
	}
	if cpu.irqActiveMask != 0 {
		t.Fatalf("irqActiveMask after both RETIs = 0x%02x, want 0", cpu.irqActiveMask)
	}
}

func TestOpcodeTable(t *testing.T) {
	cases := []struct {
		name  string
		code  []byte
		setup func(c *CPU)
		check func(t *testing.T, c *CPU)
	}{
		{"MOV_Rn_imm", []byte{0x78, 0x11}, nil, func(t *testing.T, c *CPU) { // MOV R0, #0x11
			if c.R(0) != 0x11 {
				t.Fatalf("R0 = 0x%02x, want 0x11", c.R(0))
			}
		}},
		{"MOV_direct_imm", []byte{0x75, 0x40, 0x22}, nil, func(t *testing.T, c *CPU) { // MOV 0x40, #0x22
			if got := c.ReadDirect(0x40); got != 0x22 {
				t.Fatalf("0x40 = 0x%02x, want 0x22", got)
			}
		}},
		{"MOV_indirect_imm", []byte{0x76, 0x33}, func(c *CPU) { c.SetR(0, 0x50) }, func(t *testing.T, c *CPU) { // MOV @R0, #0x33
			if got := c.ReadIndirect(0x50); got != 0x33 {
				t.Fatalf("@R0 = 0x%02x, want 0x33", got)
			}
		}},
		{"MOV_A_direct", []byte{0xE5, 0x40}, func(c *CPU) { c.WriteDirect(0x40, 0x77) }, func(t *testing.T, c *CPU) {
			if c.A() != 0x77 {
				t.Fatalf("A = 0x%02x, want 0x77", c.A())
			}
		}},
		{"ADD_A_imm", []byte{0x24, 0x05}, func(c *CPU) { c.SetA(0x10) }, func(t *testing.T, c *CPU) {
			if c.A() != 0x15 {
				t.Fatalf("A = 0x%02x, want 0x15", c.A())
			}
		}},
		{"ADD_A_direct", []byte{0x25, 0x40}, func(c *CPU) { c.SetA(0x10); c.WriteDirect(0x40, 0x05) }, func(t *testing.T, c *CPU) {
			if c.A() != 0x15 {
				t.Fatalf("A = 0x%02x, want 0x15", c.A())
			}
		}},
		{"ADD_A_indirect", []byte{0x26}, func(c *CPU) { c.SetA(0x10); c.SetR(0, 0x50); c.WriteIndirect(0x50, 0x05) }, func(t *testing.T, c *CPU) {
			if c.A() != 0x15 {
				t.Fatalf("A = 0x%02x, want 0x15", c.A())
			}
		}},
		{"ADD_A_Rn", []byte{0x28}, func(c *CPU) { c.SetA(0x10); c.SetR(0, 0x05) }, func(t *testing.T, c *CPU) {
			if c.A() != 0x15 {
				t.Fatalf("A = 0x%02x, want 0x15", c.A())
			}
		}},
		{"ANL_A_imm", []byte{0x54, 0x0F}, func(c *CPU) { c.SetA(0xF5) }, func(t *testing.T, c *CPU) {
			if c.A() != 0x05 {
				t.Fatalf("A = 0x%02x, want 0x05", c.A())
			}
		}},
		{"ANL_direct_A", []byte{0x52, 0x40}, func(c *CPU) { c.SetA(0x0F); c.WriteDirect(0x40, 0xF5) }, func(t *testing.T, c *CPU) {
			if got := c.ReadDirect(0x40); got != 0x05 {
				t.Fatalf("0x40 = 0x%02x, want 0x05", got)
			}
		}},
		{"ORL_A_imm", []byte{0x44, 0x0F}, func(c *CPU) { c.SetA(0xF0) }, func(t *testing.T, c *CPU) {
			if c.A() != 0xFF {
				t.Fatalf("A = 0x%02x, want 0xFF", c.A())
			}
		}},
		{"ORL_direct_imm", []byte{0x43, 0x40, 0x0F}, func(c *CPU) { c.WriteDirect(0x40, 0xF0) }, func(t *testing.T, c *CPU) {
			if got := c.ReadDirect(0x40); got != 0xFF {
				t.Fatalf("0x40 = 0x%02x, want 0xFF", got)
			}
		}},
		{"XRL_A_imm", []byte{0x64, 0xFF}, func(c *CPU) { c.SetA(0x0F) }, func(t *testing.T, c *CPU) {
			if c.A() != 0xF0 {
				t.Fatalf("A = 0x%02x, want 0xF0", c.A())
			}
		}},
		{"XRL_direct_A", []byte{0x62, 0x40}, func(c *CPU) { c.SetA(0xFF); c.WriteDirect(0x40, 0x0F) }, func(t *testing.T, c *CPU) {
			if got := c.ReadDirect(0x40); got != 0xF0 {
				t.Fatalf("0x40 = 0x%02x, want 0xF0", got)
			}
		}},
		{"SJMP", []byte{0x80, 0x05}, nil, func(t *testing.T, c *CPU) { // SJMP +5 from PC=2
			if c.PC != 7 {
				t.Fatalf("PC = %d, want 7", c.PC)
			}
		}},
		{"AJMP", []byte{0x01, 0x10}, nil, func(t *testing.T, c *CPU) { // AJMP within page -> addr11=0x010
			if c.PC != 0x0010 {
				t.Fatalf("PC = 0x%04x, want 0x0010", c.PC)
			}
		}},
		{"LJMP", []byte{0x02, 0x12, 0x34}, nil, func(t *testing.T, c *CPU) {
			if c.PC != 0x1234 {
				t.Fatalf("PC = 0x%04x, want 0x1234", c.PC)
			}
		}},
		{"JZ_taken", []byte{0x60, 0x05}, func(c *CPU) { c.SetA(0) }, func(t *testing.T, c *CPU) {
			if c.PC != 7 {
				t.Fatalf("PC = %d, want 7 (branch taken)", c.PC)
			}
		}},
		{"JZ_not_taken", []byte{0x60, 0x05}, func(c *CPU) { c.SetA(1) }, func(t *testing.T, c *CPU) {
			if c.PC != 2 {
				t.Fatalf("PC = %d, want 2 (branch not taken)", c.PC)
			}
		}},
		{"JNZ_taken", []byte{0x70, 0x05}, func(c *CPU) { c.SetA(1) }, func(t *testing.T, c *CPU) {
			if c.PC != 7 {
				t.Fatalf("PC = %d, want 7 (branch taken)", c.PC)
			}
		}},
		{"JC_taken", []byte{0x40, 0x05}, func(c *CPU) { c.SetCY(true) }, func(t *testing.T, c *CPU) {
			if c.PC != 7 {
				t.Fatalf("PC = %d, want 7 (branch taken)", c.PC)
			}
		}},
		{"JNC_taken", []byte{0x50, 0x05}, func(c *CPU) { c.SetCY(false) }, func(t *testing.T, c *CPU) {
			if c.PC != 7 {
				t.Fatalf("PC = %d, want 7 (branch taken)", c.PC)
			}
		}},
		{"JB_taken", []byte{0x20, 0x00, 0x05}, func(c *CPU) { c.WriteBit(0x00, true) }, func(t *testing.T, c *CPU) {
			if c.PC != 8 {
				t.Fatalf("PC = %d, want 8 (branch taken)", c.PC)
			}
		}},
		{"JNB_taken", []byte{0x30, 0x00, 0x05}, func(c *CPU) { c.WriteBit(0x00, false) }, func(t *testing.T, c *CPU) {
			if c.PC != 8 {
				t.Fatalf("PC = %d, want 8 (branch taken)", c.PC)
			}
		}},
		{"JBC_clears_bit", []byte{0x10, 0x00, 0x05}, func(c *CPU) { c.WriteBit(0x00, true) }, func(t *testing.T, c *CPU) {
			if c.PC != 8 {
				t.Fatalf("PC = %d, want 8 (branch taken)", c.PC)
			}
			if c.ReadBit(0x00) {
				t.Fatal("bit 0x00 not cleared by JBC")
			}
		}},
		{"CJNE_equal_not_taken", []byte{0xB4, 0x10, 0x05}, func(c *CPU) { c.SetA(0x10) }, func(t *testing.T, c *CPU) {
			if c.PC != 3 {
				t.Fatalf("PC = %d, want 3 (branch not taken on equal)", c.PC)
			}
			if c.CY() {
				t.Fatal("CY set on equal comparison, want false")
			}
		}},
		{"CJNE_less_taken_sets_CY", []byte{0xB4, 0x10, 0x05}, func(c *CPU) { c.SetA(0x05) }, func(t *testing.T, c *CPU) {
			if c.PC != 8 {
				t.Fatalf("PC = %d, want 8 (branch taken, A < imm)", c.PC)
			}
			if !c.CY() {
				t.Fatal("CY not set when A < imm")
			}
		}},
		{"DJNZ_Rn_wrap_0x01_no_branch", []byte{0xD8, 0x05}, func(c *CPU) { c.SetR(0, 0x01) }, func(t *testing.T, c *CPU) { // DJNZ R0: 0x01 -> 0x00
			if c.R(0) != 0x00 {
				t.Fatalf("R0 = 0x%02x, want 0x00", c.R(0))
			}
			if c.PC != 2 {
				t.Fatalf("PC = %d, want 2 (no branch, R0 reached 0)", c.PC)
			}
		}},
		{"DJNZ_Rn_wrap_0x00_branches", []byte{0xD8, 0x05}, func(c *CPU) { c.SetR(0, 0x00) }, func(t *testing.T, c *CPU) { // DJNZ R0: 0x00 -> 0xFF (wraps, nonzero)
			if c.R(0) != 0xFF {
				t.Fatalf("R0 = 0x%02x, want 0xFF", c.R(0))
			}
			if c.PC != 7 {
				t.Fatalf("PC = %d, want 7 (branch taken, R0 wrapped to nonzero)", c.PC)
			}
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cpu := newFlatCPU(tc.code)
			if tc.setup != nil {
				tc.setup(cpu)
			}
			cpu.Step()
			tc.check(t, cpu)
		})
	}
}

func TestTimerTicksOncePerMachineCycle(t *testing.T) {
	// 5 NOPs = 5 machine cycles; Timer 0 in 16-bit mode (TMOD=0x01) on clk/4 (CKCON.T0M) must advance by exactly 5.
	cpu := newFlatCPU([]byte{0x00, 0x00, 0x00, 0x00, 0x00})
	cpu.SetRawSFR(SFR_CKCON, 0x09)
	cpu.SetRawSFR(SFR_TMOD, 0x01)
	cpu.SetRawSFR(SFR_TCON, 0x10) // TR0 = 1
	for range 5 {
		cpu.Step()
	}
	got := (uint16(cpu.RawSFR(SFR_TH0)) << 8) | uint16(cpu.RawSFR(SFR_TL0))
	if got != 5 {
		t.Fatalf("Timer 0 after 5 machine cycles = %d, want 5", got)
	}
}

func TestTimersHoldInExternalCounterMode(t *testing.T) {
	const initialCount = 0xFF
	for _, tc := range []struct {
		name                  string
		tmod                  byte
		control, config       byte
		low, high             byte
		wantHigh, wantControl byte
	}{
		{"Timer 0 mode 0", 0x04, SFR_TCON, 0x10, SFR_TL0, SFR_TH0, initialCount, 0x10},
		{"Timer 0 mode 1", 0x05, SFR_TCON, 0x10, SFR_TL0, SFR_TH0, initialCount, 0x10},
		{"Timer 0 mode 2", 0x06, SFR_TCON, 0x10, SFR_TL0, SFR_TH0, initialCount, 0x10},
		{"Timer 0 mode 3", 0x07, SFR_TCON, 0x50, SFR_TL0, SFR_TH0, 0x00, 0xD0},
		{"Timer 1 mode 0", 0x40, SFR_TCON, 0x40, SFR_TL1, SFR_TH1, initialCount, 0x40},
		{"Timer 1 mode 1", 0x50, SFR_TCON, 0x40, SFR_TL1, SFR_TH1, initialCount, 0x40},
		{"Timer 1 mode 2", 0x60, SFR_TCON, 0x40, SFR_TL1, SFR_TH1, initialCount, 0x40},
		{"Timer 2 auto-reload", 0, SFR_T2CON, 0x06, SFR_TL2, SFR_TH2, initialCount, 0x06},
		{"Timer 2 capture", 0, SFR_T2CON, 0x07, SFR_TL2, SFR_TH2, initialCount, 0x07},
		{"Timer 2 RX baud clock", 0, SFR_T2CON, 0x26, SFR_TL2, SFR_TH2, initialCount, 0x26},
		{"Timer 2 TX baud clock", 0, SFR_T2CON, 0x16, SFR_TL2, SFR_TH2, initialCount, 0x16},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const steps = 3 // Enough for one clk/12 tick.
			cpu := newFlatCPU(make([]byte, steps))
			cpu.SetRawSFR(SFR_TMOD, tc.tmod)
			cpu.SetRawSFR(tc.control, tc.config)
			cpu.SetRawSFR(tc.low, initialCount)
			cpu.SetRawSFR(tc.high, initialCount)

			for range steps {
				cpu.Step()
			}

			if got := cpu.RawSFR(tc.low); got != initialCount {
				t.Errorf("low count = %#02x, want %#02x", got, initialCount)
			}
			if got := cpu.RawSFR(tc.high); got != tc.wantHigh {
				t.Errorf("high count = %#02x, want %#02x", got, tc.wantHigh)
			}
			if got := cpu.RawSFR(tc.control); got != tc.wantControl {
				t.Errorf("control register = %#02x, want %#02x", got, tc.wantControl)
			}
		})
	}
}

func TestTimer1WithTimer0Split(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		mode, control, clock           byte
		cycles                         uint32
		initialHigh, wantLow, wantHigh byte
		wantTL0, wantTH0, wantControl  byte
	}{
		{"mode 0 wraps without TF1", 0x03, 0x00, 0x00, 3, 0xff, 0xe0, 0, 0xff, 0xff, 0x00},
		{"mode 1 wraps without TF1", 0x13, 0x00, 0x00, 3, 0xff, 0, 0, 0xff, 0xff, 0x00},
		{"mode 2 reloads without TF1", 0x23, 0x00, 0x00, 3, 0xf7, 0xf7, 0xf7, 0xff, 0xff, 0x00},
		{"mode 3 stops Timer 1", 0x33, 0x00, 0x00, 3, 0xff, 0xff, 0xff, 0xff, 0xff, 0x00},
		{"external mode needs edges", 0x53, 0x00, 0x00, 3, 0xff, 0xff, 0xff, 0xff, 0xff, 0x00},
		{"Timer 1 uses its own fast clock", 0x13, 0x10, ckconT1M, 1, 0xff, 0, 0, 0xff, 0xff, 0x10},
		{"TH0 owns TF1", 0x13, 0x50, 0x00, 3, 0xff, 0, 0, 0, 0, 0xf0},
		{"normal Timer 1 stops with TR1 clear", 0x11, 0x00, 0x00, 3, 0xff, 0xff, 0xff, 0xff, 0xff, 0x00},
		{"normal Timer 1 sets TF1", 0x11, 0x40, 0x00, 3, 0xff, 0, 0, 0xff, 0xff, 0xc0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cpu := newFlatCPU(nil)
			cpu.SetRawSFR(SFR_TMOD, tc.mode)
			cpu.SetRawSFR(SFR_TCON, tc.control)
			cpu.SetRawSFR(SFR_CKCON, tc.clock)
			cpu.SetRawSFR(SFR_TL0, 0xff)
			cpu.SetRawSFR(SFR_TH0, 0xff)
			cpu.SetRawSFR(SFR_TL1, 0xff)
			cpu.SetRawSFR(SFR_TH1, tc.initialHigh)
			cpu.advanceTimers(tc.cycles)

			if low, high := cpu.RawSFR(SFR_TL1), cpu.RawSFR(SFR_TH1); low != tc.wantLow || high != tc.wantHigh {
				t.Errorf("TH1:TL1 = %02x:%02x, want %02x:%02x", high, low, tc.wantHigh, tc.wantLow)
			}
			if low, high := cpu.RawSFR(SFR_TL0), cpu.RawSFR(SFR_TH0); low != tc.wantTL0 || high != tc.wantTH0 {
				t.Errorf("TH0:TL0 = %02x:%02x, want %02x:%02x", high, low, tc.wantTH0, tc.wantTL0)
			}
			if got := cpu.RawSFR(SFR_TCON); got != tc.wantControl {
				t.Errorf("TCON = %02x, want %02x", got, tc.wantControl)
			}
		})
	}
}

func TestTimer2AutoReloadToZero(t *testing.T) {
	// 3 NOPs = 3 machine cycles; Timer 2 starts at 0xFFFE with RCAP2 = 0, so it overflows once
	// after 2 cycles and must reload to 0 (not back to the stale pre-overflow value).
	cpu := newFlatCPU([]byte{0x00, 0x00, 0x00})
	cpu.SetRawSFR(SFR_CKCON, 0x21) // T2M: clk/4
	cpu.SetRawSFR(SFR_TH2, 0xFF)
	cpu.SetRawSFR(SFR_TL2, 0xFE)
	cpu.SetRawSFR(SFR_RCAP2H, 0)
	cpu.SetRawSFR(SFR_RCAP2L, 0)
	cpu.SetRawSFR(SFR_T2CON, 0x04) // TR2 = 1
	for range 3 {
		cpu.Step()
	}
	if (cpu.SFR[SFR_T2CON-0x80] & (1 << 7)) == 0 {
		t.Fatal("TF2 not set after Timer 2 overflow")
	}
	got := (uint16(cpu.RawSFR(SFR_TH2)) << 8) | uint16(cpu.RawSFR(SFR_TL2))
	if got != 1 {
		t.Fatalf("Timer 2 after overflow at cycle 2 + 1 more cycle = %d, want 1 (reload to 0, then +1)", got)
	}
}

func TestTimer2OverflowModes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mode      byte
		start     uint16
		steps     int
		wantCount uint16
		wantTF2   bool
	}{
		{"capture wraps", 0x01, 0xFFFF, 1, 0x0000, true},
		{"capture continues from zero", 0x01, 0xFFFF, 2, 0x0001, true},
		{"auto-reload uses latch", 0x00, 0xFFFF, 1, 0xFFF0, true},
		{"receive baud clock overrides capture", 0x21, 0xFFFE, 1, 0xFFF0, false},
		{"transmit baud clock overrides capture", 0x11, 0xFFFE, 1, 0xFFF0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const reload = 0xFFF0
			cpu := newFlatCPU(make([]byte, tc.steps)) // One machine cycle per NOP.
			cpu.SetRawSFR(SFR_CKCON, ckconT2M|0x01)
			cpu.SetRawSFR(SFR_T2CON, tc.mode|0x04) // TR2
			cpu.SetRawSFR(SFR_TH2, byte(tc.start>>8))
			cpu.SetRawSFR(SFR_TL2, byte(tc.start))
			cpu.SetRawSFR(SFR_RCAP2H, reload>>8)
			cpu.SetRawSFR(SFR_RCAP2L, reload&0xFF)

			for range tc.steps {
				cpu.Step()
			}
			count := uint16(cpu.RawSFR(SFR_TH2))<<8 | uint16(cpu.RawSFR(SFR_TL2))
			if count != tc.wantCount {
				t.Errorf("TH2:TL2 = %#04x, want %#04x", count, tc.wantCount)
			}
			tf2 := cpu.RawSFR(SFR_T2CON)&0x80 != 0
			if tf2 != tc.wantTF2 {
				t.Errorf("TF2 = %t, want %t", tf2, tc.wantTF2)
			}
			latch := uint16(cpu.RawSFR(SFR_RCAP2H))<<8 | uint16(cpu.RawSFR(SFR_RCAP2L))
			if latch != reload {
				t.Errorf("RCAP2 = %#04x, want unchanged %#04x", latch, reload)
			}
		})
	}
}

func TestDW8051InstructionCycles(t *testing.T) {
	for _, tc := range []struct {
		name  string
		code  []byte
		ckcon byte
		want  uint32
	}{
		{"NOP", []byte{0x00}, 0x01, 1},
		{"ADD A,#imm", []byte{0x24, 0x01}, 0x01, 2},
		{"MOV A,direct", []byte{0xE5, 0x30}, 0x01, 2},
		{"SETB bit", []byte{0xD2, 0x00}, 0x01, 2},
		{"MOV direct,#imm", []byte{0x75, 0x30, 0x01}, 0x01, 3},
		{"INC DPTR", []byte{0xA3}, 0x01, 3},
		{"SJMP", []byte{0x80, 0x00}, 0x01, 3},
		{"DJNZ Rn", []byte{0xD8, 0x00}, 0x01, 3},
		{"LJMP", []byte{0x02, 0x00, 0x10}, 0x01, 4},
		{"RET", []byte{0x22}, 0x01, 4},
		{"CJNE A,#imm", []byte{0xB4, 0x00, 0x00}, 0x01, 4},
		{"MUL AB", []byte{0xA4}, 0x01, 5},
		{"DIV AB", []byte{0x84}, 0x01, 5},
		{"MOVX A,@DPTR at the reset stretch", []byte{0xE0}, 0x01, 3},
		{"MOVX @Ri,A with stretch 0", []byte{0xF2}, 0x00, 2},
		{"MOVX @DPTR,A with stretch 7", []byte{0xF0}, 0x07, 9},
	} {
		cpu := newFlatCPU(tc.code)
		if got := cpu.RawSFR(SFR_CKCON); got != 0x01 {
			t.Fatalf("CKCON after reset = 0x%02X, want 0x01", got)
		}
		cpu.SetRawSFR(SFR_CKCON, tc.ckcon)
		if got := cpu.Step(); got != tc.want || cpu.Cycles != uint64(tc.want) {
			t.Errorf("%s: %d cycles (Cycles = %d), want %d", tc.name, got, cpu.Cycles, tc.want)
		}
	}
}

func TestTimerClocksFollowCKCON(t *testing.T) {
	// 12 NOPs = 48 clocks: 4 ticks at clk/12, 12 at clk/4.
	for _, tc := range []struct {
		ckcon byte
		want  [3]byte // TL0, TL1, TL2
	}{{0x01, [3]byte{4, 4, 4}}, {0x09, [3]byte{12, 4, 4}}, {0x11, [3]byte{4, 12, 4}}, {0x21, [3]byte{4, 4, 12}}} {
		cpu := newFlatCPU(make([]byte, 12))
		cpu.SetRawSFR(SFR_CKCON, tc.ckcon)
		cpu.SetRawSFR(SFR_TMOD, 0x11)
		cpu.SetRawSFR(SFR_TCON, 0x50)  // TR0 | TR1
		cpu.SetRawSFR(SFR_T2CON, 0x04) // TR2
		for range 12 {
			cpu.Step()
		}
		if got := [3]byte{cpu.RawSFR(SFR_TL0), cpu.RawSFR(SFR_TL1), cpu.RawSFR(SFR_TL2)}; got != tc.want {
			t.Errorf("CKCON=0x%02X: timers = %v after 12 cycles, want %v", tc.ckcon, got, tc.want)
		}
	}

	// Timer 2 as baud-rate generator (RCLK | TCLK | TR2) counts clk/2 and reloads without TF2.
	cpu := newFlatCPU(make([]byte, 2))
	cpu.SetRawSFR(SFR_RCAP2H, 0xFF)
	cpu.SetRawSFR(SFR_RCAP2L, 0xF0)
	cpu.SetRawSFR(SFR_TH2, 0xFF)
	cpu.SetRawSFR(SFR_TL2, 0xFE)
	cpu.SetRawSFR(SFR_T2CON, 0x34)
	cpu.Step()
	cpu.Step()
	if cpu.RawSFR(SFR_TL2) != 0xF2 || cpu.RawSFR(SFR_T2CON) != 0x34 {
		t.Errorf("baud-rate generator: TL2 = 0x%02X, T2CON = 0x%02X, want 0xF2 (reloaded, +2 per cycle) and no TF2",
			cpu.RawSFR(SFR_TL2), cpu.RawSFR(SFR_T2CON))
	}
}

func TestAutoReloadTimersReloadOnEveryOverflow(t *testing.T) {
	// Timers 0 and 1 in mode 2 on clk/4, reload 0xFD (period 3), counting from 0xFE through one MOVX.
	for _, tc := range []struct {
		name    string
		stretch byte
		want    byte
	}{
		{"2 ticks, one overflow", 0, 0xFD},
		{"9 ticks, three overflows", 7, 0xFE},
	} {
		cpu := newFlatCPU([]byte{0xE0}) // MOVX A,@DPTR: 2 cycles plus the stretch
		cpu.SetRawSFR(SFR_CKCON, ckconT0M|ckconT1M|tc.stretch)
		cpu.SetRawSFR(SFR_TMOD, 0x22)
		for _, sfr := range []byte{SFR_TH0, SFR_TH1} {
			cpu.SetRawSFR(sfr, 0xFD)
		}
		for _, sfr := range []byte{SFR_TL0, SFR_TL1} {
			cpu.SetRawSFR(sfr, 0xFE)
		}
		cpu.SetRawSFR(SFR_TCON, 0x50) // TR0 | TR1
		cpu.Step()
		if tl0, tl1, tcon := cpu.RawSFR(SFR_TL0), cpu.RawSFR(SFR_TL1), cpu.RawSFR(SFR_TCON); tl0 != tc.want || tl1 != tc.want || tcon&0xA0 != 0xA0 {
			t.Errorf("%s: TL0 = 0x%02X, TL1 = 0x%02X, TCON = 0x%02X; want 0x%02X in both with TF0 and TF1 set", tc.name, tl0, tl1, tcon, tc.want)
		}
	}
}

// newIRQTestCPU runs main at 0x0080; each vector holds "INC 0x30+n; RETI" for its natural priority n.
func newIRQTestCPU(main ...byte) *CPU {
	rom := make([]byte, 0x100)
	for n, vec := range []uint16{VecExt0, VecTimer0, VecExt1, VecTimer1, VecSerial, VecTimer2, 0x3B, VecExt2, VecExt2 + 8, VecExt2 + 16, VecExt2 + 24} {
		copy(rom[vec:], []byte{0x05, byte(0x30 + n), 0x32})
	}
	copy(rom[0x80:], main)
	cpu := newFlatCPU(rom)
	cpu.PC = 0x80
	return cpu
}

func TestInterruptLatency(t *testing.T) {
	// SETB EA; INC 0x40 with Timer 0 pending: INC 0x40 runs first, then the 4-cycle vectoring LCALL.
	cpu := newIRQTestCPU(0xD2, 0xAF, 0x05, 0x40)
	cpu.SetRawSFR(SFR_IE, 0x02)
	cpu.SetRawSFR(SFR_TCON, 0x20)
	cpu.Step()
	if cpu.PC != 0x82 {
		t.Fatalf("interrupt taken right after the IE write (PC = 0x%04X)", cpu.PC)
	}
	cpu.Step()
	if cpu.IRAM[0x40] != 1 || cpu.PC != VecTimer0 || cpu.Cycles != 2+2+4 {
		t.Fatalf("IRAM[0x40] = %d, PC = 0x%04X, Cycles = %d; want 1, the Timer 0 vector, 8", cpu.IRAM[0x40], cpu.PC, cpu.Cycles)
	}

	// An IE write from outside Step (a debugger, a test) holds nothing off.
	cpu = newIRQTestCPU(0x05, 0x40)
	cpu.SetRawSFR(SFR_TCON, 0x20)
	cpu.WriteDirect(SFR_IE, 0x82)
	cpu.Step()
	if cpu.PC != VecTimer0 {
		t.Fatalf("PC = 0x%04X after an IE write between steps, want the Timer 0 vector", cpu.PC)
	}

	// RI stays set, so the serial interrupt is pending again as soon as its ISR returns.
	cpu = newIRQTestCPU(0x05, 0x40, 0x05, 0x40)
	cpu.SetRawSFR(SFR_IE, 0x90)
	cpu.SetRawSFR(SFR_SCON, 0x01)
	for range 3 { // INC 0x40 -> vector; INC 0x34; RETI
		cpu.Step()
	}
	if cpu.PC != 0x82 {
		t.Fatalf("interrupt taken right after RETI (PC = 0x%04X)", cpu.PC)
	}
	cpu.Step()
	if cpu.IRAM[0x40] != 2 || cpu.PC != VecSerial {
		t.Fatalf("after RETI + 1: IRAM[0x40] = %d, PC = 0x%04X; want 2 and the serial vector", cpu.IRAM[0x40], cpu.PC)
	}
}

func TestExternalInterrupts(t *testing.T) {
	// IE0/IE1 are cleared on vectoring, edge- or level-triggered (IT0/IT1): a flag left set with no pin
	// to release it would re-enter its ISR forever.
	for _, tcon := range []byte{0x03, 0x02, 0x0C, 0x08} {
		cpu := newIRQTestCPU(0x00)
		cpu.SetRawSFR(SFR_IE, 0x85)
		cpu.SetRawSFR(SFR_TCON, tcon)
		if got := cpu.Step(); got != 1+vectorCycles {
			t.Errorf("TCON=0x%02X: Step returned %d cycles, want NOP + vectoring = %d", tcon, got, 1+vectorCycles)
		}
		if cpu.RawSFR(SFR_TCON)&0x0A != 0 || (cpu.PC != VecExt0 && cpu.PC != VecExt1) {
			t.Errorf("TCON=0x%02X: PC = 0x%04X, TCON = 0x%02X; want a vector with the flag cleared", tcon, cpu.PC, cpu.RawSFR(SFR_TCON))
		}
	}

	// INT2..INT5: EXIF.4..7 enabled by EIE.0..3; software clears the flags.
	for n := range 4 {
		cpu := newIRQTestCPU(0x00, 0x00)
		cpu.SetRawSFR(SFR_IE, 0x80)
		cpu.SetRawSFR(SFR_EXIF, 0x10<<n)
		cpu.Step()
		if cpu.PC != 0x81 {
			t.Fatalf("INT%d taken with EIE = 0 (PC = 0x%04X)", n+2, cpu.PC)
		}
		cpu.SetRawSFR(SFR_EIE, 1<<n)
		cpu.Step()
		if want := VecExt2 + 8*uint16(n); cpu.PC != want || cpu.RawSFR(SFR_EXIF) != 0x10<<n {
			t.Errorf("INT%d: PC = 0x%04X, EXIF = 0x%02X; want 0x%04X with the flag still set", n+2, cpu.PC, cpu.RawSFR(SFR_EXIF), want)
		}
	}

	// A high-priority INT2 (EIP.0) preempts the low-priority Timer 0 ISR.
	cpu := newIRQTestCPU(0x00)
	cpu.SetRawSFR(SFR_IE, 0x82)
	cpu.SetRawSFR(SFR_TCON, 0x20)
	cpu.Step()
	cpu.SetRawSFR(SFR_EIE, 0x01)
	cpu.SetRawSFR(SFR_EIP, 0x01)
	cpu.SetRawSFR(SFR_EXIF, 0x10)
	cpu.Step()
	if cpu.PC != VecExt2 {
		t.Errorf("PC = 0x%04X, want INT2 preempting the Timer 0 ISR", cpu.PC)
	}
}

func TestDualDataPointer(t *testing.T) {
	// MOV DPTR,#0x1234; INC DPS; MOV DPTR,#0x5678; INC DPTR; INC DPS (toggles back); INC DPTR
	cpu := newFlatCPU([]byte{0x90, 0x12, 0x34, 0x05, 0x86, 0x90, 0x56, 0x78, 0xA3, 0x05, 0x86, 0xA3})
	for range 6 {
		cpu.Step()
	}
	dptr0 := uint16(cpu.RawSFR(SFR_DPH))<<8 | uint16(cpu.RawSFR(SFR_DPL))
	dptr1 := uint16(cpu.RawSFR(SFR_DPH1))<<8 | uint16(cpu.RawSFR(SFR_DPL1))
	if dptr0 != 0x1235 || dptr1 != 0x5679 || cpu.RawSFR(SFR_DPS) != 0 {
		t.Fatalf("DPTR0 = 0x%04X, DPTR1 = 0x%04X, DPS = 0x%02X; want 0x1235, 0x5679, 0x00", dptr0, dptr1, cpu.RawSFR(SFR_DPS))
	}
}

func TestIdleModePCONWakesOnInterrupt(t *testing.T) {
	// 0x0000: ORL PCON, #1  (enter Idle Mode)
	// 0x0003: INC 0x30      (runs only after Timer 0 ISR wakes CPU)
	// 0x0005: SJMP $
	// 0x000B (VecTimer0):
	//   INC 0x31
	//   RETI
	var rom [32]byte
	copy(rom[0x0000:], []byte{
		0x43, SFR_PCON, 0x01, // ORL PCON, #1
		0x05, 0x30, // INC 0x30
		0x80, 0xFE, // SJMP $
	})
	copy(rom[VecTimer0:], []byte{
		0x05, 0x31, // INC 0x31
		0x32, // RETI
	})

	cpu := newFlatCPU(rom[:])
	cpu.SetRawSFR(SFR_CKCON, 0x09) // T0M: Timer 0 counts every cycle (clk/4), not every third (clk/12)
	cpu.SetRawSFR(SFR_IE, 0x82)    // EA=1, ET0=1
	cpu.SetRawSFR(SFR_TMOD, 0x01)  // Timer 0 Mode 1 (16-bit)
	cpu.SetRawSFR(SFR_TH0, 0xFF)
	cpu.SetRawSFR(SFR_TL0, 0xF6)  // overflows after 10 cycles
	cpu.SetRawSFR(SFR_TCON, 0x10) // TR0=1

	// Step 1 executes ORL PCON, #1 (2 cycles), entering Idle Mode with PC=0x0003.
	cpu.Step()
	if cpu.PC != 0x0003 || (cpu.RawSFR(SFR_PCON)&0x01) == 0 {
		t.Fatalf("after ORL PCON, #1: PC=0x%04X PCON=0x%02X, want PC=0x0003 PCON.0=1", cpu.PC, cpu.RawSFR(SFR_PCON))
	}

	// Next 5 steps stay halted in Idle Mode: PC must not advance past 0x0003 and IRAM[0x30] stays 0.
	for range 5 {
		cpu.Step()
	}
	if cpu.PC != 0x0003 || cpu.IRAM[0x30] != 0 || cpu.IRAM[0x31] != 0 {
		t.Fatalf("CPU did not stay halted in Idle Mode: PC=0x%04X [0x30]=%d [0x31]=%d", cpu.PC, cpu.IRAM[0x30], cpu.IRAM[0x31])
	}

	// Continue stepping past Timer 0 overflow -> ISR wakes CPU, clears PCON.0, RETI resumes at INC 0x30.
	for range 10 {
		cpu.Step()
	}
	if (cpu.RawSFR(SFR_PCON) & 0x01) != 0 {
		t.Fatalf("PCON.0 still set after wakeup: 0x%02X", cpu.RawSFR(SFR_PCON))
	}
	if cpu.IRAM[0x31] != 1 || cpu.IRAM[0x30] != 1 {
		t.Fatalf("post-wakeup counts: ISR[0x31]=%d main[0x30]=%d, want 1, 1", cpu.IRAM[0x31], cpu.IRAM[0x30])
	}
}

func TestSerialTXInterruptOneShot(t *testing.T) {
	// 0x0000: SJMP 0x0030
	// 0x0023 (VecSerial): INC 0x30; RETI (intentionally leaves TI=1 like v0_1_alpha / polling firmware)
	// 0x0030: INC 0x31; SJMP 0x0030
	var rom [64]byte
	rom[0x0000] = 0x80
	rom[0x0001] = 0x2E // SJMP 0x0030
	copy(rom[VecSerial:], []byte{0x05, 0x30, 0x32})
	copy(rom[0x0030:], []byte{0x05, 0x31, 0x80, 0xFC})

	cpu := newFlatCPU(rom[:])
	cpu.SetRawSFR(SFR_IE, 0x90)   // EA=1, ES=1
	cpu.SetRawSFR(SFR_SCON, 0x52) // TI=1, RI=0
	cpu.SetSerialTIPending(true)

	for range 20 {
		cpu.Step()
	}
	if cpu.IRAM[0x30] != 1 {
		t.Fatalf("serial ISR count = %d, want 1 (one-shot TI dispatch)", cpu.IRAM[0x30])
	}
	if cpu.IRAM[0x31] == 0 {
		t.Fatal("main loop did not execute after one-shot TI ISR")
	}
}

func TestResetPreservesIRAM(t *testing.T) {
	cpu := newFlatCPU(nil)
	cpu.PC = 0x1234
	cpu.SetRawSFR(SFR_SP, 0x42)
	cpu.SetRawSFR(SFR_PSBANK, 0x03)
	cpu.SetRawSFR(SFR_P0, 0x12)
	cpu.IRAM[0x10] = 0xAA // lower IRAM (0x00..0x7F)
	cpu.IRAM[0x7F] = 0x55
	cpu.IRAM[0x80] = 0xBE // upper IRAM (0x80..0xFF)
	cpu.IRAM[0xFF] = 0xEF

	cpu.Reset()

	if cpu.PC != VecReset {
		t.Fatalf("PC = 0x%04X, want 0x%04X", cpu.PC, VecReset)
	}
	if cpu.SP() != 0x07 || cpu.RawSFR(SFR_PSBANK) != 0x01 || cpu.RawSFR(SFR_P0) != 0xFF {
		t.Fatalf("SFRs not reset: SP=0x%02X PSBANK=0x%02X P0=0x%02X",
			cpu.SP(), cpu.RawSFR(SFR_PSBANK), cpu.RawSFR(SFR_P0))
	}
	for _, tc := range []struct {
		addr byte
		want byte
	}{
		{0x10, 0xAA},
		{0x7F, 0x55},
		{0x80, 0xBE},
		{0xFF, 0xEF},
	} {
		if got := cpu.IRAM[tc.addr]; got != tc.want {
			t.Fatalf("IRAM[0x%02X] = 0x%02X after Reset(), want 0x%02X", tc.addr, got, tc.want)
		}
	}
}
