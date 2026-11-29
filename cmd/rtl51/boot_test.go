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

	// Reject a -port tunnel on the same front port as -mgmt-port.
	if err := bootEmulator(soc, bootOptions{
		mgmtFrontPort: 1,
		portSpecs:     []string{"1=127.0.0.1:0"},
		maxCycles:     100,
	}); err == nil {
		t.Fatal("expected error when -port collides with -mgmt-port")
	}
}
