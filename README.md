# rtl51

[![CI](https://github.com/brennoo/rtl51/actions/workflows/ci.yml/badge.svg)](https://github.com/brennoo/rtl51/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/brennoo/rtl51?display_name=tag)](https://github.com/brennoo/rtl51/releases)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Many inexpensive 2.5GbE/10GbE managed switches (HRUI, Horaco, Hasivo, Sirivision, NICGIGA, and similar OEM boxes) are built around a Realtek **RTL8372 / RTL8372N / RTL8373** switch ASIC controlled by an on-die **8051** microcontroller.

**`rtl51`** emulates the CPU, flash, and L2 switching fabric in pure Go so you can boot unmodified `.bin` files firmware on your laptop — Web UI, serial CLI, virtual cabling, and Wireshark capture included. No root, no TAP devices, no hardware required.

![rtl51 booting firmware and serving the switch Web UI](demo.gif)

```
          firmware.bin (SPI NOR dump or web-upgrade .bin)
                                 │
                                 ▼
┌──────────────────────────────────────────────────────────────────┐
│  DW8051 CPU (banked Keil/SDCC)  ◄────►  SPI NOR Flash + OTP      │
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

# Grab an RTLPlayground image (or any image listed in firmwares/firmwares.txt)
curl -fL -o firmwares/rtlplayground_v0_1_alpha_5_8c_1s.bin \
  https://github.com/RTLPlayground/firmware/releases/download/v0_1_alpha/rtlplayground_v0_1_alpha_5_8c_1s.bin

./rtl51 boot ./firmwares/rtlplayground_v0_1_alpha_5_8c_1s.bin
```

Or install just the CLI:

```bash
go install github.com/brennoo/rtl51/cmd/rtl51@latest
```

Once booted:
- **Serial console** is attached to `stdin`/`stdout` (`Ctrl+C` to exit; vendor CLI password shown by `rtl51 inspect`).
- **Web UI** is forwarded to `http://127.0.0.1:8080` (vendor default credentials: `admin` / `admin`; `RTLPlayground` has no login).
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
./rtl51 otp -a v1-1       10093f3010093f30   # v1-algo1 (-a v1-2 for v1-algo2)
./rtl51 otp -a v2-1       e6632c25a344b330   # v2-algo1 (-a v2-2 for v2-algo2)
```

### Multi-Switch Labs & Wireshark Capture

Cable emulated switches together over localhost UDP and capture traffic across all ports in Wireshark:

```bash
# Cable port 2 on Switch A to port 2 on Switch B and capture Switch A's fabric
./rtl51 boot -http 127.0.0.1:8081 -pcap switch-a.pcapng \
  -port 2=127.0.0.1:10001,peer=127.0.0.1:10002 ./firmwares/SWTG118AS-v2.0.bin

./rtl51 boot -http 127.0.0.1:8082 -mac 02:00:00:00:00:02 \
  -port 2=127.0.0.1:10002,peer=127.0.0.1:10001 ./firmwares/SWTG118AS-v2.0.bin
```

## Architecture & Scope

| Package | Role | Highlights |
| :--- | :--- | :--- |
| `pkg/mcs51` | 8051 CPU | DW8051 core, `PSBANK` code banking, timers 0–2, `CKCON`, idle mode, 2-level IRQ preemption |
| `pkg/rtl837x` | Switch SoC | L2 forwarding (VLAN, RSTP, LACP, IGMP, RLDP), MIB counters, SPI flash + OTP, MDIO/SerDes, mock PoE & SFP+ DDM, soft reset, `pcapng` capture |
| `pkg/netbridge` | Host networking | User-space gVisor TCP/IP stack, Web UI HTTP proxy, localhost UDP port tunnels |
| `pkg/firmware` | Image tools | Auto-detects chip/board/IP/passwords, fixes checksums, boots web-upgrade `.bin` files without a full SPI dump |

**Not emulated:** sub-instruction bus/baud delays, RMON size-bucket & physical error counters, general hardware ACLs, L2 CAM overflow slots, autonomous ASIC IGMP snooping, and QoS/rate limiting.

Hardware behavior, RTL837x core configuration, custom SFR mappings, and checked timer/baud formulas for the DW8051 core are documented in [`docs/reference/`](docs/reference/README.md).

## Reference Firmwares

The repo doesn't carry vendor firmware. [`firmwares/firmwares.txt`](firmwares/firmwares.txt) lists where the images I test against can be found, as `URL,name,sha256`, and [`firmwares/README.md`](firmwares/README.md) says what each one is. Any compatible image you already have works too.

## Testing

```bash
# drop reference images into firmwares/ first; tests that need a missing image skip
go test ./...
go test -race -short ./...
```

Integration tests boot the reference images end-to-end to exercise the Web UI, L2 protocols (VLAN, RSTP, LACP, IGMP, RLDP), MIB counters, soft reset, UDP tunnels, and `pcapng` capture.

## License & Credits

- **Source code:** [MIT License](LICENSE).
- **Firmware binaries:** Not included in this repository; all firmware belongs to its respective vendors and authors.
- **Credits:**
  - [up-n-atom/SWTG118AS](https://github.com/up-n-atom/SWTG118AS) — foundational re work: flash layout, register map, and SPI OTP (`encuid` / `encuid2`)
  - [JiaY-shi/rtl83xx](https://github.com/JiaY-shi/rtl83xx) — RTL837x switchcore and peripheral documentation
  - [logicog/RTLPlayground](https://github.com/logicog/RTLPlayground) — open-source firmware and board port profiles (MIT)
  - The [ServeTheHome](https://forums.servethehome.com/) community — OEM hardware teardowns and firmware dumps
