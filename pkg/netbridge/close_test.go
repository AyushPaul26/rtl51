package netbridge

import (
	"net"
	"testing"
	"time"
)

func TestCloseStopsProxyWithoutCallerCancel(t *testing.T) {
	b, err := NewBridge(newSyntheticSoC(t))
	if err != nil {
		t.Fatalf("NewBridge: %v", err)
	}
	// t.Context() stays live until the test returns, so only Close can stop the proxy.
	ln, err := b.StartTCPProxy(t.Context(), "127.0.0.1:0", 80)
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
