// Package sources finds models on whatever local AI servers happen to
// be running. Ollama is the main one; llama.cpp, LM Studio and vLLM
// get probed on their usual ports and merged into the same list.
package sources

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eladser/mtop/internal/ollama"
)

type Row struct {
	Name    string
	Size    string
	Quant   string
	VRAM    int64 // 0 if unknown, or all on CPU when CPU is 100
	CPU     int   // percent of the model sitting in system RAM instead of VRAM, 0 if unknown
	Ctx     int   // context length, 0 if unknown
	CtxMax  int   // trained context length, 0 if unknown
	Mem     int64 // whole model in bytes, VRAM plus the part on CPU, 0 if unknown
	KV      int64 // bytes the model grows by per token of context, 0 if unknown
	Expires time.Time
	From    string
	Ollama  bool         // From can be a host name
	Note    string       // extra per-server detail, e.g. kv-cache use
	Slots   int          // parallel slots the server reports, 0 if unknown
	Busy    int          // requests running on the server right now
	Queued  int          // requests waiting on the server
	Alias   string       // name the server calls itself (llama.cpp model_alias)
	Aliases []string     // every name a client may send for this model (llama.cpp router)
	Base    string       // host:port of the server, for matching proxy traffic
	Unload  func() error // nil when the server has no way to
}

type Scanner struct {
	olls      []*ollama.Client
	llamacpp  string
	lmstudio  string
	vllm      string
	llamaswap string
	lemonade  string
	sglang    string
	hc        *http.Client
	mu        sync.Mutex
	probes    map[string]*probe
}

func New(olls []*ollama.Client, llamacpp, lmstudio, vllm, llamaswap, lemonade, sglang string) *Scanner {
	return &Scanner{
		olls:      olls,
		llamacpp:  llamacpp,
		lmstudio:  lmstudio,
		vllm:      vllm,
		llamaswap: strings.TrimRight(llamaswap, "/"),
		lemonade:  lemonade,
		sglang:    sglang,
		hc:        &http.Client{Timeout: 800 * time.Millisecond},
	}
}

// Scan returns every loaded model it can find, plus which servers
// answered. ollErr is ollama's error specifically, since that's the
// one worth telling the user about.
func (s *Scanner) Scan() (rows []Row, alive []string, ollErr error) {
	multi := len(s.olls) > 1
	ollAlive := false
	for _, oll := range s.olls {
		oll := oll
		models, err := oll.Loaded()
		if err != nil {
			ollErr = err
			continue
		}
		ollAlive = true
		from := "ollama"
		if multi {
			from = "ollama@" + oll.Host()
		}
		for _, m := range models {
			m := m
			cpu, vram := 0, m.SizeVRAM
			if m.Size > 0 {
				cpu = int((m.Size - m.SizeVRAM) * 100 / m.Size)
			}
			// mlx models' metadata comes from config.json, not a gguf
			var sh ollama.Shape
			if m.Runner != "mlx" {
				sh = oll.Shape(m.Name, m.Digest)
			}
			if sh.Draft && !oll.CountsDraft() {
				cpu, vram = 0, 0
			}
			// a remote box's model isn't on the GPU mtop reads
			if !Local(HostPort(oll.Host())) {
				sh = ollama.Shape{}
			}
			rows = append(rows, Row{
				Name:    m.Name,
				Size:    m.Details.ParameterSize,
				Quant:   m.Details.QuantizationLevel,
				VRAM:    vram,
				CPU:     cpu,
				Ctx:     m.ContextLength,
				CtxMax:  sh.Max,
				Mem:     m.Size,
				KV:      perTok(sh.KV),
				Expires: m.ExpiresAt,
				From:    from,
				Ollama:  true,
				Base:    HostPort(oll.Host()),
				Unload:  func() error { return oll.Unload(m.Name) },
			})
		}
		// the counts are for the whole server, so with two models loaded
		// there's no telling whose they are
		if len(models) == 1 {
			r := &rows[len(rows)-1]
			r.Busy, r.Queued = ollamaQueue(oll)
		}
	}
	if ollAlive {
		alive = append(alive, "ollama")
		ollErr = nil // at least one answered
	}
	// llama-swap defaults to the same :8080 port as bare llama.cpp and
	// falls back to -llamacpp when -llamaswap isn't set; when it answers
	// there, scanLlamacpp would be talking to the same server (it proxies
	// /props) and produce a duplicate or phantom row, so skip it.
	swapRows, swapOK := s.scanLlamaswap()
	swapOnLlamacppURL := swapOK && s.llamacpp != "" && (s.llamaswap == "" || s.llamaswap == strings.TrimRight(s.llamacpp, "/"))

	if !swapOnLlamacppURL {
		if r, ok := s.scanLlamacpp(); ok {
			alive = append(alive, "llama.cpp")
			rows = append(rows, withBase(r, s.llamacpp)...)
		}
	}
	if r, ok := s.scanLMStudio(); ok {
		alive = append(alive, "lm studio")
		rows = append(rows, withBase(r, s.lmstudio)...)
	}
	if r, ok := s.scanVllm(); ok {
		alive = append(alive, "vllm")
		rows = append(rows, withBase(r, s.vllm)...)
	}
	if swapOK {
		alive = append(alive, "llama-swap")
		swapBase := s.llamaswap
		if swapBase == "" {
			swapBase = s.llamacpp
		}
		rows = append(rows, withBase(swapRows, swapBase)...)
	}
	if r, ok := s.scanLemonade(); ok {
		alive = append(alive, "lemonade")
		rows = append(rows, withBase(r, s.lemonade)...)
	}
	if r, ok := s.scanSglang(); ok {
		alive = append(alive, "sglang")
		rows = append(rows, withBase(r, s.sglang)...)
	}
	return rows, alive, ollErr
}

// perTok is what one more token of context costs Ollama: the KV cache
// for every parallel slot, plus ~1/16 for the compute buffer (measured on
// qwen3 at 1 and 6 slots).
// ponytail: Ollama doesn't report its cache type or slot count, so this
// reads the env vars it reads. Right when mtop runs beside Ollama with the
// same env; off by that factor for a remote host or a systemd unit.
func perTok(kv int64) int64 {
	if kv == 0 {
		return 0
	}
	q := kv
	switch os.Getenv("OLLAMA_KV_CACHE_TYPE") {
	case "q8_0":
		q = kv * 34 / 64 // 34-byte blocks of 32, vs 2 bytes an element
	case "q4_0":
		q = kv * 18 / 64
	}
	n, _ := strconv.Atoi(os.Getenv("OLLAMA_NUM_PARALLEL"))
	return q*int64(max(n, 1)) + kv/16
}

// OnDisk is how many models ollama has pulled locally, summed across
// hosts. Cosmetic, so errors just mean zero.
func (s *Scanner) OnDisk() int {
	total := 0
	for _, oll := range s.olls {
		n, _ := oll.OnDisk()
		total += n
	}
	return total
}

func (s *Scanner) getJSON(url string, v any) error {
	resp, err := s.hc.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

func (s *Scanner) postJSON(url string, body any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	resp, err := s.hc.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	return nil
}

func withBase(rows []Row, base string) []Row {
	hp := HostPort(base)
	for i := range rows {
		rows[i].Base = hp
	}
	return rows
}

// ollamaQueue reads how many requests run and wait. Ollama also counts a
// request as waiting while its model loads, when nothing is running yet.
func ollamaQueue(oll *ollama.Client) (busy, queued int) {
	body, err := oll.Metrics()
	if err != nil {
		return 0, 0
	}
	m := parseProm(body).vals
	if busy = int(m["ollama_requests_running"]); busy > 0 {
		queued = int(m["ollama_requests_waiting"])
	}
	return busy, queued
}

// probe is the last good router-child metrics reading.
type probe struct {
	note         string
	busy, queued int
	fails        int
}
