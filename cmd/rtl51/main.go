package main

import (
	"encoding/hex"
	"flag"
	"fmt"
	"net"
	"os"

	"github.com/brennoo/rtl51/pkg/firmware"
	"github.com/brennoo/rtl51/pkg/rtl837x"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "inspect":
		cmdInspect(os.Args[2:])
	case "checksum":
		cmdChecksum(os.Args[2:])
	case "otp":
		cmdOTP(os.Args[2:])
	case "boot":
		cmdBoot(os.Args[2:])
	default:
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `Usage: rtl51 <command> [options]

Commands:
  inspect <firmware.bin>               Inspect firmware layout, checksums, OTP algo, and config
  checksum [-o out.bin] <firmware.bin> Verify or recalculate firmware header/payload checksums
  otp [-a v1-1|v1-2|v2-1|v2-2] <uid>   Generate SPI Flash Security Register (0x48) payload for UID
  boot [options] <firmware.bin>        Boot and emulate a vanilla switch firmware image
`)
}

func cmdInspect(args []string) {
	fs := flag.NewFlagSet("inspect", flag.ExitOnError)
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "Usage: rtl51 inspect <firmware.bin>")
		os.Exit(1)
	}
	_, info, err := firmware.LoadReadOnly(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Path:              %s\n", info.Path)
	fmt.Printf("Size:              %d bytes (0x%06X)\n", info.Size, info.Size)
	fmt.Printf("Active Flash Size: %d bytes (0x%06X)\n", info.ActiveFlashSize, info.ActiveFlashSize)
	fmt.Printf("Image Kind:        %s\n", info.Kind)
	if info.ExpectedChipID != 0 {
		fmt.Printf("Chip ID:           0x%08X\n", info.ExpectedChipID)
	}
	fmt.Printf("OTP Security Algo: %s\n", info.OTPAlgo)
	fmt.Printf("Serial Baudrate:   %d 8N1\n", info.SerialBaud)
	if info.SerialPassword != "" {
		fmt.Printf("Serial Password:   %s\n", info.SerialPassword)
	}
	if info.BoardName != "" {
		fmt.Printf("Board:             %s\n", info.BoardName)
	}
	if len(info.MAC) == 6 {
		fmt.Printf("MAC Address:       %s\n", info.MAC)
	}
	if len(info.IP) > 0 {
		fmt.Printf("IPv4 Address:      %s\n", info.IP)
	}
	if info.WebDumbMode != nil {
		fmt.Printf("Web/Dumb Mode:     0x%02X 0x%02X\n", info.WebDumbMode[0], info.WebDumbMode[1])
	}
	if info.Header != nil {
		fmt.Printf("Runtime Header:\n")
		fmt.Printf("  Magic:           0x%08X\n", info.Header.Magic)
		fmt.Printf("  Length:          0x%08X (%d)\n", info.Header.Length, info.Header.Length)
		fmt.Printf("  Header Sum:      0x%08X (computed: 0x%08X)\n", info.Header.HeaderSum, info.ComputedHeaderSum)
		fmt.Printf("  Payload Sum:     0x%08X (computed: 0x%08X)\n", info.Header.PayloadSum, info.ComputedPayloadSum)
		fmt.Printf("  Reserved:        0x%08X\n", info.Header.Reserved)
		fmt.Printf("  Checksum Valid:  %v\n", info.ChecksumValid)
	}
}

func cmdChecksum(args []string) {
	fs := flag.NewFlagSet("checksum", flag.ExitOnError)
	outPath := fs.String("o", "", "Write updated firmware image to this path (input file is never modified in place)")
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "Usage: rtl51 checksum [-o out.bin] <firmware.bin>")
		os.Exit(1)
	}
	raw, info, err := firmware.LoadReadOnly(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if info.Header == nil {
		fmt.Fprintln(os.Stderr, "Error: image does not have a runtime header")
		os.Exit(1)
	}
	fmt.Printf("Header Sum:  0x%08X (expected 0x%08X)\n", info.Header.HeaderSum, info.ComputedHeaderSum)
	fmt.Printf("Payload Sum: 0x%08X (expected 0x%08X)\n", info.Header.PayloadSum, info.ComputedPayloadSum)
	if *outPath != "" {
		updated, newHdr, err := firmware.UpdateChecksum(raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error updating checksum: %v\n", err)
			os.Exit(1)
		}
		if err := os.WriteFile(*outPath, updated, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "Error writing %s: %v\n", *outPath, err)
			os.Exit(1)
		}
		fmt.Printf("Wrote updated image to %s (HeaderSum=0x%08X, PayloadSum=0x%08X)\n",
			*outPath, newHdr.HeaderSum, newHdr.PayloadSum)
		return
	}
	if !info.ChecksumValid {
		os.Exit(1)
	}
}

func cmdOTP(args []string) {
	fs := flag.NewFlagSet("otp", flag.ExitOnError)
	algoStr := fs.String("a", "v2-1", "OTP algorithm: v1-1 (encuid.py), v1-2 (S25G), v2-1 (encuid2 -a 1), v2-2 (encuid2 -a 2)")
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "Usage: rtl51 otp [-a v1-1|v1-2|v2-1|v2-2] <uid-hex>")
		os.Exit(1)
	}
	uidBytes, err := hex.DecodeString(fs.Arg(0))
	if err != nil || (len(uidBytes) != 4 && len(uidBytes) != 8) {
		fmt.Fprintln(os.Stderr, "Error: <uid-hex> must be 8 or 16 hex characters")
		os.Exit(1)
	}
	var uid [8]byte
	copy(uid[:], uidBytes)

	var algo firmware.OTPAlgo
	switch *algoStr {
	case "v1-1", "v1", "0":
		algo = firmware.OTPAlgoV1_1
	case "v1-2":
		algo = firmware.OTPAlgoV1_2
	case "v2-1", "1":
		algo = firmware.OTPAlgoV2_1
	case "v2-2", "2":
		algo = firmware.OTPAlgoV2_2
	default:
		fmt.Fprintf(os.Stderr, "Unknown algorithm %q\n", *algoStr)
		os.Exit(1)
	}
	otp, err := firmware.GenerateOTP(algo, uid)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if algo == firmware.OTPAlgoV1_1 || algo == firmware.OTPAlgoV1_2 {
		fmt.Printf("ASCII: %s\n", string(otp))
	}
	fmt.Printf("Hex:   %s\n", hex.EncodeToString(otp))
}

func cmdBoot(args []string) {
	fs := flag.NewFlagSet("boot", flag.ExitOnError)
	var opts bootOptions
	var macStr string
	fs.StringVar(&opts.httpAddr, "http", "127.0.0.1:8080", "Host address to forward HTTP traffic into the emulated switch")
	fs.StringVar(&macStr, "mac", "", "Optional hardware MAC address override in memory (e.g. 02:00:00:00:00:02)")
	fs.StringVar(&opts.writeFlashPath, "write-flash", "", "Optional output file path to persist in-memory flash modifications on exit")
	fs.Uint64Var(&opts.maxCycles, "max-cycles", 0, "Optional maximum CPU cycles to execute (0 = run until interrupted)")
	fs.BoolVar(&opts.turbo, "turbo", false, "Run at full speed instead of pacing the idle emulation loop to real time")
	fs.StringVar(&opts.pcapPath, "pcap", "", "Optional output file path to write per-port pcapng capture")
	fs.StringVar(&opts.portMap, "portmap", "", "Optional comma-separated front-to-chip port map (e.g. 4,5,6,7,8,3)")
	fs.IntVar(&opts.mgmtFrontPort, "mgmt-port", 1, "1-based front-panel port for the gVisor management host")
	fs.Func("port", "Repeatable UDP port tunnel: <front>=<bind [host]:port>[,peer=<host:port>][,speed=<rate>]", func(v string) error {
		opts.portSpecs = append(opts.portSpecs, v)
		return nil
	})
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "Usage: rtl51 boot [options] <firmware.bin>")
		os.Exit(1)
	}

	var overrideMAC net.HardwareAddr
	if macStr != "" {
		var err error
		overrideMAC, err = net.ParseMAC(macStr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error parsing -mac %q: %v\n", macStr, err)
			os.Exit(1)
		}
	}

	raw, info, err := firmware.LoadReadOnly(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading firmware: %v\n", err)
		os.Exit(1)
	}
	raw, info, err = rtl837x.OverrideMAC(raw, info, overrideMAC)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error applying -mac: %v\n", err)
		os.Exit(1)
	}

	soc, err := rtl837x.NewSoC(raw, info, os.Stdout)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error initializing SoC: %v\n", err)
		os.Exit(1)
	}

	if err := bootEmulator(soc, opts); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
