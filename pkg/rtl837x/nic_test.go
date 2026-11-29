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

// txDMA stages pkt at XDATA 0x1000 and DMAs it, rounded up to 8-byte words, to TX ring offset off.
// It returns the bytes written.
func txDMA(n *NIC, xdata []byte, off int, pkt []byte) int {
	copy(xdata[0x1000:], pkt)
	count := (len(pkt) + 7) / 8 * 8
	n.mu.Lock()
	n.txDMALocked(off, xdata, 0x1000, count)
	n.mu.Unlock()
	return count
}

func TestNICTXDrainsAllQueuedPackets(t *testing.T) {
	n := NewNIC(NewASIC(chip8373))
	var got [][]byte
	n.OnTXFrame = func(eth []byte, _ CPUTag, _ bool) { got = append(got, eth) }

	xdata := make([]byte, 0x10000)
	off := 0
	queue := func(pkt []byte) { off += txDMA(n, xdata, off, pkt) }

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
	n := NewNIC(NewASIC(chip8373))
	var sent int
	n.OnTXFrame = func([]byte, CPUTag, bool) { sent++ }
	xdata := make([]byte, 0x10000)
	dma := func(off int, pkt []byte) { txDMA(n, xdata, off, pkt) }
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

func TestNICRXPrioritizesControlFramesUnderFlood(t *testing.T) {
	n := NewNIC(NewASIC(chip8373))
	flood := eth(bcast, macA, -1, 0x0806)
	for range maxRXQueueDepth + 10 {
		n.InjectRXFrame(flood, 1)
	}
	if got := len(n.rxQueue); got != maxRXQueueDepth-rxControlHeadroom {
		t.Fatalf("data flood rxQueue len = %d, want %d", got, maxRXQueueDepth-rxControlHeadroom)
	}

	bpdu := eth([6]byte(bpduDA), macSw, -1, 0x0026)
	n.InjectRXFrame(bpdu, 2)
	if !bytes.Equal(n.rxRing[8:14], bcast[:]) {
		t.Fatalf("rxRing[0] dst = %x, want staged flood frame untouched", n.rxRing[8:14])
	}
	// Consuming the staged flood frame immediately stages the prioritized BPDU next.
	n.HandleASICWrite(RegNICRXCmd, 1)
	if !bytes.Equal(n.rxRing[8:14], bpduDA) {
		t.Fatalf("next staged dst = %x, want BPDU %x", n.rxRing[8:14], bpduDA)
	}
}
