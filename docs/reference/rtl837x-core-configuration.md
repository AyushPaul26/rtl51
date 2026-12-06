# RTL837x DW8051 Core Configuration

This note records how Realtek instantiates and integrates the Synopsys `DW8051_core` macrocell inside the **RTL8372 / RTL8372N / RTL8373** switch SoC family, separating **hardware-evidenced facts** from **firmware observations** and **emulator conventions**.

Confidence levels used throughout this document:

- **Confirmed:** Proven directly by unmodified target firmware execution, DW8051 non-optional architecture, or chip register/SFR decoding required to boot.
- **Strong evidence:** Independently corroborated by multiple firmware constants or calculations, though not directly inspected from RTL netlists or silicon datasheets.
- **Inferred:** Consistent with firmware behavior and DW8051 synthesis rules, with no contradicting evidence, but alternative hardware tie-offs would behave identically for existing firmware.
- **Unknown:** Cannot be determined from available firmware images or public documentation.

---

## DW8051 Synthesis Parameter Matrix

Synopsys `DW8051_core` exposes five synthesis-time parameters (`Databook v3.2a, Table 2-2, pp. 2-8–2-9` & `Table 4-5, pp. 4-13–4-14`, which spells `ram_256` as `ram256`):

| DW8051 Parameter | Legal Range | RTL837x Value | Confidence | Evidence & `rtl51` Mapping |
| :--- | :--- | :--- | :--- | :--- |
| *(Clocks / cycle)* | Fixed `4` | `4 clk` / instruction cycle | **Confirmed** | Fixed in `DW8051_core` (`Table 1-1, p. 1-8`); firmware configures `CKCON` (`0x8E`) and 4-clock timer/baud dividers. Modeled in [`pkg/mcs51/opcodes.go`](../../pkg/mcs51/opcodes.go) (`dwCycles`) and [`pkg/rtl837x/soc.go`](../../pkg/rtl837x/soc.go) (`clocksPerCycle = 4`). |
| *(Data pointers)* | Fixed `2` | Dual `DPTR` (`DPTR0`, `DPTR1`, `DPS` `0x86`) | **Confirmed** *(architectural)* | Non-optional in `DW8051_core` (`Table 1-1, p. 1-8`, `pp. 2-26–2-27`), though none of the 16 inspected Keil C51 or SDCC (`RTLPlayground`) images touch `DPS` (`0x86`). Modeled in [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`SFR_DPL`..`SFR_DPS`). |
| `ram_256` (`ram256`) | `0` (`128B`) or `1` (`256B`) | `1` (`256` bytes `IRAM`) | **Confirmed** | Managed vendor firmware initializes `MOV SP, #0x7F` (`SWTG118AS-v2.0.bin@0x1024: 75 81 7f`, `PC = 0x1022`), so the first call/push writes into upper `IRAM` (`0x80`–`0xFF`). (`RTLPlayground` sets `SP = 0x64`; unmanaged sets `SP = 0x21`.) Modeled as `IRAM [256]byte` in [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go). |
| `timer2` | `0` or `1` | `1` (Timer 2 present) | **Confirmed** | All 16 images configure `T2CON = 0x34` (`0xC8`), `RCAP2L` (`0xCA`), and `RCAP2H` (`0xCB`) for UART0 baud generation. Modeled in [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`CPU.advanceTimers`). |
| `serial` | `0`, `1`, or `2` | `1` (`Serial Port 0` only) | **Strong evidence** | All 16 inspected images touch `SCON0`/`SBUF0` (`0x98`/`0x99`) only; `SCON1`/`SBUF1` (`0xC0`/`0xC1`) and `ES1` (`IE.6`) are never accessed. Only `Serial Port 0` is modeled. |
| `extd_intr` | `0` (6-src) or `1` (13-src) | `1` (Extended interrupt unit) | **Confirmed** | Unmanaged (`SWTG118AS-v1.0-unmanaged.bin@0x2018: d2 e8 d2 e9 d2 f9`), `RTLPlayground` (`@0x1599: d2 e8 d2 e9 d2 f9`), and managed runtimes (`C6_RF@0x30E7: f5 e8`) write `EIE` (`0xE8`), `EIP` (`0xF8`), and `EXIF` (`0x91`). `INT2`–`INT5` are modeled in [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go). |
| `rom_addr_size` | `0`–`16` | `14` (`16 KB` `irom_bus`) or `0` (`16 KB` shadow SRAM on `mem_bus`) | **Inferred** *(16 KB on-die RAM behavior **Confirmed**)* | `RTLPlayground`'s in-place OTA updater (`PC` `0x22F5`–`0x2435` in `rtlplayground_v0_1_alpha_5_8c_1s.bin`) erases and rewrites SPI NOR flash at `0x000000` while executing from `0x0000`–`0x3FFF`, proving `0x0000`–`0x3FFF` runs from on-die RAM rather than uncached flash XIP; software cannot distinguish `irom_bus` (`rom_addr_size = 14`) from external shadow SRAM on `mem_bus` (`rom_addr_size = 0`). Modeled via `SoC.CommonCode` in [`pkg/rtl837x/soc.go`](../../pkg/rtl837x/soc.go). |

---

## System Clock and Timebase

All 16 inspected images program a DW8051 clock selector in switchcore **`Reg 0x6040` bits `[5:4]`** (corroborated by Realtek's SDK clock-select switch and `RTLPlayground`'s `"Clock register: "` readout of `0x6040` at `PC` `0x24D1`–`0x24DA`):

| `Reg 0x6040[5:4]` | Firmware `sys_clk` Literal | Hardware `clk` Frequency | Selected By |
| :---: | :---: | :--- | :--- |
| `0` (`00b`) | `0x07735940` (`125,000,000`) | **`125 MHz`** (`8 ns` period; managed SDK and `RTLPlayground` `PC` `0x15C5`–`0x15E6` also set `Reg 0x6040` bit `8 = 1`) | All **managed / update** vendor images (compile-time index `0`) and **`RTLPlayground`** |
| `1` (`01b`) | `0x03B9ACA0` (`62,500,000`) | `62.5 MHz` (`125 MHz / 2`) | Unused in inspected images (present in SDK switch table) |
| `2` (`10b`) | `0x01DCD650` (`31,250,000`) | `31.25 MHz` (`125 MHz / 4`) | Unused in inspected images (present in SDK switch table) |
| `3` (`11b`) | `0x013D6200` (`20,800,000`) | **`20.8 MHz`** (`~20.83 MHz` = `125 MHz / 6` *Inferred*; does not write bit `8`) | **Unmanaged** vendor images (`SWTG118AS-v1.0-unmanaged@0x1D01: 7b 03` and `SWTG024AS-v2-RTL8372N@0x2C80: 7b 03`) |

Clock selection is chosen per firmware build without reading any chip-ID register (target chip attributions across RTL8372, RTL8372N, and RTL8373 come from `firmwares/firmwares.txt` and board profiles).

| Property | Value in `rtl51` | Confidence | Hardware & Firmware Evidence |
| :--- | :--- | :--- | :--- |
| `clk` frequency (`SystemClockHz`) | `125,000,000 Hz` (`125 MHz`, `8 ns` period) | **Confirmed** *(managed images & `RTLPlayground` only)* | (1) SDK clock switch case `0` stores `0x07735940` (`125,000,000`) and writes `Reg 0x6040[5:4] = 0`, `Reg 0x6040[8] = 1` (matched by `RTLPlayground` `PC` `0x15C5`–`0x15E6`). (2) `RTLPlayground`'s hardcoded `RCAP2 = 0xFFDF` (`@0x1F46: 75 cb ff 75 ca df`) for `115,200` Bd is consistent with `125 MHz` (`125_000_000 / (32 * 115_200) = 33`). **Emulator caveat:** `SystemClockHz` is fixed at `125 MHz` in [`pkg/rtl837x/soc.go`](../../pkg/rtl837x/soc.go) (`Reg 0x6040` is unmodeled), so wall-clock L2 aging and RLDP intervals run ~6x fast on `20.8 MHz` unmanaged images. |
| Instruction cycle rate (`CyclesPerSecond`) | `31,250,000` cycles/s (`32 ns` / cycle at `125 MHz`) | **Confirmed** *(managed images & `RTLPlayground` only)* | Follows from `125 MHz / 4 clk` (`DW8051_core` 4-clock cycle; unmanaged images at `20.8 MHz` execute `~5.2M` cycles/s on hardware). Drives 1-second L2 MAC aging (`Switch.AgeTick`) and RLDP (`Switch.RLDPTick`) boundaries in `SoC.StepBatch()`. |

---

## Memory Map and Bus Integration

| Space / Interface | RTL837x Configuration | Confidence | Evidence & Implementation |
| :--- | :--- | :--- | :--- |
| Internal RAM (`IRAM`) | `256` bytes (`0x00`–`0x7F` direct/indirect, `0x80`–`0xFF` indirect) | **Confirmed** | [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`CPU.IRAM`). |
| External Data RAM (`XDATA`) | Portless 16-bit `mem_addr` bus + `MPAGE` (`0x92`); `> 32 KB` SRAM evidenced (`64 KB` modeled) | **Confirmed** *(bus & `> 32 KB`)* / **Inferred** *(full `64 KB`)* | `0x80` (`SFR_FLASH_EXEC`) and `0xA0` (`SFR_EXEC_GO`) are custom SFRs rather than 8051 `P0`/`P2` external address latches, so `MPAGE` (`0x92`) supplies `mem_addr[15:8]` for `MOVX @Ri` (`Databook pp. 2-13–2-14, 4-47`); managed firmware reads and writes globals well above `0x8000` (e.g., `C6_RF@0x5235: 90 80 14 f0` and matched write/read `C6_RF@0x5C985: 90 b2 69 74 01 f0` / `C6_RF@0x1B180: 90 b2 69 e0` at `0xB269`). Modeled as `CPU.XDATA [65536]byte`. |
| Program Memory (`CODE`) | `16 KB` common (`0x0000`–`0x3FFF`) + `48 KB` banked (`0x4000`–`0xFFFF` via `PSBANK` `0x96`) + bank-return stack (`SFR_BANK_RET` `0xBB`) | **Confirmed** *(banking)* / **Strong evidence** *(`0xBB` LIFO)* | Flash dumps in `firmwares/` span `512 KB`–`4 MB` (~10–42 active 48 KB banks within up to `2 MB` active image space). Vendor Keil C51 images contain 4–31 `MOV 0xBB, 0x96` / `MOV 0x96, 0xBB` trampolines (`SWTG118AS-v1.0-unmanaged@0x0102: 85 96 bb ... 85 bb 96`); `RTLPlayground` pushes `PSBANK` (`0x96`) onto `IRAM` instead. Modeled with a 6-bit mask (`PSBANK & 0x3F`, up to 63 banks; `0` aliases Bank 1) and 64-entry LIFO in [`pkg/rtl837x/soc.go`](../../pkg/rtl837x/soc.go) (`SoC.readCode`, `NewSoC`). |
| Standard 8051 GPIO Ports (`P0`–`P3`) | `P0` (`0x80`) & `P2` (`0xA0`) repurposed; `P1`/`P3` unused (`RegGPIO*` MMIO used instead) | **Confirmed** *(`0x80`/`0xA0`)* / **Inferred** *(`P1`/`P3` omitted)* | `DW8051_core` omits parallel port modules unless instantiated externally (`Databook p. B-4, Table 4-8`). Firmware drives board GPIO/SFP pins through switchcore MMIO (`RegGPIOIn0`/`RegGPIOIn1`, `0x0044`/`0x0048`). (`0x90` and `0xB0` remain unhooked backing bytes in `CPU.SFR`.) |

---

## Custom RTL837x External-SFR Peripheral Map

All custom RTL837x SFRs occupy free external-SFR slots permitted by Synopsys `Table 4-8` (`Databook pp. 4-60–4-61`) when standard 8051 parallel port modules (`0x80`, `0xA0`) are absent:

| SFR Address(es) | RTL837x Name(s) | Subsystem | Bit-Addressable? | `rtl51` Implementation |
| :---: | :--- | :--- | :---: | :--- |
| `0x80` | `SFR_FLASH_EXEC` (`bit 0`: `BUSY`, `bit 2`: `GO`) | SPI NOR Flash / OTP controller | Yes (`0x80`–`0x87`) | [`pkg/rtl837x/flash.go`](../../pkg/rtl837x/flash.go) (`FlashController.AttachSFRs`) |
| `0x93`–`0x94` | `SFR_SDS_REG`, `SFR_SDS_PAGE` | SerDes indirect address | No | [`pkg/rtl837x/asic.go`](../../pkg/rtl837x/asic.go) (`ASIC.AttachSFRs`) |
| `0x96` | `SFR_PSBANK` | Code bank selector (`0x4000`–`0xFFFF`) | No | [`pkg/rtl837x/soc.go`](../../pkg/rtl837x/soc.go) (`SoC.readCode`), [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) |
| `0x9A`–`0x9E` | `SFR_FLASH_MODEB`, `CONF_DIV`, `CONF_RCMD`, `DUMMYCYCLES`, `TCONF` | SPI Flash mode/timing config | No | [`pkg/rtl837x/flash.go`](../../pkg/rtl837x/flash.go) |
| `0xA0` | `SFR_EXEC_GO` (`Read/Write Reg, SDS, SMI`) | Switchcore / SDS / SMI command trigger | Yes (`0xA0`–`0xA7`) | [`pkg/rtl837x/asic.go`](../../pkg/rtl837x/asic.go) (`ASIC.AttachSFRs`) |
| `0xA1`–`0xA3` | `SFR_EXEC_STATUS`, `SFR_REG_ADDRH`, `SFR_REG_ADDRL` | Switchcore indirect status & 16-bit reg addr | No | [`pkg/rtl837x/asic.go`](../../pkg/rtl837x/asic.go) |
| `0xA4`–`0xA7` | `SFR_DATA_24`, `SFR_DATA_16`, `SFR_DATA_8`, `SFR_DATA_0` | 32-bit big-endian data staging | No | [`pkg/rtl837x/asic.go`](../../pkg/rtl837x/asic.go) (`ASIC.AttachSFRs` inline `SFR_EXEC_GO` handler) |
| `0xA9`–`0xAF` | `SFR_FLASH_ADDR0..16`, `SFR_FLASH_DATA0..24` | SPI Flash 24-bit addr & 32-bit data | No | [`pkg/rtl837x/flash.go`](../../pkg/rtl837x/flash.go) |
| `0xB1`–`0xB2`, `0xBC` | `SFR_FLASH_CMD_R`, `SFR_FLASH_CMD`, `SFR_FLASH_CONFIG` | SPI Flash opcode & config | No | [`pkg/rtl837x/flash.go`](../../pkg/rtl837x/flash.go) |
| `0xB3`–`0xB7` | `SFR_NIC_DATA_L/H`, `SFR_NIC_RING_L/H`, `SFR_NIC_CTRL` | CPU NIC RX/TX ring buffer access | No | [`pkg/rtl837x/nic.go`](../../pkg/rtl837x/nic.go) (`NIC.AttachSFRs`) |
| `0xBB` | `SFR_BANK_RET` | Hardware LIFO stack for `PSBANK` | No | [`pkg/rtl837x/soc.go`](../../pkg/rtl837x/soc.go) (`NewSoC`) |
| `0xC2`–`0xC5` | `SFR_SMI_REG_H/L`, `SFR_SMI_DEV`, `SFR_SMI_PHYMASK` | Clause 45 / MDIO PHY access | No | [`pkg/rtl837x/asic.go`](../../pkg/rtl837x/asic.go) |

---

## Interrupt Wiring and Optional DW8051 Features Not Evidenced

| Feature | Status on RTL837x | Confidence | Notes |
| :--- | :--- | :--- | :--- |
| `EX1` (`int1_n`, vector `0x0013`) | Wired to on-chip NIC packet RX interrupt (`RegNICIntSts` `0x7854` `RXIS`) | **Confirmed** | Used by all 16 images. Driven by `NIC.PumpIRQ()` in [`pkg/rtl837x/nic.go`](../../pkg/rtl837x/nic.go); verified in `TestNICRXInterruptFlow` (and non-`-short` `TestBoot*` tests). |
| `ET0` (`0x000B`) | Internal DW8051 Timer 0 overflow interrupt | **Confirmed** | Used by all 16 inspected vendor and `RTLPlayground` images. |
| `ES0` (`0x0023`) | Internal DW8051 UART0 interrupt | **Confirmed** *(selective)* | RX ISR installed only in `RTLPlayground` (`0x017B`) and in the 4 KB bootloader of managed full flash dumps (`SWTG018AS-A`, `SWTG115AS`, `SWTG118AS-v2.0`, `SWTG124AS`); unused (`0x0023` holds mid-function code) in managed update runtimes and unmanaged images. |
| `ET1` (`0x001B`) & `ET2` (`0x002B`) | Internal core logic present; interrupts unused by firmware | **Confirmed** *(core)* / **Strong evidence** *(unused)* | Neither `0x001B` nor `0x002B` holds an `LJMP` in any of the 16 images (code, data, or zeros in vendor images; `RETI` stubs in `RTLPlayground`). Timer 2 runs only as a baud generator (`T2CON = 0x34`, `TF2` never set). |
| `EX0` (`int0_n`, vector `0x0003`) | Switchcore / port interrupt input (enabled only in unmanaged images; unmodeled in `pkg/rtl837x`) | **Strong evidence** | Only unmanaged images (`SWTG118AS-v1.0-unmanaged@0x1F3F: d2 a8`, `SWTG024AS-v2-RTL8372N`) enable `EX0` at init (right after writing `Reg 0x5F84 = 0x42` and `Reg 0x5F34 = 0x03FF`); their ISR (`0x1FD1` / `0x30E2`) increments `IRAM[0x1D]`. `RTLPlayground` (`putchar('X')` at `0x0454`) and managed update runtimes (`INC IRAM[0x51]`) install an ISR that re-arms `EX0` internally, **but their init routines explicitly execute `CLR EX0` (`C2 A8`)**; managed full-dump bootloaders reuse `0x0003` for code. |
| `INT2` (`0x0043`) & `INT3` (`0x004B`) | Enabled in unmanaged & `RTLPlayground` (`INT2` low-prio sets `PCON.IDL`; `INT3` high-prio); unmodeled in `pkg/rtl837x` | **Strong evidence** *(config)* / **Inferred** *(purpose)* | Unmanaged images and `RTLPlayground` set `EX2`, `EX3`, and `PX3` (`D2 E8 D2 E9 D2 F9`): `INT2` clears `EXIF.4`, executes `ORL PCON, #0x01` (Idle Mode), and adds `10` to `IRAM[0x1E]` (`'Z'` in `RTLPlayground`), while high-priority `INT3` clears `EXIF.5` and adds `20` to `IRAM[0x1E]` (`'W'` in `RTLPlayground`). Whether *only* high-priority `INT3` wakes the CPU from `PCON.0` inside `INT2` is **uncertain** (`Databook p. 3-55` states any enabled interrupt clears `IDLE`). Managed full-dump bootloaders set `EX2`/`EX3`/`PX3` with code at `0x0043`/`0x004B`, while managed runtimes clear `EIE = 0x00` (`F5 E8`). |
| `INT4` (`0x0053`) & `INT5` (`0x005B`) | Unused on RTL837x (`extd_intr = 1` logic present) | **Strong evidence** | Vector slots `0x0053` and `0x005B` hold ordinary code, constant tables, or `RETI` stubs—never an `LJMP`—across all 16 images, and `EX4`/`EX5` are never enabled. Modeled in `pkg/mcs51`. |
| `Serial Port 1` (`SCON1` `0xC0`, `SBUF1` `0xC1`, `ES1` `0x003B`) | Not evidenced (`serial = 1`) | **Strong evidence** | `0x003B` holds code, data, or a `RETI` stub in all 16 images; not modeled in `pkg/mcs51`. |
| `pfi` (`0x0033`) & `wdti` (`0x0063`) (`EICON` `0xD8`) | Core interrupt inputs unused on RTL837x | **Inferred** | `0x0033` and `0x0063` hold code, data, or `RETI` stubs in all 16 images; RTL837x reset/watchdog control lives in switchcore MMIO (`RegReset` `0x0024`) rather than `EICON`. Not modeled in `pkg/mcs51`. |
| `SPC_FNC` (`0x8F` `WRS` program-write strobe) | Unused | **Inferred** | Code updates write SPI NOR flash via `SFR_FLASH_*`, not `MOVX` via `mem_pswr_n`. Not modeled. |
| External timer pins (`t0`, `t1`, `t2`, `t2ex`) & `Stop Mode` (`PCON.1`) | Unused by switch firmware | **Inferred** | Not modeled in `pkg/mcs51`. |

---

## Open Hardware Questions

1. **Exact physical SoC triggers for `int0_n`, `int2`, and `int3_n`:** Unmanaged images enable `EX0` right after writing switchcore `Reg 0x5F84 = 0x42` and 10-port mask `Reg 0x5F34 = 0x03FF` (while `RTLPlayground` and managed runtimes `CLR EX0`), and both unmanaged images and `RTLPlayground` arm low-priority `INT2` (`ORL PCON, #0x01` + event counter) alongside high-priority `INT3` (`PX3 = 1`). Which exact SoC events assert `int0_n`, `int2`, and `int3_n` on silicon, and does an enabled low-priority interrupt (`ET0`/`EX1`) clear `PCON.0` while `INT2` is in service or must high-priority `INT3` arrive?
2. **Exact hardware depth of `SFR_BANK_RET` (`0xBB`):** What is the physical LIFO depth (`8`, `16`, or `32` entries) and underflow/overflow behavior of the `0xBB` hardware bank stack on RTL837x silicon? (Static firmware inspection cannot bound this because Keil C51 trampolines push/pop one entry per call level and SDCC `RTLPlayground` pushes `PSBANK` onto `IRAM` rather than using `0xBB`.)
