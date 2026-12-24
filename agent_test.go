package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eladser/mtop/internal/agent"
	"github.com/eladser/mtop/internal/chat"
	"github.com/eladser/mtop/internal/gpu"
)

func TestPickTasks(t *testing.T) {
	all := agent.Tasks()
	for in, want := range map[string]string{
		"1,10":                "01-bug 10-long-context",
		"escaping, 03-rename": "05-escaping 03-rename",
	} {
		ts, err := pickTasks(all, in)
		var ids []string
		for _, x := range ts {
			ids = append(ids, x.ID)
		}
		if got := strings.Join(ids, " "); err != nil || got != want {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
	if ts, err := pickTasks(all, ""); err != nil || len(ts) != 10 {
		t.Errorf("%d tasks, %v", len(ts), err)
	}
	for _, in := range []string{"11", "1,", "0"} {
		if _, err := pickTasks(all, in); err == nil {
			t.Errorf("%q: no error", in)
		}
	}
}

func TestFindServer(t *testing.T) {
	serve := func(routes map[string]string) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if b, ok := routes[r.URL.Path]; ok {
				w.Write([]byte(b))
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(s.Close)
		return s.URL
	}
	oll := serve(map[string]string{"/api/tags": `{"models":[{"name":"small:latest"}]}`, "/api/version": `{"version":"0.32.13"}`})
	llama := serve(map[string]string{"/v1/models": `{"data":[{"id":"big.gguf"}]}`})
	const dead = "http://127.0.0.1:1"
	for _, k := range []string{"MTOP_LLAMASWAP", "MTOP_LMSTUDIO", "MTOP_VLLM", "MTOP_LEMONADE", "MTOP_SGLANG"} {
		t.Setenv(k, dead)
	}
	t.Setenv("MTOP_OLLAMA", dead+","+oll)
	t.Setenv("MTOP_LLAMACPP", llama+"/")

	for model, want := range map[string]server{
		"small":    {"ollama 0.32.13", oll, true},
		"big.gguf": {"llama.cpp", llama + "/v1", false},
	} {
		if got, err := findServer(model, "", ""); err != nil || got != want {
			t.Errorf("%s: %+v, %v", model, got, err)
		}
	}
	if _, err := findServer("other", "", ""); err == nil || err.Error() != "not on ollama, llama.cpp" {
		t.Errorf("missing model: %v", err)
	}
	t.Setenv("MTOP_OLLAMA", dead)
	t.Setenv("MTOP_LLAMACPP", dead)
	if _, err := findServer("small", "", ""); err == nil || !strings.Contains(err.Error(), "no server is running") {
		t.Errorf("nothing up: %v", err)
	}
	if got, _ := findServer("x", "", llama+"/v1"); got.base != llama+"/v1" || got.ollama {
		t.Errorf("explicit: %+v", got)
	}
}

func TestLoadVllm(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"other","max_model_len":1},{"id":"m","max_model_len":16384}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := server{"vllm", srv.URL + "/v1", false}
	cl := &chat.Client{Base: s.base}
	m, card := agent.Model{Name: "m", Chat: cl.Chat}, agent.Card{}
	err := load(context.Background(), &m, &card, s, 0, func() ([]gpu.Stats, error) { return nil, nil })
	if err != nil || m.Ctx != 16384 || card.GPU != "" {
		t.Errorf("%v, ctx %d, %+v", err, m.Ctx, card)
	}
}

// This Ollama loads with 4k unless told otherwise.
func TestLoadPicksContext(t *testing.T) {
	for _, c := range []struct {
		name           string
		ask, used, max int
		want           int
		loads          string
	}{
		{"room for all of it", 0, 1000, 40960, 32768, "0 32768"},
		{"as much as fits", 0, 8000, 40960, 25600, "0 25600"},
		{"full card still gets 8k", 0, 12000, 40960, 8192, "0 8192"},
		{"asked for", 16384, 12000, 40960, 16384, "0 16384"},
		{"trained for less", 0, 1000, 4096, 4096, "0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			loaded := 0
			var loads []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/chat":
					var b struct {
						Options struct {
							Ctx int `json:"num_ctx"`
						}
					}
					json.NewDecoder(r.Body).Decode(&b)
					loads = append(loads, fmt.Sprint(b.Options.Ctx))
					if loaded = b.Options.Ctx; loaded == 0 {
						loaded = 4096
					}
					fmt.Fprintln(w, `{"message":{"role":"assistant","content":"hi"},"done":true}`)
				case "/api/ps":
					fmt.Fprintf(w, `{"models":[{"name":"m:latest","size":6000000000,"size_vram":6000000000,"context_length":%d,"details":{"quantization_level":"Q4_K_M"}}]}`, loaded)
				case "/api/show":
					fmt.Fprintf(w, `{"model_info":{"general.architecture":"qwen3","qwen3.context_length":%d,"qwen3.block_count":36,"qwen3.attention.head_count_kv":8,"qwen3.attention.key_length":128,"qwen3.attention.value_length":128}}`, c.max)
				}
			}))
			defer srv.Close()
			s := server{"ollama", srv.URL, true}
			cl := &chat.Client{Base: s.base, Ollama: true}
			m, card := agent.Model{Name: "m", Chat: cl.Chat}, agent.Card{}
			gpus := func() ([]gpu.Stats, error) {
				return []gpu.Stats{{Name: "NVIDIA GeForce RTX 4070", MemUsed: c.used, MemTotal: 12288}}, nil
			}
			if err := load(context.Background(), &m, &card, s, c.ask, gpus); err != nil {
				t.Fatal(err)
			}
			if m.Ctx != c.want || card.Ctx != c.want || strings.Join(loads, " ") != c.loads {
				t.Errorf("ctx %d after loads %v, want %d after %s", m.Ctx, loads, c.want, c.loads)
			}
			if card.DefCtx != 4096 || card.Quant != "Q4_K_M" || card.GPU != "RTX 4070 12 GB" {
				t.Errorf("%+v", card)
			}
		})
	}
}
