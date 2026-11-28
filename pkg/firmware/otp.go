package firmware

import (
	"crypto/aes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
)

// OTPAlgo identifies the SPI Flash Unique ID (0x4B) -> Security Register (0x48)
// encryption algorithm used by a firmware image.
type OTPAlgo int

const (
	OTPAlgoNone       OTPAlgo = iota // Unmanaged 512 KB firmware (no OTP check)
	OTPAlgoV1                        // FW <= v1.9.x: standard AES-128-ECB ("59494F4754fff00\x00"), 16B ASCII hex output
	OTPAlgoSirivision                // Sirivision S25G series: standard AES-128-ECB ("abcsr25g25439786"), 16B ASCII hex output
	OTPAlgoV2_1                      // FW v100.x/v200.x (algo 1): modified AES-128-ECB ("S@gi0PneW^#*T1Zb", shr=26, obf=true), 32B output
	OTPAlgoV2_2                      // FW v100.x/v200.x (algo 2): modified AES-128-ECB ("$Fl0R0kmKh1*Jkme", shr=0, obf=true), 32B output
)

func (a OTPAlgo) String() string {
	switch a {
	case OTPAlgoNone:
		return "none (unmanaged)"
	case OTPAlgoV1:
		return "v1 (AES-128-ECB NIST, key=59494F4754fff00)"
	case OTPAlgoSirivision:
		return "sirivision (AES-128-ECB NIST, key=abcsr25g25439786)"
	case OTPAlgoV2_1:
		return "v2-algo1 (modified AES-128-ECB, key=S@gi0PneW^#*T1Zb, shr=26)"
	case OTPAlgoV2_2:
		return "v2-algo2 (modified AES-128-ECB, key=$Fl0R0kmKh1*Jkme, shr=0)"
	default:
		return fmt.Sprintf("unknown(%d)", int(a))
	}
}

var (
	// DefaultUIDV1 is the default 8-byte SPI Flash Unique ID for FM25Q16A / W25Q16JV (v1.9.x).
	DefaultUIDV1 = [8]byte{0x10, 0x09, 0x3f, 0x30, 0x00, 0x00, 0x00, 0x00}
	// DefaultUIDV2 is the reference 8-byte SPI Flash Unique ID for v100.x/v200.x (from encuid2 README).
	DefaultUIDV2 = [8]byte{0xe6, 0x63, 0x2c, 0x25, 0xa3, 0x44, 0xb3, 0x30}

	v1LoKey       = []byte("59494F4754fff00\x00")
	v1UpKey       = []byte("59494F4754fff01\x00")
	sirivisionKey = []byte("abcsr25g25439786")
	v2Key1        = []byte("S@gi0PneW^#*T1Zb")
	v2Key2        = []byte("$Fl0R0kmKh1*Jkme")
)

// GenerateOTP calculates the Security Sector (command 0x48) payload bytes for a
// given 8-byte SPI Flash Unique ID (command 0x4B) and OTP algorithm.
func GenerateOTP(algo OTPAlgo, uid [8]byte) ([]byte, error) {
	switch algo {
	case OTPAlgoNone:
		return nil, nil
	case OTPAlgoV1:
		return generateOTPV1WithKey(uid, v1LoKey, false)
	case OTPAlgoSirivision:
		return generateOTPV1WithKey(uid, sirivisionKey, false)
	case OTPAlgoV2_1:
		return generateOTPV2(uid, v2Key1, 26, true), nil
	case OTPAlgoV2_2:
		return generateOTPV2(uid, v2Key2, 0, true), nil
	default:
		return nil, fmt.Errorf("unsupported OTP algorithm: %v", algo)
	}
}

// GenerateOTPV1Upper calculates the uppercase variant of OTPAlgoV1 (key 59494F4754fff01\x00).
func GenerateOTPV1Upper(uid [8]byte) ([]byte, error) {
	return generateOTPV1WithKey(uid, v1UpKey, true)
}

func generateOTPV1WithKey(uid [8]byte, key []byte, upper bool) ([]byte, error) {
	fmtStr := "%08x%08x"
	if upper {
		fmtStr = "%08X%08X"
	}
	u32 := binary.BigEndian.Uint32(uid[:4])
	pt := fmt.Appendf(nil, fmtStr, u32, u32)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	ct := make([]byte, aes.BlockSize)
	block.Encrypt(ct, pt)
	// encuid.py takes the first 8 encrypted bytes and formats them as 16 lowercase ASCII hex chars.
	out := make([]byte, 16)
	hex.Encode(out, ct[:8])
	return out, nil
}

func generateOTPV2(uid [8]byte, key []byte, shr uint, obf bool) []byte {
	const ptLen = 32
	u64 := binary.BigEndian.Uint64(uid[:])
	var seed []byte
	if shr > 0 {
		seed = fmt.Appendf(nil, "%08x", uint32(u64>>shr))
	} else {
		seed = fmt.Appendf(nil, "%016x", u64)
	}

	buf := make([]byte, ptLen)
	n := copy(buf, seed)
	for n < ptLen {
		chunk := min(ptLen-n, n)
		copy(buf[n:n+chunk], buf[:chunk])
		n += chunk
	}

	if obf {
		buf[0] = '@'
		buf[3] = '#'
		buf[7] = 'x'
		buf[9] = 'N'
		buf[11] = '?'
		buf[15] = 'a'
		buf[17] = '*'
		buf[20] = ')'
		buf[24] = 't'
		buf[26] = 'C'
		buf[29] = '?'
		buf[30] = 'P'
	}

	roundKeys := expandKey128(key)
	for off := 0; off < ptLen; off += 16 {
		swtgAES128EncryptBlock(buf[off:off+16], &roundKeys, !obf)
	}

	if !obf {
		return buf[:ptLen/2]
	}
	for i := range ptLen {
		buf[i] ^= byte(i % 16)
	}
	return buf
}

// Standard AES-128 S-Box and Rcon used by tiny-AES-c + swtg_nonsense.patch.
var aesSBox = [256]byte{
	0x63, 0x7c, 0x77, 0x7b, 0xf2, 0x6b, 0x6f, 0xc5, 0x30, 0x01, 0x67, 0x2b, 0xfe, 0xd7, 0xab, 0x76,
	0xca, 0x82, 0xc9, 0x7d, 0xfa, 0x59, 0x47, 0xf0, 0xad, 0xd4, 0xa2, 0xaf, 0x9c, 0xa4, 0x72, 0xc0,
	0xb7, 0xfd, 0x93, 0x26, 0x36, 0x3f, 0xf7, 0xcc, 0x34, 0xa5, 0xe5, 0xf1, 0x71, 0xd8, 0x31, 0x15,
	0x04, 0xc7, 0x23, 0xc3, 0x18, 0x96, 0x05, 0x9a, 0x07, 0x12, 0x80, 0xe2, 0xeb, 0x27, 0xb2, 0x75,
	0x09, 0x83, 0x2c, 0x1a, 0x1b, 0x6e, 0x5a, 0xa0, 0x52, 0x3b, 0xd6, 0xb3, 0x29, 0xe3, 0x2f, 0x84,
	0x53, 0xd1, 0x00, 0xed, 0x20, 0xfc, 0xb1, 0x5b, 0x6a, 0xcb, 0xbe, 0x39, 0x4a, 0x4c, 0x58, 0xcf,
	0xd0, 0xef, 0xaa, 0xfb, 0x43, 0x4d, 0x33, 0x85, 0x45, 0xf9, 0x02, 0x7f, 0x50, 0x3c, 0x9f, 0xa8,
	0x51, 0xa3, 0x40, 0x8f, 0x92, 0x9d, 0x38, 0xf5, 0xbc, 0xb6, 0xda, 0x21, 0x10, 0xff, 0xf3, 0xd2,
	0xcd, 0x0c, 0x13, 0xec, 0x5f, 0x97, 0x44, 0x17, 0xc4, 0xa7, 0x7e, 0x3d, 0x64, 0x5d, 0x19, 0x73,
	0x60, 0x81, 0x4f, 0xdc, 0x22, 0x2a, 0x90, 0x88, 0x46, 0xee, 0xb8, 0x14, 0xde, 0x5e, 0x0b, 0xdb,
	0xe0, 0x32, 0x3a, 0x0a, 0x49, 0x06, 0x24, 0x5c, 0xc2, 0xd3, 0xac, 0x62, 0x91, 0x95, 0xe4, 0x79,
	0xe7, 0xc8, 0x37, 0x6d, 0x8d, 0xd5, 0x4e, 0xa9, 0x6c, 0x56, 0xf4, 0xea, 0x65, 0x7a, 0xae, 0x08,
	0xba, 0x78, 0x25, 0x2e, 0x1c, 0xa6, 0xb4, 0xc6, 0xe8, 0xdd, 0x74, 0x1f, 0x4b, 0xbd, 0x8b, 0x8a,
	0x70, 0x3e, 0xb5, 0x66, 0x48, 0x03, 0xf6, 0x0e, 0x61, 0x35, 0x57, 0xb9, 0x86, 0xc1, 0x1d, 0x9e,
	0xe1, 0xf8, 0x98, 0x11, 0x69, 0xd9, 0x8e, 0x94, 0x9b, 0x1e, 0x87, 0xe9, 0xce, 0x55, 0x28, 0xdf,
	0x8c, 0xa1, 0x89, 0x0d, 0xbf, 0xe6, 0x42, 0x68, 0x41, 0x99, 0x2d, 0x0f, 0xb0, 0x54, 0xbb, 0x16,
}

var aesRcon = [11]byte{
	0x8d, 0x01, 0x02, 0x04, 0x08, 0x10, 0x20, 0x40, 0x80, 0x1b, 0x36,
}

func expandKey128(key []byte) [176]byte {
	var rk [176]byte
	copy(rk[:16], key[:16])
	for i := 4; i < 44; i++ {
		k := (i - 1) * 4
		t0, t1, t2, t3 := rk[k], rk[k+1], rk[k+2], rk[k+3]
		if i%4 == 0 {
			t0, t1, t2, t3 = aesSBox[t1]^aesRcon[i/4], aesSBox[t2], aesSBox[t3], aesSBox[t0]
		}
		j := i * 4
		p := (i - 4) * 4
		rk[j] = rk[p] ^ t0
		rk[j+1] = rk[p+1] ^ t1
		rk[j+2] = rk[p+2] ^ t2
		rk[j+3] = rk[p+3] ^ t3
	}
	return rk
}

func xtime(x byte) byte {
	return (x << 1) ^ (((x >> 7) & 1) * 0x1b)
}

func swtgAES128EncryptBlock(state []byte, rk *[176]byte, nist bool) {
	addRoundKey := func(round int) {
		base := round * 16
		for i := range 16 {
			state[i] ^= rk[base+i]
		}
	}
	subBytes := func() {
		for i := range 16 {
			state[i] = aesSBox[state[i]]
		}
	}
	shiftRows := func() {
		// Row 1: shift left 1
		state[1], state[5], state[9], state[13] = state[5], state[9], state[13], state[1]
		// Row 2: shift left 2
		state[2], state[6], state[10], state[14] = state[10], state[14], state[2], state[6]
		// Row 3: shift left 3
		state[3], state[7], state[11], state[15] = state[15], state[3], state[7], state[11]
	}
	manipulate := func(mult byte) {
		for i := range 16 {
			state[i] *= mult
		}
	}
	mixColumns := func() {
		for i := range 4 {
			col := i * 4
			t := state[col]
			tmp := state[col] ^ state[col+1] ^ state[col+2] ^ state[col+3]
			tm := state[col] ^ state[col+1]
			tm = xtime(tm)
			state[col] ^= tm ^ tmp

			tm = state[col+1] ^ state[col+2]
			tm = xtime(tm)
			state[col+1] ^= tm ^ tmp

			tm = state[col+2] ^ state[col+3]
			tm = xtime(tm)
			state[col+2] ^= tm ^ tmp

			tm = state[col+3] ^ t
			tm = xtime(tm)
			state[col+3] ^= tm ^ tmp
		}
	}

	addRoundKey(0)
	for round := 1; ; round++ {
		subBytes()
		shiftRows()
		if round == 10 {
			break
		}
		if !nist {
			manipulate(0x41)
		}
		mixColumns()
		addRoundKey(round)
	}
	addRoundKey(10)
	if !nist {
		manipulate(0x29)
	}
}
