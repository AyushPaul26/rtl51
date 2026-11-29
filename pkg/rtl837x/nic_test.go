package rtl837x

import (
	"bytes"
	"testing"
)

// txPacket builds a TX descriptor plus an untagged frame of n bytes filled with fill.
func txPacket(n int, fill byte) []byte {
	pkt := make([]byte, 8+n)
	pkt[4], pkt[5] = byte(n), byte(n>>8)
	for i := range n {
		pkt[8+i] = fill
	}
	return pkt
}

func TestNICTXDrainsAllQueuedPackets(t *testing.T) {
	n := NewNIC(NewASIC(0x83730000))
	var got [][]byte
	n.OnTXFrame = func(eth []byte, _ CPUTag, _ bool) { got = append(got, eth) }

	xdata := make([]byte, 0x10000)
	off := 0
	queue := func(pkt []byte) {
		copy(xdata[0x1000:], pkt)
		words := (len(pkt) + 7) / 8
		n.mu.Lock()
		n.txDMALocked(off, xdata, 0x1000, words*8)
		n.mu.Unlock()
		off += words * 8
	}

	queue(txPacket(60, 0xA1))
	queue(txPacket(70, 0xB2))
	n.HandleASICWrite(RegNICTXCmd, 1)
	if len(got) != 2 || got[0][0] != 0xA1 || got[1][0] != 0xB2 || len(got[1]) != 70 {
		t.Fatalf("one kick sent %d frames, want both", len(got))
	}
	if v, _ := n.HandleASICRead(RegCPUTXCurrPkt); int(v) != off/8 {
		t.Fatalf("txSlot = %d, want %d", v, off/8)
	}

	got = nil
	n.HandleASICWrite(RegNICTXCmd, 1)
	if len(got) != 0 {
		t.Fatalf("empty kick sent %d frames", len(got))
	}

	queue(txPacket(64, 0xC3))
	n.HandleASICWrite(RegNICTXCmd, 1)
	if len(got) != 1 || !bytes.Equal(got[0], bytes.Repeat([]byte{0xC3}, 64)) {
		t.Fatalf("third packet not sent: %d frames", len(got))
	}
	if r := n.TXResyncs(); r != 0 {
		t.Fatalf("TXResyncs = %d, want 0", r)
	}
}

func TestNICTXResyncs(t *testing.T) {
	n := NewNIC(NewASIC(0x83730000))
	var sent int
	n.OnTXFrame = func([]byte, CPUTag, bool) { sent++ }
	xdata := make([]byte, 0x10000)
	dma := func(off int, pkt []byte) {
		copy(xdata[0x1000:], pkt)
		n.mu.Lock()
		n.txDMALocked(off, xdata, 0x1000, (len(pkt)+7)/8*8)
		n.mu.Unlock()
	}
	slot := func() uint32 { v, _ := n.HandleASICRead(RegCPUTXCurrPkt); return v }

	// A descriptor claiming more than was written: resync to the write end, nothing sent.
	pkt := txPacket(60, 0xA1)
	pkt[4] = 200
	dma(0, pkt)
	n.HandleASICWrite(RegNICTXCmd, 1)
	if sent != 0 || n.TXResyncs() != 1 || slot() != 9 {
		t.Fatalf("overlong descriptor: sent %d, resyncs %d, txSlot %d; want 0, 1, 9", sent, n.TXResyncs(), slot())
	}

	// A write behind txSlot leaves the producer alone.
	dma(0, txPacket(60, 0xB2))
	n.HandleASICWrite(RegNICTXCmd, 1)
	if sent != 0 || n.TXResyncs() != 2 || slot() != 9 {
		t.Fatalf("write behind txSlot: sent %d, resyncs %d, txSlot %d; want 0, 2, 9", sent, n.TXResyncs(), slot())
	}
	dma(9*8, txPacket(60, 0xC3))
	n.HandleASICWrite(RegNICTXCmd, 1)
	if sent != 1 || n.TXResyncs() != 2 {
		t.Fatalf("after resyncs: sent %d, resyncs %d; want 1, 2", sent, n.TXResyncs())
	}
}
