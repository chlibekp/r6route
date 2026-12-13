package proto

import (
	"encoding/hex"
	"testing"
)

// Same vectors as server/src/proto.rs: keeps both implementations in lockstep.
func TestVectors(t *testing.T) {
	psk := DerivePSK("correct horse battery staple")
	var c, s [16]byte
	for i := range c {
		c[i], s[i] = 1, 2
	}
	sk := DeriveSessionKey(psk, c, s, 0x0102030405060708)
	m := NewMAC(sk)
	pkt := append([]byte("r6route"), make([]byte, TagLen)...)
	m.Seal(pkt)
	if got := hex.EncodeToString(psk[:8]); got != "1c3107834a7f1a28" {
		t.Fatalf("psk %s", got)
	}
	if got := hex.EncodeToString(sk[:8]); got != "8c907e59457a62d3" {
		t.Fatalf("sk %s", got)
	}
	if got := hex.EncodeToString(pkt[7:]); got != "3439c05e47af78cc" {
		t.Fatalf("tag %s", got)
	}
	if !m.Open(pkt) {
		t.Fatal("open failed")
	}
	pkt[0] ^= 1
	if m.Open(pkt) {
		t.Fatal("tamper not detected")
	}
}

func BenchmarkSeal(b *testing.B) {
	m := NewMAC(DerivePSK("x"))
	pkt := make([]byte, 200)
	b.SetBytes(200)
	for i := 0; i < b.N; i++ {
		m.Seal(pkt)
	}
}
