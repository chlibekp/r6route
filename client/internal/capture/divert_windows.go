//go:build windows

package capture

import (
	"encoding/binary"
	"errors"
	"fmt"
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

// Divert captures the game's UDP traffic with WinDivert: it finds the game
// process, looks up the UDP ports its sockets are bound to, and diverts
// outbound packets from those ports into the tunnel. Replies coming back
// through the relay are injected as inbound packets that look exactly like
// they came straight from the game server.
type Divert struct {
	names []string
	sink  Sink
	logf  func(string, ...any)

	mu       sync.Mutex
	cur      *divert.Handle
	curPorts []uint16
	proc     winproc.Proc
	note     string

	inj   *divert.Handle
	infos []atomic.Pointer[portInfo] // indexed by game port: lock free lookup
	ipID  atomic.Uint32
	excl  atomic.Pointer[[]netip.Addr]

	stop chan struct{}
	wg   sync.WaitGroup
}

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
	d := &Divert{names: processNames, inj: inj, infos: make([]atomic.Pointer[portInfo], 65536), stop: make(chan struct{})}
	d.excl.Store(&[]netip.Addr{})
	return d, nil
}

func (d *Divert) Exclude(a netip.Addr) {
	old := *d.excl.Load()
	n := append(slices.Clone(old), a)
	d.excl.Store(&n)
}

func (d *Divert) Start(sink Sink, logf func(string, ...any)) error {
	d.sink, d.logf = sink, logf
	d.wg.Add(1)
	go d.watch()
	return nil
}

// watch polls for the game process and its sockets; when the set of ports
// changes the capture handle is swapped for one with a new filter.
func (d *Divert) watch() {
	defer d.wg.Done()
	t := time.NewTicker(time.Second)
	defer t.Stop()
	d.scan()
	for {
		select {
		case <-d.stop:
			return
		case <-t.C:
			d.scan()
		}
	}
}

func (d *Divert) scan() {
	procs, err := winproc.FindProcesses(d.names)
	if err != nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(procs) == 0 {
		if d.proc.PID != 0 {
			d.logf("game exited (%s pid %d)", d.proc.Name, d.proc.PID)
		}
		d.proc = winproc.Proc{}
		d.note = "waiting for " + strings.Join(d.names, " / ")
		d.swap(nil)
		return
	}
	pids := map[uint32]bool{}
	for _, p := range procs {
		pids[p.PID] = true
	}
	if d.proc.PID == 0 || !pids[d.proc.PID] {
		d.proc = procs[0]
		d.logf("game detected: %s (pid %d)", d.proc.Name, d.proc.PID)
	}
	ports, err := winproc.UDPPorts(pids)
	if err != nil {
		return
	}
	slices.Sort(ports)
	if len(ports) > 64 {
		ports = ports[:64]
	}
	d.note = ""
	if len(ports) == 0 {
		d.note = "game running, no UDP sockets yet"
	}
	d.swap(ports)
}

func (d *Divert) filter(ports []uint16) string {
	var b strings.Builder
	b.WriteString("outbound and !loopback and ip and udp and (")
	for i, p := range ports {
		if i > 0 {
			b.WriteString(" or ")
		}
		fmt.Fprintf(&b, "udp.SrcPort == %d", p)
	}
	b.WriteString(")")
	// never touch LAN / multicast / CGNAT traffic
	for _, r := range [][2]string{
		{"10.0.0.0", "10.255.255.255"}, {"172.16.0.0", "172.31.255.255"}, {"192.168.0.0", "192.168.255.255"},
		{"127.0.0.0", "127.255.255.255"}, {"169.254.0.0", "169.254.255.255"}, {"100.64.0.0", "100.127.255.255"},
		{"224.0.0.0", "255.255.255.255"},
	} {
		fmt.Fprintf(&b, " and !(ip.DstAddr >= %s and ip.DstAddr <= %s)", r[0], r[1])
	}
	for _, a := range *d.excl.Load() {
		fmt.Fprintf(&b, " and ip.DstAddr != %s", a)
	}
	return b.String()
}

// swap must be called with d.mu held.
func (d *Divert) swap(ports []uint16) {
	if slices.Equal(ports, d.curPorts) && (d.cur != nil) == (len(ports) > 0) {
		return
	}
	var nh *divert.Handle
	if len(ports) > 0 {
		h, err := divert.Open(d.filter(ports), divert.LayerNetwork, 0, 0)
		if err != nil {
			if d.note != err.Error() {
				d.logf("capture failed: %v", err)
			}
			d.note = err.Error()
			return
		}
		_ = h.SetParam(divert.ParamQueueLength, 8192)
		_ = h.SetParam(divert.ParamQueueTime, 250) // stale game packets are useless
		d.wg.Add(1)
		go d.loop(h)
		nh = h
		d.logf("capturing game UDP ports %v", ports)
	}
	if d.cur != nil {
		// the loop goroutine closes the handle once its pending recv returns
		d.cur.Shutdown()
	}
	d.cur, d.curPorts = nh, ports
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
		da := netip.AddrFrom4(dst)
		for _, e := range ex {
			if e == da {
				_ = h.Send(p, a)
				return
			}
		}
	}
	sport := binary.BigEndian.Uint16(p[ihl:])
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
	return Info{
		Mode:    "windivert",
		Process: d.proc.Name,
		PID:     d.proc.PID,
		Ports:   slices.Clone(d.curPorts),
		Active:  d.cur != nil,
		Note:    d.note,
	}
}

func (d *Divert) Close() {
	close(d.stop)
	d.mu.Lock()
	d.swap(nil)
	d.mu.Unlock()
	d.wg.Wait()
	d.inj.Close()
}
