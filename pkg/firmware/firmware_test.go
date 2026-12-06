package firmware

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/brennoo/rtl51/internal/testfw"
)

func TestGenerateOTPVectors(t *testing.T) {
	// Test vector 1: encuid.py default UID "10093f30"
	// echo -n "10093f3010093f30" | openssl enc -nopad -aes-128-ecb -K $(printf '59494F4754fff00\0' | xxd -p) | xxd -l 8 -p
	otpV1, err := GenerateOTP(OTPAlgoV1_1, DefaultUIDV1)
	if err != nil {
		t.Fatalf("GenerateOTP(OTPAlgoV1_1) failed: %v", err)
	}
	if len(otpV1) != 16 {
		t.Fatalf("expected 16-byte ASCII hex OTP for V1, got %d", len(otpV1))
	}
	// Verify against README.md vector for 10093f30
	wantV1ASCII := "572dad0d4ff6c745"
	if string(otpV1) != wantV1ASCII {
		t.Errorf("OTPAlgoV1_1 mismatch: got %q, want %q", string(otpV1), wantV1ASCII)
	}

	// Test vector 2: encuid2 E6632C25A344B330 from SWTG118AS/README.md line 371:
	// > 8b6b188f4c89279608de84cc514a4cff2caab8223dac2ecbada0909e4698626e
	otpV2, err := GenerateOTP(OTPAlgoV2_1, DefaultUIDV2)
	if err != nil {
		t.Fatalf("GenerateOTP(OTPAlgoV2_1) failed: %v", err)
	}
	gotV2Hex := hex.EncodeToString(otpV2)
	wantV2Hex := "8b6b188f4c89279608de84cc514a4cff2caab8223dac2ecbada0909e4698626e"
	if gotV2Hex != wantV2Hex {
		t.Errorf("OTPAlgoV2_1 mismatch:\ngot:  %s\nwant: %s", gotV2Hex, wantV2Hex)
	}
}

func TestInspectAllFirmwares(t *testing.T) {
	const dumpsRoot = "../../firmwares"
	tests := []struct {
		relPath      string
		wantSize     int
		wantActive   int
		wantKind     ImageKind
		wantChecksum bool
		wantOTPAlgo  OTPAlgo
		wantChipID   uint32
		wantBaud     int
		wantPassword string
		wantIP       string
	}{
		{
			relPath:     "SWTG118AS-v1.0-unmanaged.bin",
			wantSize:    0x80000,
			wantActive:  0x80000,
			wantKind:    ImageKindFullUnmanaged,
			wantOTPAlgo: OTPAlgoNone,
			wantChipID:  0x83730000,
			wantBaud:    9600,
			wantIP:      "192.168.2.1",
		},
		{
			relPath:      "SWTG118AS-v2.0.bin",
			wantSize:     0x200000,
			wantActive:   0x200000,
			wantKind:     ImageKindFullManaged,
			wantChecksum: true,
			wantOTPAlgo:  OTPAlgoV1_1,
			wantChipID:   0x83730000,
			wantBaud:     57600,
			wantPassword: "Switch321",
			wantIP:       "10.10.1.34",
		},
		{
			relPath:      "SWTG115AS-v2.0.bin",
			wantSize:     0x400000,
			wantActive:   0x200000,
			wantKind:     ImageKindFullManaged,
			wantChecksum: true,
			wantOTPAlgo:  OTPAlgoV1_1,
			wantChipID:   0x83720000,
			wantBaud:     57600,
			wantPassword: "Switch321",
			wantIP:       "192.168.2.1",
		},
		{
			relPath:      "SWTG018AS-A-v2.0.1.bin",
			wantSize:     0x200000,
			wantActive:   0x200000,
			wantKind:     ImageKindFullManaged,
			wantChecksum: true,
			wantOTPAlgo:  OTPAlgoV2_1,
			wantChipID:   0x83730000,
			wantBaud:     57600,
			wantPassword: "Lx+2035&asp",
			wantIP:       "192.168.2.1",
		},
		{
			relPath:      "HRRF_V200.2.5_ZX310S-4T2XH_0422.bin",
			wantSize:     0x0EF5E8,
			wantActive:   0x0EF5E8,
			wantKind:     ImageKindUpdate,
			wantChecksum: true,
			wantOTPAlgo:  OTPAlgoV2_1,
			wantChipID:   0x83720000,
			wantBaud:     57600,
			wantPassword: "Lx+2035&asp",
			wantIP:       "192.168.2.1",
		},
		{
			relPath:      "S25G2109F-240710EN-U.bin",
			wantSize:     0x0CEEC0,
			wantActive:   0x0CEEC0,
			wantKind:     ImageKindUpdate,
			wantChecksum: true,
			wantOTPAlgo:  OTPAlgoV1_2,
			wantChipID:   0x83730000,
			wantBaud:     57600,
			wantIP:       "192.168.2.1",
		},
		{
			relPath:     "SWTG024AS-v2-RTL8372N.bin",
			wantSize:    0x80000,
			wantActive:  0x80000,
			wantKind:    ImageKindFullUnmanaged,
			wantOTPAlgo: OTPAlgoNone,
			wantChipID:  0x83720000,
			wantBaud:    9600,
			wantIP:      "192.168.2.1",
		},
		{
			relPath:      "Hasivo-PoE-e59d1282.bin",
			wantSize:     0x0E18B4,
			wantActive:   0x0E18B4,
			wantKind:     ImageKindUpdate,
			wantChecksum: true,
			wantOTPAlgo:  OTPAlgoV1_1,
			wantChipID:   0x83730000,
			wantBaud:     57600,
			wantPassword: "Hs2021cfgmg",
			wantIP:       "192.168.2.1",
		},
		{
			relPath:     "rtlplayground_v0_1_alpha_4c_2s.bin",
			wantSize:    0x80000,
			wantActive:  0x80000,
			wantKind:    ImageKindFullRTLPlayground,
			wantOTPAlgo: OTPAlgoNone,
			wantChipID:  0x83720000,
			wantBaud:    115200,
			wantIP:      "192.168.10.247",
		},
		{
			relPath:     "rtlplayground_v0_1_alpha_5_8c_1s.bin",
			wantSize:    0x80000,
			wantActive:  0x80000,
			wantKind:    ImageKindFullRTLPlayground,
			wantOTPAlgo: OTPAlgoNone,
			wantChipID:  0x83730000,
			wantBaud:    115200,
			wantIP:      "192.168.10.247",
		},
	}

	for _, tc := range tests {
		t.Run(tc.relPath, func(t *testing.T) {
			fullPath := filepath.Join(dumpsRoot, tc.relPath)
			testfw.Require(t, fullPath)
			_, info, err := LoadReadOnly(fullPath)
			if err != nil {
				t.Fatalf("LoadReadOnly(%q) error: %v", fullPath, err)
			}
			if info.Size != tc.wantSize {
				t.Errorf("Size = 0x%x, want 0x%x", info.Size, tc.wantSize)
			}
			if info.ActiveFlashSize != tc.wantActive {
				t.Errorf("ActiveFlashSize = 0x%x, want 0x%x", info.ActiveFlashSize, tc.wantActive)
			}
			if info.Kind != tc.wantKind {
				t.Errorf("Kind = %v, want %v", info.Kind, tc.wantKind)
			}
			if info.ChecksumValid != tc.wantChecksum {
				t.Errorf("ChecksumValid = %v, want %v (header=%+v, compPayload=0x%08x)", info.ChecksumValid, tc.wantChecksum, info.Header, info.ComputedPayloadSum)
			}
			if info.OTPAlgo != tc.wantOTPAlgo {
				t.Errorf("OTPAlgo = %v, want %v", info.OTPAlgo, tc.wantOTPAlgo)
			}
			if info.ExpectedChipID != tc.wantChipID {
				t.Errorf("ExpectedChipID = 0x%08X, want 0x%08X", info.ExpectedChipID, tc.wantChipID)
			}
			if info.SerialBaud != tc.wantBaud {
				t.Errorf("SerialBaud = %d, want %d", info.SerialBaud, tc.wantBaud)
			}
			if info.SerialPassword != tc.wantPassword {
				t.Errorf("SerialPassword = %q, want %q", info.SerialPassword, tc.wantPassword)
			}
			if gotIP := info.IP.String(); gotIP != tc.wantIP {
				t.Errorf("IP = %q, want %q", gotIP, tc.wantIP)
			}
		})
	}
}

func TestPatchMAC(t *testing.T) {
	path := filepath.Join("..", "..", "firmwares", "SWTG118AS-v2.0.bin")
	testfw.Require(t, path)
	raw, info, err := LoadReadOnly(path)
	if err != nil {
		t.Fatalf("LoadReadOnly: %v", err)
	}
	img := bytes.Clone(raw)

	wantMAC, _ := net.ParseMAC("02:00:00:00:00:02")
	if err := PatchMAC(img, wantMAC); err != nil {
		t.Fatalf("PatchMAC: %v", err)
	}

	got, err := Inspect(img, info.Path)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if !bytes.Equal(got.MAC, wantMAC) {
		t.Errorf("MAC = %s, want %s", got.MAC, wantMAC)
	}
	if !got.ChecksumValid {
		t.Error("patching MAC invalidated runtime checksum")
	}

	// Reject multicast and zero MACs.
	for _, bad := range []string{"01:00:5e:00:00:01", "ff:ff:ff:ff:ff:ff", "00:00:00:00:00:00"} {
		m, _ := net.ParseMAC(bad)
		if err := PatchMAC(img, m); err == nil {
			t.Errorf("PatchMAC(%s) succeeded, want error", bad)
		}
	}
}

func TestExpandUpdateToFullBounds(t *testing.T) {
	makeSyntheticUpdate := func(size int) []byte {
		data := bytes.Repeat([]byte{0xFF}, size)
		hdr := RuntimeHeader{
			Magic:    HeaderMagic,
			Length:   uint32(size - HeaderLength),
			Reserved: HeaderReserved,
		}.Encode()
		copy(data[:HeaderLength], hdr[:])
		if size >= UpdatePayloadBlock3Offset+HeaderLength {
			copy(data[UpdatePayloadBlock3Offset:UpdatePayloadBlock3Offset+HeaderLength], hdr[:])
		}
		return data
	}

	maxB3Len := ConfigMACOffset - FullPayloadBlock3Offset

	t.Run("largest fitting block 3", func(t *testing.T) {
		raw := makeSyntheticUpdate(UpdatePayloadBlock3Offset + maxB3Len)
		raw[len(raw)-1] = 0x5A
		update, _, err := UpdateChecksum(raw)
		if err != nil {
			t.Fatalf("UpdateChecksum: %v", err)
		}

		full, fullInfo, err := ExpandUpdateToFull(update)
		if err != nil {
			t.Fatalf("ExpandUpdateToFull rejected the largest fitting block 3: %v", err)
		}
		if len(full) != 0x200000 {
			t.Fatalf("expanded image length = 0x%x, want 0x200000", len(full))
		}
		if fullInfo.Kind != ImageKindFullManaged {
			t.Fatalf("expanded Kind = %v, want %v", fullInfo.Kind, ImageKindFullManaged)
		}
		if !fullInfo.ChecksumValid {
			t.Fatal("expanded image checksum is invalid")
		}
		if full[ConfigMACOffset-1] != 0x5A {
			t.Fatalf("byte before ConfigMACOffset = 0x%02x, want sentinel 0x5a", full[ConfigMACOffset-1])
		}
		wantMAC := []byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF}
		if !bytes.Equal(full[ConfigMACOffset:ConfigMACOffset+6], wantMAC) {
			t.Fatalf("MAC region = %x, want %x", full[ConfigMACOffset:ConfigMACOffset+6], wantMAC)
		}
	})

	tests := []struct {
		name            string
		build           func() []byte
		wantErrContains string
	}{
		{
			name: "too short for block 3 header",
			build: func() []byte {
				return makeSyntheticUpdate(UpdatePayloadBlock3Offset + HeaderLength - 1)
			},
			wantErrContains: "payload block 3 out of bounds",
		},
		{
			name: "missing block 3 runtime header",
			build: func() []byte {
				u := makeSyntheticUpdate(UpdatePayloadBlock3Offset + HeaderLength + 16)
				clear(u[UpdatePayloadBlock3Offset : UpdatePayloadBlock3Offset+HeaderLength])
				return u
			},
			wantErrContains: "invalid payload block 3 header",
		},
		{
			name: "mismatched block 3 header length",
			build: func() []byte {
				u := makeSyntheticUpdate(UpdatePayloadBlock3Offset + HeaderLength + 16)
				badHdr := RuntimeHeader{
					Magic:    HeaderMagic,
					Length:   uint32(len(u) - HeaderLength + 4),
					Reserved: HeaderReserved,
				}.Encode()
				copy(u[UpdatePayloadBlock3Offset:UpdatePayloadBlock3Offset+HeaderLength], badHdr[:])
				return u
			},
			wantErrContains: "does not match outer header length",
		},
		{
			name: "one byte into config region",
			build: func() []byte {
				return makeSyntheticUpdate(UpdatePayloadBlock3Offset + maxB3Len + 1)
			},
			wantErrContains: "before the config region",
		},
		{
			name: "past 2 MB",
			build: func() []byte {
				return makeSyntheticUpdate(0x200000 + 1)
			},
			wantErrContains: "before the config region",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			update := tc.build()
			full, _, err := ExpandUpdateToFull(update)
			if err == nil {
				t.Fatalf("ExpandUpdateToFull accepted invalid update of 0x%x bytes", len(update))
			}
			if full != nil {
				t.Error("ExpandUpdateToFull returned a non-nil image with an error")
			}
			if !strings.Contains(err.Error(), tc.wantErrContains) {
				t.Fatalf("error %q does not contain %q", err, tc.wantErrContains)
			}
		})
	}
}

func TestInspectRTLPlaygroundMachineAndConfig(t *testing.T) {
	writeMachine := func(img []byte, off int, boardName string, is8373 byte, logToPhys [9]byte) {
		clear(img[off : off+rtlPlaygroundMachineSize])
		copy(img[off:off+30], boardName)
		img[off+30] = is8373
		copy(img[off+31:off+40], logToPhys[:])
		// sds_settings[0]: SDS_SFP (pin_detect=36, los=0xFF, tx_disable=0xFF, i2c=0, pad=0)
		img[off+40] = 1
		img[off+41] = 36
		img[off+42] = 0xFF
		img[off+43] = 0xFF
		// sds_settings[1]: SDS_SFP (pin_detect=38, los=0xFF, tx_disable=0xFF, i2c=0, pad=0)
		img[off+46] = 1
		img[off+47] = 38
		img[off+48] = 0xFF
		img[off+49] = 0xFF
		img[off+52] = 48   // reset_pin = GPIO48
		img[off+53] = 0x1B // high_leds (reserved bits 7:6 == 0)
		// port_led_set[9] all 0..3, led_mux_custom=0, led_mux[28] all 0
	}
	makeImage := func(boardName string, is8373 byte, logToPhys [9]byte, cfg, defaultCfg string) []byte {
		img := bytes.Repeat([]byte{0xFF}, 0x80000)
		img[0], img[1] = 0x00, 0x40
		copy(img[0x100:], []byte("A minimal prompt to explore the RTL8372"))
		writeMachine(img, 0x2000, boardName, is8373, logToPhys)
		if cfg != "" {
			copy(img[RTLPlaygroundConfigOffset:], cfg+"\x00")
		}
		if defaultCfg != "" {
			copy(img[RTLPlaygroundDefaultConfigOffset:], defaultCfg+"\x00")
		}
		return img
	}

	t.Run("rtl8372_with_user_config", func(t *testing.T) {
		img := makeImage("Horaco ZX-SWTG124AS", 0, [9]byte{0xFF, 0xFF, 0xFF, 6, 1, 2, 3, 4, 5}, "ip 10.20.30.40\ngw 10.20.30.1\n", "")
		info, err := Inspect(img, "synthetic-8372.bin")
		if err != nil {
			t.Fatalf("Inspect: %v", err)
		}
		if info.Kind != ImageKindFullRTLPlayground || info.SerialBaud != 115200 || info.ExpectedChipID != 0x83720000 {
			t.Fatalf("unexpected info: kind=%v baud=%d chip=0x%08X", info.Kind, info.SerialBaud, info.ExpectedChipID)
		}
		if info.BoardName != "Horaco ZX-SWTG124AS" {
			t.Errorf("BoardName = %q, want %q", info.BoardName, "Horaco ZX-SWTG124AS")
		}
		if want := []uint8{4, 5, 6, 7, 8, 3}; !slices.Equal(info.BoardPortMap, want) {
			t.Errorf("BoardPortMap = %v, want %v", info.BoardPortMap, want)
		}
		if got := info.IP.String(); got != "10.20.30.40" {
			t.Errorf("IP = %q, want 10.20.30.40", got)
		}
	})

	t.Run("rtl8373_fallback_to_default_config", func(t *testing.T) {
		img := makeImage("Ampcom WAM902", 1, [9]byte{1, 2, 3, 4, 5, 6, 7, 8, 9}, "", "ip 192.168.50.2\n")
		info, err := Inspect(img, "synthetic-8373.bin")
		if err != nil {
			t.Fatalf("Inspect: %v", err)
		}
		if info.ExpectedChipID != 0x83730000 || info.IP.String() != "192.168.50.2" {
			t.Fatalf("chip=0x%08X ip=%s, want 0x83730000 / 192.168.50.2", info.ExpectedChipID, info.IP)
		}
		if want := []uint8{0, 1, 2, 3, 4, 5, 6, 7, 8}; !slices.Equal(info.BoardPortMap, want) {
			t.Errorf("BoardPortMap = %v, want %v", info.BoardPortMap, want)
		}
	})

	t.Run("no_config_uses_compiled_default_ip", func(t *testing.T) {
		img := makeImage("Generic 8373", 1, [9]byte{1, 2, 3, 4, 5, 6, 7, 8, 9}, "", "")
		info, err := Inspect(img, "synthetic-default.bin")
		if err != nil {
			t.Fatalf("Inspect: %v", err)
		}
		if got := info.IP.String(); got != "192.168.2.2" {
			t.Errorf("IP = %q, want 192.168.2.2", got)
		}
	})

	t.Run("decoy_prefix_does_not_shadow_real_machine_struct", func(t *testing.T) {
		img := makeImage("Real Board 8372", 0, [9]byte{0xFF, 0xFF, 0xFF, 6, 1, 2, 3, 4, 5}, "", "")
		// Place a partial 41-byte decoy earlier in Bank 0 whose trailing fields (high_leds/port_led_set) are invalid.
		decoy := 0x0500
		clear(img[decoy : decoy+41])
		copy(img[decoy:decoy+30], "Decoy String")
		img[decoy+30] = 1
		copy(img[decoy+31:decoy+40], []byte{1, 2, 3, 4, 5, 6, 7, 8, 9})
		img[decoy+40] = 1
		info, err := Inspect(img, "decoy.bin")
		if err != nil {
			t.Fatalf("Inspect: %v", err)
		}
		if info.BoardName != "Real Board 8372" || info.ExpectedChipID != 0x83720000 {
			t.Fatalf("decoy shadowed real struct: board=%q chip=0x%08X", info.BoardName, info.ExpectedChipID)
		}
	})

	t.Run("ambiguous_machine_structs_fall_back", func(t *testing.T) {
		img := makeImage("First Board", 0, [9]byte{0xFF, 0xFF, 0xFF, 6, 1, 2, 3, 4, 5}, "", "")
		writeMachine(img, 0x3000, "Second Board", 1, [9]byte{1, 2, 3, 4, 5, 6, 7, 8, 9})
		info, err := Inspect(img, "ambiguous.bin")
		if err != nil {
			t.Fatalf("Inspect: %v", err)
		}
		if info.BoardName != "" || len(info.BoardPortMap) != 0 {
			t.Fatalf("ambiguous structs should fall back cleanly, got board=%q map=%v", info.BoardName, info.BoardPortMap)
		}
	})

	t.Run("mac_from_machine_offset_and_laa_unicast", func(t *testing.T) {
		// 512KB image with validated mac_flash_offset pointing inside the image (0x7FC00) and an LAA unicast MAC.
		img := makeImage("Hobby Board", 0, [9]byte{0xFF, 0xFF, 0xFF, 6, 1, 2, 3, 4, 5}, "", "")
		const customMACOff = 0x7FC00
		binary.LittleEndian.PutUint32(img[0x2000+156:], customMACOff)
		wantMAC := net.HardwareAddr{0x02, 0xAA, 0xBB, 0xCC, 0xDD, 0xEE}
		copy(img[customMACOff:customMACOff+6], wantMAC)

		info, err := Inspect(img, "custom-mac-offset.bin")
		if err != nil {
			t.Fatalf("Inspect: %v", err)
		}
		if info.MACOffset != customMACOff || !bytes.Equal(info.MAC, wantMAC) {
			t.Fatalf("MACOffset=0x%X MAC=%v, want 0x%X / %v", info.MACOffset, info.MAC, customMACOff, wantMAC)
		}
		if !info.SerialIRQDrivenTX {
			t.Fatal("SerialIRQDrivenTX = false, want true for RTLPlayground")
		}

		// mac_flash_offset == 0 must NOT silently fall back to vendor ConfigMACOffset, even on a 2MB dump.
		dump2M := bytes.Repeat([]byte{0xFF}, 0x200000)
		copy(dump2M, img)
		binary.LittleEndian.PutUint32(dump2M[0x2000+156:], 0)
		copy(dump2M[ConfigMACOffset:ConfigMACOffset+6], []byte{0x02, 0x11, 0x22, 0x33, 0x44, 0x55})
		infoZero, err := Inspect(dump2M, "dump-2m-zero-offset.bin")
		if err != nil {
			t.Fatalf("Inspect(2M zero offset): %v", err)
		}
		if infoZero.MACOffset != 0 || infoZero.MAC != nil {
			t.Fatalf("mac_flash_offset=0 should leave MAC unset, got offset=0x%X MAC=%v", infoZero.MACOffset, infoZero.MAC)
		}

		// Explicit mac_flash_offset == ConfigMACOffset on a 2MB dump extracts the MAC.
		binary.LittleEndian.PutUint32(dump2M[0x2000+156:], ConfigMACOffset)
		wantDumpMAC := net.HardwareAddr{0x02, 0x11, 0x22, 0x33, 0x44, 0x55}
		info2M, err := Inspect(dump2M, "dump-2m.bin")
		if err != nil {
			t.Fatalf("Inspect(2M): %v", err)
		}
		if info2M.MACOffset != ConfigMACOffset || !bytes.Equal(info2M.MAC, wantDumpMAC) {
			t.Fatalf("2M MACOffset=0x%X MAC=%v, want 0x%X / %v", info2M.MACOffset, info2M.MAC, ConfigMACOffset, wantDumpMAC)
		}

		// Invalid trailing struct fields (flash_sio > 1) reject the machine struct rather than trusting unvalidated bytes.
		badStruct := bytes.Clone(dump2M)
		badStruct[0x2000+160] = 0xFF
		infoBad, err := Inspect(badStruct, "bad-trailing.bin")
		if err != nil {
			t.Fatalf("Inspect(bad trailing): %v", err)
		}
		if infoBad.BoardName != "" || infoBad.MACOffset != 0 || infoBad.MAC != nil {
			t.Fatalf("invalid trailing struct fields should be rejected, got board=%q offset=0x%X MAC=%v",
				infoBad.BoardName, infoBad.MACOffset, infoBad.MAC)
		}

		// Multicast / blank / all-zero MACs are rejected.
		for _, bad := range [][]byte{
			{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF},
			{0x01, 0x00, 0x5E, 0x00, 0x00, 0x01},
			{0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
		} {
			copy(dump2M[ConfigMACOffset:ConfigMACOffset+6], bad)
			got, err := Inspect(dump2M, "bad-mac.bin")
			if err != nil {
				t.Fatalf("Inspect(bad MAC): %v", err)
			}
			if got.MAC != nil {
				t.Fatalf("bad MAC %x was accepted as %v", bad, got.MAC)
			}
		}
	})
}
