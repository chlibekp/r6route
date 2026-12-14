//go:build windows

package capture

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chlibekp/r6route/client/internal/divert"
	"github.com/chlibekp/r6route/client/internal/sysopt"
	"github.com/chlibekp/r6route/client/internal/winproc"
)

// Divert captures the game's UDP traffic with WinDivert.
//
// While a game process is running, one handle diverts *all* outbound
// internet UDP and every packet is classified by its source port: ports owned
// by the game go into the tunnel, everything else is reinjected untouched. A
// port seen for the first time is looked up synchronously in the system UDP
// table, so even the very first packet of a brand new game socket goes
// through the relay. (Polling for ports and swapping filters let the first
// packets of a match go out directly; the game server then saw the client's
// address change mid-handshake and rejected the connection.)
//
// Replies coming back through the relay are injected as inbound packets that
// look exactly like they came straight from the game server.
type Divert struct {
	names []string
	sink  Sink
	logf  func(string, ...any)

	mu    sync.Mutex // guards cur, procs, note, gamePorts
	cur   *divert.Handle
	procs []winproc.Proc
	note  string

	gamePids atomic.Pointer[map[uint32]bool]
	cls      []atomic.Uint32 // per local port: clsUnknown / clsGame / clsOther
	clsAt    []atomic.Int64  // when an "other" verdict was made (unix nano)

	lookupMu    sync.Mutex
	lastProcRef time.Time

	inj   *divert.Handle
	infos []atomic.Pointer[portInfo] // indexed by game port: lock free lookup
	ipID  atomic.Uint32
	excl  atomic.Pointer[[]netip.AddrPort]

	stop chan struct{}
	wg   sync.WaitGroup
}

const (
	clsUnknown = 0
	clsGame    = 1
	clsOther   = 2
	// a non-game verdict is re-checked after this long (ports get reused)
	otherTTL = 3 * time.Second
)

type portInfo struct {
	local           [4]byte
	ifIdx, subIfIdx uint32
}

var errNoRoute = errors.New("no interface known for game port yet")

// NewDivert loads WinDivert and prepares the injection handle.
func NewDivert(processNames []string) (Capture, error) {
	d, err := newDivert(processNames)
	if err != nil {
		return nil, err
	}
	return d, nil
}

func newDivert(processNames []string) (*Divert, error) {
	if err := divert.Load(); err != nil {
		return nil, err
	}
	inj, err := divert.Open("false", divert.LayerNetwork, 0, divert.FlagSendOnly)
	if err != nil {
		return nil, err
	}
	d := &Divert{
		names: processNames, inj: inj, stop: make(chan struct{}),
		infos: make([]atomic.Pointer[portInfo], 65536),
		cls:   make([]atomic.Uint32, 65536),
		clsAt: make([]atomic.Int64, 65536),
	}
	d.excl.Store(&[]netip.AddrPort{})
	d.gamePids.Store(&map[uint32]bool{})
	return d, nil
}

func (d *Divert) Exclude(a netip.AddrPort) {
	a = netip.AddrPortFrom(a.Addr().Unmap(), a.Port())
	old := *d.excl.Load()
	if slices.Contains(old, a) {
		return
	}
	n := append(slices.Clone(old), a)
	d.excl.Store(&n)
}

func (d *Divert) Start(sink Sink, logf func(string, ...any)) error {
	d.sink, d.logf = sink, logf
	d.note = "waiting for " + strings.Join(d.names, " / ")
	d.wg.Add(1)
	go d.watch()
	return nil
}

// watch looks for the game process (fast while it isn't running) and keeps
// the port classification in sync with the system UDP table.
func (d *Divert) watch() {
	defer d.wg.Done()
	for {
		d.scan()
		every := time.Second
		d.mu.Lock()
		if d.cur == nil {
			every = 250 * time.Millisecond
		}
		d.mu.Unlock()
		select {
		case <-d.stop:
			return
		case <-time.After(every):
		}
	}
}

func (d *Divert) refreshProcs() []winproc.Proc {
	procs, err := winproc.FindProcesses(d.names)
	if err != nil {
		return nil
	}
	pids := make(map[uint32]bool, len(procs))
	for _, p := range procs {
		pids[p.PID] = true
	}
	d.gamePids.Store(&pids)
	return procs
}

func (d *Divert) scan() {
	procs := d.refreshProcs()
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, p := range procs {
		if !slices.ContainsFunc(d.procs, func(o winproc.Proc) bool { return o.PID == p.PID }) {
			d.logf("game detected: %s (pid %d)", p.Name, p.PID)
		}
	}
	d.procs = procs
	if len(procs) == 0 {
		if d.cur != nil {
			d.logf("game exited, capture stopped")
			d.cur.Shutdown() // the loop goroutine closes it
			d.cur = nil
			for i := range d.cls {
				d.cls[i].Store(clsUnknown)
			}
		}
		if !strings.HasPrefix(d.note, "WinDivert") {
			d.note = "waiting for " + strings.Join(d.names, " / ")
		}
		return
	}
	if d.cur == nil {
		f := BuildFilter(nil, *d.excl.Load())
		h, err := divert.Open(f, divert.LayerNetwork, 0, 0)
		if err != nil {
			if d.note != err.Error() {
				d.logf("capture failed: %v", err)
			}
			d.note = err.Error()
			return
		}
		_ = h.SetParam(divert.ParamQueueLength, 8192)
		_ = h.SetParam(divert.ParamQueueTime, 250) // stale game packets are useless
		d.cur = h
		d.wg.Add(1)
		go d.loop(h)
		d.logf("capture armed: every new game socket goes through the relay")
	}
	d.note = ""
	// authoritative refresh of which ports belong to the game
	owners, err := winproc.UDPOwners()
	if err != nil {
		return
	}
	pids := *d.gamePids.Load()
	for port, pid := range owners {
		if pids[pid] && d.cls[port].Swap(clsGame) != clsGame {
			d.logf("game socket :%d", port)
		}
	}
	for port := range d.cls {
		if d.cls[port].Load() == clsGame {
			if pid, ok := owners[uint16(port)]; !ok || !pids[pid] {
				d.cls[port].Store(clsUnknown)
			}
		}
	}
}

// classify decides synchronously whether a local port belongs to the game.
// Runs on the capture thread for the first packet of an unknown port.
func (d *Divert) classify(port uint16) bool {
	d.lookupMu.Lock()
	defer d.lookupMu.Unlock()
	// another lookup may have settled it meanwhile
	if c := d.cls[port].Load(); c == clsGame {
		return true
	} else if c == clsOther && time.Since(time.Unix(0, d.clsAt[port].Load())) < otherTTL {
		return false
	}
	owners, err := winproc.UDPOwners()
	if err != nil {
		return false
	}
	pid, ok := owners[port]
	game := ok && (*d.gamePids.Load())[pid]
	if ok && !game && time.Since(d.lastProcRef) > time.Second {
		// maybe a game process that started after the last scan
		d.lastProcRef = time.Now()
		d.refreshProcs()
		game = (*d.gamePids.Load())[pid]
	}
	if game {
		if d.cls[port].Swap(clsGame) != clsGame {
			d.logf("game socket :%d", port)
		}
		return true
	}
	d.clsAt[port].Store(time.Now().UnixNano())
	d.cls[port].Store(clsOther)
	return false
}

func (d *Divert) isGamePort(port uint16) bool {
	switch d.cls[port].Load() {
	case clsGame:
		return true
	case clsOther:
		if time.Since(time.Unix(0, d.clsAt[port].Load())) < otherTTL {
			return false
		}
	}
	return d.classify(port)
}

func (d *Divert) loop(h *divert.Handle) {
	defer d.wg.Done()
	defer h.Close()
	runtime.LockOSThread()
	sysopt.BoostThread()
	buf := make([]byte, 256*1024)
	addrs := make([]divert.Address, 32)
	var pkt Packet
	errs := 0
	for {
		n, na, err := h.RecvEx(buf, addrs)
		if err != nil {
			// shutdown / closed handle ends the loop; anything else retry a bit
			if errs++; errs > 50 || errors.Is(err, errShutdownNoData) {
				return
			}
			time.Sleep(time.Millisecond)
			continue
		}
		errs = 0
		off := 0
		for i := 0; i < na && off+20 <= n; i++ {
			p := buf[off:n]
			total := int(binary.BigEndian.Uint16(p[2:]))
			if total < 20 || total > len(p) {
				break
			}
			off += total
			d.handle(h, p[:total], &addrs[i], &pkt)
		}
	}
}

func (d *Divert) handle(h *divert.Handle, p []byte, a *divert.Address, pkt *Packet) {
	ihl := int(p[0]&0x0f) * 4
	if p[0]>>4 != 4 || p[9] != 17 || len(p) < ihl+8 || binary.BigEndian.Uint16(p[6:])&0x3fff != 0 {
		_ = h.Send(p, a) // not something we can tunnel (fragment etc.): pass through
		return
	}
	var dst [4]byte
	copy(dst[:], p[16:20])
	if ex := *d.excl.Load(); len(ex) > 0 {
		// the relay's tunnel ports (r6route's own traffic); only reaches
		// here for ports learnt after the filter was built
		da := netip.AddrPortFrom(netip.AddrFrom4(dst), binary.BigEndian.Uint16(p[ihl+2:]))
		if slices.Contains(ex, da) {
			_ = h.Send(p, a)
			return
		}
	}
	sport := binary.BigEndian.Uint16(p[ihl:])
	if !d.isGamePort(sport) {
		_ = h.Send(p, a) // some other program: untouched
		return
	}
	ulen := int(binary.BigEndian.Uint16(p[ihl+4:]))
	end := len(p)
	if ulen >= 8 && ihl+ulen <= len(p) {
		end = ihl + ulen
	}
	// remember where replies for this game port must be injected
	var src [4]byte
	copy(src[:], p[12:16])
	if cur := d.infos[sport].Load(); cur == nil || cur.local != src || cur.ifIdx != a.IfIdx || cur.subIfIdx != a.SubIfIdx {
		d.infos[sport].Store(&portInfo{local: src, ifIdx: a.IfIdx, subIfIdx: a.SubIfIdx})
	}
	pkt.GamePort = sport
	pkt.RemoteIP = dst
	pkt.RemotePort = binary.BigEndian.Uint16(p[ihl+2:])
	pkt.Payload = p[ihl+8 : end]
	d.sink(pkt)
	// the original packet is dropped: it travels through the relay instead
}

var errShutdownNoData = errorsErrno(232) // ERROR_NO_DATA after WinDivertShutdown

func (d *Divert) Inject(gamePort uint16, rip [4]byte, rport uint16, buf []byte, off, n int) error {
	pi := d.infos[gamePort].Load()
	if pi == nil {
		return errNoRoute
	}
	pkt := buf[off-Headroom : off+n]
	BuildIPv4UDP(pkt, rip, pi.local, rport, gamePort, uint16(d.ipID.Add(1)), 64)
	addr := divert.InboundNetwork(pi.ifIdx, pi.subIfIdx)
	return d.inj.Send(pkt, &addr)
}

func (d *Divert) Info() Info {
	d.mu.Lock()
	defer d.mu.Unlock()
	var names []string
	var pid uint32
	for _, p := range d.procs {
		if !slices.Contains(names, p.Name) {
			names = append(names, p.Name)
		}
		if pid == 0 || !strings.Contains(strings.ToLower(p.Name), "_be") {
			pid = p.PID
		}
	}
	var ports []uint16
	for i := range d.cls {
		if d.cls[i].Load() == clsGame {
			ports = append(ports, uint16(i))
		}
	}
	return Info{
		Mode:    "windivert",
		Process: strings.Join(names, " + "),
		PID:     pid,
		Ports:   ports,
		Active:  d.cur != nil,
		Note:    d.note,
	}
}

func (d *Divert) Close() {
	close(d.stop)
	d.mu.Lock()
	if d.cur != nil {
		d.cur.Shutdown()
		d.cur = nil
	}
	d.mu.Unlock()
	d.wg.Wait()
	d.inj.Close()
}
