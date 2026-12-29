// Command seedhistory writes a state.json with 30 days of synthetic resource
// history, for screenshots and manual UI checks. It is a dev tool and is not
// part of the Docker image.
//
//	go run ./cmd/seedhistory -dir /tmp/data
package main

import (
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/stats"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/storage"
)

// hEX S totals.
const (
	totalMem = 536870912
	totalHDD = 134217728
	gapLen   = 3 * time.Hour
)

func main() {
	dir := flag.String("dir", "", "data directory to write state.json into (required)")
	days := flag.Int("days", 30, "days of history to generate")
	step := flag.Duration("step", 5*time.Second, "sample interval (traffic is only recorded for steps up to 600s)")
	clients := flag.Bool("clients", true, "seed the per-client history of the fake router's clients")
	flag.Parse()
	if *dir == "" || *days <= 0 || *step <= 0 {
		flag.Usage()
		os.Exit(2)
	}
	h := seed(time.Now(), *days, *step)
	th := seedTraffic(time.Now(), *days, *step)
	p := stats.Persisted{Version: 1, ResourceHistory: h, TrafficHistory: th}
	if *clients {
		p.ClientHistory = seedClients(time.Now(), *days, *step)
	}
	if err := storage.Save(*dir, p); err != nil {
		fmt.Fprintln(os.Stderr, "seedhistory:", err)
		os.Exit(1)
	}
	fmt.Printf("wrote %d/%d/%d daily/weekly/monthly points to %s\n",
		len(h.Daily.Points), len(h.Weekly.Points), len(h.Monthly.Points), *dir)
	fmt.Printf("wrote traffic for %d interfaces\n", len(th.Ifaces))
	if p.ClientHistory != nil {
		fmt.Printf("wrote history for %d clients\n", len(p.ClientHistory.MACs))
	}
}

// seed builds a history of days ending at now: a daily CPU/memory cycle,
// slowly growing disk usage and a 3 h gap (no samples) 4 days ago.
func seed(now time.Time, days int, step time.Duration) *stats.History {
	h := stats.NewHistory()
	rnd := rand.New(rand.NewPCG(1, 2))
	start := now.Add(-time.Duration(days) * 24 * time.Hour)
	span := now.Sub(start).Seconds()
	for t := start; !t.After(now); t = t.Add(step) {
		if inGap(t, now) {
			continue
		}
		load := load(t)
		cpu := 8 + 45*load + 10*rnd.Float64()
		memUsed := (0.35 + 0.2*load + 0.03*rnd.Float64()) * totalMem
		diskUsed := (0.15 + 0.1*t.Sub(start).Seconds()/span + 0.005*rnd.Float64()) * totalHDD
		h.Add(t, routeros.Resource{
			CPULoad:  int(cpu),
			FreeMem:  totalMem - uint64(memUsed),
			TotalMem: totalMem,
			FreeHDD:  totalHDD - uint64(diskUsed),
			TotalHDD: totalHDD,
		})
	}
	return h
}

// load is the daily activity cycle in [0,1], peaking mid-afternoon.
func load(t time.Time) float64 {
	day := float64(t.Hour()*3600+t.Minute()*60+t.Second()) / 86400
	return math.Max(0, math.Sin(2*math.Pi*(day-0.25)))
}

// inGap reports whether t is inside the 3 h gap 4 days before now.
func inGap(t, now time.Time) bool {
	end := now.Add(-4 * 24 * time.Hour)
	return !t.Before(end.Add(-gapLen)) && t.Before(end)
}

// seedIfaces are the RouterOS-graphed interfaces of the test router with
// peak IN/OUT bit rates.
var seedIfaces = []struct {
	name    string
	in, out float64
}{
	{"lan_bridge", 8e6, 30e6}, {"lte1", 2e4, 1e4}, {"vlan10", 6e6, 25e6}, {"vlan20", 2e5, 4e5}, {"wan_eth1", 32e6, 9e6},
}

// seedTraffic builds per-interface traffic of days ending at now, following
// the daily cycle with a few short bursts (for the peak graphs), with the
// same gap as seed.
func seedTraffic(now time.Time, days int, step time.Duration) *stats.TrafficHistory {
	h := stats.NewTrafficHistory()
	var names []string
	for _, f := range seedIfaces {
		names = append(names, f.name)
	}
	h.SetGraphed(names)
	rnd := rand.New(rand.NewPCG(3, 4))
	sec := step.Seconds()
	burst := make([]time.Time, len(seedIfaces)) // end of the current burst
	for t := now.Add(-time.Duration(days) * 24 * time.Hour); !t.After(now); t = t.Add(step) {
		if inGap(t, now) {
			continue
		}
		l := load(t)
		for i, f := range seedIfaces {
			// about 6 bursts a day of 1-5 min near the interface's max rate
			if t.After(burst[i]) && rnd.Float64() < 6*sec/86400 {
				burst[i] = t.Add(time.Duration(60+rnd.IntN(241)) * time.Second)
			}
			k := 0.05 + 0.95*l*(0.6+0.4*rnd.Float64())
			if !t.After(burst[i]) {
				k = 0.8 + 0.2*rnd.Float64()
			}
			h.Add(t, f.name, uint64(f.in*k*sec/8), uint64(f.out*k*sec/8), sec)
		}
	}
	return h
}

// bump is a daily peak in [0,1] centred on hour h (local time of t) with a
// width of w hours.
func bump(t time.Time, h, w float64) float64 {
	d := math.Abs(float64(t.Hour()) + float64(t.Minute())/60 - h)
	d = math.Min(d, 24-d)
	return math.Exp(-(d / w) * (d / w))
}

// seedClientsTbl are the fake router's clients (internal/routeros/fake) with
// peak download (in) and upload (out) bit rates, the idle share of the peak
// and the daily shape of their activity in [0,1].
var seedClientsTbl = []struct {
	mac     string
	in, out float64
	idle    float64
	shape   func(time.Time) float64
}{
	{"02:00:00:00:00:01", 12e6, 2e6, 0.02, func(t time.Time) float64 { return bump(t, 20.5, 2) }}, // phone: evenings
	{"02:00:00:00:00:02", 1.5e6, 1e6, 0.3, load},                                                  // pihole: DNS follows the household
	{"02:00:00:00:00:03", 8e6, 1e6, 0.01, func(t time.Time) float64 { return bump(t, 19, 1.5) }},  // tablet: early evening
	{"02:00:00:00:00:04", 2e4, 2e4, 1, func(time.Time) float64 { return 0 }},                      // managed switch: constant management traffic
	{"02:00:00:00:00:05", 20e6, 8e6, 0.01, func(t time.Time) float64 { // laptop: work hours on weekdays
		if wd := t.Weekday(); wd == time.Saturday || wd == time.Sunday {
			return 0.1 * bump(t, 15, 2)
		}
		return bump(t, 12.5, 3)
	}},
	{"02:00:00:00:00:06", 5e4, 3e4, 1, func(time.Time) float64 { return 0 }},                         // iot-plug: low constant
	{"02:00:00:00:00:07", 2e5, 5e4, 0.05, func(t time.Time) float64 { return bump(t, 10, 1) }},       // printer: morning jobs
	{"02:00:00:00:00:08", 25e6, 5e5, 0.005, func(t time.Time) float64 { return bump(t, 21.5, 1.5) }}, // smart-tv: evening streaming
}

// seedClients builds the per-client 2 h history of days ending at now, with
// the same gap as seed.
func seedClients(now time.Time, days int, step time.Duration) *stats.ClientHistory {
	h := stats.NewClientHistory()
	rnd := rand.New(rand.NewPCG(5, 6))
	sec := step.Seconds()
	perMAC := make(map[string]stats.Bytes, len(seedClientsTbl))
	for t := now.Add(-time.Duration(days) * 24 * time.Hour); !t.After(now); t = t.Add(step) {
		if inGap(t, now) {
			continue
		}
		for _, c := range seedClientsTbl {
			k := c.idle + (1-c.idle)*c.shape(t)*(0.6+0.4*rnd.Float64())
			perMAC[c.mac] = stats.Bytes{Rx: uint64(c.in * k * sec / 8), Tx: uint64(c.out * k * sec / 8)}
		}
		h.Add(t, perMAC, sec)
	}
	return h
}
