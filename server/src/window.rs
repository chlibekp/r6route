//! Sliding-window duplicate suppression ("first copy wins") plus loss and
//! redundancy accounting. Mirrors `client/internal/proto/window.go`.

const W: u32 = 1024;
const WORDS: usize = (W / 64) as usize;
/// A packet's copy count is final once it is this many packets old.
const LAG: u32 = 64;

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Verdict {
    /// First copy of this sequence number: deliver it.
    New,
    /// Another copy of an already delivered packet: drop.
    Dup,
    /// Older than the window: drop.
    Old,
}

pub struct Window {
    init: bool,
    max: u32,
    bits: [u64; WORDS],
    /// Packets that never arrived on any path (effective loss after redundancy).
    pub lost: u64,
    pub unique: u64,
    pub dups: u64,
    copies: Box<[Slot; W as usize]>,
    /// Packets where at least one copy was lost but another copy made it.
    pub saved: u64,
}

#[derive(Clone, Copy, Default)]
struct Slot {
    seq: u32,
    rx: u8,
    tx: u8,
    used: bool,
    fin: bool,
}

impl Default for Window {
    fn default() -> Self {
        Self::new()
    }
}

impl Window {
    pub fn new() -> Self {
        Window {
            init: false,
            max: 0,
            bits: [0; WORDS],
            lost: 0,
            unique: 0,
            dups: 0,
            copies: Box::new([Slot::default(); W as usize]),
            saved: 0,
        }
    }

    #[inline(always)]
    fn get(&self, s: u32) -> bool {
        let i = (s % W) as usize;
        self.bits[i >> 6] & (1u64 << (i & 63)) != 0
    }
    #[inline(always)]
    fn set(&mut self, s: u32) {
        let i = (s % W) as usize;
        self.bits[i >> 6] |= 1u64 << (i & 63);
    }
    #[inline(always)]
    fn clear(&mut self, s: u32) {
        let i = (s % W) as usize;
        self.bits[i >> 6] &= !(1u64 << (i & 63));
    }

    /// Classify `seq`; `tx_copies` is how many copies the sender emitted.
    pub fn check(&mut self, seq: u32, tx_copies: u8) -> Verdict {
        let was_init = self.init;
        let old_max = self.max;
        let v = self.classify(seq);
        if v != Verdict::Old {
            self.record_copy(seq, tx_copies);
        }
        // the window advanced: copy counts LAG packets back are now final
        if was_init && v == Verdict::New && self.max == seq && seq != old_max {
            let d = seq.wrapping_sub(old_max).min(W);
            let mut s = seq.wrapping_sub(LAG).wrapping_sub(d);
            for _ in 0..d {
                s = s.wrapping_add(1);
                self.finalize(s);
            }
        }
        v
    }

    fn finalize(&mut self, seq: u32) {
        let slot = &mut self.copies[(seq % W) as usize];
        if slot.used && slot.seq == seq && !slot.fin {
            slot.fin = true;
            if slot.tx > 1 && slot.rx < slot.tx {
                self.saved += 1;
            }
        }
    }

    fn classify(&mut self, seq: u32) -> Verdict {
        if !self.init {
            self.init = true;
            self.max = seq;
            // Pretend everything before the first packet arrived so it is not
            // counted as lost.
            self.bits = [!0u64; WORDS];
            self.unique += 1;
            return Verdict::New;
        }
        let d = seq.wrapping_sub(self.max) as i32;
        if d > 0 {
            let d = d as u32;
            let old = self.max;
            // Loss accounting runs LAG packets behind the head so reordered
            // packets aren't miscounted: every sequence crossing the LAG line
            // that never arrived is lost.
            let cross = d.min(W);
            for k in 1..=cross {
                let s = old.wrapping_add(k).wrapping_sub(LAG);
                let ahead = s.wrapping_sub(old) as i32 > 0;
                if ahead || !self.get(s) {
                    self.lost += 1;
                }
            }
            if d > W {
                self.lost += (d - W) as u64;
            }
            if d >= W {
                self.bits = [0; WORDS];
            } else {
                let mut s = old;
                for _ in 0..d {
                    s = s.wrapping_add(1);
                    self.clear(s);
                }
            }
            self.max = seq;
            self.set(seq);
            self.unique += 1;
            Verdict::New
        } else {
            let back = d.unsigned_abs();
            if back >= W {
                return Verdict::Old;
            }
            if self.get(seq) {
                self.dups += 1;
                Verdict::Dup
            } else {
                self.set(seq);
                self.unique += 1;
                if back >= LAG {
                    // it was already written off as lost
                    self.lost = self.lost.saturating_sub(1);
                }
                Verdict::New
            }
        }
    }

    fn record_copy(&mut self, seq: u32, tx: u8) {
        let slot = &mut self.copies[(seq % W) as usize];
        if slot.used && slot.seq == seq {
            slot.rx = slot.rx.saturating_add(1);
            return;
        }
        if slot.used && !slot.fin && slot.tx > 1 && slot.rx < slot.tx {
            self.saved += 1;
        }
        *slot = Slot { seq, rx: 1, tx, used: true, fin: false };
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn dedup_and_loss() {
        let mut w = Window::new();
        assert_eq!(w.check(10, 2), Verdict::New);
        assert_eq!(w.check(10, 2), Verdict::Dup);
        assert_eq!(w.check(12, 2), Verdict::New);
        assert_eq!(w.check(11, 2), Verdict::New);
        assert_eq!(w.check(11, 2), Verdict::Dup);
        // skip 13; it is written off once the head is LAG past it
        assert_eq!(w.check(14, 2), Verdict::New);
        assert_eq!(w.check(13 + LAG - 1, 2), Verdict::New);
        assert_eq!(w.lost, 0);
        assert_eq!(w.check(13 + LAG, 2), Verdict::New);
        // only 13 crossed the line so far (15.. are still within LAG)
        assert_eq!(w.lost, 1);
        // a very late 13 arrives: un-count it
        assert_eq!(w.check(13, 2), Verdict::New);
        assert_eq!(w.lost, 0);
        assert_eq!(w.check(13 + LAG + W, 2), Verdict::New);
        assert_eq!(w.check(5, 2), Verdict::Old);
    }

    #[test]
    fn exact_loss() {
        let mut w = Window::new();
        for s in 0..2000u32 {
            if s % 10 != 3 {
                w.check(s, 1);
            }
        }
        // everything up to 2000-1-LAG is accounted: seqs ending in 3
        let accounted = 2000 - 1 - LAG; // highest finalised seq
        let expect = (0..=accounted).filter(|s| s % 10 == 3).count() as u64;
        assert_eq!(w.lost, expect);
    }

    #[test]
    fn wraparound() {
        let mut w = Window::new();
        assert_eq!(w.check(u32::MAX - 1, 1), Verdict::New);
        assert_eq!(w.check(u32::MAX, 1), Verdict::New);
        assert_eq!(w.check(0, 1), Verdict::New);
        assert_eq!(w.check(1, 1), Verdict::New);
        assert_eq!(w.check(u32::MAX, 1), Verdict::Dup);
        assert_eq!(w.lost, 0);
    }

    #[test]
    fn saved_counter() {
        let mut w = Window::new();
        // seq 0: both copies, seq 1: one copy of two
        w.check(0, 2);
        w.check(0, 2);
        w.check(1, 2);
        // finalised once the window is LAG packets further
        for s in 2..LAG + 2 {
            w.check(s, 2);
            w.check(s, 2);
        }
        assert_eq!(w.saved, 1);
        for s in LAG + 2..W + 10 {
            w.check(s, 2);
            w.check(s, 2);
        }
        assert_eq!(w.saved, 1);
    }
}
