//go:build !windows

package netio

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"syscall"
	"time"
)

type stdConn struct {
	c       *net.UDPConn
	timeout time.Duration
}

// Dial opens a UDP socket bound to local (zero value = any) and connected to remote.
func Dial(local netip.Addr, remote netip.AddrPort, o Options) (Conn, error) {
	var la *net.UDPAddr
	if local.IsValid() {
		la = net.UDPAddrFromAddrPort(netip.AddrPortFrom(local, 0))
	}
	c, err := net.DialUDP("udp4", la, net.UDPAddrFromAddrPort(remote))
	if err != nil {
		return nil, err
	}
	_ = c.SetReadBuffer(o.BufBytes)
	_ = c.SetWriteBuffer(o.BufBytes)
	if rc, err := c.SyscallConn(); err == nil && o.TOS != 0 {
		_ = rc.Control(func(fd uintptr) {
			_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_TOS, o.TOS)
		})
	}
	return &stdConn{c: c}, nil
}

func (s *stdConn) Send(b []byte) error {
	_, err := s.c.Write(b)
	return err
}

func (s *stdConn) Recv(b []byte) (int, error) {
	if s.timeout > 0 {
		_ = s.c.SetReadDeadline(time.Now().Add(s.timeout))
	}
	n, err := s.c.Read(b)
	if err != nil && errors.Is(err, os.ErrDeadlineExceeded) {
		return 0, ErrTimeout
	}
	return n, err
}

func (s *stdConn) SetReadTimeout(d time.Duration) error {
	s.timeout = d
	if d == 0 {
		return s.c.SetReadDeadline(time.Time{})
	}
	return nil
}

func (s *stdConn) LocalAddr() netip.AddrPort {
	return s.c.LocalAddr().(*net.UDPAddr).AddrPort()
}

func (s *stdConn) Close() error { return s.c.Close() }
