package hal

import (
	"encoding/hex"
	"sort"
	"strings"
)

// BLEAdvertisementContentType labels CaptureComponent payloads built by
// BLEDevice.AdvertisementBytes: a concatenation of Bluetooth AD structures
// (length, type, data), as defined in the Core Specification Supplement.
const BLEAdvertisementContentType = "application/vnd.bluetooth.le-advertisement"

const (
	adServiceData16  = 0x16
	adServiceData32  = 0x20
	adServiceData128 = 0x21
	adManufacturer   = 0xFF
)

const bluetoothBaseUUIDSuffix = "-0000-1000-8000-00805f9b34fb"

// AdvertisementBytes encodes the manufacturer and service data of d as
// AD structures. The order is deterministic (company ID, then UUID) so
// identical content always produces identical bytes. Returns nil when
// there is no such data. Elements that do not fit one AD structure
// (255 bytes) or have a malformed UUID are skipped.
func (d BLEDevice) AdvertisementBytes() []byte {
	var out []byte
	add := func(adType byte, parts ...[]byte) {
		n := 1
		for _, p := range parts {
			n += len(p)
		}
		if n > 255 {
			return
		}
		out = append(out, byte(n), adType)
		for _, p := range parts {
			out = append(out, p...)
		}
	}

	mfg := append([]BLEManufacturerData(nil), d.ManufacturerData...)
	sort.SliceStable(mfg, func(i, j int) bool { return mfg[i].CompanyID < mfg[j].CompanyID })
	for _, m := range mfg {
		add(adManufacturer, []byte{byte(m.CompanyID), byte(m.CompanyID >> 8)}, m.Data)
	}

	svc := append([]BLEServiceData(nil), d.ServiceData...)
	sort.SliceStable(svc, func(i, j int) bool {
		return strings.ToLower(svc[i].UUID) < strings.ToLower(svc[j].UUID)
	})
	for _, s := range svc {
		adType, uuid, ok := encodeUUID(s.UUID)
		if ok {
			add(adType, uuid, s.Data)
		}
	}
	return out
}

// encodeUUID returns the AD type and little-endian bytes for the
// shortest form of a UUID string.
func encodeUUID(s string) (adType byte, le []byte, ok bool) {
	s = strings.ToLower(s)
	var be []byte
	switch {
	case len(s) == 36:
		raw, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
		if err != nil || len(raw) != 16 {
			return 0, nil, false
		}
		if strings.HasSuffix(s, bluetoothBaseUUIDSuffix) {
			if raw[0] == 0 && raw[1] == 0 {
				adType, be = adServiceData16, raw[2:4]
			} else {
				adType, be = adServiceData32, raw[:4]
			}
		} else {
			adType, be = adServiceData128, raw
		}
	case len(s) == 8 || len(s) == 4:
		raw, err := hex.DecodeString(s)
		if err != nil {
			return 0, nil, false
		}
		be = raw
		adType = adServiceData16
		if len(raw) == 4 {
			adType = adServiceData32
		}
	default:
		return 0, nil, false
	}
	le = make([]byte, len(be))
	for i, b := range be {
		le[len(be)-1-i] = b
	}
	return adType, le, true
}
