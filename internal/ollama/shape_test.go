package ollama

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func info(t *testing.T, js string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(js), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestShapeOf(t *testing.T) {
	tests := []struct {
		name string
		info string
		kv   int64
		max  int
	}{
		// /api/show on Ollama 0.32.13; its log says 4480 MiB of KV for 40960 cells
		{"qwen3 0.6b", `{"general.architecture":"qwen3","qwen3.block_count":28,"qwen3.attention.head_count":16,"qwen3.attention.head_count_kv":8,
			"qwen3.attention.key_length":128,"qwen3.attention.value_length":128,"qwen3.context_length":40960,"qwen3.embedding_length":1024}`, 114688, 40960},
		{"no key_length, from embedding / heads", `{"general.architecture":"llama","llama.block_count":2,"llama.attention.head_count":32,
			"llama.attention.head_count_kv":8,"llama.embedding_length":4096}`, 2 * 8 * 256 * 2, 0},
		{"no head_count_kv means MHA", `{"general.architecture":"llama","llama.block_count":2,"llama.attention.head_count":4,
			"llama.attention.key_length":64,"llama.attention.value_length":64}`, 2 * 4 * 128 * 2, 0},
		// every other layer windowed, the 12 full ones grow
		{"gpt-oss, ollama arch name", `{"general.architecture":"gptoss","gptoss.block_count":24,"gptoss.attention.head_count_kv":8,
			"gptoss.attention.key_length":64,"gptoss.attention.value_length":64,"gptoss.attention.sliding_window":128}`, 12 * 8 * 128 * 2, 0},
		// 5 of every 6 windowed: layers 5 and 11 grow
		{"gemma3", `{"general.architecture":"gemma3","gemma3.block_count":12,"gemma3.attention.head_count_kv":4,
			"gemma3.attention.key_length":256,"gemma3.attention.value_length":256,"gemma3.attention.sliding_window":1024}`, 2 * 4 * 512 * 2, 0},
		{"pattern as a number", `{"general.architecture":"x","x.block_count":8,"x.attention.head_count_kv":1,"x.attention.key_length":8,
			"x.attention.value_length":8,"x.attention.sliding_window":64,"x.attention.sliding_window_pattern":4}`, 2 * 16 * 2, 0},
		{"pattern per layer", `{"general.architecture":"x","x.block_count":4,"x.attention.head_count_kv":8,"x.attention.key_length":64,
			"x.attention.value_length":64,"x.attention.sliding_window":128,"x.attention.sliding_window_pattern":[true,false,true,false]}`, 2 * 8 * 128 * 2, 0},
		{"window, unknown layout, counts all", `{"general.architecture":"x","x.block_count":3,"x.attention.head_count_kv":1,
			"x.attention.key_length":8,"x.attention.value_length":8,"x.attention.sliding_window":4096}`, 3 * 16 * 2, 0},
		{"mla, no v cache", `{"general.architecture":"deepseek2","deepseek2.block_count":2,"deepseek2.attention.head_count_kv":1,
			"deepseek2.attention.key_length":576,"deepseek2.attention.value_length":512,"deepseek2.attention.key_length_mla":192}`, 2 * 576 * 2, 0},
		{"hybrid, recurrent layers have 0 kv heads", `{"general.architecture":"lfm2","lfm2.block_count":4,"lfm2.attention.head_count_kv":[0,0,8,0],
			"lfm2.attention.key_length":64,"lfm2.attention.value_length":64}`, 8 * 128 * 2, 0},
		{"qwen3next, every 4th layer has attention", `{"general.architecture":"qwen3next","qwen3next.block_count":8,"qwen3next.full_attention_interval":4,
			"qwen3next.attention.head_count_kv":2,"qwen3next.attention.key_length":256,"qwen3next.attention.value_length":256}`, 2 * 2 * 512 * 2, 0},
		{"per-layer kv heads shorter than the layers", `{"general.architecture":"x","x.block_count":4,"x.attention.head_count_kv":[8,8],
			"x.attention.key_length":64,"x.attention.value_length":64}`, 0, 0},
		{"gpt-oss, upstream arch name", `{"general.architecture":"gpt-oss","gpt-oss.block_count":24,"gpt-oss.attention.head_count_kv":8,
			"gpt-oss.attention.key_length":64,"gpt-oss.attention.value_length":64,"gpt-oss.attention.sliding_window":128}`, 12 * 8 * 128 * 2, 0},
		{"not enough to go on", `{"general.architecture":"x","x.context_length":8192}`, 0, 8192},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := shapeOf(info(t, tt.info))
			if s.KV != tt.kv || s.Max != tt.max {
				t.Fatalf("got kv %d max %d, want kv %d max %d", s.KV, s.Max, tt.kv, tt.max)
			}
		})
	}
}

func TestShapeCachedByDigest(t *testing.T) {
	calls, fail := 0, true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if fail {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"model_info":{"general.architecture":"q","q.block_count":1,"q.attention.head_count_kv":1,"q.attention.key_length":4,"q.attention.value_length":4}}`))
	}))
	defer srv.Close()
	c := New(srv.URL)

	if s := c.Shape("m", "d1"); s.KV != 0 {
		t.Fatalf("failed call gave %+v", s)
	}
	fail = false
	if c.Shape("m", "d1"); calls != 1 {
		t.Fatalf("%d calls: a failure should wait before the next try", calls)
	}
	c.showFailed["m@d1"] = time.Now().Add(-showRetry)
	for range 3 {
		if s := c.Shape("m", "d1"); s.KV != 16 {
			t.Fatalf("got %+v", s)
		}
	}
	c.Shape("m", "d2") // re-pulled model, new digest
	if calls != 3 {
		t.Fatalf("%d calls, want 3: the retry, then one per digest", calls)
	}
}
