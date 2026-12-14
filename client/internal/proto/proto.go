// Package proto implements the r6route wire protocol. It must stay byte for
// byte compatible with server/src/proto.rs (see the layout table there).
package proto

import (
	"crypto/subtle"
	"encoding/binary"

	"lukechampine.com/blake3"
)

const (
	Version  = 1
	TagLen   = 8
	MaxPaths = 8
	MaxPorts = 8

	THello    = 1
	TWelcome  = 2
	TData     = 3
	TPing     = 4
	TPong     = 5
	TClose    = 6
	TReset    = 7
	TProbe    = 8
	TProbeAck = 9

	HelloLen    = 38
	WelcomeLen  = 67
	DataHdr     = 24
	PingLen     = 32
	PongLen     = 64
	CloseLen    = 20
	ResetLen    = 10
	ProbeLen    = 18
	ProbeAckLen = 22
)

// RelaySelf as a DATA ip means "the relay's own public address": another
// player on the same relay, at one of the relay's game-side ports. The relay
// hands those packets over internally (hairpin), see server.rs.
var RelaySelf = [4]byte{0, 0, 0, 0}

type Key [32]byte

// DerivePSK turns the user's secret string into the pre-shared key.
func DerivePSK(secret string) Key {
	var k Key
	blake3.DeriveKey(k[:], "r6route v1 psk", []byte(secret))
	return k
}

// DeriveSessionKey mirrors derive_session_key in proto.rs.
func DeriveSessionKey(psk Key, cnonce, snonce [16]byte, sid uint64) Key {
	var m [72]byte
	copy(m[:32], psk[:])
	copy(m[32:48], cnonce[:])
	copy(m[48:64], snonce[:])
	binary.LittleEndian.PutUint64(m[64:], sid)
	var k Key
	blake3.DeriveKey(k[:], "r6route v1 session", m[:])
	return k
}

// MAC computes truncated keyed BLAKE3 tags. Not safe for concurrent use:
// give every goroutine its own (they are cheap and allocation free per call).
type MAC struct {
	h   *blake3.Hasher
	sum [32]byte
}

func NewMAC(k Key) *MAC { return &MAC{h: blake3.New(32, k[:])} }

func (m *MAC) tag(msg []byte) []byte {
	m.h.Reset()
	m.h.Write(msg)
	return m.h.Sum(m.sum[:0])[:TagLen]
}

// Seal writes the tag of pkt[:len-8] into the last 8 bytes of pkt.
func (m *MAC) Seal(pkt []byte) {
	n := len(pkt) - TagLen
	copy(pkt[n:], m.tag(pkt[:n]))
}

// Open verifies the trailing tag in constant time.
func (m *MAC) Open(pkt []byte) bool {
	if len(pkt) < TagLen {
		return false
	}
	n := len(pkt) - TagLen
	return subtle.ConstantTimeCompare(m.tag(pkt[:n]), pkt[n:]) == 1
}

var le = binary.LittleEndian

func U16(b []byte, o int) uint16      { return le.Uint16(b[o:]) }
func U32(b []byte, o int) uint32      { return le.Uint32(b[o:]) }
func U64(b []byte, o int) uint64      { return le.Uint64(b[o:]) }
func Put16(b []byte, o int, v uint16) { le.PutUint16(b[o:], v) }
func Put32(b []byte, o int, v uint32) { le.PutUint32(b[o:], v) }
func Put64(b []byte, o int, v uint64) { le.PutUint64(b[o:], v) }
