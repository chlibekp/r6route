package capture

import "encoding/binary"

// sum adds b as big-endian 16 bit words into a 64 bit accumulator, eight
// bytes at a time (one's complement addition is associative so wider words
// fold down to the same result).
func sum(b []byte, acc uint64) uint64 {
	for len(b) >= 8 {
		v := binary.BigEndian.Uint64(b)
		acc += v >> 32
		acc += v & 0xffffffff
		b = b[8:]
	}
	for len(b) >= 2 {
		acc += uint64(binary.BigEndian.Uint16(b))
		b = b[2:]
	}
	if len(b) == 1 {
		acc += uint64(b[0]) << 8
	}
	return acc
}

func fold(acc uint64) uint16 {
	for acc>>16 != 0 {
		acc = (acc & 0xffff) + (acc >> 16)
	}
	return ^uint16(acc)
}

// BuildIPv4UDP writes a 28 byte IPv4+UDP header into h for a payload of
// length n that directly follows h in memory (pkt = h + payload).
func BuildIPv4UDP(pkt []byte, src, dst [4]byte, sport, dport uint16, id uint16, ttl uint8) {
	n := len(pkt)
	h := pkt[:20]
	h[0] = 0x45
	h[1] = 0
	binary.BigEndian.PutUint16(h[2:], uint16(n))
	binary.BigEndian.PutUint16(h[4:], id)
	h[6], h[7] = 0, 0
	h[8] = ttl
	h[9] = 17
	h[10], h[11] = 0, 0
	copy(h[12:16], src[:])
	copy(h[16:20], dst[:])
	binary.BigEndian.PutUint16(h[10:], fold(sum(h, 0)))

	u := pkt[20:]
	binary.BigEndian.PutUint16(u[0:], sport)
	binary.BigEndian.PutUint16(u[2:], dport)
	binary.BigEndian.PutUint16(u[4:], uint16(n-20))
	u[6], u[7] = 0, 0
	// pseudo header
	acc := uint64(binary.BigEndian.Uint16(src[0:])) + uint64(binary.BigEndian.Uint16(src[2:])) +
		uint64(binary.BigEndian.Uint16(dst[0:])) + uint64(binary.BigEndian.Uint16(dst[2:])) +
		17 + uint64(n-20)
	c := fold(sum(u, acc))
	if c == 0 {
		c = 0xffff
	}
	binary.BigEndian.PutUint16(u[6:], c)
}
