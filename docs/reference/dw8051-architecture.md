# DW8051 CPU Architecture and Instruction Timing

This note covers the Synopsys DW8051 CPU execution model, 4-clock machine cycle, instruction cycle counts, dual data pointers, power-saving modes, and reset behavior, along with how [`pkg/mcs51`](../../pkg/mcs51) models them.

---

## Machine Cycle and CPU Timing Model

### Hardware behavior

Unlike the classic Intel 8051—which uses 12 oscillator clocks per instruction (machine) cycle—the DW8051 executes with a **4-clock instruction cycle** consisting of four positive-edge-triggered `clk` phases labeled `C1`, `C2`, `C3`, and `C4`. Each `clk` period is one CPU cycle, so one DW8051 instruction cycle equals `4 clk` cycles.

While binary-compatible with standard 8051 object code (flags, arithmetic results, and addressing modes match), instruction execution takes **1 to 5 instruction cycles** (`4` to `20 clk` cycles) for non-`MOVX` opcodes, and **2 to 9 instruction cycles** (`8` to `36 clk` cycles) for external data `MOVX` instructions depending on the stretch count in `CKCON.2:0`. Across the 255 defined opcodes (plus reserved `0xA5`), 150 execute 3x faster than a 12-clock 8051 at the same clock frequency, yielding an average ~2.5x speedup; software delay loops written for 12-clock 8051 cores run faster unless recalibrated.

### Applicability to RTL837x

- **Confirmed:** RTL837x embeds a 4-clock DW8051 core. Both vendor Keil C51 firmware and open-source SDCC (`RTLPlayground`) firmware program `CKCON` (`0x8E`) and DW8051 4-clock timer/baud dividers.
- **Confirmed *(for managed images and `RTLPlayground`)*:** Emulated wall-clock timing in `rtl51` uses `SystemClockHz = 125_000_000` (`125 MHz`), giving `CyclesPerSecond = 31_250_000` instruction cycles per second (`32 ns` per instruction cycle). Unmanaged images select `20.8 MHz` via `Reg 0x6040[5:4] = 3`, making fixed `CyclesPerSecond` wall-clock intervals ~6x fast on unmanaged firmware; see [`rtl837x-core-configuration.md`](rtl837x-core-configuration.md#system-clock-and-timebase).

### Implementation

- Source: [`pkg/mcs51/opcodes.go`](../../pkg/mcs51/opcodes.go) (`dwCycles`, `CPU.Step`), [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`CPU.StepTimersAndInterrupts`, `CPU.dispatchISR`), [`pkg/rtl837x/soc.go`](../../pkg/rtl837x/soc.go) (`SystemClockHz`, `clocksPerCycle`, `CyclesPerSecond`, `SoC.StepBatch`)
- Relevant constants: `clocksPerCycle = 4`, `movxBaseCycles = 2`, `ckconStretch = 0x07`, `vectorCycles = 4`, `cyclesPerClk12 = 3`

`CPU.Step()` executes instructions atomically at instruction-cycle granularity rather than simulating individual `C1`–`C4` clock edges:

1. Clears the single-instruction interrupt hold-off latch (`irqInhibit`).
2. If Idle Mode (`PCON.0`) is set, advances `CPU.Cycles` by `1` instruction cycle, ticks timers/interrupts for `1` cycle, and returns without fetching an opcode.
3. Otherwise fetches the opcode at `PC`, looks up its cycle count `cyc` in `dwCycles[op]` (computing `2 + (CKCON & 0x07)` when `dwCycles[op] == 0` for `MOVX`), executes the architectural state update, adds `cyc` to `CPU.Cycles`, and calls `StepTimersAndInterrupts(cyc)`.
4. If an enabled interrupt is taken at the end of the step, `dispatchISR()` adds `vectorCycles` (`4` instruction cycles for the hardware `LCALL`) to `CPU.Cycles` and advances timers by those `4` cycles as well. `Step()` returns the total elapsed instruction cycles (`cyc` or `cyc + 4`).

### Tests

- Existing:
  - [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go): `TestDW8051InstructionCycles`, `TestOpcodeTable`, `TestArithmeticAndFlags`, `TestTimerTicksOncePerMachineCycle`
  - [`pkg/rtl837x/regression_test.go`](../../pkg/rtl837x/regression_test.go): `TestSecondTicksOnEveryPeriodBoundary`
- Needed:
  - Exhaustive table check asserting every non-`MOVX` entry in `dwCycles` against its instruction length/class if `dwCycles` is ever refactored.

### References

- Synopsys DW8051 Databook v3.2a, Ch. 1 "DW8051 MacroCell Performance Overview" & "Application Software Compatibility", pp. 1-4–1-6
- Synopsys DW8051 Databook v3.2a, Ch. 2 "Instruction Set", "Instruction Timing", & "CPU Timing", pp. 2-16–2-25

### Caveats

- Sub-instruction bus phases (`C1`–`C4`), `mem_ale` transitions, and external pin setup/hold times are not modeled; all SFR hooks and memory reads/writes take effect synchronously within `CPU.Step()`.

---

## Opcode Instruction-Cycle Summary

### Hardware behavior

For most DW8051 instructions, the instruction-cycle count equals the number of program-memory byte fetches, except where internal ALU sequencing, stack/pointer updates, or external bus stretches add cycles:

- **1 cycle:** Register/indirect ALU ops (`ADD`/`ADDC`/`SUBB`/`ANL`/`ORL`/`XRL` `A, Rn` and `A, @Ri`), `INC`/`DEC` (`A`, `Rn`, `@Ri`), accumulator rotates/bit ops (`RL`, `RLC`, `RR`, `RRC`, `CLR A`, `CPL A`, `SWAP A`, `DA A`), carry ops (`CLR C`, `SETB C`, `CPL C`), register/indirect `MOV` and `XCH`/`XCHD` (`A <-> Rn`, `A <-> @Ri`), `NOP` (`0x00`), and reserved opcode `0xA5` (executes as a 1-byte, 1-cycle `NOP`).
- **2 cycles:** Immediate and direct-addressed ALU ops (`#data` and `direct`, except `ANL`/`ORL`/`XRL direct, #data`), `INC direct`, `DEC direct`, 2-byte `MOV` (`A, direct`, `direct, A`, `A, #data`, `Rn, #data`, `@Ri, #data`, `Rn, direct`, `direct, Rn`, `@Ri, direct`, `direct, @Ri`), `PUSH direct`, `POP direct`, `XCH A, direct`, and direct-bit Boolean transfers/modifications (`CLR bit`, `SETB bit`, `CPL bit`, `ANL`/`ORL C, [/]bit`, `MOV C, bit`, `MOV bit, C`).
- **3 cycles:** `INC DPTR` (`0xA3`, 1 byte), `MOV DPTR, #data16`, `MOV direct, direct` (`0x85`, encoded with source byte before destination byte), `MOV direct, #data`, `ANL`/`ORL`/`XRL direct, #data`, `MOVC A, @A+DPTR`, `MOVC A, @A+PC`, `JMP @A+DPTR`, `AJMP addr11`, `ACALL addr11`, `SJMP rel`, `JC`/`JNC`/`JZ`/`JNZ rel`, and `DJNZ Rn, rel`.
- **4 cycles:** `LJMP addr16`, `LCALL addr16`, `RET` (`0x22`, 1 byte), `RETI` (`0x32`, 1 byte), `JB`/`JNB`/`JBC bit, rel`, all `CJNE` variants (`0xB4`–`0xBF`), and `DJNZ direct, rel` (`0xD5`).
- **5 cycles:** `MUL AB` (`0xA4`, 1 byte) and `DIV AB` (`0x84`, 1 byte).
- **2–9 cycles (configurable):** `MOVX A, @DPTR` (`0xE0`), `MOVX A, @Ri` (`0xE2`–`0xE3`), `MOVX @DPTR, A` (`0xF0`), and `MOVX @Ri, A` (`0xF2`–`0xF3`) take `2 + CKCON[2:0]` instruction cycles (reset default `CKCON = 0x01` gives `3` cycles). Inspection of `Table 2-4` shows that branch cycle counts in DW8051 do not vary between taken and not-taken paths.

### Applicability to RTL837x

- **Confirmed:** Full 8051 instruction set including `0xA5` reserved `NOP` and variable-length `MOVX` applies directly to RTL837x.

### Implementation

- Source: [`pkg/mcs51/opcodes.go`](../../pkg/mcs51/opcodes.go) (`dwCycles`, `CPU.Step`), [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`PSW` flag helpers, `PushByte`/`PopByte`, `PushPC`/`PopPC`)
- Relevant registers/constants: `SFR_PSW` (`0xD0`), `SFR_ACC` (`0xE0`), `SFR_B` (`0xF0`), `SFR_SP` (`0x81`), `SFR_CKCON` (`0x8E`)

### Tests

- Existing: [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go) — `TestDW8051InstructionCycles`, `TestOpcodeTable`, `TestArithmeticAndFlags`, `TestMOVDirectSrcDstAndBankTrampoline`
- Needed: Dedicated unit test for reserved opcode `0xA5` advancing `PC` by `1` and `Cycles` by `1` without side effects.

### References

- Synopsys DW8051 Databook v3.2a, Ch. 2 Table 2-4 "DW8051 Instruction Set", pp. 2-17–2-23
- Synopsys DW8051 Databook v3.2a, Ch. 2 "Stretch Memory Cycles" & Table 2-5, pp. 2-25–2-26
- Synopsys DW8051 Databook v3.2a, Ch. 2 Table 2-8 "PSW Register – SFR D0h", p. 2-33

### Caveats

- None beyond instruction-atomic stepping (stretch cycles add to elapsed instruction cycles and timer ticks at the end of `MOVX`, rather than stretching an external hardware strobe line).

---

## Dual Data Pointers (`DPTR0`, `DPTR1`, `DPS`)

### Hardware behavior

The DW8051 provides two 16-bit data pointers to accelerate memory block copies without saving and restoring `DPTR`:

- **`DPTR0`:** `DPL0` (`0x82`) and `DPH0` (`0x83`), reset to `0x0000`.
- **`DPTR1`:** `DPL1` (`0x84`) and `DPH1` (`0x85`), reset to `0x0000`.
- **`DPS` (`0x86`):** Data Pointer Select register, reset to `0x00`. Bit 0 (`SEL`) chooses the active pointer (`0` = `DPTR0`, `1` = `DPTR1`) for all `DPTR`-indexed instructions (`MOV DPTR, #data16`, `INC DPTR`, `MOVC A, @A+DPTR`, `JMP @A+DPTR`, `MOVX A, @DPTR`, `MOVX @DPTR, A`). Bits `7:1` are unimplemented and hardwired to read as `0`, allowing `INC DPS` (`0x05 0x86`) to toggle between `DPTR0` and `DPTR1` in a single 2-cycle instruction.

### Applicability to RTL837x

- **Confirmed *(architectural)*:** Dual `DPTR` is non-optional in `DW8051_core` (`Table 1-1, p. 1-8`), though none of the 16 inspected Keil C51 or SDCC (`RTLPlayground`) images touch `DPS` (`0x86`).

### Implementation

- Source: [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`CPU.dpl`, `CPU.DPTR`, `CPU.SetDPTR`, `CPU.WriteDirect`)
- Relevant registers/constants: `SFR_DPL` (`0x82`), `SFR_DPH` (`0x83`), `SFR_DPL1` (`0x84`), `SFR_DPH1` (`0x85`), `SFR_DPS` (`0x86`), `dpsSel = 1 << 0`

### Tests

- Existing: [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go) — `TestDualDataPointer`
- Needed: Test `JMP @A+DPTR` and `MOVC A, @A+DPTR` when `DPS.0 = 1`.

### References

- Synopsys DW8051 Databook v3.2a, Ch. 1 Table 1-1, p. 1-8
- Synopsys DW8051 Databook v3.2a, Ch. 2 "Dual Data Pointers" & Table 2-6/2-7, pp. 2-26–2-31

### Caveats

- Direct SFR accesses to `0x82`/`0x83` always address `DPTR0` and `0x84`/`0x85` always address `DPTR1`; only instructions whose mnemonic names `DPTR` consult `DPS.0`.

---

## Power-Saving Modes (`PCON` Idle and Stop Modes)

### Hardware behavior

`PCON` (`0x87`, reset `0x30`, `bits 5:4` hardwired to `1`) controls low-power execution via bit 0 (`IDLE`) and bit 1 (`STOP`), alongside general-purpose software flags `GF0`/`GF1` (`PCON.2:3`) and Serial Port 0 baud doubler `SMOD0` (`PCON.7`):

- **Idle Mode (`PCON.0 = 1`):** Enters Idle Mode upon completion of the instruction that sets `PCON.0`. Instruction fetching and CPU execution suspend while internal registers retain their values and `idle_mode_n` asserts low. Because `clk` is not gated internally inside `DW8051_core`, on-chip timers and serial ports continue running. Idle Mode exits when:
  1. **Any enabled interrupt** is asserted: hardware clears `PCON.0`, vectors to the ISR, and `RETI` returns to the instruction immediately following the instruction that set `PCON.0`.
  2. **Reset (`por_n` or `rst_in_n`)** is asserted: hardware resets SFRs and restarts execution at `0x0000`.
- **Stop Mode (`PCON.1 = 1`):** Suspends CPU processing, resets the internal cycle counter so internal flip-flops stop toggling, and asserts `stop_mode_n` low (expecting external logic to gate `clk`). Note an internal databook discrepancy on exit: `p. 3-57` states Stop Mode can *only* be exited via power-on reset (`por_n`, not `rst_in_n` or external interrupts), whereas `Table 2-1, p. 2-3` and `Appendix B, p. B-3` refer generically to "reset".

### Applicability to RTL837x

- **Confirmed (Idle Mode):** Exercised by unmanaged firmware (`SWTG118AS-v1.0-unmanaged.bin@0x1F8F: 43 87 01`) and `RTLPlayground` (`@0x050C` and `@0x1555: 43 87 01`) executing `ORL PCON, #0x01`.
- **Inferred unused / Not modeled (Stop Mode):** No `PCON.1` write appears in inspected RTL837x switch images; Stop Mode is not modeled in `pkg/mcs51`.

### Implementation

- Source: [`pkg/mcs51/opcodes.go`](../../pkg/mcs51/opcodes.go) (`CPU.Step` Idle Mode check), [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`CPU.dispatchISR` clearing `PCON.0`)
- Relevant registers: `SFR_PCON` (`0x87`, bit `0x01` = `IDLE`, bit `0x80` = `SMOD0`)

### Tests

- Existing: [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go) — `TestIdleModePCONWakesOnInterrupt`
- Needed: Verify that a pending *disabled* interrupt flag (with `EA = 0` or individual `IE` bit `= 0`) does not clear `PCON.0` or wake the CPU from Idle Mode.

### References

- Synopsys DW8051 Databook v3.2a, Ch. 3 "Power Saving Modes", "Idle Mode", & "Stop Mode", Tables 3-23 & 3-24, pp. 3-54–3-60
- Synopsys DW8051 Databook v3.2a, Appendix B "Stop Mode", p. B-3

### Caveats

- Stop Mode (`PCON.1`) is not modeled; setting `PCON.1` does not halt `CPU.Step()`.

---

## Reset Behavior

### Hardware behavior

The DW8051 provides two active-low reset inputs:

- **Power-On Reset (`por_n`):** Asynchronous entry (must be held low for at least `2 clk` cycles; synchronized on release). Immediately aborts the in-flight operation, asserts `rst_out_n`, resets all internal SFRs to their Table 2-7 reset values, and starts fetching from `0x0000` after release.
- **Standard Reset (`rst_in_n`):** Sampled during `C4` of each instruction cycle; requires 2 consecutive low samples (at least `8 clk` cycles) to enter reset, then resets SFRs and restarts at `0x0000` upon release.

All internal DW8051 SFRs reset to `0x00` except those with non-zero defaults or hardwired read-only `0`/`1` bit positions (`Table 2-6` & `Table 2-7`): `SP = 0x07`, `PCON = 0x30` (`bits 5:4` read as `1`), `CKCON = 0x01`, `EXIF = 0x08` (`bit 3` reads as `1`, `bits 2:0` read as `0`), `IP = 0x80` (`bit 7` reads as `1`), `EICON = 0x40` (`bit 6` reads as `1`, `bits 2:0` read as `0`), `EIE = 0xE0` (`bits 7:5` read as `1`), and `EIP = 0xE0` (`bits 7:5` read as `1`), while `DPS` (`0x86`) hardwires `bits 7:1` to `0` (`SPC_FNC` at `0x8F` similarly hardwires `bits 7:1` to `0`).

Neither `por_n` nor `rst_in_n` clears external or internal RAM (`IRAM` contents are unaffected by hardware reset).

### Applicability to RTL837x

- **Confirmed:** Power-on boot starts at `0x0000` with `PSBANK = 0x01` (selecting Bank 1 above the 16 KB common window). RTL837x also supports software-triggered chip and NIC resets through switchcore register `RegReset` (`0x0024`), handled in [`pkg/rtl837x/soc.go`](../../pkg/rtl837x/soc.go) (`SoC.softReset`) and [`pkg/rtl837x/asic.go`](../../pkg/rtl837x/asic.go).

### Implementation

- Source: [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`CPU.Reset`), [`pkg/rtl837x/soc.go`](../../pkg/rtl837x/soc.go) (`SoC.softReset`, `SoC.resetSCON`)
- Relevant constants: `VecReset = 0x0000`, `ckconReset = 0x01`

### Tests

- Existing:
  - [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go): `TestDW8051InstructionCycles` (verifies `CKCON` reset value `0x01`)
  - [`pkg/rtl837x/reset_test.go`](../../pkg/rtl837x/reset_test.go): `TestNICResetBitResetsOnlyNIC`, `TestChipSoftResetClearsVolatileStateAndPreservesNVRAMAndAttachments`, `TestStandaloneASICResetBits`
- Needed:
  - Dedicated unit test in `pkg/mcs51` checking SFR reset defaults after mutating CPU state and calling `CPU.Reset()`.

### References

- Synopsys DW8051 Databook v3.2a, Ch. 2 Table 2-1 (`por_n`, `rst_in_n`, `rst_out_n`), p. 2-3, & Tables 2-6 & 2-7 "Special Function Registers" / "Reset Values", pp. 2-28–2-32
- Synopsys DW8051 Databook v3.2a, Ch. 3 "Reset", "Power On Reset", & "Standard Reset", pp. 3-50–3-54

### Caveats

- Reset pin pulse-width sampling (`2 clk` vs. `8 clk`) is not modeled; `CPU.Reset()` and `SoC.softReset()` take effect synchronously.
- On the RTL837x SoC wrapper, `SoC.softReset()` clears `CPU.XDATA` (`64 KB`) in addition to calling `CPU.Reset()`, and `SoC.resetSCON()` initializes `SCON` to `0x52` (`SM1 = 1`, `REN = 1`, `TI = 1`) rather than `0x00` so polling UART `putchar` routines (`JNB TI, $` / `JBC TI, $`) can transmit immediately without waiting for shift-register timing.
