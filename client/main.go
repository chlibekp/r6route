// r6route: multipath UDP game accelerator client.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"os/signal"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/chlibekp/r6route/client/internal/capture"
	"github.com/chlibekp/r6route/client/internal/config"
	"github.com/chlibekp/r6route/client/internal/sysopt"
	"github.com/chlibekp/r6route/client/internal/tunnel"
	"github.com/chlibekp/r6route/client/internal/ui"
)

var version = "dev"

var (
	stTitle = lipgloss.NewStyle().Foreground(lipgloss.Color("#A970FF")).Bold(true)
	stDim   = lipgloss.NewStyle().Foreground(lipgloss.Color("#5C6773"))
	stOK    = lipgloss.NewStyle().Foreground(lipgloss.Color("#3DDC97")).Bold(true)
	stErr   = lipgloss.NewStyle().Foreground(lipgloss.Color("#FF5C5C")).Bold(true)
	stWarn  = lipgloss.NewStyle().Foreground(lipgloss.Color("#FFD166"))
	stText  = lipgloss.NewStyle().Foreground(lipgloss.Color("#D8DEE9"))
	stCyan  = lipgloss.NewStyle().Foreground(lipgloss.Color("#00E5FF")).Bold(true)
)

func main() {
	args := os.Args[1:]
	cmd := "connect"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "connect", "run", "start":
		err = cmdConnect(args)
	case "setup":
		err = cmdSetup(args)
	case "ping", "probe":
		err = cmdPing(args)
	case "optimize":
		err = cmdOptimize(args)
	case "version", "--version":
		fmt.Println("r6route", version, runtime.GOOS+"/"+runtime.GOARCH)
	case "help", "-h", "--help":
		usage()
	default:
		usage()
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "\n "+stErr.Render("✖ error: ")+stText.Render(err.Error()))
		pauseIfDoubleClicked()
		os.Exit(1)
	}
}

func usage() {
	fmt.Println(stTitle.Render(" r6route") + stDim.Render(" — multipath UDP game accelerator  ") + stDim.Render(version))
	fmt.Println(`
 usage:
   r6route [connect] [flags]    start boosting (default; double-click friendly)
   r6route setup                 create / edit r6route.json interactively
   r6route ping                  benchmark every relay in the config
   r6route optimize [--revert]   Windows: install DSCP/QoS policies for low latency
   r6route version

 connect flags:
   --config PATH       config file (default: r6route.json next to the exe)
   --server HOST:PORT  relay to use (overrides config / auto selection)
   --key SECRET        relay key
   --paths N           parallel UDP paths (1-8)
   --dup N             copies of every packet (1-8)
   --bind IP,IP        spread paths over these local IPs (multi-NIC bonding)
   --process A,B       game executables to capture
   --forward L=R       portable mode: tunnel local UDP port L to target R
                       e.g. 127.0.0.1:9000=203.0.113.7:27015
   --plain             log lines instead of the dashboard
   --no-discord        don't show Discord Rich Presence`)
}

type connectFlags struct {
	config, server, key, bind, process, forward string
	paths, dup                                  int
	plain, noDiscord                            bool
}

func cmdConnect(args []string) error {
	var f connectFlags
	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	fs.StringVar(&f.config, "config", config.DefaultPath(), "")
	fs.StringVar(&f.server, "server", "", "")
	fs.StringVar(&f.key, "key", "", "")
	fs.StringVar(&f.bind, "bind", "", "")
	fs.StringVar(&f.process, "process", "", "")
	fs.StringVar(&f.forward, "forward", "", "")
	fs.IntVar(&f.paths, "paths", 0, "")
	fs.IntVar(&f.dup, "dup", 0, "")
	fs.BoolVar(&f.plain, "plain", false, "")
	fs.BoolVar(&f.noDiscord, "no-discord", false, "")
	fs.Usage = usage
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(f.config)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s: %w", f.config, err)
	}
	if errors.Is(err, os.ErrNotExist) && f.server == "" {
		fmt.Println(stWarn.Render(" no config found at " + f.config + " — let's create one"))
		if cfg, err = setupWizard(f.config, cfg); err != nil {
			return err
		}
	}
	if f.key != "" {
		cfg.Key = f.key
	}
	if f.paths > 0 {
		cfg.Paths = f.paths
	}
	if f.dup > 0 {
		cfg.Dup = f.dup
	}
	if f.bind != "" {
		cfg.Bind = splitList(f.bind)
	}
	if f.process != "" {
		cfg.Processes = splitList(f.process)
	}
	if f.server != "" {
		cfg.Servers = []config.Server{{Name: "relay", Addr: f.server}}
	}
	if len(cfg.Servers) == 0 || cfg.Key == "" {
		return errors.New("no relay configured: run `r6route setup` or pass --server and --key")
	}
	var binds []netip.Addr
	for _, b := range cfg.Bind {
		a, err := netip.ParseAddr(b)
		if err != nil || !a.Is4() {
			return fmt.Errorf("bind %q: need an IPv4 address", b)
		}
		binds = append(binds, a)
	}

	// WinDivert needs admin: relaunch elevated (UAC prompt) when needed.
	if f.forward == "" && runtime.GOOS == "windows" && !sysopt.IsAdmin() {
		fmt.Println(stWarn.Render(" administrator rights are needed to capture game traffic — requesting elevation…"))
		if err := sysopt.Elevate(); err != nil {
			return fmt.Errorf("elevation failed: %w (right-click r6route.exe → Run as administrator)", err)
		}
		return nil
	}

	sysopt.Tune(cfg.HighPriority, cfg.TimerResolution)

	srv := cfg.Servers[0]
	if len(cfg.Servers) > 1 {
		fmt.Println(stTitle.Render(" ⇄ ") + stText.Render("finding the fastest relay…"))
		res := probeAll(cfg.Servers, cfg.Key, 5)
		best := -1
		for i, r := range res {
			if r.Err == nil && (best < 0 || r.Med < res[best].Med) {
				best = i
			}
		}
		printProbe(cfg.Servers, res)
		if best < 0 {
			return errors.New("no relay answered")
		}
		srv = cfg.Servers[best]
	}

	var c capture.Capture
	if f.forward != "" {
		c, err = capture.NewForward(f.forward)
	} else {
		c, err = capture.NewDivert(cfg.Processes)
	}
	if err != nil {
		return err
	}
	defer c.Close()

	eng := tunnel.New(tunnel.Config{
		Server:     srv.Addr,
		ServerName: srv.Name,
		Key:        cfg.Key,
		Paths:      cfg.Paths,
		Dup:        cfg.Dup,
		Bind:       binds,
		PingEvery:  time.Duration(cfg.PingIntervalMs) * time.Millisecond,
	}, c)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var runErr error
	var wg sync.WaitGroup
	wg.Add(1)
	var prog *tea.Program
	var progMu sync.Mutex
	go func() {
		defer wg.Done()
		if err := eng.Run(ctx); err != nil {
			runErr = err
			progMu.Lock()
			if prog != nil {
				prog.Quit()
			}
			progMu.Unlock()
			cancel()
		}
	}()

	if appID := firstNonEmpty(cfg.DiscordAppID, discordAppID); cfg.DiscordPresence && !f.noDiscord && appID != "" {
		wg.Add(1)
		go func() { defer wg.Done(); runPresence(ctx, appID, eng) }()
	}

	if f.plain {
		fmt.Println(stTitle.Render(" r6route ") + stDim.Render(version) + stText.Render(" boosting via "+srv.Addr))
		ui.Plain(ctx, eng, os.Stdout)
	} else {
		progMu.Lock()
		prog = tea.NewProgram(ui.New(eng, version), tea.WithAltScreen(), tea.WithContext(ctx))
		progMu.Unlock()
		if _, err := prog.Run(); err != nil && !errors.Is(err, tea.ErrProgramKilled) && !errors.Is(err, context.Canceled) {
			cancel()
			wg.Wait()
			return err
		}
	}
	cancel()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
	if runErr != nil {
		return runErr
	}
	s := eng.Snapshot()
	fmt.Printf(" %s session over · ↑ %d pkts ↓ %d pkts · %d packets rescued by multipath\n",
		stOK.Render("✔"), s.UpPkts, s.DownPkts, s.TotalRescued)
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ---------------------------------------------------------------- setup

func cmdSetup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	path := fs.String("config", config.DefaultPath(), "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err = setupWizard(*path, cfg)
	return err
}

func setupWizard(path string, cfg config.Config) (config.Config, error) {
	in := bufio.NewReader(os.Stdin)
	ask := func(q, def string) string {
		d := ""
		if def != "" {
			d = stDim.Render(" [" + def + "]")
		}
		fmt.Print(" " + stCyan.Render("?") + " " + stText.Render(q) + d + " " + stDim.Render("› "))
		line, _ := in.ReadString('\n')
		line = strings.TrimSpace(line)
		if line == "" {
			return def
		}
		return line
	}
	fmt.Println()
	fmt.Println(stTitle.Render(" r6route setup"))
	fmt.Println(stDim.Render(" You need a relay running r6route-server close to the game's data center."))
	fmt.Println()
	def := ""
	defName := ""
	if len(cfg.Servers) > 0 {
		def, defName = cfg.Servers[0].Addr, cfg.Servers[0].Name
	}
	addr := ask("relay address (host:port)", def)
	if addr == "" {
		return cfg, errors.New("relay address is required")
	}
	if !strings.Contains(addr, ":") {
		addr += ":7000"
	}
	name := ask("name for this relay", firstNonEmpty(defName, "relay"))
	key := ask("relay key", cfg.Key)
	if key == "" {
		return cfg, errors.New("key is required")
	}
	cfg.Key = key
	cfg.Servers = []config.Server{{Name: name, Addr: addr}}

	fmt.Print(" " + stDim.Render("testing relay… "))
	r := tunnel.Probe(addr, key, 5, 50*time.Millisecond)
	if r.Err != nil {
		fmt.Println(stErr.Render("✖ " + r.Err.Error()))
		if strings.ToLower(ask("save anyway? (y/n)", "n")) != "y" {
			return cfg, errors.New("setup aborted")
		}
	} else {
		fmt.Println(stOK.Render(fmt.Sprintf("✔ %.1f ms", float64(r.Med.Microseconds())/1000)))
	}
	if err := config.Save(path, cfg); err != nil {
		return cfg, err
	}
	fmt.Println(" " + stOK.Render("✔") + stText.Render(" saved ") + stDim.Render(path))
	fmt.Println(stDim.Render("   add more relays to \"servers\" in that file — the fastest one is picked automatically."))
	fmt.Println()
	return cfg, nil
}

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}

// ---------------------------------------------------------------- ping

func cmdPing(args []string) error {
	fs := flag.NewFlagSet("ping", flag.ContinueOnError)
	path := fs.String("config", config.DefaultPath(), "")
	server := fs.String("server", "", "")
	key := fs.String("key", "", "")
	count := fs.Int("n", 20, "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*path)
	if err != nil && *server == "" {
		return fmt.Errorf("%s: %w", *path, err)
	}
	if *server != "" {
		cfg.Servers = []config.Server{{Name: "relay", Addr: *server}}
	}
	if *key != "" {
		cfg.Key = *key
	}
	fmt.Println(stTitle.Render(" ⇄ ") + stText.Render(fmt.Sprintf("probing %d relay(s), %d packets each…", len(cfg.Servers), *count)))
	printProbe(cfg.Servers, probeAll(cfg.Servers, cfg.Key, *count))
	return nil
}

func probeAll(servers []config.Server, key string, n int) []tunnel.ProbeResult {
	res := make([]tunnel.ProbeResult, len(servers))
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Add(1)
		go func(i int, s config.Server) {
			defer wg.Done()
			res[i] = tunnel.Probe(s.Addr, key, n, 30*time.Millisecond)
		}(i, s)
	}
	wg.Wait()
	return res
}

func printProbe(servers []config.Server, res []tunnel.ProbeResult) {
	idx := make([]int, len(res))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool {
		ra, rb := res[idx[a]], res[idx[b]]
		if (ra.Err == nil) != (rb.Err == nil) {
			return ra.Err == nil
		}
		return ra.Med < rb.Med
	})
	ms := func(d time.Duration) string { return fmt.Sprintf("%6.1f ms", float64(d.Microseconds())/1000) }
	fmt.Println()
	fmt.Println(stDim.Render(fmt.Sprintf("   %-16s %-22s %10s %10s %10s %6s", "RELAY", "ADDRESS", "MEDIAN", "BEST", "JITTER", "LOSS")))
	for rank, i := range idx {
		r := res[i]
		mark := "  "
		if rank == 0 && r.Err == nil {
			mark = stOK.Render("★ ")
		}
		if r.Err != nil {
			fmt.Printf(" %s%-16s %-22s %s\n", mark, servers[i].Name, servers[i].Addr, stErr.Render(r.Err.Error()))
			continue
		}
		loss := 100 * float64(r.Sent-r.Got) / float64(r.Sent)
		fmt.Printf(" %s%-16s %-22s %s %s %s %5.1f%%\n", mark, servers[i].Name, r.Addr,
			stCyan.Render(ms(r.Med)), stText.Render(ms(r.Min)), stText.Render(ms(r.Jitter)), loss)
	}
	fmt.Println()
}
