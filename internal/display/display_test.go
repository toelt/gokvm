package display

import "testing"

func TestParseDetailedList(t *testing.T) {
	sample := `[1] DELL S3422DW (93224440-F36A-4FA7-B24B-84CA3174FBAE)
 - Product name:  DELL S3422DW
 - Manufacturer:  DEL
 - AN Serial:     BQ80T63
 - Vendor:        4268 (0x10ac)
 - Model:         53507 (0xd103)
 - Serial:        826363478 (0x31414e56)
 - Display ID:    1
 - System UUID:   93224440-F36A-4FA7-B24B-84CA3174FBAE
 - EDID UUID:     10AC03D1-0000-0000-081F-010380502178
 - IO Location:   IOService:/AppleARMPE/arm-io@10F00000/AppleT810xIO/disp0@30000000/AppleCLCD2
 - Adapter:       12035
`
	got := ParseDetailedList(sample)
	if len(got) != 1 {
		t.Fatalf("len = %d, want 1", len(got))
	}
	d := got[0]
	if d.Index != 1 || d.ProductName != "DELL S3422DW" || d.AlphanumericSN != "BQ80T63" {
		t.Fatalf("unexpected display header: %+v", d)
	}
	if d.SystemUUID != "93224440-F36A-4FA7-B24B-84CA3174FBAE" {
		t.Fatalf("SystemUUID = %q", d.SystemUUID)
	}
	if d.EDIDUUID != "10AC03D1-0000-0000-081F-010380502178" {
		t.Fatalf("EDIDUUID = %q", d.EDIDUUID)
	}
}
