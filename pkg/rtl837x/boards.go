package rtl837x

// CPUPort is the chip port wired to the 8051 NIC on both chips [RP][RS][SDK valid_cpu_portmask 0x200].
const CPUPort = 9

// ChipPortMask returns the chip ports (CPU included) of the chip whose MODEL_NAME_INFO (0x0004) is chipID.
// RTL8373 has ports 0-8; RTL8372 has 3-8, and 0-2 must stay out of every mask [RP][PROBE: VLAN 1 = 0x3F8].
// Unknown IDs are treated as RTL8373, like NewASIC(0).
func ChipPortMask(chipID uint32) uint16 {
	if chipID>>16 == 0x8372 { // 0x83720000, 0x83727000 (8372N)
		return 0x3F8
	}
	return 0x3FF
}
