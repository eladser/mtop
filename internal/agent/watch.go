package agent

import (
	"time"

	"github.com/eladser/mtop/internal/gpu"
)

// Usage is what the GPUs went through while the tasks ran, everything else
// on them included.
type Usage struct {
	Peak     int     // MiB in use, all cards
	Total    int     // MiB
	Joules   float64 // 0 when the driver doesn't give power
	Throttle uint8   // gpu.Throttle* bits
}

// Watch polls read until the returned function is called.
func Watch(read func() ([]gpu.Stats, error), every time.Duration) func() Usage {
	stop, done := make(chan struct{}), make(chan Usage)
	go func() {
		var u Usage
		var deb gpu.Debounce
		tk := time.NewTicker(every)
		defer tk.Stop()
		last := time.Now()
		sample := func() {
			gs, err := read()
			now := time.Now()
			if err != nil {
				return
			}
			used, total, watts := 0, 0, 0.0
			for _, g := range gs {
				used += g.MemUsed
				total += g.MemTotal
				watts += g.Power
			}
			for _, t := range deb.Update(gs) {
				u.Throttle |= t
			}
			u.Peak, u.Total = max(u.Peak, used), total
			u.Joules += watts * now.Sub(last).Seconds()
			last = now
		}
		for {
			select {
			case <-tk.C:
				sample()
			case <-stop:
				sample()
				done <- u
				return
			}
		}
	}()
	return func() Usage { close(stop); return <-done }
}
