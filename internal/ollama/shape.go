package ollama

// Shape is what a model's KV cache costs per token of context, read from
// the GGUF metadata /api/show returns. KV is 0 when the metadata doesn't
// say enough to work it out.
type Shape struct {
	KV  int64 // bytes per token for one sequence, f16 cache
	Max int   // trained context length, 0 if unknown
}

// Shape asks /api/show once per model digest. Errors aren't cached, so a
// slow first call is retried on the next poll.
func (c *Client) Shape(name, digest string) Shape {
	key := name + "@" + digest
	if s, ok := c.shapes[key]; ok {
		return s
	}
	var r struct {
		Info map[string]any `json:"model_info"`
	}
	if err := c.post("/api/show", map[string]string{"model": name}, &r); err != nil {
		return Shape{}
	}
	if c.shapes == nil {
		c.shapes = map[string]Shape{}
	}
	s := shapeOf(r.Info)
	c.shapes[key] = s
	return s
}

// llama.cpp hardcodes the sliding-window layout for these when the GGUF
// doesn't carry a pattern: of every n layers, the first n-1 are windowed.
var swaPeriod = map[string]int64{"gemma2": 2, "gemma3": 6, "gptoss": 2, "gpt-oss": 2, "cohere2": 4}

func shapeOf(mi map[string]any) Shape {
	arch, _ := mi["general.architecture"].(string)
	get := func(k string) any { return mi[arch+"."+k] }
	num := func(k string) int64 { f, _ := get(k).(float64); return int64(f) }

	s := Shape{Max: int(num("context_length"))}
	layers := num("block_count")
	kl, vl := num("attention.key_length"), num("attention.value_length")
	if kl == 0 {
		if h := num("attention.head_count"); h > 0 {
			kl = num("embedding_length") / h
			vl = kl
		}
	}
	if num("attention.key_length_mla") > 0 {
		vl = 0 // MLA caches one compressed latent per token, no V
	}
	if layers == 0 || kl == 0 {
		return s
	}
	kvh := get("attention.head_count_kv")
	if kvh == nil {
		kvh = get("attention.head_count")
	}
	// Windowed layers stop growing past the window, so they don't count.
	// An arch with a window we don't know the layout of counts every
	// layer: the fit comes out lower, never higher than the real one.
	window := num("attention.sliding_window") > 0
	pat, _ := get("attention.sliding_window_pattern").([]any)
	period := num("attention.sliding_window_pattern")
	if period == 0 {
		period = swaPeriod[arch]
	}
	every := num("full_attention_interval") // qwen3next: the rest are recurrent
	for il := range layers {
		switch {
		case every > 0 && (il+1)%every != 0:
			continue
		case window && il < int64(len(pat)):
			if b, _ := pat[il].(bool); b {
				continue
			}
		case window && period > 0 && il%period < period-1:
			continue
		}
		s.KV += layerVal(kvh, il) * (kl + vl) * 2 // recurrent layers have 0 kv heads
	}
	return s
}

// layerVal is a metadata value that's either one number for every layer
// or an array with one per layer.
func layerVal(v any, il int64) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case []any:
		if il < int64(len(x)) {
			f, _ := x[il].(float64)
			return int64(f)
		}
	}
	return 0
}
