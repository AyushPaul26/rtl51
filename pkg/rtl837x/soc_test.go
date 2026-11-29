package rtl837x

import (
	"bytes"
	"strings"
	"testing"

	"github.com/brennoo/rtl51/internal/testfw"
	"github.com/brennoo/rtl51/pkg/firmware"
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
