package rtl837x

import (
	"fmt"
	"strings"
)

// PortSpeed is a simulated link partner speed for an attached front port.
// Zero (SpeedAuto) advertises full multi-rate capability up to the port's native maximum.
type PortSpeed uint8

const (
	SpeedAuto PortSpeed = iota
	Speed10M
	Speed100M
	Speed1000M
	Speed2500M
	Speed5G
	Speed10G
)

// RTL8372/RTL8373 RegLinks / RegLinks89 4-bit speed nibbles [PROBE].
const (
	linkSpeed10M   uint32 = 0x0
	linkSpeed100M  uint32 = 0x1
	linkSpeed1000M uint32 = 0x2
	linkSpeed10G   uint32 = 0x4
	linkSpeed2500M uint32 = 0x5
	linkSpeed5G    uint32 = 0x6
)

// RegSDSModeSel (0x7B20) 5-bit SerDes mode encodings [PROBE].
const (
	sdsMode1000BaseX uint32 = 0x04
	sdsMode100BaseFX uint32 = 0x05
	sdsModeUSXGMII   uint32 = 0x0D
	sdsMode2500BaseX uint32 = 0x16
	sdsMode10GBaseR  uint32 = 0x1A
	sdsModeOff       uint32 = 0x1F
)

// String returns a human-readable speed label.
func (s PortSpeed) String() string {
	switch s {
	case SpeedAuto:
		return "auto"
	case Speed10M:
		return "10M"
	case Speed100M:
		return "100M"
	case Speed1000M:
		return "1000M"
	case Speed2500M:
		return "2500M"
	case Speed5G:
		return "5G"
	case Speed10G:
		return "10G"
	default:
		return fmt.Sprintf("PortSpeed(%d)", uint8(s))
	}
}

func (s PortSpeed) linkSpeed() uint32 {
	switch s {
	case Speed10M:
		return linkSpeed10M
	case Speed100M:
		return linkSpeed100M
	case Speed1000M:
		return linkSpeed1000M
	case Speed2500M:
		return linkSpeed2500M
	case Speed5G:
		return linkSpeed5G
	case Speed10G:
		return linkSpeed10G
	default:
		return linkSpeed2500M
	}
}

// ParsePortSpeed parses a simulated link speed label (e.g. "auto", "10M", "100M", "1G", "1000M", "2.5G", "2500M", "5G", "10G").
func ParsePortSpeed(s string) (PortSpeed, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "auto":
		return SpeedAuto, nil
	case "10", "10m", "10mbps":
		return Speed10M, nil
	case "100", "100m", "100mbps":
		return Speed100M, nil
	case "1000", "1000m", "1g", "1gbps":
		return Speed1000M, nil
	case "2500", "2500m", "2.5g", "2.5gbps":
		return Speed2500M, nil
	case "5000", "5000m", "5g", "5gbps":
		return Speed5G, nil
	case "10000", "10000m", "10g", "10gbps":
		return Speed10G, nil
	default:
		return SpeedAuto, fmt.Errorf("invalid link speed %q (want auto, 10M, 100M, 1G, 2.5G, 5G, or 10G)", s)
	}
}

func isFrontPort(port uint8) bool { return port < CPUPort }

// sdsLanePort maps a switchcore SerDes lane (0 or 1) to its front chip port (3 or 8).
func sdsLanePort(sdsID uint32) uint8 {
	if sdsID&1 == 0 {
		return 3
	}
	return 8
}

// isRTL8372Port3 reports whether port is chip port 3 on an RTL8372/RTL8372N, where the port can
// host either SDS 0 (SFP+) or an external 10GBASE-T PHY.
func (a *ASIC) isRTL8372Port3(port uint8) bool {
	return port == 3 && a.Regs[RegModelNameInfo]>>16 == 0x8372
}

// AdminEnabledMask returns the bitmask of chip ports that are not administratively disabled.
// CPUPort is always enabled.
func (a *ASIC) AdminEnabledMask() uint16 {
	return allPorts &^ a.portAdminDisabled
}

// SetPortAttached marks front chip port p as physically attached or detached and refreshes its
// link status registers. Absent chip ports and CPUPort are ignored.
func (a *ASIC) SetPortAttached(port uint8, attached bool) {
	if !isFrontPort(port) {
		return
	}
	a.portAttached[port] = attached
	a.refreshPortStatus(port)
}

// SetPortPeerSpeed configures the simulated link partner speed for front chip port p and
// refreshes its link status registers.
func (a *ASIC) SetPortPeerSpeed(port uint8, speed PortSpeed) {
	if !isFrontPort(port) {
		return
	}
	a.portPeerSpeed[port] = speed
	a.refreshPortStatus(port)
}

// refreshSDSLane recomputes status registers for the front chip port driven by SerDes lane sdsID.
func (a *ASIC) refreshSDSLane(sdsID uint32) {
	a.refreshPortStatus(sdsLanePort(sdsID))
}

// refreshAllFrontPorts recomputes status registers for every front chip port 0..8.
func (a *ASIC) refreshAllFrontPorts() {
	for p := range uint8(CPUPort) {
		a.refreshPortStatus(p)
	}
}

// portSDSID reports whether front chip port p is driven directly by an SFP SerDes (SDS 0 or SDS 1)
// rather than a Clause 45 copper PHY.
func (a *ASIC) portSDSID(p uint8) (uint32, bool) {
	smiMask := a.Regs[RegSMIPortMask]
	if p == 8 {
		return 1, smiMask&(1<<8) == 0
	}
	if a.isRTL8372Port3(p) {
		if smiMask&(1<<3) != 0 {
			return 0, false
		}
		sds0Mode := a.Regs[RegSDSModeSel] & 0x1F
		if sds0Mode == sdsModeUSXGMII {
			return 0, false
		}
		if smiMask != 0 {
			return 0, true
		}
		return 0, sds0Mode != 0
	}
	return 0, false
}

// refreshPortStatus updates RegLinksSts, RegLinks/RegLinks89, RegLinksDuplex, RegLinksPause,
// and portAdminDisabled for front chip port p from its attachment state, simulated peer speed,
// and firmware-programmed PHY/SerDes configuration.
func (a *ASIC) refreshPortStatus(port uint8) {
	if !isFrontPort(port) {
		return
	}
	bit := uint32(1) << port
	spdReg, shift := RegLinks, 4*uint32(port)
	if port >= 8 {
		spdReg, shift = RegLinks89, 4*uint32(port-8)
	}

	// Absent chip ports (0..2 on RTL8372) never report link up.
	if ChipPortMask(a.Regs[RegModelNameInfo])>>port&1 == 0 {
		a.portAdminDisabled &^= 1 << port
		a.Regs[RegLinksSts] &^= bit | bit<<16
		a.Regs[spdReg] &^= 0xF << shift
		a.Regs[RegLinksDuplex] &^= bit
		a.Regs[RegLinksPause] &^= bit | bit<<16
		return
	}

	var adminEnabled, linkOK, fullDuplex, flowCtrl bool
	var speed uint32
	if sdsID, isSDS := a.portSDSID(port); isSDS {
		adminEnabled, linkOK, speed, fullDuplex, flowCtrl = a.resolveSDSConfig(port, sdsID)
	} else {
		adminEnabled, linkOK, speed, fullDuplex, flowCtrl = a.resolveCopperConfig(port)
	}

	if adminEnabled {
		a.portAdminDisabled &^= 1 << port
	} else {
		a.portAdminDisabled |= 1 << port
	}

	a.Regs[spdReg] &^= 0xF << shift
	if a.portAttached[port] && adminEnabled && linkOK {
		a.Regs[RegLinksSts] |= bit | bit<<16
		a.Regs[spdReg] |= speed << shift
		if fullDuplex {
			a.Regs[RegLinksDuplex] |= bit
		} else {
			a.Regs[RegLinksDuplex] &^= bit
		}
		if flowCtrl && fullDuplex {
			a.Regs[RegLinksPause] |= bit | bit<<16
		} else {
			a.Regs[RegLinksPause] &^= bit | bit<<16
		}
	} else {
		a.Regs[RegLinksSts] &^= bit | bit<<16
		a.Regs[RegLinksDuplex] &^= bit
		a.Regs[RegLinksPause] &^= bit | bit<<16
	}
}

func (a *ASIC) resolveSDSConfig(port uint8, sdsID uint32) (adminEnabled, linkOK bool, speed uint32, fullDuplex, flowCtrl bool) {
	mode := a.Regs[RegSDSModeSel] & 0x1F
	if sdsID == 1 {
		mode = (a.Regs[RegSDSModeSel] >> 5) & 0x1F
	}
	if mode == sdsModeOff {
		return false, false, 0, false, false
	}

	peer := a.portPeerSpeed[port]
	switch mode {
	case sdsMode100BaseFX:
		speed = linkSpeed100M
		flowCtrl = a.SDSRegs[(sdsID<<16)|(0x02<<8)|0x04]&0x0C00 != 0
	case sdsMode1000BaseX:
		speed = linkSpeed1000M
		flowCtrl = a.SDSRegs[(sdsID<<16)|(0x02<<8)|0x04]&0x0180 != 0
	case sdsMode2500BaseX:
		speed = linkSpeed2500M
		flowCtrl = a.SDSRegs[(sdsID<<16)|(0x02<<8)|0x04]&0x0180 != 0
	case sdsMode10GBaseR, 0:
		if peer != SpeedAuto {
			speed = peer.linkSpeed()
		} else {
			speed = linkSpeed10G
		}
		flowCtrl = a.SDSRegs[(sdsID<<16)|(0x1F<<8)|0x0B]&0x000C != 0
	default:
		if peer != SpeedAuto {
			speed = peer.linkSpeed()
		} else {
			speed = linkSpeed10G
		}
	}
	return true, true, speed, true, flowCtrl
}

func (a *ASIC) resolveCopperConfig(port uint8) (adminEnabled, linkOK bool, speed uint32, fullDuplex, flowCtrl bool) {
	phy := uint32(port)
	phycr := a.PHYRegs[(phy<<24)|(31<<16)|0xA610]
	bmcr := a.PHYRegs[(phy<<24)|(31<<16)|0xA400]
	gbcr := a.PHYRegs[(phy<<24)|(31<<16)|0xA412]
	pma := a.PHYRegs[(phy<<24)|(1<<16)|0x0000]
	anCtrl, hasAN := a.PHYRegs[(phy<<24)|(7<<16)|0x0000]
	anAdv := a.PHYRegs[(phy<<24)|(7<<16)|0x0010]
	mgAdv := a.PHYRegs[(phy<<24)|(7<<16)|0x0020]

	if (phycr|bmcr|pma)&0x0800 != 0 {
		return false, false, 0, false, false
	}

	// Forced mode (AN disabled in MMD 7 reg 0x0000). IEEE 802.3 AN pause advertisement
	// (MMD 7 reg 0x0010) does not apply while Auto-Negotiation is disabled.
	if hasAN && anCtrl&0x1000 == 0 {
		fullDuplex = bmcr&0x0100 != 0
		switch (pma | bmcr) & 0x2040 {
		case 0x0040:
			speed = linkSpeed1000M
		case 0x2000:
			speed = linkSpeed100M
		default:
			speed = linkSpeed10M
		}
		return true, true, speed, fullDuplex, false
	}

	peer := a.portPeerSpeed[port]
	flow := anAdv&0x0C00 != 0
	// Only chip port 3 on RTL8372 can host an external 10GBASE-T copper PHY; internal and RTL8224
	// copper PHYs are 2.5GBASE-T and cannot negotiate 5G/10G even when firmware broadcasts 0x1180.
	canMultiG10 := a.isRTL8372Port3(port)
	hasAdv := (canMultiG10 && mgAdv&0x1100 != 0) || mgAdv&0x0080 != 0 || gbcr&0x0300 != 0 || anAdv&0x01E0 != 0
	if !hasAdv {
		if peer != SpeedAuto {
			return true, true, peer.linkSpeed(), true, flow
		}
		return true, true, linkSpeed2500M, true, flow
	}

	type advCap struct {
		speed      PortSpeed
		linkSpeed  uint32
		fullDuplex bool
		advertised bool
	}
	caps := []advCap{
		{Speed10G, linkSpeed10G, true, canMultiG10 && mgAdv&0x1000 != 0},
		{Speed5G, linkSpeed5G, true, canMultiG10 && mgAdv&0x0100 != 0},
		{Speed2500M, linkSpeed2500M, true, mgAdv&0x0080 != 0},
		{Speed1000M, linkSpeed1000M, true, gbcr&0x0200 != 0},
		{Speed1000M, linkSpeed1000M, false, gbcr&0x0100 != 0},
		{Speed100M, linkSpeed100M, true, anAdv&0x0100 != 0},
		{Speed100M, linkSpeed100M, false, anAdv&0x0080 != 0},
		{Speed10M, linkSpeed10M, true, anAdv&0x0040 != 0},
		{Speed10M, linkSpeed10M, false, anAdv&0x0020 != 0},
	}
	for _, c := range caps {
		if c.advertised && (peer == SpeedAuto || c.speed <= peer) {
			return true, true, c.linkSpeed, c.fullDuplex, c.fullDuplex && flow
		}
	}
	return true, false, 0, false, false
}
