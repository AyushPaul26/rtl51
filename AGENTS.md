# Agent Guidelines for `rtl51`

## DW8051 & RTL837x Hardware Reference

Before changing DW8051 CPU, timer, interrupt, serial (UART), or memory/SFR-bus behavior in `pkg/mcs51` or `pkg/rtl837x`, consult [`docs/reference/README.md`](docs/reference/README.md):

1. Check [`docs/reference/rtl837x-core-configuration.md`](docs/reference/rtl837x-core-configuration.md) first to verify whether a DW8051 synthesis option or custom SFR exists on the RTL837x target.
2. Treat the Synopsys *DW8051 MacroCell Solution Databook* (v3.2a) notes in `docs/reference/` as the behavioral specification for implemented core features; do not substitute generic 12-clock 8051 timing assumptions.
3. When changing emulated hardware behavior, update the corresponding note in `docs/reference/` and add or update regression tests (`go test -race -short ./...`).
4. Mark unverified hardware details explicitly as uncertain rather than guessing, and back target-specific **Confirmed** claims with concrete firmware or code evidence (e.g., `image@offset: bytes`, noting code offsets are `file_offset - 2` for `00 40` full flash dumps and `file_offset - 0x14` for `12 34 56 78` update images).
