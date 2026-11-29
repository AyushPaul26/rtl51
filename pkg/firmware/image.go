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
)

// ImageKind classifies an SWTG###AS binary image.
type ImageKind int

const (
	ImageKindUnknown ImageKind = iota
	ImageKindFullManaged
	ImageKindFullUnmanaged
	ImageKindUpdate
)

func (k ImageKind) String() string {
	switch k {
	case ImageKindFullManaged:
		return "full-managed"
	case ImageKindFullUnmanaged:
		return "full-unmanaged"
	case ImageKindUpdate:
		return "update"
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
	SerialPassword     string
	MAC                net.HardwareAddr
	IP                 net.IP
	WebDumbMode        [2]byte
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
			info.Kind = ImageKindFullUnmanaged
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

	// Detect OTP algorithm and expected Switchcore Chip ID (0x83730000 vs 0x83720000) by binary content signatures.
	info.OTPAlgo = detectOTPAlgo(data)
	info.ExpectedChipID = detectExpectedChipID(data)

	// Detect Serial Baudrate and Password by content signatures.
	if info.Kind == ImageKindFullUnmanaged {
		info.SerialBaud = 9600
	} else {
		info.SerialBaud = 57600
		info.SerialPassword = detectSerialPassword(data)
	}

	// Extract MAC, IP, and Web/Dumb mode if full managed image has config region.
	info.IP = detectDefaultIP(data)
	if info.Kind == ImageKindFullManaged && len(data) >= ConfigWebDumbOffset+2 {
		info.MAC = bytes.Clone(data[ConfigMACOffset : ConfigMACOffset+6])
		info.WebDumbMode = [2]byte{data[ConfigWebDumbOffset], data[ConfigWebDumbOffset+1]}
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

	return info, nil
}

// PatchMAC overwrites the 6-byte switch MAC address at ConfigMACOffset in a full flash image.
func PatchMAC(data []byte, mac net.HardwareAddr) error {
	if len(mac) != 6 {
		return fmt.Errorf("invalid MAC %q: must be 6 bytes", mac)
	}
	if mac[0]&1 != 0 || bytes.Equal(mac, make([]byte, 6)) {
		return fmt.Errorf("invalid MAC %s: must be a non-zero unicast address", mac)
	}
	if len(data) < ConfigMACOffset+6 {
		return fmt.Errorf("image too small (%d bytes) for MAC config at 0x%x", len(data), ConfigMACOffset)
	}
	copy(data[ConfigMACOffset:ConfigMACOffset+6], mac)
	return nil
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
	return full, fullInfo, err
}
