// r6sim is a test harness for r6route: a fake game server (echo), a fake
// game client (sends a 64 Hz stream and measures RTT/loss/jitter) and a bad
// network simulator (proxy with independent random loss, delay and jitter per
// port) to put between the client and the relay.
//
//	r6sim echo  --listen 127.0.0.1:19000
//	r6sim proxy --map 17100=127.0.0.1:17000,17101=127.0.0.1:17001 --loss 3 --delay 15ms --jitter 8ms
//	r6sim game  --target 127.0.0.1:18000 --rate 64 --duration 20s
package main

import (
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println("usage: r6sim echo|proxy|game [flags]")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "echo":
		echo(os.Args[2:])
	case "proxy":
		proxy(os.Args[2:])
	case "game":
		game(os.Args[2:])
	default:
		fmt.Println("unknown mode")
		os.Exit(2)
	}
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func echo(args []string) {
	fs := flag.NewFlagSet("echo", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:19000", "")
	fs.Parse(args)
	a, err := net.ResolveUDPAddr("udp4", *listen)
	must(err)
	c, err := net.ListenUDP("udp4", a)
	must(err)
	fmt.Println("echo listening on", c.LocalAddr())
	buf := make([]byte, 65536)
	for {
		n, from, err := c.ReadFromUDP(buf)
		if err != nil {
			return
		}
		c.WriteToUDP(buf[:n], from)
	}
}

// ---------------------------------------------------------------- proxy

type impair struct {
	loss          float64
	delay, jitter time.Duration
	burst         float64 // probability that a loss starts a burst
}

func (im impair) send(c *net.UDPConn, b []byte, to *net.UDPAddr, state *bool) {
	if im.loss > 0 {
		// Gilbert-Elliott-ish: once in a burst, keep dropping with 50%
		if *state {
			if rand.Float64() < 0.5 {
				return
			}
			*state = false
		}
		if rand.Float64() < im.loss {
			if rand.Float64() < im.burst {
				*state = true
			}
			return
		}
	}
	d := im.delay
	if im.jitter > 0 {
		d += time.Duration(rand.ExpFloat64() * float64(im.jitter))
	}
	pkt := append([]byte(nil), b...)
	if d <= 0 {
		c.WriteToUDP(pkt, to)
		return
	}
	time.AfterFunc(d, func() { c.WriteToUDP(pkt, to) })
}

func proxy(args []string) {
	fs := flag.NewFlagSet("proxy", flag.ExitOnError)
	maps := fs.String("map", "", "listenPort=target,...")
	loss := fs.Float64("loss", 0, "random loss percent per direction")
	burst := fs.Float64("burst", 0.3, "probability a loss turns into a burst")
	delay := fs.Duration("delay", 0, "one-way base delay")
	jitter := fs.Duration("jitter", 0, "mean extra one-way delay (exponential)")
	bad := fs.String("bad", "", "comma list of listen ports that get 3x the impairment")
	fs.Parse(args)
	badSet := map[string]bool{}
	for _, b := range strings.Split(*bad, ",") {
		badSet[strings.TrimSpace(b)] = true
	}
	var wg sync.WaitGroup
	for _, m := range strings.Split(*maps, ",") {
		lp, target, ok := strings.Cut(m, "=")
		if !ok {
			must(fmt.Errorf("bad map %q", m))
		}
		im := impair{loss: *loss / 100, delay: *delay, jitter: *jitter, burst: *burst}
		if badSet[lp] {
			im.loss *= 3
			im.jitter *= 3
		}
		ta, err := net.ResolveUDPAddr("udp4", target)
		must(err)
		la, err := net.ResolveUDPAddr("udp4", "127.0.0.1:"+lp)
		must(err)
		lc, err := net.ListenUDP("udp4", la)
		must(err)
		fmt.Printf("proxy %s -> %s  loss %.1f%% delay %s jitter %s\n", la, ta, im.loss*100, im.delay, im.jitter)
		wg.Add(1)
		go func() {
			defer wg.Done()
			var mu sync.Mutex
			ups := map[string]*net.UDPConn{}
			buf := make([]byte, 65536)
			upState := false
			for {
				n, from, err := lc.ReadFromUDP(buf)
				if err != nil {
					return
				}
				mu.Lock()
				uc := ups[from.String()]
				if uc == nil {
					uc, err = net.DialUDP("udp4", nil, ta)
					must(err)
					ups[from.String()] = uc
					go func(uc *net.UDPConn, client *net.UDPAddr) {
						b := make([]byte, 65536)
						downState := false
						for {
							n, err := uc.Read(b)
							if err != nil {
								if errors.Is(err, net.ErrClosed) {
									return
								}
								continue // ECONNREFUSED while the target restarts
							}
							im.send(lc, b[:n], client, &downState)
						}
					}(uc, from)
				}
				mu.Unlock()
				// upstream: impair then write via the per-client socket
				if im.loss > 0 && (upState || rand.Float64() < im.loss) {
					if upState {
						upState = rand.Float64() < 0.5
					} else if rand.Float64() < im.burst {
						upState = true
					}
					continue
				}
				pkt := append([]byte(nil), buf[:n]...)
				d := im.delay
				if im.jitter > 0 {
					d += time.Duration(rand.ExpFloat64() * float64(im.jitter))
				}
				time.AfterFunc(d, func() { uc.Write(pkt) })
			}
		}()
	}
	wg.Wait()
}

// ---------------------------------------------------------------- game

func game(args []string) {
	fs := flag.NewFlagSet("game", flag.ExitOnError)
	target := fs.String("target", "127.0.0.1:18000", "")
	rate := fs.Int("rate", 64, "packets per second")
	size := fs.Int("size", 120, "payload bytes")
	dur := fs.Duration("duration", 15*time.Second, "")
	fs.Parse(args)
	ta, err := net.ResolveUDPAddr("udp4", *target)
	must(err)
	c, err := net.DialUDP("udp4", nil, ta)
	must(err)
	start := time.Now()
	total := int(dur.Seconds() * float64(*rate))
	sent := make([]time.Duration, total)
	rtts := make([]time.Duration, total)
	got := make([]bool, total)
	var mu sync.Mutex
	done := make(chan struct{})
	go func() {
		b := make([]byte, 65536)
		for {
			n, err := c.Read(b)
			if err != nil {
				close(done)
				return
			}
			if n < 8 {
				continue
			}
			i := int(binary.LittleEndian.Uint32(b))
			if i < total {
				mu.Lock()
				if !got[i] {
					got[i] = true
					rtts[i] = time.Since(start) - sent[i]
				}
				mu.Unlock()
			}
		}
	}()
	pkt := make([]byte, max(8, *size))
	iv := time.Second / time.Duration(*rate)
	for i := 0; i < total; i++ {
		binary.LittleEndian.PutUint32(pkt, uint32(i))
		mu.Lock()
		sent[i] = time.Since(start)
		mu.Unlock()
		c.Write(pkt)
		time.Sleep(time.Until(start.Add(time.Duration(i+1) * iv)))
	}
	time.Sleep(time.Second)
	c.Close()
	<-done
	var rs []float64
	lost := 0
	for i := 0; i < total; i++ {
		if got[i] {
			rs = append(rs, float64(rtts[i].Microseconds())/1000)
		} else {
			lost++
		}
	}
	if len(rs) == 0 {
		fmt.Println("RESULT no replies")
		return
	}
	var jit, sum float64
	for i, v := range rs {
		sum += v
		if i > 0 {
			jit += math.Abs(v - rs[i-1])
		}
	}
	sorted := append([]float64(nil), rs...)
	sort.Float64s(sorted)
	q := func(p float64) float64 { return sorted[int(p*float64(len(sorted)-1))] }
	fmt.Printf("RESULT sent=%d lost=%d (%.2f%%) rtt avg=%.2fms p50=%.2fms p95=%.2fms p99=%.2fms max=%.2fms jitter=%.2fms\n",
		total, lost, 100*float64(lost)/float64(total), sum/float64(len(rs)), q(.5), q(.95), q(.99), sorted[len(sorted)-1],
		jit/float64(max(1, len(rs)-1)))
}
