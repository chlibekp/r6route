package main

import (
	"testing"
	"time"

	"github.com/chlibekp/r6route/client/internal/capture"
	"github.com/chlibekp/r6route/client/internal/tunnel"
)

func TestPresence(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	s := tunnel.Snapshot{
		At: now, Uptime: 90 * time.Second, State: tunnel.StateConnected,
		ServerName: "Frankfurt", EffRTT: 23.4, Dup: 2,
		Capture: capture.Info{Mode: "windivert", Active: true},
		Flows:   []tunnel.FlowStat{{Idle: time.Second}},
	}
	a := presence(s)
	if a.Details != "Boosting Rainbow Six Siege" || a.State != "via Frankfurt · 23 ms · x2" || a.Timestamps.Start != 1_000_000-90 {
		t.Fatalf("in match: %+v %+v", a, a.Timestamps)
	}
	s.Flows, s.Capture.Active = nil, false
	if a := presence(s); a.Details != "Waiting for Rainbow Six Siege" {
		t.Fatalf("no game: %+v", a)
	}
	s.State = tunnel.StateReconnecting
	if a := presence(s); a.Details != "Reconnecting…" || a.State != "via Frankfurt" {
		t.Fatalf("reconnecting: %+v", a)
	}
	if !presence(s).Equal(presence(s)) {
		t.Fatal("same snapshot should give an equal activity")
	}
}
