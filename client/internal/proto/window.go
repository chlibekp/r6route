package proto

// Window is the "first copy wins" duplicate filter with loss/redundancy
// accounting. Mirrors server/src/window.rs exactly.
type Window struct {
	init   bool
	max    uint32
	bits   [winWords]uint64
	copies [winSize]slot

	Lost   uint64 // never arrived on any path (loss after redundancy)
	Unique uint64
	Dups   uint64
	Saved  uint64 // >=1 copy lost but another copy delivered it
}

const (
	winSize  = 1024
	winWords = winSize / 64
	lag      = 64 // a packet's copy count is final once it is this many packets old
)

type slot struct {
	seq    uint32
	rx, tx uint8
	used   bool
	fin    bool
}

type Verdict uint8

const (
	New Verdict = iota
	Dup
	Old
)

func (w *Window) get(s uint32) bool { i := s % winSize; return w.bits[i>>6]&(1<<(i&63)) != 0 }
func (w *Window) set(s uint32)      { i := s % winSize; w.bits[i>>6] |= 1 << (i & 63) }
func (w *Window) clr(s uint32)      { i := s % winSize; w.bits[i>>6] &^= 1 << (i & 63) }

// Check classifies seq; tx is how many copies the sender emitted.
func (w *Window) Check(seq uint32, tx uint8) Verdict {
	wasInit, oldMax := w.init, w.max
	v := w.classify(seq)
	if v != Old {
		w.record(seq, tx)
	}
	if wasInit && v == New && w.max == seq && seq != oldMax {
		d := min(seq-oldMax, winSize)
		s := seq - lag - d
		for i := uint32(0); i < d; i++ {
			s++
			w.finalize(s)
		}
	}
	return v
}

func (w *Window) finalize(seq uint32) {
	s := &w.copies[seq%winSize]
	if s.used && s.seq == seq && !s.fin {
		s.fin = true
		if s.tx > 1 && s.rx < s.tx {
			w.Saved++
		}
	}
}

func (w *Window) classify(seq uint32) Verdict {
	if !w.init {
		w.init = true
		w.max = seq
		for i := range w.bits {
			w.bits[i] = ^uint64(0)
		}
		w.Unique++
		return New
	}
	d := int32(seq - w.max)
	if d > 0 {
		ud := uint32(d)
		old := w.max
		// loss accounting runs lag packets behind the head (see window.rs)
		cross := min(ud, winSize)
		for k := uint32(1); k <= cross; k++ {
			s := old + k - lag
			if int32(s-old) > 0 || !w.get(s) {
				w.Lost++
			}
		}
		if ud > winSize {
			w.Lost += uint64(ud - winSize)
		}
		if ud >= winSize {
			w.bits = [winWords]uint64{}
		} else {
			s := old
			for i := uint32(0); i < ud; i++ {
				s++
				w.clr(s)
			}
		}
		w.max = seq
		w.set(seq)
		w.Unique++
		return New
	}
	back := uint32(-d)
	if d == -2147483648 || back >= winSize {
		return Old
	}
	if w.get(seq) {
		w.Dups++
		return Dup
	}
	w.set(seq)
	w.Unique++
	if back >= lag && w.Lost > 0 {
		w.Lost-- // was already written off as lost
	}
	return New
}

func (w *Window) record(seq uint32, tx uint8) {
	s := &w.copies[seq%winSize]
	if s.used && s.seq == seq {
		if s.rx < 255 {
			s.rx++
		}
		return
	}
	if s.used && !s.fin && s.tx > 1 && s.rx < s.tx {
		w.Saved++
	}
	*s = slot{seq: seq, rx: 1, tx: tx, used: true}
}
