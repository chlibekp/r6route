package tunnel

import (
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chlibekp/r6route/client/internal/capture"
	"github.com/chlibekp/r6route/client/internal/sysopt"
)

// ---------------------------------------------------------------- flows

type flowKey struct {
	gport uint16
	ip    [4]byte
	port  uint16
}

type flow struct {
	first                time.Time
	last                 atomic.Int64
	up, down, upB, downB atomic.Uint64
}

func (f *flow) addUp(n int) {
	f.up.Add(1)
	f.upB.Add(uint64(n))
	f.last.Store(time.Now().UnixNano())
}

// addDown returns true for the first reply on this flow.
func (f *flow) addDown(n int) bool {
	first := f.down.Add(1) == 1
	f.downB.Add(uint64(n))
	f.last.Store(time.Now().UnixNano())
	return first
}

type flowTable struct {
	mu    sync.RWMutex
	m     map[flowKey]*flow
	onNew func(flowKey)
}

func (t *flowTable) get(k flowKey) *flow {
	t.mu.RLock()
	f := t.m[k]
	t.mu.RUnlock()
	if f != nil {
		return f
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if f = t.m[k]; f == nil {
		if len(t.m) > 4096 { // bound memory: forget stale flows
			cut := time.Now().Add(-time.Minute).UnixNano()
			for k, v := range t.m {
				if v.last.Load() < cut {
					delete(t.m, k)
				}
			}
		}
		f = &flow{first: time.Now()}
		t.m[k] = f
		if t.onNew != nil {
			t.onNew(k)
		}
	}
	return f
}

// ---------------------------------------------------------------- events

type Event struct {
	At  time.Time
	Msg string
}

type eventLog struct {
	mu  sync.Mutex
	evs []Event
}

func (l *eventLog) add(msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.evs = append(l.evs, Event{time.Now(), msg})
	if len(l.evs) > 200 {
		l.evs = slices.Clone(l.evs[len(l.evs)-100:])
	}
}

func (l *eventLog) last(n int) []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.evs) < n {
		n = len(l.evs)
	}
	return slices.Clone(l.evs[len(l.evs)-n:])
}

// ---------------------------------------------------------------- snapshot

type PathStat struct {
	ID                     int
	Local, Remote          string
	RTT, SRTT, MinRTT      float64
	Jitter, Loss, UpLoss   float64
	Alive, Active, Primary bool
	Wins, RxData, TxData   uint64
	Hist                   []float32
}

type FlowStat struct {
	GamePort             uint16
	Remote               string
	Up, Down, UpB, DownB uint64
	Age                  time.Duration
	Idle                 time.Duration
}

type Snapshot struct {
	At         time.Time
	State      int
	Server     string
	ServerName string
	SessionID  uint64
	Uptime     time.Duration
	SessionAge time.Duration
	Reconnects uint64

	Dup   int
	Paths []PathStat

	EffRTT, EffJitter float64
	History           []float32

	UpPkts, UpBytes, DownPkts, DownBytes uint64
	NoSession, InjectErr                 uint64

	DownUnique, DownLost, DownSaved, DownDups uint64
	UpUnique, UpLost, UpSaved                 uint64
	TotalRescued                              uint64 // all sessions

	Flows   []FlowStat
	Capture capture.Info
	Events  []Event
	Tweaks  []string
}

func ring(h []float32, n int) []float32 {
	l := len(h)
	if n < l {
		return slices.Clone(h[:n])
	}
	out := make([]float32, 0, l)
	out = append(out, h[n%l:]...)
	return append(out, h[:n%l]...)
}

func (e *Engine) Snapshot() Snapshot {
	now := e.nowNS()
	s := Snapshot{
		At:         time.Now(),
		State:      int(e.state.Load()),
		Server:     e.cfg.Server,
		ServerName: e.cfg.ServerName,
		Uptime:     time.Since(e.start),
		Reconnects: e.reconnects.Load(),
		Dup:        int(e.dup.Load()),
		UpPkts:     e.upPkts.Load(),
		UpBytes:    e.upBytes.Load(),
		DownPkts:   e.downPkts.Load(),
		DownBytes:  e.downBytes.Load(),
		NoSession:  e.noSession.Load(),
		InjectErr:  e.injectErr.Load(),
		Capture:    e.cap.Info(),
		Events:     e.events.last(50),
		Tweaks:     sysopt.Applied,
	}
	if a := e.server.Load(); a != nil {
		s.Server = a.String()
	}
	e.histMu.Lock()
	s.EffRTT, s.EffJitter = e.effRTT, e.effJit
	s.History = ring(e.hist[:], e.histN)
	e.histMu.Unlock()

	if ss := e.sess.Load(); ss != nil {
		s.SessionID = ss.sid
		s.SessionAge = time.Since(ss.started)
		order := *ss.order.Load()
		ss.downMu.Lock()
		s.DownUnique, s.DownLost, s.DownSaved, s.DownDups = ss.down.Unique, ss.down.Lost, ss.down.Saved, ss.down.Dups
		ss.downMu.Unlock()
		s.UpUnique, s.UpLost, s.UpSaved = ss.srvUnique.Load(), ss.srvLost.Load(), ss.srvSaved.Load()
		for _, p := range ss.paths {
			p.mu.Lock()
			ps := PathStat{
				ID:     p.ID,
				Local:  p.Local.String(),
				Remote: p.Remote.String(),
				RTT:    p.last,
				SRTT:   p.srtt,
				Jitter: p.jitter,
				Loss:   p.lossLocked(now),
				UpLoss: p.upLoss,
				Hist:   ring(p.hist[:], p.histN),
			}
			if p.have {
				ps.MinRTT = p.minRTT
			}
			p.mu.Unlock()
			ps.Alive = p.alive(now)
			ps.Active = contains(order, p.ID)
			ps.Primary = len(order) > 0 && order[0] == p.ID
			ps.Wins, ps.RxData, ps.TxData = p.wins.Load(), p.rxData.Load(), p.txData.Load()
			s.Paths = append(s.Paths, ps)
		}
	}

	s.TotalRescued = e.prevRescued.Load() + s.DownSaved + s.UpSaved

	nowT := time.Now()
	e.flows.mu.RLock()
	for k, f := range e.flows.m {
		idle := nowT.Sub(time.Unix(0, f.last.Load()))
		if idle > 30*time.Second {
			continue
		}
		s.Flows = append(s.Flows, FlowStat{
			GamePort: k.gport,
			Remote:   addrString(k.ip, k.port),
			Up:       f.up.Load(), Down: f.down.Load(), UpB: f.upB.Load(), DownB: f.downB.Load(),
			Age: nowT.Sub(f.first), Idle: idle,
		})
	}
	e.flows.mu.RUnlock()
	sort.Slice(s.Flows, func(i, j int) bool {
		return s.Flows[i].Up+s.Flows[i].Down > s.Flows[j].Up+s.Flows[j].Down
	})
	return s
}

func addrString(ip [4]byte, port uint16) string {
	b := make([]byte, 0, 21)
	for i, o := range ip {
		if i > 0 {
			b = append(b, '.')
		}
		b = appendUint(b, uint64(o))
	}
	b = append(b, ':')
	return string(appendUint(b, uint64(port)))
}

func appendUint(b []byte, v uint64) []byte {
	var t [20]byte
	i := len(t)
	for {
		i--
		t[i] = byte('0' + v%10)
		v /= 10
		if v == 0 {
			break
		}
	}
	return append(b, t[i:]...)
}
