package rtl837x

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

const maxPcapQueueDepth = 1024

// PcapDirection is the epb_flags direction of a captured frame, relative to the switch fabric.
type PcapDirection uint32

const (
	PcapInbound  PcapDirection = 1 // entering the fabric (port ingress, CPU TX)
	PcapOutbound PcapDirection = 2 // leaving the fabric (port egress, CPU RX)
)

type pcapRecord struct {
	port  uint8
	dir   PcapDirection
	ts    time.Time
	frame []byte
}

// PcapSink writes captured switch frames to a pcapng stream with one interface per chip port (0..9).
// Front-port interfaces (0..8) record wire frames; the CPU interface (9) records 0x8899-tagged frames.
type PcapSink struct {
	ch     chan pcapRecord
	done   chan struct{}
	mu     sync.RWMutex
	closed bool
	w      *bufio.Writer
	closer io.Closer
	errMu  sync.Mutex
	err    error
	Drops  atomic.Uint64
}

// OpenPcap creates a pcapng file at path and starts its background writer goroutine.
func OpenPcap(path string, board BoardProfile) (*PcapSink, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	sink, err := NewPcapSink(f, f, board)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return sink, nil
}

// NewPcapSink initializes a pcapng writer over w with interface descriptions for chip ports 0..9.
func NewPcapSink(w io.Writer, closer io.Closer, board BoardProfile) (*PcapSink, error) {
	bw := bufio.NewWriter(w)
	if err := writeSHB(bw); err != nil {
		return nil, err
	}
	for p := range uint8(numChipPorts) {
		name := fmt.Sprintf("chip%d", p)
		if p == CPUPort {
			name = "cpu9"
		} else if front, ok := board.FrontPort(p); ok {
			name = fmt.Sprintf("port%d-chip%d", front, p)
		}
		if err := writeIDB(bw, name); err != nil {
			return nil, err
		}
	}
	if err := bw.Flush(); err != nil {
		return nil, err
	}
	p := &PcapSink{
		ch:     make(chan pcapRecord, maxPcapQueueDepth),
		done:   make(chan struct{}),
		w:      bw,
		closer: closer,
	}
	go p.loop()
	return p, nil
}

// Record queues a frame on chip port p for the pcapng writer without blocking the caller.
// It is a no-op after Close.
func (p *PcapSink) Record(port uint8, dir PcapDirection, frame []byte) {
	if p == nil || port >= numChipPorts || len(frame) == 0 {
		return
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.closed {
		return
	}
	select {
	case p.ch <- pcapRecord{port: port, dir: dir, ts: time.Now(), frame: bytes.Clone(frame)}:
	default:
		p.Drops.Add(1)
	}
}

// Close drains queued frames, flushes the pcapng stream, and closes the underlying file.
func (p *PcapSink) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		close(p.ch)
	}
	p.mu.Unlock()
	<-p.done
	p.errMu.Lock()
	defer p.errMu.Unlock()
	return p.err
}

func (p *PcapSink) loop() {
	defer close(p.done)
	var firstErr error
	for rec := range p.ch {
		if err := writeEPB(p.w, uint32(rec.port), rec.dir, rec.ts, rec.frame); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if err := p.w.Flush(); err != nil && firstErr == nil {
		firstErr = err
	}
	if p.closer != nil {
		if err := p.closer.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	p.errMu.Lock()
	p.err = firstErr
	p.errMu.Unlock()
}

func writeSHB(w io.Writer) error {
	var b [28]byte
	binary.LittleEndian.PutUint32(b[0:4], 0x0A0D0D0A)
	binary.LittleEndian.PutUint32(b[4:8], 28)
	binary.LittleEndian.PutUint32(b[8:12], 0x1A2B3C4D)
	binary.LittleEndian.PutUint16(b[12:14], 1)
	binary.LittleEndian.PutUint16(b[14:16], 0)
	binary.LittleEndian.PutUint64(b[16:24], 0xFFFFFFFFFFFFFFFF)
	binary.LittleEndian.PutUint32(b[24:28], 28)
	_, err := w.Write(b[:])
	return err
}

func writeIDB(w io.Writer, name string) error {
	nameLen := len(name)
	padName := (nameLen + 3) &^ 3
	total := uint32(16 + 4 + padName + 4 + 4) // header + if_name(4+padName) + endofopt + trailer
	buf := make([]byte, total)
	binary.LittleEndian.PutUint32(buf[0:4], 0x00000001)
	binary.LittleEndian.PutUint32(buf[4:8], total)
	binary.LittleEndian.PutUint16(buf[8:10], 1) // LINKTYPE_ETHERNET
	binary.LittleEndian.PutUint32(buf[12:16], 65535)
	binary.LittleEndian.PutUint16(buf[16:18], 2) // opt_code = if_name
	binary.LittleEndian.PutUint16(buf[18:20], uint16(nameLen))
	copy(buf[20:], name)
	// opt_endofopt (code 0, len 0) is already zeroed at buf[20+padName : 24+padName]
	binary.LittleEndian.PutUint32(buf[total-4:], total)
	_, err := w.Write(buf)
	return err
}

func writeEPB(w io.Writer, ifID uint32, dir PcapDirection, ts time.Time, pkt []byte) error {
	pktLen := len(pkt)
	padLen := (pktLen + 3) &^ 3
	total := uint32(28 + padLen + 12 + 4) // header + data + epb_flags(8) + endofopt(4) + trailer
	var hdr [28]byte
	us := uint64(ts.UnixMicro())
	binary.LittleEndian.PutUint32(hdr[0:4], 0x00000006)
	binary.LittleEndian.PutUint32(hdr[4:8], total)
	binary.LittleEndian.PutUint32(hdr[8:12], ifID)
	binary.LittleEndian.PutUint32(hdr[12:16], uint32(us>>32))
	binary.LittleEndian.PutUint32(hdr[16:20], uint32(us))
	binary.LittleEndian.PutUint32(hdr[20:24], uint32(pktLen))
	binary.LittleEndian.PutUint32(hdr[24:28], uint32(pktLen))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := w.Write(pkt); err != nil {
		return err
	}
	var tail [20]byte
	pad := padLen - pktLen
	binary.LittleEndian.PutUint16(tail[pad:], 2) // epb_flags
	binary.LittleEndian.PutUint16(tail[pad+2:], 4)
	binary.LittleEndian.PutUint32(tail[pad+4:], uint32(dir))
	binary.LittleEndian.PutUint32(tail[pad+12:], total) // endofopt at pad+8 stays zero
	_, err := w.Write(tail[:pad+16])
	return err
}

func formatCPUTaggedFrame(eth []byte, flags, portWord uint16) []byte {
	if len(eth) < 12 {
		return eth
	}
	out := make([]byte, len(eth)+8)
	copy(out[:12], eth[:12])
	binary.BigEndian.PutUint16(out[12:14], RTLTagEtherType)
	out[14] = RTLTagVersion
	out[15] = 0
	binary.BigEndian.PutUint16(out[16:18], flags)
	binary.BigEndian.PutUint16(out[18:20], portWord)
	copy(out[20:], eth[12:])
	return out
}
