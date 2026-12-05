package main

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/brennoo/rtl51/pkg/netbridge"
	"github.com/brennoo/rtl51/pkg/rtl837x"
)

type bootOptions struct {
	httpAddr       string
	writeFlashPath string
	maxCycles      uint64
	pcapPath       string
	portMap        string
	mgmtFrontPort  int
	portSpecs      []string
	turbo          bool
	fastBootCycles uint64              // 0 uses defaultFastBootCycles
	sleep          func(time.Duration) // nil uses time.Sleep
	now            func() time.Time    // nil uses time.Now
}

func bootEmulator(soc *rtl837x.SoC, opts bootOptions) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return bootEmulatorWithContext(ctx, soc, opts)
}

func bootEmulatorWithContext(ctx context.Context, soc *rtl837x.SoC, opts bootOptions) error {

	if opts.portMap != "" {
		board, err := rtl837x.ParsePortMap(opts.portMap, soc.ASIC.Regs[rtl837x.RegModelNameInfo])
		if err != nil {
			return fmt.Errorf("invalid -portmap: %w", err)
		}
		soc.SetBoard(board)
	}

	mgmtFront := opts.mgmtFrontPort
	if mgmtFront == 0 {
		mgmtFront = 1
	}
	mgmtChip, ok := soc.Board.ChipPort(mgmtFront)
	if !ok {
		return fmt.Errorf("invalid -mgmt-port %d (board %s has %d front ports)", mgmtFront, soc.Board.Name, len(soc.Board.FrontToChip))
	}

	type resolvedTunnel struct {
		spec     netbridge.PortSpec
		chipPort uint8
	}
	var tunnels []resolvedTunnel
	seenFront := make(map[int]bool)
	for _, rawSpec := range opts.portSpecs {
		ps, err := netbridge.ParsePortSpec(rawSpec)
		if err != nil {
			return err
		}
		chipPort, ok := soc.Board.ChipPort(ps.FrontPort)
		if !ok {
			return fmt.Errorf("front port %d out of range for board %s (1..%d)", ps.FrontPort, soc.Board.Name, len(soc.Board.FrontToChip))
		}
		if ps.FrontPort == mgmtFront || chipPort == mgmtChip {
			return fmt.Errorf("front port %d (chip port %d) is already used as -mgmt-port", ps.FrontPort, chipPort)
		}
		if seenFront[ps.FrontPort] {
			return fmt.Errorf("duplicate -port for front port %d", ps.FrontPort)
		}
		seenFront[ps.FrontPort] = true
		tunnels = append(tunnels, resolvedTunnel{spec: ps, chipPort: chipPort})
	}

	if opts.pcapPath != "" {
		pcapSink, err := rtl837x.OpenPcap(opts.pcapPath, soc.Board)
		if err != nil {
			return fmt.Errorf("failed to open pcap %s: %w", opts.pcapPath, err)
		}
		soc.SetPcap(pcapSink)
		defer func() {
			soc.SetPcap(nil)
			_ = pcapSink.Close()
		}()
	}

	bridge, err := netbridge.NewBridgeOnPort(soc, mgmtChip)
	if err != nil {
		return fmt.Errorf("failed to initialize network bridge: %w", err)
	}
	defer bridge.Close()

	for _, t := range tunnels {
		link, err := netbridge.StartUDPLink(ctx, soc, t.chipPort, t.spec.BindAddr, t.spec.PeerAddr)
		if err != nil {
			return fmt.Errorf("failed to bind -port %d (%s): %w", t.spec.FrontPort, t.spec.BindAddr, err)
		}
		defer link.Close()
		if t.spec.Speed != rtl837x.SpeedAuto {
			soc.SetPortSpeed(t.chipPort, t.spec.Speed)
		}
		peer := t.spec.PeerAddr
		if peer == "" {
			peer = "<learned>"
		}
		speedInfo := ""
		if t.spec.Speed != rtl837x.SpeedAuto {
			speedInfo = ", speed=" + t.spec.Speed.String()
		}
		fmt.Fprintf(os.Stderr, "[rtl51] Port %d (chip %d) UDP %s (peer=%s%s)\n",
			t.spec.FrontPort, t.chipPort, link.Addr(), peer, speedInfo)
	}

	if opts.httpAddr != "" {
		ln, err := bridge.StartTCPProxy(ctx, opts.httpAddr, 80)
		if err != nil {
			return fmt.Errorf("failed to listen on %s: %w", opts.httpAddr, err)
		}
		swMAC := soc.SwitchMAC()
		fmt.Fprintf(os.Stderr, "[rtl51] Forwarding http://%s -> switch %s:80 (mac=%s, port %d/chip %d, chip=0x%08X, otp=%s)\n",
			ln.Addr(), bridge.SwitchIP(), net.HardwareAddr(swMAC[:]), mgmtFront, mgmtChip, soc.Info.ExpectedChipID, soc.Info.OTPAlgo)
	}

	// Read stdin lines and forward to emulated UART RX. A blocked Read can't be interrupted,
	// so this goroutine outlives bootEmulator until the next input or process exit.
	go func() {
		buf := make([]byte, 64)
		for {
			n, err := os.Stdin.Read(buf)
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
	const defaultFastBootCycles uint64 = 200_000_000 // vendor images reach their login prompt within 160M DW8051 cycles
	fastBootCycles := cmp.Or(opts.fastBootCycles, defaultFastBootCycles)
	sleep := opts.sleep
	if sleep == nil {
		sleep = time.Sleep
	}
	now := opts.now
	if now == nil {
		now = time.Now
	}
	// Idle emulation is paced to real time unless -turbo or -max-cycles asks for full speed. HTTP, serial
	// and front-port input lifts the pacing until inputBoost after the last of it.
	const inputBoost = 100 * time.Millisecond
	// A paced stretch that starts, or has fallen this far behind, paces from now instead of catching up.
	const maxPaceLag = 100 * time.Millisecond
	paced := !opts.turbo && opts.maxCycles == 0
	var boostUntil time.Time
	var due time.Time // when the wall clock catches up with the emulated clock
	for ctx.Err() == nil {
		if paced && (bridge.Busy() || soc.InputPending()) {
			boostUntil = now().Add(inputBoost)
		}
		boost := soc.CyclesSinceReset() < fastBootCycles || bridge.Busy() || now().Before(boostUntil)
		start, before := now(), soc.CPU.Cycles
		if boost {
			soc.StepBatch(100_000)
		} else {
			soc.StepBatch(stepChunk)
		}
		if opts.maxCycles > 0 && soc.CPU.Cycles >= opts.maxCycles {
			break
		}
		switch {
		case boost || soc.CyclesSinceReset() < fastBootCycles:
		case !paced:
			// Yield briefly when idle after initial boot so CPU usage stays reasonable while maintaining fast HTTP/CLI response.
			sleep(50 * time.Microsecond)
		default:
			// Sleep until the wall clock reaches the emulated time, waking at once for new input. The due
			// time runs on from the previous batch, so a sleep that overshot is made up by the next one.
			if start.Sub(due) > maxPaceLag {
				due = start
			}
			due = due.Add(batchDuration(soc.CPU.Cycles - before))
			for now().Before(due) && ctx.Err() == nil && !bridge.Busy() && !soc.InputPending() {
				sleep(100 * time.Microsecond)
			}
		}
	}

	if opts.writeFlashPath != "" {
		if err := os.WriteFile(opts.writeFlashPath, soc.Flash.Data, 0o644); err != nil {
			return fmt.Errorf("failed to write flash image to %s: %w", opts.writeFlashPath, err)
		}
		fmt.Fprintf(os.Stderr, "\n[rtl51] Persisted flash image to %s\n", opts.writeFlashPath)
	}
	return nil
}

// batchDuration is the real time that cycles CPU cycles of emulated time take.
func batchDuration(cycles uint64) time.Duration {
	return time.Duration(cycles) * time.Second / rtl837x.CyclesPerSecond
}
