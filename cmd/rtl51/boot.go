package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/brennoo/rtl51/pkg/netbridge"
	"github.com/brennoo/rtl51/pkg/rtl837x"
)

func bootEmulator(soc *rtl837x.SoC, httpAddr, writeFlashPath string, maxCycles uint64) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	bridge, err := netbridge.NewBridge(soc)
	if err != nil {
		return fmt.Errorf("failed to initialize network bridge: %w", err)
	}
	defer bridge.Close()

	if httpAddr != "" {
		ln, err := bridge.StartTCPProxy(ctx, httpAddr, 80)
		if err != nil {
			return fmt.Errorf("failed to listen on %s: %w", httpAddr, err)
		}
		fmt.Fprintf(os.Stderr, "[rtl51] Forwarding http://%s -> switch %s:80 (chip=0x%08X, otp=%s)\n",
			ln.Addr().String(), bridge.SwitchIP(), soc.Info.ExpectedChipID, soc.Info.OTPAlgo)
	}

	// Read stdin lines and forward to emulated UART RX. A blocked Read can't be interrupted,
	// so this goroutine outlives bootEmulator until the next input or process exit.
	go func() {
		reader := bufio.NewReader(os.Stdin)
		buf := make([]byte, 64)
		for {
			n, err := reader.Read(buf)
			if ctx.Err() != nil {
				return
			}
			if n > 0 {
				for _, b := range buf[:n] {
					if b == '\n' {
						soc.SendSerial([]byte{'\r'})
					} else {
						soc.SendSerial([]byte{b})
					}
				}
			}
			if err != nil {
				return
			}
		}
	}()

	const stepChunk = 25_000
	const fastBootCycles = 130_000_000
	for {
		select {
		case <-ctx.Done():
			goto done
		default:
		}

		if soc.CPU.Cycles < fastBootCycles {
			soc.StepBatch(100_000)
			if maxCycles > 0 && soc.CPU.Cycles >= maxCycles {
				break
			}
			continue
		}

		soc.StepBatch(stepChunk)
		if maxCycles > 0 && soc.CPU.Cycles >= maxCycles {
			break
		}
		// Yield briefly when idle after initial boot so CPU usage stays reasonable while maintaining fast HTTP/CLI response.
		time.Sleep(50 * time.Microsecond)
	}

done:
	if writeFlashPath != "" {
		if err := os.WriteFile(writeFlashPath, soc.Flash.Data, 0o644); err != nil {
			return fmt.Errorf("failed to write flash image to %s: %w", writeFlashPath, err)
		}
		fmt.Fprintf(os.Stderr, "\n[rtl51] Persisted flash image to %s\n", writeFlashPath)
	}
	return nil
}
