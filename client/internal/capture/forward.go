package capture

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
)

// Forward is a portable backend: the game (or any app) is pointed at a local
// UDP port and everything sent there is tunnelled to a fixed target. Useful
// for games/servers you connect to by address, and for testing on any OS.
type Forward struct {
	rules []fwdRule
	mu    sync.RWMutex
	apps  map[uint16]fwdApp // app source port -> where to deliver replies
	wg    sync.WaitGroup
}

type fwdRule struct {
	listen *net.UDPConn
	target netip.AddrPort
}

type fwdApp struct {
	conn *net.UDPConn
	addr *net.UDPAddr
}

// ParseForward parses "127.0.0.1:9000=203.0.113.5:27015[,more...]".
func NewForward(spec string) (*Forward, error) {
	f := &Forward{apps: map[uint16]fwdApp{}}
	for _, part := range strings.Split(spec, ",") {
		l, r, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return nil, fmt.Errorf("forward %q: want listen=target", part)
		}
		la, err := net.ResolveUDPAddr("udp4", l)
		if err != nil {
			return nil, err
		}
		ra, err := net.ResolveUDPAddr("udp4", r)
		if err != nil {
			return nil, err
		}
		c, err := net.ListenUDP("udp4", la)
		if err != nil {
			return nil, err
		}
		_ = c.SetReadBuffer(1 << 20)
		_ = c.SetWriteBuffer(1 << 20)
		ap := ra.AddrPort()
		f.rules = append(f.rules, fwdRule{listen: c, target: netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())})
	}
	return f, nil
}

func (f *Forward) Start(sink Sink, logf func(string, ...any)) error {
	for _, r := range f.rules {
		f.wg.Add(1)
		go func(r fwdRule) {
			defer f.wg.Done()
			buf := make([]byte, 65536)
			ip := r.target.Addr().As4()
			for {
				n, from, err := r.listen.ReadFromUDP(buf)
				if err != nil {
					return
				}
				port := uint16(from.Port)
				f.mu.RLock()
				a, ok := f.apps[port]
				f.mu.RUnlock()
				if !ok || a.addr.String() != from.String() {
					f.mu.Lock()
					f.apps[port] = fwdApp{conn: r.listen, addr: from}
					f.mu.Unlock()
					logf("forward: app %s -> %s", from, r.target)
				}
				sink(&Packet{GamePort: port, RemoteIP: ip, RemotePort: r.target.Port(), Payload: buf[:n]})
			}
		}(r)
	}
	return nil
}

func (f *Forward) Inject(gamePort uint16, rip [4]byte, rport uint16, buf []byte, off, n int) error {
	f.mu.RLock()
	a, ok := f.apps[gamePort]
	f.mu.RUnlock()
	if !ok {
		return nil
	}
	_, err := a.conn.WriteToUDP(buf[off:off+n], a.addr)
	return err
}

func (f *Forward) Exclude(netip.AddrPort) {}

func (f *Forward) Info() Info {
	var ports []uint16
	f.mu.RLock()
	for p := range f.apps {
		ports = append(ports, p)
	}
	f.mu.RUnlock()
	var targets []string
	for _, r := range f.rules {
		targets = append(targets, r.listen.LocalAddr().String()+" → "+r.target.String())
	}
	return Info{Mode: "forward", Process: strings.Join(targets, ", "), Ports: ports, Active: len(ports) > 0}
}

func (f *Forward) Close() {
	for _, r := range f.rules {
		r.listen.Close()
	}
	f.wg.Wait()
}
