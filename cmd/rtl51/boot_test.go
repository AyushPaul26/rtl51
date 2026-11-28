package main

import (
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

	done := make(chan error, 1)
	go func() {
		done <- bootEmulator(soc, "127.0.0.1:0", "", 1_000_000)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("bootEmulator: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("bootEmulator did not return after reaching -max-cycles")
	}
}
