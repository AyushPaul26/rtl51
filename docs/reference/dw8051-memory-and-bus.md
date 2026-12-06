# DW8051 Memory Spaces, SFR Bus, and RTL837x Code Banking

This note documents the DW8051 program, internal RAM, Special Function Register (`SFR`), bit-addressable, and external data (`XDATA`) spaces, `MOVX` stretch cycles, and how [`pkg/mcs51`](../../pkg/mcs51) and [`pkg/rtl837x`](../../pkg/rtl837x) connect them to RTL837x peripherals and SPI flash banking.

---

## Address Spaces Overview

### Hardware behavior

Like the standard 8051, the DW8051 separates memory into distinct address spaces selected by instruction addressing mode rather than a single flat memory map:

1. **Program Memory (`0x0000`–`0xFFFF`, up to 64 KB):** Fetched by `PC` and read by `MOVC A, @A+DPTR` / `MOVC A, @A+PC`. Partitioned between optional internal ROM (`irom_bus`, width `rom_addr_size` `0`–`16` when `mem_ea_n = 1`) and external ROM (`mem_addr`/`mem_psrd_n` on `mem_bus`).
2. **Internal Data RAM (`IRAM`, `0x00`–`0x7F` or `0x00`–`0xFF`):** Connected via the dedicated `iram_bus`:
   - **Lower 128 bytes (`0x00`–`0x7F`):** Accessible by **both direct and indirect** (`@R0`, `@R1`, `SP` stack) addressing. Divided into four 8-byte register banks (`0x00`–`0x1F`, selected by `PSW.4:3` `RS1:RS0`), 16 bit-addressable bytes (`0x20`–`0x2F`, bit addresses `0x00`–`0x7F`), and general scratchpad RAM (`0x30`–`0x7F`).
   - **Upper 128 bytes (`0x80`–`0xFF`):** Present when synthesis parameter `ram_256 = 1`. Accessible **only by indirect addressing** (`@R0`, `@R1`, and `PUSH`/`POP`/call stack via `SP`).
3. **Special Function Registers (`SFR`, `0x80`–`0xFF`):** Accessible **only by direct addressing** (and bit addressing for addresses ending in `0h` or `8h`). Shares numerical range `0x80`–`0xFF` with upper `IRAM`, disambiguated strictly by direct vs. indirect opcode.
4. **External Data Memory (`XDATA`, `0x0000`–`0xFFFF`, up to 64 KB):** Accessed exclusively by `MOVX` instructions over the 16-bit `mem_addr` / `mem_data_in` / `mem_data_out` bus with `mem_rd_n` and `mem_wr_n` strobes.

### Applicability to RTL837x

- **Confirmed / Inferred:** RTL837x provides the full **256-byte `IRAM`** (`ram_256 = 1`, **Confirmed** by `MOV SP, #0x7F` in managed firmware), a portless 16-bit **`XDATA`** bus (**Confirmed** `> 32 KB` SRAM via `0x8000+` globals; full `64 KB` **Inferred**), hookable `SFR` bus peripherals (`0x80`–`0xFF`), and a **custom banked SPI NOR code MMU** (`PSBANK & 0x3F`, up to 63 48 KB banks modeled) behind the 64 KB program space.

### Implementation

- Source: [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`CPU.IRAM`, `CPU.SFR`, `CPU.XDATA`, `CPU.ReadDirect`, `CPU.WriteDirect`, `CPU.ReadIndirect`, `CPU.WriteIndirect`, `CPU.ReadX`, `CPU.WriteX`, `CPU.regBankBase`, `CPU.PushByte`, `CPU.PopByte`)

### Tests

- Existing: [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go) — `TestOpcodeTable` (`MOV_direct_imm`, `MOV_indirect_imm`, `ADD_A_indirect` in lower `IRAM`), `TestMOVDirectSrcDstAndBankTrampoline`
- Needed:
  - Explicit unit tests for register-bank switching (`PSW.4:3`), `PUSH`/`POP` stack operations into upper `IRAM` (`0x80`–`0xFF`), and direct `SFR` (`0x80`–`0xFF`) vs. indirect `@R0` upper-`IRAM` (`0x80`–`0xFF`) disambiguation (`sfr_iram_test` equivalent).

### References

- Synopsys DW8051 Databook v3.2a, Ch. 2 "User-Modifiable Parameters" & "Memory Organization", Table 2-2, Figures 2-3 & 2-4, pp. 2-8–2-16
- Synopsys DW8051 Databook v3.2a, Ch. 4 "Interfacing to Internal RAM", "Interfacing to Internal ROM", & "Interfacing to External Memory Devices", pp. 4-34–4-59

### Caveats

- `XDATA` is backed by a flat 64 KB array (`CPU.XDATA`); RTL837x switchcore, NIC, flash, and PHY registers are accessed through custom `SFR` bridges rather than memory-mapped `XDATA`.

---

## External Data Access (`MOVX`), `MPAGE` (`0x92`), and Stretch Cycles (`CKCON.2:0`)

### Hardware behavior

- **16-bit vs. 8-bit `MOVX` addressing and `MPAGE` (`0x92`):**
  - `MOVX A, @DPTR` (`0xE0`) and `MOVX @DPTR, A` (`0xF0`) drive the full 16-bit `mem_addr[15:0]` bus from the active `DPTR` selected by `DPS.0`.
  - In designs using the DW8051 16-bit memory interface rather than external 8051 `P0`/`P2` port modules, `MOVX A, @Ri` (`0xE2`–`0xE3`) and `MOVX @Ri, A` (`0xF2`–`0xF3`) drive `mem_addr[7:0]` from `R0`/`R1` and **`mem_addr[15:8]` from `MPAGE` (`0x92`, reset `0x00`)** instead of Port 2 (`0xA0`), freeing bit-addressable `0xA0` for custom on-chip peripherals.
- **`SPC_FNC` (`0x8F`) program-write strobe:** Setting `SPC_FNC.0` (`WRS = 1`, reset `0`) redirects `MOVX` writes from `mem_wr_n` to `mem_pswr_n` to support external ROM/Flash downloading. Bits `7:1` read as `0`.
- **Stretch memory cycles (`CKCON.2:0` `MD2:MD0`):**
  - Software dynamically controls `MOVX` duration via `s = CKCON & 0x07` (`0` to `7`):
    $$\text{MOVX Instruction Cycles} = 2 + s \quad (8 + 4s \text{ clk cycles})$$
  - Reset value `CKCON = 0x01` selects `s = 1` (**`3` instruction cycles**, `4 clk` read/write strobe width). Setting `s = 0` gives full-speed **`2`-cycle** `MOVX` (`2 clk` strobe width); `s = 7` gives **`9`-cycle** `MOVX` (`28 clk` strobe width, `4s` clocks for $s \ge 1$). Stretch settings affect **only** `MOVX` data accesses, never program fetches or `MOVC`.

### Applicability to RTL837x

- **Confirmed (`MPAGE`) / Inferred (`CKCON` stretch):** RTL837x uses the portless 16-bit `XDATA` interface: `MPAGE` (`0x92`, `_XPAGE` in SDCC / Keil C51 `pdata` access) supplies the high address byte for `MOVX @Ri`, while `0xA0` is repurposed as `SFR_EXEC_GO` (switchcore indirect register trigger). Standard `DW8051_core` `CKCON.2:0` stretch cycles are inferred to apply (firmware initializes `CKCON = 0x00` for 0 stretch cycles).
- **Not used / Not modeled (`SPC_FNC`):** RTL837x stores code in SPI NOR flash accessed through the `SFR_FLASH_*` controller rather than `mem_pswr_n`; `SPC_FNC` (`0x8F`) is not modeled.

### Implementation

- Source: [`pkg/mcs51/opcodes.go`](../../pkg/mcs51/opcodes.go) (`CPU.Step` `MOVX` stretch calculation and `case 0xE0/0xE2/0xE3/0xF0/0xF2/0xF3`), [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`SFR_MPAGE = 0x92`, `SFR_CKCON = 0x8E`, `ckconStretch = 0x07`, `movxBaseCycles = 2`)

### Tests

- Existing: [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go) — `TestDW8051InstructionCycles` (`stretch = 0, 1, 7` cycle counts), `TestAutoReloadTimersReloadOnEveryOverflow`
- Needed: Unit tests verifying `MOVX` data-path reads/writes in `CPU.XDATA` for both `@DPTR` (`0xE0`/`0xF0`, `DPS.0 = 0/1`) and `@R0`/`@R1` (`0xE2`, `0xE3`, `0xF2`, `0xF3`) across non-zero `MPAGE` pages.

### References

- Synopsys DW8051 Databook v3.2a, Ch. 2 "External ROM" (`SPC_FNC`), "External RAM" (`MPAGE`), "Stretch Memory Cycles", & Table 2-5, pp. 2-12–2-14, 2-25–2-26
- Synopsys DW8051 Databook v3.2a, Ch. 4 "16-Bit Address Memory Interface" & "External RAM Timing", pp. 4-47–4-60

### Caveats

- `SPC_FNC` (`0x8F`) is unmodeled (`MOVX` always accesses `CPU.XDATA`).

---

## External SFR Bus and Bit Addressing

### Hardware behavior

- **External SFR Bus (`sfr_addr`, `sfr_data_out`, `sfr_data_in`, `sfr_wr`, `sfr_rd`):**
  - `DW8051_core` exposes an 8-bit synchronous on-chip peripheral bus covering unused addresses in `0x80`–`0xFF`. Writes assert `sfr_wr` during `C1` (latched on the rising `clk` edge ending `C1`); reads assert `sfr_rd` during `C3` (sampled on the rising `clk` edge ending `C3`).
  - **Internal SFR decode priority:** `DW8051_core` ignores `sfr_data_in` whenever `sfr_addr` matches an internal SFR built into the configured core; external peripherals can only occupy free SFR slots (including standard port addresses `0x80`, `0x90`, `0xA0`, `0xB0` when external 8051 parallel port modules are omitted, as listed in `Table 4-8`).
- **Bit Addressing (`0x00`–`0xFF`):**
  - Bit addresses `0x00`–`0x7F` address bits `0`–`7` of `IRAM` bytes `0x20`–`0x2F` (`byteAddr = 0x20 + (bitAddr >> 3)`, `bit = bitAddr & 7`).
  - Bit addresses `0x80`–`0xFF` address bits `0`–`7` of **direct SFRs whose byte address ends in `0h` or `8h`** (`sfrAddr = bitAddr & 0xF8`, `bit = bitAddr & 7`), namely `0x80`, `0x88` (`TCON`), `0x90`, `0x98` (`SCON0`), `0xA0`, `0xA8` (`IE`), `0xB0`, `0xB8` (`IP`), `0xC0` (`SCON1`), `0xC8` (`T2CON`), `0xD0` (`PSW`), `0xD8` (`EICON`), `0xE0` (`ACC`), `0xE8` (`EIE`), `0xF0` (`B`), and `0xF8` (`EIP`).
  - External SFR peripherals mapped at `0x80`, `0x90`, `0xA0`, or `0xB0` automatically participate in bit-read (`JB`, `JNB`, `MOV C, bit`, `ANL`/`ORL C, [/]bit`) and bit read-modify-write (`SETB`, `CLR`, `CPL`, `JBC`, `MOV bit, C`) instructions.

### Applicability to RTL837x

- **Confirmed:** Realtek attaches all SoC management controllers—SPI flash (`0x80`, `0x9A`–`0x9E`, `0xA9`–`0xAF`, `0xB1`–`0xB2`, `0xBC`), code bank selector and hardware bank stack (`0x96`, `0xBB`), SerDes/switchcore indirect access (`0x93`–`0x94`, `0xA0`–`0xA7`), NIC ring DMA (`0xB3`–`0xB7`), and SMI/MDIO (`0xC2`–`0xC5`)—to the DW8051 external SFR bus, including bit-addressable `SFR_FLASH_EXEC` at `0x80` (`SETB 0x82` triggers flash execution; `JB 0x80, $` polls busy) and `SFR_EXEC_GO` at `0xA0`.

### Implementation

- Source: [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`CPU.SetSFRHooks`, `CPU.ReadDirect`, `CPU.WriteDirect`, `CPU.ReadBit`, `CPU.WriteBit`, `CPU.RawSFR`, `CPU.SetRawSFR`)

`WriteBit` on an SFR (`bitAddr >= 0x80`) reads `sfrAddr = bitAddr & 0xF8` via `ReadDirect`, modifies `1 << (bitAddr & 7)`, and writes back via `WriteDirect`, invoking registered peripheral `SFRWriteHook` callbacks identically to byte writes.

### Tests

- Existing: [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go) — `TestBitOperationsAndSFRHook`, `TestOpcodeTable` (`JB_taken`, `JNB_taken`, `JBC_clears_bit` on `IRAM` bit `0x00`)
- Needed: Verify `JBC` (`0x10`) and `CPL bit` (`0xB2`) on an SFR with both read and write hooks attached.

### References

- Synopsys DW8051 Databook v3.2a, Ch. 2 "Internal RAM", pp. 2-14–2-16
- Synopsys DW8051 Databook v3.2a, Ch. 3 "SFR Bus Peripheral Interface", "External SFR Bus", & "Bit Addressing", Table 3-13, pp. 3-35–3-37
- Synopsys DW8051 Databook v3.2a, Ch. 4 "Custom SFR Peripheral Integration", Table 4-8, Figures 4-29–4-31, pp. 4-60–4-64
- Synopsys DW8051 Databook v3.2a, Appendix B "Parallel Ports", p. B-4

### Caveats

- **Read hooks fire during read-modify-write operations:** In `pkg/mcs51`, byte read-modify-write instructions (`INC direct`, `DEC direct`, `ANL`/`ORL`/`XRL direct`, `DJNZ direct`) and `WriteBit` on an SFR (`SETB`, `CLR`, `CPL`, `JBC`, `MOV bit, C`) call `ReadDirect()` before `WriteDirect()`, which invokes any attached `SFRReadHook` (for example, an RMW instruction targeting `SFR_BANK_RET` `0xBB` would pop `SoC.bankStack` on the read phase before pushing on the write phase).

---

## RTL837x Program Memory Banking (`PSBANK` – `0x96`, `SFR_BANK_RET` – `0xBB`)

### Hardware behavior

Standard `DW8051_core` addresses at most 64 KB of program memory (`0x0000`–`0xFFFF`). To execute ~512 KB–4 MB switch flash images (`512 KB`–`2 MB` active code/data), RTL837x places a **banked code MMU** behind the 64 KB program space controlled by two custom SFRs (outside generic Synopsys `DW8051_core`):

- **Common (unbanked) region (`PC` `0x0000`–`0x3FFF`, 16 KB):** Backed by 16 KB of on-die RAM (**Confirmed** by `RTLPlayground`'s OTA self-updater erasing and rewriting SPI flash `0x000000` while executing from `0x22F5`–`0x2435`; whether wired to `DW8051_core` `irom_bus` with `rom_addr_size = 14` or external `mem_bus` with `rom_addr_size = 0` is **Inferred**), populated at boot/reset from SPI flash byte offset `0x0002`–`0x4001` (following the 2-byte `0x4000` LE header on full flash dumps). Holds interrupt vectors, startup code, and cross-bank call trampolines.
- **Banked window (`PC` `0x4000`–`0xFFFF`, 48 KB per bank):** Selected by `SFR_PSBANK` (`0x96`, **Confirmed**). In `rtl51`'s `SoC.readCode` model (`PSBANK` reset `0x01`, 6-bit mask `0x3F`, and `PSBANK == 0` aliasing Bank 1 are **emulator conventions / Inferred**):
  $$\text{Flash Offset} = \text{0x004000} + (\max(\text{PSBANK} \ \& \ \text{0x3F}, 1) - 1) \times \text{0xC000} + (\text{PC} - \text{0x4000})$$
  Bank $B \in [1, 63]$ maps to `0x004000 + (B - 1) * 0xC000` (up to ~3 MB addressable across 63 banks; inspected images use ~10–42 banks).
- **Bank-return register (`SFR_BANK_RET` – `0xBB`):** Vendor Keil C51 banked call trampolines save the caller's bank with `MOV 0xBB, 0x96` (`85 96 BB`, 4–31 trampolines per vendor image) and restore it on return with `MOV 0x96, 0xBB` (`85 BB 96`), providing **Strong evidence** for an on-chip LIFO stack (`RTLPlayground` never touches `0xBB`, pushing `0x96` onto `IRAM` instead).

### Applicability to RTL837x

- **Confirmed (banking) / Strong evidence (`0xBB` LIFO):** Required to boot multi-bank Keil C51 vendor images and multi-bank SDCC `RTLPlayground` images.

### Implementation

- Source: [`pkg/rtl837x/soc.go`](../../pkg/rtl837x/soc.go) (`SFR_BANK_RET`, `maxBankStackDepth = 64`, `NewSoC` bank-stack SFR hooks, `SoC.reloadCommonCode`, `SoC.readCode`), [`pkg/mcs51/cpu.go`](../../pkg/mcs51/cpu.go) (`SFR_PSBANK = 0x96`, `CPU.Reset`)

### Tests

- Existing:
  - [`pkg/mcs51/cpu_test.go`](../../pkg/mcs51/cpu_test.go): `TestMOVDirectSrcDstAndBankTrampoline` (verifies `0x85` `MOV direct, direct` operand order on a flat `CPU` without `SoC` hooks)
  - [`pkg/rtl837x/reset_test.go`](../../pkg/rtl837x/reset_test.go): `TestNICResetBitResetsOnlyNIC`, `TestChipSoftResetClearsVolatileStateAndPreservesNVRAMAndAttachments`
  - [`pkg/rtl837x/soc_test.go`](../../pkg/rtl837x/soc_test.go): `TestBootSWTG118ASV2`, `TestBootStandaloneUpdateImage`, `TestBootRTLPlayground` (all three skip under `-short`)
- Needed:
  - Short-mode unit test in `pkg/rtl837x` directly exercising nested multi-level `SFR_BANK_RET` pushes/pops and empty-stack fallback on `SoC`.

### References

- Synopsys DW8051 Databook v3.2a, Ch. 2 "Program Memory", pp. 2-12–2-13, & Ch. 4 Table 4-8 "Available SFR Addresses for External Peripherals" (`0x96` in `93h–97h`, `0xBB` in `B9h–BFh`), pp. 4-60–4-61
- RTL837x firmware disassembly & `rtl51` SoC implementation ([`pkg/rtl837x/soc.go`](../../pkg/rtl837x/soc.go))

### Caveats

- `maxBankStackDepth = 64` caps the emulated `SFR_BANK_RET` LIFO depth in `SoC`; exact hardware LIFO depth and overflow/underflow behavior on RTL837x silicon are unknown (see [`rtl837x-core-configuration.md`](rtl837x-core-configuration.md#open-hardware-questions)).
