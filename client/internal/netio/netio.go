// Package netio provides connected UDP sockets tuned for latency.
//
// On Windows the hot path bypasses Go's IOCP based netpoller entirely: every
// path socket is a plain blocking Winsock socket that a dedicated, OS-thread
// locked, MMCSS boosted goroutine sits on. That removes the netpoller wakeup
// hop (goroutine park/unpark + IOCP completion) from every packet.
package netio

import (
	"net/netip"
	"time"
)

// Conn is a connected UDP socket.
type Conn interface {
	Send(b []byte) error
	// Recv blocks until a datagram arrives, the read timeout expires
	// (ErrTimeout) or the socket is closed.
	Recv(b []byte) (int, error)
	SetReadTimeout(d time.Duration) error
	LocalAddr() netip.AddrPort
	Close() error
}

type Options struct {
	BufBytes int
	TOS      int // IP TOS byte, 0xB8 = DSCP EF
}

var DefaultOptions = Options{BufBytes: 1 << 20, TOS: 0xB8}

type timeoutErr struct{}

func (timeoutErr) Error() string { return "i/o timeout" }
func (timeoutErr) Timeout() bool { return true }

var ErrTimeout error = timeoutErr{}
