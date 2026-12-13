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
	step := flag.Duration("step", 5*time.Second, "sample interval")
	flag.Parse()
	if *dir == "" || *days <= 0 || *step <= 0 {
		flag.Usage()
		os.Exit(2)
	}
	h := seed(time.Now(), *days, *step)
	if err := storage.Save(*dir, stats.Persisted{Version: 1, ResourceHistory: h}); err != nil {
		fmt.Fprintln(os.Stderr, "seedhistory:", err)
		os.Exit(1)
	}
	fmt.Printf("wrote %d/%d/%d daily/weekly/monthly points to %s\n",
		len(h.Daily.Points), len(h.Weekly.Points), len(h.Monthly.Points), *dir)
}

// seed builds a history of days ending at now: a daily CPU/memory cycle,
// slowly growing disk usage and a 3 h gap (no samples) 4 days ago.
func seed(now time.Time, days int, step time.Duration) *stats.History {
	h := stats.NewHistory()
	rnd := rand.New(rand.NewPCG(1, 2))
	start := now.Add(-time.Duration(days) * 24 * time.Hour)
	gapEnd := now.Add(-4 * 24 * time.Hour)
	gapStart := gapEnd.Add(-gapLen)
	span := now.Sub(start).Seconds()
	for t := start; !t.After(now); t = t.Add(step) {
		if !t.Before(gapStart) && t.Before(gapEnd) {
			continue
		}
		day := float64(t.Hour()*3600+t.Minute()*60+t.Second()) / 86400
		load := math.Max(0, math.Sin(2*math.Pi*(day-0.25))) // peak mid-afternoon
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
