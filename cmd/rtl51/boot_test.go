package main

import (
	"encoding/binary"
	"os"
	"testing"
	"time"

	"github.com/brennoo/rtl51/pkg/firmware"
	"github.com/brennoo/rtl51/pkg/rtl837x"
)

func TestBootEmulatorReturnsAtMaxCycles(t *testing.T) {
	// Minimal image running "SJMP $".
	raw := make([]byte, 0x80000)
	for i := range raw {
		raw[i] = 0xFF
	}
	raw[0], raw[1] = 0x00, 0x40
	copy(raw[2:], []byte{0x80, 0xFE})
	soc, err := rtl837x.NewSoC(raw, firmware.ImageInfo{Kind: firmware.ImageKindFullUnmanaged}, nil)
	if err != nil {
		t.Fatalf("NewSoC: %v", err)
	}

	pcapPath := t.TempDir() + "/capture.pcapng"
	done := make(chan error, 1)
	go func() {
		done <- bootEmulator(soc, bootOptions{
			httpAddr:  "127.0.0.1:0",
			maxCycles: 1_000_000,
			pcapPath:  pcapPath,
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("bootEmulator: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("bootEmulator did not return after reaching -max-cycles")
	}

	raw, err = os.ReadFile(pcapPath)
	if err != nil {
		t.Fatalf("read pcap: %v", err)
	}
	if len(raw) < 28 || binary.LittleEndian.Uint32(raw) != 0x0A0D0D0A {
		t.Fatal("pcap missing SHB")
	}
	var idbs int
	for off := 0; off+8 <= len(raw); {
		blen := int(binary.LittleEndian.Uint32(raw[off+4:]))
		if blen < 12 || off+blen > len(raw) {
			t.Fatalf("invalid pcap block len %d at %d", blen, off)
		}
		if binary.LittleEndian.Uint32(raw[off:]) == 1 {
			idbs++
		}
		off += blen
	}
	if idbs != rtl837x.CPUPort+1 {
		t.Fatalf("pcap IDBs = %d, want %d", idbs, rtl837x.CPUPort+1)
	}

	// Verify -port with simulated link speed applies the configured speed to the attached port.
	img := make([]byte, 0x80000)
	for i := range img {
		img[i] = 0xFF
	}
	img[0], img[1] = 0x00, 0x40
	copy(img[2:], []byte{0x80, 0xFE})
	soc2, err := rtl837x.NewSoC(img, firmware.ImageInfo{Kind: firmware.ImageKindFullUnmanaged}, nil)
	if err != nil {
		t.Fatalf("NewSoC: %v", err)
	}
	if err := bootEmulator(soc2, bootOptions{
		mgmtFrontPort: 1,
		portSpecs:     []string{"2=127.0.0.1:0,speed=1G"},
		maxCycles:     100,
	}); err != nil {
		t.Fatalf("bootEmulator with -port speed: %v", err)
	}
	// After bootEmulator returns, its deferred link.Close() detached port 2, so re-attaching
	// chip port 1 should still reflect the configured 1000M simulated link speed.
	chip2, _ := soc2.Board.ChipPort(2)
	soc2.Attach(chip2)
	if got := (soc2.Reg(rtl837x.RegLinks) >> (4 * chip2)) & 0xF; got != 0x2 {
		t.Fatalf("port 2 speed nibble = 0x%X, want 0x2 (1000M)", got)
	}

	// Reject a -port tunnel on the same front port as -mgmt-port.
	if err := bootEmulator(soc, bootOptions{
		mgmtFrontPort: 1,
		portSpecs:     []string{"1=127.0.0.1:0"},
		maxCycles:     100,
	}); err == nil {
		t.Fatal("expected error when -port collides with -mgmt-port")
	}
}

func TestBatchDurationIsEmulatedTime(t *testing.T) {
	if got := batchDuration(rtl837x.CyclesPerSecond); got != time.Second {
		t.Fatalf("one emulated second of cycles = %v, want 1s", got)
	}
	if got := batchDuration(rtl837x.CyclesPerSecond / 4); got != 250*time.Millisecond {
		t.Fatalf("a quarter second of cycles = %v, want 250ms", got)
	}
}
