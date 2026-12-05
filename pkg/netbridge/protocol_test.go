package netbridge

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/brennoo/rtl51/internal/testfw"
	"github.com/brennoo/rtl51/pkg/firmware"
	"github.com/brennoo/rtl51/pkg/rtl837x"
)

const (
	adminCookie = "admin=f6fdffe48c908deb0f4c3bd36c032e72"
	regLoopLED  = 0x6554 // nonzero while the firmware shows a loop [PROBE]
)

// syncBuffer is a serial log safe to read while the CPU goroutine writes it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// bootFirmware boots path until its login prompt and returns the SoC and serial log.
func bootFirmware(t *testing.T, path string) (*rtl837x.SoC, *syncBuffer) {
	t.Helper()
	testfw.Require(t, path)
	raw, info, err := firmware.LoadReadOnly(path)
	if err != nil {
		t.Fatalf("LoadReadOnly: %v", err)
	}
	return bootImage(t, raw, info)
}

// bootPrompts mark a finished boot: the uboot login prompt, or Sirivision's OTP calibration.
var bootPrompts = []string{"Please input uboot password", "calibrate Pass!"}

// bootImage boots a loaded image until its login prompt.
func bootImage(t *testing.T, raw []byte, info firmware.ImageInfo) (*rtl837x.SoC, *syncBuffer) {
	t.Helper()
	log := &syncBuffer{}
	soc, err := rtl837x.NewSoC(raw, info, log)
	if err != nil {
		t.Fatalf("NewSoC: %v", err)
	}
	prompts := bootPrompts
	maxBatches, batchSize, settleBatches := 2500, 50_000, 50
	if info.Kind == firmware.ImageKindFullRTLPlayground {
		prompts = []string{"\n> "}
		maxBatches, batchSize, settleBatches = 1800, 250_000, 0 // its boot delays are timer ticks: about 7 s of DW8051 cycles
	}
	for range maxBatches {
		soc.StepBatch(batchSize)
		out := log.String()
		if slices.ContainsFunc(prompts, func(p string) bool { return strings.Contains(out, p) }) {
			for range settleBatches {
				soc.StepBatch(batchSize)
			}
			return soc, log
		}
	}
	t.Fatalf("%s did not boot:\n%s", info.Path, log.String())
	return nil, nil
}

// bootBridge boots path and attaches a bridge closed at test end.
func bootBridge(t *testing.T, path string) (*rtl837x.SoC, *syncBuffer, *Bridge) {
	t.Helper()
	soc, log := bootFirmware(t, path)
	bridge, err := NewBridge(soc)
	if err != nil {
		t.Fatalf("NewBridge: %v", err)
	}
	t.Cleanup(bridge.Close)
	return soc, log, bridge
}

// runCPUs steps socs on a background goroutine until the returned stop runs or the test ends.
func runCPUs(t *testing.T, socs ...*rtl837x.SoC) (stop func()) {
	var stopped atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stopped.Load() {
			for _, s := range socs {
				s.StepBatch(25_000)
			}
			time.Sleep(50 * time.Microsecond)
		}
	}()
	stop = sync.OnceFunc(func() {
		stopped.Store(true)
		<-done
	})
	t.Cleanup(stop)
	return stop
}

// webClient talks to the switch web UI as admin, by cookie (and basic auth, which Sirivision uses).
type webClient struct {
	t       *testing.T
	base    string
	c       *http.Client
	cookie  string
	referer bool // false through the proxy, which injects a default Referer
}

// newWebClient talks to the switch at ip through bridge and logs in.
func newWebClient(t *testing.T, bridge *Bridge, ip string) *webClient {
	t.Helper()
	w := dialWebClient(t, bridge, ip)
	w.login()
	return w
}

// dialWebClient talks to the switch at ip through bridge without logging in.
func dialWebClient(t *testing.T, bridge *Bridge, ip string) *webClient {
	w := newRawWebClient(t, "http://"+ip, &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return bridge.DialSwitchTCP(ctx, 80)
		},
		DisableKeepAlives: true,
	})
	w.referer = true
	return w
}

// newProxyWebClient starts a localhost TCP proxy into bridge and talks through it, not yet logged in.
// It sends no Referer, so the proxy's default Referer injection is exercised.
func newProxyWebClient(t *testing.T, bridge *Bridge) *webClient {
	t.Helper()
	ln, err := bridge.StartTCPProxy(t.Context(), "127.0.0.1:0", 80)
	if err != nil {
		t.Fatalf("StartTCPProxy: %v", err)
	}
	return newRawWebClient(t, "http://"+ln.Addr().String(), &http.Transport{DisableKeepAlives: true})
}

func newRawWebClient(t *testing.T, base string, tr http.RoundTripper) *webClient {
	return &webClient{t: t, base: base, cookie: adminCookie, c: &http.Client{Transport: tr, Timeout: 4 * httpClientTimeout}}
}

func (w *webClient) login() {
	w.t.Helper()
	w.post("/login.cgi", "username=admin&password=admin&language=EN&Response=f6fdffe48c908deb0f4c3bd36c032e72")
}

// fetch issues a request without failing the test, so it is safe from any goroutine.
func (w *webClient) fetch(method, path, form string) (int, string, error) {
	var body io.Reader
	if form != "" {
		body = strings.NewReader(form)
	}
	req, err := http.NewRequest(method, w.base+path, body)
	if err != nil {
		return 0, "", err
	}
	if form != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Cookie", w.cookie)
	if w.referer {
		req.Header.Set("Referer", w.base+"/")
	}
	req.SetBasicAuth("admin", "admin")
	resp, err := w.c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

func (w *webClient) do(method, path, form string) string {
	w.t.Helper()
	status, body, err := w.fetch(method, path, form)
	if err != nil || status != http.StatusOK {
		w.t.Fatalf("%s %s: status %d, %v\n%s", method, path, status, err, body)
	}
	return body
}

func (w *webClient) get(path string) string {
	w.t.Helper()
	return w.do(http.MethodGet, path, "")
}

func (w *webClient) post(path, form string) string {
	w.t.Helper()
	return w.do(http.MethodPost, path, form)
}

// waitFor polls fn until it returns true or the timeout passes.
func waitFor(t *testing.T, timeout time.Duration, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !fn() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

const swtg118 = "../../firmwares/SWTG118AS-v2.0.bin"

func frontChip(t *testing.T, soc *rtl837x.SoC, front int) uint8 {
	t.Helper()
	p, ok := soc.Board.ChipPort(front)
	if !ok {
		t.Fatalf("no front port %d", front)
	}
	return p
}

// postNoWait sends a form whose response may never come (the firmware stalls while applying STP).
func (w *webClient) postNoWait(path, form string) {
	w.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, w.base+path, strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Cookie", w.cookie)
	if w.referer {
		req.Header.Set("Referer", w.base+"/")
	}
	c := &http.Client{Transport: w.c.Transport, Timeout: 3 * time.Second}
	resp, err := c.Do(req)
	if err == nil {
		resp.Body.Close()
		return
	}
	if ne, ok := errors.AsType[net.Error](err); !ok || !ne.Timeout() {
		w.t.Fatalf("POST %s: %v", path, err)
	}
}

// igmpv2Report builds an untagged IGMPv2 membership report for group from src.
func igmpv2Report(src [6]byte, srcIP, group [4]byte) []byte {
	ip := []byte{0x45, 0, 0, 28, 0, 0, 0, 0, 1, 2, 0, 0}
	ip = append(append(ip, srcIP[:]...), group[:]...)
	binary.BigEndian.PutUint16(ip[10:], inetChecksum(ip))
	igmp := append([]byte{0x16, 0, 0, 0}, group[:]...)
	binary.BigEndian.PutUint16(igmp[2:], inetChecksum(igmp))
	f := append([]byte{0x01, 0x00, 0x5E, group[1] & 0x7F, group[2], group[3]}, src[:]...)
	f = append(append(append(f, 0x08, 0x00), ip...), igmp...)
	return append(f, make([]byte, 60-len(f))...)
}

func inetChecksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(b[i:]))
	}
	for sum > 0xFFFF {
		sum = sum&0xFFFF + sum>>16
	}
	return ^uint16(sum)
}

func TestFirmwareIGMPSnooping(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	soc, _, bridge := bootBridge(t, swtg118)
	runCPUs(t, soc)
	w := newWebClient(t, bridge, soc.Info.IP.String())
	w.post("/igmp.cgi?page=enable_igmp", "enable_igmp=on")
	p2 := frontChip(t, soc, 2)
	if got := soc.Reg(rtl837x.RegIGMPPortCtrl+4*uint16(p2)) & 0x3F; got != 0x2A {
		t.Fatalf("IGMP_PORT_CTRL on port 2 = 0x%02X, want 0x2A (trap)", got)
	}
	soc.Attach(p2)
	t.Cleanup(func() { soc.Detach(p2) })
	report := igmpv2Report([6]byte{0x02, 0, 0, 0, 0, 0x0A}, [4]byte{10, 10, 1, 50}, [4]byte{239, 1, 2, 3})
	var sent time.Time
	waitFor(t, 30*time.Second, "239.1.2.3 in the IGMP table", func() bool {
		if time.Since(sent) > 5*time.Second { // resend in case the CPU was busy with the first
			soc.IngressFrame(p2, report)
			sent = time.Now()
		}
		return strings.Contains(w.get("/igmp.cgi?page=dump"), "239.1.2.3")
	})
}

func TestFirmwareRSTPBlocksSelfLoop(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	soc, _, bridge := bootBridge(t, swtg118)
	runCPUs(t, soc)
	w := newWebClient(t, bridge, soc.Info.IP.String())
	w.postNoWait("/loop.cgi", "func_type=3&interval_time=2&recover_time=10&cmd=loop")
	p1, p2, p3 := frontChip(t, soc, 1), frontChip(t, soc, 2), frontChip(t, soc, 3)
	stp := func(p uint8) uint32 { return soc.Reg(rtl837x.RegMSTPState) >> (2 * p) & 3 }
	waitFor(t, 30*time.Second, "STP to settle on management port", func() bool {
		return (soc.Reg(rtl837x.RegRMACtrl00)>>4)&3 == 1 && stp(p1) == 3
	})
	if stp(p2) == 3 || stp(p3) == 3 {
		t.Fatalf("unattached ports entered STP forwarding: p2=%d p3=%d", stp(p2), stp(p3))
	}

	t.Cleanup(ConnectPorts(t.Context(), soc, p2, soc, p3))
	waitFor(t, 30*time.Second, "one looped port forwarding and the other blocked", func() bool {
		return (stp(p2) == 3) != (stp(p3) == 3)
	})
	waitFor(t, 30*time.Second, "stp_port to show a non-forwarding port", func() bool {
		_, page, _ := w.fetch(http.MethodGet, "/loop.cgi?page=stp_port", "") // may time out while the loop storms
		return strings.Contains(page, "Discarding") || strings.Contains(page, "Blocking")
	})
}

func TestFirmwareRLDPDetectsSelfLoop(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	soc, _, bridge := bootBridge(t, swtg118)
	runCPUs(t, soc)
	w := newWebClient(t, bridge, soc.Info.IP.String())
	w.post("/loop.cgi", "func_type=1&interval_time=2&recover_time=10&cmd=loop")
	if got := soc.Reg(rtl837x.RegRLDPCtrl); got&1 == 0 {
		t.Fatalf("RLDP_CTRL = 0x%X, RLDP not enabled", got)
	}

	p2, p3 := frontChip(t, soc, 2), frontChip(t, soc, 3)
	looped := uint32(1)<<p2 | uint32(1)<<p3
	unplug := ConnectPorts(t.Context(), soc, p2, soc, p3)
	t.Cleanup(unplug)
	waitFor(t, 30*time.Second, "LOOPED_STATE and the loop LED", func() bool {
		return soc.Reg(rtl837x.RegRLDPLoopedState) == looped && soc.Reg(regLoopLED) != 0
	})
	unplug()
	waitFor(t, 30*time.Second, "LOOPED_STATE and the loop LED to clear", func() bool {
		return soc.Reg(rtl837x.RegRLDPLoopedState) == 0 && soc.Reg(regLoopLED) == 0
	})
}

// configureTrunk boots an image, puts an LACP trunk on front ports 1-2 through the web UI and detaches the bridge.
func configureTrunk(t *testing.T, raw []byte, info firmware.ImageInfo) (*rtl837x.SoC, *syncBuffer) {
	t.Helper()
	soc, log := bootImage(t, raw, info)
	bridge, err := NewBridgeOnPort(soc, frontChip(t, soc, 3))
	if err != nil {
		t.Fatal(err)
	}
	stop := runCPUs(t, soc)
	w := newWebClient(t, bridge, soc.Info.IP.String())
	w.post("/trunk.cgi?page=group", "id=1&trunk_type=1&ports=0&ports=1&cmd=trunk")
	page := w.get("/trunk.cgi?page=group")
	if !strings.Contains(page, "<td>1-2</td>") {
		t.Fatalf("trunk group on ports 1-2 not created:\n%s", page)
	}
	bridge.Close()
	// Take the trunk ports down so cabling them is a link-up event that starts LACP.
	soc.Detach(frontChip(t, soc, 1))
	soc.Detach(frontChip(t, soc, 2))
	time.Sleep(time.Second)
	stop()
	return soc, log
}

func TestFirmwareLACPAggregates(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	testfw.Require(t, swtg118)
	rawA, infoA, err := firmware.LoadReadOnly(swtg118)
	if err != nil {
		t.Fatal(err)
	}
	// Switch B is the same image with its own MAC and IP, so LACP sees two systems.
	rawB := bytes.Clone(rawA)
	rawB[firmware.ConfigMACOffset+5] = 0xFE
	rawB[firmware.ConfigUserIPOffset+3]++
	infoB, err := firmware.Inspect(rawB, swtg118)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := configureTrunk(t, rawA, infoA)
	b, _ := configureTrunk(t, rawB, infoB)
	mask := func(soc *rtl837x.SoC) uint32 {
		return 1<<frontChip(t, soc, 1) | 1<<frontChip(t, soc, 2)
	}
	members := func(soc *rtl837x.SoC) (m uint32) {
		for g := range uint16(4) {
			m |= soc.Reg(rtl837x.RegTrkMbrCtrl + 4*g)
		}
		return m
	}
	runCPUs(t, a, b)
	for f := range 2 {
		t.Cleanup(ConnectPorts(t.Context(), a, frontChip(t, a, f+1), b, frontChip(t, b, f+1)))
	}
	waitFor(t, 60*time.Second, "both trunks to aggregate", func() bool {
		return members(a) == mask(a) && members(b) == mask(b)
	})

	bridge, err := NewBridgeOnPort(a, frontChip(t, a, 3))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bridge.Close)
	w := newWebClient(t, bridge, a.Info.IP.String())
	page := w.get("/trunk.cgi?page=group")
	if !regexp.MustCompile(`<td>1-2</td>\s*<td>1-2</td>`).MatchString(page) {
		t.Fatalf("trunk.cgi doesn't list ports 1-2 as aggregated:\n%s", page)
	}
	for _, soc := range []*rtl837x.SoC{a, b} {
		if r := soc.NIC.TXResyncs(); r != 0 {
			t.Errorf("NIC TX resyncs = %d, want 0", r)
		}
	}
}

func portCGIRow(html, portName string) string {
	re := regexp.MustCompile(`(?s)<tr>\s*<td>` + regexp.QuoteMeta(portName) + `</td>.*?</tr>`)
	m := re.FindString(html)
	if m == "" {
		return ""
	}
	cells := regexp.MustCompile(`<td>(.*?)</td>`).FindAllStringSubmatch(m, -1)
	cols := make([]string, len(cells))
	for i, c := range cells {
		cols[i] = c[1]
	}
	return strings.Join(cols, "|")
}

func TestFirmwarePortCGIReflection(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	soc, _, bridge := bootBridge(t, swtg118)
	p2 := frontChip(t, soc, 2)
	p4 := frontChip(t, soc, 4)
	p9 := frontChip(t, soc, 9)
	att2 := soc.Attach(p2)
	t.Cleanup(func() { soc.Detach(p2) })
	att4 := soc.Attach(p4)
	t.Cleanup(func() { soc.Detach(p4) })
	soc.Attach(p9)
	t.Cleanup(func() { soc.Detach(p9) })
	runCPUs(t, soc)

	w := newWebClient(t, bridge, soc.Info.IP.String())

	// Initial state: attached ports up (2.5G copper / 10G SFP+), unattached Port 3 link-down.
	page := w.get("/port.cgi")
	for portName, want := range map[string]string{
		"Port 1": "Port 1|Enable|Auto|2500Full|Off|Off",
		"Port 2": "Port 2|Enable|Auto|2500Full|Off|Off",
		"Port 3": "Port 3|Enable|Auto|Link Down|Off|Off",
		"Port 9": "Port 9|Enable|Auto|10GFull|Off|Off",
	} {
		if got := portCGIRow(page, portName); got != want {
			t.Fatalf("initial %s = %q, want %q", portName, got, want)
		}
	}

	postAndWait := func(portName, form, want string) {
		t.Helper()
		w.post("/port.cgi", form)
		waitFor(t, 10*time.Second, portName+" -> "+want, func() bool {
			return portCGIRow(w.get("/port.cgi"), portName) == want
		})
	}

	// Copper admin disable drops link and blocks both ingress and egress forwarding.
	postAndWait("Port 2", "portid=1&state=0&speed_duplex=0&flow=0&submit=+++Apply+++&cmd=port",
		"Port 2|Disable|Auto|Link Down|Off|Off")

	// Drain any prior frames from att2 and att4 before verifying forwarding is gated.
	for len(att2.RX) > 0 {
		<-att2.RX
	}
	for len(att4.RX) > 0 {
		<-att4.RX
	}
	src2 := [6]byte{0x02, 0x11, 0x22, 0x33, 0x44, 0x02}
	src4 := [6]byte{0x02, 0x11, 0x22, 0x33, 0x44, 0x04}
	bcast := [6]byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}
	soc.IngressFrame(p2, buildFrame(bcast, src2, 0x88B5, 46))
	soc.IngressFrame(p4, buildFrame(bcast, src4, 0x88B5, 46))
	time.Sleep(100 * time.Millisecond)
	select {
	case f := <-att4.RX:
		if bytes.Equal(f[6:12], src2[:]) {
			t.Fatalf("frame from admin-disabled Port 2 forwarded to Port 4")
		}
	default:
	}
	select {
	case f := <-att2.RX:
		if bytes.Equal(f[6:12], src4[:]) {
			t.Fatalf("frame from Port 4 egressed admin-disabled Port 2")
		}
	default:
	}

	// Copper forced speed/duplex and AN speed/flow-control reflection.
	postAndWait("Port 2", "portid=1&state=1&speed_duplex=3&flow=0&submit=+++Apply+++&cmd=port",
		"Port 2|Enable|100 Half|100Half|Off|Off")
	postAndWait("Port 2", "portid=1&state=1&speed_duplex=4&flow=0&submit=+++Apply+++&cmd=port",
		"Port 2|Enable|100 Full|100Full|Off|Off")
	postAndWait("Port 2", "portid=1&state=1&speed_duplex=5&flow=1&submit=+++Apply+++&cmd=port",
		"Port 2|Enable|1000Full|1000Full|On|On")
	postAndWait("Port 2", "portid=1&state=1&speed_duplex=0&flow=1&submit=+++Apply+++&cmd=port",
		"Port 2|Enable|Auto|2500Full|On|On")

	// Simulated link partner speed caps Auto negotiation.
	soc.SetPortSpeed(p2, rtl837x.Speed1000M)
	if got := portCGIRow(w.get("/port.cgi"), "Port 2"); got != "Port 2|Enable|Auto|1000Full|On|On" {
		t.Fatalf("Port 2 with Speed1000M = %q, want 1000Full|On|On", got)
	}

	// Re-enabled Port 2 forwards traffic again.
	soc.IngressFrame(p2, buildFrame(bcast, src2, 0x88B5, 46))
	waitFor(t, 5*time.Second, "re-enabled Port 2 frame to reach Port 4", func() bool {
		for {
			select {
			case f := <-att4.RX:
				if bytes.Equal(f[6:12], src2[:]) {
					return true
				}
			default:
				return false
			}
		}
	})

	// SFP+ port admin disable, forced speeds, and flow control.
	postAndWait("Port 9", "portid=8&state=0&speed_duplex=0&flow=0&submit=+++Apply+++&cmd=port",
		"Port 9|Disable|Auto|Link Down|Off|Off")
	postAndWait("Port 9", "portid=8&state=1&speed_duplex=6&flow=1&submit=+++Apply+++&cmd=port",
		"Port 9|Enable|2.5G Full|2500Full|On|On")
	postAndWait("Port 9", "portid=8&state=1&speed_duplex=8&flow=0&submit=+++Apply+++&cmd=port",
		"Port 9|Enable|10G Full|10GFull|Off|Off")
}
