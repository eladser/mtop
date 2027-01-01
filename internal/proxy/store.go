package proxy

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

type Request struct {
	When       time.Time
	Path       string
	Model      string
	PromptTk   int
	Cached     *int `json:",omitempty"` // how much of PromptTk the server already had, nil if it doesn't say
	OutTk      int
	TokSec     float64
	Total      time.Duration
	TTFT       time.Duration // request start to first content chunk, 0 if unknown
	Load       time.Duration // model load time (ollama, inspector)
	PromptEval time.Duration // prompt processing time (ollama, inspector)
	Prompt     string        `json:"-"` // captured only with -inspect, never persisted
	Completion string        `json:"-"` // captured only with -inspect, never persisted
	Thinking   string        `json:"-"` // reasoning-model thinking text, captured only with -inspect
	Estimated  bool          // OutTk guessed from chunk count, not a real usage block
	Ctx        int           // model's context length, 0 if unknown
	Overflow   bool          // server rejected the request as over context
	Cut        bool          `json:",omitempty"` // server cut the prompt in half to fit
	Reread     int           `json:",omitempty"` // prompt tokens read again although the server had seen them
	Why        string        `json:",omitempty"` // and what made it
}

// CtxPercent is how much of the model's context window the prompt used,
// or -1 when the context length isn't known.
func (r Request) CtxPercent() int {
	if r.Ctx <= 0 {
		return -1
	}
	return r.PromptTk * 100 / r.Ctx
}

// Overflowed reports a request that blew the context budget, either
// confirmed by the server (Overflow) or guessed from prompt size against
// a known context length (ollama/ollama#14259: silent truncation above
// ~90% isn't rejected, just quietly drops older messages).
func (r Request) Overflowed() bool {
	return r.Overflow || r.Cut || r.CtxPercent() >= 90
}

// HalfCut spots a prompt that ollama cut. Old messages go first, but when
// that isn't enough it drops the middle and keeps half the context, which
// looks like a half empty one. The size is always the same: num_keep (4
// unless the client sets it, and one more for models with a BOS token)
// and half of what's left.
func HalfCut(ctx, promptTk int) bool {
	return ctx > 1000 && (promptTk == ctx-(ctx-4)/2 || promptTk == ctx-(ctx-5)/2)
}

// CachedPercent is how much of the prompt came from the server's cache,
// rounded down, or -1 when the server doesn't say.
func (r Request) CachedPercent() int {
	if r.Cached == nil || r.PromptTk <= 0 {
		return -1
	}
	return min(*r.Cached, r.PromptTk) * 100 / r.PromptTk
}

// dropRate forgets the speed of a single token. ollama and llama.cpp give
// it 1µs, which would be a million tok/s.
func (r *Request) dropRate() {
	if r.OutTk < 2 {
		r.TokSec = 0
	}
}

// ModelInfo is what the ctx-overflow heuristic and the cpu-offload gauge
// need per loaded model.
type ModelInfo struct {
	Name   string
	Ctx    int
	CPU    int
	Ollama bool
}

// GPUSample is the slice of GPU state /metrics re-exports. It's a copy
// of what internal/gpu reads, kept here so this package doesn't import
// it just to render some gauges.
type GPUSample struct {
	Name              string
	Util              int
	MemUsed, MemTotal int
	Temp              int
	Power             float64
}

// totals only ever grow, so the /metrics counters don't drop when the
// request buffer rolls over (rate() reads a drop as a counter reset).
// Preloaded history isn't counted: counters start at zero with mtop.
type totals struct {
	reqs, in, out, overflow int
	cached, cachedN         int // tokens, and the requests that reported them
	tokSum, ttftSum         float64
	tokN, ttftN             int
}

// Store keeps the last N proxied requests, newest first.
type Store struct {
	mu      sync.Mutex
	reqs    []Request
	gpus    []GPUSample
	models  []ModelInfo
	totals  map[string]*totals // per model, since start
	max     int
	err     error
	onAdd   func(Request)
	agents  map[string]*Agent // per model, since start
	flights map[uint64]*Live
	shapes  map[string][]shape // recent prompts per model, oldest first
	nextID  uint64
	now     func() time.Time // test hook, nil means time.Now
}

// SetNow swaps the clock Flights uses for its leak guard. For tests that
// fix flight times in the past.
func (s *Store) SetNow(f func() time.Time) {
	s.mu.Lock()
	s.now = f
	s.mu.Unlock()
}

func NewStore(max int) *Store {

	return &Store{max: max, totals: map[string]*totals{}}
}

func (s *Store) Add(r Request) {
	s.mu.Lock()
	fn := s.addLocked(r)
	s.mu.Unlock()
	if fn != nil {
		fn(r)
	}
}

// addLocked records r and returns the onAdd hook to call after unlocking.
func (s *Store) addLocked(r Request) func(Request) {
	r.dropRate()
	for _, m := range s.models {
		if m.Name == r.Model && m.Ollama {
			r.Cut = HalfCut(m.Ctx, r.PromptTk)
		}
	}
	s.reqs = append([]Request{r}, s.reqs...)
	if len(s.reqs) > s.max {
		s.reqs = s.reqs[:s.max]
	}
	t := s.totals[r.Model]
	if t == nil {
		t = &totals{}
		s.totals[r.Model] = t
	}
	t.reqs++
	t.in += r.PromptTk
	t.out += r.OutTk
	if r.Cached != nil {
		t.cached += *r.Cached
		t.cachedN++
	}
	if r.TokSec > 0 {
		t.tokSum += r.TokSec
		t.tokN++
	}
	if r.TTFT > 0 {
		t.ttftSum += r.TTFT.Seconds()
		t.ttftN++
	}
	if r.Overflowed() {
		t.overflow++
	}
	return s.onAdd
}

// Preload drops in requests recovered from disk on startup. reqs is
// newest-first like everything else here, and goes behind whatever's
// already live. Doesn't fire onAdd, so loading doesn't re-write history.
func (s *Store) Preload(reqs []Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range reqs {
		reqs[i].dropRate()
	}
	s.reqs = append(s.reqs, reqs...)
	if len(s.reqs) > s.max {
		s.reqs = s.reqs[:s.max]
	}
}

// OnAdd runs fn after each new request lands. Used to append history.
func (s *Store) OnAdd(fn func(Request)) {
	s.mu.Lock()
	s.onAdd = fn
	s.mu.Unlock()
}

// SetGPU stashes the latest GPU read so /metrics can include it.
func (s *Store) SetGPU(g []GPUSample) {
	s.mu.Lock()
	s.gpus = g
	s.mu.Unlock()
}

// SetModels stashes what's currently loaded, so the proxy can look up a
// model's context length while it's recording a request and /metrics can
// report cpu offload.
func (s *Store) SetModels(m []ModelInfo) {
	s.mu.Lock()
	s.forget(m)
	s.models = m
	s.mu.Unlock()
}

// CtxFor is the context length mtop last saw for a model, or 0 if it
// isn't currently loaded (or the server doesn't report one).
func (s *Store) CtxFor(model string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.models {
		if m.Name == model {
			return m.Ctx
		}
	}
	return 0
}

func (s *Store) Recent(n int) []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n > len(s.reqs) {
		n = len(s.reqs)
	}
	out := make([]Request, n)
	copy(out, s.reqs[:n])
	return out
}

// TokRates returns tok/s of the last n requests, oldest first, without
// those that have none (rejected, or a single token).
func (s *Store) TokRates(n int) []float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n > len(s.reqs) {
		n = len(s.reqs)
	}
	out := make([]float64, 0, n)
	for i := n - 1; i >= 0; i-- {
		if v := s.reqs[i].TokSec; v > 0 {
			out = append(out, v)
		}
	}
	return out
}

// LastSeen returns when a model last handled a request through the
// proxy, or zero if it never did.
func (s *Store) LastSeen(model string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.reqs {
		if r.Model == model {
			return r.When
		}
	}
	return time.Time{}
}

type ModelStat struct {
	Model    string
	Count    int
	AvgTok   float64
	P50, P95 float64
	OutTk    int
	Cached   int // percent of prompt tokens, -1 if the server doesn't say
}

func (s *Store) snapshot() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Request, len(s.reqs))
	copy(out, s.reqs)
	return out
}

// ByModel aggregates everything seen so far, busiest model first.
func (s *Store) ByModel() []ModelStat { return byModel(s.snapshot()) }

// Percentiles of tok/s across everything in the buffer.
func (s *Store) Percentiles() (p50, p95 float64) { return percentiles(s.snapshot()) }

func byModel(reqs []Request) []ModelStat {
	rates := map[string][]float64{}
	out, n := map[string]int{}, map[string]int{}
	in, hit := map[string]int{}, map[string]int{} // of the requests with a cached count
	for _, r := range reqs {
		if r.TokSec > 0 {
			rates[r.Model] = append(rates[r.Model], r.TokSec)
		}
		out[r.Model] += r.OutTk
		if r.Cached != nil {
			in[r.Model] += r.PromptTk
			hit[r.Model] += *r.Cached
		}
		n[r.Model]++
	}
	var all []ModelStat
	for model := range n {
		rs := rates[model]
		sort.Float64s(rs)
		sum := 0.0
		for _, v := range rs {
			sum += v
		}
		h := hit[model]
		share := Request{PromptTk: in[model], Cached: &h}.CachedPercent()
		all = append(all, ModelStat{
			Model:  model,
			Count:  n[model],
			AvgTok: sum / float64(max(1, len(rs))),
			P50:    pct(rs, 0.50),
			P95:    pct(rs, 0.95),
			OutTk:  out[model],
			Cached: share,
		})
	}
	sort.Slice(all, func(i, j int) bool {
		// tie-break on name, or equal counts swap places between redraws
		if all[i].Count != all[j].Count {
			return all[i].Count > all[j].Count
		}
		return all[i].Model < all[j].Model
	})
	return all
}

func percentiles(reqs []Request) (p50, p95 float64) {
	rs := make([]float64, 0, len(reqs))
	for _, r := range reqs {
		if r.TokSec > 0 {
			rs = append(rs, r.TokSec)
		}
	}
	sort.Float64s(rs)
	return pct(rs, 0.50), pct(rs, 0.95)
}

func pct(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[int(q*float64(len(sorted)-1))]
}

// PromText renders what the proxy has seen in prometheus exposition
// format, served at /metrics on the proxy port. Counters and summary
// sums run since mtop started; quantiles and averages cover the request
// buffer, taken in one snapshot so they describe the same requests.
func (s *Store) PromText() string {
	s.mu.Lock()
	reqs := make([]Request, len(s.reqs))
	copy(reqs, s.reqs)
	gpus := s.gpus
	models := s.models
	tot := make(map[string]totals, len(s.totals))
	for k, v := range s.totals {
		tot[k] = *v
	}
	agents := make(map[string]Agent, len(s.agents))
	for k, v := range s.agents {
		agents[k] = *v
	}
	s.mu.Unlock()

	var b strings.Builder
	head := func(name, typ, help string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	}
	names := slices.Sorted(maps.Keys(tot))
	counter := func(name, help string, v func(totals) int) {
		head(name, "counter", help)
		for _, n := range names {
			fmt.Fprintf(&b, "%s{model=%q} %d\n", name, n, v(tot[n]))
		}
	}
	counter("mtop_requests_total", "Requests proxied since mtop started.", func(t totals) int { return t.reqs })
	counter("mtop_tokens_in_total", "Prompt tokens since mtop started.", func(t totals) int { return t.in })
	counter("mtop_tokens_out_total", "Output tokens since mtop started.", func(t totals) int { return t.out })
	// left out for a model whose server doesn't report it, 0 would read as
	// a cache that never hits
	head("mtop_tokens_cached_total", "counter", "Prompt tokens the server reused from its cache, part of mtop_tokens_in_total.")
	for _, n := range names {
		if tot[n].cachedN > 0 {
			fmt.Fprintf(&b, "mtop_tokens_cached_total{model=%q} %d\n", n, tot[n].cached)
		}
	}
	counter("mtop_ctx_overflow_total", "Requests rejected as over context or cut in half, or with a prompt at 90% of it or more.", func(t totals) int { return t.overflow })

	workers := slices.Sorted(maps.Keys(agents))
	head("mtop_tool_calls_total", "counter", "Tool calls by agents since mtop started. Valid ones name a tool the client offered, with arguments that fit it.")
	for _, n := range workers {
		a := agents[n]
		fmt.Fprintf(&b, "mtop_tool_calls_total{model=%q,valid=\"true\"} %d\n", n, a.Calls-a.Bad)
		fmt.Fprintf(&b, "mtop_tool_calls_total{model=%q,valid=\"false\"} %d\n", n, a.Bad)
	}
	head("mtop_agent_loops_total", "counter", "Times an agent made the same call with the same result 3 times in a row.")
	for _, n := range workers {
		fmt.Fprintf(&b, "mtop_agent_loops_total{model=%q} %d\n", n, agents[n].Loops)
	}

	rates := map[string][]float64{}
	ttfts := map[string][]float64{}
	for _, r := range reqs {
		if r.TokSec > 0 {
			rates[r.Model] = append(rates[r.Model], r.TokSec)
		}
		if r.TTFT > 0 {
			ttfts[r.Model] = append(ttfts[r.Model], r.TTFT.Seconds())
		}
	}
	summary := func(name, help, f string, qs map[string][]float64, sum func(totals) float64, count func(totals) int) {
		head(name, "summary", help)
		for _, n := range slices.Sorted(maps.Keys(qs)) {
			v := qs[n]
			sort.Float64s(v)
			fmt.Fprintf(&b, "%s{model=%q,quantile=\"0.5\"} "+f+"\n", name, n, pct(v, 0.50))
			fmt.Fprintf(&b, "%s{model=%q,quantile=\"0.95\"} "+f+"\n", name, n, pct(v, 0.95))
		}
		for _, n := range names {
			fmt.Fprintf(&b, "%s_sum{model=%q} "+f+"\n", name, n, sum(tot[n]))
			fmt.Fprintf(&b, "%s_count{model=%q} %d\n", name, n, count(tot[n]))
		}
	}
	summary("mtop_tok_per_s", "Output tokens per second per request, for replies of two tokens or more.", "%.1f", rates,
		func(t totals) float64 { return t.tokSum }, func(t totals) int { return t.tokN })
	summary("mtop_ttft_seconds", "Time to first token, for requests where mtop saw one.", "%.3f", ttfts,
		func(t totals) float64 { return t.ttftSum }, func(t totals) int { return t.ttftN })

	head("mtop_tok_per_s_avg", "gauge", "Average tok/s over the recent requests mtop keeps.")
	for _, m := range byModel(reqs) {
		fmt.Fprintf(&b, "mtop_tok_per_s_avg{model=%q} %.1f\n", m.Model, m.AvgTok)
	}
	head("mtop_model_cpu_percent", "gauge", "Share of a loaded model held in system RAM instead of VRAM.")
	for _, m := range models {
		fmt.Fprintf(&b, "mtop_model_cpu_percent{model=%q} %d\n", m.Name, m.CPU)
	}

	// index tells two identical cards apart, gpu alone would collide.
	// Temp and power are -1 where the platform can't read them; skip those.
	gauge := func(name, help string, v func(GPUSample) float64) {
		head(name, "gauge", help)
		for i, g := range gpus {
			if x := v(g); x >= 0 {
				fmt.Fprintf(&b, "%s{gpu=%q,index=\"%d\"} %g\n", name, g.Name, i, x)
			}
		}
	}
	gauge("mtop_gpu_util", "GPU utilization, percent.", func(g GPUSample) float64 { return float64(g.Util) })
	gauge("mtop_gpu_mem_used_mib", "VRAM in use, MiB.", func(g GPUSample) float64 { return float64(g.MemUsed) })
	gauge("mtop_gpu_mem_total_mib", "VRAM total, MiB.", func(g GPUSample) float64 { return float64(g.MemTotal) })
	gauge("mtop_gpu_temp_c", "GPU temperature, Celsius.", func(g GPUSample) float64 { return float64(g.Temp) })
	gauge("mtop_gpu_power_w", "GPU power draw, watts.", func(g GPUSample) float64 { return math.Round(g.Power) })
	return b.String()
}

func (s *Store) SetErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

func (s *Store) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}
