# DW8051 & RTL837x Hardware Reference

This directory provides concise, source-linked hardware documentation for the Synopsys DesignWare DW8051 microcontroller core and its integration inside Realtek RTL8372 / RTL8372N / RTL8373 switch SoCs as modeled by `rtl51`.

## Agent and Contributor Guidance

> Before changing DW8051 CPU, timer, interrupt, serial, or memory-interface behavior, consult the relevant note in this directory. First check [`rtl837x-core-configuration.md`](rtl837x-core-configuration.md) to verify whether an optional macrocell feature is present in the RTL837x target, then use the Synopsys DW8051 Databook notes as the behavioral specification. If emulator behavior changes, update the corresponding reference note and add a regression test. Mark unverified hardware details as uncertain rather than guessing.

Every change to CPU, timer, interrupt, UART, or bus/SFR emulation should answer four questions from these notes:

1. **What does the DW8051 macrocell specify?** (Cycle counts, clock dividers, flag transitions, reset state.)
2. **How is the RTL837x target configured?** (Which synthesis parameters, custom SFR bridges, and banking hooks exist.)
3. **Where is the behavior implemented in `rtl51`?** (Exact Go package, file, and function.)
4. **Which tests protect that behavior?** (Existing unit/integration tests and remaining test gaps.)

---

## Source Hierarchy and Applicability

When researching or reviewing hardware behavior, resolve conflicts using this precedence order:

1. **RTL837x-specific evidence** — Primary authority for which DW8051 synthesis options, custom SFRs, clock rates, and memory banking schemes exist on the target SoC. Derived from unmodified vendor and open-source (`RTLPlayground`) firmware images, register behavior, disassembly, and `rtl51` integration tests.
2. **Synopsys *DesignWare DW8051 MacroCell Solution Databook*, Version 3.2a (June 2000)** — Primary behavioral specification for the DW8051 CPU core and internal peripherals (`DW8051_core`), subject to the synthesis parameters instantiated in the target SoC.
3. **Generic 8051 / MCS-51 architecture references** — Background context for standard instruction semantics only. Never use traditional 12-clock 8051 assumptions to override DW8051 4-clock bus timing, `CKCON` prescalers, stretch cycles, or extended interrupt rules.

### Citation Conventions and Caveats

- **Configurable IP core:** The Synopsys databook documents a parameterized macrocell (`ram_256`, `timer2`, `rom_addr_size`, `serial`, `extd_intr`). Describing an optional feature in the databook does not imply that Realtek enabled it in RTL837x silicon.
- **Printed page labels:** All databook citations record the document version (`v3.2a`) and **printed chapter-page numbers** (for example, `p. 2-24` or `pp. 3-45–3-49`), which differ from 1-based PDF viewer page indices.
- **Original summaries only:** Notes in this repository are authored in original implementation-focused prose and derived reference summaries rather than verbatim manual excerpts or timing diagrams. Do not commit proprietary PDF manuals to the repository.

---

## Reference Index

| Document | Scope | Status |
| :--- | :--- | :--- |
| [`rtl837x-core-configuration.md`](rtl837x-core-configuration.md) | RTL837x DW8051 parameter matrix, custom SFR map, `Reg 0x6040` clock modes, and confidence ratings | Reviewed against databook; hardware evidence partial |
| [`dw8051-architecture.md`](dw8051-architecture.md) | 4-clock CPU cycle model, opcode cycle counts, dual `DPTR`, `PCON` Idle/Stop modes, reset, and `Step()` accounting | Reviewed against databook; hardware evidence partial |
| [`dw8051-timers.md`](dw8051-timers.md) | Timers 0/1 modes 0–3, `CKCON` rate selection, Timer 2 modes, baud-rate clock generation, and checked formulas | Reviewed against databook; hardware evidence partial |
| [`dw8051-interrupts.md`](dw8051-interrupts.md) | Standard vs. extended interrupt unit, priority arbitration, flag clearing, `RETI`/`IE`/`IP` latency, and pin limitations | Reviewed against databook; hardware evidence partial |
| [`dw8051-serial.md`](dw8051-serial.md) | Serial Port 0/1 modes 0–3, `SCON`/`SBUF` flags, Timer 1/2 baud equations, and `SoC` console modeling | Reviewed against databook; hardware evidence partial |
| [`dw8051-memory-and-bus.md`](dw8051-memory-and-bus.md) | Program, `IRAM`, `SFR`, bit-addressable, and `XDATA` spaces, `MPAGE`, `CKCON` stretch cycles, and `PSBANK` code banking | Reviewed against databook; hardware evidence partial |

---

## Known Emulator Gaps

`pkg/mcs51` does not yet match these notes in the following areas. Each gap is tracked as a GitHub issue and removed from this list when fixed.

- Timer 1 stops while Timer 0 is in Mode 3 ([timers](dw8051-timers.md#timers-0-and-1-tmod--0x89-tcon--0x88-tl0th0tl1th1)).
- Timer 2 reloads from `RCAP2` instead of wrapping to `0x0000` in capture mode (`CP/RL2 = 1`) ([timers](dw8051-timers.md#timer-2-t2con--0xc8-rcap2lrcap2h-tl2th2)).
- Timers keep counting internal clocks when `C/T = 1` instead of holding ([timers](dw8051-timers.md#timers-0-and-1-tmod--0x89-tcon--0x88-tl0th0tl1th1)).
- `PCON`, `EXIF`, `IP`, `EIE`, and `EIP` reset to `0x00` and their hardwired bits are writable ([architecture](dw8051-architecture.md#reset-behavior)).
- `CPU.Reset()` clears `IRAM` ([architecture](dw8051-architecture.md#reset-behavior)).
