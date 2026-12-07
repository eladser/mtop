package sources

import "fmt"

// vLLM only talks prometheus. The model name rides along as a label.
func (s *Scanner) scanVllm() ([]Row, bool) {
	if s.vllm == "" {
		return nil, false
	}
	m, err := s.getPromLabeled(s.vllm + "/metrics")
	if err != nil || !m.hasPrefix("vllm:") {
		return nil, false // old Lemonade on :8000 answers /metrics too, without vllm: keys
	}
	name := m.label("model_name")
	if name == "" {
		name = "(model)"
	}
	cache := m.vals["vllm:kv_cache_usage_perc"]
	if cache == 0 {
		cache = m.vals["vllm:gpu_cache_usage_perc"] // pre-0.12
	}
	note := fmt.Sprintf("cache %.0f%% · %d running",
		cache*100, int(m.vals["vllm:num_requests_running"]))
	// ponytail: hit rate since the server started, a delta between scans if it reads too flat
	if q := promVal(m.vals, "vllm:prefix_cache_queries_total", "vllm:prefix_cache_queries"); q > 0 {
		note += fmt.Sprintf(" · prefix %.0f%%", promVal(m.vals, "vllm:prefix_cache_hits_total", "vllm:prefix_cache_hits")/q*100)
	}
	busy := int(promVal(m.vals, "vllm:num_requests_running", "vllm_num_requests_running"))
	queued := int(promVal(m.vals, "vllm:num_requests_waiting", "vllm_num_requests_waiting"))
	return []Row{{Name: name, From: "vllm", Note: note, Busy: busy, Queued: queued}}, true
}
