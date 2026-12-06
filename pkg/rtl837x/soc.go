package rtl837x

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"

	"github.com/brennoo/rtl51/pkg/firmware"
	"github.com/brennoo/rtl51/pkg/mcs51"
)

// Additional RTL837x DW8051 SFRs.
const (
	SFR_BANK_RET byte = 0xBB
)

// maxBankStackDepth bounds the SFR_BANK_RET LIFO stack so a push/pop mismatch can't grow it unbounded.
const maxBankStackDepth = 64

// SoC ties together the DW8051 CPU core, 32-bank Keil C51 code MMU, SPI Flash/OTP controller,
// Switchcore ASIC/PHY registers, NIC DMA ring, forwarding engine, and UART console.
type SoC struct {
	CPU        *mcs51.CPU
	Info       firmware.ImageInfo
	Board      BoardProfile
	Flash      *FlashController
	ASIC       *ASIC
	NIC        *NIC
	Switch     *Switch
	CommonCode [0x4000]byte

	// stateMu is held for an entire StepBatch call (not re-entrant): code reachable from
	// CPU.Step or NIC.OnTXFrame must never call back into a method that takes stateMu.
	stateMu    sync.Mutex
	uartMu     sync.Mutex
	rxBuf      []byte
	rxCooldown int
	SerialOut  io.Writer
	bankStack  []byte

	attachments    [numChipPorts]*Attachment
	ingress        [numChipPorts][][]byte
	ingressDrops   [numChipPorts]uint64
	egressDrops    [numChipPorts]uint64
	pcap           *PcapSink
	cpuMAC         atomic.Uint64 // 1<<48 | MAC of the last CPU-sent ARP/IPv4 frame; 0 until then
	lastResetCycle uint64        // CPU.Cycles at the most recent chip soft reset (0 at power-on)
	resetCount     atomic.Uint64
}

// NewSoC initializes a complete RTL837x switch SoC from a raw firmware image slice.
func NewSoC(rawImage []byte, info firmware.ImageInfo, serialOut io.Writer) (*SoC, error) {
	if info.Kind == firmware.ImageKindUpdate {
		expanded, expandedInfo, err := firmware.ExpandUpdateToFull(rawImage)
		if err != nil {
			return nil, err
		}
		expandedInfo.Path = info.Path
		rawImage = expanded
		info = expandedInfo
	}
	s := &SoC{
		Info:      info,
		Board:     DefaultBoard(info),
		SerialOut: serialOut,
	}

	flashCtrl, err := NewFlashController(rawImage, info)
	if err != nil {
		return nil, err
	}
	s.Flash = flashCtrl
	s.reloadCommonCode()

	// Choose chip ID detected from the firmware image (0x83730000 or 0x83720000).
	chipID := info.ExpectedChipID
	s.ASIC = NewASIC(chipID)
	s.NIC = NewNIC(s.ASIC)
	s.Switch = NewSwitch(s.ASIC)
	if len(info.MAC) == 6 {
		s.Switch.MAC = [6]byte(info.MAC)
	}

	s.ASIC.OnRegRead = s.NIC.HandleASICRead
	s.ASIC.OnRegWrite = s.NIC.HandleASICWrite
	s.NIC.OnTXFrame = s.handleNICTXFrame

	s.CPU = mcs51.NewCPU(s.readCode)
	s.ASIC.OnNICReset = s.NIC.Reset
	s.ASIC.OnSoftReset = s.softReset

	// Hook SFR_BANK_RET (0xBB) as a hardware LIFO stack for nested Keil C51 banked calls
	// (85 96 bb = MOV 0xBB, PSBANK pushes; 85 bb 96 = MOV PSBANK, 0xBB pops).
	s.CPU.SetSFRHooks(SFR_BANK_RET, func(c *mcs51.CPU, addr byte) byte {
		if n := len(s.bankStack); n > 0 {
			v := s.bankStack[n-1]
			s.bankStack = s.bankStack[:n-1]
			c.SetRawSFR(SFR_BANK_RET, v)
			return v
		}
		return c.RawSFR(SFR_BANK_RET)
	}, func(c *mcs51.CPU, addr, val byte) {
		if len(s.bankStack) < maxBankStackDepth {
			s.bankStack = append(s.bankStack, val)
		}
		c.SetRawSFR(SFR_BANK_RET, val)
	})

	s.Flash.AttachSFRs(s.CPU)
	s.ASIC.AttachSFRs(s.CPU)
	s.NIC.AttachSFRs(s.CPU)
	s.attachUARTSFRs()

	return s, nil
}

// reloadCommonCode copies the 16 KB Common Code from flash offset 0x0002..0x4001.
func (s *SoC) reloadCommonCode() {
	if len(s.Flash.Data) >= 2+len(s.CommonCode) {
		copy(s.CommonCode[:], s.Flash.Data[2:2+len(s.CommonCode)])
	}
}

// softReset performs a full chip/SoC soft reset while preserving Flash.Data (NVRAM edits),
// active port attachments, simulated link speeds, and monotonic CPU.Cycles.
// Caller must hold stateMu (invoked synchronously from CPU.Step inside StepBatch).
func (s *SoC) softReset() {
	s.reloadCommonCode()
	s.bankStack = s.bankStack[:0]
	s.Flash.Reset()
	s.ASIC.Reset()
	s.NIC.Reset()
	s.Switch.Reset()
	for p := range s.ingress {
		s.ingress[p] = s.ingress[p][:0]
	}
	s.uartMu.Lock()
	s.rxBuf = s.rxBuf[:0]
	s.rxCooldown = 0
	s.uartMu.Unlock()
	clear(s.CPU.IRAM[:])
	clear(s.CPU.XDATA[:])
	s.CPU.Reset()
	s.resetSCON()
	s.lastResetCycle = s.CPU.Cycles
	s.resetCount.Add(1)
}

// CyclesSinceReset returns the number of CPU cycles executed since power-on or the most recent chip soft reset.
func (s *SoC) CyclesSinceReset() uint64 {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.CPU.Cycles - s.lastResetCycle
}

// ResetCount returns the number of chip soft resets (RegReset ResetChipBit) executed since NewSoC.
func (s *SoC) ResetCount() uint64 {
	return s.resetCount.Load()
}

// resetSCON sets TI=1 so polling putchar (JNB TI, $; CLR TI; MOV SBUF, R7) never deadlocks.
func (s *SoC) resetSCON() {
	s.CPU.SetRawSFR(mcs51.SFR_SCON, 0x52)
}

func (s *SoC) readCode(pc uint16) byte {
	if pc < 0x4000 {
		return s.CommonCode[pc]
	}
	// 48 KB bank window (0x4000..0xFFFF) selected by PSBANK (SFR 0x96).
	// PSBANK == 0 or 1 -> Bank 1 at Flash 0x004000
	// PSBANK == B (B >= 1) -> Flash 0x004000 + (B-1)*0xC000 + (pc - 0x4000)
	bank := max(int(s.CPU.RawSFR(mcs51.SFR_PSBANK)&0x3F), 1)
	offset := 0x004000 + (bank-1)*0xC000 + int(pc-0x4000)
	if offset >= 0 && offset < len(s.Flash.Data) {
		return s.Flash.Data[offset]
	}
	return 0xFF
}

func (s *SoC) attachUARTSFRs() {
	s.resetSCON()
	irqDrivenTX := s.Info.SerialIRQDrivenTX

	s.CPU.SetSFRHooks(mcs51.SFR_SCON, nil, func(c *mcs51.CPU, addr, val byte) {
		old := c.RawSFR(mcs51.SFR_SCON)
		// If RI (bit 0) was cleared by CLR RI (c2 98), impose a realistic baud cooldown before latching the next RX byte
		// so that echo putchar's XON/XOFF check (JNB RI, ...) does not consume the next input character.
		if (old&0x01) != 0 && (val&0x01) == 0 {
			s.uartMu.Lock()
			s.rxCooldown = 2000
			s.uartMu.Unlock()
		}
		if irqDrivenTX {
			if (val & 0x02) == 0 {
				c.SetSerialTIPending(false)
			}
			c.SetRawSFR(mcs51.SFR_SCON, val)
			return
		}
		c.SetRawSFR(mcs51.SFR_SCON, val|0x02)
	})

	s.CPU.SetSFRHooks(mcs51.SFR_SBUF, nil, func(c *mcs51.CPU, addr, val byte) {
		c.SetRawSFR(mcs51.SFR_SBUF, val)
		// Immediately transmit character and re-assert TI (SCON.1 = 1).
		if s.SerialOut != nil {
			_, _ = s.SerialOut.Write([]byte{val})
		}
		c.SetRawSFR(mcs51.SFR_SCON, c.RawSFR(mcs51.SFR_SCON)|0x02)
		if irqDrivenTX {
			c.SetSerialTIPending(true)
		}
	})
}

// SendSerial queues input bytes for the 8051 UART receiver (SBUF / RI).
func (s *SoC) SendSerial(data []byte) {
	if len(data) == 0 {
		return
	}
	s.uartMu.Lock()
	s.rxBuf = append(s.rxBuf, data...)
	s.uartMu.Unlock()
}

func (s *SoC) pumpUARTRX() {
	if (s.CPU.RawSFR(mcs51.SFR_SCON) & 0x01) != 0 {
		return // Previous byte still waiting in SBUF (RI == 1)
	}
	s.uartMu.Lock()
	defer s.uartMu.Unlock()
	if s.rxCooldown > 0 {
		s.rxCooldown--
		return
	}
	if len(s.rxBuf) > 0 {
		b := s.rxBuf[0]
		s.rxBuf = s.rxBuf[1:]
		s.CPU.SetRawSFR(mcs51.SFR_SBUF, b)
		s.CPU.SetRawSFR(mcs51.SFR_SCON, s.CPU.RawSFR(mcs51.SFR_SCON)|0x01)
	}
}

// SystemClockHz is the DW8051 clock vendor firmware assumes: it programs RCAP2 = 0xFFBD for 57600 baud
// and a 5 ms Timer 0 reload, both of which work out for 125 MHz.
const SystemClockHz = 125_000_000

// clocksPerCycle is the length of a DW8051 instruction cycle.
const clocksPerCycle = 4

// CyclesPerSecond is the number of CPU cycles in one emulated second.
const CyclesPerSecond = SystemClockHz / clocksPerCycle

// StepBatch drains queued ingress through the forwarding engine, then executes up to n instructions,
// ticking the engine's aging and RLDP clocks on every emulated-second boundary. RegSecCounter is left to
// firmware: it is a scratch register (MIB_0_DUMY_0 [SDK]) that unmanaged firmware counts in itself.
func (s *SoC) StepBatch(n int) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.drainIngressLocked()
	for range n {
		s.pumpUARTRX()
		s.NIC.PumpIRQ(s.CPU)
		prev := s.CPU.Cycles
		s.CPU.Step()
		// Count boundaries crossed; multi-cycle instructions can skip an exact multiple.
		delta := s.CPU.Cycles/CyclesPerSecond - prev/CyclesPerSecond
		for range delta {
			s.Switch.AgeTick()
			s.routeEgressLocked(s.Switch.RLDPTick())
		}
	}
}

// ReadConfigIP safely inspects the live 8051 XDATA configCache (or SPI flash user config prior to boot)
// while synchronized with StepBatch so callers never race on XDATA or Flash.Data.
func (s *SoC) ReadConfigIP() (ip [4]byte, dhcpPending bool, ok bool) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	magic := []byte{0x23, 0x79, 0x23, 0x79}
	foundInXDATA := false
	for rem := s.CPU.XDATA[:]; len(rem) >= 9; {
		idx := bytes.Index(rem, magic)
		if idx < 0 || idx+9 > len(rem) {
			break
		}
		foundInXDATA = true
		ipBytes := [4]byte{rem[idx+5], rem[idx+6], rem[idx+7], rem[idx+8]}
		if ipBytes == [4]byte{0, 0, 0, 0} {
			dhcpPending = true
		} else if validConfigIP(ipBytes) {
			return ipBytes, false, true
		}
		rem = rem[idx+len(magic):]
	}
	if foundInXDATA {
		return [4]byte{}, dhcpPending, false
	}

	if len(s.Flash.Data) >= firmware.ConfigUserIPOffset+4 &&
		binary.BigEndian.Uint32(s.Flash.Data[firmware.ConfigUserOffset:firmware.ConfigUserOffset+4]) == firmware.ConfigMagic {
		ipBytes := [4]byte{
			s.Flash.Data[firmware.ConfigUserIPOffset],
			s.Flash.Data[firmware.ConfigUserIPOffset+1],
			s.Flash.Data[firmware.ConfigUserIPOffset+2],
			s.Flash.Data[firmware.ConfigUserIPOffset+3],
		}
		if validConfigIP(ipBytes) {
			return ipBytes, false, true
		}
	}
	return [4]byte{}, false, false
}

// OverrideMAC returns an in-memory copy of rawImage with its flash hardware MAC address
// replaced by mac, leaving the input slice unmodified.
func OverrideMAC(rawImage []byte, info firmware.ImageInfo, mac net.HardwareAddr) ([]byte, firmware.ImageInfo, error) {
	if len(mac) == 0 {
		return rawImage, info, nil
	}
	if info.Kind == firmware.ImageKindFullUnmanaged {
		return nil, info, errors.New("MAC override is not supported on unmanaged firmware images")
	}
	if info.Kind == firmware.ImageKindFullRTLPlayground && info.MACOffset == 0 {
		return nil, info, errors.New("MAC override is not supported on RTLPlayground images without a flash MAC offset")
	}

	var img []byte
	var err error
	macOffset := firmware.ConfigMACOffset
	if info.Kind == firmware.ImageKindUpdate {
		img, _, err = firmware.ExpandUpdateToFull(rawImage)
		if err != nil {
			return nil, info, err
		}
	} else {
		img = bytes.Clone(rawImage)
		if info.MACOffset > 0 {
			macOffset = info.MACOffset
		}
	}
	if err := firmware.PatchMACAt(img, macOffset, mac); err != nil {
		return nil, info, err
	}
	newInfo, err := firmware.Inspect(img, info.Path)
	if err != nil {
		return nil, info, err
	}
	return img, newInfo, nil
}

func validConfigIP(ip [4]byte) bool {
	return ip[0] != 0 && ip[0] != 0xFF && ip[3] != 0 && ip[3] != 0xFF
}
