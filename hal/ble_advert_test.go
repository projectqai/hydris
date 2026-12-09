package hal

import (
	"bytes"
	"testing"
)

func TestAdvertisementBytes(t *testing.T) {
	d := BLEDevice{
		ManufacturerData: []BLEManufacturerData{
			{CompanyID: 0x0499, Data: []byte{1, 2}},
			{CompanyID: 0x004c, Data: []byte{9}},
		},
		ServiceData: []BLEServiceData{
			{UUID: "0000fe95-0000-1000-8000-00805f9b34fb", Data: []byte{7}},
			{UUID: "6e400001-b5a3-f393-e0a9-e50e24dcca9e", Data: []byte{5}},
		},
	}
	want := []byte{
		4, 0xff, 0x4c, 0x00, 9, // sorted by company ID
		5, 0xff, 0x99, 0x04, 1, 2,
		4, 0x16, 0x95, 0xfe, 7, // 16-bit service data, little endian
		18, 0x21, // 128-bit, little endian
		0x9e, 0xca, 0xdc, 0x24, 0x0e, 0xe5, 0xa9, 0xe0, 0x93, 0xf3, 0xa3, 0xb5, 0x01, 0x00, 0x40, 0x6e, 5,
	}
	got := d.AdvertisementBytes()
	if !bytes.Equal(got, want) {
		t.Errorf("got  %x\nwant %x", got, want)
	}
	if (BLEDevice{}).AdvertisementBytes() != nil {
		t.Error("empty device should encode to nil")
	}
}
