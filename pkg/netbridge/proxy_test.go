package netbridge

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/brennoo/rtl51/pkg/rtl837x"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/link/ethernet"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
)

// countingReader wraps an io.Reader and counts total bytes read.
type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// repeatByteReader streams an unbounded number of a single byte.
type repeatByteReader byte

func (b repeatByteReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}

// errReader always returns an error without reading.
type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestReadAndNormalizeHTTPRequestSizeLimit(t *testing.T) {
	swIP := netip.MustParseAddr("10.10.1.34")

	t.Run("exact_headers_at_limit", func(t *testing.T) {
		prefix := "GET /info.cgi HTTP/1.1\r\nHost: 127.0.0.1\r\nX-Pad: "
		suffix := "\r\n\r\n"
		padLen := maxHTTPRequestBytes - len(prefix) - len(suffix)
		raw := prefix + strings.Repeat("a", padLen) + suffix
		if len(raw) != maxHTTPRequestBytes {
			t.Fatalf("len(raw) = %d, want %d", len(raw), maxHTTPRequestBytes)
		}

		got, err := readAndNormalizeHTTPRequest(strings.NewReader(raw), swIP)
		if err != nil {
			t.Fatalf("unexpected error at exact limit: %v", err)
		}
		if !bytes.Contains(got, []byte("Referer: http://10.10.1.34/\r\n")) {
			t.Fatalf("missing dynamic default Referer in normalized request:\n%s", got)
		}
	})

	t.Run("exact_headers_and_body_at_limit", func(t *testing.T) {
		hdrPrefix := "POST /port.cgi HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Length: "
		// Solve for body length so len(hdr) + bodyLen == maxHTTPRequestBytes.
		bodyLen := maxHTTPRequestBytes - len(hdrPrefix) - len("65536\r\n\r\n")
		hdr := fmt.Sprintf("%s%d\r\n\r\n", hdrPrefix, bodyLen)
		bodyLen = maxHTTPRequestBytes - len(hdr)
		hdr = fmt.Sprintf("%s%d\r\n\r\n", hdrPrefix, bodyLen)
		body := strings.Repeat("b", bodyLen)
		raw := hdr + body
		if len(raw) != maxHTTPRequestBytes {
			t.Fatalf("len(raw) = %d, want %d", len(raw), maxHTTPRequestBytes)
		}

		got, err := readAndNormalizeHTTPRequest(strings.NewReader(raw), swIP)
		if err != nil {
			t.Fatalf("unexpected error at exact header+body limit: %v", err)
		}
		_, gotBody, ok := bytes.Cut(got, []byte("\r\n\r\n"))
		if !ok || string(gotBody) != body {
			t.Fatalf("body mismatch: ok=%v len=%d want=%d", ok, len(gotBody), len(body))
		}
	})

	t.Run("headers_exceed_limit", func(t *testing.T) {
		cr := &countingReader{
			r: io.MultiReader(
				strings.NewReader("GET /info.cgi HTTP/1.1\r\nX-Big: "),
				repeatByteReader('x'),
			),
		}
		_, err := readAndNormalizeHTTPRequest(cr, swIP)
		if !errors.Is(err, errRequestTooLarge) {
			t.Fatalf("err = %v, want %v", err, errRequestTooLarge)
		}
		if cr.n > maxHTTPRequestBytes+1 {
			t.Fatalf("read %d bytes, expected bounded read <= %d", cr.n, maxHTTPRequestBytes+1)
		}
	})

	t.Run("content_length_exceeds_limit_immediately", func(t *testing.T) {
		hdr := fmt.Sprintf("POST /upload.cgi HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Length: %d\r\n\r\n", maxHTTPRequestBytes)
		// Body reader would fail with unexpected error if readAndNormalizeHTTPRequest tried to read it.
		r := io.MultiReader(strings.NewReader(hdr), errReader{err: errors.New("should not read body")})
		_, err := readAndNormalizeHTTPRequest(r, swIP)
		if !errors.Is(err, errRequestTooLarge) {
			t.Fatalf("err = %v, want %v", err, errRequestTooLarge)
		}
	})

	t.Run("content_length_overflow", func(t *testing.T) {
		hdr := "POST /upload.cgi HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Length: 99999999999999999999999999999\r\n\r\n"
		_, err := readAndNormalizeHTTPRequest(strings.NewReader(hdr), swIP)
		if !errors.Is(err, errRequestTooLarge) {
			t.Fatalf("err = %v, want %v", err, errRequestTooLarge)
		}
	})

	t.Run("body_exceeds_limit_by_one", func(t *testing.T) {
		hdrPrefix := "POST /port.cgi HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Length: "
		bodyLen := maxHTTPRequestBytes + 1 - len(hdrPrefix) - len("65536\r\n\r\n")
		hdr := fmt.Sprintf("%s%d\r\n\r\n", hdrPrefix, bodyLen)
		bodyLen = maxHTTPRequestBytes + 1 - len(hdr)
		hdr = fmt.Sprintf("%s%d\r\n\r\n", hdrPrefix, bodyLen)
		raw := hdr + strings.Repeat("c", bodyLen)
		if len(raw) != maxHTTPRequestBytes+1 {
			t.Fatalf("len(raw) = %d, want %d", len(raw), maxHTTPRequestBytes+1)
		}

		_, err := readAndNormalizeHTTPRequest(strings.NewReader(raw), swIP)
		if !errors.Is(err, errRequestTooLarge) {
			t.Fatalf("err = %v, want %v", err, errRequestTooLarge)
		}
	})
}

func TestNormalizeHTTPHeadersDynamicReferer(t *testing.T) {
	cases := []struct {
		name      string
		hdr       string
		switchIP  netip.Addr
		wantRef   string
		wantCount int
	}{
		{
			name:      "injects_non_default_switch_ip",
			hdr:       "GET /info.cgi HTTP/1.1\r\nHost: 127.0.0.1:8080\r\nUser-Agent: test\r\n\r\n",
			switchIP:  netip.MustParseAddr("10.10.1.34"),
			wantRef:   "Referer: http://10.10.1.34/\r\n",
			wantCount: 1,
		},
		{
			name:      "injects_updated_switch_ip",
			hdr:       "GET /menu_ft.cgi HTTP/1.1\r\nHost: 127.0.0.1:8080\r\n\r\n",
			switchIP:  netip.MustParseAddr("192.168.1.100"),
			wantRef:   "Referer: http://192.168.1.100/\r\n",
			wantCount: 1,
		},
		{
			name:      "invalid_ip_falls_back_to_default",
			hdr:       "GET /info.cgi HTTP/1.1\r\nHost: 127.0.0.1:8080\r\n\r\n",
			switchIP:  netip.Addr{},
			wantRef:   "Referer: http://192.168.2.1/\r\n",
			wantCount: 1,
		},
		{
			name:      "unspecified_ip_falls_back_to_default",
			hdr:       "GET /info.cgi HTTP/1.1\r\nHost: 127.0.0.1:8080\r\n\r\n",
			switchIP:  netip.MustParseAddr("0.0.0.0"),
			wantRef:   "Referer: http://192.168.2.1/\r\n",
			wantCount: 1,
		},
		{
			name:      "ipv6_falls_back_to_default",
			hdr:       "GET /info.cgi HTTP/1.1\r\nHost: 127.0.0.1:8080\r\n\r\n",
			switchIP:  netip.MustParseAddr("2001:db8::1"),
			wantRef:   "Referer: http://192.168.2.1/\r\n",
			wantCount: 1,
		},
		{
			name:      "ipv4_mapped_ipv6_unmaps_to_ipv4",
			hdr:       "GET /info.cgi HTTP/1.1\r\nHost: 127.0.0.1:8080\r\n\r\n",
			switchIP:  netip.MustParseAddr("::ffff:10.10.1.34"),
			wantRef:   "Referer: http://10.10.1.34/\r\n",
			wantCount: 1,
		},
		{
			name:      "preserves_explicit_client_referer",
			hdr:       "GET /info.cgi HTTP/1.1\r\nHost: 127.0.0.1:8080\r\nReferer: http://127.0.0.1:8080/menu.cgi\r\n\r\n",
			switchIP:  netip.MustParseAddr("10.10.1.34"),
			wantRef:   "Referer: http://127.0.0.1:8080/menu.cgi\r\n",
			wantCount: 1,
		},
		{
			name:      "preserves_lowercase_explicit_client_referer",
			hdr:       "GET /info.cgi HTTP/1.1\r\nHost: 127.0.0.1:8080\r\nreferer: http://custom.example/page\r\n\r\n",
			switchIP:  netip.MustParseAddr("10.10.1.34"),
			wantRef:   "Referer: http://custom.example/page\r\n",
			wantCount: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := string(normalizeHTTPHeaders([]byte(tc.hdr), nil, tc.switchIP))
			if !strings.Contains(got, tc.wantRef) {
				t.Fatalf("normalized request missing %q:\n%s", tc.wantRef, got)
			}
			if n := strings.Count(strings.ToLower(got), "referer:"); n != tc.wantCount {
				t.Fatalf("Referer header count = %d, want %d:\n%s", n, tc.wantCount, got)
			}
			if strings.Contains(got, "User-Agent:") {
				t.Fatalf("expected User-Agent to be stripped:\n%s", got)
			}
		})
	}
}

func TestProxyRejectsOversizeRequestsWith413(t *testing.T) {
	b, err := NewBridge(newSyntheticSoC(t))
	if err != nil {
		t.Fatalf("NewBridge: %v", err)
	}
	t.Cleanup(b.Close)

	ln, err := b.StartTCPProxy(t.Context(), "127.0.0.1:0", 80)
	if err != nil {
		t.Fatalf("StartTCPProxy: %v", err)
	}

	check413 := func(t *testing.T, writeReq func(conn net.Conn)) {
		t.Helper()
		conn, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

		writeDone := make(chan struct{})
		go func() {
			defer close(writeDone)
			writeReq(conn)
		}()

		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("status code = %d, want %d", resp.StatusCode, http.StatusRequestEntityTooLarge)
		}
		if resp.Status != "413 Content Too Large" {
			t.Fatalf("status = %q, want %q", resp.Status, "413 Content Too Large")
		}
		if !resp.Close {
			t.Fatalf("expected Connection: close, headers = %v", resp.Header)
		}
		// Ensure the proxy cleanly closes the write side (FIN -> EOF) after sending 413.
		if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
			t.Fatalf("expected EOF after 413 response, got err=%v", err)
		}
		<-writeDone
	}

	t.Run("oversize_headers", func(t *testing.T) {
		payload := "GET /info.cgi HTTP/1.1\r\nHost: 127.0.0.1\r\nX-Huge: " + strings.Repeat("A", maxHTTPRequestBytes) + "\r\n\r\n"
		check413(t, func(conn net.Conn) {
			_, _ = io.WriteString(conn, payload)
		})
	})

	t.Run("oversize_content_length_without_body", func(t *testing.T) {
		// Send only the headers declaring a 1 MiB body and never send the body;
		// the proxy must respond with 413 immediately instead of waiting for the 10s read deadline.
		hdr := "POST /upload.cgi HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Length: 1048576\r\n\r\n"
		check413(t, func(conn net.Conn) {
			_, _ = io.WriteString(conn, hdr)
		})
	})

	t.Run("oversize_body", func(t *testing.T) {
		body := strings.Repeat("B", maxHTTPRequestBytes+1024)
		payload := fmt.Sprintf("POST /upload.cgi HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
		check413(t, func(conn net.Conn) {
			_, _ = io.WriteString(conn, payload)
		})
	})

	t.Run("oversize_body_sequential_write_before_read", func(t *testing.T) {
		// Write the entire oversize request before reading the response; half-close + drain
		// must prevent a kernel TCP RST from clobbering the 413 response.
		conn, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

		body := strings.Repeat("C", maxHTTPRequestBytes+16*1024)
		payload := fmt.Sprintf("POST /upload.cgi HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
		if _, err := io.WriteString(conn, payload); err != nil {
			t.Fatalf("Write: %v", err)
		}

		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("status code = %d, want %d", resp.StatusCode, http.StatusRequestEntityTooLarge)
		}
		if !resp.Close {
			t.Fatalf("expected Connection: close, headers = %v", resp.Header)
		}
		if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
			t.Fatalf("expected EOF after 413 response, got err=%v", err)
		}
	})
}

// fakeSwitchHTTP attaches a gVisor TCP server on port 80 to a synthetic SoC port,
// recording each raw HTTP request forwarded by Bridge.StartTCPProxy.
type fakeSwitchHTTP struct {
	stack  *stack.Stack
	chanEP *channel.Endpoint
	attach *rtl837x.Attachment
	cancel context.CancelFunc
	wg     sync.WaitGroup
	reqs   chan string
}

func startFakeSwitchHTTP(t *testing.T, soc *rtl837x.SoC, chipPort uint8, initialIP [4]byte) *fakeSwitchHTTP {
	t.Helper()
	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, arp.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol},
	})
	mac := [6]byte{0x02, 0x00, 0x00, 0x00, 0x00, 0x99}
	chanEP := channel.New(256, 1500, tcpip.LinkAddress(mac[:]))
	if err := s.CreateNIC(nicID, ethernet.New(chanEP)); err != nil {
		t.Fatalf("CreateNIC: %v", err)
	}
	s.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: nicID}})

	f := &fakeSwitchHTTP{
		stack:  s,
		chanEP: chanEP,
		attach: soc.Attach(chipPort),
		reqs:   make(chan string, 8),
	}
	f.addIP(t, initialIP)

	ln, err := gonet.ListenTCP(s, tcpip.FullAddress{NIC: nicID, Port: 80}, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatalf("ListenTCP: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	f.cancel = cancel
	context.AfterFunc(ctx, func() { _ = ln.Close() })

	f.wg.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case frame := <-f.attach.RX:
				pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{
					Payload: buffer.MakeWithData(bytes.Clone(frame)),
				})
				chanEP.InjectInbound(0, pkt)
				pkt.DecRef()
			}
		}
	})
	f.wg.Go(func() {
		for {
			pkt := chanEP.ReadContext(ctx)
			if pkt == nil {
				return
			}
			view := pkt.ToView()
			raw := bytes.Clone(view.AsSlice())
			view.Release()
			pkt.DecRef()
			soc.IngressFrame(chipPort, raw)
		}
	})
	f.wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			f.wg.Go(func() {
				defer conn.Close()
				stopConn := context.AfterFunc(ctx, func() { _ = conn.Close() })
				defer stopConn()
				_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
				buf := make([]byte, 4096)
				n, _ := conn.Read(buf)
				if n > 0 {
					select {
					case f.reqs <- string(buf[:n]):
					case <-ctx.Done():
					}
				}
				_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nConnection: close\r\n\r\nok")
			})
		}
	})

	t.Cleanup(func() {
		cancel()
		chanEP.Close()
		f.wg.Wait()
		s.Close()
		soc.Detach(chipPort)
	})
	return f
}

func (f *fakeSwitchHTTP) addIP(t *testing.T, ip [4]byte) {
	t.Helper()
	err := f.stack.AddProtocolAddress(nicID, tcpip.ProtocolAddress{
		Protocol: ipv4.ProtocolNumber,
		AddressWithPrefix: tcpip.AddressWithPrefix{
			Address:   tcpip.AddrFrom4(ip),
			PrefixLen: 24,
		},
	}, stack.AddressProperties{})
	if err != nil {
		t.Fatalf("AddProtocolAddress(%v): %v", ip, err)
	}
}

func TestProxyDynamicDefaultReferer(t *testing.T) {
	soc := newSyntheticSoC(t)
	soc.Info.IP = net.IPv4(10, 10, 1, 34)

	fakeSw := startFakeSwitchHTTP(t, soc, 0, [4]byte{10, 10, 1, 34})
	b, err := NewBridgeOnPort(soc, 1)
	if err != nil {
		t.Fatalf("NewBridgeOnPort: %v", err)
	}
	t.Cleanup(b.Close)

	// Pump the synthetic SoC forwarding engine so Ethernet frames flow between port 0 and port 1.
	runCPUs(t, soc)

	ln, err := b.StartTCPProxy(t.Context(), "127.0.0.1:0", 80)
	if err != nil {
		t.Fatalf("StartTCPProxy: %v", err)
	}

	sendReq := func(rawReq string) (string, error) {
		conn, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if err != nil {
			return "", fmt.Errorf("Dial: %w", err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.WriteString(conn, rawReq); err != nil {
			return "", fmt.Errorf("Write: %w", err)
		}
		resp, err := io.ReadAll(conn)
		if err != nil {
			return "", fmt.Errorf("ReadAll: %w", err)
		}
		if !strings.Contains(string(resp), "200 OK") {
			return "", fmt.Errorf("unexpected response: %q", resp)
		}
		select {
		case got := <-fakeSw.reqs:
			return got, nil
		case <-time.After(2 * time.Second):
			return "", errors.New("timed out waiting for forwarded request")
		}
	}
	send := func(rawReq string) string {
		t.Helper()
		got, err := sendReq(rawReq)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	// 1. Initial non-192.168.2.1 switch IP is used for synthesized default Referer.
	got := send("GET /info.cgi HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n")
	if !strings.Contains(got, "Referer: http://10.10.1.34/\r\n") {
		t.Fatalf("expected default Referer http://10.10.1.34/, got:\n%s", got)
	}

	// 2. Explicit client Referer is preserved as-is.
	got = send("GET /info.cgi HTTP/1.1\r\nHost: 127.0.0.1\r\nReferer: http://127.0.0.1:8080/menu.cgi\r\n\r\n")
	if !strings.Contains(got, "Referer: http://127.0.0.1:8080/menu.cgi\r\n") {
		t.Fatalf("expected explicit client Referer to be preserved, got:\n%s", got)
	}
	if strings.Contains(got, "http://10.10.1.34/") {
		t.Fatalf("unexpected synthesized Referer alongside explicit client Referer:\n%s", got)
	}

	// 3. After learning a new switch IP (e.g. via /ip.cgi), synthesized default Referer tracks it.
	newIP := [4]byte{192, 168, 1, 100}
	fakeSw.addIP(t, newIP)
	b.learnSwitchIP(newIP)
	got = send("GET /info.cgi HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n")
	if !strings.Contains(got, "Referer: http://192.168.1.100/\r\n") {
		t.Fatalf("expected updated default Referer http://192.168.1.100/, got:\n%s", got)
	}

	// 4. A request queued behind proxyMu while the switch IP changes uses the post-change IP
	//    rather than a stale SwitchIP snapshot taken when the connection was accepted.
	b.proxyMu.Lock()
	type queuedResult struct {
		got string
		err error
	}
	queuedDone := make(chan queuedResult, 1)
	go func() {
		got, err := sendReq("GET /info.cgi HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n")
		queuedDone <- queuedResult{got: got, err: err}
	}()
	// Give handleProxyConn a moment to accept, read the request, and block on proxyMu.
	time.Sleep(50 * time.Millisecond)
	queuedIP := [4]byte{10, 20, 30, 40}
	fakeSw.addIP(t, queuedIP)
	b.learnSwitchIP(queuedIP)
	b.proxyMu.Unlock()

	res := <-queuedDone
	if res.err != nil {
		t.Fatal(res.err)
	}
	if !strings.Contains(res.got, "Referer: http://10.20.30.40/\r\n") {
		t.Fatalf("expected queued request Referer http://10.20.30.40/, got:\n%s", res.got)
	}
}

func TestNormalizeHTTPHeadersPreservesSessionCookie(t *testing.T) {
	swIP := netip.MustParseAddr("192.168.10.247")
	raw := "GET /information.json HTTP/1.1\r\nHost: 127.0.0.1:8080\r\nCookie: session=0123456789abcdef\r\nUser-Agent: test\r\n\r\n"
	got, err := readAndNormalizeHTTPRequest(strings.NewReader(raw), swIP)
	if err != nil {
		t.Fatalf("readAndNormalizeHTTPRequest: %v", err)
	}
	if !bytes.Contains(got, []byte("Cookie: session=0123456789abcdef\r\n")) {
		t.Fatalf("RTLPlayground session cookie was not preserved:\n%s", got)
	}
}
