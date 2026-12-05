# rtl51

[![CI](https://github.com/brennoo/rtl51/actions/workflows/ci.yml/badge.svg)](https://github.com/brennoo/rtl51/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/brennoo/rtl51?display_name=tag)](https://github.com/brennoo/rtl51/releases)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Pure-Go SoC & L2 switch emulator for Realtek **RTL8372 / RTL8372N / RTL8373** 2.5GbE/10GbE switches.

Boot unmodified vendor/open-source DW8051 firmware (HRUI, Horaco, Hasivo, Sirivision, RTLPlayground, and compatible OEM builds) on your laptop in ~2 seconds — serial console, Web UI, L2 switching fabric, UDP port tunnels, and Wireshark `pcapng` capture included. Zero root, zero TAP devices, zero hardware.

![rtl51 booting firmware and serving the switch Web UI](demo.gif)

```
          firmware.bin (SPI NOR dump or web-upgrade .bin)
                                 │
                                 ▼
┌──────────────────────────────────────────────────────────────────┐
│  DW8051 CPU (32-bank Keil/SDCC) ◄────►  SPI NOR Flash + OTP      │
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

# Grab an RTLPlayground image (or any vendor image listed in firmwares/firmwares.txt)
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

Use `-mac <addr>` to assign distinct hardware MACs when booting multiple copies of the same image, `speed=<rate>` on `-port` to cap negotiated link speed, `-portmap 4,5,6,7,8,3` / `-mgmt-port <N>` for custom board layouts, and `-turbo` to run unpaced.

## What's Emulated

- **`pkg/mcs51`** — Instruction-level DW8051 core, 32-bank Keil C51 / SDCC code banking (`PSBANK` / `0xBB` hardware LIFO), `MOV Direct, Direct` operand ordering, Timers 0/1/2, `PCON` idle wake, and 2-level `IP` interrupt preemption.
- **`pkg/rtl837x`** — Copy-on-write SPI NOR flash with automatic `0x48` Security Register calibration (`v1`, `v2-algo1`, `sirivision`); 4096-entry VLAN & L2 SRAM tables with learning/aging; L2 forwarding engine (802.1Q, STP/RSTP, LACP/LAG, IGMP/MLD CPU trapping & multicast forwarding, RLDP loop detection, port isolation); per-port MIB traffic & drop counters; Clause 45 MDIO & SerDes link/auto-negotiation state; mock I2C PoE PSE & SFF-8472 SFP+ EEPROM/DDM; chip & NIC soft reset; CPU NIC DMA (`0x8899` tags); per-port `pcapng` writer.
- **`pkg/netbridge`** — In-process gVisor `netstack` auto-learning the switch IP (across static & DHCP changes), HTTP proxy for the Web UI, and UDP port tunnels.
- **`pkg/firmware`** — Content-based image inspector (including `RTLPlayground` board descriptors), checksum patcher, and standalone web-upgrade `.bin` unpacker (synthesizes a 2 MB flash image + interrupt vector stubs in memory so update files boot without a SPI dump).
- **Not emulated** — Cycle-exact DW8051/peripheral timing (`CKCON`, wait states, baud-rate delays), RMON size-bucket & physical error MIB counters, hardware ACLs (beyond the LACP trap rule), L2 CAM overflow slots, ASIC-autonomous IGMP snooping, and QoS/rate-limiting.

## Reference Firmwares

The repo doesn't carry vendor firmware. [`firmwares/firmwares.txt`](firmwares/firmwares.txt) lists where the images I test against can be found, as `URL,name,sha256`, and [`firmwares/README.md`](firmwares/README.md) says what each one is. Any compatible image you already have works too.

## Testing

```bash
# drop reference images into firmwares/ first; tests that need a missing image skip
go test ./...
go test -race -short ./...
```

The test suite boots the reference firmware images end-to-end and verifies Web UI & JSON endpoints, IP/DHCP changes, port link/speed config, MIB counters, SFP+ DDM, soft reset, VLANs, STP, LACP, IGMP, RLDP, UDP port tunnels, and `pcapng` output.

## License & Credits

- **`rtl51` source code** is released under the [MIT License](LICENSE).
- **Firmware binaries** aren't in this repo and aren't mine; they belong to their respective vendors and authors under their own licenses.
- **Credits**: Builds on foundational RTL837x firmware, register, flash layout, and OTP (`encuid` / `encuid2`) reverse-engineering work from [up-n-atom/SWTG118AS](https://github.com/up-n-atom/SWTG118AS), [JiaY-shi/rtl83xx](https://github.com/JiaY-shi/rtl83xx), and the ServeTheHome community, as well as board port profiles from [logicog/RTLPlayground](https://github.com/logicog/RTLPlayground) (MIT).
