# rtl51

Pure-Go SoC and network emulator for Realtek RTL8372 / RTL8372N / RTL8373 2.5GbE/10GbE switches running vanilla DW8051 firmware images (HRUI, Horaco, Sodola, Hasivo, Sirivision).

`rtl51` executes unmodified SPI NOR flash dumps (`512 KB`, `2 MB`, `4 MB`) as well as standalone web-upgrade `.bin` images, bridging the switch's internal uIP TCP/IP stack to a local TCP port via a userspace gVisor `netstack` NIC.

## Features

- **DW8051 Core (`pkg/mcs51`)**: Machine-cycle-accurate 8051 CPU, 32-bank Keil C51 code banking (`PSBANK` / `0xBB` hardware return stack), `MOV Direct, Direct` operand ordering, Timers 0/1/2, and 2-level interrupt priority preemption (`IP`).
- **RTL837x SoC Peripherals (`pkg/rtl837x`)**:
  - **SPI Flash & OTP Controller**: Copy-on-write flash emulation (`0x02`, `0x03`, `0x0B`, `0x20`, `0x42`, `0x44`, `0x48`, `0x4B`, `0x9F`, `0xBB`) with automatic Security Sector (`0x48`) calibration for `v1`, `v2-algo1`, `v2-algo2`, and `sirivision` OTP algorithms.
  - **Switchcore ASIC, SerDes & Clause 45 MDIO**: Emulates indirect VLAN (`4096` entries) and L2 tables, RTL8224 / internal 2.5G PHY registers, and SerDes pages.
  - **I2C PoE PSE Controller**: Emulates the 4-port IEEE 802.3af/at/bt PSE controller over the RTL8373 hardware I2C master (`0x0418..0x0424`), exposing static representative per-port voltage, current, power, and class telemetry.
  - **CPU NIC DMA**: Bridges raw Ethernet frames between the 8051 `uIP` driver (`0x7844..0x7890`) and the host.
- **Userspace Network Bridge (`pkg/netbridge`)**: In-process gVisor TCP/IP stack that auto-learns the switch's IP (`192.168.2.1`, `192.168.1.199`, `10.10.1.34`, etc.) and proxies local HTTP requests into the switch Web UI.
- **Standalone Update Unpacker (`pkg/firmware`)**: Directly boots vendor web-upgrade `.bin` files (`0x12345678` runtime header) by synthesizing a 2 MB flash layout and interrupt vector stubs in memory.

## Build

```bash
go build -o rtl51 ./cmd/rtl51
```

## Usage

### Inspect a Firmware Image

```bash
./rtl51 inspect ./firmwares/SWTG118AS-v2.0.bin
```

### Boot a Firmware Image (Serial Console + Web UI)

```bash
./rtl51 boot -http 127.0.0.1:8080 ./firmwares/SWTG118AS-v2.0.bin
```

- **Serial Console**: Connected directly to `stdin` / `stdout` (press `Ctrl+C` to exit).
- **Web UI**: Forwarded to `http://127.0.0.1:8080` (default credentials on vanilla images: `admin` / `admin`).
- **Persist Flash Changes**: Pass `-write-flash out.bin` to save in-memory NVRAM/config changes on exit (input images are always opened read-only).

### Verify or Recalculate Checksums

```bash
./rtl51 checksum ./firmwares/HRRF_V200.2.5_ZX310S-4T2XH_0422.bin
./rtl51 checksum -o patched.bin modified.bin
```

### Generate OTP Security Register Payload

```bash
./rtl51 otp -a v1 10093f3010093f30
./rtl51 otp -a 1  e6632c25a344b330
```

## Included Reference Firmwares (`./firmwares`)

| File | Kind | Dialect / Coverage |
| :--- | :--- | :--- |
| `SWTG118AS-v1.0-unmanaged.bin` | `full-unmanaged` | 512 KB unmanaged RTL8373 (`9600` baud IOL CLI) |
| `SWTG118AS-v2.0.bin` | `full-managed` | HRUI v1.x 8+1 port RTL8373 (`v1` OTP, Cookie auth) |
| `SWTG115AS-v2.0.bin` | `full-managed` | HRUI v1.x 4+1 port RTL8372 (4 MB flash layout) |
| `SWTG018AS-A-v2.0.1.bin` | `full-managed` | Horaco v2.0.1 8+1 port (`v2-algo1` OTP, `Referer` check, `dhcp_snooping.cgi`) |
| `HRRF_V200.2.5_ZX310S-4T2XH_0422.bin` | `update` | HRUI V200.2.5 4+2 port (`transceiver.cgi`, `savecfg.cgi`) |
| `S600WP-4GT-2SX-SEV1.9.bin` | `update` | Hasivo v1.9 4+2 port PoE (`pse_system.cgi`, `pse_port.cgi`, `timed_reboot.cgi`) |
| `S25G2109F-240710EN-U.bin` | `update` | Sirivision 8+1 port (`sirivision` OTP, HTTP Basic Auth, LACP `trunk.cgi?page=lacp`, `dhcp.cgi`) |

## Testing

```bash
go test -v ./...
```
