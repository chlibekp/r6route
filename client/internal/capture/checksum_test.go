package capture

import (
	"encoding/binary"
	"testing"
)

// reference implementation, 16 bits at a time
func ref(b []byte) uint16 {
	var s uint32
	for i := 0; i+1 < len(b); i += 2 {
		s += uint32(binary.BigEndian.Uint16(b[i:]))
	}
	if len(b)%2 == 1 {
		s += uint32(b[len(b)-1]) << 8
	}
	for s>>16 != 0 {
		s = s&0xffff + s>>16
	}
	return ^uint16(s)
}

func TestChecksum(t *testing.T) {
	for n := 0; n < 300; n++ {
		pkt := make([]byte, 28+n)
		for i := 28; i < len(pkt); i++ {
			pkt[i] = byte(i*7 + n)
		}
		src, dst := [4]byte{51, 11, 3, 4}, [4]byte{192, 168, 1, 20}
		BuildIPv4UDP(pkt, src, dst, 30000, 50123, uint16(n), 64)
		if ref(pkt[:20]) != 0 {
			t.Fatalf("ip checksum n=%d", n)
		}
		ps := make([]byte, 12, 12+len(pkt)-20)
		copy(ps[0:], src[:])
		copy(ps[4:], dst[:])
		ps[9] = 17
		binary.BigEndian.PutUint16(ps[10:], uint16(len(pkt)-20))
		ps = append(ps, pkt[20:]...)
		if c := ref(ps); c != 0 {
			t.Fatalf("udp checksum n=%d: %x", n, c)
		}
	}
}
