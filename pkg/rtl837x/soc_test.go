package rtl837x

import (
	"bytes"
	"encoding/binary"
	"net"
	"strings"
	"testing"

	"github.com/brennoo/rtl51/internal/testfw"
	"github.com/brennoo/rtl51/pkg/firmware"
	"github.com/brennoo/rtl51/pkg/mcs51"
)

const uBootPrompt = "Please input uboot password"

// bootUntil steps soc in batches of n cycles until the serial log contains want, failing after max batches.
func bootUntil(t *testing.T, soc *SoC, log *bytes.Buffer, want string, max, n int) {
	t.Helper()
	for range max {
		soc.StepBatch(n)
		if strings.Contains(log.String(), want) {
			return
		}
	}
	t.Fatalf("did not reach %q (cycles=%d, PC=0x%04x, PSBANK=0x%02x)\nSerial output:\n%s",
		want, soc.CPU.Cycles, soc.CPU.PC, soc.CPU.RawSFR(0x96), log.String())
}

// newFirmwareSoC loads path and returns a SoC logging serial output to the returned buffer.
func newFirmwareSoC(t *testing.T, path string) (*SoC, *bytes.Buffer) {
	t.Helper()
	testfw.Require(t, path)
	raw, info, err := firmware.LoadReadOnly(path)
	if err != nil {
		t.Fatalf("LoadReadOnly failed: %v", err)
	}
	var log bytes.Buffer
	soc, err := NewSoC(raw, info, &log)
	if err != nil {
		t.Fatalf("NewSoC failed: %v", err)
	}
	return soc, &log
}

// checkVLAN1 checks the member/untag set the firmware programmed for the default VLAN.
func checkVLAN1(t *testing.T, soc *SoC, want uint32) {
	t.Helper()
	if got := soc.ASIC.VLANTable[1]; got != want {
		t.Fatalf("VLANTable[1] = 0x%08X, want 0x%08X", got, want)
	}
}

func TestBootSWTG118ASV2(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	cases := []struct {
		relPath    string
		wantPrompt string
		loginPass  string
		postLogin  string
		wantVLAN1  uint32 // 0: not checked
	}{
		{
			relPath:    "SWTG118AS-v1.0-unmanaged.bin",
			wantPrompt: "RTL8371B start",
			loginPass:  "?\r",
			postLogin:  "RTL8371B:",
		},
		{
			relPath:    "SWTG024AS-v2-RTL8372N.bin",
			wantPrompt: "RTL8371B start",
			loginPass:  "?\r",
			postLogin:  "RTL8371B:",
		},
		{
			relPath:    "SWTG124AS-v1.9.bin",
			wantPrompt: uBootPrompt,
			loginPass:  "Switch321\r",
			postLogin:  "Login OK.",
		},
		{
			relPath:    "SWTG118AS-v2.0.bin",
			wantPrompt: uBootPrompt,
			loginPass:  "Switch321\r",
			postLogin:  "Login OK.",
			wantVLAN1:  0x0207FFFF,
		},
		{
			relPath:    "SWTG115AS-v2.0.bin",
			wantPrompt: uBootPrompt,
			loginPass:  "Switch321\r",
			postLogin:  "Login OK.",
			wantVLAN1:  0x0207E3F8,
		},
		{
			relPath:    "SWTG018AS-A-v2.0.1.bin",
			wantPrompt: uBootPrompt,
			loginPass:  "Lx+2035&asp\r",
			postLogin:  "Login OK.",
			wantVLAN1:  0x0207FFFF,
		},
		{
			relPath:    "HRRF_V1.9.1_ZX-SWTGW218AS_0425.bin",
			wantPrompt: uBootPrompt,
			loginPass:  "Switch321\r",
			postLogin:  "Login OK.",
		},
		{
			relPath:    "C6_RF_V1.9.1_ZX-SWTG124AS_0318.bin",
			wantPrompt: uBootPrompt,
			loginPass:  "Switch321\r",
			postLogin:  "Login OK.",
		},
		{
			relPath:    "RF_V1.9_HR-SWTGW124AS_0104.bin",
			wantPrompt: uBootPrompt,
			loginPass:  "Switch321\r",
			postLogin:  "Login OK.",
		},
		{
			relPath:    "HRRF_V200.2.5_ZX310S-4T2XH_0422.bin",
			wantPrompt: uBootPrompt,
			loginPass:  "Lx+2035&asp\r",
			postLogin:  "Login OK.",
			wantVLAN1:  0x0207E3F8,
		},
		{
			relPath:    "HRRF_V200.1.31_ZX310S-4T2XT_0202_en.bin",
			wantPrompt: uBootPrompt,
			loginPass:  "Lx+2035&asp\r",
			postLogin:  "Login OK.",
		},
		{
			relPath:    "Hasivo-PoE-e59d1282.bin",
			wantPrompt: uBootPrompt,
			loginPass:  "Hs2021cfgmg\r",
			postLogin:  "Login OK.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.relPath, func(t *testing.T) {
			soc, serialLog := newFirmwareSoC(t, "../../firmwares/"+tc.relPath)
			const batch = 100_000
			bootUntil(t, soc, serialLog, tc.wantPrompt, 1500, batch)
			if tc.loginPass == "" {
				return
			}
			// Run the background polling loop a while to make sure it prints no errors.
			for range 300 {
				soc.StepBatch(batch)
			}
			if strings.Contains(serialLog.String(), "Error in getting pvid") {
				t.Fatalf("background loop printed pvid error:\n%s", serialLog.String())
			}
			if strings.Contains(serialLog.String(), "Error CHIP_MODE") {
				t.Fatalf("boot printed CHIP_MODE error:\n%s", serialLog.String())
			}
			if tc.wantVLAN1 != 0 {
				checkVLAN1(t, soc, tc.wantVLAN1)
			}
			if tc.relPath == "SWTG118AS-v2.0.bin" || tc.relPath == "HRRF_V200.2.5_ZX310S-4T2XH_0422.bin" {
				// Confirm real vendor boot programmed PHY registers via SMI (including port 8 on 8+1 / 4+2XGT).
				if _, ok := soc.ASIC.PHYRegs[(4<<24)|(31<<16)|0xA610]; !ok {
					t.Fatalf("%s did not write copper PHY port 4 MMD 31 0xA610 via SMI", tc.relPath)
				}
			}
			soc.SendSerial([]byte(tc.loginPass))
			bootUntil(t, soc, serialLog, tc.postLogin, 200, batch)
		})
	}
}

func TestBootStandaloneUpdateImage(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	// Extract a standalone Web Update .bin image (ImageKindUpdate, magic 0x12345678) from SWTG118AS-v2.0.bin
	// and verify that NewSoC unpacks and boots it directly without needing a separate Loader image.
	testfw.Require(t, "../../firmwares/SWTG118AS-v2.0.bin")
	raw, info, err := firmware.LoadReadOnly("../../firmwares/SWTG118AS-v2.0.bin")
	if err != nil {
		t.Fatalf("LoadReadOnly failed: %v", err)
	}
	hdrBytes := raw[firmware.FullPayloadBlock3Offset : firmware.FullPayloadBlock3Offset+firmware.HeaderLength]
	b1 := raw[firmware.FullPayloadBlock1Offset : firmware.FullPayloadBlock1Offset+firmware.PayloadBlock1Length]
	b2 := raw[firmware.FullPayloadBlock2Offset : firmware.FullPayloadBlock2Offset+firmware.PayloadBlock2Length]
	b3Len := int(info.Header.Length) - (firmware.PayloadBlock1Length + firmware.PayloadBlock2Length)
	b3 := raw[firmware.FullPayloadBlock3Offset : firmware.FullPayloadBlock3Offset+b3Len]

	updateImg := make([]byte, 0, firmware.HeaderLength+len(b1)+len(b2)+len(b3))
	updateImg = append(updateImg, hdrBytes...)
	updateImg = append(updateImg, b1...)
	updateImg = append(updateImg, b2...)
	updateImg = append(updateImg, b3...)

	updInfo, err := firmware.Inspect(updateImg, "synthetic-update.bin")
	if err != nil || updInfo.Kind != firmware.ImageKindUpdate || !updInfo.ChecksumValid {
		t.Fatalf("Inspect(updateImg) = %+v, err=%v", updInfo, err)
	}

	var serialLog bytes.Buffer
	soc, err := NewSoC(updateImg, updInfo, &serialLog)
	if err != nil {
		t.Fatalf("NewSoC(updateImg) failed: %v", err)
	}
	bootUntil(t, soc, &serialLog, uBootPrompt, 1200, 100_000)
}

func TestInspectSirivision(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	soc, serialLog := newFirmwareSoC(t, "../../firmwares/S25G2109F-240710EN-U.bin")
	if soc.Info.OTPAlgo != firmware.OTPAlgoSirivision {
		t.Fatalf("expected OTPAlgoSirivision, got %v", soc.Info.OTPAlgo)
	}
	bootUntil(t, soc, serialLog, "calibrate Pass!", 2500, 50_000)
	for range 50 {
		soc.StepBatch(50_000)
	}
	checkVLAN1(t, soc, 0x0207FFFF)
}

func TestInspectHasivoPSE(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	soc, serialLog := newFirmwareSoC(t, "../../firmwares/Hasivo-PoE-e59d1282.bin")
	bootUntil(t, soc, serialLog, uBootPrompt, 1500, 50_000)
	out := serialLog.String()
	for _, want := range []string{
		"ChipID:0 POE_MSG_GET_DEV_ALIVE pse = 1",
		"ChipID:0 POE_MSG_GET_PORT_ENABLE pse = 1",
		"Detection result is 1",
		"haisi_pse_cfg.bt_no=1.",
		"haisi_pse_cfg.power_bank=100.",
		"sal_poe_config_restore()...OK",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in Hasivo serial output:\n%s", want, out)
		}
	}
	for range 50 {
		soc.StepBatch(50_000)
	}
	checkVLAN1(t, soc, 0x0207FFFF)
}

func TestSoCInterruptDrivenUARTTX(t *testing.T) {
	// Models RTLPlayground main's interrupt-driven UART TX:
	// - Clears TI, sets tx_buf_empty (IRAM 0x20 bit 0) = 1, enables ES=1 & EA=1.
	// - Sends "OK" by waiting for tx_buf_empty, clearing it, and writing SBUF.
	// - VecSerial ISR checks TI (SCON.1), clears TI, and sets tx_buf_empty = 1.
	var code [128]byte
	copy(code[0x0000:], []byte{0x02, 0x00, 0x30}) // LJMP 0x0030
	copy(code[mcs51.VecSerial:], []byte{
		0x30, 0x99, 0x04, // JNB TI (0x99), +4
		0xC2, 0x99, // CLR TI
		0xD2, 0x00, // SETB bit 0x00 (tx_buf_empty)
		0x32, // RETI
	})
	copy(code[0x0030:], []byte{
		0x75, mcs51.SFR_SCON, 0x50, // MOV SCON, #0x50 (TI=0, RI=0)
		0xD2, 0x00, // SETB tx_buf_empty
		0x75, mcs51.SFR_IE, 0x90, // MOV IE, #0x90 (EA=1, ES=1)
		// Send 'O'
		0x30, 0x00, 0xFD, // JNB tx_buf_empty, $
		0xC2, 0x00, // CLR tx_buf_empty
		0x75, mcs51.SFR_SBUF, 'O',
		// Send 'K'
		0x30, 0x00, 0xFD, // JNB tx_buf_empty, $
		0xC2, 0x00, // CLR tx_buf_empty
		0x75, mcs51.SFR_SBUF, 'K',
		// Wait for final TX completion then spin
		0x30, 0x00, 0xFD, // JNB tx_buf_empty, $
		0x80, 0xFE, // SJMP $
	})

	raw := bytes.Repeat([]byte{0xFF}, 0x80000)
	raw[0], raw[1] = 0x00, 0x40
	copy(raw[2:], code[:])
	var out bytes.Buffer
	soc, err := NewSoC(raw, firmware.ImageInfo{
		Kind:              firmware.ImageKindFullRTLPlayground,
		ExpectedChipID:    chip8373,
		SerialIRQDrivenTX: true,
	}, &out)
	if err != nil {
		t.Fatalf("NewSoC: %v", err)
	}
	soc.StepBatch(200)
	if got := out.String(); got != "OK" {
		t.Fatalf("serial output = %q, want %q (PC=0x%04X SCON=0x%02X)", got, "OK", soc.CPU.PC, soc.CPU.RawSFR(mcs51.SFR_SCON))
	}

	// Vendor firmware images keep polling-only TX: writing SBUF with EA=1, ES=1 must never trigger VecSerial.
	var vendorCode [128]byte
	copy(vendorCode[0x0000:], []byte{0x02, 0x00, 0x30})
	copy(vendorCode[mcs51.VecSerial:], []byte{
		0x05, 0x30, // INC 0x30 (must stay 0 for vendor TX)
		0x32, // RETI
	})
	copy(vendorCode[0x0030:], []byte{
		0x75, mcs51.SFR_IE, 0x90, // EA=1, ES=1
		0xC2, 0x99, // CLR TI (vendor SCON hook keeps TI=1)
		0x75, mcs51.SFR_SBUF, 'V',
		0x80, 0xFE, // SJMP $
	})
	vendorRaw := bytes.Repeat([]byte{0xFF}, 0x80000)
	vendorRaw[0], vendorRaw[1] = 0x00, 0x40
	copy(vendorRaw[2:], vendorCode[:])
	var vendorOut bytes.Buffer
	vendorSoC, err := NewSoC(vendorRaw, firmware.ImageInfo{Kind: firmware.ImageKindFullManaged, ExpectedChipID: chip8373}, &vendorOut)
	if err != nil {
		t.Fatalf("NewSoC(vendor): %v", err)
	}
	vendorSoC.StepBatch(100)
	if got := vendorOut.String(); got != "V" {
		t.Fatalf("vendor serial output = %q, want %q", got, "V")
	}
	if vendorSoC.CPU.IRAM[0x30] != 0 {
		t.Fatalf("vendor TX triggered VecSerial %d times, want 0", vendorSoC.CPU.IRAM[0x30])
	}
	if vendorSoC.CPU.RawSFR(mcs51.SFR_SCON)&0x02 == 0 {
		t.Fatal("vendor SCON.1 (TI) was cleared, want polling invariant preserved")
	}
}

func TestOverrideMACOnRTLPlayground(t *testing.T) {
	newMAC := net.HardwareAddr{0x02, 0x00, 0x00, 0x00, 0x00, 0x42}

	// Build a synthetic 512KB RTLPlayground image with a valid 162-byte struct machine.
	img := bytes.Repeat([]byte{0xFF}, 0x80000)
	img[0], img[1] = 0x00, 0x40
	copy(img[0x100:], []byte("A minimal prompt to explore the RTL8372"))
	const machOff = 0x2000
	clear(img[machOff : machOff+162])
	copy(img[machOff:machOff+30], "Test RTLP Board")
	img[machOff+30] = 0
	copy(img[machOff+31:machOff+40], []byte{0xFF, 0xFF, 0xFF, 6, 1, 2, 3, 4, 5})
	img[machOff+40] = 1
	img[machOff+41], img[machOff+42], img[machOff+43] = 36, 0xFF, 0xFF
	img[machOff+46] = 1
	img[machOff+47], img[machOff+48], img[machOff+49] = 38, 0xFF, 0xFF
	img[machOff+52] = 48

	// With mac_flash_offset == 0, OverrideMAC must fail explicitly instead of silently patching a wrong offset.
	infoNoMAC, err := firmware.Inspect(img, "no-mac.bin")
	if err != nil {
		t.Fatalf("Inspect(no-mac): %v", err)
	}
	if _, _, err := OverrideMAC(img, infoNoMAC, newMAC); err == nil {
		t.Fatal("OverrideMAC succeeded on RTLPlayground image with mac_flash_offset=0, want error")
	}

	// With mac_flash_offset inside the image, OverrideMAC patches that exact offset and Inspect reflects it.
	const customOff = 0x7FC00
	binary.LittleEndian.PutUint32(img[machOff+156:], customOff)
	infoWithMAC, err := firmware.Inspect(img, "with-mac.bin")
	if err != nil {
		t.Fatalf("Inspect(with-mac): %v", err)
	}
	patched, patchedInfo, err := OverrideMAC(img, infoWithMAC, newMAC)
	if err != nil {
		t.Fatalf("OverrideMAC(with-mac): %v", err)
	}
	if !bytes.Equal(patched[customOff:customOff+6], newMAC) || !bytes.Equal(patchedInfo.MAC, newMAC) {
		t.Fatalf("patched MAC at 0x%X = %x (info.MAC=%v), want %v", customOff, patched[customOff:customOff+6], patchedInfo.MAC, newMAC)
	}
}

func TestBootRTLPlayground(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	cases := []struct {
		relPath   string
		wantCPU   string
		wantVLAN1 uint32
	}{
		{
			relPath:   "rtlplayground_v0_1_alpha_4c_2s.bin",
			wantCPU:   "Detecting CPU: RTL8372",
			wantVLAN1: 0x0207E3F8,
		},
		{
			relPath:   "rtlplayground_v0_1_alpha_5_8c_1s.bin",
			wantCPU:   "Detecting CPU: RTL8373",
			wantVLAN1: 0x0207FFFF,
		},
	}
	for _, tc := range cases {
		t.Run(tc.relPath, func(t *testing.T) {
			soc, serialLog := newFirmwareSoC(t, "../../firmwares/"+tc.relPath)
			const batch = 250_000
			bootUntil(t, soc, serialLog, "\n> ", 1800, batch) // its boot delays are timer ticks: about 7 s of DW8051 cycles
			if !strings.Contains(serialLog.String(), tc.wantCPU) {
				t.Fatalf("missing %q in serial log:\n%s", tc.wantCPU, serialLog.String())
			}
			checkVLAN1(t, soc, tc.wantVLAN1)

			// Exercise serial CLI after reaching the prompt.
			before := serialLog.Len()
			soc.SendSerial([]byte("stat\r"))
			for range 100 {
				soc.StepBatch(batch)
				if strings.Contains(serialLog.String()[before:], "TxGood") {
					return
				}
			}
			t.Fatalf("serial 'stat' command did not print port table:\n%s", serialLog.String()[before:])
		})
	}
}
