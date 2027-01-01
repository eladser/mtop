package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/eladser/mtop/internal/proxy"
)

func TestCachedShown(t *testing.T) {
	n := func(v int) *int { return &v }
	tests := []struct {
		name string
		r    proxy.Request
		w    int
		want string // "" for no marker
	}{
		{"most of it", proxy.Request{PromptTk: 12743, Cached: n(12165)}, 100, "cached 95%"},
		{"none of it", proxy.Request{PromptTk: 12147, Cached: n(22)}, 100, "cached 0%"},
		{"not reported", proxy.Request{PromptTk: 12743}, 100, ""},
		{"short prompt", proxy.Request{PromptTk: 60, Cached: n(3)}, 100, ""},
		{"next to the ctx warning", proxy.Request{PromptTk: 3980, Ctx: 4096, Cached: n(3900)}, 100, "ctx 97%  cached 97%"},
		{"no room", proxy.Request{PromptTk: 12743, Cached: n(12165)}, 80, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := fixedApp()
			a.w, a.store = tt.w, proxy.NewStore(4)
			tt.r.Model, tt.r.When, tt.r.Total = "qwen3:8b", time.Now(), 2*time.Second
			a.store.Add(tt.r)
			got := stripANSI(a.requestsPane())
			if tt.want == "" && strings.Contains(got, "cached") || !strings.Contains(got, tt.want) {
				t.Errorf("want %q in\n%s", tt.want, got)
			}
			for _, l := range strings.Split(got, "\n") {
				if len([]rune(l)) > tt.w-6 {
					t.Errorf("%d columns of %d: %s", len([]rune(l)), tt.w-6, l)
				}
			}
			if stats := stripANSI(a.byModelPane()); strings.Contains(stats, "CACHED") != (tt.w == 100) {
				t.Errorf("at width %d:\n%s", tt.w, stats)
			}
		})
	}
}
