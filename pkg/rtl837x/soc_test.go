package rtl837x

import (
	"bytes"
	"strings"
	"testing"

	"github.com/brennoo/rtl51/pkg/firmware"
)

func TestBootSWTG118ASV2(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	const dumpsRoot = "../../firmwares"
	cases := []struct {
		relPath    string
		wantPrompt string
		loginPass  string
		postLogin  string
	}{
		{
			relPath:    "SWTG118AS-v1.0-unmanaged.bin",
			wantPrompt: "RTL8371B start",
			loginPass:  "?\r",
			postLogin:  "RTL8371B:",
		},
		{
			relPath:    "SWTG118AS-v2.0.bin",
			wantPrompt: "Please input uboot password",
			loginPass:  "Switch321\r",
			postLogin:  "Login OK.",
		},
		{
			relPath:    "SWTG115AS-v2.0.bin",
			wantPrompt: "Please input uboot password",
			loginPass:  "Switch321\r",
			postLogin:  "Login OK.",
		},
		{
			relPath:    "SWTG018AS-A-v2.0.1.bin",
			wantPrompt: "Please input uboot password",
			loginPass:  "Lx+2035&asp\r",
			postLogin:  "Login OK.",
		},
		{
			relPath:    "HRRF_V200.2.5_ZX310S-4T2XH_0422.bin",
			wantPrompt: "Please input uboot password",
			loginPass:  "Lx+2035&asp\r",
			postLogin:  "Login OK.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.relPath, func(t *testing.T) {
			raw, info, err := firmware.LoadReadOnly(dumpsRoot + "/" + tc.relPath)
			if err != nil {
				t.Fatalf("LoadReadOnly failed: %v", err)
			}

			var serialLog bytes.Buffer
			soc, err := NewSoC(raw, info, &serialLog)
			if err != nil {
				t.Fatalf("NewSoC failed: %v", err)
			}

			const batch = 100_000
			var booted bool
			for range 1500 {
				soc.StepBatch(batch)
				out := serialLog.String()
				if strings.Contains(out, tc.wantPrompt) {
					booted = true
					break
				}
			}

			if !booted {
				t.Fatalf("did not reach %q (cycles=%d, PC=0x%04x, PSBANK=0x%02x)\nSerial output:\n%s",
					tc.wantPrompt, soc.CPU.Cycles, soc.CPU.PC, soc.CPU.RawSFR(0x96), serialLog.String())
			}

			if tc.loginPass != "" {
				// Run 300 more batches to ensure background polling loop doesn't print any errors (e.g. "Error in getting pvid")
				for range 300 {
					soc.StepBatch(batch)
				}
				if strings.Contains(serialLog.String(), "Error in getting pvid") {
					t.Fatalf("background loop printed pvid error:\n%s", serialLog.String())
				}

				soc.SendSerial([]byte(tc.loginPass))
				var loggedIn bool
				for range 200 {
					soc.StepBatch(batch)
					if strings.Contains(serialLog.String(), tc.postLogin) {
						loggedIn = true
						break
					}
				}
				if !loggedIn {
					t.Fatalf("did not reach %q after sending password\nSerial output:\n%s",
						tc.postLogin, serialLog.String())
				}
			}
			t.Logf("Boot & CLI verified (%d cycles):\n%s", soc.CPU.Cycles, serialLog.String())
		})
	}
}

func TestBootStandaloneUpdateImage(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	// Extract a standalone Web Update .bin image (ImageKindUpdate, magic 0x12345678) from SWTG118AS-v2.0.bin
	// and verify that NewSoC unpacks and boots it directly without needing a separate Loader image.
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
	for range 1200 {
		soc.StepBatch(100_000)
		if strings.Contains(serialLog.String(), "Please input uboot password") {
			return
		}
	}
	t.Fatalf("standalone update image did not boot:\n%s", serialLog.String())
}

func TestInspectSirivision(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	raw, info, err := firmware.LoadReadOnly("../../firmwares/S25G2109F-240710EN-U.bin")
	if err != nil {
		t.Skipf("S25G2109F-240710EN-U.bin not present: %v", err)
	}
	if info.OTPAlgo != firmware.OTPAlgoSirivision {
		t.Fatalf("expected OTPAlgoSirivision, got %v", info.OTPAlgo)
	}
	var serialLog bytes.Buffer
	soc, err := NewSoC(raw, info, &serialLog)
	if err != nil {
		t.Fatal(err)
	}
	var passed bool
	for range 2500 {
		soc.StepBatch(50_000)
		if strings.Contains(serialLog.String(), "calibrate Pass!") {
			passed = true
			break
		}
	}
	if !passed {
		t.Fatalf("did not pass Sirivision OTP calibration:\n%s", serialLog.String())
	}
	// Step a bit further to see post-calibration boot output
	for range 200 {
		soc.StepBatch(50_000)
	}
	t.Logf("Sirivision boot output:\n%s", serialLog.String())
}

func TestInspectHasivoPSE(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	raw, info, err := firmware.LoadReadOnly("../../firmwares/S600WP-4GT-2SX-SEV1.9.bin")
	if err != nil {
		t.Skipf("Hasivo firmware not present: %v", err)
	}
	var serialLog bytes.Buffer
	soc, err := NewSoC(raw, info, &serialLog)
	if err != nil {
		t.Fatal(err)
	}
	var booted bool
	for range 1500 {
		soc.StepBatch(50_000)
		if strings.Contains(serialLog.String(), "Please input uboot password") {
			booted = true
			break
		}
	}
	out := serialLog.String()
	if !booted {
		t.Fatalf("Hasivo did not finish booting:\n%s", out)
	}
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
	t.Logf("Hasivo PoE boot output:\n%s", out)
}

func TestBootProgramsVLAN1(t *testing.T) {
	if testing.Short() {
		t.Skip("boots firmware")
	}
	for _, tc := range []struct {
		fw   string
		want uint32
	}{
		{"SWTG118AS-v2.0.bin", 0x0207FFFF},
		{"SWTG018AS-A-v2.0.1.bin", 0x0207FFFF},
		{"S25G2109F-240710EN-U.bin", 0x0207FFFF},
		{"S600WP-4GT-2SX-SEV1.9.bin", 0x0207E3F8},
		{"SWTG115AS-v2.0.bin", 0x0207E3F8},
		{"HRRF_V200.2.5_ZX310S-4T2XH_0422.bin", 0x0207E3F8},
	} {
		t.Run(tc.fw, func(t *testing.T) {
			raw, info, err := firmware.LoadReadOnly("../../firmwares/" + tc.fw)
			if err != nil {
				t.Fatalf("LoadReadOnly failed: %v", err)
			}
			var serialLog bytes.Buffer
			soc, err := NewSoC(raw, info, &serialLog)
			if err != nil {
				t.Fatalf("NewSoC failed: %v", err)
			}
			var booted bool
			for range 2500 {
				soc.StepBatch(50_000)
				out := serialLog.String()
				if strings.Contains(out, "Please input uboot password") || strings.Contains(out, "calibrate Pass!") {
					booted = true
					break
				}
			}
			if !booted {
				t.Fatalf("did not boot:\n%s", serialLog.String())
			}
			for range 50 {
				soc.StepBatch(50_000)
			}
			if got := soc.ASIC.VLANTable[1]; got != tc.want {
				t.Fatalf("VLANTable[1] = 0x%08X, want 0x%08X", got, tc.want)
			}
		})
	}
}
