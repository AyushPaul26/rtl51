package netbridge

import (
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/brennoo/rtl51/internal/testfw"
	"github.com/brennoo/rtl51/pkg/firmware"
	"github.com/brennoo/rtl51/pkg/rtl837x"
)

// httpClientTimeout is raised in netbridge_race_test.go, since -race slows the emulated CPU enough to need it.
var httpClientTimeout = 3 * time.Second

// checkMacFwdTable checks the forwarding table lists gVisor's MAC on a mapped port and that the
// pages around it render in full.
func checkMacFwdTable(t *testing.T, w *webClient, hostMAC net.HardwareAddr) {
	t.Helper()
	wantColon := strings.ToUpper(hostMAC.String())
	wantDash := strings.ReplaceAll(wantColon, ":", "-")
	for _, ep := range []string{"/info.cgi", "/mac.cgi?page=fwd_tbl", "/info.cgi"} {
		body := w.get(ep)
		if !strings.Contains(strings.ToLower(body), "</html>") {
			t.Fatalf("GET %s truncated response (missing </html>):\n%s", ep, body)
		}
		if ep != "/mac.cgi?page=fwd_tbl" {
			continue
		}
		if up := strings.ToUpper(body); !strings.Contains(up, wantColon) && !strings.Contains(up, wantDash) {
			t.Fatalf("GET %s missing gVisor's learned MAC %s:\n%s", ep, wantColon, body)
		}
		if strings.Contains(body, "<td></td>") || strings.Contains(body, "<td ></td>") {
			t.Fatalf("GET %s has empty table cell (unmapped port):\n%s", ep, body)
		}
	}
}

func TestWebUILoginAndFactoryCGI(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	for _, dumpPath := range []string{
		"../../firmwares/SWTG115AS-v2.0.bin",
		"../../firmwares/SWTG118AS-v2.0.bin",
		"../../firmwares/SWTG018AS-A-v2.0.1.bin",
		"../../firmwares/HRRF_V200.2.5_ZX310S-4T2XH_0422.bin",
	} {
		t.Run(filepath.Base(dumpPath), func(t *testing.T) {
			testWebUIOnDump(t, dumpPath)
		})
	}
}

// testWebUIOnDump drives the web UI like a browser on localhost: through StartTCPProxy, with
// unrelated cookies, and with the frameset's requests issued concurrently.
func testWebUIOnDump(t *testing.T, dumpPath string) {
	soc, serialLog, bridge := bootBridge(t, dumpPath)
	runCPUs(t, soc)
	w := newProxyWebClient(t, bridge)
	w.cookie = "other_localhost_session=xyz987; " + adminCookie

	if body := w.get("/login.cgi"); !strings.Contains(strings.ToLower(body), "login") {
		t.Fatalf("unexpected /login.cgi response: %q", body)
	}
	w.login()

	endpoints := []string{"/", "/menu.cgi", "/info.cgi", "/menu_ft.cgi", "/vlan.cgi?page=static"}
	if soc.Info.OTPAlgo == firmware.OTPAlgoV2_1 {
		endpoints = append(endpoints, "/panel.cgi", "/dhcp_snooping.cgi?page=dump")
	}
	var wg sync.WaitGroup
	for _, ep := range endpoints {
		wg.Go(func() {
			status, body, err := w.fetch(http.MethodGet, ep, "")
			if err != nil || status != http.StatusOK || len(body) < 200 || strings.Contains(body, `window.top.location.replace("/login.cgi")`) {
				t.Errorf("unexpected %s response: status=%d, err=%v, body=%q", ep, status, err, body)
			}
		})
	}
	wg.Wait()

	// Directly over gVisor: the proxy's fixed 10s deadline is too short for the large table under -race.
	checkMacFwdTable(t, newWebClient(t, bridge, soc.Info.IP.String()), bridge.HostMAC())
	if strings.Contains(serialLog.String(), "Error in getting pvid") {
		t.Fatalf("switch logged PVID error during HTTP traffic:\n%s", serialLog.String())
	}
}

func TestSirivisionWebUI(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	soc, _, bridge := bootBridge(t, "../../firmwares/S25G2109F-240710EN-U.bin")
	runCPUs(t, soc)
	// Through the proxy, so the Authorization header is checked to survive normalizeHTTPHeaders.
	// Sirivision has no /login.cgi and authenticates every request by basic auth.
	w := newProxyWebClient(t, bridge)
	for _, ep := range []string{"/", "/info.cgi", "/port.cgi", "/vlan.cgi?page=static", "/eee.cgi", "/mac_constraint.cgi", "/trunk.cgi?page=lacp", "/dhcp.cgi"} {
		if body := w.get(ep); len(body) < 200 {
			t.Fatalf("unexpected %s response: %q", ep, body)
		}
	}
	// Directly over gVisor: avoids the proxy's transfer deadline on slower runners or under -race.
	checkMacFwdTable(t, dialWebClient(t, bridge, bridge.SwitchIP().String()), bridge.HostMAC())
}

func TestTransceiverPageShowsAttachedSFPModule(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	soc, _, bridge := bootBridge(t, "../../firmwares/HRRF_V200.2.5_ZX310S-4T2XH_0422.bin")
	runCPUs(t, soc)
	w := newWebClient(t, bridge, soc.Info.IP.String())
	if body := w.get("/transceiver.cgi"); !strings.Contains(body, "Unknown") {
		t.Fatalf("empty cage rendered module data:\n%s", body)
	}
	soc.Attach(8) // Port 6: the SFP+ cage on SerDes 1
	waitFor(t, 30*time.Second, "the module on /transceiver.cgi", func() bool {
		body := w.get("/transceiver.cgi")
		for _, want := range []string{"SFP/SFP+", "LC", "10G Base-SR", "MultiMode", "850nm", "RTL51", "SFP-10G-SR", "EMU0000000000001"} {
			if !strings.Contains(body, want) {
				return false
			}
		}
		return true
	})
}

func TestHasivoPoEWebUI(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	soc, _, bridge := bootBridge(t, "../../firmwares/Hasivo-PoE-e59d1282.bin")
	runCPUs(t, soc)
	w := newWebClient(t, bridge, soc.Info.IP.String())
	for _, tc := range []struct{ endpoint, want string }{
		{"/pse_system.cgi", "pse_sys_pwr"},
		{"/pse_port.cgi", "PoE Port Status"},
	} {
		if body := w.get(tc.endpoint); !strings.Contains(body, tc.want) {
			t.Fatalf("unexpected %s response (want %q):\n%s", tc.endpoint, tc.want, body)
		}
	}
	checkMacFwdTable(t, w, bridge.HostMAC())
}

func TestIPCGIChangeAndDHCP(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	soc, _, bridge := bootBridge(t, swtg118)
	runCPUs(t, soc)
	// Through the proxy, which answers POST /ip.cgi itself when the IP change drops the connection.
	w := newProxyWebClient(t, bridge)
	w.login()

	// Static IP on a different /24, with gateway 192.168.1.1.
	w.post("/ip.cgi", "dhcp_state=0&ip=192.168.1.100&netmask=255.255.255.0&gateway=192.168.1.1&cmd=ip")
	if got := bridge.SwitchIP().String(); got != "192.168.1.100" {
		t.Fatalf("SwitchIP() after static IP change = %q, want %q", got, "192.168.1.100")
	}
	if body := w.get("/info.cgi"); !strings.Contains(body, "192.168.1.100") {
		t.Fatalf("unexpected /info.cgi body after static IP change:\n%s", body)
	}

	// With DHCP enabled the next request waits for the built-in DHCP server's lease.
	w.post("/ip.cgi", "dhcp_state=1&cmd=ip")
	if body := w.get("/info.cgi"); !strings.Contains(body, "192.168.1.100") {
		t.Fatalf("unexpected /info.cgi body after DHCP enable:\n%s", body)
	}
}

func TestDeriveHostIdentityDistinct(t *testing.T) {
	if got := deriveHostMAC([6]byte{}); got != defaultHostMAC {
		t.Fatalf("deriveHostMAC(zero) = %x, want %x", got, defaultHostMAC)
	}
	if got := deriveHostOctet([6]byte{}, 1); got != 254 {
		t.Fatalf("deriveHostOctet(zero, 1) = %d, want 254", got)
	}

	seenMAC := make(map[[6]byte]bool)
	seenOctet := make(map[byte]bool)
	for i := range 126 {
		swMAC := [6]byte{0x02, 0x00, 0x00, 0x00, 0x00, byte(i + 1)}
		hMAC := deriveHostMAC(swMAC)
		if hMAC[0]&1 != 0 || hMAC[0]&2 == 0 {
			t.Fatalf("host MAC %x is not locally-administered unicast", hMAC)
		}
		if hMAC == swMAC {
			t.Fatalf("host MAC %x collided with switch MAC", hMAC)
		}
		if seenMAC[hMAC] {
			t.Fatalf("duplicate host MAC %x for sequential switch MAC %x", hMAC, swMAC)
		}
		seenMAC[hMAC] = true

		oct := deriveHostOctet(swMAC, 1)
		if seenOctet[oct] {
			t.Fatalf("duplicate host octet %d for sequential switch MAC %x", oct, swMAC)
		}
		seenOctet[oct] = true
		if avoid := deriveHostOctet(swMAC, oct); avoid == oct {
			t.Fatalf("deriveHostOctet failed to avoid switch octet %d", oct)
		}
	}

	// Verify the two distinct built-in reference MACs get distinct host identities.
	macA := [6]byte{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
	macB := [6]byte{0x1c, 0x2a, 0xa3, 0x2f, 0x02, 0x53}
	if deriveHostMAC(macA) == deriveHostMAC(macB) {
		t.Fatal("reference switch MACs collided on hostMAC")
	}
	if deriveHostOctet(macA, 34) == deriveHostOctet(macB, 1) {
		t.Fatal("reference switch MACs collided on hostOctet")
	}
}

func TestTwoSwitchesDualWebUISameImage(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	testfw.Require(t, swtg118)
	rawA, infoA, err := firmware.LoadReadOnly(swtg118)
	if err != nil {
		t.Fatalf("LoadReadOnly: %v", err)
	}
	macB, _ := net.ParseMAC("02:00:00:00:00:02")
	rawB, infoB, err := rtl837x.OverrideMAC(rawA, infoA, macB)
	if err != nil {
		t.Fatalf("OverrideMAC: %v", err)
	}

	socA, _ := bootImage(t, rawA, infoA)
	socB, _ := bootImage(t, rawB, infoB)

	bridgeA, err := NewBridge(socA)
	if err != nil {
		t.Fatalf("NewBridge(A): %v", err)
	}
	t.Cleanup(bridgeA.Close)
	bridgeB, err := NewBridge(socB)
	if err != nil {
		t.Fatalf("NewBridge(B): %v", err)
	}
	t.Cleanup(bridgeB.Close)

	if bridgeA.HostMAC().String() == bridgeB.HostMAC().String() {
		t.Fatalf("both bridges chose same host MAC %s", bridgeA.HostMAC())
	}
	if bridgeA.HostOctet() == bridgeB.HostOctet() {
		t.Fatalf("both bridges chose same host octet %d", bridgeA.HostOctet())
	}

	// Cable front port 2 on Switch A directly to front port 2 on Switch B while both share 10.10.1.34.
	t.Cleanup(ConnectPorts(t.Context(), socA, frontChip(t, socA, 2), socB, frontChip(t, socB, 2)))
	runCPUs(t, socA, socB)

	wA := newWebClient(t, bridgeA, "10.10.1.34")
	wB := newWebClient(t, bridgeB, "10.10.1.34")

	// Both Web UIs must remain isolated with zero ARP poisoning even before changing Switch B's IP.
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			body := wA.get("/info.cgi")
			if !strings.Contains(body, "10.10.1.34") || !strings.Contains(strings.ToUpper(body), "AA:BB:CC:DD:EE:FF") {
				t.Errorf("Switch A /info.cgi unexpected identity:\n%s", body)
			}
		})
		wg.Go(func() {
			body := wB.get("/info.cgi")
			if !strings.Contains(body, "10.10.1.34") || !strings.Contains(strings.ToUpper(body), "02:00:00:00:00:02") {
				t.Errorf("Switch B /info.cgi unexpected identity:\n%s", body)
			}
		})
	}
	wg.Wait()
}

func TestOverrideMACOnUpdateImage(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	testfw.Require(t, "../../firmwares/HRRF_V200.2.5_ZX310S-4T2XH_0422.bin")
	raw, info, err := firmware.LoadReadOnly("../../firmwares/HRRF_V200.2.5_ZX310S-4T2XH_0422.bin")
	if err != nil {
		t.Fatalf("LoadReadOnly: %v", err)
	}
	const wantMAC = "02:00:00:00:00:11"
	mac, _ := net.ParseMAC(wantMAC)
	patchedRaw, patchedInfo, err := rtl837x.OverrideMAC(raw, info, mac)
	if err != nil {
		t.Fatalf("OverrideMAC: %v", err)
	}
	soc, _ := bootImage(t, patchedRaw, patchedInfo)
	bridge, err := NewBridge(soc)
	if err != nil {
		t.Fatalf("NewBridge: %v", err)
	}
	t.Cleanup(bridge.Close)
	runCPUs(t, soc)

	w := newWebClient(t, bridge, bridge.SwitchIP().String())
	body := w.get("/info.cgi")
	wantUpper := strings.ToUpper(wantMAC)
	if up := strings.ToUpper(body); !strings.Contains(up, wantUpper) && !strings.Contains(up, strings.ReplaceAll(wantUpper, ":", "-")) {
		t.Fatalf("/info.cgi missing overridden MAC %s:\n%s", wantUpper, body)
	}
}

func TestRebootCGIRecoversCleanly(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	soc, serialLog, bridge := bootBridge(t, swtg118)
	runCPUs(t, soc)

	w := newProxyWebClient(t, bridge)
	w.login()

	// Exercise the Web UI before reboot so NIC rings, L2 table, MIB counters, and XDATA session state are populated.
	for range 10 {
		if body := w.get("/info.cgi"); !strings.Contains(strings.ToLower(body), "</html>") {
			t.Fatalf("pre-reboot /info.cgi truncated:\n%s", body)
		}
	}
	parsePort1Stats := func(body string) (txGood, rxGood uint64) {
		t.Helper()
		row := portCGIRow(body, "Port 1")
		cols := strings.Split(row, "|")
		if len(cols) < 6 {
			t.Fatalf("unexpected Port 1 stats row %q in:\n%s", row, body)
		}
		var err error
		if txGood, err = strconv.ParseUint(cols[3], 10, 64); err != nil {
			t.Fatalf("parse Port 1 TxGood %q: %v", cols[3], err)
		}
		if rxGood, err = strconv.ParseUint(cols[5], 10, 64); err != nil {
			t.Fatalf("parse Port 1 RxGood %q: %v", cols[5], err)
		}
		return txGood, rxGood
	}
	preStats := w.get("/port.cgi?page=stats")
	preTx, preRx := parsePort1Stats(preStats)
	if preTx == 0 || preRx == 0 {
		t.Fatalf("expected non-zero pre-reboot Port 1 counters, got tx=%d rx=%d", preTx, preRx)
	}

	// Trigger a software reboot via POST /reboot.cgi and wait for the switch to reset and finish rebooting.
	if body := w.post("/reboot.cgi", "cmd=reboot"); !strings.Contains(strings.ToLower(body), "reboot") {
		t.Fatalf("unexpected POST /reboot.cgi response:\n%s", body)
	}
	waitFor(t, 15*time.Second, "chip soft reset", func() bool {
		return soc.ResetCount() >= 1
	})
	waitFor(t, 30*time.Second, "second uboot prompt after reboot", func() bool {
		return strings.Count(serialLog.String(), "Please input uboot password") >= 2
	})

	// Re-authenticate after reboot (old XDATA session was cleared) and verify clean HTTP, MIB, and L2 recovery.
	var infoBody string
	waitFor(t, 15*time.Second, "post-reboot HTTP ready", func() bool {
		if _, _, err := w.fetch(http.MethodPost, "/login.cgi", "username=admin&password=admin&language=EN&Response=f6fdffe48c908deb0f4c3bd36c032e72"); err != nil {
			return false
		}
		status, body, err := w.fetch(http.MethodGet, "/info.cgi", "")
		if err != nil || status != http.StatusOK || !strings.Contains(strings.ToLower(body), "</html>") {
			return false
		}
		infoBody = body
		return true
	})
	if !strings.Contains(infoBody, soc.Info.IP.String()) {
		t.Fatalf("post-reboot /info.cgi missing switch IP %s:\n%s", soc.Info.IP, infoBody)
	}
	postStats := w.get("/port.cgi?page=stats")
	postTx, postRx := parsePort1Stats(postStats)
	if postTx == 0 || postRx == 0 || postTx >= preTx || postRx >= preRx {
		t.Fatalf("expected reset post-reboot Port 1 counters below pre-reboot (pre tx=%d rx=%d, post tx=%d rx=%d)",
			preTx, preRx, postTx, postRx)
	}
	if resyncs := soc.NIC.TXResyncs(); resyncs != 0 {
		t.Fatalf("NIC TXResyncs = %d across reboot, want 0", resyncs)
	}
	checkMacFwdTable(t, newWebClient(t, bridge, bridge.SwitchIP().String()), bridge.HostMAC())
}
