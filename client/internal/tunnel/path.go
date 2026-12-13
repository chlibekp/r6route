package tunnel

import (
	"math"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chlibekp/r6route/client/internal/netio"
)

const pingRing = 256

type pingRec struct {
	seq  uint32
	sent int64
	got  bool
}

// Path is one UDP 5-tuple between us and the relay.
type Path struct {
	ID     int
	conn   netio.Conn
	Local  netip.AddrPort
	Remote netip.AddrPort

	mu       sync.Mutex
	pseq     uint32
	ring     [pingRing]pingRec
	have     bool
	last     float64 // ms
	srtt     float64
	rttvar   float64
	jitter   float64
	minRTT   float64
	winMin   float64 // min RTT since last history sample (-1 = none)
	hist     [historyLen]float32
	histN    int
	anchorSq uint32
	anchorRx uint64
	anchorAt int64
	upLoss   float64

	lastPong             atomic.Int64
	rxData, wins, txData atomic.Uint64
}

func newPath(id int, c netio.Conn, remote netip.AddrPort) *Path {
	return &Path{ID: id, conn: c, Local: c.LocalAddr(), Remote: remote, winMin: -1, minRTT: math.MaxFloat64}
}

func (p *Path) nextPing(now int64) uint32 {
	p.mu.Lock()
	p.pseq++
	s := p.pseq
	p.ring[s%pingRing] = pingRec{seq: s, sent: now}
	p.mu.Unlock()
	return s
}

func (p *Path) onPong(now int64, seq uint32, sentAt int64, srvRx uint64) {
	rtt := float64(now-sentAt) / 1e6
	if rtt < 0 || rtt > 10000 {
		return
	}
	p.lastPong.Store(now)
	p.mu.Lock()
	defer p.mu.Unlock()
	if r := &p.ring[seq%pingRing]; r.seq == seq {
		r.got = true
	}
	if !p.have {
		p.have = true
		p.srtt, p.rttvar = rtt, rtt/2
		p.anchorSq, p.anchorRx, p.anchorAt = seq, srvRx, now
	} else {
		// RFC 6298 smoothing + RFC 3550 interarrival jitter
		d := math.Abs(rtt - p.last)
		p.jitter += (d - p.jitter) / 16
		p.rttvar += (math.Abs(p.srtt-rtt) - p.rttvar) / 4
		p.srtt += (rtt - p.srtt) / 8
	}
	p.last = rtt
	p.minRTT = min(p.minRTT, rtt)
	if p.winMin < 0 || rtt < p.winMin {
		p.winMin = rtt
	}
	// upstream-only loss: pings the relay saw vs pings we sent, over ~5s windows
	if time.Duration(now-p.anchorAt) > 5*time.Second {
		sent := float64(seq - p.anchorSq)
		got := float64(srvRx - p.anchorRx)
		if sent > 0 && srvRx >= p.anchorRx {
			p.upLoss = math.Max(0, math.Min(1, 1-got/sent))
		}
		p.anchorSq, p.anchorRx, p.anchorAt = seq, srvRx, now
	}
}

// lossLocked: round trip probe loss over pings sent 1-12s ago.
func (p *Path) lossLocked(now int64) float64 {
	var total, lost int
	for i := range p.ring {
		r := &p.ring[i]
		age := time.Duration(now - r.sent)
		if r.seq == 0 || age < time.Second || age > 12*time.Second {
			continue
		}
		total++
		if !r.got {
			lost++
		}
	}
	if total == 0 {
		return 0
	}
	return float64(lost) / float64(total)
}

func (p *Path) alive(now int64) bool {
	lp := p.lastPong.Load()
	return lp > 0 && time.Duration(now-lp) < pathDeadAfter
}

// score: lower is better. Latency + jitter weighted + a heavy loss penalty.
func (p *Path) score(now int64) (float64, bool) {
	if !p.alive(now) {
		return math.Inf(1), false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.srtt + 2*p.jitter + 500*p.lossLocked(now), true
}

func (p *Path) takeWindowMin() float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := p.winMin
	p.winMin = -1
	if v >= 0 {
		p.hist[p.histN%historyLen] = float32(v)
		p.histN++
	}
	return v
}
