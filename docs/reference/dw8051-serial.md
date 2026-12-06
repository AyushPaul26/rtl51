# DW8051 Serial Interfaces (UART)

This note documents the Synopsys DW8051 serial port modules (`DW8051_serial`), serial operating modes, `SCON`/`SBUF` flags, baud-rate equations, and the UART console emulation in [`pkg/rtl837x`](../../pkg/rtl837x) and [`pkg/mcs51`](../../pkg/mcs51).

---

## Serial Port Architecture and Operating Modes

### Hardware behavior

The synthesis parameter `serial` (`0`, `1`, or `2`) selects zero, one (`Serial Port 0`), or two (`Serial Port 0` and `Serial Port 1`) UART/synchronous serial modules:

- **`Serial Port 0`:** Controlled via `SCON0` (`0x98`, bit-addressable, reset `0x00`) and `SBUF0` (`0x99`, reset `0x00`), with baud doubler `SMOD0` in `PCON.7` (`0x87`) and interrupt `ES0` (`IE.4`, vector `0x0023`). Can use **either Timer 1 or Timer 2** for Mode 1/3 baud generation.
- **`Serial Port 1`:** Present only when `serial = 2`. Controlled via `SCON1` (`0xC0`, bit-addressable, reset `0x00`) and `SBUF1` (`0xC1`, reset `0x00`), with baud doubler `SMOD1` in `EICON.7` (`0xD8`) and interrupt `ES1` (`IE.6`, vector `0x003B`, requiring `extd_intr = 1` for interrupts). Can use **Timer 1 only** (never Timer 2) for Mode 1/3 baud generation.

Unlike the DS80C320, the DW8051 does **not** implement framing-error detection or hardware slave-address comparison (`SADDR0`/`SADDR1`/`SADEN0`/`SADEN1` do not exist). Each port double-buffers received bytes in a holding register so a second frame can shift in before software reads the previous byte from `SBUF`. Writing `SBUF` loads the transmit shift register; reading `SBUF` reads the separate receive holding register.

`SCON0` (`0x98`) bit layout (`SCON1` at `0xC0` is identical with `_1` suffixes):

- **`SM0_0:SM1_0` (`SCON0.7:6`):** Operating mode select:
  - **`00b` — Mode 0 (Synchronous half-duplex, 8 data bits, no start/stop):** Data shifts LSB-first on `rxd0_in`/`rxd0_out` while `txd0` outputs the shift clock at `clk/12` (`SM2_0 = 0`) or `clk/4` (`SM2_0 = 1`).
  - **`01b` — Mode 1 (Asynchronous full-duplex UART, 10-bit frame):** `1` start bit (`0`), `8` data bits (LSB first), `1` stop bit (`1`), clocked by Timer 1 or Timer 2.
  - **`10b` — Mode 2 (Asynchronous full-duplex UART, 11-bit frame):** `1` start bit, `8` data bits, programmable 9th bit (`TB8_0` / `RB8_0`), `1` stop bit, clocked at `clk/64` (`SMOD0 = 0`) or `clk/32` (`SMOD0 = 1`).
  - **`11b` — Mode 3 (Asynchronous full-duplex UART, 11-bit frame):** Same 11-bit protocol as Mode 2, clocked by Timer 1 or Timer 2 like Mode 1.
- **`SM2_0` (`SCON0.5`):** In Mode 0, selects `clk/4` (`1`) vs. `clk/12` (`0`). In Mode 1, `SM2_0 = 1` suppresses `RI_0` unless a valid high stop bit is sampled. In Modes 2/3, `SM2_0 = 1` enables multiprocessor filtering (`RI_0` asserts only when the received 9th bit is `1`).
- **`REN_0` (`SCON0.4`):** Receive enable (`1` = enable reception).
- **`TB8_0` / `RB8_0` (`SCON0.3` / `SCON0.2`):** Transmit 9th bit (Modes 2/3) and received 9th bit (Modes 2/3) or received stop bit (Mode 1).
- **`TI_0` (`SCON0.1`):** Transmit interrupt flag. Asserted at the end of the 8th bit (Mode 0) or around stop-bit output (Modes 1–3; note minor sub-bit `clk` edge wording differences between `Tables 3-8/3-9`, `pp. 3-21, 3-24`, and the Mode 1/2 prose). **Must be cleared by software.**
- **`RI_0` (`SCON0.0`):** Receive interrupt flag. Asserted after sampling the 8th bit (Mode 0) or around the middle of the stop bit (Modes 1–3, provided `RI_0 == 0` and the `SM2_0` condition passes; otherwise the incoming frame is dropped without overwriting `SBUF0` or asserting `RI_0`). **Must be cleared by software.**

### Applicability to RTL837x

- **Strong evidence (`serial = 1`):** All 16 inspected RTL837x firmwares use **only `Serial Port 0`** (`SCON` `0x98`, `SBUF` `0x99`) in Mode 1 (8N1 asynchronous UART) clocked by Timer 2 (`T2CON = 0x34`):
  - Vendor managed images run at `57,600` baud with **polled TX** (`JNB TI, $`); an `ES0` (`0x0023`) RX ISR is installed **only in the 4 KB bootloader of full flash dumps** (`SWTG018AS-A`, `SWTG115AS`, `SWTG118AS-v2.0`, `SWTG124AS`), whereas standalone update runtimes have no `0x0023` vector.
  - Vendor unmanaged images (`SWTG118AS-v1.0-unmanaged`, `SWTG024AS-v2-RTL8372N`) switch `Reg 0x6040[5:4] = 3` (`20,800,000 Hz` literal) and initialize `9,600` baud (`RCAP2 = 0xFFBD`, ~`9,701` Bd at `20.8 MHz`), with no `0x0023` ISR.
  - `RTLPlayground` (`v0_1_alpha` images in `firmwares/`) runs at `115,200` baud (`RCAP2 = 0xFFDF`) with **interrupt-driven RX** (`0x017B` ISR tests **`RI` only** and pushes `SBUF` into a 128-byte `XDATA` ring) and **polled TX** (`putchar` at `0x01B0` polls with `JBC TI, $`).
  - Neither `SCON1` (`0xC0`) nor `SBUF1` (`0xC1`) nor `ES1` (`IE.6`) is referenced by any inspected image.

### Implementation

- Source: [`pkg/rtl837x/soc.go`](../../pkg/rtl837x/soc.go) (`SoC.resetSCON`, `SoC.attachUARTSFRs`, `SoC.SendSerial`, `SoC.pumpUARTRX`), [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`SFR_SCON`, `SFR_SBUF`, `CPU.SetSerialTIPending`, `CPU.tryDispatchPriorityLevel`), [`pkg/firmware/image.go`](../../pkg/firmware/image.go) (`ImageInfo.SerialBaud`, `ImageInfo.SerialIRQDrivenTX`)
- Relevant registers/constants: `SFR_SCON` (`0x98`), `SFR_SBUF` (`0x99`), `VecSerial` (`0x0023`)

How `SoC` models `Serial Port 0`:

1. **Instant TX:** Writing `SBUF` (`0x99`) synchronously writes the byte to `SoC.SerialOut` and sets `TI` (`SCON.1 = 1`).
2. **Polling vs. IRQ-driven TX:**
   - For polling-TX firmwares (`SerialIRQDrivenTX == false`), `SCON` writes preserve `TI = 1` (`val | 0x02`) and `serialTIPending` stays `false`, so `JNB TI, $` never blocks and `ES0 = 1` never triggers spurious TX interrupts.
   - When the emulator flag `SerialIRQDrivenTX == true` (set on `ImageKindFullRTLPlayground` to support TX-ISR code paths as tested in `TestSoCInterruptDrivenUARTTX`, even though the `v0_1_alpha` `RTLPlayground` binaries in `firmwares/` poll TX via `JBC TI, $`), `SCON` writes honor `CLR TI` (`0xC2 0x99`) and `SBUF` writes arm `CPU.SetSerialTIPending(true)` so `tryDispatchPriorityLevel()` dispatches `VecSerial` once per transmitted byte without re-entering infinitely if an RX-only ISR leaves `TI = 1`.
3. **RX buffering and echo cooldown (`rxCooldown`):** Whereas real DW8051 hardware drops an incoming frame if `RI == 1`, `pumpUARTRX()` holds queued host bytes in `SoC.rxBuf` and pops the next byte into `SBUF` (setting `RI` `SCON.0 = 1`) only once firmware clears `RI == 0` (`CLR RI`, `0xC2 0x98`). When firmware clears `RI` (`1 -> 0`), `SoC` imposes a `2,000`-step `rxCooldown` before latching the next queued host byte so echo `putchar` XON/XOFF checks (`JNB RI, ...`) do not prematurely swallow the next input character.

### Tests

- Existing:
  - [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go): `TestInterruptLatency` (persistent `RI` re-entry after `RETI + 1`), `TestSerialTXInterruptOneShot`
  - [`pkg/rtl837x/soc_test.go`](../../pkg/rtl837x/soc_test.go): `TestSoCInterruptDrivenUARTTX`, plus non-`-short` boot tests `TestBootSWTG118ASV2` and `TestBootRTLPlayground`
- Needed:
  - Unit test directly exercising `rxCooldown` behavior across back-to-back `SendSerial` bytes when firmware polls `RI` during echo.

### References

- Synopsys DW8051 Databook v3.2a, Ch. 3 "Serial Interface", "803x/805x Compatibility", "Mode 0", "Mode 1", "Mode 2", "Mode 3", & "Multiprocessor Communications", Tables 3-7–3-10, Figures 3-7–3-16, pp. 3-16–3-35
- Synopsys DW8051 Databook v3.2a, Appendix B "Serial Ports", p. B-2

### Caveats

- **`SCON` reset value (`0x52` vs. `0x00`):** `SoC.resetSCON()` initializes `SCON` to `0x52` (`SM1 = 1`, `REN = 1`, `TI = 1`) rather than the DW8051 hardware reset value `0x00` so polling `putchar` routines never deadlock before UART init.
- **Lossless host RX buffering:** `pumpUARTRX()` retains unread host bytes in `SoC.rxBuf` while `RI == 1` instead of dropping overrun frames as hardware does.
- **Unmodeled bit-level framing:** Bit-level serial shift timing, baud-rate clock dividers into `SBUF`, Mode 0 synchronous shifting, and 9th-bit (`TB8`/`RB8`/`SM2`) framing are not simulated; `rtl51` transfers host console bytes directly via `SBUF`/`SCON` hooks independent of the programmed baud divisor.

---

## Baud-Rate Generation and Checked Examples

### Hardware behavior

Define:

- $f_{\text{clk}}$: system clock frequency on `clk` ($\text{Hz}$).
- $\text{SMOD}x \in \{0, 1\}$: baud-rate doubler bit (`PCON.7` `SMOD0` for Serial Port 0; `EICON.7` `SMOD1` for Serial Port 1).
- $d_1 \in \{4, 12\}$: Timer 1 internal prescaler (`12` when `CKCON.4` `T1M = 0`; `4` when `T1M = 1`).
- $\text{TH1} \in [0, 255]$: Timer 1 Mode 2 auto-reload value.
- $\text{RCAP2} = (\text{RCAP2H} \ll 8) \mid \text{RCAP2L} \in [0, 65535]$: Timer 2 16-bit auto-reload value.

All four baud-rate equations below are directly specified by the Synopsys databook (with $d_1 \in \{4, 12\}$ generalized for `CKCON.4` per `p. 3-25`):

1. **Mode 0 (Synchronous shift clock):**
   $$\text{Baud Rate}_{\text{M0}} = \frac{f_{\text{clk}}}{12} \quad (\text{SM2\_}x = 0), \qquad \text{Baud Rate}_{\text{M0}} = \frac{f_{\text{clk}}}{4} \quad (\text{SM2\_}x = 1)$$

2. **Mode 2 (Fixed clock divider):**
   $$\text{Baud Rate}_{\text{M2}} = \frac{2^{\text{SMOD}x}}{64} \times f_{\text{clk}}$$

3. **Modes 1 and 3 clocked by Timer 1 (Mode 2 auto-reload, `C/T1 = 0`, `RCLK = 0` / `TCLK = 0`):**
   $$\text{Baud Rate}_{\text{T1}} = \frac{2^{\text{SMOD}x}}{32} \times f_{\text{overflow,T1}} = \frac{2^{\text{SMOD}x}}{32} \times \frac{f_{\text{clk}}}{d_1 \times (256 - \text{TH1})}$$
   Solving for $\text{TH1}$ when `T1M = 0` ($d_1 = 12$, so $32 \times 12 = 384$):
   $$\text{TH1} = 256 - \frac{2^{\text{SMOD}x} \times f_{\text{clk}}}{384 \times \text{Baud Rate}}$$

4. **Modes 1 and 3 on Serial Port 0 clocked by Timer 2 (`RCLK = 1` for RX and/or `TCLK = 1` for TX, `C/T2 = 0`):**
   Setting `RCLK = 1` or `TCLK = 1` switches Timer 2 to `clk/2` (ignoring `CKCON.5` `T2M`) and divides Timer 2 overflow by `16` (ignoring `PCON.7` `SMOD0`):
   $$\text{Baud Rate}_{\text{T2}} = \frac{f_{\text{overflow,T2}}}{16} = \frac{f_{\text{clk}}}{32 \times (65536 - \text{RCAP2})}$$
   $$\text{RCAP2} = 65536 - \frac{f_{\text{clk}}}{32 \times \text{Baud Rate}}$$
   Note that `RCLK` and `TCLK` are independent, so Serial Port 0 can theoretically use Timer 2 for RX and Timer 1 for TX (or vice versa).

### Checked Numeric Examples

1. **Timer 1 Mode 2 at classic `11.0592 MHz` (`Table 3-11` verification):**
   With $f_{\text{clk}} = 11{,}059{,}200\text{ Hz}$, $\text{SMOD0} = 1$, $\text{T1M} = 0$ ($d_1 = 12$), and $\text{TH1} = \text{0xFF}$ ($255$):
   $$\text{Baud Rate}_{\text{T1}} = \frac{2^1}{32} \times \frac{11{,}059{,}200}{12 \times (256 - 255)} = \frac{11{,}059{,}200}{192} = 57{,}600\text{ Bd (exact)}$$

2. **Timer 2 on RTL837x (`57,600` Bd managed, `9,600` Bd unmanaged, & `115,200` Bd `RTLPlayground`):**
   - **Managed `57,600` Bd at `125 MHz`** (runtime $\text{RCAP2} = 65536 - \lfloor 125{,}000{,}000 / 1{,}843{,}200 \rfloor = 65536 - 67 = 65469 = \text{0xFFBD}$):
     $$\text{Baud Rate}_{\text{T2}} = \frac{125{,}000{,}000}{32 \times 67} = \frac{125{,}000{,}000}{2{,}144} \approx 58{,}302.24\text{ Bd} \quad (+1.22\%)$$
   - **Unmanaged `9,600` Bd at `20.8 MHz`** (runtime $\text{RCAP2} = 65536 - \lfloor 20{,}800{,}000 / 307{,}200 \rfloor = 65536 - 67 = \text{0xFFBD}$):
     $$\text{Baud Rate}_{\text{T2}} = \frac{20{,}800{,}000}{32 \times 67} = \frac{20{,}800{,}000}{2{,}144} \approx 9{,}701.49\text{ Bd} \quad (+1.06\%\text{ at }20.8\text{ MHz; }+1.22\%\text{ at }20.833\text{ MHz})$$
   - **`RTLPlayground` `115,200` Bd at `125 MHz`** (`@0x1F46: 75 cb ff 75 ca df`, hardcoded $\text{RCAP2} = 65536 - \lfloor 125{,}000{,}000 / (32 \times 115{,}200) \rfloor = 65536 - 33 = 65503 = \text{0xFFDF}$):
     $$\text{Baud Rate}_{\text{T2}} = \frac{125{,}000{,}000}{32 \times 33} = \frac{125{,}000{,}000}{1{,}056} \approx 118{,}371.21\text{ Bd} \quad (+2.75\%)$$

### Applicability to RTL837x

- **Confirmed *(clock mode per image)*:** Firmware configures Timer 2 Baud-Rate Generator Mode (`T2CON = 0x34`) with $f_{\text{clk}} = 125\text{ MHz}$ (`Reg 0x6040[5:4] = 0` on managed images and `RTLPlayground`) or $20.8\text{ MHz}$ (`Reg 0x6040[5:4] = 3` on unmanaged images); `CPU.advanceTimers()` advances `TH2:TL2` at `clk/2` (`2` ticks/instruction cycle) without setting `TF2`.

### Implementation

- Source: [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`CPU.advanceTimers`, Timer 2 baud-generator path), [`pkg/rtl837x/soc.go`](../../pkg/rtl837x/soc.go) (`SystemClockHz`)

### Tests

- Existing: [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go) — `TestTimerClocksFollowCKCON` (verifies Timer 2 `clk/2` reload without `TF2`)
- Needed: None (UART I/O itself is unthrottled by baud rate).

### References

- Synopsys DW8051 Databook v3.2a, Ch. 3 "Baud Rate Generator Mode", pp. 3-15–3-16, "Mode 1 Baud Rate", Tables 3-11 & 3-12, pp. 3-24–3-27, & "Mode 2", p. 3-30

### Caveats

- Changing `TH1` or `RCAP2H:RCAP2L` at runtime affects timer register values and overflow timing in `pkg/mcs51`, but does not alter console character throughput or framing on `SoC.SerialOut` / `SoC.SendSerial`.
