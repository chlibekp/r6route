//go:build windows

package netio

import (
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var wsaOnce sync.Once

type winConn struct {
	s      windows.Handle
	closed atomic.Bool
	local  netip.AddrPort
}

// Dial opens a blocking Winsock UDP socket bound to local and connected to remote.
func Dial(local netip.Addr, remote netip.AddrPort, o Options) (Conn, error) {
	wsaOnce.Do(func() {
		var d windows.WSAData
		_ = windows.WSAStartup(uint32(0x202), &d)
	})
	s, err := windows.Socket(windows.AF_INET, windows.SOCK_DGRAM, windows.IPPROTO_UDP)
	if err != nil {
		return nil, err
	}
	_ = windows.SetsockoptInt(s, windows.SOL_SOCKET, windows.SO_RCVBUF, o.BufBytes)
	_ = windows.SetsockoptInt(s, windows.SOL_SOCKET, windows.SO_SNDBUF, o.BufBytes)
	if o.TOS != 0 {
		// Only takes effect with a QoS policy (see `r6route optimize`), harmless otherwise.
		_ = windows.SetsockoptInt(s, windows.IPPROTO_IP, windows.IP_TOS, o.TOS)
	}
	// Without this an ICMP port-unreachable makes the next recv fail with
	// WSAECONNRESET; a classic source of "random" UDP stalls on Windows.
	var ret uint32
	flag := uint32(0)
	_ = windows.WSAIoctl(s, windows.SIO_UDP_CONNRESET, (*byte)(unsafe.Pointer(&flag)), 4, nil, 0, &ret, nil, 0)

	la := &windows.SockaddrInet4{}
	if local.IsValid() {
		la.Addr = local.As4()
	}
	if err := windows.Bind(s, la); err != nil {
		windows.Closesocket(s)
		return nil, err
	}
	ra := &windows.SockaddrInet4{Port: int(remote.Port()), Addr: remote.Addr().As4()}
	if err := windows.Connect(s, ra); err != nil {
		windows.Closesocket(s)
		return nil, err
	}
	c := &winConn{s: s}
	if sa, err := windows.Getsockname(s); err == nil {
		if v4, ok := sa.(*windows.SockaddrInet4); ok {
			c.local = netip.AddrPortFrom(netip.AddrFrom4(v4.Addr), uint16(v4.Port))
		}
	}
	return c, nil
}

func (c *winConn) Send(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	wb := windows.WSABuf{Len: uint32(len(b)), Buf: &b[0]}
	var sent uint32
	return windows.WSASend(c.s, &wb, 1, &sent, 0, nil, nil)
}

func (c *winConn) Recv(b []byte) (int, error) {
	for {
		wb := windows.WSABuf{Len: uint32(len(b)), Buf: &b[0]}
		var n, flags uint32
		err := windows.WSARecv(c.s, &wb, 1, &n, &flags, nil, nil)
		if err == nil {
			return int(n), nil
		}
		if c.closed.Load() {
			return 0, errors.New("closed")
		}
		switch err {
		case windows.WSAETIMEDOUT:
			return 0, ErrTimeout
		case windows.WSAECONNRESET, windows.WSAEMSGSIZE, windows.Errno(10052) /* WSAENETRESET */ :
			continue
		}
		return 0, err
	}
}

func (c *winConn) SetReadTimeout(d time.Duration) error {
	return windows.SetsockoptInt(c.s, windows.SOL_SOCKET, windows.SO_RCVTIMEO, int(d/time.Millisecond))
}

func (c *winConn) LocalAddr() netip.AddrPort { return c.local }

func (c *winConn) Close() error {
	if c.closed.Swap(true) {
		return nil
	}
	return windows.Closesocket(c.s)
}
