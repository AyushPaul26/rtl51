package rtl837x

import (
	"bytes"
	"testing"

	"github.com/brennoo/rtl51/pkg/mcs51"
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

func TestNICRXInterruptFlow(t *testing.T) {
	a := NewASIC(chip8373)
	n := NewNIC(a)
	a.OnRegRead = n.HandleASICRead
	a.OnRegWrite = n.HandleASICWrite
	cpu := mcs51.NewCPU(func(uint16) byte { return 0 })

	// Queue two frames before the CPU services the first interrupt.
	n.InjectRXFrame(eth(bcast, macA, -1, 0x0806), 1)
	n.InjectRXFrame(eth(bcast, macB, -1, 0x0806), 2)
	if got := a.ReadReg(RegNICIntSts); got&NICIntRXIS == 0 {
		t.Fatalf("RegNICIntSts = 0x%08X, want NICIntRXIS set", got)
	}
	n.PumpIRQ(cpu)
	if cpu.RawSFR(mcs51.SFR_TCON)&(1<<3) != 0 {
		t.Fatal("IE1 asserted while NIC_INT_MSK.RXIE and EX1 were disabled")
	}

	// Enabling NIC_INT_MSK.RXIE and IE.EX1 allows PumpIRQ to assert TCON.3 (IE1).
	a.WriteReg(RegNICIntMsk, NICIntRXIE)
	cpu.SetRawSFR(mcs51.SFR_IE, 1<<2) // EX1=1
	n.PumpIRQ(cpu)
	if cpu.RawSFR(mcs51.SFR_TCON)&(1<<3) == 0 {
		t.Fatal("IE1 not asserted when frames queued with RXIE and EX1 enabled")
	}

	// Simulate ISR disabling EX1, clearing IE1, W1C RegNICIntSts, and acking only the first frame.
	cpu.SetRawSFR(mcs51.SFR_IE, 0)
	cpu.SetRawSFR(mcs51.SFR_TCON, 0)
	a.WriteReg(RegNICIntSts, NICIntRXIS)
	if got := a.ReadReg(RegNICIntSts); got&NICIntRXIS != 0 {
		t.Fatalf("RegNICIntSts after W1C = 0x%08X, want RXIS cleared", got)
	}
	a.WriteReg(RegNICRXCmd, 1)

	// Because frame 2 is still queued, RegNICRXCmd must re-arm NICIntRXIS so re-enabling EX1 fires IE1.
	if got := a.ReadReg(RegNICIntSts); got&NICIntRXIS == 0 {
		t.Fatalf("RegNICIntSts after acking frame 1 with frame 2 queued = 0x%08X, want NICIntRXIS re-armed", got)
	}
	cpu.SetRawSFR(mcs51.SFR_IE, 1<<2) // EX1=1
	n.PumpIRQ(cpu)
	if cpu.RawSFR(mcs51.SFR_TCON)&(1<<3) == 0 {
		t.Fatal("IE1 stalled for queued frame 2 after acking frame 1")
	}

	// Acking the final frame clears NICIntRXIS; PumpIRQ must not re-assert IE1 once drained.
	cpu.SetRawSFR(mcs51.SFR_TCON, 0)
	a.WriteReg(RegNICRXCmd, 1)
	if got := a.ReadReg(RegNICIntSts); got&NICIntRXIS != 0 {
		t.Fatalf("RegNICIntSts after draining queue = 0x%08X, want RXIS cleared", got)
	}
	n.PumpIRQ(cpu)
	if cpu.RawSFR(mcs51.SFR_TCON)&(1<<3) != 0 {
		t.Fatal("IE1 asserted after RX queue drained")
	}
}
