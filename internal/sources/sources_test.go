package sources

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eladser/mtop/internal/ollama"
)

func TestParseProm(t *testing.T) {
	body := `# HELP llamacpp:requests_processing whatever
llamacpp:requests_processing 2
llamacpp:kv_cache_usage_ratio 0.34
vllm:num_requests_running{model_name="meta-llama/Llama-3-8B",engine="0"} 1
vllm:num_requests_running{model_name="meta-llama/Llama-3-8B",engine="1"} 2
garbage line without value x
`
	p := parseProm(body)
	if p.vals["llamacpp:requests_processing"] != 2 {
		t.Fatalf("bad value: %v", p.vals)
	}
	if p.vals["vllm:num_requests_running"] != 3 {
		t.Fatalf("labeled values should sum: %v", p.vals)
	}
	if p.label("model_name") != "meta-llama/Llama-3-8B" {
		t.Fatalf("bad label: %q", p.label("model_name"))
	}
}

func TestScanMergesSources(t *testing.T) {
	oll := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ps":
			w.Write([]byte(`{"models":[{"name":"qwen3:0.6b","size_vram":1000,"details":{"parameter_size":"0.6B","quantization_level":"Q4_K_M"}}]}`))
		default:
			w.Write([]byte(`{"models":[]}`))
		}
	}))
	defer oll.Close()

	lcpp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/props":
			w.Write([]byte(`{"model_path":"/models/llama-3-8b.Q4_K_M.gguf","default_generation_settings":{"n_ctx":8192}}`))
		case "/metrics":
			w.Write([]byte("llamacpp:kv_cache_usage_ratio 0.5\nllamacpp:requests_processing 1\n"))
		}
	}))
	defer lcpp.Close()

	lms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"data":[{"id":"qwen2.5-7b","state":"loaded","quantization":"Q4_K_M"},{"id":"phi-4","state":"not-loaded"}]}`))
	}))
	defer lms.Close()

	s := New([]*ollama.Client{ollama.New(oll.URL)}, lcpp.URL, lms.URL, "", "", "", "")
	rows, alive, ollErr := s.Scan()
	if ollErr != nil {
		t.Fatal(ollErr)
	}
	if len(alive) != 3 {
		t.Fatalf("expected 3 sources alive, got %v", alive)
	}
	if len(rows) != 3 {
		t.Fatalf("expected 3 rows (lm studio skips unloaded), got %d: %+v", len(rows), rows)
	}
	if rows[0].From != "ollama" || rows[0].Unload == nil {
		t.Fatalf("ollama row should be unloadable: %+v", rows[0])
	}
	if rows[1].Name != "llama-3-8b.Q4_K_M.gguf" || rows[1].Note == "" || rows[1].Ctx != 8192 {
		t.Fatalf("bad llama.cpp row: %+v", rows[1])
	}
	if rows[2].From != "lm studio" || rows[2].Unload != nil {
		t.Fatalf("lm studio row should not be unloadable: %+v", rows[2])
	}
}

func TestScanOllamaCPUOffload(t *testing.T) {
	tests := []struct {
		name     string
		fixture  string
		wantCPU  int
		wantCtx  int
		wantVRAM int64
	}{
		{
			name:     "partial offload",
			fixture:  `{"models":[{"name":"qwen3:32b","size":20000000000,"size_vram":8000000000,"context_length":32768,"details":{}}]}`,
			wantCPU:  60,
			wantCtx:  32768,
			wantVRAM: 8000000000,
		},
		{
			name:     "full gpu",
			fixture:  `{"models":[{"name":"qwen3:0.6b","size":1000000000,"size_vram":1000000000,"context_length":4096,"details":{}}]}`,
			wantCPU:  0,
			wantCtx:  4096,
			wantVRAM: 1000000000,
		},
		{
			name:     "cpu only",
			fixture:  `{"models":[{"name":"qwen3:70b","size":40000000000,"size_vram":0,"context_length":8192,"details":{}}]}`,
			wantCPU:  100,
			wantCtx:  8192,
			wantVRAM: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oll := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/ps" {
					w.Write([]byte(tt.fixture))
				} else {
					w.Write([]byte(`{"models":[]}`))
				}
			}))
			defer oll.Close()

			rows, _, err := New([]*ollama.Client{ollama.New(oll.URL)}, "", "", "", "", "", "").Scan()
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 {
				t.Fatalf("expected 1 row, got %d", len(rows))
			}
			r := rows[0]
			if r.CPU != tt.wantCPU || r.Ctx != tt.wantCtx || r.VRAM != tt.wantVRAM {
				t.Fatalf("got CPU=%d Ctx=%d VRAM=%d, want CPU=%d Ctx=%d VRAM=%d",
					r.CPU, r.Ctx, r.VRAM, tt.wantCPU, tt.wantCtx, tt.wantVRAM)
			}
		})
	}
}

func TestScanMultiHost(t *testing.T) {
	mk := func(model string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/ps" {
				w.Write([]byte(`{"models":[{"name":"` + model + `","details":{}}]}`))
			} else {
				w.Write([]byte(`{"models":[]}`))
			}
		}))
	}
	a, b := mk("alpha"), mk("beta")
	defer a.Close()
	defer b.Close()

	rows, alive, err := New([]*ollama.Client{ollama.New(a.URL), ollama.New(b.URL)}, "", "", "", "", "", "").Scan()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || len(alive) != 1 {
		t.Fatalf("want 2 rows, 1 alive entry; got %d rows %v", len(rows), alive)
	}
	for _, r := range rows {
		if !strings.HasPrefix(r.From, "ollama@") {
			t.Fatalf("multi-host rows should be labelled by host, got %q", r.From)
		}
	}
}

func TestScanLlamacppRouterMode(t *testing.T) {
	lcpp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/props":
			w.Write([]byte(`{"role":"router","model_path":"none","model_alias":"llama-server","default_generation_settings":{"n_ctx":0}}`))
		case "/models":
			w.Write([]byte(`{"data":[
				{"id":"a","path":"/models/a.gguf","status":{"value":"loaded"}},
				{"id":"b","path":"/models/b.gguf","status":{"value":"unloaded"}}
			]}`))
		}
	}))
	defer lcpp.Close()

	s := New(nil, lcpp.URL, "", "", "", "", "")
	rows, ok := s.scanLlamacpp()
	if !ok {
		t.Fatal("expected router mode to report alive")
	}
	if len(rows) != 1 || rows[0].Name != "a.gguf" {
		t.Fatalf("expected only the loaded model, got %+v", rows)
	}
}

func TestScanLlamacppRouterIdle(t *testing.T) {
	lcpp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/props":
			w.Write([]byte(`{"role":"router","model_path":"none","model_alias":"llama-server","default_generation_settings":{"n_ctx":0}}`))
		case "/models":
			w.Write([]byte(`{"data":[{"id":"b","path":"/models/b.gguf","status":{"value":"unloaded"}}]}`))
		}
	}))
	defer lcpp.Close()

	rows, ok := New(nil, lcpp.URL, "", "", "", "", "").scanLlamacpp()
	if !ok || len(rows) != 0 {
		t.Fatalf("idle router: want alive with no rows, got ok=%v rows=%+v", ok, rows)
	}
}

func TestScanLlamacppRouterOlderBuild(t *testing.T) {
	// builds without a role field report an empty model_path in router mode
	lcpp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/props":
			w.Write([]byte(`{"model_path":""}`))
		case "/models":
			w.Write([]byte(`{"data":[{"id":"a","path":"/models/a.gguf","status":{"value":"loaded"}}]}`))
		}
	}))
	defer lcpp.Close()

	rows, ok := New(nil, lcpp.URL, "", "", "", "", "").scanLlamacpp()
	if !ok || len(rows) != 1 || rows[0].Name != "a.gguf" {
		t.Fatalf("want the loaded model, got ok=%v rows=%+v", ok, rows)
	}
}

func TestScanLlamacppNoKVGauge(t *testing.T) {
	// current llama.cpp /metrics has no kv_cache_usage_ratio
	lcpp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/props":
			w.Write([]byte(`{"model_path":"/models/a.gguf","default_generation_settings":{"n_ctx":4096}}`))
		case "/metrics":
			io.WriteString(w, "llamacpp:requests_processing 1\nllamacpp:n_tokens_max 4096\n")
		}
	}))
	defer lcpp.Close()

	rows, ok := New(nil, lcpp.URL, "", "", "", "", "").scanLlamacpp()
	if !ok || len(rows) != 1 || !strings.Contains(rows[0].Note, "1 running") || strings.Contains(rows[0].Note, "kv") {
		t.Fatalf("want a running count and no kv without the gauge: %+v ok=%v", rows, ok)
	}
}

func TestScanLlamacppOldKVGauge(t *testing.T) {
	lcpp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/props":
			w.Write([]byte(`{"model_path":"/models/a.gguf","default_generation_settings":{"n_ctx":4096}}`))
		case "/metrics":
			io.WriteString(w, "llamacpp:kv_cache_usage_ratio 0.5\nllamacpp:requests_processing 1\n")
		}
	}))
	defer lcpp.Close()

	rows, ok := New(nil, lcpp.URL, "", "", "", "", "").scanLlamacpp()
	if !ok || len(rows) != 1 || !strings.Contains(rows[0].Note, "kv 50%") {
		t.Fatalf("want kv%% from older builds that still send the gauge: %+v ok=%v", rows, ok)
	}
}

func llamacppNote(t *testing.T, metrics string) string {
	t.Helper()
	lcpp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/props":
			w.Write([]byte(`{"model_path":"/models/a.gguf","default_generation_settings":{"n_ctx":4096}}`))
		case "/metrics":
			io.WriteString(w, metrics)
		}
	}))
	defer lcpp.Close()

	rows, ok := New(nil, lcpp.URL, "", "", "", "", "").scanLlamacpp()
	if !ok || len(rows) != 1 {
		t.Fatalf("want one llama.cpp row: %+v ok=%v", rows, ok)
	}
	return rows[0].Note
}

func TestScanLlamacppQueued(t *testing.T) {
	note := llamacppNote(t, "llamacpp:requests_processing 2\nllamacpp:requests_deferred 3\n")
	if note != "2 running · 3 queued" {
		t.Fatalf("want queued after running: %q", note)
	}
	note = llamacppNote(t, "llamacpp:requests_processing 1\nllamacpp:requests_deferred 0\n")
	if strings.Contains(note, "queued") {
		t.Fatalf("nothing waiting, no queued: %q", note)
	}
}

func TestScanLlamacppDraftAcceptance(t *testing.T) {
	note := llamacppNote(t, "llamacpp:requests_processing 1\n"+
		"llamacpp:spec_decode_num_draft_tokens_total 100\n"+
		"llamacpp:spec_decode_num_accepted_tokens_total 71\n"+
		`llamacpp:spec_decode_num_accepted_tokens_per_pos_total{position="0"} 50`+"\n")
	if note != "1 running · draft 71%" {
		t.Fatalf("want draft acceptance: %q", note)
	}
	for _, m := range []string{
		"llamacpp:requests_processing 1\nllamacpp:spec_decode_num_draft_tokens_total 0\nllamacpp:spec_decode_num_accepted_tokens_total 0\n",
		"llamacpp:requests_processing 1\n",
	} {
		if note := llamacppNote(t, m); strings.Contains(note, "draft") {
			t.Fatalf("no draft tokens, no draft: %q", note)
		}
	}
}

func TestScanLMStudioV1(t *testing.T) {
	lms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/models" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Write([]byte(`{"models":[
			{"key":"qwen2.5-7b","quantization":{"name":"Q4_K_M"},"loaded_instances":[{"id":"qwen2.5-7b","config":{"context_length":32768}}]},
			{"key":"phi-4","quantization":{"name":"Q4_K_M"},"loaded_instances":[]}
		]}`))
	}))
	defer lms.Close()

	s := New(nil, "", lms.URL, "", "", "", "")
	rows, ok := s.scanLMStudio()
	if !ok {
		t.Fatal("expected lm studio to report alive")
	}
	if len(rows) != 1 || rows[0].Name != "qwen2.5-7b" || rows[0].Quant != "Q4_K_M" || rows[0].Ctx != 32768 {
		t.Fatalf("bad rows: %+v", rows)
	}
}

func TestScanLMStudioFallsBackToV0(t *testing.T) {
	lms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"data":[{"id":"phi-4","state":"loaded","quantization":"Q4_K_M"}]}`))
	}))
	defer lms.Close()

	s := New(nil, "", lms.URL, "", "", "", "")
	rows, ok := s.scanLMStudio()
	if !ok {
		t.Fatal("expected lm studio to report alive")
	}
	if len(rows) != 1 || rows[0].Name != "phi-4" {
		t.Fatalf("bad rows: %+v", rows)
	}
}

func TestScanVllmMetricFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `vllm:gpu_cache_usage_perc{model_name="m"} 0.5`+"\n"+`vllm:num_requests_running{model_name="m"} 1`+"\n")
	}))
	defer srv.Close()

	s := New(nil, "", "", srv.URL, "", "", "")
	rows, ok := s.scanVllm()
	if !ok || len(rows) != 1 || !strings.Contains(rows[0].Note, "cache 50%") {
		t.Fatalf("expected old metric name to be used as fallback: %+v ok=%v", rows, ok)
	}
}

func TestScanVllmNewMetricName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `vllm:kv_cache_usage_perc{model_name="m"} 0.75`+"\n"+`vllm:num_requests_running{model_name="m"} 2`+"\n")
	}))
	defer srv.Close()

	s := New(nil, "", "", srv.URL, "", "", "")
	rows, ok := s.scanVllm()
	if !ok || len(rows) != 1 || !strings.Contains(rows[0].Note, "cache 75%") {
		t.Fatalf("expected new metric name to be read: %+v ok=%v", rows, ok)
	}
}

func TestScanVllmRequiresVllmKey(t *testing.T) {
	// old Lemonade builds answer /metrics on :8000 too, without any vllm: keys
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `lemonade_requests_total{model="m"} 3`+"\n")
	}))
	defer srv.Close()

	s := New(nil, "", "", srv.URL, "", "", "")
	if rows, ok := s.scanVllm(); ok || len(rows) != 0 {
		t.Fatalf("expected no vllm row without a vllm: key, got %+v ok=%v", rows, ok)
	}
}

func TestScanLlamaswap(t *testing.T) {
	var unloaded string
	swap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/running":
			w.Write([]byte(`{"running":[{"model":"qwen3:32b","state":"ready","ttl":300}]}`))
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/api/models/unload/"):
			unloaded = strings.TrimPrefix(r.URL.Path, "/api/models/unload/")
			w.Write([]byte("OK"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer swap.Close()

	s := New(nil, "", "", "", swap.URL, "", "")
	rows, ok := s.scanLlamaswap()
	if !ok || len(rows) != 1 || rows[0].Name != "qwen3:32b" || !strings.Contains(rows[0].Note, "ttl 300s") {
		t.Fatalf("bad llama-swap row: %+v ok=%v", rows, ok)
	}
	if err := rows[0].Unload(); err != nil || unloaded != "qwen3:32b" {
		t.Fatalf("unload didn't hit the per-model endpoint: err=%v unloaded=%q", err, unloaded)
	}
}

func TestScanLlamaswapFallsBackToLlamacppURL(t *testing.T) {
	swap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/running" {
			w.Write([]byte(`{"running":[{"model":"m","state":"ready","ttl":0}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer swap.Close()

	// no -llamaswap set, so it rides on -llamacpp since that's llama-swap's default port too
	s := New(nil, swap.URL, "", "", "", "", "")
	rows, ok := s.scanLlamaswap()
	if !ok || len(rows) != 1 || rows[0].Name != "m" {
		t.Fatalf("expected fallback to llamacpp url to work: %+v ok=%v", rows, ok)
	}
}

func TestScanSkipsLlamacppWhenLlamaswapAnswers(t *testing.T) {
	// llama-swap defaults to :8080 same as bare llama.cpp and proxies
	// /props, so a single server here stands in for both when only
	// -llamacpp is set
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/running":
			w.Write([]byte(`{"running":[{"model":"qwen3:32b","state":"ready","ttl":300}]}`))
		case "/props":
			w.Write([]byte(`{"model_path":"/models/qwen3-32b.gguf","default_generation_settings":{"n_ctx":8192}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	for _, swap := range []string{"", srv.URL, srv.URL + "/"} {
		s := New(nil, srv.URL, "", "", swap, "", "")
		rows, alive, err := s.Scan()
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].From != "llama-swap" {
			t.Fatalf("expected only the llama-swap row, no llama.cpp duplicate: %+v", rows)
		}
		for _, a := range alive {
			if a == "llama.cpp" {
				t.Fatalf("llama.cpp shouldn't report alive when llama-swap answers the same url: %v", alive)
			}
		}
	}
}

func TestScanLemonade(t *testing.T) {
	lem := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"all_models_loaded":[{"model_name":"Qwen3-0.6B-GGUF","device":"gpu","recipe_options":{"ctx_size":8192}}]}`))
	}))
	defer lem.Close()

	s := New(nil, "", "", "", "", lem.URL, "")
	rows, ok := s.scanLemonade()
	if !ok || len(rows) != 1 || rows[0].Name != "Qwen3-0.6B-GGUF" || !strings.Contains(rows[0].Note, "gpu") || !strings.Contains(rows[0].Note, "8192") {
		t.Fatalf("bad lemonade row: %+v ok=%v", rows, ok)
	}
	if rows[0].Ctx != 8192 || rows[0].CPU != 0 {
		t.Fatalf("expected ctx from recipe_options and no cpu offload for a gpu model: %+v", rows[0])
	}
}

func TestScanLemonadeCPUDevice(t *testing.T) {
	lem := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"all_models_loaded":[{"model_name":"Qwen3-0.6B-GGUF","device":"cpu","recipe_options":{"ctx_size":4096}}]}`))
	}))
	defer lem.Close()

	s := New(nil, "", "", "", "", lem.URL, "")
	rows, ok := s.scanLemonade()
	if !ok || len(rows) != 1 || rows[0].CPU != 100 || rows[0].Ctx != 4096 {
		t.Fatalf("expected a fully-cpu lemonade model to report CPU=100: %+v ok=%v", rows, ok)
	}
}

// /v1/stats example from Lemonade v2026.43.3 docs/api/lemonade.md, with the
// "live" object swapped per test case
const lemonadeStats = `{
  "time_to_first_token": 2.14,
  "tokens_per_second": 33.33,
  "input_tokens": 128,
  "output_tokens": 5,
  "prompt_tokens": 9,
  "cache_tokens": 96,
  "request_count_total": 12,
  "input_tokens_total": 1536,
  "output_tokens_total": 60,
  "prompt_tokens_total": 108,
  "cache_tokens_total": 1152,
  "routing_decisions_total": 4,
  "routing_switches_total": 1,
  "live": `

const lemonadeOneModel = `{"all_models_loaded":[{"model_name":"Qwen3-0.6B-GGUF","device":"gpu","recipe_options":{"ctx_size":8192}}]}`

func TestScanLemonadeLiveStats(t *testing.T) {
	tests := []struct {
		name string
		live string
		want string
	}{
		{"idle", `{"active_requests": 0, "estimated_tokens_per_second": 0.0}`, "gpu · ctx 8192"},
		{"first token", `{"active_requests": 1, "estimated_tokens_per_second": 0.0}`, "gpu · ctx 8192 · 1 running"},
		{"generating", `{"active_requests": 1, "estimated_tokens_per_second": 41.7}`, "gpu · ctx 8192 · 1 running · 42 tok/s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lem := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/health":
					io.WriteString(w, lemonadeOneModel)
				case "/v1/stats":
					io.WriteString(w, lemonadeStats+tt.live+"\n}")
				}
			}))
			defer lem.Close()

			rows, ok := New(nil, "", "", "", "", lem.URL, "").scanLemonade()
			if !ok || len(rows) != 1 || rows[0].Note != tt.want {
				t.Fatalf("got %+v ok=%v, want note %q", rows, ok, tt.want)
			}
		})
	}
}

func TestScanLemonadeLiveStatsNeedOneModel(t *testing.T) {
	lem := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/health":
			io.WriteString(w, `{"all_models_loaded":[{"model_name":"a","device":"gpu"},{"model_name":"b","device":"npu"}]}`)
		case "/v1/stats":
			io.WriteString(w, lemonadeStats+`{"active_requests": 2, "estimated_tokens_per_second": 30.0}`+"\n}")
		}
	}))
	defer lem.Close()

	rows, ok := New(nil, "", "", "", "", lem.URL, "").scanLemonade()
	if !ok || len(rows) != 2 {
		t.Fatalf("expected both lemonade models: %+v ok=%v", rows, ok)
	}
	for _, r := range rows {
		if strings.Contains(r.Note, "running") || strings.Contains(r.Note, "tok/s") {
			t.Fatalf("server-wide live stats shouldn't land on one of two models: %+v", rows)
		}
	}
}

func TestScanLemonadeStats404(t *testing.T) {
	lem := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/health" {
			io.WriteString(w, lemonadeOneModel)
			return
		}
		http.NotFound(w, r)
	}))
	defer lem.Close()

	rows, ok := New(nil, "", "", "", "", lem.URL, "").scanLemonade()
	if !ok || len(rows) != 1 || rows[0].Note != "gpu · ctx 8192" {
		t.Fatalf("an older lemonade without /v1/stats should keep today's note: %+v ok=%v", rows, ok)
	}
}

func TestScanSglang(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get_model_info":
			w.Write([]byte(`{"model_path":"/models/Meta-Llama-3-8B"}`))
		case "/metrics":
			io.WriteString(w, "sglang:token_usage 0.4\nsglang:num_running_reqs 2\n")
		}
	}))
	defer srv.Close()

	s := New(nil, "", "", "", "", "", srv.URL)
	rows, ok := s.scanSglang()
	if !ok || len(rows) != 1 || rows[0].Name != "Meta-Llama-3-8B" || !strings.Contains(rows[0].Note, "kv 40%") || !strings.Contains(rows[0].Note, "2 running") {
		t.Fatalf("bad sglang row: %+v ok=%v", rows, ok)
	}
}

func TestScanSglangUnderscorePrefix(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get_model_info":
			w.Write([]byte(`{"model_path":"/models/m"}`))
		case "/metrics":
			io.WriteString(w, "sglang_token_usage 0.1\nsglang_num_running_reqs 1\n")
		}
	}))
	defer srv.Close()

	s := New(nil, "", "", "", "", "", srv.URL)
	rows, ok := s.scanSglang()
	if !ok || len(rows) != 1 || !strings.Contains(rows[0].Note, "kv 10%") {
		t.Fatalf("expected underscore-prefixed metrics to be read: %+v ok=%v", rows, ok)
	}
}

func TestGetJSONNon2xxIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()

	s := New(nil, "", "", "", "", "", "")
	var v any
	if err := s.getJSON(srv.URL, &v); err == nil {
		t.Fatal("expected an error on non-2xx status")
	}
}

func TestGetPromLabeledNon2xxIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	s := New(nil, "", "", "", "", "", "")
	if _, err := s.getPromLabeled(srv.URL); err == nil {
		t.Fatal("expected an error on non-2xx status")
	}
}

func TestScanDeadSources(t *testing.T) {
	s := New([]*ollama.Client{ollama.New("http://127.0.0.1:1")}, "http://127.0.0.1:1", "", "", "", "", "")
	rows, alive, ollErr := s.Scan()
	if ollErr == nil {
		t.Fatal("expected ollama error")
	}
	if len(rows) != 0 || len(alive) != 0 {
		t.Fatalf("nothing should be found: %v %v", rows, alive)
	}
}

func TestScanLlamacppSingleFields(t *testing.T) {
	lcpp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/props":
			w.Write([]byte(`{"role":"model","model_path":"/models/a.gguf","model_alias":"my-a","total_slots":4,"default_generation_settings":{"n_ctx":8192}}`))
		case "/metrics":
			w.Write([]byte("llamacpp:requests_processing 2\nllamacpp:requests_deferred 3\n"))
		}
	}))
	defer lcpp.Close()

	rows, _, _ := New(nil, lcpp.URL, "", "", "", "", "").Scan()
	if len(rows) != 1 {
		t.Fatalf("got rows=%+v", rows)
	}
	r := rows[0]
	if r.Slots != 4 || r.Busy != 2 || r.Queued != 3 || r.Alias != "my-a" {
		t.Fatalf("bad fields: %+v", r)
	}
	if want := strings.TrimPrefix(lcpp.URL, "http://"); r.Base != want {
		t.Fatalf("base %q, want %q", r.Base, want)
	}
	if r.Note != "2 running · 3 queued" {
		t.Fatalf("note changed: %q", r.Note)
	}
}

func TestScanLlamacppRouterPerModel(t *testing.T) {
	var probed []string
	lcpp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" && r.URL.Path != "/props" && r.URL.Path != "/metrics" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.URL.Path == "/models" {
			w.Write([]byte(`{"data":[
				{"id":"org/a:Q4","aliases":["a-short"],"path":"/models/a.gguf","status":{"value":"loaded"}},
				{"id":"b","path":"/models/b.gguf","status":{"value":"unloaded"}}
			]}`))
			return
		}
		q := r.URL.Query()
		if q.Get("model") == "" {
			if r.URL.Path == "/props" {
				w.Write([]byte(`{"role":"router","model_path":"none","model_alias":"llama-server","default_generation_settings":{"n_ctx":0}}`))
				return
			}
			http.Error(w, "model name is missing", 400)
			return
		}
		probed = append(probed, r.URL.Path+"?"+r.URL.RawQuery)
		if q.Get("model") != "org/a:Q4" || q.Get("autoload") != "false" {
			t.Errorf("bad probe: %s", r.URL.String())
			http.Error(w, "no", 400)
			return
		}
		if r.URL.Path == "/props" {
			w.Write([]byte(`{"role":"model","total_slots":2,"model_alias":"a-alias","default_generation_settings":{"n_ctx":16384}}`))
			return
		}
		w.Write([]byte("llamacpp:requests_processing 1\nllamacpp:requests_deferred 2\n"))
	}))
	defer lcpp.Close()

	rows, ok := New(nil, lcpp.URL, "", "", "", "", "").scanLlamacpp()
	if !ok || len(rows) != 1 {
		t.Fatalf("got ok=%v rows=%+v", ok, rows)
	}
	r := rows[0]
	if r.Slots != 2 || r.Ctx != 16384 || r.Busy != 1 || r.Queued != 2 || r.Alias != "a-alias" {
		t.Fatalf("bad fields: %+v", r)
	}
	if r.Note != "1 running · 2 queued" {
		t.Fatalf("note: %q", r.Note)
	}
	if strings.Join(r.Aliases, ",") != "a-short,org/a:Q4" {
		t.Fatalf("aliases: %v", r.Aliases)
	}
	if len(probed) != 2 {
		t.Fatalf("want one props and one metrics probe, got %v", probed)
	}
}

func TestScanVllmBusyQueued(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`vllm:num_requests_running{model_name="m"} 3
vllm:num_requests_waiting{model_name="m"} 5
`))
	}))
	defer srv.Close()
	rows, ok := New(nil, "", "", srv.URL, "", "", "").scanVllm()
	if !ok || len(rows) != 1 || rows[0].Busy != 3 || rows[0].Queued != 5 || rows[0].Slots != 0 {
		t.Fatalf("got ok=%v rows=%+v", ok, rows)
	}
}

func TestScanSglangBusyQueued(t *testing.T) {
	for _, sep := range []string{":", "_"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/get_model_info" {
				w.Write([]byte(`{"model_path":"/m/x"}`))
				return
			}
			w.Write([]byte("sglang" + sep + "num_running_reqs 2\nsglang" + sep + "num_queue_reqs 4\n"))
		}))
		rows, ok := New(nil, "", "", "", "", "", srv.URL).scanSglang()
		srv.Close()
		if !ok || len(rows) != 1 || rows[0].Busy != 2 || rows[0].Queued != 4 {
			t.Fatalf("sep %q: ok=%v rows=%+v", sep, ok, rows)
		}
	}
}

func TestScanBaseOnEveryRow(t *testing.T) {
	oll := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"models":[{"name":"qwen3:0.6b","size_vram":1000}]}`))
	}))
	defer oll.Close()
	lms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"models":[{"key":"k","loaded_instances":[{"id":"phi"}]}]}`))
	}))
	defer lms.Close()
	s := New([]*ollama.Client{ollama.New(oll.URL)}, "", lms.URL, "", "", "", "")
	rows, _, _ := s.Scan()
	if len(rows) != 2 {
		t.Fatalf("rows: %+v", rows)
	}
	if rows[0].Base != strings.TrimPrefix(oll.URL, "http://") || rows[1].Base != strings.TrimPrefix(lms.URL, "http://") {
		t.Fatalf("bases: %q %q", rows[0].Base, rows[1].Base)
	}
}

func TestHostPort(t *testing.T) {
	for in, want := range map[string]string{
		"http://127.0.0.1:11434":   "127.0.0.1:11434",
		"http://localhost:8080/v1": "localhost:8080",
		"localhost:1234":           "localhost:1234",
		"127.0.0.1:30000":          "127.0.0.1:30000",
	} {
		if got := HostPort(in); got != want {
			t.Errorf("HostPort(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRouterKeepsLastMetricsOnProbeFailure(t *testing.T) {
	failing := false
	lcpp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/models":
			w.Write([]byte(`{"data":[{"id":"a","path":"/m/a.gguf","status":{"value":"loaded"}}]}`))
		case r.URL.Query().Get("model") == "":
			w.Write([]byte(`{"role":"router","model_path":"none"}`))
		case r.URL.Path == "/metrics" && failing:
			http.Error(w, "busy", 503)
		case r.URL.Path == "/metrics":
			w.Write([]byte("llamacpp:requests_processing 2\nllamacpp:requests_deferred 1\n"))
		default:
			w.Write([]byte(`{"total_slots":4}`))
		}
	}))
	defer lcpp.Close()
	s := New(nil, lcpp.URL, "", "", "", "", "")
	scan := func() Row {
		rows, ok := s.scanLlamacpp()
		if !ok || len(rows) != 1 {
			t.Fatalf("ok=%v rows=%+v", ok, rows)
		}
		return rows[0]
	}
	if r := scan(); r.Busy != 2 || r.Queued != 1 || r.Note == "" {
		t.Fatalf("baseline: %+v", r)
	}
	failing = true
	for i := 1; i <= 2; i++ {
		if r := scan(); r.Busy != 2 || r.Queued != 1 || r.Note != "2 running · 1 queued" {
			t.Fatalf("failure %d blanked the row: %+v", i, r)
		}
	}
	if r := scan(); r.Busy != 0 || r.Queued != 0 || r.Note != "" {
		t.Fatalf("third failure should blank: %+v", r)
	}
	failing = false
	if r := scan(); r.Busy != 2 {
		t.Fatalf("recovery: %+v", r)
	}
}

func TestPerTok(t *testing.T) {
	tests := []struct {
		kvType, parallel string
		want             int64
	}{
		{"", "", 1024 + 64},
		{"f16", "1", 1024 + 64},
		{"q8_0", "", 544 + 64},
		{"q4_0", "", 288 + 64},
		{"", "4", 4*1024 + 64},
		{"q8_0", "2", 2*544 + 64},
		{"", "junk", 1024 + 64},
	}
	for _, tt := range tests {
		t.Setenv("OLLAMA_KV_CACHE_TYPE", tt.kvType)
		t.Setenv("OLLAMA_NUM_PARALLEL", tt.parallel)
		if got := perTok(1024); got != tt.want {
			t.Errorf("type %q parallel %q: %d, want %d", tt.kvType, tt.parallel, got, tt.want)
		}
	}
	if perTok(0) != 0 {
		t.Error("unknown kv should stay unknown")
	}
}

func TestLocal(t *testing.T) {
	for hp, want := range map[string]bool{
		"127.0.0.1:11434": true, "localhost:11434": true, "[::1]:11434": true, "0.0.0.0:11434": true,
		"10.0.0.5:11434": false, "gpu-box:11434": false, "localhost": true,
	} {
		if Local(hp) != want {
			t.Errorf("Local(%q) = %v", hp, !want)
		}
	}
}

func TestScanFitForLocalOllama(t *testing.T) {
	shows := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ps":
			w.Write([]byte(`{"models":[{"name":"q","digest":"d","size":2000,"size_vram":2000,"context_length":4096,"details":{}}]}`))
		case "/api/show":
			shows++
			w.Write([]byte(`{"model_info":{"general.architecture":"q","q.block_count":1,"q.attention.head_count_kv":1,"q.attention.key_length":4,"q.attention.value_length":4,"q.context_length":8192}}`))
		}
	}))
	defer srv.Close()
	t.Setenv("OLLAMA_KV_CACHE_TYPE", "")
	t.Setenv("OLLAMA_NUM_PARALLEL", "")

	rows, _, _ := New([]*ollama.Client{ollama.New(srv.URL)}, "", "", "", "", "", "").Scan()
	if len(rows) != 1 || rows[0].KV != 16+1 || rows[0].CtxMax != 8192 || rows[0].Mem != 2000 {
		t.Fatalf("local row: %+v", rows[0])
	}
	// a remote host never gets here; Local() is covered on its own above
	New([]*ollama.Client{ollama.New(srv.URL)}, "", "", "", "", "", "").Scan()
	if shows != 2 {
		t.Fatalf("%d /api/show calls, want one per scanner", shows)
	}
}

func TestScanOllamaQueue(t *testing.T) {
	const one = `{"name":"a","size":1,"size_vram":1,"details":{}}`
	for _, tt := range []struct {
		name             string
		models           string
		running, waiting int
		busy, queued     int
	}{
		{"queue", one, 1, 3, 1, 3},
		{"no queue", one, 2, 0, 2, 0},
		{"still loading", one, 0, 2, 0, 0},
		{"two models", one + "," + strings.Replace(one, "a", "b", 1), 1, 3, 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/ps":
					fmt.Fprintf(w, `{"models":[%s]}`, tt.models)
				case "/metrics":
					fmt.Fprintf(w, "# TYPE ollama_requests_running gauge\nollama_requests_running %d\n# TYPE ollama_requests_waiting gauge\nollama_requests_waiting %d\n", tt.running, tt.waiting)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			rows, _, _ := New([]*ollama.Client{ollama.New(srv.URL)}, "", "", "", "", "", "").Scan()
			for _, r := range rows {
				if r.Busy != tt.busy || r.Queued != tt.queued {
					t.Errorf("%s: %d running, %d queued", r.Name, r.Busy, r.Queued)
				}
			}
		})
	}
}

// Ollama before 0.41 logs every 404.
func TestScanOllamaWithoutMetrics(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ps" {
			w.Write([]byte(`{"models":[{"name":"a","size":1,"size_vram":1,"details":{}}]}`))
			return
		}
		if r.URL.Path == "/metrics" {
			asked++
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	s := New([]*ollama.Client{ollama.New(srv.URL)}, "", "", "", "", "", "")
	for range 3 {
		if rows, _, err := s.Scan(); err != nil || len(rows) != 1 || rows[0].Queued != 0 {
			t.Fatalf("%v %+v", err, rows)
		}
	}
	if asked != 1 {
		t.Fatalf("asked for /metrics %d times, want once", asked)
	}
}

// gemma4:12b on Ollama 0.40.26 with num_gpu 20: over half of it on CPU, and
// /api/ps counts little more than its draft model, 1010 MiB, all on GPU.
func TestScanOllamaDraft(t *testing.T) {
	const wrong = 1010 << 20
	for _, tt := range []struct {
		name, version, modelfile, runner string
		vram                             int64
	}{
		{"draft, before the fix", "0.40.26", "# Modelfile\nFROM /b/sha256-bb\nDRAFT /b/sha256-70\n", "llamacpp", 0},
		{"draft, fixed", "0.41.0", "FROM /b/sha256-bb\nDRAFT /b/sha256-70\n", "llamacpp", wrong},
		{"draft, fixed in the rc", "0.41.0-rc1", "FROM /b/sha256-bb\nDRAFT /b/sha256-70\n", "llamacpp", wrong},
		{"draft, built from source", "0.0.0", "FROM /b/sha256-bb\nDRAFT /b/sha256-70\n", "llamacpp", wrong},
		{"no draft", "0.40.26", "FROM /b/sha256-bb\nPARAMETER draft_num_predict 4\n", "llamacpp", wrong},
		{"the word in a system prompt", "0.40.26", "FROM /b/sha256-bb\nSYSTEM \"\"\"Write a\nDRAFT first\"\"\"\n", "llamacpp", wrong},
		{"mlx counts for itself", "0.40.26", "FROM /b/sha256-bb\nDRAFT /b/sha256-70\n", "mlx", wrong},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/ps":
					fmt.Fprintf(w, `{"models":[{"name":"gemma4:12b","digest":"d","size":%d,"size_vram":%d,"context_length":32768,"runner":%q,"details":{}}]}`, wrong, wrong, tt.runner)
				case "/api/show":
					json.NewEncoder(w).Encode(map[string]any{"modelfile": tt.modelfile})
				case "/api/version":
					fmt.Fprintf(w, `{"version":%q}`, tt.version)
				}
			}))
			defer srv.Close()
			rows, _, _ := New([]*ollama.Client{ollama.New(srv.URL)}, "", "", "", "", "", "").Scan()
			if len(rows) != 1 || rows[0].VRAM != tt.vram || rows[0].CPU != 0 {
				t.Fatalf("want vram %d: %+v", tt.vram, rows)
			}
		})
	}
}

// ollama#3144 and #17694 ask for the prefix-cache hit rate
func TestScanVllmPrefixCache(t *testing.T) {
	body := `vllm:kv_cache_usage_perc{engine="0",model_name="m"} 0.5
vllm:num_requests_running{engine="0",model_name="m"} 1
vllm:prefix_cache_queries_total{engine="0",model_name="m"} 4000
vllm:prefix_cache_hits_total{engine="0",model_name="m"} 3000
`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
	defer srv.Close()

	rows, _ := New(nil, "", "", srv.URL, "", "", "").scanVllm()
	if len(rows) != 1 || !strings.HasSuffix(rows[0].Note, " · prefix 75%") {
		t.Fatalf("want prefix 75%%: %+v", rows)
	}
}

func TestScanSglangPrefixCache(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get_model_info":
			w.Write([]byte(`{"model_path":"/models/m"}`))
		case "/metrics":
			io.WriteString(w, `sglang:token_usage 0.4`+"\n"+`sglang:cache_hit_rate{engine_type="unified",model_name="m",tp_rank="0"} 0.825`+"\n")
		}
	}))
	defer srv.Close()

	rows, _ := New(nil, "", "", "", "", "", srv.URL).scanSglang()
	if len(rows) != 1 || !strings.HasSuffix(rows[0].Note, " · prefix 82%") {
		t.Fatalf("want prefix 82%%: %+v", rows)
	}
}

// /models from llama-server b13044 with --models-memory-margin, qwen3 0.6B
// loaded at its full 40k (Vulkan, RTX 5090). The host's 87 MB is token
// embeddings, which stay on the CPU even with every layer on the GPU.
const routerMemModels = `{"data":[{"id":"qwen3-0.6b","path":"/m/qwen3.gguf","status":{"value":"loaded"},"context_length":40960,
"memory":{"status":"measured",
"min":{"n_ctx":4096,"devices":[{"kind":"device","name":"Vulkan0","model":429173760,"context":469762048,"compute":328024064},{"kind":"host","name":"Host","model":87515136,"context":0,"compute":12668928}]},
"max":{"n_ctx":40960,"devices":[{"kind":"device","name":"Vulkan0","model":429173760,"context":4697620480,"compute":362168320},{"kind":"host","name":"Host","model":87515136,"context":0,"compute":51007488}]},
"effective":{"n_ctx":40960,"devices":[{"kind":"device","name":"Vulkan0","model":429173760,"context":4697620480,"compute":65681424},{"kind":"host","name":"Host","model":87515136,"context":0,"compute":51005536}]}}}]}`

func TestScanLlamacppRouterMemory(t *testing.T) {
	lcpp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/models":
			io.WriteString(w, routerMemModels)
		case r.URL.Path == "/props" && r.URL.Query().Get("model") == "":
			io.WriteString(w, `{"role":"router","model_path":"none"}`)
		case r.URL.Path == "/props":
			io.WriteString(w, `{"total_slots":4,"default_generation_settings":{"n_ctx":40960}}`)
		}
	}))
	defer lcpp.Close()

	rows, _ := New(nil, lcpp.URL, "", "", "", "", "").scanLlamacpp()
	if len(rows) != 1 {
		t.Fatalf("rows: %+v", rows)
	}
	r := rows[0]
	if r.KV != 114688 || r.CtxMax != 40960 || r.Ctx != 40960 || r.VRAM != 429173760+4697620480+65681424 || r.Mem != r.VRAM {
		t.Fatalf("bad fit fields: KV=%d CtxMax=%d Ctx=%d VRAM=%d Mem=%d", r.KV, r.CtxMax, r.Ctx, r.VRAM, r.Mem)
	}
}
