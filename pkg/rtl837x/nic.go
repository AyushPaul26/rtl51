package rtl837x

import (
	"encoding/binary"
	"sync"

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

	nicTXSlots      = NICTXRingBytes / 8 // 512 8-byte slots
	maxRXQueueDepth = 256                // drop incoming frames past this, like a full hardware ring

	netbridgeInjectPort = 4 // front port the netbridge host sits on (its InjectRXFrame srcPort)
)

// NIC emulates the RTL8372/RTL8373 CPU port ring buffer DMA engine and Realtek 0x8899 frame tagger.
type NIC struct {
	mu          sync.Mutex
	asic        *ASIC
	rxQueue     [][]byte
	rxRing      [NICRXRingBytes]byte
	txRing      [NICTXRingBytes]byte
	txSlot      uint16
	lastTXStart int
	rxSeq       byte

	// OnTXFrame is invoked whenever the 8051 transmits an Ethernet frame (stripped of the 0x8899 CPU tag).
	OnTXFrame func(ethFrame []byte)
}

// NewNIC creates and wires a NIC DMA engine to the ASIC register file.
func NewNIC(asic *ASIC) *NIC {
	n := &NIC{
		asic: asic,
	}
	return n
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
			ringOff := int(ringPtr & 0x7FFF)
			// If this is the 8-byte TX frame header (or full frame), record start offset
			if ringOff == int(n.txSlot)*8 {
				n.lastTXStart = ringOff
			}
			for i := range byteCount {
				dst := (ringOff + i) % len(n.txRing)
				n.txRing[dst] = c.XDATA[xdataAddr+uint16(i)]
			}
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
			n.asic.Regs[RegNICRXCmd] = 0
			n.mu.Unlock()
		}
	case RegNICTXCmd: // 0x7850: transmit staged TX packet
		if (val & 1) != 0 {
			n.mu.Lock()
			n.asic.Regs[RegNICTXCmd] = 0
			rawFrame := n.extractTXFrameLocked()
			cb := n.OnTXFrame
			n.mu.Unlock()
			if len(rawFrame) > 0 && cb != nil {
				cb(rawFrame)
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

	if len(n.rxQueue) >= maxRXQueueDepth {
		return
	}

	n.rxSeq++
	taggedLen := len(ethFrame) + 8
	// Pad to minimum 64-byte Ethernet frame (including 8-byte RTL tag)
	if taggedLen < 68 {
		taggedLen = 68
	}

	// 8-byte RX ring descriptor: [SS, 0, 0, srcPort, len_lo, len_hi, 0, 0]
	pkt := make([]byte, 8+taggedLen)
	pkt[0] = n.rxSeq
	pkt[1] = 0x00
	pkt[2] = 0x00
	pkt[3] = srcPort & 0x0F
	pkt[4] = byte(taggedLen)
	pkt[5] = byte(taggedLen >> 8)
	pkt[6] = 0x00
	pkt[7] = 0x00

	// Copy DstMAC(6) + SrcMAC(6)
	copy(pkt[8:20], ethFrame[:12])
	// Insert 8-byte Realtek 0x8899 CPU tag
	binary.BigEndian.PutUint16(pkt[20:22], RTLTagEtherType)
	pkt[22] = RTLTagVersion
	pkt[23] = 0x00 // reason
	binary.BigEndian.PutUint16(pkt[24:26], 0x0000)
	binary.BigEndian.PutUint16(pkt[26:28], uint16(srcPort))
	// Copy rest of Ethernet frame (EtherType + payload)
	copy(pkt[28:], ethFrame[12:])

	n.rxQueue = append(n.rxQueue, pkt)
	if len(n.rxQueue) == 1 {
		n.stageNextRXLocked()
	}
}

func (n *NIC) stageNextRXLocked() {
	clear(n.rxRing[:])
	if len(n.rxQueue) == 0 {
		return
	}
	copy(n.rxRing[:], n.rxQueue[0])
}

func (n *NIC) extractTXFrameLocked() []byte {
	start := n.lastTXStart
	// 8-byte TX ring descriptor at txRing[start..start+7]: [seq, offloadFlags, 0, 0, len_lo, len_hi, 0, 0]
	offloadFlags := n.txRing[(start+1)%len(n.txRing)]
	frameLen := int(n.txRing[(start+4)%len(n.txRing)]) | (int(n.txRing[(start+5)%len(n.txRing)]) << 8)
	// Advance txSlot past this packet (in 8-byte units, wrapping within the ring's actual slot count)
	wordsUsed := uint16((frameLen + 8 + 7) / 8)
	if wordsUsed == 0 {
		wordsUsed = 1
	}
	n.txSlot = (n.txSlot + wordsUsed) % nicTXSlots

	if frameLen < 14 || frameLen > 1600 {
		return nil
	}
	raw := make([]byte, frameLen)
	for i := range frameLen {
		raw[i] = n.txRing[(start+8+i)%len(n.txRing)]
	}

	// Strip 8-byte Realtek 0x8899 CPU tag at offset 12 if present
	var eth []byte
	if len(raw) >= 22 && binary.BigEndian.Uint16(raw[12:14]) == RTLTagEtherType {
		eth = make([]byte, len(raw)-8)
		copy(eth[:12], raw[:12])
		copy(eth[12:], raw[20:])
	} else {
		eth = make([]byte, len(raw))
		copy(eth, raw)
	}

	// TEMPORARY until real per-port egress untagging exists: drop the 802.1Q tag when the
	// netbridge CPU-injection port is an untagged member (VLAN entry bits 19:10) of its VID.
	if len(eth) >= 18 && binary.BigEndian.Uint16(eth[12:14]) == 0x8100 {
		vid := binary.BigEndian.Uint16(eth[14:16]) & 0x0FFF
		if n.asic.VLANTable[vid]&(1<<(10+netbridgeInjectPort)) != 0 {
			eth = append(eth[:12], eth[16:]...)
		}
	}

	// If ASIC checksum offload is requested (offloadFlags & 0x07 != 0), compute IPv4 & TCP/UDP checksums
	if (offloadFlags & 0x07) != 0 {
		computeChecksums(eth)
	}
	return eth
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
