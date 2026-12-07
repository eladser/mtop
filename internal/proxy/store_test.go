package proxy

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestByModelTiesSortByName(t *testing.T) {
	reqs := []Request{{Model: "b", TokSec: 1}, {Model: "a", TokSec: 1}, {Model: "c", TokSec: 1}}
	for i := 0; i < 20; i++ {
		got := byModel(reqs)
		if got[0].Model != "a" || got[1].Model != "b" || got[2].Model != "c" {
			t.Fatalf("want a,b,c got %v", got)
		}
	}
}

func TestRequestJSONOmitsCapturedText(t *testing.T) {
	b, err := json.Marshal(Request{Model: "m", Prompt: "secret p", Completion: "secret c", Thinking: "secret t"})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"Prompt"`, `"Completion"`, `"Thinking"`, "secret"} {
		if strings.Contains(string(b), k) {
			t.Fatalf("%q leaked into %s", k, b)
		}
	}
	var r Request
	old := `{"Model":"m","Prompt":"p","Completion":"c","Thinking":"t","OutTk":3}`
	if err := json.Unmarshal([]byte(old), &r); err != nil {
		t.Fatal(err)
	}
	if r.Model != "m" || r.OutTk != 3 || r.Prompt != "" {
		t.Fatalf("bad decode: %+v", r)
	}
}

// /metrics counters used to be counted from the request buffer, so they
// fell once it was full and grafana's rate() saw a reset.
func TestPromCountersOutliveBuffer(t *testing.T) {
	s := NewStore(2)
	s.Preload([]Request{{Model: "a", OutTk: 999}})
	for i := 0; i < 5; i++ {
		s.Add(Request{Model: "a", PromptTk: 10, OutTk: 20, TokSec: 40, TTFT: 500 * time.Millisecond})
	}
	s.Add(Request{Model: "b", OutTk: 1, Overflow: true})
	s.SetGPU([]GPUSample{{Name: "RTX", Util: 50, Temp: -1, Power: -1}, {Name: "RTX", Util: 60, Temp: -1, Power: -1}})
	text := s.PromText()
	for _, want := range []string{
		"# TYPE mtop_requests_total counter",
		`mtop_requests_total{model="a"} 5`,
		`mtop_tokens_in_total{model="a"} 50`,
		`mtop_tokens_out_total{model="a"} 100`,
		`mtop_ctx_overflow_total{model="a"} 0`,
		`mtop_ctx_overflow_total{model="b"} 1`,
		`mtop_tok_per_s{model="a",quantile="0.5"} 40.0`,
		`mtop_tok_per_s_count{model="a"} 5`,
		`mtop_ttft_seconds_sum{model="a"} 2.500`,
		`mtop_ttft_seconds_count{model="b"} 0`,
		`mtop_gpu_util{gpu="RTX",index="0"} 50`,
		`mtop_gpu_util{gpu="RTX",index="1"} 60`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(text, "mtop_gpu_temp_c{") {
		t.Error("unknown temp should be left out, not exported as -1")
	}
	if t.Failed() {
		t.Log(text)
	}
}
