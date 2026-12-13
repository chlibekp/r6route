package ui

import (
	"math"
	"os"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/chlibekp/r6route/client/internal/capture"
	"github.com/chlibekp/r6route/client/internal/tunnel"
)

// TestRenderDemo renders the dashboard with synthetic data. Set
// R6ROUTE_RENDER=out.ansi to write the frame to a file (for screenshots).
func TestRenderDemo(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	now := time.Now()
	hist := make([]float32, 600)
	for i := range hist {
		v := 24 + 2*math.Sin(float64(i)/9) + 1.5*math.Sin(float64(i)/2.3)
		if i%97 == 0 {
			v += 18
		}
		if i > 420 && i < 440 {
			v += 9
		}
		hist[i] = float32(v)
	}
	ph := func(base float64) []float32 {
		h := make([]float32, 200)
		for i := range h {
			h[i] = float32(base + 2*math.Sin(float64(i)/5+base))
		}
		return h
	}
	m := Model{w: 120, h: 50, frame: 37, version: "1.0.0"}
	m.snap = tunnel.Snapshot{
		At: now, State: tunnel.StateConnected, Server: "198.51.100.23:7000", ServerName: "Frankfurt",
		SessionID: 0x3fa9c2d1e0b4a7c6, Uptime: 47*time.Minute + 12*time.Second, Dup: 2,
		EffRTT: 23.6, EffJitter: 0.8, History: hist,
		UpPkts: 182344, UpBytes: 23_456_789, DownPkts: 179002, DownBytes: 61_234_567,
		DownUnique: 179002, DownLost: 3, DownSaved: 412, DownDups: 176590,
		UpUnique: 182344, UpLost: 1, UpSaved: 377,
		Paths: []tunnel.PathStat{
			{ID: 0, Local: "0.0.0.0:51234", Remote: "198.51.100.23:7000", SRTT: 23.4, MinRTT: 21.9, Jitter: 0.6, Alive: true, Active: true, Primary: true, Wins: 102000, Hist: ph(23)},
			{ID: 1, Local: "0.0.0.0:51235", Remote: "198.51.100.23:7001", SRTT: 24.9, MinRTT: 22.8, Jitter: 0.9, Loss: 0.004, Alive: true, Active: true, Wins: 77000, Hist: ph(25)},
			{ID: 2, Local: "0.0.0.0:51236", Remote: "198.51.100.23:7002", SRTT: 31.2, MinRTT: 29.0, Jitter: 3.8, UpLoss: 0.012, Loss: 0.018, Alive: true, Hist: ph(31)},
			{ID: 3, Local: "0.0.0.0:51237", Remote: "198.51.100.23:7003", SRTT: 58.0, Jitter: 12, Loss: 1, Hist: ph(55)},
		},
		Flows: []tunnel.FlowStat{
			{GamePort: 50123, Remote: "20.113.44.9:30010", Up: 170210, Down: 168001},
			{GamePort: 50123, Remote: "20.113.44.12:3074", Up: 1022, Down: 1001, Idle: 5 * time.Second},
		},
		Capture: capture.Info{Mode: "windivert", Process: "RainbowSix.exe", PID: 14820, Ports: []uint16{50123, 50124}, Active: true},
		Events: []tunnel.Event{
			{At: now.Add(-47 * time.Minute), Msg: "connected: session 3fa9c2d1e0b4a7c6, 4 paths, relay ports [7000 7001 7002 7003]"},
			{At: now.Add(-46 * time.Minute), Msg: "game detected: RainbowSix.exe (pid 14820)"},
			{At: now.Add(-46 * time.Minute), Msg: "capturing game UDP ports [50123 50124]"},
			{At: now.Add(-3 * time.Minute), Msg: "path 3 stopped answering, traffic moved to paths 0+1"},
		},
		Tweaks: []string{"timer 0.5ms", "high priority", "no power throttling"},
	}
	m.rates = rates{upPPS: 64, downPPS: 63, upBps: 82_000, downBps: 215_000}
	out := m.View()
	if p := os.Getenv("R6ROUTE_RENDER"); p != "" {
		if err := os.WriteFile(p, []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if len(out) == 0 {
		t.Fatal("empty view")
	}
}
