// Package capture gets game packets in and out of the tunnel.
package capture

import "net/netip"

// Headroom is the free space callers must leave in front of a payload passed
// to Inject, so the WinDivert backend can write IPv4+UDP headers in place
// (zero copy).
const Headroom = 28

// Packet is an outbound game datagram.
type Packet struct {
	GamePort   uint16 // local (game side) UDP port: the flow key
	RemoteIP   [4]byte
	RemotePort uint16
	Payload    []byte // only valid during the sink call
}

// Sink receives outbound game packets. It must not retain p.Payload.
type Sink func(p *Packet)

// Info describes what the capture backend currently sees (for the UI).
type Info struct {
	Mode    string
	Process string
	PID     uint32
	Ports   []uint16
	Active  bool
	Note    string
}

type Capture interface {
	// Start begins delivering packets to sink; it returns once running.
	Start(sink Sink, logf func(string, ...any)) error
	// Inject delivers buf[off:off+n] to the game as if it came from rip:rport.
	// off must be >= Headroom; buf[off-Headroom:off] may be overwritten.
	Inject(gamePort uint16, rip [4]byte, rport uint16, buf []byte, off, n int) error
	// Exclude makes sure traffic to this address and port (the relay's
	// tunnel ports) is never captured. Game traffic to other ports of the
	// same host is still captured: that is another player on the relay.
	Exclude(addr netip.AddrPort)
	Info() Info
	Close()
}
