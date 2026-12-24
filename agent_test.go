package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eladser/mtop/internal/agent"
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
