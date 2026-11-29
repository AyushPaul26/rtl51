# Reference Firmware Images

The `.bin` files in this directory are unmodified third-party vendor SPI NOR flash dumps and standalone web-upgrade images downloaded from publicly accessible internet sources (vendor support pages and hardware enthusiast forums).

**Notice:** These firmware binaries are **not** the work of the `rtl51` author and are **not** covered by the repository's MIT [`LICENSE`](../LICENSE). All rights remain with their respective vendors and copyright holders. They are included solely as reference test fixtures for emulation verification, interoperability testing, and security/protocol research.

| File | Kind | Notes |
| :--- | :--- | :--- |
| `SWTG118AS-v1.0-unmanaged.bin` | `full-unmanaged` | 512 KB unmanaged RTL8373 (`9600` baud IOL CLI) |
| `SWTG118AS-v2.0.bin` | `full-managed` | HRUI v1.x 8+1 port RTL8373 (`v1` OTP, Cookie auth) |
| `SWTG115AS-v2.0.bin` | `full-managed` | HRUI v1.x 4+1 port RTL8372 (4 MB flash layout) |
| `SWTG018AS-A-v2.0.1.bin` | `full-managed` | Horaco v2.0.1 8+1 port (`v2-algo1` OTP, `Referer` check, `dhcp_snooping.cgi`) |
| `HRRF_V200.2.5_ZX310S-4T2XH_0422.bin` | `update` | HRUI V200.2.5 4+2 port (`transceiver.cgi`, `savecfg.cgi`) |
| `S600WP-4GT-2SX-SEV1.9.bin` | `update` | Hasivo v1.9 4+2 port PoE (`pse_system.cgi`, `pse_port.cgi`, `timed_reboot.cgi`) |
| `S25G2109F-240710EN-U.bin` | `update` | Sirivision 8+1 port (`sirivision` OTP, HTTP Basic Auth, LACP, `dhcp.cgi`) |
