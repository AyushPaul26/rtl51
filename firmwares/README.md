# Reference firmware

`firmwares.txt` has `URL,name,sha256` for the images I test against. Download them into this directory under `name` and check the hash. Some downloads are zips; the image is then the member called `name`. The `.bin` files are git-ignored.

| File | Kind | Notes |
| :--- | :--- | :--- |
| `SWTG118AS-v1.0-unmanaged.bin` | `full-unmanaged` | 512 KB unmanaged RTL8373 (`9600` baud IOL CLI) |
| `SWTG118AS-v2.0.bin` | `full-managed` | HRUI v1.x 8+1 port RTL8373 (`v1-algo1` OTP, Cookie auth) |
| `SWTG115AS-v2.0.bin` | `full-managed` | HRUI v1.x 4+1 port RTL8372 (4 MB flash layout) |
| `SWTG018AS-A-v2.0.1.bin` | `full-managed` | Horaco v2.0.1 8+1 port (`v2-algo1` OTP, `Referer` check, `dhcp_snooping.cgi`) |
| `SWTG124AS-v1.9.bin` | `full-managed` | ZX-SWTG124AS v1.9 (`v1-algo1` OTP) |
| `SWTG024AS-v2-RTL8372N.bin` | `full-unmanaged` | 512 KB unmanaged RTL8372N |
| `HRRF_V1.9.1_ZX-SWTGW218AS_0425.bin` | `update` | Horaco ZX-SWTGW218AS v1.9.1 8+2 port |
| `C6_RF_V1.9.1_ZX-SWTG124AS_0318.bin` | `update` | Horaco ZX-SWTG124AS v1.9.1 4+2 port |
| `RF_V1.9_HR-SWTGW124AS_0104.bin` | `update` | Horaco HR-SWTGW124AS v1.9 4+2 port |
| `S25G2109F-240710EN-U.bin` | `update` | Sirivision 8+1 port (`v1-algo2` OTP, HTTP Basic Auth, LACP, `dhcp.cgi`) |
| `HRRF_V200.2.5_ZX310S-4T2XH_0422.bin` | `update` | HRUI V200.2.5 4+2 port (`v2-algo1`, `transceiver.cgi`, `savecfg.cgi`) |
| `HRRF_V200.1.31_ZX310S-4T2XT_0202_en.bin` | `update` | HRUI ZX310S-4T2XT V200.1.31 4+2 port (`v2-algo1`) |
| `Hasivo-PoE-e59d1282.bin` | `update` | Hasivo PoE 4+2 port (`v1-algo1` OTP, `Hs2021cfgmg` login, `pse_system.cgi`, `pse_port.cgi`, `timed_reboot.cgi`) |
| `rtlplayground_v0_1_alpha_4c_2s.bin` | `full-rtlplayground` | Open-source RTLPlayground v0.1 alpha 4+2 port RTL8372 (`115200` baud CLI, JSON API) |
| `rtlplayground_v0_1_alpha_5_8c_1s.bin` | `full-rtlplayground` | Open-source RTLPlayground v0.1 alpha 8+1 port RTL8373 (`115200` baud CLI, JSON API) |
