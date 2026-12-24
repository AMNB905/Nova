package accounts

import "testing"

func TestVideoExtForMagic(t *testing.T) {
	mp4 := []byte{0, 0, 0, 0x20, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 0, 0}
	qt := []byte{0, 0, 0, 0x14, 'f', 't', 'y', 'p', 'q', 't', ' ', ' ', 0, 0, 0, 0}
	webm := []byte{0x1a, 0x45, 0xdf, 0xa3, 0, 0, 0, 0}
	if got := videoExtFor(mp4); got != "mp4" {
		t.Fatalf("mp4 sniff = %q", got)
	}
	if got := videoExtFor(qt); got != "mov" {
		t.Fatalf("mov sniff = %q", got)
	}
	if got := videoExtFor(webm); got != "webm" {
		t.Fatalf("webm sniff = %q", got)
	}
	if got := videoExtFor([]byte("plain text, not a video")); got != "" {
		t.Fatalf("text sniff = %q", got)
	}
}
