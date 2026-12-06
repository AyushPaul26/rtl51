# DW8051 Interrupt Controller

This note documents the Synopsys DW8051 standard (6-source) and extended (13-source) interrupt units, priority arbitration, flag semantics, interrupt latency, and how [`pkg/mcs51`](../../pkg/mcs51) and [`pkg/rtl837x`](../../pkg/rtl837x) model them.

---

## Interrupt Sources, Vectors, and Control SFRs

### Hardware behavior

The synthesis parameter `extd_intr` selects either the **6-source standard interrupt unit** (`DW8051_intr_0`, `extd_intr = 0`) or the **13-source extended interrupt unit** (`DW8051_intr_1`, `extd_intr = 1`). When an optional peripheral is excluded at synthesis time (`timer2 = 0` removes Timer 2; `serial = 1` removes Serial Port 1; `serial = 0` removes both serial ports), its interrupt never fires even if software writes its enable or flag bits.

| Natural Priority | Source | Vector | Flag Bit(s) | Auto-Clear on ISR Entry? | Enable Bit | Priority Bit | Unit |
| :---: | :--- | :---: | :--- | :--- | :--- | :--- | :--- |
| 0 (highest) | `pfi` (Power-fail, level, active high) | `0x0033` | `EICON.4` (`PFI`) | No (SW clears) | `EICON.5` (`EPFI`, ignores `EA`) | Fixed highest | Extended |
| 1 | `int0_n` (External 0, active low) | `0x0003` | `TCON.1` (`IE0`) | Yes if `IT0 = 1`; pin-driven if `IT0 = 0` | `IE.0` (`EX0`) | `IP.0` (`PX0`) | Standard |
| 2 | Timer 0 overflow | `0x000B` | `TCON.5` (`TF0`) | Yes | `IE.1` (`ET0`) | `IP.1` (`PT0`) | Standard |
| 3 | `int1_n` (External 1, active low) | `0x0013` | `TCON.3` (`IE1`) | Yes if `IT1 = 1`; pin-driven if `IT1 = 0` | `IE.2` (`EX1`) | `IP.2` (`PX1`) | Standard |
| 4 | Timer 1 overflow | `0x001B` | `TCON.7` (`TF1`) | Yes | `IE.3` (`ET1`) | `IP.3` (`PT1`) | Standard |
| 5 | Serial Port 0 RX/TX | `0x0023` | `SCON0.0` (`RI_0`) / `SCON0.1` (`TI_0`) | No (SW clears) | `IE.4` (`ES0`) | `IP.4` (`PS0`) | Standard |
| 6 | Timer 2 overflow / external | `0x002B` | `T2CON.7` (`TF2`) / `T2CON.6` (`EXF2`) | No (SW clears) | `IE.5` (`ET2`) | `IP.5` (`PT2`) | Standard (`timer2=1`) |
| 7 | Serial Port 1 RX/TX | `0x003B` | `SCON1.0` (`RI_1`) / `SCON1.1` (`TI_1`) | No (SW clears) | `IE.6` (`ES1`) | `IP.6` (`PS1`) | Extended (`serial=2`) |
| 8 | `int2` (External 2, rising edge) | `0x0043` | `EXIF.4` (`IE2`) | No (SW clears) | `EIE.0` (`EX2`) | `EIP.0` (`PX2`) | Extended |
| 9 | `int3_n` (External 3, falling edge) | `0x004B` | `EXIF.5` (`IE3`) | No (SW clears) | `EIE.1` (`EX3`) | `EIP.1` (`PX3`) | Extended |
| 10 | `int4` (External 4, rising edge) | `0x0053` | `EXIF.6` (`IE4`) | No (SW clears) | `EIE.2` (`EX4`) | `EIP.2` (`PX4`) | Extended |
| 11 | `int5_n` (External 5, falling edge) | `0x005B` | `EXIF.7` (`IE5`) | No (SW clears) | `EIE.3` (`EX5`) | `EIP.3` (`PX5`) | Extended |
| 12 (lowest) | `wdti` (External watchdog, rising edge) | `0x0063` | `EICON.3` (`WDTI`) | No (SW clears) | `EIE.4` (`EWDI`) | `EIP.4` (`PWDI`) | Extended |

Global masking: `IE.7` (`EA`) masks every interrupt source **except `pfi`**, which is enabled solely by `EICON.5` (`EPFI = 1`) regardless of `EA`.

Control SFR addresses and bit-addressability:

- **`IE` (`0xA8`, bit-addressable, reset `0x00`):** `[EA, ES1, ET2, ES0, ET1, EX1, ET0, EX0]`. (`ES1` reads as `0` when `extd_intr = 0`.)
- **`IP` (`0xB8`, bit-addressable, reset `0x80`):** `[1, PS1, PT2, PS0, PT1, PX1, PT0, PX0]`. (`IP.7` reads as `1`; `PS1` reads as `0` when `extd_intr = 0`.)
- **`EXIF` (`0x91`, *not* bit-addressable, reset `0x08`):** `[IE5, IE4, IE3, IE2, 1, 0, 0, 0]`. Present when `extd_intr = 1`.
- **`EICON` (`0xD8`, bit-addressable, reset `0x40`):** `[SMOD1, 1, EPFI, PFI, WDTI, 0, 0, 0]`. (`EPFI`, `PFI`, `WDTI` read as `0` when `extd_intr = 0`.)
- **`EIE` (`0xE8`, bit-addressable, reset `0xE0`):** `[1, 1, 1, EWDI, EX5, EX4, EX3, EX2]`. Present when `extd_intr = 1`.
- **`EIP` (`0xF8`, bit-addressable, reset `0xE0`):** `[1, 1, 1, PWDI, PX5, PX4, PX3, PX2]`. Present when `extd_intr = 1`.

### Applicability to RTL837x

- **Confirmed (`extd_intr = 1`):** Unmanaged (`SWTG118AS-v1.0-unmanaged@0x2018`), `RTLPlayground` (`@0x1599`), and managed runtimes (`C6_RF@0x30E7`) write `EIE` (`0xE8`), `EIP` (`0xF8`), and `EXIF` (`0x91`) (see [`rtl837x-core-configuration.md`](rtl837x-core-configuration.md#interrupt-wiring-and-optional-dw8051-features-not-evidenced)):
  - `ET0` (`0x000B`) and `EX1` (`int1_n`, `0x0013`, wired to NIC RX `RegNICIntSts` / `NIC.PumpIRQ` in [`pkg/rtl837x/nic.go`](../../pkg/rtl837x/nic.go)) are used by all 16 inspected images.
  - `ES0` (`0x0023`) has an RX ISR only in `RTLPlayground` (`0x017B`) and in the 4 KB bootloader of managed full flash dumps (`SWTG018AS-A`, `SWTG115AS`, `SWTG118AS-v2.0`, `SWTG124AS`); in managed update runtimes and unmanaged images, `0x0023` holds mid-function code.
- **Strong evidence (`EX0`, `INT2`, `INT3`):**
  - `EX0` (`int0_n`, `0x0003`) is enabled (`SETB EX0`) **only** by the unmanaged images (`SWTG118AS-v1.0-unmanaged@0x1F3F: d2 a8`, `SWTG024AS-v2-RTL8372N`), right after writing switchcore `Reg 0x5F84 = 0x42` and `Reg 0x5F34 = 0x03FF`; their ISR increments `IRAM[0x1D]`. `RTLPlayground` (`putchar('X')` at `0x0454`) and managed update runtimes (`INC IRAM[0x51]`) install an ISR that re-arms `EX0` internally, **but their init routines explicitly `CLR EX0` (`C2 A8`)**; managed full-dump bootloaders reuse `0x0003` for code. Unmodeled in `pkg/rtl837x`.
  - `INT2` (`0x0043`, low priority) and `INT3` (`0x004B`, high priority via `SETB PX3`) are enabled in unmanaged images and `RTLPlayground`: `INT2` clears `EXIF.4`, executes `ORL PCON, #0x01` (Idle Mode), and adds `10` to `IRAM[0x1E]` (`'Z'` in `RTLPlayground`), while `INT3` clears `EXIF.5` and adds `20` to `IRAM[0x1E]` (`'W'` in `RTLPlayground`). A pause/sleep & wake purpose is **Inferred**, and whether *only* high-priority `INT3` can wake the CPU from `PCON.0` while `INT2` is in service is **uncertain** (`Databook p. 3-55` states any enabled interrupt clears `IDLE`). Managed full-dump bootloaders set `EX2`/`EX3`/`PX3` with code at `0x0043`/`0x004B`, while managed runtimes clear `EIE = 0x00` (`F5 E8`). Unmodeled in `pkg/rtl837x`.
- **Strong evidence / Inferred unused:** `ET1` (`0x001B`), `ET2` (`0x002B`, Timer 2 runs only as a baud generator where `TF2` never sets), `INT4` (`0x0053`), `INT5` (`0x005B`), `Serial Port 1` (`ES1`, `0x003B`), `pfi` (`0x0033`), and `wdti` (`0x0063`) never contain an `LJMP` in any of the 16 images—their vector slots hold ordinary code, constant tables, or `RETI` stubs (`pfi`/`wdti`/`ES1`/`EICON` are not modeled in `pkg/mcs51`; `ET1`, `ET2`, and `INT2`–`INT5` are modeled).

### Implementation

- Source: [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`CPU.checkInterrupts`, `CPU.tryDispatchPriorityLevel`, `CPU.dispatchISR`), [`pkg/rtl837x/nic.go`](../../pkg/rtl837x/nic.go) (`NIC.PumpIRQ`)
- Relevant constants: `VecExt0` (`0x0003`), `VecTimer0` (`0x000B`), `VecExt1` (`0x0013`), `VecTimer1` (`0x001B`), `VecSerial` (`0x0023`), `VecTimer2` (`0x002B`), `VecExt2` (`0x0043`), `extInterrupts = 4`, `exifFlagShift = 4`, `extVectorStep = 8`

### Tests

- Existing:
  - [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go): `TestTimer1AndInterruptPriorityPreemption`, `TestInterruptLatency`, `TestExternalInterrupts`, `TestIdleModePCONWakesOnInterrupt`, `TestSerialTXInterruptOneShot`
  - [`pkg/rtl837x/nic_test.go`](../../pkg/rtl837x/nic_test.go): `TestNICRXInterruptFlow`
- Needed:
  - Simultaneous pending interrupts at the same programmed priority level resolving strictly in natural priority order (`EX0 > ET0 > EX1 > ET1 > ES0 > ET2 > INT2..INT5`).

### References

- Synopsys DW8051 Databook v3.2a, Ch. 2 Tables 2-6 & 2-7 (SFR reset values and hardwired bits), pp. 2-28–2-32
- Synopsys DW8051 Databook v3.2a, Ch. 3 "Interrupts", "803x/805x Compatibility", "Interrupt SFRs", & "Interrupt Masking", Tables 3-14–3-22, pp. 3-37–3-48

### Caveats

- `PFI` (`0x0033`), `WDTI` (`0x0063`), `ES1` (`0x003B`), and `EICON` (`0xD8`) are not modeled in `pkg/mcs51`.
- See external-pin and UART TX one-shot caveats in the sections below.

---

## Priority Arbitration and Nesting

### Hardware behavior

Interrupt arbitration occurs in two stages:

1. **Priority level:** Three hardware priority levels exist when `extd_intr = 1` (two when `extd_intr = 0`):
   - **Highest:** `pfi` only (cannot be preempted by any interrupt).
   - **High:** Any source with its `IP` or `EIP` bit set to `1`. Can preempt an active Low-priority ISR, and when `extd_intr = 1` can be preempted only by `pfi`.
   - **Low:** Any source with its `IP` or `EIP` bit cleared to `0`. Can only be entered when no ISR is currently active.
2. **Natural priority:** Simultaneous requests within the same priority level (both High or both Low) are resolved by fixed natural priority (`1` through `12` in the table above; e.g., `int0_n` beats `int2` when both are programmed High). Natural priority only arbitrates *entry* among simultaneous requests—a Low-priority `int0_n` **cannot** preempt an already-executing Low-priority `int2` ISR.

Executing `RETI` (`0x32`) pops the 16-bit return `PC` from the internal RAM stack and clears the highest active priority-in-service state bit, allowing equal- or lower-priority interrupts to be serviced again (after one additional instruction).

### Applicability to RTL837x

- **Inferred from `DW8051_core` specification:** Standard 2-level (`IP`/`EIP` High vs. Low) preemption applies across all modeled RTL837x interrupt sources; unmanaged firmware and `RTLPlayground` configure `EIP.1 = 1` (`PX3 = 1`) alongside low-priority `EX2` (though `INT2`/`INT3` are never asserted in `rtl51`).

### Implementation

- Source: [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`CPU.irqActiveMask`, `CPU.checkInterrupts`, `CPU.tryDispatchPriorityLevel`, `CPU.dispatchISR`), [`pkg/mcs51/opcodes.go`](../../pkg/mcs51/opcodes.go) (`case 0x32` `RETI`)
- Relevant state: `irqActiveMask` (`bit 0` = low-priority ISR active, `bit 1` = high-priority ISR active)

### Tests

- Existing: [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go) — `TestTimer1AndInterruptPriorityPreemption` (Timer 1 High preempting Timer 0 Low), `TestExternalInterrupts` (`INT2` High via `EIP.0` preempting Timer 0 Low)
- Needed: Verify that an equal-priority interrupt with *higher* natural priority (e.g., Low `EX0` arriving during Low `ET1` ISR) does **not** preempt the running Low ISR until `RETI`.

### References

- Synopsys DW8051 Databook v3.2a, Ch. 3 "Interrupt Processing" & "Interrupt Priorities", Tables 3-21 & 3-22, pp. 3-45–3-48

### Caveats

- `pfi` third priority tier is not modeled (unused on RTL837x).

---

## External Interrupt Sampling, Flag Clearing, and Emulator Pin Workarounds

### Hardware behavior

The DW8051 samples external interrupt inputs once per instruction cycle on the rising edge of `clk` at the end of `C4`:

- **`int0_n` and `int1_n` (`TCON.0` `IT0`, `TCON.2` `IT1`):**
  - **Level-sensitive (`ITn = 0`):** `IEn` (`TCON.1` / `TCON.3`) tracks the inverted `intn_n` pin (`1` while sampled low, `0` while sampled high). Software **cannot** write `IEn` in level-sensitive mode, and hardware does not clear `IEn` on vectoring—the external peripheral must deassert `intn_n` before `RETI` or the ISR re-enters.
  - **Edge-sensitive (`ITn = 1`):** `IEn` latches `1` when `intn_n` is sampled high on one `C4` edge and low on the next (requiring at least `4 clk` high and `4 clk` low). Hardware **automatically clears `IEn`** when vectoring to the ISR, and software can also set or clear `IEn`.
- **`int2`–`int5_n` (`EXIF.4:7`):** Always edge-sensitive (`int2`/`int4` rising-edge active high; `int3_n`/`int5_n` falling-edge active low). Hardware latches `IE2`–`IE5`, and **software must clear** the flag in `EXIF` before returning from the ISR; setting `IE2`–`IE5` in software also triggers the interrupt if enabled.

### Applicability to RTL837x

- **Confirmed:** RTL837x NIC RX interrupts drive `EX1` (`TCON.3` `IE1`) until firmware acknowledges `RegNICIntSts` (`0x7854`).

### Implementation

- Source: [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`CPU.tryDispatchPriorityLevel`), [`pkg/rtl837x/nic.go`](../../pkg/rtl837x/nic.go) (`NIC.PumpIRQ`), [`pkg/rtl837x/soc.go`](../../pkg/rtl837x/soc.go) (`SoC.attachUARTSFRs`)

### Tests

- Existing: [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go) — `TestExternalInterrupts`, `TestSerialTXInterruptOneShot`; [`pkg/rtl837x/nic_test.go`](../../pkg/rtl837x/nic_test.go) — `TestNICRXInterruptFlow`
- Needed: None beyond existing `IT0`/`IT1` and `NIC` level-reassertion coverage.

### References

- Synopsys DW8051 Databook v3.2a, Ch. 3 Table 3-3 (`TCON`), p. 3-5, Table 3-17 (`EXIF`), pp. 3-42–3-43, & "Interrupt Sampling", pp. 3-48–3-49

### Caveats

- **Unmodeled `int0_n` / `int1_n` pin workaround:** `pkg/mcs51` does not model dedicated `int0_n`/`int1_n` input wires. Instead, callers (and software tests) write `TCON.1` (`IE0`) / `TCON.3` (`IE1`), and `tryDispatchPriorityLevel()` **clears `IE0`/`IE1` on vectoring even when `IT0`/`IT1 = 0`** so standalone level-mode tests do not re-enter the ISR infinitely with no pin model to release the line. For the RTL837x NIC (`EX1`), `NIC.PumpIRQ()` runs before every `CPU.Step()` in `SoC.StepBatch()` and re-asserts `IE1` as long as `RegNICIntSts != 0`, reproducing level-held peripheral behavior until the ISR writes-1-to-clear `RegNICIntSts`.
- **One-shot UART `TI` interrupt workaround (`serialTIPending`):** In real DW8051 hardware, `SCON0.1` (`TI_0`) is level-latched into the serial interrupt OR-gate (`TI_0 | RI_0`), so leaving `TI = 1` with `EA = 1` and `ES0 = 1` continuously requests vector `0x0023`. Because `SoC.attachUARTSFRs()`'s `SCON` write hook (`val | 0x02`, seeded by `SoC.resetSCON()`) and `SBUF` write hook keep `TI = 1` permanently for polling-TX firmware (`SerialIRQDrivenTX == false`) that enables `ES0 = 1` for RX without clearing `TI`, `CPU` gates `TI`-driven `VecSerial` dispatch on a one-shot latch `CPU.serialTIPending` (armed on `SBUF` writes only when the emulator flag `ImageInfo.SerialIRQDrivenTX` is `true`; note that even the `v0_1_alpha` `RTLPlayground` images in `firmwares/` actually poll TX via `JBC TI, $` and check only `RI` in their serial ISR). This is an intentional emulator compatibility mechanism, not hardware DW8051 behavior.

---

## Interrupt Hold-Off, Single-Step Rule, and Latency

### Hardware behavior

- **Instruction completion and 1-instruction hold-off:** The DW8051 always finishes the instruction in progress before servicing an interrupt. If that instruction is **`RETI`** or **any write to `IE`, `IP`, `EIE`, or `EIP`**, the core executes **one additional program instruction** before vectoring to any pending interrupt. This guarantees `RETI` cannot re-enter an ISR before advancing the interrupted task by at least one instruction (enabling hardware single-stepping); as a derived consequence, instruction pairs beginning with an `IE`/`IP` write execute their following instruction before any newly unmasked interrupt can vector.
- **Hardware vectoring (`LCALL`) and response latency:** Servicing an accepted interrupt pushes `PC` onto the stack and loads the target vector via an internal **`4`-instruction-cycle (`16 clk`) `LCALL`**.
  - **Minimum response time:** **`5` instruction cycles (`20 clk`)** — `1` cycle to sample/detect the interrupt plus `4` cycles for the hardware `LCALL`.
  - **Maximum response time:** **`13` instruction cycles (`52 clk`)** — stated by the databook for an interrupt arriving at the start of `RETI` followed by `MUL AB` or `DIV AB`: `1` (detect) `+ 3` (remaining `RETI` cycles) `+ 5` (`MUL`/`DIV`) `+ 4` (vector `LCALL`) `= 13` instruction cycles (assuming `MOVX` stretch `<= 3`; by the same formula, a 9-cycle `MOVX` with `stretch = 7` after `RETI` derives `1 + 3 + 9 + 4 = 17` instruction cycles).

### Applicability to RTL837x

- **Inferred from `DW8051_core` specification:** Standard DW8051 hold-off and 4-cycle vectoring apply to RTL837x.

### Implementation

- Source: [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`CPU.WriteDirect` setting `irqInhibit`, `CPU.StepTimersAndInterrupts`, `CPU.dispatchISR` adding `vectorCycles = 4`), [`pkg/mcs51/opcodes.go`](../../pkg/mcs51/opcodes.go) (`CPU.Step` clearing `irqInhibit`, `case 0x32` `RETI` setting `irqInhibit`)

### Tests

- Existing: [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go) — `TestInterruptLatency` (verifies 1-instruction hold-off after `SETB EA`, 1-instruction hold-off after `RETI`, and `vectorCycles = 4` cycle accounting)
- Needed: Verify 1-instruction hold-off on writes to `IP`, `EIE`, and `EIP` (in addition to `IE` and `RETI`).

### References

- Synopsys DW8051 Databook v3.2a, Ch. 3 "Interrupt Processing", "Interrupt Latency", & "Single-Step Operation", pp. 3-45, 3-49–3-50

### Caveats

- Because `CPU.Step()` evaluates interrupts only at instruction boundaries, sub-instruction arrival phase (`1`-cycle detection pipeline overlap) is quantized to the end of each executed instruction, while the `4`-cycle vector `LCALL` and 1-instruction post-`RETI` / post-`IE`/`IP`/`EIE`/`EIP` hold-off are modeled cycle-accurately.
