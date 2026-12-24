package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"time"

	"github.com/eladser/mtop/internal/agent"
	"github.com/eladser/mtop/internal/chat"
	"github.com/eladser/mtop/internal/gpu"
	"github.com/eladser/mtop/internal/ollama"
	"github.com/eladser/mtop/internal/sources"
	"github.com/eladser/mtop/internal/ui"
)

func runAgent(args []string) {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	base := fs.String("ollama", "", "ollama base url (default: look for the model on every server mtop knows)")
	openai := fs.String("openai", "", "openai-style base url, e.g. http://127.0.0.1:8080/v1")
	runs := fs.Int("runs", agent.DefRuns, "runs per task")
	quick := fs.Bool("quick", false, "three tasks, one run each")
	pick := fs.String("tasks", "", "only these tasks, by number or name, e.g. 1,3,escaping")
	ctxLen := fs.Int("ctx", 0, "context to load the model with, ollama only (default 32k, or what fits on the GPU)")
	limit := fs.Duration("timeout", agent.DefTime, "time limit for one run")
	keep := fs.Bool("keep", false, "with -json, include every message of every run")
	asJSON := fs.Bool("json", false, "print the results as JSON")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: mtop agent [flags] model [model ...]\n\nGives a model small coding tasks with tools and checks its work by running the code.")
		fs.PrintDefaults()
	}
	// flags may come after the model, or a late -quick would be taken for one
	var models []string
	for fs.Parse(args); fs.NArg() > 0; fs.Parse(args) {
		models = append(models, fs.Arg(0))
		args = fs.Args()[1:]
	}
	fail := func(code int, a ...any) {
		fmt.Fprintln(os.Stderr, a...)
		os.Exit(code)
	}
	if *keep && !*asJSON {
		fail(2, "-keep needs -json")
	}
	if len(models) == 0 || *runs < 1 || *ctxLen < 0 || *limit <= 0 {
		fs.Usage()
		os.Exit(2)
	}
	if *quick {
		if *pick == "" {
			*pick = "1,3,6"
		}
		*runs = 1
	}
	tasks, err := pickTasks(agent.Tasks(), *pick)
	if err != nil {
		fail(2, err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	live := io.Writer(os.Stdout)
	if *asJSON {
		live = os.Stderr
	}

	samples := 2
	if *quick {
		samples = 1
	}
	gpus := gpu.New().Read
	var cards []agent.Card
	bad := false
	for _, name := range models {
		srv, err := findServer(name, *base, *openai)
		if err == nil {
			var c agent.Card
			c, err = testModel(ctx, live, srv, name, tasks, *runs, samples, *ctxLen, *limit, gpus)
			if len(c.Runs) > 0 {
				cards = append(cards, c)
			}
		}
		if ctx.Err() != nil {
			break
		}
		if errors.Is(err, chat.ErrNoTools) {
			err = fmt.Errorf("can't be tested, %w", err)
		}
		if err != nil {
			bad = true
			fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		}
	}
	switch {
	case *asJSON:
		for _, c := range cards {
			for i := range c.Runs {
				if !*keep {
					c.Runs[i].Msgs = nil
				}
			}
		}
		b, _ := json.MarshalIndent(cards, "", "  ")
		fmt.Println(string(b))
	case len(cards) > 1:
		fmt.Print(agent.Compare(cards, tasks))
	}
	if bad {
		os.Exit(1)
	}
}

// testModel prints as it goes, so there's something to read during a run
// that takes minutes. On an error the card still holds what finished.
func testModel(ctx context.Context, w io.Writer, s server, name string, tasks []agent.Task, runs, samples, ctxLen int, limit time.Duration, gpus readGPU) (agent.Card, error) {
	cl := &chat.Client{Base: s.base, Ollama: s.ollama}
	m := agent.Model{Name: name, Chat: cl.Chat, Timeout: limit}
	c := agent.Card{Version: agent.Version, Model: name, Server: s.name, Each: runs}
	if s.ollama {
		// Ollama keeps it for minutes, in the way of the next model and in
		// its memory figures. One that was already loaded is someone's.
		oll := ollama.New(strings.TrimRight(s.base, "/"))
		if there, err := isLoaded(oll, name); err == nil && !there {
			defer func() {
				there, err := isLoaded(oll, name)
				if there {
					err = oll.Unload(name)
				}
				if err != nil {
					fmt.Fprintf(os.Stderr, "%s may still be loaded: %v\n", name, err)
				}
			}()
		}
	}
	if err := load(ctx, &m, &c, s, ctxLen, gpus); err != nil {
		return c, err
	}
	fmt.Fprint(w, c.Head())
	stop := func() agent.Usage { return agent.Usage{} }
	if c.GPU != "" {
		stop = agent.Watch(gpus, time.Second)
	}
	var err error
	for _, t := range tasks {
		if !m.Fits(t) {
			c.Skipped = append(c.Skipped, t.ID)
		}
		for i := 0; i < runs && m.Fits(t) && err == nil; i++ {
			var r agent.Run
			if r, err = m.Try(ctx, t, i+1); err == nil {
				c.Runs = append(c.Runs, r)
			}
		}
		fmt.Fprint(w, c.Row(t))
		if err != nil {
			break
		}
	}
	c.Usage = stop()
	fmt.Fprint(w, c.Foot())
	if err == nil {
		c.Speeds, err = m.Speeds(ctx, samples)
		fmt.Fprint(w, c.SpeedTable())
	}
	fmt.Fprintln(w)
	return c, err
}

// isLoaded goes by what Ollama takes as the same name.
func isLoaded(c *ollama.Client, name string) (bool, error) {
	ms, err := c.Loaded()
	clean := func(s string) string {
		return strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(s), "library/"), ":latest")
	}
	return slices.ContainsFunc(ms, func(m ollama.Model) bool { return clean(m.Name) == clean(name) }), err
}

type readGPU = func() ([]gpu.Stats, error)

// minCtx is the least an agent gets anything done in. Below it, spilling
// to the CPU is the better deal.
const minCtx = 8 << 10

// load warms the model up and fills in what the server says about it. On
// Ollama it loads twice: first with no context asked for, which shows the
// server's own default and what a token of context costs, then for real.
func load(ctx context.Context, m *agent.Model, c *agent.Card, s server, want int, gpus readGPU) error {
	if err := m.Warm(ctx); err != nil {
		return err
	}
	var gs []gpu.Stats
	if sources.Local(sources.HostPort(s.base)) {
		gs, _ = gpus()
	}
	row := s.row(m.Name)
	if s.ollama {
		c.DefCtx = row.Ctx
		if want == 0 {
			want = agent.DefCtx
			if n := ui.Fit(row, gs); n != 0 {
				want = min(want, max(n&^1023, minCtx))
			}
		}
		if row.CtxMax > 0 {
			want = min(want, row.CtxMax)
		}
		m.Ctx = want
		if want != row.Ctx {
			if err := m.Warm(ctx); err != nil {
				return err
			}
			row = s.row(m.Name)
		}
	}
	if row.Ctx == 0 && !s.ollama {
		row.Ctx = s.maxLen(m.Name)
	}
	if row.Ctx > 0 {
		m.Ctx = row.Ctx
	}
	c.Ctx, c.Quant, c.CPU, c.VRAM, c.GPU = m.Ctx, row.Quant, row.CPU, row.VRAM, gpuName(gs)
	return nil
}

func gpuName(gs []gpu.Stats) string {
	if len(gs) == 0 {
		return ""
	}
	name := gs[0].Name
	for _, p := range []string{"NVIDIA ", "GeForce ", "AMD ", "Radeon "} {
		name = strings.TrimPrefix(name, p)
	}
	mem := 0
	for _, g := range gs {
		mem += g.MemTotal
	}
	if len(gs) > 1 {
		name = fmt.Sprintf("%dx %s", len(gs), name)
	}
	if mem > 0 {
		name += fmt.Sprintf(" %.0f GB", float64(mem)/1024)
	}
	return name
}

// row is the main screen's row for the model, empty if there isn't one.
func (s server) row(model string) sources.Row {
	root := strings.TrimSuffix(strings.TrimRight(s.base, "/"), "/v1")
	slot := func(names ...string) string {
		if slices.Contains(names, s.name) {
			return root
		}
		return ""
	}
	var olls []*ollama.Client
	if s.ollama {
		olls = append(olls, ollama.New(root))
	}
	rows, _, _ := sources.New(olls, slot("llama.cpp", unknown), slot("lm studio", unknown), slot("vllm", unknown),
		slot("llama-swap"), slot("lemonade"), slot("sglang")).Scan()
	for _, r := range rows {
		if r.Name == model || r.Name == model+":latest" || r.Alias == model || slices.Contains(r.Aliases, model) {
			return r
		}
	}
	return sources.Row{}
}

// maxLen is the context vLLM and SGLang put in their model list.
func (s server) maxLen(model string) int {
	var r struct {
		Data []struct {
			ID  string
			Max int `json:"max_model_len"`
		}
	}
	getJSON(&http.Client{Timeout: 2 * time.Second}, strings.TrimRight(s.base, "/")+"/models", &r)
	for _, m := range r.Data {
		if m.ID == model {
			return m.Max
		}
	}
	return 0
}

// unknown is what -openai points at: whoever answers there will do.
const unknown = "openai-style server"

func pickTasks(all []agent.Task, pick string) ([]agent.Task, error) {
	if pick == "" {
		return all, nil
	}
	var out []agent.Task
	for _, p := range strings.Split(pick, ",") {
		p = strings.TrimSpace(p)
		i := slices.IndexFunc(all, func(t agent.Task) bool {
			num, name, _ := strings.Cut(t.ID, "-")
			return p == t.ID || p == name || p != "" && p == strings.TrimLeft(num, "0")
		})
		if i < 0 {
			var ids []string
			for _, t := range all {
				ids = append(ids, t.ID)
			}
			return nil, fmt.Errorf("no task %q, there are: %s", p, strings.Join(ids, ", "))
		}
		out = append(out, all[i])
	}
	return out, nil
}

type server struct {
	name   string
	base   string
	ollama bool
}

// findServer takes the url it's given, or asks the servers the main screen
// watches which of them has the model.
func findServer(model, oll, openai string) (server, error) {
	hc := &http.Client{Timeout: 2 * time.Second}
	switch {
	case openai != "":
		return server{unknown, openai, false}, nil
	case oll != "":
		return server{ollamaName(hc, oll), oll, true}, nil
	}
	var try []server
	for _, h := range strings.Split(cfg("MTOP_OLLAMA", "http://127.0.0.1:11434"), ",") {
		try = append(try, server{"ollama", strings.TrimSpace(h), true})
	}
	for _, s := range [][3]string{
		{"llama-swap", "MTOP_LLAMASWAP", ""},
		{"llama.cpp", "MTOP_LLAMACPP", "http://127.0.0.1:8080"},
		{"lm studio", "MTOP_LMSTUDIO", "http://127.0.0.1:1234"},
		{"vllm", "MTOP_VLLM", "http://127.0.0.1:8000"},
		{"lemonade", "MTOP_LEMONADE", "http://127.0.0.1:13305"},
		{"sglang", "MTOP_SGLANG", "http://127.0.0.1:30000"},
	} {
		if u := cfg(s[1], s[2]); u != "" {
			try = append(try, server{s[0], strings.TrimRight(u, "/") + "/v1", false})
		}
	}
	var up []string
	for _, s := range try {
		if s.base == "" {
			continue
		}
		names, err := modelsOn(hc, s)
		if err != nil {
			continue
		}
		if slices.Contains(names, model) || s.ollama && slices.Contains(names, model+":latest") {
			if s.ollama {
				s.name = ollamaName(hc, s.base)
			}
			return s, nil
		}
		up = append(up, s.name)
	}
	if up == nil {
		return server{}, errors.New("no server is running, start one or pass -ollama or -openai")
	}
	return server{}, fmt.Errorf("not on %s", strings.Join(up, ", "))
}

func modelsOn(hc *http.Client, s server) ([]string, error) {
	path := "/models"
	if s.ollama {
		path = "/api/tags"
	}
	var r struct {
		Models []struct{ Name string }
		Data   []struct{ ID string }
	}
	if err := getJSON(hc, strings.TrimRight(s.base, "/")+path, &r); err != nil {
		return nil, err
	}
	var out []string
	for _, m := range r.Models {
		out = append(out, m.Name)
	}
	for _, m := range r.Data {
		out = append(out, m.ID)
	}
	return out, nil
}

func ollamaName(hc *http.Client, base string) string {
	var v struct{ Version string }
	if getJSON(hc, strings.TrimRight(base, "/")+"/api/version", &v) != nil || v.Version == "" {
		return "ollama"
	}
	return "ollama " + v.Version
}

func getJSON(hc *http.Client, url string, v any) error {
	resp, err := hc.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}
