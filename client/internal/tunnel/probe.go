package tunnel

import (
	"crypto/rand"
	"errors"
	"sort"
	"time"

	"net/netip"

	"github.com/chlibekp/r6route/client/internal/netio"
	"github.com/chlibekp/r6route/client/internal/proto"
)

type ProbeResult struct {
	Addr     string
	Sent     int
	Got      int
	Min, Med time.Duration
	Jitter   time.Duration
	Sessions int
	Err      error
}

// Probe measures the RTT to a relay with authenticated PROBE packets
// (no session is created). Also verifies that the key is right.
func Probe(server, key string, count int, gap time.Duration) ProbeResult {
	res := ProbeResult{Addr: server, Sent: count}
	addr, err := resolve(server)
	if err != nil {
		res.Err = err
		return res
	}
	res.Addr = addr.String()
	c, err := netio.Dial(netip.Addr{}, addr, netio.DefaultOptions)
	if err != nil {
		res.Err = err
		return res
	}
	defer c.Close()
	_ = c.SetReadTimeout(400 * time.Millisecond)
	mac := proto.NewMAC(proto.DerivePSK(key))
	start := time.Now()
	buf := make([]byte, 512)
	var rtts []time.Duration
	for i := 0; i < count; i++ {
		var b [proto.ProbeLen]byte
		b[0] = proto.TProbe
		var nonce [8]byte
		_, _ = rand.Read(nonce[:])
		copy(b[2:10], nonce[:])
		t0 := time.Since(start)
		mac.Seal(b[:])
		if err := c.Send(b[:]); err != nil {
			res.Err = err
			return res
		}
		deadline := time.Now().Add(400 * time.Millisecond)
		for time.Now().Before(deadline) {
			n, err := c.Recv(buf)
			if err != nil {
				break
			}
			r := buf[:n]
			if n == proto.ProbeAckLen && r[0] == proto.TProbeAck && string(r[2:10]) == string(nonce[:]) && mac.Open(r) {
				rtts = append(rtts, time.Since(start)-t0)
				res.Sessions = int(proto.U16(r, 10))
				break
			}
		}
		if gap > 0 {
			time.Sleep(gap)
		}
	}
	res.Got = len(rtts)
	if len(rtts) == 0 {
		res.Err = errors.New("no reply (relay down, blocked, or wrong key)")
		return res
	}
	var j time.Duration
	for i := 1; i < len(rtts); i++ {
		d := rtts[i] - rtts[i-1]
		if d < 0 {
			d = -d
		}
		j += d
	}
	if len(rtts) > 1 {
		res.Jitter = j / time.Duration(len(rtts)-1)
	}
	sort.Slice(rtts, func(a, b int) bool { return rtts[a] < rtts[b] })
	res.Min, res.Med = rtts[0], rtts[len(rtts)/2]
	return res
}
