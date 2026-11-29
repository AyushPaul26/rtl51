package netbridge

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/brennoo/rtl51/pkg/firmware"
	"github.com/brennoo/rtl51/pkg/rtl837x"
)

// httpClientTimeout is raised in netbridge_race_test.go, since -race slows the emulated CPU enough to need it.
var httpClientTimeout = 3 * time.Second

func TestWebUILoginAndFactoryCGI(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	dumps := []string{
		"../../firmwares/SWTG115AS-v2.0.bin",
		"../../firmwares/SWTG118AS-v2.0.bin",
		"../../firmwares/SWTG018AS-A-v2.0.1.bin",
		"../../firmwares/HRRF_V200.2.5_ZX310S-4T2XH_0422.bin",
	}
	for _, dumpPath := range dumps {
		t.Run(filepath.Base(dumpPath), func(t *testing.T) {
			testWebUIOnDump(t, dumpPath)
		})
	}
}

func testWebUIOnDump(t *testing.T, dumpPath string) {
	raw, info, err := firmware.LoadReadOnly(dumpPath)
	if err != nil {
		t.Fatalf("LoadReadOnly failed: %v", err)
	}

	var serialLog bytes.Buffer
	soc, err := rtl837x.NewSoC(raw, info, &serialLog)
	if err != nil {
		t.Fatalf("NewSoC failed: %v", err)
	}

	bridge, err := NewBridge(soc)
	if err != nil {
		t.Fatalf("NewBridge failed: %v", err)
	}
	defer bridge.Close()

	// 1. Boot the switch until the Login Menu appears.
	var booted bool
	for range 1500 {
		soc.StepBatch(100_000)
		if strings.Contains(serialLog.String(), "Please input uboot password") {
			booted = true
			break
		}
	}
	if !booted {
		t.Fatalf("switch did not finish booting:\n%s", serialLog.String())
	}

	// 2. Run the CPU in a background goroutine while we issue live HTTP requests via gVisor!
	var stopCPU atomic.Bool
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		for !stopCPU.Load() {
			soc.StepBatch(20_000)
			time.Sleep(100 * time.Microsecond)
		}
	}()
	defer func() {
		stopCPU.Store(true)
		<-doneCh
	}()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	ln, err := bridge.StartTCPProxy(ctx, "127.0.0.1:0", 80)
	if err != nil {
		t.Fatalf("StartTCPProxy failed: %v", err)
	}
	baseURL := "http://" + ln.Addr().String()

	client := &http.Client{
		Timeout: 10 * time.Second,
	}

	// 3. Fetch GET /login.cgi through the localhost TCP proxy (simulating a browser on localhost:8081)!
	resp, err := client.Get(baseURL + "/login.cgi")
	if err != nil {
		t.Fatalf("GET /login.cgi failed: %v\nSerial log:\n%s", err, serialLog.String())
	}
	bodyBytes, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("reading /login.cgi body failed: %v", err)
	}
	body := string(bodyBytes)
	if resp.StatusCode != http.StatusOK || !strings.Contains(strings.ToLower(body), "login") {
		t.Fatalf("unexpected /login.cgi response: status=%d, body=%q", resp.StatusCode, body)
	}

	// 4. Submit POST /login.cgi with exact browser field order and multiple localhost cookies:
	loginForm := "username=admin&password=admin&language=EN&Response=f6fdffe48c908deb0f4c3bd36c032e72"
	postReq, err := http.NewRequest(http.MethodPost, baseURL+"/login.cgi", strings.NewReader(loginForm))
	if err != nil {
		t.Fatalf("NewRequest(POST /login.cgi) failed: %v", err)
	}
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.Header.Set("Cookie", "other_localhost_session=xyz987; admin=f6fdffe48c908deb0f4c3bd36c032e72")
	postResp, err := client.Do(postReq)
	if err != nil {
		t.Fatalf("POST /login.cgi failed: %v", err)
	}
	postBody, _ := io.ReadAll(postResp.Body)
	_ = postResp.Body.Close()
	t.Logf("POST /login.cgi -> status=%d, len=%d bytes", postResp.StatusCode, len(postBody))

	// 5. Fetch the frameset and concurrent frame CGI endpoints with other localhost cookies present:
	endpoints := []string{"/", "/menu.cgi", "/info.cgi", "/menu_ft.cgi", "/vlan.cgi?page=static"}
	if info.OTPAlgo == firmware.OTPAlgoV2_1 {
		endpoints = append(endpoints, "/panel.cgi", "/dhcp_snooping.cgi?page=dump")
	}
	var frameWG sync.WaitGroup
	for _, endpoint := range endpoints {
		frameWG.Go(func() {
			req, err := http.NewRequest(http.MethodGet, baseURL+endpoint, nil)
			if err != nil {
				t.Errorf("NewRequest(%s) failed: %v", endpoint, err)
				return
			}
			req.Header.Set("Cookie", "other_localhost_session=xyz987; admin=f6fdffe48c908deb0f4c3bd36c032e72")
			r, err := client.Do(req)
			if err != nil {
				t.Errorf("GET %s failed: %v", endpoint, err)
				return
			}
			b, err := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if err != nil {
				t.Errorf("reading %s body failed: %v", endpoint, err)
				return
			}
			t.Logf("GET %s -> status=%d, len=%d bytes", endpoint, r.StatusCode, len(b))
			if r.StatusCode != http.StatusOK || len(b) < 200 || strings.Contains(string(b), "window.top.location.replace(\"/login.cgi\")") {
				t.Errorf("unexpected %s response: status=%d, body=%q", endpoint, r.StatusCode, string(b))
			}
		})
	}
	frameWG.Wait()

	if strings.Contains(serialLog.String(), "Error in getting pvid") {
		t.Fatalf("switch logged PVID error during HTTP traffic:\n%s", serialLog.String())
	}
}

func TestSirivisionWebUI(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	raw, info, err := firmware.LoadReadOnly("../../firmwares/S25G2109F-240710EN-U.bin")
	if err != nil {
		t.Skipf("S25G2109F-240710EN-U.bin not present: %v", err)
	}
	var serialLog bytes.Buffer
	soc, err := rtl837x.NewSoC(raw, info, &serialLog)
	if err != nil {
		t.Fatalf("NewSoC failed: %v", err)
	}
	bridge, err := NewBridge(soc)
	if err != nil {
		t.Fatalf("NewBridge failed: %v", err)
	}
	defer bridge.Close()

	var booted bool
	for range 2500 {
		soc.StepBatch(50_000)
		if strings.Contains(serialLog.String(), "calibrate Pass!") {
			for range 50 {
				soc.StepBatch(50_000)
			}
			booted = true
			break
		}
	}
	if !booted {
		t.Fatalf("Sirivision did not finish booting:\n%s", serialLog.String())
	}

	var stopCPU atomic.Bool
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		for !stopCPU.Load() {
			soc.StepBatch(20_000)
			time.Sleep(100 * time.Microsecond)
		}
	}()
	defer func() {
		stopCPU.Store(true)
		<-doneCh
	}()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	ln, err := bridge.StartTCPProxy(ctx, "127.0.0.1:0", 80)
	if err != nil {
		t.Fatalf("StartTCPProxy failed: %v", err)
	}
	baseURL := "http://" + ln.Addr().String()
	client := &http.Client{Timeout: 10 * time.Second}

	for _, endpoint := range []string{"/", "/info.cgi", "/port.cgi", "/vlan.cgi?page=static", "/eee.cgi", "/mac_constraint.cgi", "/trunk.cgi?page=lacp", "/dhcp.cgi"} {
		req, err := http.NewRequest(http.MethodGet, baseURL+endpoint, nil)
		if err != nil {
			t.Fatalf("NewRequest(%s) failed: %v", endpoint, err)
		}
		req.SetBasicAuth("admin", "admin")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET %s failed: %v", endpoint, err)
		}
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("reading %s body failed: %v", endpoint, err)
		}
		t.Logf("GET %s -> status=%d, len=%d bytes", endpoint, resp.StatusCode, len(b))
		if resp.StatusCode != http.StatusOK || len(b) < 200 {
			t.Fatalf("unexpected %s response: status=%d, body=%q", endpoint, resp.StatusCode, string(b))
		}
	}
}

func TestHasivoPoEWebUI(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	raw, info, err := firmware.LoadReadOnly("../../firmwares/S600WP-4GT-2SX-SEV1.9.bin")
	if err != nil {
		t.Skipf("Hasivo firmware not present: %v", err)
	}
	var serialLog bytes.Buffer
	soc, err := rtl837x.NewSoC(raw, info, &serialLog)
	if err != nil {
		t.Fatalf("NewSoC failed: %v", err)
	}
	bridge, err := NewBridge(soc)
	if err != nil {
		t.Fatalf("NewBridge failed: %v", err)
	}
	defer bridge.Close()

	var booted bool
	for range 2500 {
		soc.StepBatch(50_000)
		if strings.Contains(serialLog.String(), "Please input uboot password") {
			for range 20 {
				soc.StepBatch(50_000)
			}
			booted = true
			break
		}
	}
	if !booted {
		t.Fatalf("Hasivo did not finish booting:\n%s", serialLog.String())
	}

	var stopCPU atomic.Bool
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		for !stopCPU.Load() {
			soc.StepBatch(20_000)
			time.Sleep(100 * time.Microsecond)
		}
	}()
	defer func() {
		stopCPU.Store(true)
		<-doneCh
	}()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	ln, err := bridge.StartTCPProxy(ctx, "127.0.0.1:0", 80)
	if err != nil {
		t.Fatalf("StartTCPProxy failed: %v", err)
	}
	baseURL := "http://" + ln.Addr().String()
	client := &http.Client{Timeout: 10 * time.Second}

	const adminCookie = "admin=f6fdffe48c908deb0f4c3bd36c032e72"
	loginReq, err := http.NewRequest(
		http.MethodPost,
		baseURL+"/login.cgi",
		strings.NewReader("username=admin&password=admin&language=EN&Response=f6fdffe48c908deb0f4c3bd36c032e72"),
	)
	if err != nil {
		t.Fatal(err)
	}
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginReq.Header.Set("Cookie", adminCookie)
	resp, err := client.Do(loginReq)
	if err != nil {
		t.Fatalf("POST /login.cgi failed: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	for _, tc := range []struct {
		endpoint string
		want     string
	}{
		{"/pse_system.cgi", "pse_sys_pwr"},
		{"/pse_port.cgi", "53.20"},
	} {
		req, err := http.NewRequest(http.MethodGet, baseURL+tc.endpoint, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Cookie", adminCookie)
		r, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET %s failed: %v", tc.endpoint, err)
		}
		b, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("GET %s -> status=%d, len=%d bytes:\n%s", tc.endpoint, r.StatusCode, len(b), string(b))
		if r.StatusCode != http.StatusOK || !strings.Contains(string(b), tc.want) {
			t.Fatalf("unexpected %s response (want %q):\n%s", tc.endpoint, tc.want, string(b))
		}
	}
}

func TestMacFwdTblInMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	for _, fw := range []string{
		"../../firmwares/SWTG118AS-v2.0.bin",
		"../../firmwares/SWTG115AS-v2.0.bin",
		"../../firmwares/SWTG018AS-A-v2.0.1.bin",
		"../../firmwares/HRRF_V200.2.5_ZX310S-4T2XH_0422.bin",
		"../../firmwares/S600WP-4GT-2SX-SEV1.9.bin",
		"../../firmwares/S25G2109F-240710EN-U.bin",
	} {
		t.Run(filepath.Base(fw), func(t *testing.T) {
			raw, info, err := firmware.LoadReadOnly(fw)
			if err != nil {
				t.Fatal(err)
			}
			var serialLog bytes.Buffer
			soc, err := rtl837x.NewSoC(raw, info, &serialLog)
			if err != nil {
				t.Fatal(err)
			}
			bridge, err := NewBridge(soc)
			if err != nil {
				t.Fatal(err)
			}
			defer bridge.Close()

			for range 2500 {
				soc.StepBatch(50_000)
				out := serialLog.String()
				if strings.Contains(out, "Please input uboot password") || strings.Contains(out, "calibrate Pass!") {
					for range 50 {
						soc.StepBatch(50_000)
					}
					break
				}
			}

			var stopCPU atomic.Bool
			doneCh := make(chan struct{})
			go func() {
				defer close(doneCh)
				for !stopCPU.Load() {
					soc.StepBatch(25_000)
					time.Sleep(50 * time.Microsecond)
				}
			}()
			defer func() {
				stopCPU.Store(true)
				<-doneCh
			}()

			client := &http.Client{
				Transport: &http.Transport{
					DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
						return bridge.DialSwitchTCP(ctx, 80)
					},
					DisableKeepAlives: true,
				},
				Timeout: httpClientTimeout,
			}

			const adminCookie = "admin=f6fdffe48c908deb0f4c3bd36c032e72"
			loginReq, _ := http.NewRequest(
				http.MethodPost,
				"http://192.168.2.1/login.cgi",
				strings.NewReader("username=admin&password=admin&language=EN&Response=f6fdffe48c908deb0f4c3bd36c032e72"),
			)
			loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			loginReq.Header.Set("Cookie", adminCookie)
			loginReq.SetBasicAuth("admin", "admin")
			if r, err := client.Do(loginReq); err == nil {
				_, _ = io.ReadAll(r.Body)
				_ = r.Body.Close()
			}

			for _, ep := range []string{"/info.cgi", "/mac.cgi?page=fwd_tbl", "/info.cgi"} {
				req, _ := http.NewRequest(http.MethodGet, "http://192.168.2.1"+ep, nil)
				req.Header.Set("Referer", "http://192.168.2.1/")
				req.Header.Set("Cookie", adminCookie)
				req.SetBasicAuth("admin", "admin")
				start := time.Now()
				resp, err := client.Do(req)
				if err != nil {
					t.Fatalf("GET %s failed: %v", ep, err)
				}
				body, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err != nil {
					t.Fatalf("reading %s body failed: %v", ep, err)
				}
				t.Logf("GET %s -> status=%d, len=%d in %v", ep, resp.StatusCode, len(body), time.Since(start))
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("GET %s status=%d:\n%s", ep, resp.StatusCode, string(body))
				}
				if !strings.Contains(strings.ToLower(string(body)), "</html>") {
					t.Fatalf("GET %s truncated response (missing </html>):\n%s", ep, string(body))
				}
				if ep == "/mac.cgi?page=fwd_tbl" {
					if !strings.Contains(strings.ToUpper(string(body)), "02:00:5E:10:00:FE") && !strings.Contains(strings.ToUpper(string(body)), "02-00-5E-10-00-FE") {
						t.Fatalf("GET %s missing gVisor's learned MAC entry:\n%s", ep, string(body))
					}
					if strings.Contains(string(body), "<td></td>") || strings.Contains(string(body), "<td ></td>") {
						t.Fatalf("GET %s has empty table cell (unmapped port):\n%s", ep, string(body))
					}
				}
			}
		})
	}
}

func TestIPCGIChangeAndDHCP(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	raw, info, err := firmware.LoadReadOnly("../../firmwares/SWTG118AS-v2.0.bin")
	if err != nil {
		t.Fatalf("LoadReadOnly failed: %v", err)
	}

	var serialLog bytes.Buffer
	soc, err := rtl837x.NewSoC(raw, info, &serialLog)
	if err != nil {
		t.Fatalf("NewSoC failed: %v", err)
	}

	bridge, err := NewBridge(soc)
	if err != nil {
		t.Fatalf("NewBridge failed: %v", err)
	}
	defer bridge.Close()

	var booted bool
	for range 1500 {
		soc.StepBatch(100_000)
		if strings.Contains(serialLog.String(), "Please input uboot password") {
			booted = true
			break
		}
	}
	if !booted {
		t.Fatalf("switch did not finish booting:\n%s", serialLog.String())
	}

	var stopCPU atomic.Bool
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		for !stopCPU.Load() {
			soc.StepBatch(25_000)
			time.Sleep(50 * time.Microsecond)
		}
	}()
	defer func() {
		stopCPU.Store(true)
		<-doneCh
	}()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(dialCtx context.Context, network, addr string) (net.Conn, error) {
				c1, c2 := net.Pipe()
				go bridge.handleProxyConn(ctx, c2, 80)
				return c1, nil
			},
			DisableKeepAlives: true,
		},
		Timeout: 10 * time.Second,
	}
	baseURL := "http://127.0.0.1:8080"
	const adminCookie = "admin=f6fdffe48c908deb0f4c3bd36c032e72"

	// 1. Login
	loginForm := "username=admin&password=admin&language=EN&Response=f6fdffe48c908deb0f4c3bd36c032e72"
	loginReq, err := http.NewRequest(http.MethodPost, baseURL+"/login.cgi", strings.NewReader(loginForm))
	if err != nil {
		t.Fatal(err)
	}
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginReq.Header.Set("Cookie", adminCookie)
	resp, err := client.Do(loginReq)
	if err != nil {
		t.Fatalf("POST /login.cgi failed: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	// 2. Change static IP to 192.168.1.100 (different /24 subnet, with gateway 192.168.1.1)
	ipForm := "dhcp_state=0&ip=192.168.1.100&netmask=255.255.255.0&gateway=192.168.1.1&cmd=ip"
	ipReq, err := http.NewRequest(http.MethodPost, baseURL+"/ip.cgi", strings.NewReader(ipForm))
	if err != nil {
		t.Fatal(err)
	}
	ipReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ipReq.Header.Set("Cookie", adminCookie)
	ipResp, err := client.Do(ipReq)
	if err != nil {
		t.Fatalf("POST /ip.cgi (static IP) failed: %v", err)
	}
	_, _ = io.ReadAll(ipResp.Body)
	_ = ipResp.Body.Close()
	if ipResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /ip.cgi status = %d, want 200", ipResp.StatusCode)
	}

	if gotIP := bridge.SwitchIP().String(); gotIP != "192.168.1.100" {
		t.Fatalf("SwitchIP() after static IP change = %q, want %q", gotIP, "192.168.1.100")
	}

	// Verify GET /info.cgi succeeds on the new 192.168.1.100 address
	infoReq, err := http.NewRequest(http.MethodGet, baseURL+"/info.cgi", nil)
	if err != nil {
		t.Fatal(err)
	}
	infoReq.Header.Set("Cookie", adminCookie)
	infoResp, err := client.Do(infoReq)
	if err != nil {
		t.Fatalf("GET /info.cgi after static IP change failed: %v", err)
	}
	infoBody, _ := io.ReadAll(infoResp.Body)
	_ = infoResp.Body.Close()
	if infoResp.StatusCode != http.StatusOK || !strings.Contains(string(infoBody), "192.168.1.100") {
		t.Fatalf("unexpected /info.cgi body after static IP change:\n%s", string(infoBody))
	}

	// 3. Enable DHCP (dhcp_state=1) via POST /ip.cgi and verify the built-in DHCP server assigns a lease
	dhcpForm := "dhcp_state=1&cmd=ip"
	dhcpReq, err := http.NewRequest(http.MethodPost, baseURL+"/ip.cgi", strings.NewReader(dhcpForm))
	if err != nil {
		t.Fatal(err)
	}
	dhcpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	dhcpReq.Header.Set("Cookie", adminCookie)
	dhcpResp, err := client.Do(dhcpReq)
	if err != nil {
		t.Fatalf("POST /ip.cgi (DHCP) failed: %v", err)
	}
	_, _ = io.ReadAll(dhcpResp.Body)
	_ = dhcpResp.Body.Close()
	if dhcpResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /ip.cgi (DHCP) status = %d, want 200", dhcpResp.StatusCode)
	}

	// Subsequent GET /info.cgi waits for DHCP lease completion and reaches the switch
	infoReq2, err := http.NewRequest(http.MethodGet, baseURL+"/info.cgi", nil)
	if err != nil {
		t.Fatal(err)
	}
	infoReq2.Header.Set("Cookie", adminCookie)
	infoResp2, err := client.Do(infoReq2)
	if err != nil {
		t.Fatalf("GET /info.cgi after DHCP enable failed: %v", err)
	}
	infoBody2, _ := io.ReadAll(infoResp2.Body)
	_ = infoResp2.Body.Close()
	if infoResp2.StatusCode != http.StatusOK || !strings.Contains(string(infoBody2), "192.168.1.100") {
		t.Fatalf("unexpected /info.cgi body after DHCP enable:\n%s", string(infoBody2))
	}
}
