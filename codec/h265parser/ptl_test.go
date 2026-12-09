package h265parser

import "testing"

func TestCodecString(t *testing.T) {
	// Main profile (1), compat 0x60000000, constraints 0x90, level 4.0 (120)
	sps := []byte{0x42, 0x01, 0x01, 0x01, 0x60, 0x00, 0x00, 0x00, 0x90, 0x00, 0x00, 0x00, 0x00, 0x00, 0x78}
	ptl, err := spsPTL(sps)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ptl.CodecString("hvc1"), "hvc1.1.6.L120.90"; got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}
