package rtl837x

import (
	"encoding/binary"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/brennoo/rtl51/pkg/mcs51"
)

// NIC SFR addresses (from rtl837x_sfr.h).
const (
	SFR_NIC_DATA_L byte = 0xB3
	SFR_NIC_DATA_H byte = 0xB4
	SFR_NIC_RING_L byte = 0xB5
	SFR_NIC_RING_H byte = 0xB6
	SFR_NIC_CTRL   byte = 0xB7
)

const (
	NICRXRingBytes  = 0x2800 // 0x0000..0x27FF (slots 0x000..0x4FF, 8 bytes/slot)
	NICTXRingBytes  = 0x1000
	RTLTagEtherType = 0x8899
	RTLTagVersion   = 0x04

	nicTXSlots        = NICTXRingBytes / 8 // 512 8-byte slots
	maxRXQueueDepth   = 256                // drop incoming frames past this, like a full hardware ring
	rxControlHeadroom = 32                 // reserved for link-local control traps (BPDUs, LACP) under flood
)

// isControlFrame reports whether eth is an IEEE 802.1D/802.1w/802.3ad link-local multicast
// control frame (01:80:C2:00:00:xx, e.g. STP BPDUs and LACP).
func isControlFrame(eth []byte) bool {
	return len(eth) >= 6 &&
		eth[0] == 0x01 && eth[1] == 0x80 && eth[2] == 0xC2 &&
		eth[3] == 0x00 && eth[4] == 0x00
}

// NIC emulates the RTL8372/RTL8373 CPU port ring buffer DMA engine and Realtek 0x8899 frame tagger.
type NIC struct {
	mu       sync.Mutex
	asic     *ASIC
	rxQueue  [][]byte
	rxRing   [NICRXRingBytes]byte
	txRing   [NICTXRingBytes]byte
	txSlot   uint16 // consumer: next unsent slot
	txHead   uint16 // producer: end of the furthest TX DMA write
	rxSeq    byte
	rxIntSts atomic.Uint32 // RegNICIntSts (0x7854), write-1-to-clear; single source of truth for RX IRQ state

	txResyncs uint64

	// OnTXFrame is invoked whenever the 8051 transmits an Ethernet frame: eth has its 0x8899 CPU tag
	// already stripped and checksums already offloaded; tag/hasTag are the tag's parsed fields.
	OnTXFrame func(eth []byte, tag CPUTag, hasTag bool)
}

// NewNIC creates and wires a NIC DMA engine to the ASIC register file.
func NewNIC(asic *ASIC) *NIC {
	return &NIC{asic: asic}
}

// Reset clears the NIC DMA rings, queued RX frames, and ring pointers to their power-on state.
func (n *NIC) Reset() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.rxQueue = nil
	clear(n.rxRing[:])
	clear(n.txRing[:])
	n.txSlot = 0
	n.txHead = 0
	n.rxSeq = 0
	n.rxIntSts.Store(0)
}

// AttachSFRs hooks SFR_NIC_CTRL (0xB7) and the NIC ring registers (0x7844..0x7890).
func (n *NIC) AttachSFRs(cpu *mcs51.CPU) {
	cpu.SetSFRHooks(SFR_NIC_CTRL, func(c *mcs51.CPU, addr byte) byte {
		return 0 // DMA completes synchronously
	}, func(c *mcs51.CPU, addr, words8 byte) {
		c.SetRawSFR(SFR_NIC_CTRL, 0)
		if words8 == 0 {
			return
		}
		xdataAddr := (uint16(c.RawSFR(SFR_NIC_DATA_H)) << 8) | uint16(c.RawSFR(SFR_NIC_DATA_L))
		ringPtr := (uint16(c.RawSFR(SFR_NIC_RING_H)) << 8) | uint16(c.RawSFR(SFR_NIC_RING_L))
		byteCount := int(words8) * 8

		n.mu.Lock()
		defer n.mu.Unlock()

		if (ringPtr & 0x8000) != 0 {
			// TX DMA: copy from XDATA[xdataAddr] into txRing[ringOffset]
			n.txDMALocked(int(ringPtr&0x7FFF), c.XDATA[:], xdataAddr, byteCount)
		} else {
			// RX DMA: copy from rxRing[ringOffset] into XDATA[xdataAddr]
			ringOff := int(ringPtr & 0x3FFF)
			for i := range byteCount {
				src := (ringOff + i) % NICRXRingBytes
				c.XDATA[xdataAddr+uint16(i)] = n.rxRing[src]
			}
		}
	})
}

// HandleASICRead intercepts reads to NIC ring status registers (0x7874, 0x787C, 0x7890).
func (n *NIC) HandleASICRead(reg uint16) (uint32, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()

	switch reg {
	case RegNICIntSts: // 0x7854: NIC interrupt status
		return n.rxIntSts.Load(), true
	case RegNICRXBuffData: // 0x7874: bytes/words available in RX ring
		if len(n.rxQueue) > 0 {
			return uint32(len(n.rxQueue[0])), true
		}
		return 0, true
	case RegCPURXCurrPkt: // 0x787C: current RX packet ring pointer (always 0x0000 since we stage 1 packet at 0)
		return 0, true
	case RegNICTXBuffAvail: // 0x7880: free 8-byte slots in TX ring buffer (always full since TX is processed synchronously)
		return uint32(nicTXSlots), true
	case RegCPUTXCurrPkt, RegNICTXCurrPkt: // 0x7890 / 0x7884: current TX free/consumer slot (in 8-byte units)
		return uint32(n.txSlot), true
	default:
		return 0, false
	}
}

// HandleASICWrite intercepts writes to RegNICRXCmd (0x784C) and RegNICTXCmd (0x7850).
func (n *NIC) HandleASICWrite(reg uint16, val uint32) {
	switch reg {
	case RegNICRXCmd: // 0x784C: mark current RX packet consumed
		if (val & 1) != 0 {
			n.mu.Lock()
			if len(n.rxQueue) > 0 {
				n.rxQueue = n.rxQueue[1:]
				n.stageNextRXLocked()
			}
			if len(n.rxQueue) > 0 {
				n.rxIntSts.Or(NICIntRXIS)
			} else {
				n.rxIntSts.And(^NICIntRXIS)
			}
			n.asic.Regs[RegNICRXCmd] = 0
			n.mu.Unlock()
		}
	case RegNICIntSts: // 0x7854: write-1-to-clear interrupt status
		n.mu.Lock()
		n.rxIntSts.And(^val)
		n.asic.Regs[RegNICIntSts] = 0
		n.mu.Unlock()
	case RegNICTXCmd: // 0x7850: transmit every packet queued since the last kick
		if (val & 1) != 0 {
			n.mu.Lock()
			n.asic.Regs[RegNICTXCmd] = 0
			frames := n.drainTXLocked()
			cb := n.OnTXFrame
			n.mu.Unlock()
			if cb == nil {
				return
			}
			for _, f := range frames {
				cb(f.eth, f.tag, f.hasTag)
			}
		}
	}
}

// InjectRXFrame wraps a standard Ethernet frame with the 8-byte Realtek 0x8899 v4 CPU tag
// and 8-byte RX ring header, and queues it for the 8051 NIC driver.
func (n *NIC) InjectRXFrame(ethFrame []byte, srcPort byte) {
	if len(ethFrame) < 14 {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()

	ctrl := isControlFrame(ethFrame)
	limit := maxRXQueueDepth - rxControlHeadroom
	if ctrl {
		limit = maxRXQueueDepth
	}
	if len(n.rxQueue) >= limit {
		return
	}

	n.rxSeq++
	taggedLen := max(len(ethFrame)+8, 68) // minimum 64-byte frame plus the 8-byte tag

	// 8-byte RX ring descriptor [SS, 0, 0, srcPort, len_lo, len_hi, 0, 0], then the zero-padded tagged frame.
	pkt := make([]byte, 8, 8+taggedLen)
	pkt[0] = n.rxSeq
	pkt[3] = srcPort & 0x0F
	pkt[4] = byte(taggedLen)
	pkt[5] = byte(taggedLen >> 8)
	pkt = append(pkt, formatCPUTaggedFrame(ethFrame, 0, uint16(srcPort))...)
	pkt = pkt[:8+taggedLen]

	if ctrl && len(n.rxQueue) > 1 {
		// Deliver link-local control frames ahead of queued data floods without disturbing rxQueue[0] in rxRing.
		pos := 1
		for pos < len(n.rxQueue) && isControlFrame(n.rxQueue[pos][8:]) {
			pos++
		}
		n.rxQueue = slices.Insert(n.rxQueue, pos, pkt)
	} else {
		n.rxQueue = append(n.rxQueue, pkt)
		if len(n.rxQueue) == 1 {
			n.stageNextRXLocked()
		}
	}
	n.rxIntSts.Or(NICIntRXIS)
}

// PumpIRQ asserts External Interrupt 1 (TCON.3 / IE1) while NIC_INT_STS.RXIS is set
// and both NIC_INT_MSK.RXIE and IE.EX1 are enabled.
func (n *NIC) PumpIRQ(cpu *mcs51.CPU) {
	if (n.asic.Regs[RegNICIntMsk]&NICIntRXIE) == 0 || (n.rxIntSts.Load()&NICIntRXIS) == 0 {
		return
	}
	if (cpu.RawSFR(mcs51.SFR_IE) & (1 << 2)) == 0 {
		return
	}
	cpu.SetRawSFR(mcs51.SFR_TCON, cpu.RawSFR(mcs51.SFR_TCON)|(1<<3))
}

func (n *NIC) stageNextRXLocked() {
	clear(n.rxRing[:])
	if len(n.rxQueue) == 0 {
		return
	}
	copy(n.rxRing[:], n.rxQueue[0])
}

// txDMALocked copies count bytes of xdata[addr:] into the TX ring at ringOff and advances txHead
// if the write ends further ahead of txSlot than any earlier one. A write starting behind txSlot
// (more than half the ring past txHead) can't be a new packet: it counts as a resync and leaves txHead.
func (n *NIC) txDMALocked(ringOff int, xdata []byte, addr uint16, count int) {
	for i := range count {
		n.txRing[(ringOff+i)%len(n.txRing)] = xdata[addr+uint16(i)]
	}
	pending := (n.txHead - n.txSlot) % nicTXSlots
	if start := (uint16(ringOff/8) - n.txSlot) % nicTXSlots; start > pending && start > nicTXSlots/2 {
		n.txResyncs++
		return
	}
	end := uint16((ringOff+count+7)/8) % nicTXSlots
	if (end-n.txSlot)%nicTXSlots > pending {
		n.txHead = end
	}
}

// TXResyncs counts TX ring pointer resyncs: bad or overlong descriptors and writes behind txSlot.
func (n *NIC) TXResyncs() uint64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.txResyncs
}

type txFrame struct {
	eth    []byte
	tag    CPUTag
	hasTag bool
}

// drainTXLocked extracts packets from txSlot up to txHead. A bad length resyncs txSlot to txHead.
func (n *NIC) drainTXLocked() []txFrame {
	var out []txFrame
	for n.txSlot != n.txHead {
		eth, tag, hasTag, ok := n.extractTXFrameLocked()
		if !ok {
			n.txSlot = n.txHead
			n.txResyncs++
			break
		}
		out = append(out, txFrame{eth, tag, hasTag})
	}
	return out
}

func (n *NIC) extractTXFrameLocked() (eth []byte, tag CPUTag, hasTag, ok bool) {
	start := int(n.txSlot) * 8
	// 8-byte TX ring descriptor at txRing[start..start+7]: [seq, offloadFlags, 0, 0, len_lo, len_hi, 0, 0]
	offloadFlags := n.txRing[(start+1)%len(n.txRing)]
	frameLen := int(n.txRing[(start+4)%len(n.txRing)]) | (int(n.txRing[(start+5)%len(n.txRing)]) << 8)
	slots := uint16((frameLen + 8 + 7) / 8)
	if frameLen < 14 || frameLen > 1600 || slots > (n.txHead-n.txSlot)%nicTXSlots {
		return nil, CPUTag{}, false, false
	}
	n.txSlot = (n.txSlot + slots) % nicTXSlots
	raw := make([]byte, frameLen)
	for i := range frameLen {
		raw[i] = n.txRing[(start+8+i)%len(n.txRing)]
	}

	// Split off the 8-byte Realtek 0x8899 CPU tag, if present; eth is raw itself when there is none.
	eth, tag, hasTag = parseCPUTag(raw)

	// If ASIC checksum offload is requested (offloadFlags & 0x07 != 0), compute IPv4 & TCP/UDP checksums.
	if (offloadFlags & 0x07) != 0 {
		computeChecksums(eth)
	}
	return eth, tag, hasTag, true
}

func computeChecksums(eth []byte) {
	l3Off := 14
	if len(eth) < l3Off+20 {
		return
	}
	etherType := binary.BigEndian.Uint16(eth[12:14])
	if etherType == 0x8100 && len(eth) >= 18+20 { // 802.1Q VLAN tag
		etherType = binary.BigEndian.Uint16(eth[16:18])
		l3Off = 18
	}
	if etherType != 0x0800 { // IPv4
		return
	}
	ip := eth[l3Off:]
	ihl := int(ip[0]&0x0F) * 4
	if ihl < 20 || len(ip) < ihl {
		return
	}
	totalLen := int(binary.BigEndian.Uint16(ip[2:4]))
	if totalLen < ihl || totalLen > len(ip) {
		totalLen = len(ip)
	}
	// Recompute IPv4 header checksum
	ip[10] = 0
	ip[11] = 0
	binary.BigEndian.PutUint16(ip[10:12], onesComplementSum(ip[:ihl], 0))

	proto := ip[9]
	l4 := ip[ihl:totalLen]
	switch proto {
	case 6: // TCP
		if len(l4) < 20 {
			return
		}
		l4[16] = 0
		l4[17] = 0
		pseudo := pseudoHeaderSum(ip[12:16], ip[16:20], 6, len(l4))
		binary.BigEndian.PutUint16(l4[16:18], onesComplementSum(l4, pseudo))
	case 17: // UDP
		if len(l4) < 8 {
			return
		}
		l4[6] = 0
		l4[7] = 0
		pseudo := pseudoHeaderSum(ip[12:16], ip[16:20], 17, len(l4))
		csum := onesComplementSum(l4, pseudo)
		if csum == 0 {
			csum = 0xFFFF
		}
		binary.BigEndian.PutUint16(l4[6:8], csum)
	}
}

func pseudoHeaderSum(srcIP, dstIP []byte, proto byte, l4Len int) uint32 {
	var sum uint32
	sum += uint32(binary.BigEndian.Uint16(srcIP[0:2]))
	sum += uint32(binary.BigEndian.Uint16(srcIP[2:4]))
	sum += uint32(binary.BigEndian.Uint16(dstIP[0:2]))
	sum += uint32(binary.BigEndian.Uint16(dstIP[2:4]))
	sum += uint32(proto)
	sum += uint32(l4Len)
	return sum
}

func onesComplementSum(data []byte, initial uint32) uint16 {
	sum := initial
	i := 0
	for ; i+1 < len(data); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(data[i : i+2]))
	}
	if i < len(data) {
		sum += uint32(data[i]) << 8
	}
	for (sum >> 16) != 0 {
		sum = (sum & 0xFFFF) + (sum >> 16)
	}
	return ^uint16(sum)
}
