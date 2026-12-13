package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/lucasb-eyer/go-colorful"
)

// ---------------------------------------------------------------- palette

var (
	cBg     = lipgloss.Color("#0B0E14")
	cText   = lipgloss.Color("#D8DEE9")
	cDim    = lipgloss.Color("#5C6773")
	cFaint  = lipgloss.Color("#2A313C")
	cBorder = lipgloss.Color("#323C4A")
	cCyan   = lipgloss.Color("#00E5FF")
	cViolet = lipgloss.Color("#A970FF")
	cPink   = lipgloss.Color("#FF4FA3")
	cGreen  = lipgloss.Color("#3DDC97")
	cYellow = lipgloss.Color("#FFD166")
	cOrange = lipgloss.Color("#FF9F43")
	cRed    = lipgloss.Color("#FF5C5C")

	sText   = lipgloss.NewStyle().Foreground(cText)
	sDim    = lipgloss.NewStyle().Foreground(cDim)
	sFaint  = lipgloss.NewStyle().Foreground(cFaint)
	sBold   = lipgloss.NewStyle().Foreground(cText).Bold(true)
	sCyan   = lipgloss.NewStyle().Foreground(cCyan)
	sViolet = lipgloss.NewStyle().Foreground(cViolet)
	sPink   = lipgloss.NewStyle().Foreground(cPink)
	sGreen  = lipgloss.NewStyle().Foreground(cGreen)
	sYellow = lipgloss.NewStyle().Foreground(cYellow)
	sRed    = lipgloss.NewStyle().Foreground(cRed)
	sKey    = lipgloss.NewStyle().Foreground(cBg).Background(cViolet).Bold(true).Padding(0, 1)
)

var gradStops = []string{"#00E5FF", "#5B8CFF", "#A970FF", "#FF4FA3"}

// gradient returns n colors interpolated across the brand gradient,
// optionally shifted by phase (0..1) for a subtle animation.
func gradient(n int, phase float64) []lipgloss.Color {
	cs := make([]colorful.Color, len(gradStops))
	for i, h := range gradStops {
		cs[i], _ = colorful.Hex(h)
	}
	out := make([]lipgloss.Color, n)
	for i := 0; i < n; i++ {
		t := float64(i) / math.Max(1, float64(n-1))
		t = math.Mod(t+phase, 1)
		// ping-pong so the wrap point is seamless
		t = 1 - math.Abs(2*t-1)
		seg := t * float64(len(cs)-1)
		k := int(seg)
		if k >= len(cs)-1 {
			k = len(cs) - 2
		}
		out[i] = lipgloss.Color(cs[k].BlendLuv(cs[k+1], seg-float64(k)).Clamped().Hex())
	}
	return out
}

// ---------------------------------------------------------------- latency colours

func latColor(ms float64) lipgloss.Color {
	switch {
	case ms <= 0:
		return cDim
	case ms < 35:
		return cGreen
	case ms < 60:
		return cCyan
	case ms < 90:
		return cYellow
	case ms < 130:
		return cOrange
	default:
		return cRed
	}
}

func jitColor(ms float64) lipgloss.Color {
	switch {
	case ms < 2:
		return cGreen
	case ms < 5:
		return cCyan
	case ms < 10:
		return cYellow
	default:
		return cRed
	}
}

func lossColor(f float64) lipgloss.Color {
	switch {
	case f <= 0.0005:
		return cGreen
	case f < 0.01:
		return cYellow
	case f < 0.03:
		return cOrange
	default:
		return cRed
	}
}

// ---------------------------------------------------------------- big digits

var bigFont = map[rune][3]string{
	'0': {"█▀█", "█ █", "▀▀▀"},
	'1': {"▀█ ", " █ ", "▀▀▀"},
	'2': {"▀▀█", "█▀▀", "▀▀▀"},
	'3': {"▀▀█", " ▀█", "▀▀▀"},
	'4': {"█ █", "▀▀█", "  ▀"},
	'5': {"█▀▀", "▀▀█", "▀▀▀"},
	'6': {"█▀▀", "█▀█", "▀▀▀"},
	'7': {"▀▀█", "  █", "  ▀"},
	'8': {"█▀█", "█▀█", "▀▀▀"},
	'9': {"█▀█", "▀▀█", "▀▀▀"},
	'.': {" ", " ", "▀"},
	'-': {"   ", "▀▀▀", "   "},
	'x': {"   ", "▀▄▀", "▀ ▀"},
	'?': {"▀▀█", " █▀", " ▀ "},
}

// big renders s in the 3-row block font; suffix is appended small on the last row.
func big(s string, c lipgloss.Color, suffix string) [3]string {
	var rows [3]strings.Builder
	for i, r := range s {
		g, ok := bigFont[r]
		if !ok {
			continue
		}
		for k := 0; k < 3; k++ {
			if i > 0 {
				rows[k].WriteByte(' ')
			}
			rows[k].WriteString(g[k])
		}
	}
	st := lipgloss.NewStyle().Foreground(c).Bold(true)
	var out [3]string
	for k := 0; k < 3; k++ {
		out[k] = st.Render(rows[k].String())
	}
	if suffix != "" {
		out[2] += " " + sDim.Render(suffix)
		pad := strings.Repeat(" ", ansi.StringWidth(suffix)+1)
		out[0] += pad
		out[1] += pad
	}
	return out
}

// ---------------------------------------------------------------- boxes

// box draws a rounded panel of total width w with the title embedded in the
// top border. Lines are padded/truncated to fit.
func box(title string, lines []string, w int, accent lipgloss.Color) string {
	if w < 8 {
		w = 8
	}
	inner := w - 4
	bs := lipgloss.NewStyle().Foreground(cBorder)
	ts := lipgloss.NewStyle().Foreground(accent).Bold(true)
	var b strings.Builder
	t := ""
	if title != "" {
		t = " " + title + " "
	}
	tw := ansi.StringWidth(t)
	if tw > w-4 {
		t = ansi.Truncate(t, w-4, "…")
		tw = ansi.StringWidth(t)
	}
	b.WriteString(bs.Render("╭─") + ts.Render(t) + bs.Render(strings.Repeat("─", max(0, w-3-tw))+"╮") + "\n")
	for _, l := range lines {
		b.WriteString(bs.Render("│ ") + fit(l, inner) + bs.Render(" │") + "\n")
	}
	b.WriteString(bs.Render("╰" + strings.Repeat("─", w-2) + "╯"))
	return b.String()
}

// fit pads or truncates an ANSI string to exactly w cells.
func fit(s string, w int) string {
	sw := ansi.StringWidth(s)
	if sw > w {
		return ansi.Truncate(s, w, "…")
	}
	return s + strings.Repeat(" ", w-sw)
}

func center(s string, w int) string {
	sw := ansi.StringWidth(s)
	if sw >= w {
		return ansi.Truncate(s, w, "")
	}
	l := (w - sw) / 2
	return strings.Repeat(" ", l) + s + strings.Repeat(" ", w-sw-l)
}

// ---------------------------------------------------------------- sparklines & charts

var blocks = []rune(" ▁▂▃▄▅▆▇█")

// spark renders the last w samples as a one-line sparkline coloured by
// latency (or all grey when muted).
func spark(h []float32, w int, muted bool) string {
	if len(h) > w {
		h = h[len(h)-w:]
	}
	if len(h) == 0 {
		return sFaint.Render(strings.Repeat("·", w))
	}
	lo, hi := float32(math.MaxFloat32), float32(0)
	for _, v := range h {
		lo = min(lo, v)
		hi = max(hi, v)
	}
	span := hi - lo
	if span < 4 {
		span = 4
	}
	var b strings.Builder
	b.WriteString(sFaint.Render(strings.Repeat("·", w-len(h))))
	for _, v := range h {
		k := 1 + int((v-lo)/span*7)
		c := latColor(float64(v))
		if muted {
			c = cFaint
		}
		b.WriteString(lipgloss.NewStyle().Foreground(c).Render(string(blocks[k])))
	}
	return b.String()
}

// dim blends a colour towards the background (amount 0..1).
func dim(c lipgloss.Color, amount float64) lipgloss.Color {
	a, err := colorful.Hex(string(c))
	if err != nil {
		return c
	}
	b, _ := colorful.Hex(string(cBg))
	return lipgloss.Color(a.BlendRgb(b, amount).Clamped().Hex())
}

// chart renders a multi-row area chart of latency with a y axis: the top
// cell of every column is bright, the fill below it fades out.
func chart(h []float32, w, rows int) []string {
	axisW := 7
	cols := w - axisW
	if cols < 4 {
		cols = 4
	}
	if len(h) > cols {
		h = h[len(h)-cols:]
	}
	lo, hi := float32(math.MaxFloat32), float32(0)
	for _, v := range h {
		lo = min(lo, v)
		hi = max(hi, v)
	}
	if len(h) == 0 {
		lo, hi = 0, 50
	}
	// floor at 0-ish so bars mean something; keep some headroom
	base := float32(math.Max(0, float64(lo)-math.Max(2, float64(hi-lo)*0.35)))
	top := hi + float32(math.Max(1, float64(hi-base)*0.15))
	span := top - base
	levels := rows * 8
	out := make([]string, rows)
	for r := 0; r < rows; r++ {
		var b strings.Builder
		// axis labels on first, middle and last row
		lbl := ""
		switch r {
		case 0:
			lbl = fmt.Sprintf("%5.0f", top)
		case rows / 2:
			lbl = fmt.Sprintf("%5.0f", base+span/2)
		case rows - 1:
			lbl = fmt.Sprintf("%5.0f", base)
		}
		b.WriteString(sDim.Render(fmt.Sprintf("%5s", lbl)) + sFaint.Render(" ┤"))
		pad := cols - len(h)
		if r == rows-1 {
			b.WriteString(sFaint.Render(strings.Repeat("·", pad)))
		} else {
			b.WriteString(strings.Repeat(" ", pad))
		}
		rowBase := (rows - 1 - r) * 8
		// group consecutive cells with the same colour into one styled run
		var run strings.Builder
		var runColor lipgloss.Color = ""
		flush := func() {
			if run.Len() > 0 {
				b.WriteString(lipgloss.NewStyle().Foreground(runColor).Render(run.String()))
				run.Reset()
			}
		}
		for _, v := range h {
			lv := int(float32(levels) * (v - base) / span)
			lv = max(1, min(levels, lv))
			fill := lv - rowBase
			var ch rune
			c := latColor(float64(v))
			switch {
			case fill > 8:
				ch = '█'
				// fade the body of the area the further it is from the edge
				depth := float64(fill-8) / float64(levels)
				c = dim(c, 0.55+0.3*depth)
			case fill <= 0:
				ch = ' '
			default:
				ch = blocks[fill]
			}
			if c != runColor {
				flush()
				runColor = c
			}
			run.WriteRune(ch)
		}
		flush()
		out[r] = b.String()
	}
	return out
}

// bar renders a horizontal meter.
func bar(frac float64, w int, c lipgloss.Color) string {
	frac = math.Max(0, math.Min(1, frac))
	full := frac * float64(w)
	n := int(full)
	parts := []rune(" ▏▎▍▌▋▊▉")
	var b strings.Builder
	b.WriteString(strings.Repeat("█", n))
	if k := int((full - float64(n)) * 8); n < w && k > 0 {
		b.WriteRune(parts[k])
		n++
	}
	return lipgloss.NewStyle().Foreground(c).Render(b.String()) + sFaint.Render(strings.Repeat("░", w-n))
}

// ---------------------------------------------------------------- formatting

func fmtBytes(b uint64) string {
	f := float64(b)
	switch {
	case f >= 1<<30:
		return fmt.Sprintf("%.2f GB", f/(1<<30))
	case f >= 1<<20:
		return fmt.Sprintf("%.1f MB", f/(1<<20))
	case f >= 1<<10:
		return fmt.Sprintf("%.1f KB", f/(1<<10))
	}
	return fmt.Sprintf("%d B", b)
}

func fmtBits(bps float64) string {
	switch {
	case bps >= 1e6:
		return fmt.Sprintf("%.2f Mbps", bps/1e6)
	case bps >= 1e3:
		return fmt.Sprintf("%.1f kbps", bps/1e3)
	}
	return fmt.Sprintf("%.0f bps", bps)
}

func fmtCount(n uint64) string {
	switch {
	case n >= 1e6:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1e4:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	}
	return fmt.Sprintf("%d", n)
}

func fmtDur(d time.Duration) string {
	s := int(d.Seconds())
	return fmt.Sprintf("%02d:%02d:%02d", s/3600, (s/60)%60, s%60)
}

func fmtMs(v float64) string {
	if v <= 0 {
		return "—"
	}
	if v < 10 {
		return fmt.Sprintf("%.2fms", v)
	}
	return fmt.Sprintf("%.1fms", v)
}

func pct(f float64) string { return fmt.Sprintf("%.2f%%", f*100) }
