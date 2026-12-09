# DW8051 Timers and Baud-Rate Generation

This note documents DW8051 Timers 0, 1, and 2, timer rate selection via `CKCON`, baud-rate clock generation, and the RTL837x clock assumptions implemented in [`pkg/mcs51`](../../pkg/mcs51) and [`pkg/rtl837x`](../../pkg/rtl837x).

---

## Timer Rate Control (`CKCON` – `0x8E`)

### Hardware behavior

Although a DW8051 instruction cycle is `4 clk` cycles long, Timers 0, 1, and 2 default after reset to incrementing once every **`12 clk` cycles** (`1` tick per `3` instruction cycles) so legacy 8051 timer and baud-rate constants remain compatible. Software can switch each timer independently to **`4 clk` cycles** per increment (`1` tick per instruction cycle) via `CKCON` (`0x8E`, reset value `0x01`):

- **`CKCON.3` (`T0M`):** Timer 0 clock select when `TMOD.2` (`C/T0`) `= 0` (`0` = `clk/12`, `1` = `clk/4`).
- **`CKCON.4` (`T1M`):** Timer 1 clock select when `TMOD.6` (`C/T1`) `= 0` (`0` = `clk/12`, `1` = `clk/4`).
- **`CKCON.5` (`T2M`):** Timer 2 clock select when `T2CON.1` (`C/T2`) `= 0` and Timer 2 is *not* in baud-rate generator mode (`0` = `clk/12`, `1` = `clk/4`). When `RCLK = 1` or `TCLK = 1`, `T2M` has no effect and Timer 2 increments at **`clk/2`** (`2` ticks per instruction cycle).
- **`CKCON.2:0` (`MD2:MD0`):** Data memory `MOVX` stretch cycles (`0`–`7`, reset `001b`); see [`dw8051-memory-and-bus.md`](dw8051-memory-and-bus.md#external-data-access-movx-mpage-0x92-and-stretch-cycles-ckcon20).
- **`CKCON.7:6`:** Reserved (`0` on reset).

### Applicability to RTL837x

- **Confirmed:** `CKCON` (`0x8E`) is part of the core DW8051 register set (`timer2 = 1` instantiated in RTL837x, making `T2M` active).

### Implementation

- Source: [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`CPU.advanceTimers`, `CPU.Reset`)
- Relevant registers/constants: `SFR_CKCON` (`0x8E`), `ckconT0M` (`1 << 3`), `ckconT1M` (`1 << 4`), `ckconT2M` (`1 << 5`), `ckconReset` (`0x01`), `cyclesPerClk12 = 3`, `CPU.clk12`

`CPU.clk12` tracks the remainder (`0..2` instruction cycles) of the free-running divide-by-3 (`clk/12`) prescaler across instructions and 4-cycle interrupt-vectoring `LCALL`s.

### Tests

- Existing: [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go) — `TestTimerTicksOncePerMachineCycle`, `TestTimerClocksFollowCKCON`
- Needed: Verify `clk/12` prescaler phase continuity across mixed 1-, 2-, and 4-cycle instructions (`1 + 2 = 3` cycles producing exactly `1` tick).

### References

- Synopsys DW8051 Databook v3.2a, Ch. 2 Table 2-6 & Table 2-7, pp. 2-29, 2-31
- Synopsys DW8051 Databook v3.2a, Ch. 3 "Timer Rate Control" & Table 3-4 "CKCON Register – SFR 8Eh", pp. 3-9–3-10

### Caveats

- `T0M`, `T1M`, and `T2M` only govern internal timer mode (`C/T = 0`), not external event-counter mode (`C/T = 1`).

---

## Timers 0 and 1 (`TMOD` – `0x89`, `TCON` – `0x88`, `TL0`/`TH0`/`TL1`/`TH1`)

### Hardware behavior

Timers 0 and 1 are 16-bit timer/counter pairs (`TL0` `0x8A` / `TH0` `0x8C`, `TL1` `0x8B` / `TH1` `0x8D`, all reset to `0x00`) controlled by `TMOD` (`0x89`, reset `0x00`) and `TCON` (`0x88`, reset `0x00`):

- **`TMOD` layout:** Upper nibble (`bits 7:4`) configures Timer 1 (`GATE`, `C/T`, `M1`, `M0`); lower nibble (`bits 3:0`) configures Timer 0 (`GATE`, `C/T`, `M1`, `M0`).
- **Run and gate control:** When `GATE = 0`, Timer `n` counts whenever `TRn` (`TCON.4` for `TR0`, `TCON.6` for `TR1`) is `1`. When `GATE = 1`, counting additionally requires the external interrupt pin `intn_n` to be high (deasserted).
- **Clock/counter source (`C/T`):** `C/T = 0` clocks from internal `clk/12` or `clk/4` per `CKCON`; `C/T = 1` counts falling edges on external input pin `t0` or `t1`.
- **Overflow flags (`TF0` = `TCON.5`, `TF1` = `TCON.7`):** Set by hardware when the counter rolls over; automatically cleared by hardware when the CPU vectors to the corresponding ISR (or cleared by software). Hardware also pulses `t0_out` / `t1_out` high for `1 clk` cycle on overflow.

Operating modes selected by `M1:M0`:

1. **Mode 0 (`00b` — 13-bit timer/counter):** Concatenates `THn[7:0]` (upper 8 bits) with `TLn[4:0]` (lower 5 bits). Increments from `0x0000` to `0x1FFF` (`8,191`); rolling over from `0x1FFF` to `0x0000` sets `TFn`. Upper bits `TLn[7:5]` are indeterminate (`pp. 3-6–3-7`).
2. **Mode 1 (`01b` — 16-bit timer/counter):** Concatenates `THn[7:0]` and `TLn[7:0]`. Rolling over from `0xFFFF` (`65,535`) to `0x0000` sets `TFn`.
3. **Mode 2 (`10b` — 8-bit auto-reload):** `TLn` counts 8 bits; rolling over from `0xFF` sets `TFn` and reloads `TLn` from `THn` (leaving `THn` unchanged; derived consequence: if a multi-cycle `MOVX` spans multiple overflows, each overflow reloads from `THn`).
4. **Mode 3 (`11b` — split 8-bit counters on Timer 0; halt on Timer 1):**
   - Setting **Timer 1** to Mode 3 (`TMOD[5:4] = 11b`) stops Timer 1 and holds `TH1:TL1`.
   - Setting **Timer 0** to Mode 3 (`TMOD[1:0] = 11b`) splits Timer 0 into two independent 8-bit counters:
     - `TL0` uses Timer 0's controls (`TR0`, `GATE0`, `C/T0`, `T0M`) and sets `TF0` on `0xFF -> 0x00` rollover.
     - `TH0` counts internal `clk/12` or `clk/4` only (per `T0M`), borrows Timer 1's `TR1` (`TCON.6`) as its run enable, and sets `TF1` (`TCON.7`) on `0xFF -> 0x00` rollover.
     - While Timer 0 is in Mode 3, Timer 1 loses `TR1` and `TF1` (`TF1` is never set by Timer 1) and runs according to its own `TMOD[5:4]` mode (`0`, `1`, or `2` for Serial Port baud-rate generation, or `3` to stop it).

### Applicability to RTL837x

- **Confirmed:** Vendor firmware (`TMOD = 0x11`) and `RTLPlayground` use Timer 0 in Mode 1 (`16-bit`, `CKCON.3 = 0` for `clk/12`, `ET0` vector `0x000B`) for periodic system ticks (`clock / 2400` = `5 ms` / `200 Hz` on `125 MHz` managed images; `clock / 600` = `20 ms` / `50 Hz` on `20.8 MHz` unmanaged images). Timer 1 is configured in Mode 1 by `TMOD = 0x11` with no ISR (`ET1` unused) and is never used as the UART baud source on inspected images (all 16 images clock UART0 from Timer 2 `T2CON = 0x34`).
- **Not modeled:** External counter pins (`t0`, `t1`), overflow output pulses (`t0_out`, `t1_out`), and external pin gating (`GATE = 1` qualified by `int0_n` / `int1_n`).

### Implementation

- Source: [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`CPU.advanceTimers`, `CPU.tryDispatchPriorityLevel`)
- Relevant registers: `SFR_TCON` (`0x88`), `SFR_TMOD` (`0x89`), `SFR_TL0` (`0x8A`), `SFR_TL1` (`0x8B`), `SFR_TH0` (`0x8C`), `SFR_TH1` (`0x8D`)

### Tests

- Existing: [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go) — `TestTimersHoldInExternalCounterMode`, `TestTimer1AndInterruptPriorityPreemption`, `TestTimerTicksOncePerMachineCycle`, `TestTimerClocksFollowCKCON`, `TestAutoReloadTimersReloadOnEveryOverflow`, `TestIdleModePCONWakesOnInterrupt`
- Needed:
  - Mode 2 boundary reload values `THn = 0x00` (period `256` ticks) and `THn = 0xFF` (period `1` tick, overflowing on every tick) for both Timer 0 and Timer 1.
  - Exact overflow boundary checks (`0x1FFE -> 0x1FFF` without `TFn`, then `0x1FFF -> 0x0000` setting `TFn` in Mode 0; `0xFFFE -> 0xFFFF` vs. `0xFFFF -> 0x0000` in Mode 1).
  - Timer 0 Mode 3 internal-clock overflow on `TL0` (`TF0`) and `TH0` holding when `TR1 = 0`.
  - With Timer 0 split, Timer 1 counts in internal-clock modes 0–2 independently of `TR1`, without setting `TF1`; mode 3 halts it. `TH0` still owns `TF1`.

### References

- Synopsys DW8051 Databook v3.2a, Ch. 3 "Timers/Counters" & "Timers 0 and 1", Tables 3-1–3-3, Figures 3-1–3-3, pp. 3-2–3-9

### Caveats

- With no simulated edges on `t0` or `t1`, the external counters hold their value. In Timer 0 Mode 3, `C/T0` selects the clock for `TL0`. `TH0` uses the internal clock while `TR1 = 1`.
- `GATE = 1` behaves as if the corresponding `int0_n` or `int1_n` input were held idle-high (deasserted).

---

## Timer 2 (`T2CON` – `0xC8`, `RCAP2L`/`RCAP2H`, `TL2`/`TH2`)

### Hardware behavior

Timer 2 is an optional 16-bit timer/counter (`timer2 = 1`) controlled by `T2CON` (`0xC8`, reset `0x00`), count registers `TL2` (`0xCC`) / `TH2` (`0xCD`), and capture/reload registers `RCAP2L` (`0xCA`) / `RCAP2H` (`0xCB`), all resetting to `0x00`. Unlike the DS80C320, the DW8051 does **not** implement down-counting (`T2MOD` bit 0) or clock-out enable (`T2OE`), and has no `T2MOD` SFR.

`T2CON` bit assignments and mode selection (`Table 3-5` & `Table 3-6`):

- **`TR2` (`T2CON.2`):** Run control (`1` = run, `0` = stop).
- **`C/T2` (`T2CON.1`):** `0` = internal clock (`clk/12` or `clk/4` per `CKCON.5`, or `clk/2` in baud-rate generator mode); `1` = falling-edge counter on pin `t2`.
- **`CP/RL2` (`T2CON.0`), `RCLK` (`T2CON.5`), `TCLK` (`T2CON.4`):**
  1. **16-bit Auto-Reload Mode (`RCLK = 0`, `TCLK = 0`, `CP/RL2 = 0`):** Overflowing from `0xFFFF` sets `TF2` (`T2CON.7`), pulses `t2_out` for `1 clk`, and reloads `TH2:TL2` from `RCAP2H:RCAP2L`. If `EXEN2` (`T2CON.3`) `= 1`, a falling edge on `t2ex` also reloads `TH2:TL2` from `RCAP2H:RCAP2L` and sets `EXF2` (`T2CON.6`).
  2. **16-bit Capture Mode (`RCLK = 0`, `TCLK = 0`, `CP/RL2 = 1`):** `TH2:TL2` runs as a free-running 16-bit counter; overflowing from `0xFFFF` wraps to `0x0000` and sets `TF2`. If `EXEN2 = 1`, a falling edge on `t2ex` copies `TH2:TL2` into `RCAP2H:RCAP2L` and sets `EXF2`.
  3. **Baud-Rate Generator Mode (`RCLK = 1` or `TCLK = 1`):** Forces auto-reload from `RCAP2H:RCAP2L` on `0xFFFF` overflow regardless of `CP/RL2`, switches internal clocking (`C/T2 = 0`) to **`clk/2`** regardless of `CKCON.5` (`T2M`), feeds the Serial Port 0 RX (`RCLK = 1`) and/or TX (`TCLK = 1`) divide-by-16 shift clock, **suppresses setting `TF2` on overflow**, and disables `t2ex` reload triggers (though `t2ex` with `EXEN2 = 1` can still set `EXF2` as an external interrupt).
- **Flag clearing (`TF2` and `EXF2`):** Unlike `TF0`/`TF1`, hardware **never** auto-clears `TF2` or `EXF2` when vectoring to `0x002B`; software must clear them explicitly. Writing `1` to `TF2` or `EXF2` in software forces a Timer 2 interrupt if enabled (`EA = 1`, `ET2 = 1`).

### Applicability to RTL837x

- **Confirmed:** Timer 2 (`timer2 = 1`) is present in RTL837x. All 16 images configure Timer 2 in Baud-Rate Generator Mode (`T2CON = 0x34`) to clock Serial Port 0 (`UART0`): vendor images compute `RCAP2 = 65536 - (sys_clk / (32 * baud))` at runtime (`0xFFBD` for `57,600` Bd at `125 MHz` or `9,600` Bd at `20.8 MHz`), while `RTLPlayground` writes literal `RCAP2 = 0xFFDF` (`@0x1F46: 75 cb ff 75 ca df`) for `115,200` Bd.
- **Not modeled:** External pins `t2` (`C/T2 = 1`), `t2ex` (capture/reload trigger and `EXF2` edge detection), and `t2_out`.

### Implementation

- Source: [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`CPU.advanceTimers`, `CPU.tryDispatchPriorityLevel`)
- Relevant registers/constants: `SFR_T2CON` (`0xC8`), `SFR_RCAP2L` (`0xCA`), `SFR_RCAP2H` (`0xCB`), `SFR_TL2` (`0xCC`), `SFR_TH2` (`0xCD`), `t2conCapture = 0x01`, `t2conBaudGen = 0x30`, `VecTimer2 = 0x002B`

### Tests

- Existing: [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go) — `TestTimer2AutoReloadToZero`, `TestTimerClocksFollowCKCON` (covers both normal `T2M` clocking and `T2CON = 0x34` `clk/2` baud-generator mode without setting `TF2`)
- `TestTimer2OverflowModes` covers capture rollover with a nonzero latch, auto-reload, and both baud-clock overrides.
- `TestTimersHoldInExternalCounterMode` covers Timer 2 with `C/T2 = 1` in capture, auto-reload, and baud-rate generator modes.
- Needed:
  - Timer 2 ISR vectoring on `TF2` and `EXF2` verifying neither flag is cleared automatically on ISR entry.

### References

- Synopsys DW8051 Databook v3.2a, Ch. 3 "Timer 2", "Timer 2 Mode Control", "16-Bit Timer/Counter Mode", "16-Bit Timer/Counter Mode with Capture", "16-Bit Timer/Counter Mode with Auto-Reload", & "Baud Rate Generator Mode", Tables 3-5 & 3-6, Figures 3-4–3-6, pp. 3-10–3-16
- Synopsys DW8051 Databook v3.2a, Appendix B "Timer 2", p. B-2

### Caveats

- With no simulated edges on `t2`, Timer 2 holds its count when `C/T2 = 1`, including in baud-rate generator mode.
- `EXF2` can trigger an interrupt when set by software. The emulator does not simulate capture or reload transitions on `t2ex`.

---

## Timer Formulas, Clock Assumptions, and Checked Examples

### Architectural Timer Formulas (Derived from DW8051 Databook)

Define:

- $f_{\text{clk}}$: system clock frequency on `clk` ($\text{Hz}$).
- $d_n \in \{4, 12\}$: clock divider for Timer $n \in \{0, 1, 2\}$ in normal internal timer mode (`12` when `CKCON.TxM = 0`, `4` when `CKCON.TxM = 1`).
- $N_0$: initial or reloaded unsigned count ($N_0 \in [0, 8191]$ for Mode 0; $N_0 \in [0, 65535]$ for 16-bit Mode 1 or Timer 2 auto-reload `RCAP2H:RCAP2L`; $N_0 = \text{TH}n \in [0, 255]$ for 8-bit Mode 2).
- $M$: counter modulus ($2^{13} = 8192$ for Mode 0; $2^{16} = 65536$ for Mode 1 and Timer 2; $2^8 = 256$ for Mode 2 and Mode 3).

For any internal up-counter mode with `C/T = 0` (derived directly from the databook divider and rollover rules):

$$\text{Ticks per overflow} = M - N_0$$

$$f_{\text{overflow}} = \frac{f_{\text{clk}}}{d_n \times (M - N_0)}, \qquad T_{\text{overflow}} = \frac{d_n \times (M - N_0)}{f_{\text{clk}}}$$

In **Timer 2 Baud-Rate Generator Mode** (`RCLK = 1` or `TCLK = 1`, `C/T2 = 0`), $d_2 = 2$ is fixed by hardware (`p. 3-16`) and the Serial Port 0 shift clock divides Timer 2 overflow by `16` (`p. 3-26`, directly specified by databook):

$$\text{Baud Rate}_{\text{T2}} = \frac{f_{\text{clk}}}{32 \times (65536 - \text{RCAP2H:RCAP2L})}$$

(For Timer 1 baud-rate formulas and `SMOD0`/`SMOD1`, see [`dw8051-serial.md`](dw8051-serial.md#baud-rate-generation-and-checked-examples).)

### RTL837x Clock Assumption (`125 MHz`)

Architectural timer dividers (`clk/12`, `clk/4`, `clk/2`) are fixed by `DW8051_core`. On RTL837x silicon, switchcore **`Reg 0x6040` bits `[5:4]`** select one of four `clk` frequencies (`125 MHz`, `62.5 MHz`, `31.25 MHz`, or `20.8 MHz` / *Inferred* `~20.83 MHz`; see [`rtl837x-core-configuration.md`](rtl837x-core-configuration.md#system-clock-and-timebase)). Mapping instruction cycles to wall-clock seconds (for switch MAC table aging and RLDP loop-detection intervals in [`pkg/rtl837x/soc.go`](../../pkg/rtl837x/soc.go)) uses the `Reg 0x6040[5:4] = 0` rate:

- **Modeled frequency:** $f_{\text{clk}} = 125\text{ MHz}$ (`SystemClockHz = 125_000_000`, `CyclesPerSecond = 31_250_000` instruction cycles/s). **Emulator caveat:** Unmanaged images (`SWTG118AS-v1.0-unmanaged`, `SWTG024AS-v2-RTL8372N`) select `Reg 0x6040[5:4] = 3` (`20,800,000 Hz` literal), while `rtl51` keeps `CyclesPerSecond` fixed at `31,250_000` (~6x fast wall-clock aging/RLDP on unmanaged images).
- **Confidence:** **Confirmed *(for managed images and `RTLPlayground` only)***:
  - Vendor managed images select `Reg 0x6040[5:4] = 0` (`sys_clk = 0x07735940 = 125,000,000`) and compute both `RCAP2` (`clock / 0x1C2000`) and Timer 0 reload (`clock / 2400`, plus `+ 0x0D` ISR overhead) dynamically from `sys_clk` at runtime.
  - `RTLPlayground` writes `Reg 0x6040[5:4] = 0` (`PC` `0x15C5`–`0x15E6`) and hardcodes literal `RCAP2H:RCAP2L = 0xFFDF` (`@0x1F46: 75 cb ff 75 ca df`, `PC = 0x1F44`) for `115,200` Bd, consistent with `125 MHz` ($\lfloor 125{,}000{,}000 / (32 \times 115{,}200) \rfloor = 33 \implies 65536 - 33 = \text{0xFFDF}$).
  1. **Checked Example 1 — Runtime UART0 `57,600` Bd reload via Timer 2 at `125 MHz`:** Using integer C truncation $\text{RCAP2} = 65536 - \lfloor f_{\text{clk}} / (32 \times \text{Baud}) \rfloor$:
     $$\left\lfloor \frac{125{,}000{,}000}{32 \times 57{,}600} \right\rfloor = \left\lfloor \frac{125{,}000{,}000}{1{,}843{,}200} \right\rfloor = \lfloor 67.8168 \rfloor = 67$$
     $$65536 - 67 = 65469 = \text{0xFFBD}$$
     Actual hardware baud rate at $125\text{ MHz}$:
     $$\text{Baud Rate} = \frac{125{,}000{,}000}{32 \times (65536 - 65469)} = \frac{125{,}000{,}000}{2{,}144} \approx 58{,}302.24\text{ Bd} \quad (+1.22\%\text{ error vs. }57{,}600\text{ Bd})$$
     *(Note: unmanaged images compute $\lfloor 20{,}800{,}000 / (32 \times 9{,}600) \rfloor = \lfloor 67.708 \rfloor = 67 \implies \text{0xFFBD}$ as well.)*
  2. **Checked Example 2 — Runtime `5 ms` Timer 0 Mode 1 reload (`clock / 2400`) at `125 MHz`, `clk/12` (`T0M = 0`):**
     $$\text{Ticks} = \left\lfloor \frac{125{,}000{,}000}{2{,}400} \right\rfloor = 52{,}083 \implies N_0 = 65536 - 52083 = 13453 = \text{0x348D} \quad (\text{firmware adds }\text{0x0D}\text{ for ISR reload latency})$$
     $$T_{\text{overflow}} = \frac{12 \times 52{,}083}{125{,}000{,}000\text{ Hz}} = 0.004999968\text{ s} \approx 5.000\text{ ms}$$
  3. **Checked Example 3 — Repeated Mode 2 auto-reloads in a single instruction (`TestAutoReloadTimersReloadOnEveryOverflow`):** With `T0M = 1` (`d_0 = 4`, `1` tick/instruction cycle), `TH0 = 0xFD` ($253$, period $256 - 253 = 3$ ticks), `TL0 = 0xFE` ($254$), and `MOVX` with stretch `7` (`9` instruction cycles `= 9` ticks):
     - First overflow occurs after $256 - 254 = 2$ ticks, reloading `TL0 = 0xFD` and setting `TF0 = 1` ($7$ ticks remaining).
     - Remaining $7$ ticks produce $\lfloor 7 / 3 \rfloor = 2$ additional overflows and $7 \bmod 3 = 1$ extra increment, leaving `TL0 = 0xFD + 1 = 0xFE` with `TF0 = 1` (`3` overflows total).
