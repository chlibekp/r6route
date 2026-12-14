// Package tunnel implements the client side of the r6route relay protocol:
// a session with the relay carried over several parallel UDP "paths", packet
// duplication across the best paths with first-copy-wins dedup, continuous
// path probing, scoring and instant failover.
package tunnel

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chlibekp/r6route/client/internal/capture"
	"github.com/chlibekp/r6route/client/internal/netio"
	"github.com/chlibekp/r6route/client/internal/proto"
	"github.com/chlibekp/r6route/client/internal/sysopt"
)

type Config struct {
	Server     string // host:port of the relay
	ServerName string
	Key        string
	Paths      int           // parallel UDP paths (distinct 5-tuples)
	Dup        int           // copies of every packet (spread over the best paths)
	Bind       []netip.Addr  // local IPs to spread paths over (multi-NIC); empty = OS default
	PingEvery  time.Duration // probe interval per path
}

const (
	StateConnecting = iota
	StateConnected
	StateReconnecting
	StateStopped
)

const (
	pathDeadAfter    = 1000 * time.Millisecond // no pong for this long => path is down
	sessionDeadAfter = 4 * time.Second         // no pong on any path => reconnect
	historyLen       = 600                     // 600 x 250ms = 2.5 min of latency history
	sampleEvery      = 250 * time.Millisecond
)

type Engine struct {
	cfg   Config
	psk   proto.Key
	cap   capture.Capture
	start time.Time

	server atomic.Pointer[netip.AddrPort]
	sess   atomic.Pointer[session]
	dup    atomic.Int32
	state  atomic.Int32

	upMu     sync.Mutex
	upBuf    []byte
	upMAC    *proto.MAC
	upMACFor uint64

	upPkts, upBytes, downPkts, downBytes atomic.Uint64
	noSession, injectErr, reconnects     atomic.Uint64
	prevRescued                          atomic.Uint64 // from sessions that already ended

	flows  flowTable
	events eventLog

	histMu  sync.Mutex
	hist    [historyLen]float32
	histN   int
	effRTT  float64
	effJit  float64
	lastEff float64
}

type session struct {
	sid     uint64
	key     proto.Key
	ports   []uint16
	paths   []*Path
	order   atomic.Pointer[[]int] // paths in use, best first
	upSeq   atomic.Uint32
	started time.Time

	downMu sync.Mutex
	down   proto.Window

	srvUnique, srvSaved, srvLost atomic.Uint64

	wasAlive []bool // pinger-owned: last reported state per path

	done   chan struct{}
	once   sync.Once
	reason string
	wg     sync.WaitGroup
}

func (s *session) kill(reason string) {
	s.once.Do(func() {
		s.reason = reason
		close(s.done)
	})
}

func New(cfg Config, c capture.Capture) *Engine {
	if cfg.Paths < 1 {
		cfg.Paths = 1
	}
	if cfg.Paths > proto.MaxPaths {
		cfg.Paths = proto.MaxPaths
	}
	if cfg.Dup < 1 {
		cfg.Dup = 1
	}
	if cfg.PingEvery <= 0 {
		cfg.PingEvery = 50 * time.Millisecond
	}
	e := &Engine{
		cfg:   cfg,
		psk:   proto.DerivePSK(cfg.Key),
		cap:   c,
		start: time.Now(),
		upBuf: make([]byte, 65536+proto.DataHdr+proto.TagLen),
	}
	e.dup.Store(int32(min(cfg.Dup, cfg.Paths)))
	e.flows.m = map[flowKey]*flow{}
	e.flows.onNew = func(k flowKey) {
		e.Logf("game :%d → %s sent via relay", k.gport, addrString(k.ip, k.port))
	}
	return e
}

func (e *Engine) nowNS() int64 { return int64(time.Since(e.start)) }

func (e *Engine) Logf(format string, a ...any) { e.events.add(fmt.Sprintf(format, a...)) }

// SetDup changes the redundancy level on the fly.
func (e *Engine) SetDup(n int) {
	n = max(1, min(n, e.cfg.Paths))
	if int(e.dup.Swap(int32(n))) != n {
		e.Logf("redundancy set to x%d", n)
		if s := e.sess.Load(); s != nil {
			e.selectPaths(s, true)
		}
	}
}

func (e *Engine) Dup() int { return int(e.dup.Load()) }

// Run connects and keeps the tunnel up until ctx is cancelled.
func (e *Engine) Run(ctx context.Context) error {
	addr, err := resolve(e.cfg.Server)
	if err != nil {
		return err
	}
	e.server.Store(&addr)
	e.cap.Exclude(addr)
	if err := e.cap.Start(e.onGame, e.Logf); err != nil {
		return err
	}
	backoff := 500 * time.Millisecond
	for {
		if ctx.Err() != nil {
			e.state.Store(StateStopped)
			return nil
		}
		if a, err := resolve(e.cfg.Server); err == nil && a != *e.server.Load() {
			e.server.Store(&a)
			e.cap.Exclude(a)
		}
		s, err := e.handshake(ctx)
		if err != nil {
			if ctx.Err() != nil {
				continue
			}
			e.Logf("connect failed: %v (retry in %s)", err, backoff)
			select {
			case <-ctx.Done():
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, 5*time.Second)
			continue
		}
		backoff = 500 * time.Millisecond
		for _, p := range s.paths {
			e.cap.Exclude(p.Remote)
		}
		e.sess.Store(s)
		e.state.Store(StateConnected)
		e.Logf("connected: session %016x, %d paths, relay ports %v", s.sid, len(s.paths), s.ports)
		for _, p := range s.paths {
			s.wg.Add(1)
			go e.reader(s, p)
		}
		s.wg.Add(1)
		go e.pinger(s)

		select {
		case <-ctx.Done():
			e.closeSession(s, true)
			e.state.Store(StateStopped)
			return nil
		case <-s.done:
			e.Logf("connection lost: %s - reconnecting", s.reason)
			e.closeSession(s, false)
			e.reconnects.Add(1)
			e.state.Store(StateReconnecting)
		}
	}
}

func resolve(hostport string) (netip.AddrPort, error) {
	ua, err := net.ResolveUDPAddr("udp4", hostport)
	if err != nil {
		return netip.AddrPort{}, err
	}
	ap := ua.AddrPort()
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()), nil
}

func (e *Engine) closeSession(s *session, sayBye bool) {
	e.sess.CompareAndSwap(s, nil)
	s.downMu.Lock()
	e.prevRescued.Add(s.down.Saved + s.srvSaved.Load())
	s.downMu.Unlock()
	if sayBye {
		mac := proto.NewMAC(s.key)
		var b [proto.CloseLen]byte
		b[0] = proto.TClose
		proto.Put64(b[:], 2, s.sid)
		for _, p := range s.paths {
			b[1] = byte(p.ID)
			mac.Seal(b[:])
			_ = p.conn.Send(b[:])
		}
	}
	s.kill("closed")
	for _, p := range s.paths {
		p.conn.Close()
	}
	s.wg.Wait()
}

func (e *Engine) bindFor(i int) netip.Addr {
	if len(e.cfg.Bind) == 0 {
		return netip.Addr{}
	}
	return e.cfg.Bind[i%len(e.cfg.Bind)]
}

// handshake performs HELLO/WELCOME on path 0 and then opens the other paths
// spread over the relay's ports (and local interfaces).
func (e *Engine) handshake(ctx context.Context) (*session, error) {
	srv := *e.server.Load()
	c0, err := netio.Dial(e.bindFor(0), srv, netio.DefaultOptions)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			c0.Close()
		}
	}()
	_ = c0.SetReadTimeout(300 * time.Millisecond)

	var cnonce [16]byte
	_, _ = rand.Read(cnonce[:])
	pskMAC := proto.NewMAC(e.psk)
	var hello [proto.HelloLen]byte
	hello[0] = proto.THello
	proto.Put16(hello[:], 2, proto.Version)
	copy(hello[4:20], cnonce[:])
	proto.Put64(hello[:], 20, uint64(time.Now().UnixMilli()))
	pskMAC.Seal(hello[:])

	buf := make([]byte, 2048)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if time.Now().After(deadline) {
			return nil, errors.New("no answer from relay (wrong address/key, firewall, or relay down)")
		}
		if err := c0.Send(hello[:]); err != nil {
			return nil, err
		}
		n, err := c0.Recv(buf)
		if err != nil {
			if errors.Is(err, netio.ErrTimeout) {
				continue
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		w := buf[:n]
		if n != proto.WelcomeLen || w[0] != proto.TWelcome || !pskMAC.Open(w) || string(w[10:26]) != string(cnonce[:]) {
			continue
		}
		var snonce [16]byte
		copy(snonce[:], w[26:42])
		sid := proto.U64(w, 2)
		s := &session{
			sid:     sid,
			key:     proto.DeriveSessionKey(e.psk, cnonce, snonce, sid),
			done:    make(chan struct{}),
			started: time.Now(),
		}
		np := int(w[42])
		for i := 0; i < np && i < proto.MaxPorts; i++ {
			s.ports = append(s.ports, proto.U16(w, 43+i*2))
		}
		if len(s.ports) == 0 {
			s.ports = []uint16{srv.Port()}
		}
		_ = c0.SetReadTimeout(0)
		s.paths = append(s.paths, newPath(0, c0, srv))
		for i := 1; i < e.cfg.Paths; i++ {
			// path i -> relay port i (mod n): every path is a distinct 5-tuple,
			// so ECMP / LAG hashing in the ISP backbone spreads them over
			// different physical links.
			ra := netip.AddrPortFrom(srv.Addr(), s.ports[i%len(s.ports)])
			c, err := netio.Dial(e.bindFor(i), ra, netio.DefaultOptions)
			if err != nil {
				e.Logf("path %d: %v", i, err)
				continue
			}
			s.paths = append(s.paths, newPath(len(s.paths), c, ra))
		}
		all := make([]int, len(s.paths))
		for i := range all {
			all[i] = i
		}
		dup := min(int(e.dup.Load()), len(all))
		first := all[:dup]
		s.order.Store(&first)
		ok = true
		return s, nil
	}
}

// onGame is the capture sink: a game packet heading to the internet.
func (e *Engine) onGame(p *capture.Packet) {
	s := e.sess.Load()
	if s == nil {
		e.noSession.Add(1)
		return
	}
	pl := len(p.Payload)
	if pl > 65536 {
		return
	}
	e.flows.get(flowKey{p.GamePort, p.RemoteIP, p.RemotePort}).addUp(pl)
	e.upPkts.Add(1)
	e.upBytes.Add(uint64(pl))

	order := *s.order.Load()
	var mask byte
	for _, id := range order {
		mask |= 1 << id
	}

	e.upMu.Lock()
	if e.upMAC == nil || e.upMACFor != s.sid {
		e.upMAC = proto.NewMAC(s.key)
		e.upMACFor = s.sid
	}
	n := proto.DataHdr + pl + proto.TagLen
	b := e.upBuf[:n]
	b[0] = proto.TData
	proto.Put64(b, 2, s.sid)
	b[10] = mask
	b[11] = byte(len(order))
	proto.Put32(b, 12, s.upSeq.Add(1))
	proto.Put16(b, 16, p.GamePort)
	copy(b[18:22], p.RemoteIP[:])
	if srv := e.server.Load(); srv != nil && srv.Addr().As4() == p.RemoteIP {
		// another player on this relay (e.g. a squad mate): the relay hands
		// it over internally instead of sending it to its own public IP
		copy(b[18:22], proto.RelaySelf[:])
	}
	proto.Put16(b, 22, p.RemotePort)
	copy(b[proto.DataHdr:], p.Payload)
	for _, id := range order { // best path first
		b[1] = byte(id)
		e.upMAC.Seal(b)
		path := s.paths[id]
		if path.conn.Send(b) == nil {
			path.txData.Add(1)
		}
	}
	e.upMu.Unlock()
}

// reader handles everything arriving on one path. It runs on its own locked,
// MMCSS boosted OS thread blocked in recv: the lowest latency wakeup we can get.
func (e *Engine) reader(s *session, p *Path) {
	defer s.wg.Done()
	runtime.LockOSThread()
	sysopt.BoostThread()
	mac := proto.NewMAC(s.key)
	buf := make([]byte, 65536+128)
	// leave room so the IPv4+UDP header for injection fits in front of the
	// payload: the packet is handed to the game without copying
	const pre = capture.Headroom - proto.DataHdr
	for {
		n, err := p.conn.Recv(buf[pre:])
		if err != nil {
			select {
			case <-s.done:
				return
			default:
			}
			if !errors.Is(err, netio.ErrTimeout) {
				time.Sleep(2 * time.Millisecond)
			}
			continue
		}
		if n < proto.ResetLen {
			continue
		}
		pkt := buf[pre : pre+n]
		if proto.U64(pkt, 2) != s.sid {
			continue
		}
		switch pkt[0] {
		case proto.TData:
			if n < proto.DataHdr+proto.TagLen || !mac.Open(pkt) {
				continue
			}
			s.downMu.Lock()
			v := s.down.Check(proto.U32(pkt, 12), pkt[11])
			s.downMu.Unlock()
			p.rxData.Add(1)
			if v != proto.New {
				continue
			}
			p.wins.Add(1)
			gport := proto.U16(pkt, 16)
			var rip [4]byte
			copy(rip[:], pkt[18:22])
			if rip == proto.RelaySelf {
				// from another player on this relay: it must look like it
				// came from the relay's public address, where the game
				// expects that player to be
				if srv := e.server.Load(); srv != nil {
					rip = srv.Addr().As4()
				}
			}
			rport := proto.U16(pkt, 22)
			pl := n - proto.DataHdr - proto.TagLen
			if err := e.cap.Inject(gport, rip, rport, buf, pre+proto.DataHdr, pl); err != nil {
				e.injectErr.Add(1)
			}
			e.downPkts.Add(1)
			e.downBytes.Add(uint64(pl))
			if e.flows.get(flowKey{gport, rip, rport}).addDown(pl) {
				e.Logf("%s answered through the relay", addrString(rip, rport))
			}
		case proto.TPong:
			if n != proto.PongLen || !mac.Open(pkt) {
				continue
			}
			p.onPong(e.nowNS(), proto.U32(pkt, 12), int64(proto.U64(pkt, 16)), proto.U64(pkt, 24))
			s.srvUnique.Store(proto.U64(pkt, 32))
			s.srvSaved.Store(proto.U64(pkt, 40))
			s.srvLost.Store(proto.U64(pkt, 48))
		case proto.TReset:
			s.kill("relay dropped the session")
		}
	}
}

// pinger probes every path, rescores them and watches session liveness.
func (e *Engine) pinger(s *session) {
	defer s.wg.Done()
	mac := proto.NewMAC(s.key)
	t := time.NewTicker(e.cfg.PingEvery)
	defer t.Stop()
	var b [proto.PingLen]byte
	b[0] = proto.TPing
	proto.Put64(b[:], 2, s.sid)
	nextSample := time.Now().Add(sampleEvery)
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
		}
		order := *s.order.Load()
		var mask byte
		for _, id := range order {
			mask |= 1 << id
		}
		b[10] = mask
		now := e.nowNS()
		for _, p := range s.paths {
			seq := p.nextPing(now)
			b[1] = byte(p.ID)
			proto.Put32(b[:], 12, seq)
			proto.Put64(b[:], 16, uint64(now))
			mac.Seal(b[:])
			_ = p.conn.Send(b[:])
		}
		e.selectPaths(s, false)
		e.reportPathChanges(s)

		var newest int64
		for _, p := range s.paths {
			newest = max(newest, p.lastPong.Load())
		}
		ref := max(newest, int64(time.Since(e.start))-int64(time.Since(s.started)))
		if time.Duration(e.nowNS()-ref) > sessionDeadAfter {
			s.kill("relay stopped answering")
			return
		}
		if time.Now().After(nextSample) {
			nextSample = nextSample.Add(sampleEvery)
			e.sample(s)
		}
	}
}

// reportPathChanges logs paths going down / coming back (pinger goroutine only).
func (e *Engine) reportPathChanges(s *session) {
	if s.wasAlive == nil {
		s.wasAlive = make([]bool, len(s.paths))
	}
	now := e.nowNS()
	for i, p := range s.paths {
		alive := p.alive(now)
		if alive == s.wasAlive[i] {
			continue
		}
		s.wasAlive[i] = alive
		if alive {
			if time.Since(s.started) > 2*time.Second {
				e.Logf("path %d is back up", p.ID)
			}
			continue
		}
		var using []string
		for _, id := range *s.order.Load() {
			using = append(using, fmt.Sprint(id))
		}
		e.Logf("path %d stopped answering, traffic on paths %s", p.ID, strings.Join(using, "+"))
	}
}

// selectPaths picks the `dup` best live paths, with hysteresis so the set
// doesn't flap between near-identical paths.
func (e *Engine) selectPaths(s *session, force bool) {
	now := e.nowNS()
	dup := int(e.dup.Load())
	type sc struct {
		id    int
		score float64
	}
	var alive []sc
	scores := make(map[int]float64, len(s.paths))
	isAlive := make(map[int]bool, len(s.paths))
	for _, p := range s.paths {
		v, ok := p.score(now)
		scores[p.ID] = v
		if ok {
			alive = append(alive, sc{p.ID, v})
			isAlive[p.ID] = true
		}
	}
	if len(alive) == 0 {
		// nothing answers: blast every path and hope one gets through
		all := make([]int, len(s.paths))
		for i := range all {
			all[i] = i
		}
		s.order.Store(&all)
		return
	}
	sort.Slice(alive, func(i, j int) bool { return alive[i].score < alive[j].score })
	cur := *s.order.Load()
	set := make([]int, 0, dup)
	if !force {
		for _, id := range cur {
			if isAlive[id] && len(set) < dup {
				set = append(set, id)
			}
		}
	}
	for _, c := range alive {
		if contains(set, c.id) {
			continue
		}
		if len(set) < dup {
			set = append(set, c.id)
			continue
		}
		// replace the worst member if the candidate is clearly better
		wi, ws := 0, -1.0
		for i, id := range set {
			if scores[id] > ws {
				wi, ws = i, scores[id]
			}
		}
		if c.score+2 < ws {
			set[wi] = c.id
		}
	}
	sort.Slice(set, func(i, j int) bool { return scores[set[i]] < scores[set[j]] })
	if !equalInts(set, cur) {
		s.order.Store(&set)
	}
}

func contains(a []int, v int) bool {
	for _, x := range a {
		if x == v {
			return true
		}
	}
	return false
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// sample records the effective latency (fastest live path in the window,
// which is what duplicated packets actually experience).
func (e *Engine) sample(s *session) {
	best := -1.0
	for _, p := range s.paths {
		if v := p.takeWindowMin(); v >= 0 && (best < 0 || v < best) {
			best = v
		}
	}
	e.histMu.Lock()
	defer e.histMu.Unlock()
	if best < 0 {
		return
	}
	e.hist[e.histN%historyLen] = float32(best)
	e.histN++
	if e.lastEff > 0 {
		d := best - e.lastEff
		if d < 0 {
			d = -d
		}
		e.effJit += (d - e.effJit) / 8
	}
	if e.effRTT == 0 {
		e.effRTT = best
	} else {
		e.effRTT += (best - e.effRTT) * 0.3
	}
	e.lastEff = best
}
