package proto

import "testing"

func TestWindow(t *testing.T) {
	var w Window
	steps := []struct {
		seq  uint32
		want Verdict
	}{{10, New}, {10, Dup}, {12, New}, {11, New}, {11, Dup}, {14, New}, {13 + lag - 1, New}}
	for _, s := range steps {
		if got := w.Check(s.seq, 2); got != s.want {
			t.Fatalf("seq %d: got %d want %d", s.seq, got, s.want)
		}
	}
	if w.Lost != 0 {
		t.Fatalf("lost %d", w.Lost)
	}
	w.Check(13+lag, 2)
	if w.Lost != 1 {
		t.Fatalf("lost %d want 1", w.Lost)
	}
	if w.Check(13, 2) != New || w.Lost != 0 {
		t.Fatalf("late arrival not un-counted: %d", w.Lost)
	}
	w.Check(13+lag+winSize, 2)
	if w.Check(5, 2) != Old {
		t.Fatal("expected old")
	}
}

func TestExactLoss(t *testing.T) {
	var w Window
	for s := uint32(0); s < 2000; s++ {
		if s%10 != 3 {
			w.Check(s, 1)
		}
	}
	var want uint64
	for s := uint32(0); s <= 2000-1-lag; s++ {
		if s%10 == 3 {
			want++
		}
	}
	if w.Lost != want {
		t.Fatalf("lost %d want %d", w.Lost, want)
	}
}

func TestWindowWrap(t *testing.T) {
	var w Window
	for _, s := range []uint32{^uint32(0) - 1, ^uint32(0), 0, 1} {
		if w.Check(s, 1) != New {
			t.Fatal("expected new")
		}
	}
	if w.Check(^uint32(0), 1) != Dup || w.Lost != 0 {
		t.Fatal("wrap")
	}
}

func TestSaved(t *testing.T) {
	var w Window
	w.Check(0, 2)
	w.Check(0, 2)
	w.Check(1, 2)
	for s := uint32(2); s < lag+2; s++ {
		w.Check(s, 2)
		w.Check(s, 2)
	}
	if w.Saved != 1 {
		t.Fatalf("saved %d", w.Saved)
	}
	for s := uint32(lag + 2); s < winSize+10; s++ {
		w.Check(s, 2)
		w.Check(s, 2)
	}
	if w.Saved != 1 {
		t.Fatalf("saved after wrap %d", w.Saved)
	}
}
