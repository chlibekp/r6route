// Package ui renders the live r6route dashboard.
package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/chlibekp/r6route/client/internal/tunnel"
)

const refresh = 200 * time.Millisecond

type tickMsg time.Time

type rates struct {
	upPPS, downPPS, upBps, downBps float64
}

type Model struct {
	eng     *tunnel.Engine
	version string
	snap    tunnel.Snapshot
	ref     tunnel.Snapshot // >= 1s old, for rates
	rates   rates
	w, h    int
	frame   int
	quit    bool
}

func New(eng *tunnel.Engine, version string) Model {
	s := eng.Snapshot()
	return Model{eng: eng, version: version, snap: s, ref: s, w: 100, h: 40}
}

func tick() tea.Cmd {
	return tea.Tick(refresh, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m Model) Init() tea.Cmd { return tea.Batch(tick(), tea.SetWindowTitle("r6route")) }

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
	case tea.KeyMsg:
		switch msg.String() {
		case "q", "ctrl+c", "esc":
			m.quit = true
			return m, tea.Quit
		case "+", "=", "up", "k":
			m.eng.SetDup(m.eng.Dup() + 1)
		case "-", "_", "down", "j":
			m.eng.SetDup(m.eng.Dup() - 1)
		}
	case tickMsg:
		m.frame++
		m.snap = m.eng.Snapshot()
		if dt := m.snap.At.Sub(m.ref.At).Seconds(); dt >= 1 {
			m.rates = rates{
				upPPS:   float64(m.snap.UpPkts-m.ref.UpPkts) / dt,
				downPPS: float64(m.snap.DownPkts-m.ref.DownPkts) / dt,
				upBps:   float64(m.snap.UpBytes-m.ref.UpBytes) * 8 / dt,
				downBps: float64(m.snap.DownBytes-m.ref.DownBytes) * 8 / dt,
			}
			m.ref = m.snap
		}
		return m, tick()
	}
	return m, nil
}

func (m Model) View() string {
	if m.quit {
		return sDim.Render("  closing tunnel…") + "\n"
	}
	w := max(72, min(m.w, 140))
	var sec []string
	sec = append(sec, m.header(w))
	sec = append(sec, m.cards(w))
	sec = append(sec, m.latency(w))
	sec = append(sec, m.paths(w))
	sec = append(sec, m.bottom(w))
	used := 0
	for _, s := range sec {
		used += lipgloss.Height(s)
	}
	// event log fills whatever height is left
	if left := m.h - used - 2 - 2; left >= 1 {
		sec = append(sec, m.events(w, min(left, max(3, min(8, len(m.snap.Events))))))
	}
	sec = append(sec, m.footer(w))
	return strings.Join(sec, "\n")
}

// ---------------------------------------------------------------- header

var logoGlyphs = map[rune][2]string{
	'R': {"█▀█", "█▀▄"},
	'6': {"█▄▄", "█▄█"},
	'O': {"█▀█", "█▄█"},
	'U': {"█ █", "█▄█"},
	'T': {"▀█▀", " █ "},
	'E': {"█▀▀", "██▄"},
}

func (m Model) logo() [2]string {
	word := "R6ROUTE"
	cols := len(word)*4 - 1
	grad := gradient(cols, float64(m.frame%150)/150)
	var out [2]string
	for row := 0; row < 2; row++ {
		var b strings.Builder
		col := 0
		for i, r := range word {
			if i > 0 {
				b.WriteByte(' ')
				col++
			}
			for _, ch := range logoGlyphs[r][row] {
				b.WriteString(lipgloss.NewStyle().Foreground(grad[col]).Bold(true).Render(string(ch)))
				col++
			}
		}
		out[row] = b.String()
	}
	return out
}

func (m Model) statusPill() string {
	spin := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}[m.frame%10]
	pill := func(fg, bg lipgloss.Color, s string) string {
		return lipgloss.NewStyle().Foreground(fg).Background(bg).Bold(true).Padding(0, 1).Render(s)
	}
	switch m.snap.State {
	case tunnel.StateConnected:
		dot := "●"
		if (m.frame/4)%2 == 1 {
			dot = "○"
		}
		return pill(cBg, cGreen, dot+" BOOSTING")
	case tunnel.StateReconnecting:
		return pill(cBg, cOrange, spin+" RECONNECTING")
	case tunnel.StateStopped:
		return pill(cText, cFaint, "■ STOPPED")
	}
	return pill(cBg, cYellow, spin+" CONNECTING")
}

func (m Model) header(w int) string {
	lg := m.logo()
	name := m.snap.ServerName
	if name == "" {
		name = "relay"
	}
	l1 := lg[0] + "  " + sBold.Render("game route accelerator") + sDim.Render("  v"+m.version)
	l2 := lg[1] + "  " + sViolet.Render("⇄ ") + sText.Render(name) + sDim.Render(" · "+m.snap.Server)
	r1 := m.statusPill()
	r2 := sDim.Render("uptime ") + sText.Render(fmtDur(m.snap.Uptime))
	if m.snap.SessionID != 0 {
		r2 = sDim.Render(fmt.Sprintf("session %04x  ", m.snap.SessionID>>48)) + r2
	}
	line := func(l, r string) string {
		gap := w - ansi.StringWidth(l) - ansi.StringWidth(r) - 1
		return " " + l + strings.Repeat(" ", max(1, gap)) + r
	}
	return line(l1, r1) + "\n" + line(l2, r2)
}

// ---------------------------------------------------------------- cards

func (m Model) cards(w int) string {
	s := m.snap
	gap := 1
	cw := (w - 3*gap) / 4
	last := w - 3*(cw+gap)

	// effective (post-redundancy) loss, both directions
	downLoss := ratio(s.DownLost, s.DownUnique+s.DownLost)
	upLoss := ratio(s.UpLost, s.UpUnique+s.UpLost)
	effLoss := math.Max(downLoss, upLoss)

	rtt := s.EffRTT
	rttStr := "-"
	if rtt > 0 {
		rttStr = fmt.Sprintf("%.0f", rtt)
		if rtt < 10 {
			rttStr = fmt.Sprintf("%.1f", rtt)
		}
	}
	minRTT := 0.0
	for _, p := range s.Paths {
		if p.MinRTT > 0 && (minRTT == 0 || p.MinRTT < minRTT) {
			minRTT = p.MinRTT
		}
	}
	jit := s.EffJitter
	if len(s.Paths) > 0 {
		for _, p := range s.Paths {
			if p.Primary {
				jit = math.Min(jit, p.Jitter)
				if jit == 0 {
					jit = p.Jitter
				}
			}
		}
	}
	saved := s.DownSaved + s.UpSaved

	card := func(title string, acc lipgloss.Color, bigS [3]string, sub string, width int) string {
		lines := []string{
			center(bigS[0], width-4), center(bigS[1], width-4), center(bigS[2], width-4),
			center(sub, width-4),
		}
		return box(title, lines, width, acc)
	}
	c1 := card("RELAY PING", cCyan, big(rttStr, latColor(rtt), "ms"),
		sDim.Render("best ")+sText.Render(fmtMs(minRTT)), cw)
	c2 := card("JITTER", cViolet, big(fmt.Sprintf("%.1f", jit), jitColor(jit), "ms"),
		sDim.Render("fastest path"), cw)
	c3 := card("PACKET LOSS", cPink, big(fmt.Sprintf("%.2f", effLoss*100), lossColor(effLoss), "%"),
		sDim.Render("↑ ")+lipgloss.NewStyle().Foreground(lossColor(upLoss)).Render(pct(upLoss))+
			sDim.Render("  ↓ ")+lipgloss.NewStyle().Foreground(lossColor(downLoss)).Render(pct(downLoss)), cw)
	c4 := card("MULTIPATH", cGreen, big(fmt.Sprintf("x%d", s.Dup), cGreen, fmt.Sprintf("of %d", len(s.Paths))),
		sGreen.Render(fmtCount(saved))+sDim.Render(" packets rescued"), last)
	sp := strings.Repeat(" ", gap)
	return lipgloss.JoinHorizontal(lipgloss.Top, c1, sp, c2, sp, c3, sp, c4)
}

func ratio(a, b uint64) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) / float64(b)
}

// ---------------------------------------------------------------- latency chart

func (m Model) latency(w int) string {
	rows := 6
	if m.h < 44 {
		rows = 4
	}
	lines := chart(m.snap.History, w-4, rows)
	span := time.Duration(min(len(m.snap.History), w-11)) * 250 * time.Millisecond
	title := fmt.Sprintf("LATENCY  %s", sDim.Render("effective RTT to relay · last "+span.Round(time.Second).String()))
	return box(title, lines, w, cCyan)
}

// ---------------------------------------------------------------- paths

func (m Model) paths(w int) string {
	s := m.snap
	inner := w - 4
	var totalWins uint64
	for _, p := range s.Paths {
		totalWins += p.Wins
	}
	cols := []struct {
		name string
		w    int
	}{{"", 2}, {"PATH", 5}, {"ROUTE", 26}, {"RTT", 9}, {"JITTER", 8}, {"LOSS", 7}, {"UP-LOSS", 8}, {"WINS", 6}, {"STATE", 10}}
	fixed := 0
	for _, c := range cols {
		fixed += c.w
	}
	trendW := max(6, inner-fixed-1)
	hdr := ""
	for i, c := range cols {
		if i == len(cols)-1 {
			hdr += fit(sDim.Render("TREND"), trendW) + " "
		}
		hdr += fit(sDim.Render(c.name), c.w)
	}
	lines := []string{hdr}
	if len(s.Paths) == 0 {
		lines = append(lines, sDim.Render("  establishing paths…"))
	}
	for _, p := range s.Paths {
		mark := "  "
		if p.Primary {
			mark = sCyan.Render("▶ ")
		}
		local := p.Local
		if i := strings.LastIndex(local, ":"); i >= 0 && strings.HasPrefix(local, "0.0.0.0") {
			local = local[i:]
		}
		route := sText.Render(local) + sDim.Render(" → :") + sText.Render(portOf(p.Remote))
		var state string
		switch {
		case !p.Alive:
			state = sRed.Render("✖ DOWN")
		case p.Primary:
			state = sCyan.Render("● PRIMARY")
		case p.Active:
			state = sGreen.Render("● ACTIVE")
		default:
			state = sDim.Render("○ STANDBY")
		}
		wins := "—"
		if totalWins > 0 {
			wins = fmt.Sprintf("%.0f%%", 100*float64(p.Wins)/float64(totalWins))
		}
		row := mark +
			fit(sBold.Render(fmt.Sprintf("#%d", p.ID)), 5) +
			fit(route, 26) +
			fit(lipgloss.NewStyle().Foreground(latColor(p.SRTT)).Render(fmtMs(p.SRTT)), 9) +
			fit(lipgloss.NewStyle().Foreground(jitColor(p.Jitter)).Render(fmtMs(p.Jitter)), 8) +
			fit(lipgloss.NewStyle().Foreground(lossColor(p.Loss)).Render(fmt.Sprintf("%.1f%%", p.Loss*100)), 7) +
			fit(lipgloss.NewStyle().Foreground(lossColor(p.UpLoss)).Render(fmt.Sprintf("%.1f%%", p.UpLoss*100)), 8) +
			fit(sText.Render(wins), 6) +
			spark(p.Hist, trendW, !p.Alive) + " " +
			fit(state, 10)
		lines = append(lines, row)
	}
	return box("PATHS  "+sDim.Render("parallel routes · every packet races on the active ones, first copy wins"), lines, w, cViolet)
}

func portOf(s string) string {
	if i := strings.LastIndex(s, ":"); i >= 0 {
		return s[i+1:]
	}
	return s
}

// ---------------------------------------------------------------- bottom panels

func (m Model) bottom(w int) string {
	lw := (w - 1) / 2
	rw := w - 1 - lw
	return lipgloss.JoinHorizontal(lipgloss.Top, m.gamePanel(lw), " ", m.trafficPanel(rw))
}

func (m Model) gamePanel(w int) string {
	c := m.snap.Capture
	var lines []string
	label := func(k string) string { return fit(sDim.Render(k), 9) }
	proc := sDim.Render("not running")
	if c.Process != "" {
		proc = sBold.Render(c.Process)
		if c.PID != 0 {
			proc += sDim.Render(fmt.Sprintf("  pid %d", c.PID))
		}
	}
	lines = append(lines, label("process")+proc)
	cap := sYellow.Render("◌ waiting")
	if c.Active {
		cap = sGreen.Render("● capturing")
	}
	cap += sDim.Render("  " + c.Mode)
	lines = append(lines, label("capture")+cap)
	ports := sDim.Render("—")
	if len(c.Ports) > 0 {
		var ps []string
		for _, p := range c.Ports {
			ps = append(ps, fmt.Sprint(p))
		}
		ports = sText.Render(strings.Join(ps, " "))
	}
	lines = append(lines, label("ports")+ports)
	if c.Note != "" {
		lines = append(lines, sYellow.Render("! ")+sDim.Render(c.Note))
	}
	lines = append(lines, sDim.Render("servers"))
	n := 0
	for _, f := range m.snap.Flows {
		if n == 3 {
			break
		}
		n++
		dot := sGreen.Render("●")
		if f.Idle > 2*time.Second {
			dot = sDim.Render("○")
		}
		lines = append(lines, " "+dot+" "+fit(sText.Render(f.Remote), 22)+
			sDim.Render("↑")+fit(sText.Render(fmtCount(f.Up)), 7)+sDim.Render("↓")+sText.Render(fmtCount(f.Down)))
	}
	if n == 0 {
		lines = append(lines, sDim.Render("   no game traffic yet — start a match"))
	}
	for len(lines) < 8 {
		lines = append(lines, "")
	}
	return box("GAME", lines, w, cPink)
}

func (m Model) trafficPanel(w int) string {
	s, r := m.snap, m.rates
	inner := w - 4
	var lines []string
	meterW := max(6, inner-34)
	maxPPS := math.Max(128, math.Max(r.upPPS, r.downPPS))
	lines = append(lines,
		sCyan.Render("↑ up   ")+fit(sText.Render(fmt.Sprintf("%.0f pps", r.upPPS)), 9)+
			fit(sText.Render(fmtBits(r.upBps)), 12)+bar(r.upPPS/maxPPS, meterW, cCyan),
		sPink.Render("↓ down ")+fit(sText.Render(fmt.Sprintf("%.0f pps", r.downPPS)), 9)+
			fit(sText.Render(fmtBits(r.downBps)), 12)+bar(r.downPPS/maxPPS, meterW, cPink),
		"",
		fit(sDim.Render("total"), 12)+sText.Render("↑ "+fmtBytes(s.UpBytes))+sDim.Render("  ·  ")+sText.Render("↓ "+fmtBytes(s.DownBytes)),
		fit(sDim.Render("rescued"), 12)+sGreen.Render(fmt.Sprintf("↑ %d  ↓ %d", s.UpSaved, s.DownSaved))+
			sDim.Render("  saved by a duplicate"),
		fit(sDim.Render("lost"), 12)+lipgloss.NewStyle().Foreground(lossColor(ratio(s.UpLost+s.DownLost, s.UpUnique+s.DownUnique+1))).
			Render(fmt.Sprintf("↑ %d  ↓ %d", s.UpLost, s.DownLost))+sDim.Render("  on all paths"),
		fit(sDim.Render("duplicates"), 12)+sText.Render(fmtCount(s.DownDups))+sDim.Render(fmt.Sprintf("  dropped · overhead x%d", s.Dup)),
	)
	if s.InjectErr > 0 || s.NoSession > 0 {
		lines = append(lines, fit(sDim.Render("dropped"), 12)+sYellow.Render(fmt.Sprintf("%d inject · %d offline", s.InjectErr, s.NoSession)))
	}
	for len(lines) < 8 {
		lines = append(lines, "")
	}
	return box("TRAFFIC", lines, w, cYellow)
}

// ---------------------------------------------------------------- events & footer

func (m Model) events(w, n int) string {
	evs := m.snap.Events
	if len(evs) > n {
		evs = evs[len(evs)-n:]
	}
	var lines []string
	for _, e := range evs {
		c := sText
		low := strings.ToLower(e.Msg)
		switch {
		case strings.Contains(low, "fail") || strings.Contains(low, "lost") || strings.Contains(low, "error"):
			c = sRed
		case strings.Contains(low, "connected") || strings.Contains(low, "detected"):
			c = sGreen
		}
		lines = append(lines, sDim.Render(e.At.Format("15:04:05")+"  ")+c.Render(e.Msg))
	}
	for len(lines) < n {
		lines = append(lines, "")
	}
	return box("EVENTS", lines, w, cDim)
}

func (m Model) footer(w int) string {
	keys := sKey.Render("Q") + sDim.Render(" quit   ") +
		sKey.Render("+") + sDim.Render(" more copies   ") +
		sKey.Render("-") + sDim.Render(" fewer copies")
	tw := ""
	if len(m.snap.Tweaks) > 0 {
		tw = sDim.Render("tweaks: ") + sViolet.Render(strings.Join(m.snap.Tweaks, " · "))
	}
	gap := w - ansi.StringWidth(keys) - ansi.StringWidth(tw) - 2
	if gap < 1 {
		return " " + keys
	}
	return " " + keys + strings.Repeat(" ", gap) + tw
}
