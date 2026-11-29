package netbridge

import (
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/brennoo/rtl51/pkg/firmware"
)

// httpClientTimeout is raised in netbridge_race_test.go, since -race slows the emulated CPU enough to need it.
var httpClientTimeout = 3 * time.Second

// checkMacFwdTable checks the forwarding table lists gVisor's MAC on a mapped port and that the
// pages around it render in full.
func checkMacFwdTable(t *testing.T, w *webClient) {
	t.Helper()
	for _, ep := range []string{"/info.cgi", "/mac.cgi?page=fwd_tbl", "/info.cgi"} {
		body := w.get(ep)
		if !strings.Contains(strings.ToLower(body), "</html>") {
			t.Fatalf("GET %s truncated response (missing </html>):\n%s", ep, body)
		}
		if ep != "/mac.cgi?page=fwd_tbl" {
			continue
		}
		if up := strings.ToUpper(body); !strings.Contains(up, "02:00:5E:10:00:FE") && !strings.Contains(up, "02-00-5E-10-00-FE") {
			t.Fatalf("GET %s missing gVisor's learned MAC entry:\n%s", ep, body)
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
	checkMacFwdTable(t, newWebClient(t, bridge, soc.Info.IP.String()))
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
	checkMacFwdTable(t, w)
}

func TestHasivoPoEWebUI(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	soc, _, bridge := bootBridge(t, "../../firmwares/S600WP-4GT-2SX-SEV1.9.bin")
	runCPUs(t, soc)
	w := newWebClient(t, bridge, soc.Info.IP.String())
	for _, tc := range []struct{ endpoint, want string }{
		{"/pse_system.cgi", "pse_sys_pwr"},
		{"/pse_port.cgi", "53.20"},
	} {
		if body := w.get(tc.endpoint); !strings.Contains(body, tc.want) {
			t.Fatalf("unexpected %s response (want %q):\n%s", tc.endpoint, tc.want, body)
		}
	}
	checkMacFwdTable(t, w)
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
