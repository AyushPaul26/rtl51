package rtl837x

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/brennoo/rtl51/pkg/firmware"
)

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

// BoardProfile maps 1-based front-panel ports (1..len(FrontToChip)) to physical switchcore chip ports (0..8).
// Board layouts are transcribed from logicog/RTLPlayground machine/pcb/*.c (MIT licence).
type BoardProfile struct {
	Name        string
	FrontToChip []uint8
}

var (
	Board8GT1SFP = BoardProfile{Name: "8GT+1SFP", FrontToChip: []uint8{0, 1, 2, 3, 4, 5, 6, 7, 8}}
	Board4GT2SFP = BoardProfile{Name: "4GT+2SFP", FrontToChip: []uint8{4, 5, 6, 7, 8, 3}}
	Board4GT2XGT = BoardProfile{Name: "4GT+2XGT", FrontToChip: []uint8{4, 5, 6, 7, 3, 8}}
	Board5GT     = BoardProfile{Name: "5GT", FrontToChip: []uint8{4, 5, 6, 7, 3}}
)

// DefaultBoard returns the board profile for a firmware image by signature, falling back to the chip default.
func DefaultBoard(info firmware.ImageInfo) BoardProfile {
	if len(info.BoardPortMap) > 0 {
		return BoardProfile{
			Name:        cmp.Or(info.BoardName, "rtlplayground"),
			FrontToChip: slices.Clone(info.BoardPortMap),
		}
	}
	if info.Header != nil {
		switch info.Header.PayloadSum {
		case 0x0477CC16: // Hasivo PoE
			return Board4GT2SFP
		case 0x04889A82: // Horaco ZX310S-4T2XH v200.2.5
			return Board4GT2XGT
		case 0x03D09468: // SWTG115AS v2.0
			return Board5GT
		case 0x041DC260, 0x04516487, 0x037BF5AD: // SWTG118AS v2.0, SWTG018AS v2.0.1, Sirivision S25G2109F
			return Board8GT1SFP
		}
	}
	if info.ExpectedChipID>>16 == 0x8372 || info.SerialPassword == "Hs2021cfgmg" {
		return Board4GT2SFP
	}
	return Board8GT1SFP
}

// ParsePortMap parses a comma-separated list of chip ports (e.g. "4,5,6,7,8,3") for front ports 1..N.
func ParsePortMap(spec string, chipID uint32) (BoardProfile, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return BoardProfile{}, fmt.Errorf("empty portmap")
	}
	valid := ChipPortMask(chipID) &^ (1 << CPUPort)
	var ports []uint8
	for part := range strings.SplitSeq(spec, ",") {
		part = strings.TrimSpace(part)
		v, err := strconv.ParseUint(part, 10, 8)
		if err != nil {
			return BoardProfile{}, fmt.Errorf("invalid chip port %q: %w", part, err)
		}
		p := uint8(v)
		if valid>>p&1 == 0 {
			return BoardProfile{}, fmt.Errorf("chip port %d is not valid for chip 0x%08X", p, chipID)
		}
		if slices.Contains(ports, p) {
			return BoardProfile{}, fmt.Errorf("duplicate chip port %d in portmap", p)
		}
		ports = append(ports, p)
	}
	return BoardProfile{Name: "custom", FrontToChip: ports}, nil
}

// ChipPort converts a 1-based front-panel port number to its physical switchcore chip port.
func (b BoardProfile) ChipPort(front int) (uint8, bool) {
	if front < 1 || front > len(b.FrontToChip) {
		return 0, false
	}
	return b.FrontToChip[front-1], true
}

// FrontPort converts a physical switchcore chip port to its 1-based front-panel port number.
func (b BoardProfile) FrontPort(chip uint8) (int, bool) {
	if idx := slices.Index(b.FrontToChip, chip); idx >= 0 {
		return idx + 1, true
	}
	return 0, false
}
