package ui

import (
	"fmt"
	"strings"

	"github.com/eladser/mtop/internal/gpu"
	"github.com/eladser/mtop/internal/sources"
	"github.com/eladser/mtop/internal/verdict"
)

// fitMargin is what llama.cpp's --fit leaves free on each GPU; Ollama runs
// llama-server with it, and a load that eats into it spills layers to CPU.
const fitMargin = 1 << 30

// freeVRAM is free memory summed over the GPUs, less the margin on each.
// Not ok with no GPU memory figures, or on Apple unified memory, where
// "fits on GPU" means something else.
// ponytail: sums every card it reads, CUDA_VISIBLE_DEVICES and all.
func freeVRAM(gs []gpu.Stats) (free int64, ok bool) {
	for _, g := range gs {
		if strings.HasPrefix(g.Name, "Apple") {
			return 0, false
		}
		if g.MemTotal <= 0 {
			continue
		}
		free += int64(g.MemTotal-g.MemUsed)<<20 - fitMargin
		ok = true
	}
	return free, ok
}

// fit is the largest context r could load with and stay all on GPU,
// capped at its trained context. Reloading frees r's own cache, which the
// current ctx already accounts for; the part on CPU has to find room.
// 0 when unknown, -1 when not even a small context fits.
func fit(r sources.Row, free int64, ok bool) int {
	if r.KV <= 0 || r.Ctx <= 0 || r.Mem <= 0 || !ok {
		return 0
	}
	if r.VRAM > 0 || r.CPU > 0 {
		free -= max(r.Mem-r.VRAM, 0)
	}
	n := int64(r.Ctx) + free/r.KV
	if r.CtxMax > 0 {
		n = min(n, int64(r.CtxMax))
	}
	if n < 2048 && (r.CtxMax == 0 || n < int64(r.CtxMax)) {
		return -1
	}
	return int(n)
}

// Fit is the same sum for `mtop agent`, which has no App.
func Fit(r sources.Row, gs []gpu.Stats) int {
	free, ok := freeVRAM(gs)
	return fit(r, free, ok)
}

func kTok(n int) string { return fmt.Sprintf("%dk", n/1024) }

func (a *App) fitFor(i int) int {
	if i < 0 || i >= len(a.rows) {
		return 0
	}
	free, ok := freeVRAM(a.gpus)
	return fit(a.rows[i], free, ok)
}

// fitLine is the selected row's context fit under the models table. Empty
// when unknown, or when its CPU verdict line already says it.
func (a *App) fitLine(lineW int) string {
	n := a.fitFor(a.sel)
	if v, ok := a.verdictFor(a.sel); n == 0 || ok && v.Kind == verdict.CPU {
		return ""
	}
	r := a.rows[a.sel]
	s := "ctx " + kTok(r.Ctx) + " · "
	if r.VRAM == 0 && r.CPU == 0 { // Ollama left the main model out
		s += "VRAM needs Ollama 0.41 · "
	}
	switch {
	case r.CPU > 0: // a sliver on CPU, under the verdict's 10%
		s += strings.TrimPrefix(a.cpuFit(), " · ")
	case r.CtxMax > 0 && n >= r.CtxMax: // before no-room: already at full context isn't a full GPU
		s += "full " + kTok(n) + " fits on GPU"
	case n <= r.Ctx:
		s += "no room to grow on GPU"
	default:
		s += "up to " + kTok(n) + " fits on GPU"
	}
	return "  " + trunc(s, lineW-2)
}

// cpuFit is what the CPU verdict adds: the context that would bring the
// whole model onto the GPU. Short, the verdict line gets 39 columns at 100.
func (a *App) cpuFit() string {
	switch n := a.fitFor(a.sel); {
	case n < 0:
		return " · GPU too full"
	case n > 0:
		return " · fits at ctx " + kTok(n)
	}
	return ""
}
