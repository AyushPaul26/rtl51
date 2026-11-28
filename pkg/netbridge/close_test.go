package netbridge

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/brennoo/rtl51/pkg/firmware"
	"github.com/brennoo/rtl51/pkg/rtl837x"
)

func TestCloseStopsProxyWithoutCallerCancel(t *testing.T) {
	// Minimal image running "SJMP $".
	raw := make([]byte, 0x80000)
	for i := range raw {
		raw[i] = 0xFF
	}
	raw[0], raw[1] = 0x00, 0x40
	copy(raw[2:], []byte{0x80, 0xFE})
	soc, err := rtl837x.NewSoC(raw, firmware.ImageInfo{Kind: firmware.ImageKindFullUnmanaged}, nil)
	if err != nil {
		t.Fatalf("NewSoC: %v", err)
	}
	b, err := NewBridge(soc)
	if err != nil {
		t.Fatalf("NewBridge: %v", err)
	}
	ln, err := b.StartTCPProxy(context.Background(), "127.0.0.1:0", 80)
	if err != nil {
		t.Fatalf("StartTCPProxy: %v", err)
	}

	// Leave a client connected so a handleProxyConn goroutine is blocked mid-request.
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()
	time.Sleep(50 * time.Millisecond)

	done := make(chan struct{})
	go func() {
		b.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return while the caller's ctx was still live")
	}
}
