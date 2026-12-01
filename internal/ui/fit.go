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

// freeVRAM is free memory summed over the GPUs, 0 when unknown or when
// it's Apple unified memory, where "fits on GPU" means something else.
func freeVRAM(gs []gpu.Stats) int64 {
	var free int64
	for _, g := range gs {
		if g.MemTotal <= 0 || strings.HasPrefix(g.Name, "Apple") {
			return 0
		}
		free += int64(g.MemTotal-g.MemUsed)<<20 - fitMargin
	}
	return free
}

// fit is the largest context r could load with and stay all on GPU,
// capped at its trained context. Reloading frees r's own cache, which the
// current ctx already accounts for; the part on CPU has to find room.
// 0 when unknown, -1 when not even a small context fits.
func fit(r sources.Row, free int64) int {
	if r.KV <= 0 || r.Ctx <= 0 || r.Mem <= 0 || free == 0 {
		return 0
	}
	n := int64(r.Ctx) + (free-(r.Mem-r.VRAM))/r.KV
	if r.CtxMax > 0 {
		n = min(n, int64(r.CtxMax))
	}
	if n < 2048 {
		return -1
	}
	return int(n)
}

func kTok(n int) string { return fmt.Sprintf("%dk", n/1024) }

func (a *App) fitFor(i int) int {
	if i < 0 || i >= len(a.rows) {
		return 0
	}
	return fit(a.rows[i], freeVRAM(a.gpus))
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
	switch {
	case r.CPU > 0: // a sliver on CPU, under the verdict's 10%
		s += strings.TrimPrefix(a.cpuFit(), " · ")
	case n <= r.Ctx:
		s += "no room to grow on GPU"
	case r.CtxMax > 0 && n >= r.CtxMax:
		s += "full " + kTok(n) + " fits on GPU"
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
