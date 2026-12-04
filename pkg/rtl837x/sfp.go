package rtl837x

import "encoding/binary"

// SFP module I2C addresses [SFF-8472].
const (
	sfpAddrID   = 0x50 // A0h: serial ID
	sfpAddrDiag = 0x51 // A2h: diagnostic monitoring (DDM)
)

// Serial ID (A0h) field offsets [SFF-8472 table 4-1].
const (
	sfpIdentifier   = 0
	sfpExtID        = 1
	sfpConnector    = 2
	sfp10GCodes     = 3
	sfpFCMedia      = 9
	sfpEncoding     = 11
	sfpBitRate      = 12 // units of 100 Mb/s
	sfpLengthOM2    = 16 // units of 10 m
	sfpLengthOM1    = 17
	sfpLengthOM3    = 19
	sfpVendorName   = 20 // 16 ASCII bytes, space padded
	sfpVendorPN     = 40 // 16
	sfpVendorRev    = 56 // 4
	sfpWavelength   = 60 // nm, big-endian
	sfpCCBase       = 63 // sum of bytes 0..62
	sfpOptions      = 65
	sfpVendorSN     = 68 // 16
	sfpDateCode     = 84 // YYMMDD and a 2-byte lot code
	sfpDiagType     = 92
	sfpEnhancedOpts = 93
	sfpCompliance   = 94
	sfpCCExt        = 95 // sum of bytes 64..94
)

// Serial ID codes of the mock module [SFF-8472, SFF-8024].
const (
	sfpIdentifierSFP     = 0x03 // SFP or SFP+
	sfpExtIDSerialOnly   = 0x04 // function defined by the serial ID alone
	sfpConnectorLC       = 0x07
	sfp10GBaseSR         = 0x10
	sfpMediaMultimode    = 0x0C // 50 um (M5) and 62.5 um (M6)
	sfpEncoding64B66B    = 0x06
	sfpOptionsSignals    = 0x1A // TX_DISABLE, TX_FAULT and RX_LOS implemented
	sfpDiagInternalCal   = 0x68 // DDM implemented, internally calibrated, average RX power
	sfpEnhancedOptsAll   = 0xF0 // alarm/warning flags and soft TX_DISABLE, TX_FAULT, RX_LOS
	sfpComplianceRev11_0 = 0x05
)

// Diagnostics (A2h) offsets [SFF-8472 table 9-5]. Each threshold block is four big-endian words:
// high alarm, low alarm, high warning, low warning.
const (
	sfpTempThresholds    = 0  // 1/256 C, signed
	sfpVoltageThresholds = 8  // 100 uV
	sfpBiasThresholds    = 16 // 2 uA
	sfpTXPowerThresholds = 24 // 0.1 uW
	sfpRXPowerThresholds = 32 // 0.1 uW
	sfpCCDMI             = 95 // sum of bytes 0..94
	sfpReadings          = 96 // temperature, voltage, bias, TX power, RX power
)

// sfpNameLen is the length of the space-padded vendor name, part number and serial number fields.
const sfpNameLen = 16

// Units of the diagnostic words, as counts per degree, volt and milliamp.
const (
	sfpPerCelsius  = 256
	sfpPerVolt     = 10000
	sfpPerMilliamp = 500
)

// sfpID and sfpDiag are the pages of the mock module: a 10GBASE-SR SFP+ (850 nm, LC, 300 m on OM3)
// with internally calibrated diagnostics. Every cage holds the same module, serial number included.
var sfpID, sfpDiag = newSFPPages()

func newSFPPages() (id, diag [256]byte) {
	checksum := func(b []byte) (sum byte) {
		for _, v := range b {
			sum += v
		}
		return sum
	}
	be16 := func(page []byte, off int, vals ...uint16) {
		for i, v := range vals {
			binary.BigEndian.PutUint16(page[off+2*i:], v)
		}
	}

	id[sfpIdentifier] = sfpIdentifierSFP
	id[sfpExtID] = sfpExtIDSerialOnly
	id[sfpConnector] = sfpConnectorLC
	id[sfp10GCodes] = sfp10GBaseSR
	id[sfpFCMedia] = sfpMediaMultimode
	id[sfpEncoding] = sfpEncoding64B66B
	id[sfpBitRate] = 103  // 10.3 Gb/s
	id[sfpLengthOM2] = 8  // 80 m
	id[sfpLengthOM1] = 3  // 30 m
	id[sfpLengthOM3] = 30 // 300 m
	copy(id[sfpVendorName:sfpVendorName+sfpNameLen], "RTL51           ")
	copy(id[sfpVendorPN:sfpVendorPN+sfpNameLen], "SFP-10G-SR      ")
	copy(id[sfpVendorRev:sfpWavelength], "A   ")
	be16(id[:], sfpWavelength, 850)
	id[sfpCCBase] = checksum(id[:sfpCCBase])
	id[sfpOptions] = sfpOptionsSignals
	copy(id[sfpVendorSN:sfpVendorSN+sfpNameLen], "EMU0000000000001")
	copy(id[sfpDateCode:sfpDiagType], "261205  ")
	id[sfpDiagType] = sfpDiagInternalCal
	id[sfpEnhancedOpts] = sfpEnhancedOptsAll
	id[sfpCompliance] = sfpComplianceRev11_0
	id[sfpCCExt] = checksum(id[sfpCCBase+1 : sfpCCExt])

	const minus5Celsius = 0x10000 - 5*sfpPerCelsius // two's complement
	be16(diag[:], sfpTempThresholds, 75*sfpPerCelsius, minus5Celsius, 70*sfpPerCelsius, 0)
	be16(diag[:], sfpVoltageThresholds, 3.63*sfpPerVolt, 2.97*sfpPerVolt, 3.465*sfpPerVolt, 3.135*sfpPerVolt)
	be16(diag[:], sfpBiasThresholds, 13*sfpPerMilliamp, 2*sfpPerMilliamp, 12*sfpPerMilliamp, 3*sfpPerMilliamp)
	be16(diag[:], sfpTXPowerThresholds, 12589, 1479, 10000, 1862) // +1, -8.3, 0, -7.3 dBm
	be16(diag[:], sfpRXPowerThresholds, 12589, 407, 10000, 646)   // +1, -13.9, 0, -11.9 dBm
	diag[sfpCCDMI] = checksum(diag[:sfpCCDMI])
	// 35 C, 3.30 V, 6.5 mA, -2.0 dBm transmitted, -3.0 dBm received.
	be16(diag[:], sfpReadings, 35*sfpPerCelsius, 3.3*sfpPerVolt, 6.5*sfpPerMilliamp, 6310, 5012)
	return id, diag
}

// sfpBusPort maps the SDA line a transfer selects to the front chip port whose SFP cage sits on that
// bus: SDA0 and SDA3 serve SerDes 0, SDA1 and SDA4 SerDes 1 [RP machine/pcb].
func sfpBusPort(sda uint32) (uint8, bool) {
	switch sda {
	case 0, 3:
		return sdsLanePort(0), true
	case 1, 4:
		return sdsLanePort(1), true
	}
	return 0, false
}

// readSFP reads register reg of slave dev in the SFP cage on bus sda. ok is false when nothing answers:
// a module is present only while its SerDes port is attached. Vendor firmware detects the module by
// these reads alone, so no MOD_DEF0 GPIO is driven; that pin differs per board [RP machine/pcb].
func (a *ASIC) readSFP(dev byte, sda uint32, reg byte) (data byte, ok bool) {
	port, found := sfpBusPort(sda)
	if !found || !a.portAttached[port] {
		return 0, false
	}
	if _, isSDS := a.portSDSID(port); !isSDS {
		return 0, false
	}
	switch dev {
	case sfpAddrID:
		return sfpID[reg], true
	case sfpAddrDiag:
		return sfpDiag[reg], true
	}
	return 0, false
}
