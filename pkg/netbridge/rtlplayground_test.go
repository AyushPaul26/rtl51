package netbridge

import (
	json "encoding/json/v2"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestRTLPlaygroundWebUIAndJSONEndpoints(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}

	cases := []struct {
		relPath      string
		wantCPU      string
		wantPorts    int
		wantVLAN1Hex string
	}{
		{
			relPath:      "../../firmwares/rtlplayground_v0_1_alpha_4c_2s.bin",
			wantCPU:      "Detecting CPU: RTL8372",
			wantPorts:    6,
			wantVLAN1Hex: "0x207e3f8",
		},
		{
			relPath:      "../../firmwares/rtlplayground_v0_1_alpha_5_8c_1s.bin",
			wantCPU:      "Detecting CPU: RTL8373",
			wantPorts:    9,
			wantVLAN1Hex: "0x207ffff",
		},
	}

	for _, tc := range cases {
		t.Run(filepath.Base(tc.relPath), func(t *testing.T) {
			soc, serialLog, bridge := bootBridge(t, tc.relPath)
			if !strings.Contains(serialLog.String(), tc.wantCPU) {
				t.Fatalf("serial boot log missing %q:\n%s", tc.wantCPU, serialLog.String())
			}
			runCPUs(t, soc)

			// Talk directly over gVisor first so JSON endpoints are covered without requiring localhost sockets.
			w := dialWebClient(t, bridge, bridge.SwitchIP().String())
			w.cookie = ""
			w.referer = false

			var infoResp struct {
				IPAddress  string `json:"ip_address"`
				IPGateway  string `json:"ip_gateway"`
				IPNetmask  string `json:"ip_netmask"`
				MACAddress string `json:"mac_address"`
				SWVer      string `json:"sw_ver"`
			}
			infoBody := w.get("/information.json")
			if err := json.Unmarshal([]byte(infoBody), &infoResp); err != nil {
				t.Fatalf("unmarshal /information.json (%q): %v", infoBody, err)
			}
			if infoResp.IPAddress != "192.168.10.247" || infoResp.IPGateway != "192.168.10.1" || infoResp.IPNetmask != "255.255.255.0" {
				t.Fatalf("unexpected /information.json network fields: %+v", infoResp)
			}
			if infoResp.MACAddress == "" || infoResp.SWVer == "" {
				t.Fatalf("unexpected /information.json identity fields: %+v", infoResp)
			}

			var portsResp []struct {
				PortNum int    `json:"portNum"`
				IsSFP   int    `json:"isSFP"`
				Enabled int    `json:"enabled"`
				Link    int    `json:"link"`
				TxG     string `json:"txG"`
				RxG     string `json:"rxG"`
			}
			statusBody := w.get("/status.json")
			if err := json.Unmarshal([]byte(statusBody), &portsResp); err != nil {
				t.Fatalf("unmarshal /status.json (%q): %v", statusBody, err)
			}
			if len(portsResp) != tc.wantPorts {
				t.Fatalf("/status.json returned %d ports, want %d: %s", len(portsResp), tc.wantPorts, statusBody)
			}
			foundUpMgmtPort := false
			for _, p := range portsResp {
				if p.PortNum == 1 && p.Link == 5 && p.TxG != "0x00" && p.RxG != "0x00" {
					foundUpMgmtPort = true
				}
			}
			if !foundUpMgmtPort {
				t.Fatalf("/status.json missing link-up port 1 with live MIB counters: %s", statusBody)
			}

			var vlanResp struct {
				Members string `json:"members"`
				Name    string `json:"name"`
			}
			vlanBody := w.get("/vlan.json?vid=1")
			if err := json.Unmarshal([]byte(vlanBody), &vlanResp); err != nil {
				t.Fatalf("unmarshal /vlan.json?vid=1 (%q): %v", vlanBody, err)
			}
			if vlanResp.Members != tc.wantVLAN1Hex {
				t.Fatalf("/vlan.json?vid=1 members = %q, want %q", vlanResp.Members, tc.wantVLAN1Hex)
			}

			// Verify remaining JSON endpoints and Web UI index page.
			for _, ep := range []string{"/counters.json?port=1", "/eee.json", "/mirror.json"} {
				body := w.get(ep)
				var raw any
				if err := json.Unmarshal([]byte(body), &raw); err != nil {
					t.Fatalf("GET %s returned invalid JSON (%q): %v", ep, body, err)
				}
			}
			if html := w.get("/"); !strings.Contains(html, "<html") {
				t.Fatalf("GET / did not return HTML:\n%s", html)
			}

			// Execute a live CLI command via POST /cmd and confirm the ASIC VLAN table reflects it.
			status, _, err := w.fetch(http.MethodPost, "/cmd", "vlan 100 1,2\n")
			if err != nil || status != http.StatusOK {
				t.Fatalf("POST /cmd failed: status=%d err=%v", status, err)
			}
			vlan100Body := w.get("/vlan.json?vid=100")
			if err := json.Unmarshal([]byte(vlan100Body), &vlanResp); err != nil {
				t.Fatalf("unmarshal /vlan.json?vid=100 (%q): %v", vlan100Body, err)
			}
			if vlanResp.Members == "0x0" || vlanResp.Members == "0x00" || vlanResp.Members == "" {
				t.Fatalf("POST /cmd did not create VLAN 100: %s", vlan100Body)
			}

			// Also verify requests through StartTCPProxy (the path used by rtl51 boot -http).
			pw := newProxyWebClient(t, bridge)
			pw.cookie = ""
			proxyInfo := pw.get("/information.json")
			if !strings.Contains(proxyInfo, `"ip_address":"192.168.10.247"`) {
				t.Fatalf("proxy GET /information.json unexpected body: %q", proxyInfo)
			}
		})
	}
}
