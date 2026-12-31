package ui

import (
	"strings"
	"testing"

	"github.com/eladser/mtop/internal/gpu"
	"github.com/eladser/mtop/internal/sources"
	"github.com/eladser/mtop/internal/verdict"
)

const mib = 1 << 20

func fitOn(r sources.Row, gs []gpu.Stats) int {
	free, ok := freeVRAM(gs)
	return fit(r, free, ok)
}

// qwen3:0.6b on a 5090 under Ollama 0.32.13 with OLLAMA_NUM_PARALLEL=8:
// at ctx 40960 it was 24% on CPU. Reloaded at 29423 and 32495 it was all on
// GPU, at 36591 14% on CPU again. The fit has to land below the spill.
func TestFitMeasured(t *testing.T) {
	r := sources.Row{Ctx: 40960, CtxMax: 40960, Mem: 38650 * mib, VRAM: 29346 * mib, CPU: 24, KV: 114688*8 + 114688/16}
	g := []gpu.Stats{{Name: "NVIDIA GeForce RTX 5090", MemTotal: 32607, MemUsed: 31878}}
	n := fitOn(r, g)
	if n < 29423 || n >= 36591 {
		t.Fatalf("fit %d, want at least 29423 (fit on GPU) and under 36591 (spilled)", n)
	}
}

func TestFit(t *testing.T) {
	q := sources.Row{Ctx: 4096, CtxMax: 40960, Mem: 930 * mib, VRAM: 930 * mib, KV: 114688 + 114688/16}
	big := sources.Row{Ctx: 4096, Mem: 20 << 30, VRAM: 12 << 30, CPU: 40, KV: 262144}
	g := func(total, used int) []gpu.Stats { return []gpu.Stats{{Name: "GPU", MemTotal: total, MemUsed: used}} }
	tests := []struct {
		name string
		r    sources.Row
		gs   []gpu.Stats
		want int
	}{
		{"room for all of it, capped at trained", q, g(24576, 4000), 40960},
		// 2 GiB free, 1 GiB kept: 1 GiB more at 121856 B/token
		{"some room", sources.Row{Ctx: 4096, Mem: 5 << 30, VRAM: 5 << 30, KV: 121856}, g(24576, 22528), 4096 + (1<<30)/121856},
		{"weights alone too big", big, g(12288, 12000), -1},
		{"no kv", sources.Row{Ctx: 4096, Mem: 1, VRAM: 1}, g(24576, 0), 0},
		{"no gpu stats", q, nil, 0},
		{"apple unified memory", q, []gpu.Stats{{Name: "Apple Silicon (unified memory)", MemTotal: 65536, MemUsed: 1000}}, 0},
		// 2048-1024 free on one, 1024-1024 on the other: 1024 MiB at 1 MiB a token
		{"two gpus add up, a margin each", sources.Row{Ctx: 1024, Mem: 1 << 30, VRAM: 1 << 30, KV: 1 << 20},
			[]gpu.Stats{{MemTotal: 4096, MemUsed: 2048}, {MemTotal: 4096, MemUsed: 3072}}, 2048},
		// one card under its margin takes room from the other
		{"a gpu under its margin", sources.Row{Ctx: 4096, Mem: 1 << 30, VRAM: 1 << 30, KV: 1 << 20},
			[]gpu.Stats{{MemTotal: 4096, MemUsed: 1024}, {MemTotal: 4096, MemUsed: 3584}}, 4096 + 2048 - 512},
		{"free adds up to exactly 0 is still known", sources.Row{Ctx: 4096, Mem: 1 << 30, VRAM: 1 << 30, KV: 1 << 20},
			[]gpu.Stats{{MemTotal: 4096, MemUsed: 3072}}, 4096},
		{"a gpu with no memory figure is skipped", q, []gpu.Stats{{Name: "igpu"}, {Name: "GPU", MemTotal: 24576, MemUsed: 4000}}, 40960},
		// size is wrong when Ollama left the main model out, don't look for room for it
		{"vram unknown", sources.Row{Ctx: 4096, Mem: 1 << 30, KV: 1 << 20},
			[]gpu.Stats{{MemTotal: 4096, MemUsed: 1024}}, 4096 + 2048},
		{"all on cpu", sources.Row{Ctx: 4096, Mem: 1 << 30, CPU: 100, KV: 1 << 20},
			[]gpu.Stats{{MemTotal: 4096, MemUsed: 1024}}, 4096 + 1024},
		{"vram over size doesn't add room", sources.Row{Ctx: 4096, Mem: 1 << 30, VRAM: 2 << 30, KV: 1 << 20},
			[]gpu.Stats{{MemTotal: 4096, MemUsed: 3072}}, 4096},
		{"trained context under 2k, all of it fits", sources.Row{Ctx: 1024, CtxMax: 1024, Mem: 1 << 30, VRAM: 1 << 30, KV: 1 << 20},
			[]gpu.Stats{{MemTotal: 8192, MemUsed: 1024}}, 1024},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := fitOn(tt.r, tt.gs); got != tt.want {
				t.Fatalf("fit = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestFitLines(t *testing.T) {
	gs := []gpu.Stats{{Name: "GPU", MemTotal: 24576, MemUsed: 20000}}
	rows := []sources.Row{
		{Name: "llama3.1:8b", From: "ollama", Ctx: 4096, CtxMax: 131072, Mem: 6 << 30, VRAM: 6 << 30, KV: 139264},
		{Name: "qwen3:32b", From: "ollama", Ctx: 32768, CtxMax: 40960, Mem: 28 << 30, VRAM: 17 << 30, CPU: 39, KV: 278528},
		{Name: "qwen3:0.6b", From: "ollama", Ctx: 4096, CtxMax: 32768, Mem: 1 << 30, VRAM: 1 << 30, KV: 121856},
		{Name: "gpt-oss-20b", From: "llama.cpp", Ctx: 32768},
		// llama.cpp --fit loads at the full trained context when it fits
		{Name: "qwen3-0.6b", From: "llama.cpp", Ctx: 40960, CtxMax: 40960, Mem: 5 << 30, VRAM: 5 << 30, KV: 114688},
		{Name: "gemma4:12b", From: "ollama", Ctx: 4096, CtxMax: 131072, Mem: 1 << 30, KV: 139264},
	}
	a := &App{rows: rows, gpus: gs, verdicts: map[string]verdict.Verdict{
		rowKey(rows[1]): {Kind: verdict.CPU, Level: verdict.Red, Text: "39% of model on CPU"},
	}}
	tests := []struct {
		sel           int
		fit, verdLine string
	}{
		{0, "  ctx 4k · up to 30k fits on GPU", ""},
		{1, "", "  ↳ 39% of model on CPU · fits at ctx 3k"},
		{2, "  ctx 4k · full 32k fits on GPU", ""},
		{3, "", ""},
		{4, "  ctx 40k · full 40k fits on GPU", ""},
		{5, "  ctx 4k · VRAM needs Ollama 0.41 · up to 30k fits on GPU", ""},
	}
	for _, tt := range tests {
		a.sel = tt.sel
		if got := a.fitLine(60); got != tt.fit {
			t.Errorf("row %d fitLine = %q, want %q", tt.sel, got, tt.fit)
		}
		if got := a.verdictLine(60); got != tt.verdLine {
			t.Errorf("row %d verdictLine = %q, want %q", tt.sel, got, tt.verdLine)
		}
	}
	a.sel = 0
	if !strings.Contains(a.modelsPane(64), "ctx 4k · up to 30k fits on GPU") {
		t.Error("models pane doesn't show the selected row's fit")
	}
}

func TestFitLinesFullGPU(t *testing.T) {
	gs := []gpu.Stats{{Name: "GPU", MemTotal: 24576, MemUsed: 24000}} // under the 1 GiB margin
	rows := []sources.Row{
		{Name: "a", From: "ollama", Ctx: 8192, CtxMax: 40960, Mem: 1 << 30, VRAM: 1 << 30, KV: 121856},
		{Name: "b", From: "ollama", Ctx: 32768, CtxMax: 40960, Mem: 10 << 30, VRAM: 9728 << 20, CPU: 5, KV: 156672},
		{Name: "c", From: "ollama", Ctx: 4096, Mem: 20 << 30, VRAM: 12 << 30, CPU: 40, KV: 262144},
	}
	a := &App{rows: rows, gpus: gs, verdicts: map[string]verdict.Verdict{
		rowKey(rows[2]): {Kind: verdict.CPU, Level: verdict.Red, Text: "40% of model on CPU"},
	}}
	want := []string{"  ctx 8k · no room to grow on GPU", "  ctx 32k · fits at ctx 25k", ""}
	for i, w := range want {
		a.sel = i
		if got := a.fitLine(60); got != w {
			t.Errorf("row %d fitLine = %q, want %q", i, got, w)
		}
	}
	if got := a.verdictLine(43); got != "  ↳ 40% of model on CPU · GPU too full" {
		t.Errorf("verdictLine = %q", got)
	}
}
