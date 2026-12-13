package ui

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/chlibekp/r6route/client/internal/tunnel"
)

// Plain prints one status line per second (for logs, services, dumb terminals).
func Plain(ctx context.Context, eng *tunnel.Engine, out io.Writer) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	prev := eng.Snapshot()
	var lastEv time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s := eng.Snapshot()
		// new events first
		for _, e := range s.Events {
			if e.At.After(lastEv) {
				fmt.Fprintf(out, "%s  * %s\n", e.At.Format("15:04:05"), e.Msg)
				lastEv = e.At
			}
		}
		dt := s.At.Sub(prev.At).Seconds()
		var ps []string
		for _, p := range s.Paths {
			st := "-"
			switch {
			case !p.Alive:
				st = "x"
			case p.Primary:
				st = "*"
			case p.Active:
				st = "+"
			}
			ps = append(ps, fmt.Sprintf("%d%s%.1f", p.ID, st, p.SRTT))
		}
		fmt.Fprintf(out, "%s  rtt %5.1fms  jit %4.1fms  loss up %.2f%% down %.2f%%  up %4.0fpps down %4.0fpps  rescued %d/%d  paths [%s]\n",
			s.At.Format("15:04:05"), s.EffRTT, s.EffJitter,
			100*ratio(s.UpLost, s.UpUnique+s.UpLost), 100*ratio(s.DownLost, s.DownUnique+s.DownLost),
			float64(s.UpPkts-prev.UpPkts)/dt, float64(s.DownPkts-prev.DownPkts)/dt,
			s.UpSaved, s.DownSaved, strings.Join(ps, " "))
		prev = s
	}
}
