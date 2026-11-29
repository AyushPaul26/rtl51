# rtl51

[![CI](https://github.com/brennoo/rtl51/actions/workflows/ci.yml/badge.svg)](https://github.com/brennoo/rtl51/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/brennoo/rtl51?display_name=tag)](https://github.com/brennoo/rtl51/releases)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Pure-Go SoC & L2 switch emulator for Realtek **RTL8372 / RTL8372N / RTL8373** 2.5GbE/10GbE switches.

Boot unmodified vendor DW8051 firmware (HRUI, Horaco, Sodola, Hasivo, Sirivision) on your laptop in ~2 seconds — serial console, Web UI, L2 switching fabric, UDP port tunnels, and Wireshark `pcapng` capture included. Zero root, zero TAP devices, zero hardware.

```
          firmware.bin (SPI NOR dump or web-upgrade .bin)
                                 │
                                 ▼
┌──────────────────────────────────────────────────────────────────┐
│  DW8051 CPU (32-bank Keil C51)  ◄────►  SPI NOR Flash + OTP      │
│        │                  │                                      │
│      UART            Switchcore ASIC + L2 Forwarding Engine      │
│        │             (VLAN, STP, LACP, IGMP, RLDP, I2C PoE)      │
└────────┼──────────────────────┬───────────────────┬──────────────┘
         ▼                      ▼                   ▼
  stdin / stdout         gVisor netstack     UDP port tunnels
   (serial CLI)      http://127.0.0.1:8080   & per-port pcapng
```

## Quick Start

Grab a prebuilt binary from [Releases](https://github.com/brennoo/rtl51/releases), install via Go, or build from source:

```bash
git clone https://github.com/brennoo/rtl51.git && cd rtl51
go build ./cmd/rtl51
./rtl51 boot ./firmwares/SWTG118AS-v2.0.bin
```

Or install just the CLI:

```bash
go install github.com/brennoo/rtl51/cmd/rtl51@latest
```

Once booted:
- **Serial console** is attached to `stdin`/`stdout` (`Ctrl+C` to exit; password shown by `rtl51 inspect`).
- **Web UI** is forwarded to `http://127.0.0.1:8080` (default credentials: `admin` / `admin`).
- **Read-only by default**: input images are never modified; pass `-write-flash out.bin` to persist NVRAM/config changes on exit.

## CLI & Lab Recipes

### Inspect, Checksum & SPI OTP

```bash
# Inspect image layout, chip ID, checksums, OTP algo, default IP/MAC, and serial password
./rtl51 inspect ./firmwares/SWTG118AS-v2.0.bin

# Verify or recalculate 0x12345678 runtime header & payload checksums
./rtl51 checksum ./firmwares/HRRF_V200.2.5_ZX310S-4T2XH_0422.bin
./rtl51 checksum -o patched.bin modified.bin

# Generate SPI Flash Security Register (0x48) payload for a flash chip UID
./rtl51 otp -a v1         10093f3010093f30
./rtl51 otp -a 1          e6632c25a344b330   # v2-algo1 (-a 2 for v2-algo2, -a sirivision)
```

### Multi-Switch Labs & Wireshark Capture

Attach front-panel ports to UDP datagram tunnels (GNS3/QEMU `NIO_UDP` wire format — 1 datagram = 1 raw Ethernet frame, works with Scapy or another `rtl51` instance) and dump every port + the `0x8899`-tagged CPU interface (`cpu9`) to `pcapng`:

```bash
# Cable port 2 on Switch A to port 2 on Switch B and capture Switch A's fabric
./rtl51 boot -http 127.0.0.1:8081 -pcap switch-a.pcapng \
  -port 2=127.0.0.1:10001,peer=127.0.0.1:10002 ./firmwares/SWTG118AS-v2.0.bin

./rtl51 boot -http 127.0.0.1:8082 -mac 02:00:00:00:00:02 \
  -port 2=127.0.0.1:10002,peer=127.0.0.1:10001 ./firmwares/SWTG118AS-v2.0.bin
```

Use `-mac <addr>` to assign distinct hardware MACs when booting multiple copies of the same image, and `-portmap 4,5,6,7,8,3` / `-mgmt-port <N>` for custom board layouts.

## What's Emulated

- **`pkg/mcs51`** — Machine-cycle-accurate DW8051 core, 32-bank Keil C51 code banking (`PSBANK` / `0xBB` hardware LIFO), `MOV Direct, Direct` operand ordering, Timers 0/1/2, and 2-level `IP` interrupt preemption.
- **`pkg/rtl837x`** — Copy-on-write SPI NOR flash with automatic `0x48` Security Register calibration (`v1`, `v2-algo1`, `v2-algo2`, `sirivision`); 4096-entry VLAN & L2 tables with learning/aging; L2 forwarding engine (802.1Q, STP/RSTP, LACP/LAG, IGMP/MLD snooping, RLDP loop detection, port isolation); Clause 45 MDIO/SerDes; 4-port I2C PoE PSE telemetry; CPU NIC DMA (`0x8899` tags); per-port `pcapng` writer.
- **`pkg/netbridge`** — In-process gVisor `netstack` auto-learning the switch IP (across static & DHCP changes), HTTP proxy for the Web UI, and UDP port tunnels.
- **`pkg/firmware`** — Content-based image inspector, checksum patcher, and standalone web-upgrade `.bin` unpacker (synthesizes a 2 MB flash image + interrupt vector stubs in memory so update files boot without a SPI dump).

## Reference Firmwares

Seven unmodified vendor images (512 KB unmanaged, 2 MB/4 MB full SPI dumps, and standalone web-upgrade `.bin` files are included in [`./firmwares`](firmwares) for quick boot and end-to-end testing — see [`firmwares/README.md`](firmwares/README.md) for the full list and provenance notice.

## Testing

```bash
go test ./...
go test -race -short ./...
```

The test suite boots the reference firmware images end-to-end and verifies Web UI endpoints, NVRAM/IP changes, VLANs, STP, LACP, IGMP, RLDP, UDP port tunnels, and `pcapng` output.

## License & Credits

- **`rtl51` source code** is released under the [MIT License](LICENSE).
- **Firmware binaries** in [`./firmwares`](firmwares/README.md) are unmodified third-party vendor dumps and web-upgrade images downloaded from the internet. They are **not** my work and are **not** covered by the MIT license — all rights belong to their respective copyright holders, and they are kept solely for emulation testing and research.
- **Credits**: Builds on foundational RTL837x firmware, register, flash layout, and OTP (`encuid` / `encuid2`) reverse-engineering work from [up-n-atom/SWTG118AS](https://github.com/up-n-atom/SWTG118AS), [JiaY-shi/rtl83xx](https://github.com/JiaY-shi/rtl83xx), and the ServeTheHome community, as well as board port profiles from `logicog/RTLPlayground` (MIT).
