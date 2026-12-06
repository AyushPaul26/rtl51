package firmware

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
)

const (
	HeaderMagic    uint32 = 0x12345678
	HeaderReserved uint32 = 0x332255ff
	HeaderLength          = 20

	PayloadBlock1Length = 0x2ffe
	PayloadBlock2Length = 0x1000

	FullPayloadBlock1Offset = 0x001002
	FullPayloadBlock2Offset = 0x01c000
	FullPayloadBlock3Offset = 0x01d000

	UpdatePayloadBlock1Offset = HeaderLength
	UpdatePayloadBlock2Offset = HeaderLength + PayloadBlock1Length
	UpdatePayloadBlock3Offset = HeaderLength + PayloadBlock1Length + PayloadBlock2Length

	ConfigMACOffset     = 0x1fc000
	ConfigWebDumbOffset = 0x1fc026
	ConfigHSPSEOffset   = 0x1fc028 // 9-byte Hasivo factory PSE config: 1B valid + 4B bt_no + 4B power_bank (W)
	ConfigFactoryOffset = 0x1fd000
	ConfigUserOffset    = 0x1fe000
	ConfigUserIPOffset  = 0x1fe005 // User config IPv4 address offset (after 4-byte ConfigMagic + 1-byte DHCP flag)

	ConfigMagic uint32 = 0x23792379 // sys_config struct magic

	RTLPlaygroundDefaultConfigOffset = 0x06f000
	RTLPlaygroundConfigOffset        = 0x070000
	RTLPlaygroundConfigLength        = 0x001000
)

// ImageKind classifies an RTL837x binary image.
type ImageKind int

const (
	ImageKindUnknown ImageKind = iota
	ImageKindFullManaged
	ImageKindFullUnmanaged
	ImageKindUpdate
	ImageKindFullRTLPlayground
)

func (k ImageKind) String() string {
	switch k {
	case ImageKindFullManaged:
		return "full-managed"
	case ImageKindFullUnmanaged:
		return "full-unmanaged"
	case ImageKindUpdate:
		return "update"
	case ImageKindFullRTLPlayground:
		return "full-rtlplayground"
	default:
		return "unknown"
	}
}

// RuntimeHeader represents the 20-byte big-endian runtime image header at 0x1D000 (Full) or 0x00000 (Update).
type RuntimeHeader struct {
	Magic      uint32
	Length     uint32
	HeaderSum  uint32
	PayloadSum uint32
	Reserved   uint32
}

// CalcHeaderSum computes the expected HeaderSum over the 20-byte header with bytes [8:12] zeroed.
func (h RuntimeHeader) CalcHeaderSum() uint32 {
	h.HeaderSum = 0
	buf := h.Encode()
	return sum8(buf[:])
}

func sum8(b []byte) uint32 {
	var sum uint32
	for _, v := range b {
		sum += uint32(v)
	}
	return sum
}

// Encode serializes the RuntimeHeader into 20 big-endian bytes.
func (h RuntimeHeader) Encode() [HeaderLength]byte {
	var buf [HeaderLength]byte
	binary.BigEndian.PutUint32(buf[0:4], h.Magic)
	binary.BigEndian.PutUint32(buf[4:8], h.Length)
	binary.BigEndian.PutUint32(buf[8:12], h.HeaderSum)
	binary.BigEndian.PutUint32(buf[12:16], h.PayloadSum)
	binary.BigEndian.PutUint32(buf[16:20], h.Reserved)
	return buf
}

// ParseRuntimeHeader decodes a 20-byte big-endian RuntimeHeader.
func ParseRuntimeHeader(b []byte) (RuntimeHeader, error) {
	if len(b) < HeaderLength {
		return RuntimeHeader{}, errors.New("buffer too short for runtime header")
	}
	h := RuntimeHeader{
		Magic:      binary.BigEndian.Uint32(b[0:4]),
		Length:     binary.BigEndian.Uint32(b[4:8]),
		HeaderSum:  binary.BigEndian.Uint32(b[8:12]),
		PayloadSum: binary.BigEndian.Uint32(b[12:16]),
		Reserved:   binary.BigEndian.Uint32(b[16:20]),
	}
	if h.Magic != HeaderMagic {
		return h, fmt.Errorf("invalid header magic: 0x%08x (expected 0x%08x)", h.Magic, HeaderMagic)
	}
	if h.Reserved != HeaderReserved {
		return h, fmt.Errorf("invalid header reserved: 0x%08x (expected 0x%08x)", h.Reserved, HeaderReserved)
	}
	return h, nil
}

// ImageInfo holds metadata extracted from a firmware image via content inspection.
type ImageInfo struct {
	Path               string
	Size               int
	ActiveFlashSize    int // e.g., 0x200000 when upper 2MB of a 4MB dump is 0xFF
	Kind               ImageKind
	Header             *RuntimeHeader
	ComputedHeaderSum  uint32
	ComputedPayloadSum uint32
	ChecksumValid      bool
	OTPAlgo            OTPAlgo
	ExpectedChipID     uint32
	SerialBaud         int
	SerialIRQDrivenTX  bool // true when firmware uses TI-driven VecSerial TX interrupts (e.g. RTLPlayground)
	SerialPassword     string
	MAC                net.HardwareAddr
	MACOffset          int // flash byte offset of MAC (0 if image has no flash MAC slot)
	IP                 net.IP
	WebDumbMode        *[2]byte
	BoardName          string  // optional board name from RTLPlayground struct machine
	BoardPortMap       []uint8 // optional 1-based front-to-chip port map from RTLPlayground struct machine
}

// LoadReadOnly reads a firmware file into memory and returns it with its parsed ImageInfo.
// The underlying file is never modified.
func LoadReadOnly(path string) ([]byte, ImageInfo, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, ImageInfo{}, err
	}
	info, err := Inspect(data, path)
	return data, info, err
}

// Inspect analyzes an in-memory firmware image using strictly content-based signatures.
func Inspect(data []byte, path string) (ImageInfo, error) {
	info := ImageInfo{
		Path:            path,
		Size:            len(data),
		ActiveFlashSize: len(data),
	}
	if len(data) < HeaderLength {
		return info, errors.New("image too small")
	}

	le16 := binary.LittleEndian.Uint16(data[:2])
	switch le16 {
	case 0x4000:
		if len(data) >= FullPayloadBlock3Offset+HeaderLength {
			if h, err := ParseRuntimeHeader(data[FullPayloadBlock3Offset : FullPayloadBlock3Offset+HeaderLength]); err == nil {
				info.Kind = ImageKindFullManaged
				info.Header = new(h)
			}
		}
		if info.Kind == ImageKindUnknown {
			if isRTLPlayground(data) {
				info.Kind = ImageKindFullRTLPlayground
			} else {
				info.Kind = ImageKindFullUnmanaged
			}
		}
	case 0x3412:
		h, err := ParseRuntimeHeader(data[:HeaderLength])
		if err != nil {
			return info, err
		}
		if int(h.Length)+HeaderLength != len(data) {
			return info, fmt.Errorf("update header length %d + %d != file size %d", h.Length, HeaderLength, len(data))
		}
		info.Kind = ImageKindUpdate
		info.Header = new(h)
	default:
		return info, fmt.Errorf("unrecognized image magic 0x%04x", le16)
	}

	// Check if a 4MB image has an entirely erased (0xFF) upper 2MB (like SWTG115AS-v2.bin).
	if len(data) == 0x400000 && !slices.ContainsFunc(data[0x200000:], func(b byte) bool { return b != 0xff }) {
		info.ActiveFlashSize = 0x200000
	}

	// Verify checksums for Managed Full / Update images.
	if info.Header != nil {
		payloadSum, err := calcPayloadSum(data, info.Kind, info.Header.Length)
		if err != nil {
			return info, err
		}
		info.ComputedPayloadSum = payloadSum
		hCopy := *info.Header
		hCopy.PayloadSum = payloadSum
		info.ComputedHeaderSum = hCopy.CalcHeaderSum()
		info.ChecksumValid = (info.Header.PayloadSum == info.ComputedPayloadSum) &&
			(info.Header.HeaderSum == info.Header.CalcHeaderSum())
	}

	// Detect OTP algorithm and per-kind metadata in a single dispatch.
	info.OTPAlgo = detectOTPAlgo(data)
	switch info.Kind {
	case ImageKindFullRTLPlayground:
		info.SerialBaud = 115200
		info.SerialIRQDrivenTX = true
		info.IP = detectRTLPlaygroundIP(data)
		if name, chipID, portMap, macOff, ok := parseRTLPlaygroundMachine(data); ok {
			info.BoardName = name
			info.ExpectedChipID = chipID
			info.BoardPortMap = portMap
			if macOff != 0 && int(macOff)+6 <= len(data) {
				info.MACOffset = int(macOff)
				if mac := data[macOff : macOff+6]; isValidUnicastMAC(mac) {
					info.MAC = bytes.Clone(mac)
				}
			}
		} else {
			info.ExpectedChipID = detectRTLPlaygroundChipID(data)
		}

	case ImageKindFullUnmanaged:
		info.ExpectedChipID = detectExpectedChipID(data)
		info.SerialBaud = 9600
		info.IP = detectDefaultIP(data)

	case ImageKindFullManaged:
		info.ExpectedChipID = detectExpectedChipID(data)
		info.SerialBaud = 57600
		info.SerialPassword = detectSerialPassword(data)
		info.IP = detectDefaultIP(data)
		if len(data) >= ConfigWebDumbOffset+2 {
			info.MACOffset = ConfigMACOffset
			info.MAC = bytes.Clone(data[ConfigMACOffset : ConfigMACOffset+6])
			info.WebDumbMode = new([2]byte{data[ConfigWebDumbOffset], data[ConfigWebDumbOffset+1]})
			if len(data) >= ConfigUserIPOffset+4 &&
				binary.BigEndian.Uint32(data[ConfigUserOffset:ConfigUserOffset+4]) == ConfigMagic &&
				data[ConfigUserIPOffset] != 0x00 && data[ConfigUserIPOffset] != 0xFF {
				info.IP = net.IPv4(
					data[ConfigUserIPOffset],
					data[ConfigUserIPOffset+1],
					data[ConfigUserIPOffset+2],
					data[ConfigUserIPOffset+3],
				)
			}
		}

	default: // ImageKindUpdate
		info.ExpectedChipID = detectExpectedChipID(data)
		info.SerialBaud = 57600
		info.SerialPassword = detectSerialPassword(data)
		info.IP = detectDefaultIP(data)
	}

	return info, nil
}

// PatchMAC overwrites the 6-byte switch MAC address at ConfigMACOffset in a full flash image.
func PatchMAC(data []byte, mac net.HardwareAddr) error {
	return PatchMACAt(data, ConfigMACOffset, mac)
}

// PatchMACAt overwrites the 6-byte switch MAC address at offset in a flash image.
func PatchMACAt(data []byte, offset int, mac net.HardwareAddr) error {
	if len(mac) != 6 {
		return fmt.Errorf("invalid MAC %q: must be 6 bytes", mac)
	}
	if !isValidUnicastMAC(mac) {
		return fmt.Errorf("invalid MAC %s: must be a non-zero unicast address", mac)
	}
	if offset < 0 || offset+6 > len(data) {
		return fmt.Errorf("image too small (%d bytes) for MAC config at 0x%x", len(data), offset)
	}
	copy(data[offset:offset+6], mac)
	return nil
}

func isValidUnicastMAC(mac []byte) bool {
	return len(mac) == 6 && mac[0]&1 == 0 && !bytes.Equal(mac, make([]byte, 6))
}

func detectDefaultIP(data []byte) net.IP {
	// 1. Search for compiled-in default sys_config struct: magic 0x23792379 followed by dhcp=0x00 and 4-byte IPv4.
	magic := []byte{0x23, 0x79, 0x23, 0x79, 0x00}
	search := data
	if len(search) > ConfigMACOffset {
		search = search[:ConfigMACOffset]
	}
	for rem := search; len(rem) >= 9; {
		idx := bytes.Index(rem, magic)
		if idx < 0 || idx+9 > len(rem) {
			break
		}
		ip := rem[idx+5 : idx+9]
		if ip[0] != 0 && ip[0] != 0xFF && !bytes.Equal(ip, []byte("RTL8")) {
			return net.IPv4(ip[0], ip[1], ip[2], ip[3])
		}
		rem = rem[idx+len(magic):]
	}
	// 2. Search for Keil C51 MOVX @DPTR sequence initializing 192.168.x.y:
	// 74 c0 f0 a3 74 a8 f0 a3 74 <b2> f0 a3 74 <b3> f0
	movxPat := []byte{0x74, 0xc0, 0xf0, 0xa3, 0x74, 0xa8, 0xf0, 0xa3}
	if idx := bytes.Index(search, movxPat); idx >= 0 && idx+15 <= len(search) {
		rest := search[idx+8:]
		if rest[0] == 0x74 && rest[2] == 0xf0 && rest[3] == 0xa3 && rest[4] == 0x74 && rest[6] == 0xf0 {
			return net.IPv4(192, 168, rest[1], rest[5])
		}
	}
	return net.IPv4(192, 168, 2, 1)
}

func isRTLPlayground(data []byte) bool {
	return bytes.Contains(data, []byte("A minimal prompt to explore the RTL8372")) ||
		(bytes.Contains(data, []byte("/information.json")) && bytes.Contains(data, []byte("Detecting CPU:")))
}

func detectRTLPlaygroundIP(data []byte) net.IP {
	for _, off := range []int{RTLPlaygroundConfigOffset, RTLPlaygroundDefaultConfigOffset} {
		if len(data) <= off {
			continue
		}
		end := min(len(data), off+RTLPlaygroundConfigLength)
		cfg := data[off:end]
		if nul := bytes.IndexAny(cfg, "\x00\xff"); nul >= 0 {
			cfg = cfg[:nul]
		}
		for line := range bytes.SplitSeq(cfg, []byte("\n")) {
			fields := bytes.Fields(line)
			if len(fields) >= 2 && bytes.Equal(fields[0], []byte("ip")) {
				if ip := net.ParseIP(string(fields[1])).To4(); ip != nil {
					return ip
				}
			}
		}
	}
	return net.IPv4(192, 168, 2, 2)
}

func detectRTLPlaygroundChipID(data []byte) uint32 {
	// v0_1_alpha 4c_2s sets nSFPPorts = 2 (MOV A,#2; MOVX @DPTR,A; MOV SFR_DATA_24..0,#0,0,0x55,0x55),
	// which is an RTL8372 4-copper + 2-SFP configuration.
	bank0 := data
	if len(bank0) > 0x4002 {
		bank0 = bank0[:0x4002]
	}
	if bytes.Contains(bank0, []byte{0x74, 0x02, 0xf0, 0x75, 0xa4, 0x00, 0x75, 0xa5, 0x00, 0x75, 0xa6, 0x55, 0x75, 0xa7, 0x55}) {
		return 0x83720000
	}
	return 0x83730000
}

const rtlPlaygroundMachineSize = 162 // full SDCC struct machine through mac_flash_offset, flash_sio, mdi_cfg

func validGPIOPin(p byte) bool {
	return p <= 63 || p == 0xFF
}

func validSDSSetting(b []byte) bool {
	if len(b) < 6 {
		return false
	}
	switch b[0] {
	case 0: // SDS_UNUSED
		return b[1] == 0 && b[2] == 0 && b[3] == 0 && b[4] == 0 && b[5] == 0
	case 1: // SDS_SFP: pin_detect, pin_los, pin_tx_disable, i2c, 1B union pad
		return validGPIOPin(b[1]) && validGPIOPin(b[2]) && validGPIOPin(b[3]) && b[5] == 0
	case 2: // SDS_EPHY: type (0..2), phy_addr (0..31), reset_pin, 2B __code pointer
		return b[1] <= 2 && b[2] <= 31 && validGPIOPin(b[3])
	case 3: // SDS_FIXED_LINK: mode, 4B union pad
		return b[2] == 0 && b[3] == 0 && b[4] == 0 && b[5] == 0
	default:
		return false
	}
}

// parseRTLPlaygroundMachine extracts board name, chip ID, front-to-chip port map, and validated
// mac_flash_offset from RTLPlayground's `__code const struct machine machine` placed in Bank 0 (HOME).
// Validates the full 162-byte descriptor layout (through mac_flash_offset, flash_sio, mdi_cfg) and requires
// a unique match across Bank 0; ambiguous or missing descriptors return ok=false so callers fall back safely.
func parseRTLPlaygroundMachine(data []byte) (name string, chipID uint32, portMap []uint8, macOffset uint32, ok bool) {
	if len(data) < 2+rtlPlaygroundMachineSize {
		return "", 0, nil, 0, false
	}
	bank0 := data[2:min(len(data), 0x4002)]
	var foundName string
	var foundChip uint32
	var foundMap []uint8
	var foundMACOff uint32
	matches := 0

	for i := 0; i+rtlPlaygroundMachineSize <= len(bank0); i++ {
		rec := bank0[i : i+rtlPlaygroundMachineSize]
		is8373 := rec[30]
		if is8373 > 1 {
			continue
		}
		if !validSDSSetting(rec[40:46]) || !validSDSSetting(rec[46:52]) {
			continue
		}
		if !validGPIOPin(rec[52]) || (rec[53]&0xC0) != 0 {
			continue
		}
		ledSetsOK := true
		for _, s := range rec[54:63] {
			if s > 3 {
				ledSetsOK = false
				break
			}
		}
		if !ledSetsOK {
			continue
		}
		if rec[127] > 1 {
			continue
		}
		if rec[127] == 0 && slices.ContainsFunc(rec[128:156], func(b byte) bool { return b != 0 }) {
			continue
		}
		macOff := binary.LittleEndian.Uint32(rec[156:160])
		if macOff != 0 && (macOff < 0x40000 || macOff >= 0x400000) {
			continue
		}
		if rec[160] > 1 { // flash_sio: 0 or 1
			continue
		}
		if rec[161] != 0 && (rec[161]&0xF0) != 0x10 { // mdi_cfg: 0 or MDI_CFG_SET (0x10..0x1F)
			continue
		}

		l2p := rec[31:40]
		if is8373 == 0 && (l2p[0] != 0xFF || l2p[1] != 0xFF || l2p[2] != 0xFF) {
			continue
		}
		var seen [10]bool
		var frontToChip [10]uint8
		maxFront := 0
		validCount := 0
		valid := true
		for chip, front := range l2p {
			if front == 0xFF {
				continue
			}
			if front < 1 || front > 9 || seen[front] {
				valid = false
				break
			}
			seen[front] = true
			frontToChip[front] = uint8(chip)
			validCount++
			if int(front) > maxFront {
				maxFront = int(front)
			}
		}
		if !valid || validCount != maxFront || validCount < 4 {
			continue
		}
		if is8373 == 1 && l2p[0] == 0xFF && l2p[1] == 0xFF && l2p[2] == 0xFF {
			continue
		}

		// Validate NUL-padded printable ASCII machine_name[30] starting with an alphanumeric character.
		rawName := rec[0:30]
		c0 := rawName[0]
		if !((c0 >= 'A' && c0 <= 'Z') || (c0 >= 'a' && c0 <= 'z') || (c0 >= '0' && c0 <= '9')) {
			continue
		}
		nulIdx := bytes.IndexByte(rawName, 0)
		if nulIdx < 3 {
			continue
		}
		nameOK := true
		for j, b := range rawName {
			if j < nulIdx {
				if b < 0x20 || b > 0x7E {
					nameOK = false
					break
				}
			} else if b != 0 {
				nameOK = false
				break
			}
		}
		if !nameOK {
			continue
		}

		matches++
		if matches > 1 {
			return "", 0, nil, 0, false
		}
		pm := make([]uint8, validCount)
		for f := 1; f <= validCount; f++ {
			pm[f-1] = frontToChip[f]
		}
		id := uint32(0x83720000)
		if is8373 == 1 {
			id = 0x83730000
		}
		foundName = string(rawName[:nulIdx])
		foundChip = id
		foundMap = pm
		foundMACOff = macOff
	}
	if matches != 1 {
		return "", 0, nil, 0, false
	}
	return foundName, foundChip, foundMap, foundMACOff, true
}

func detectOTPAlgo(data []byte) OTPAlgo {
	if bytes.Contains(data, v1LoKey) {
		return OTPAlgoV1
	}
	if bytes.Contains(data, sirivisionKey) {
		return OTPAlgoSirivision
	}
	// Look for Manipulate(state, 0x41) -> MOV B, #0x41; MUL AB (75 f0 41 a4)
	// and Manipulate(state, 0x29) -> MOV B, #0x29; MUL AB (75 f0 29 a4)
	if bytes.Contains(data, []byte{0x75, 0xf0, 0x41, 0xa4}) && bytes.Contains(data, []byte{0x75, 0xf0, 0x29, 0xa4}) {
		return OTPAlgoV2_1
	}
	return OTPAlgoNone
}

func detectExpectedChipID(data []byte) uint32 {
	// In SWTG124AS / SWTG115AS (RTL8372 builds), dal_rtl8373_switch_init compares (reg[0x0004] >> 16) == 0x8373
	// and immediately returns 0x0010 (RT_ERR_CHIP_NOT_FOUND):
	// e4 7f 73 7e 83 fd fc 90 8a be 12 .. .. c3 12 .. .. 70 04 fe 7f 10 22
	idx := bytes.Index(data, []byte{0xe4, 0x7f, 0x73, 0x7e, 0x83, 0xfd, 0xfc})
	if idx >= 0 && idx+24 <= len(data) {
		if bytes.Contains(data[idx:idx+24], []byte{0x70, 0x04, 0xfe, 0x7f, 0x10, 0x22}) {
			return 0x83720000
		}
	}
	// RTL8372 / RTL8372N builds initialize the valid front-port mask to 0x01F8 (chip ports 3..8):
	// MOV A,#0x01; MOVX @DPTR,A; INC DPTR; MOV A,#0xF8; MOVX @DPTR,A; CLR A; MOV R7,#0xF8; MOV R6,#0x01; MOV R5,A; MOV R4,A
	if bytes.Contains(data, []byte{0x74, 0x01, 0xf0, 0xa3, 0x74, 0xf8, 0xf0, 0xe4, 0x7f, 0xf8, 0x7e, 0x01, 0xfd, 0xfc}) {
		return 0x83720000
	}
	if bytes.Contains(data, []byte("init_8372N_QC")) {
		return 0x83720000
	}
	return 0x83730000
}

func detectSerialPassword(data []byte) string {
	switch {
	case bytes.Contains(data, []byte("Switch321\x00")):
		return "Switch321"
	case bytes.Contains(data, []byte("Hs2021cfgmg\x00")):
		return "Hs2021cfgmg"
	}
	// Check for 0x5A-XORed password "\x16\x22\x71\x68\x6a\x69\x6f\x7c\x3b\x29\x2a" -> "Lx+2035&asp"
	xorTarget := []byte{0x16, 0x22, 0x71, 0x68, 0x6a, 0x69, 0x6f, 0x7c, 0x3b, 0x29, 0x2a}
	if bytes.Contains(data, xorTarget) {
		out := make([]byte, len(xorTarget))
		for i, b := range xorTarget {
			out[i] = b ^ 0x5a
		}
		return string(out)
	}
	return ""
}

func calcPayloadSum(data []byte, kind ImageKind, headerLength uint32) (uint32, error) {
	b1Off := FullPayloadBlock1Offset
	b2Off := FullPayloadBlock2Offset
	b3Off := FullPayloadBlock3Offset
	if kind == ImageKindUpdate {
		b1Off = UpdatePayloadBlock1Offset
		b2Off = UpdatePayloadBlock2Offset
		b3Off = UpdatePayloadBlock3Offset
	}
	b3Len := int(headerLength) - (PayloadBlock1Length + PayloadBlock2Length + HeaderLength)
	if b3Len < 0 || b3Off+HeaderLength+b3Len > len(data) {
		return 0, fmt.Errorf("payload block 3 out of bounds (offset=0x%x, len=0x%x, size=0x%x)", b3Off, b3Len, len(data))
	}

	sum := sum8(data[b1Off : b1Off+PayloadBlock1Length])
	sum += sum8(data[b2Off : b2Off+PayloadBlock2Length])
	sum += 0xff * HeaderLength
	sum += sum8(data[b3Off+HeaderLength : b3Off+HeaderLength+b3Len])
	return sum, nil
}

// UpdateChecksum recalculates and updates the RuntimeHeader checksums on a cloned byte slice.
// It never mutates the input slice in place.
func UpdateChecksum(data []byte) ([]byte, RuntimeHeader, error) {
	out := bytes.Clone(data)
	info, err := Inspect(out, "")
	if err != nil {
		return nil, RuntimeHeader{}, err
	}
	if info.Header == nil {
		return nil, RuntimeHeader{}, errors.New("image does not contain a runtime header")
	}
	h := *info.Header
	h.PayloadSum = info.ComputedPayloadSum
	h.HeaderSum = h.CalcHeaderSum()
	enc := h.Encode()

	if info.Kind == ImageKindUpdate {
		copy(out[:HeaderLength], enc[:])
		copy(out[UpdatePayloadBlock3Offset:UpdatePayloadBlock3Offset+HeaderLength], enc[:])
	} else {
		copy(out[FullPayloadBlock3Offset:FullPayloadBlock3Offset+HeaderLength], enc[:])
	}
	return out, h, nil
}

// ExpandUpdateToFull converts a standalone Runtime Update image (ImageKindUpdate, starting with magic 0x12345678)
// into a bootable 2 MB Full Flash layout so rtl51 can boot vendor web-upgrade .bin files directly without a SPI dump.
func ExpandUpdateToFull(update []byte) ([]byte, ImageInfo, error) {
	info, err := Inspect(update, "")
	if err != nil {
		return nil, info, err
	}
	if info.Kind != ImageKindUpdate {
		return nil, info, errors.New("image is not a standalone update image")
	}

	if len(update) < UpdatePayloadBlock3Offset+HeaderLength {
		return nil, info, fmt.Errorf("update image too short for payload blocks: need at least 0x%x bytes, have 0x%x",
			UpdatePayloadBlock3Offset+HeaderLength, len(update))
	}
	b3Len := len(update) - UpdatePayloadBlock3Offset
	maxB3Len := ConfigMACOffset - FullPayloadBlock3Offset
	if b3Len > maxB3Len {
		return nil, info, fmt.Errorf("payload block 3 length 0x%x exceeds 0x%x available before the config region", b3Len, maxB3Len)
	}
	b3Hdr, err := ParseRuntimeHeader(update[UpdatePayloadBlock3Offset : UpdatePayloadBlock3Offset+HeaderLength])
	if err != nil {
		return nil, info, fmt.Errorf("invalid payload block 3 header at 0x%x: %w", UpdatePayloadBlock3Offset, err)
	}
	if b3Hdr.Length != info.Header.Length {
		return nil, info, fmt.Errorf("payload block 3 header length 0x%x does not match outer header length 0x%x",
			b3Hdr.Length, info.Header.Length)
	}

	full := bytes.Repeat([]byte{0xFF}, 0x200000)
	binary.LittleEndian.PutUint16(full[0:2], 0x4000)

	// Synthesize minimal vector forwarding stubs at CODE 0x0000..0x002B (Flash 0x000002..0x00002D)
	// that jump directly to the Runtime Kernel's vector table at CODE 0x1000..0x102B.
	for _, vec := range []byte{0x00, 0x03, 0x0B, 0x13, 0x1B, 0x23, 0x2B} {
		off := 2 + int(vec)
		full[off] = 0x02 // LJMP 0x10xx
		full[off+1] = 0x10
		full[off+2] = vec
	}

	// Place PayloadBlock1 (Runtime Common 0x1000..0x3FFD) at 0x001002.
	b1 := update[UpdatePayloadBlock1Offset : UpdatePayloadBlock1Offset+PayloadBlock1Length]
	copy(full[FullPayloadBlock1Offset:FullPayloadBlock1Offset+PayloadBlock1Length], b1)

	// Place PayloadBlock2 (Bank 3 0x4000..0x4FFF) at 0x01C000.
	b2 := update[UpdatePayloadBlock2Offset : UpdatePayloadBlock2Offset+PayloadBlock2Length]
	copy(full[FullPayloadBlock2Offset:FullPayloadBlock2Offset+PayloadBlock2Length], b2)

	// Place PayloadBlock3 (RuntimeHeader + Banked Code) at 0x01D000.
	b3 := update[UpdatePayloadBlock3Offset:]
	copy(full[FullPayloadBlock3Offset:FullPayloadBlock3Offset+len(b3)], b3)

	// Populate default MAC at 0x1FC000 and Hasivo factory PSE config (valid=1, bt_no=1, power_bank=100W) at 0x1FC028.
	copy(full[ConfigMACOffset:ConfigMACOffset+6], []byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF})
	copy(full[ConfigHSPSEOffset:ConfigHSPSEOffset+9], []byte{0x01, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x64})

	fullInfo, err := Inspect(full, info.Path)
	if err != nil {
		return nil, fullInfo, err
	}
	return full, fullInfo, nil
}
