package ui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/eladser/mtop/internal/gpu"
	"github.com/eladser/mtop/internal/proxy"
	"github.com/eladser/mtop/internal/sources"
	"github.com/eladser/mtop/internal/verdict"
)

const pollEvery = 1500 * time.Millisecond

var (
	accent  = lipgloss.Color("#4ECDC4")
	warn    = lipgloss.Color("#FF6B6B")
	dim     = lipgloss.Color("240")
	titleSt = lipgloss.NewStyle().Foreground(accent).Bold(true)
	dimSt   = lipgloss.NewStyle().Foreground(dim)
	warnSt  = lipgloss.NewStyle().Foreground(warn)
	selSt   = lipgloss.NewStyle().Foreground(accent)
	paneSt  = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(dim).Padding(0, 1)
)

// paneBorder is the border's horizontal size on paneSt. lipgloss v2's
// Style.Width sets the outer (border-box) width, while v1 set the
// interior (padding+content) width and added the border on top, so
// callers have to add this back in to get the same interior width.
var paneBorder = paneSt.GetHorizontalBorderSize()

type App struct {
	scan      Scanner
	gpu       GPU
	store     *proxy.Store
	listen    string
	version   string
	idleAfter time.Duration
	notify    func(string)
	memAlert  int
	tempAlert int
	inspect   bool // whether prompt/completion capture is on

	now    func() time.Time // nil means time.Now, use clock()
	target string           // host:port the proxy forwards to, for matching traffic to rows
	demo   bool

	vtrack    *verdict.Tracker
	verdicts  map[string]verdict.Verdict // by rowKey, from the last poll
	gdeb      gpu.Debounce
	throttled []uint8 // debounced gpu.Throttle bits per gpu

	w, h    int
	sel     int
	byModel bool
	rows    []sources.Row
	alive   []string
	disk    int
	ollErr  error
	gpus    []gpu.Stats
	gpuErr  error

	// when mtop first saw each model loaded, for idle tracking
	seen       map[string]time.Time
	gpuHist    map[string]*trace // util/mem history per gpu, for sparklines
	inspecting bool              // showing the request inspector
	energyWh   float64           // accumulated GPU energy this session
	lastPow    time.Time         // last energy sample
	start      time.Time         // session start, for tok/Wh
	lastNote   string            // last gpu alert we fired a notification for
	flash      string
	flashAt    time.Time
	flashOk    bool

	lastOverflowCheck  time.Time            // requests older than this were already considered
	lastOverflowNotify map[string]time.Time // per-model cooldown for ctx-overflow notifications

	agents    map[string]proxy.Agent // tool calls and loops per model name, from the last poll
	loopsSeen map[string]int
	loopNoted map[string]time.Time

	live map[uint64][]liveSample // recent chunk counts per in-flight request
}

type trace struct{ util, mem []float64 }

func New(scan Scanner, g GPU, store *proxy.Store, listen, version string, idleAfter time.Duration, notify func(string), memAlert, tempAlert int, inspect bool) *App {
	return &App{scan: scan, gpu: g, store: store, listen: listen, version: version,
		idleAfter: idleAfter, notify: notify, memAlert: memAlert, tempAlert: tempAlert, inspect: inspect, now: time.Now,
		seen: map[string]time.Time{}, gpuHist: map[string]*trace{}, lastOverflowNotify: map[string]time.Time{},
		loopsSeen: map[string]int{}, loopNoted: map[string]time.Time{}}
}

type tick struct{}

type data struct {
	rows   []sources.Row
	alive  []string
	disk   int
	ollErr error
	gpus   []gpu.Stats
	gpuErr error
}

type unloaded struct {
	model string
	err   error
	auto  bool
}

func (a *App) Init() tea.Cmd {
	a.start = time.Now()
	a.lastOverflowCheck = a.start
	return tea.Batch(a.poll, liveTickCmd())
}

// addEnergy integrates whole-GPU watts over the poll interval into
// watt-hours. ponytail: whole-card power, not per-process; it's an
// estimate and labelled as one.
func (a *App) addEnergy() {
	now := time.Now()
	if !a.lastPow.IsZero() {
		var w float64
		for _, g := range a.gpus {
			if g.Power > 0 { // -1 means the card doesn't report power
				w += g.Power
			}
		}
		a.energyWh += w * now.Sub(a.lastPow).Hours()
	}
	a.lastPow = now
}

// sessionTokens counts output tokens generated since the app started,
// so preloaded history doesn't skew tok/Wh.
func (a *App) sessionTokens() int {
	n := 0
	for _, r := range a.store.Recent(256) {
		if !r.When.Before(a.start) {
			n += r.OutTk
		}
	}
	return n
}

func (a *App) poll() tea.Msg {
	var d data
	d.rows, d.alive, d.ollErr = a.scan.Scan()
	if d.ollErr == nil {
		d.disk = a.scan.OnDisk()
	}
	if a.gpu.Available() {
		d.gpus, d.gpuErr = a.gpu.Read()
	}
	return d
}

func (a *App) unload(row sources.Row, auto bool) tea.Cmd {
	return func() tea.Msg {
		return unloaded{model: row.Name, err: row.Unload(), auto: auto}
	}
}

// idle finds a model that hasn't served a proxied request (and that
// mtop has watched) for longer than idleAfter.
func (a *App) idle() (sources.Row, bool) {
	if a.idleAfter <= 0 {
		return sources.Row{}, false
	}
	for _, r := range a.rows {
		if r.Unload == nil {
			continue
		}
		ref := a.seen[r.Name]
		if last := a.store.LastSeen(r.Name); last.After(ref) {
			ref = last
		}
		if !ref.IsZero() && time.Since(ref) > a.idleAfter {
			return r, true
		}
	}
	return sources.Row{}, false
}

func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch m := msg.(type) {
	case tea.WindowSizeMsg:
		a.w, a.h = m.Width, m.Height
	case tea.KeyPressMsg:
		switch m.String() {
		case "q", "ctrl+c":
			return a, tea.Quit
		case "up", "k":
			if a.sel > 0 {
				a.sel--
			}
		case "down", "j":
			if a.sel < len(a.rows)-1 {
				a.sel++
			}
		case "c":
			a.byModel = !a.byModel
		case "i":
			a.inspecting = !a.inspecting
		case "u":
			if a.sel < len(a.rows) {
				row := a.rows[a.sel]
				if row.Unload == nil {
					a.flash, a.flashAt, a.flashOk = row.From+" has no unload api", time.Now(), false
					return a, nil
				}
				return a, a.unload(row, false)
			}
		}
	case data:
		a.rows, a.alive, a.disk, a.ollErr = m.rows, m.alive, m.disk, m.ollErr
		a.gpus, a.gpuErr = m.gpus, m.gpuErr
		a.store.SetGPU(samples(a.gpus))
		a.store.SetModels(modelInfos(a.rows))
		a.recordGPU()
		a.judge()
		a.addEnergy()
		a.notifyOverflow()
		a.notifyLoops()
		// fire a desktop notification when an alert first shows up, and
		// again only if the alert text changes
		if note := a.gpuAlert(); a.notify != nil && note != "" && note != a.lastNote {
			a.notify(note)
			a.lastNote = note
		} else if note == "" {
			a.lastNote = ""
		}
		if a.sel >= len(a.rows) {
			a.sel = max(0, len(a.rows)-1)
		}
		now := time.Now()
		current := map[string]bool{}
		for _, r := range a.rows {
			current[r.Name] = true
			if _, ok := a.seen[r.Name]; !ok {
				a.seen[r.Name] = now
				if a.notify != nil && partialCPU(r) {
					a.notify(fmt.Sprintf("%s is %d%% on CPU", r.Name, r.CPU))
				}
			}
		}
		for name := range a.seen {
			if !current[name] {
				delete(a.seen, name)
			}
		}
		next := tea.Tick(pollEvery, func(time.Time) tea.Msg { return tick{} })
		if row, ok := a.idle(); ok {
			delete(a.seen, row.Name) // don't fire again while the unload is in flight
			return a, tea.Batch(next, a.unload(row, true))
		}
		return a, next
	case tick:
		return a, a.poll
	case liveTick:
		a.sampleLive()
		return a, liveTickCmd()
	case unloaded:
		a.flashAt = time.Now()
		a.flashOk = m.err == nil
		switch {
		case m.err != nil:
			a.flash = fmt.Sprintf("couldn't unload %s: %v", m.model, m.err)
		case m.auto:
			a.flash = fmt.Sprintf("auto-unloaded %s (idle %s)", m.model, a.idleAfter)
		default:
			a.flash = "unloaded " + m.model
		}
		return a, a.poll
	}
	return a, nil
}

func (a *App) View() tea.View {
	if a.w == 0 {
		return tea.NewView("starting...")
	}
	paneW := (a.w - 6) / 2
	top := lipgloss.JoinHorizontal(lipgloss.Top,
		paneSt.Width(paneW+paneBorder).Render(a.modelsPane(paneW)),
		paneSt.Width(paneW+paneBorder).Render(a.gpuPane()),
	)
	var mid string
	switch {
	case a.inspecting:
		mid = paneSt.Width(a.w - 4 + paneBorder).Render(a.inspectorPane())
	case a.byModel:
		mid = paneSt.Width(a.w - 4 + paneBorder).Render(a.byModelPane())
	default:
		mid = paneSt.Width(a.w - 4 + paneBorder).Render(a.requestsPane())
	}
	spark := paneSt.Width(a.w - 4 + paneBorder).Render(a.throughputPane())
	v := tea.NewView(lipgloss.JoinVertical(lipgloss.Left, top, mid, spark, a.statusLine()))
	v.AltScreen = true
	return v
}

// how many request rows fit without pushing the status line off screen
func (a *App) reqRows() int {
	lineW := (a.w-6)/2 - 4
	models := len(a.rows) + 2
	if a.noteLine(lineW) != "" {
		models++
	}
	if a.verdictLine(lineW) != "" {
		models++
	}
	if a.fitLine(lineW) != "" {
		models++
	}
	if a.agentLine(lineW) != "" {
		models++
	}
	gpus := len(a.gpus)*2 + 1 + a.throttleLines() // header+rows vs name+stats per gpu
	free := a.h - max(models, gpus) - 13
	return min(max(free, 4), 30)
}

// SetTarget tells the app which upstream the proxy forwards to (a url or
// host:port), so traffic can be matched to the rows of that server.
func (a *App) SetTarget(u string) { a.target = sources.HostPort(u) }

// SetDemo marks the app as running on simulated data.
func (a *App) SetDemo() { a.demo = true }

// clock is a.now, falling back to time.Now for an App built as a literal.
func (a *App) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

func (a *App) statusLine() string {
	if a.w == 0 {
		return a.statusText()
	}
	return lipgloss.NewStyle().MaxWidth(a.w).Render(a.statusText())
}

// fit is the first of tiers that leaves room for used columns, else the
// last (the quit hint), which MaxWidth then cuts if even that is too wide.
func (a *App) fit(used int, tiers ...string) string {
	for _, t := range tiers {
		if a.w == 0 || used+lipgloss.Width(t) <= a.w {
			return t
		}
	}
	return tiers[len(tiers)-1]
}

func (a *App) statusText() string {
	if alert := a.gpuAlert(); alert != "" {
		return warnSt.Render("  " + alert)
	}
	flashing := a.flash != "" && time.Since(a.flashAt) < 12*time.Second
	if a.demo && !flashing {
		return demoSt.Render("  " + a.fit(2, demoHelp, demoShort, "q quit"))
	}
	proxy := "proxy off"
	if a.listen != "" {
		proxy = "proxy on " + a.listen
	}
	view := map[bool]string{true: "requests", false: "by model"}[a.byModel]
	help := func(used int) string {
		return a.fit(used,
			fmt.Sprintf("↑/↓ select · u unload · c %s · i inspect · q quit · %s · v%s", view, proxy, a.version),
			fmt.Sprintf("↑/↓ select · u unload · c %s · i inspect · q quit · %s", view, proxy),
			fmt.Sprintf("↑/↓ select · u unload · c %s · i inspect · q quit", view),
			"u unload · c "+view+" · q quit",
			"q quit")
	}
	if flashing {
		st := selSt
		if !a.flashOk {
			st = warnSt
		}
		msg := "  " + clean(a.flash)
		used := lipgloss.Width(msg) + 3
		if a.demo {
			return st.Render(msg) + demoSt.Render(" · "+a.fit(used, demoHelp, demoShort, "q quit"))
		}
		return st.Render(msg) + dimSt.Render(" · "+help(used))
	}
	return dimSt.Render("  " + help(2))
}

func (a *App) gpuAlert() string {
	for _, g := range a.gpus {
		if g.MemTotal > 0 && g.MemUsed*100/g.MemTotal >= a.memAlert {
			return fmt.Sprintf("%s memory is at %d%%, press u on what you can spare", g.Name, g.MemUsed*100/g.MemTotal)
		}
		if g.Temp >= a.tempAlert {
			return fmt.Sprintf("%s is at %d°C", g.Name, g.Temp)
		}
	}
	return ""
}

// recordGPU keeps the last 40 util and mem% samples per gpu for the
// sparklines. Narrower panes show fewer.
func (a *App) recordGPU() {
	const keep = 40
	for _, g := range a.gpus {
		t := a.gpuHist[g.Name]
		if t == nil {
			t = &trace{}
			a.gpuHist[g.Name] = t
		}
		mem := 0.0
		if g.MemTotal > 0 {
			mem = float64(g.MemUsed) * 100 / float64(g.MemTotal)
		}
		t.util = append(t.util, float64(g.Util))
		t.mem = append(t.mem, mem)
		if len(t.util) > keep {
			t.util = t.util[len(t.util)-keep:]
			t.mem = t.mem[len(t.mem)-keep:]
		}
	}
}

func (a *App) modelsPane(w int) string {
	var b strings.Builder
	// lines longer than the pane wrap and wreck the layout, so cut them
	lineW := w - 4
	var srv, disk string
	if len(a.alive) > 1 {
		srv = "  " + strings.Join(a.alive, " · ")
	}
	if a.disk > 0 {
		disk = fmt.Sprintf("  %d on disk", a.disk)
	}
	// reqRows counts the title as one line: drop the disk count, then cut the servers
	n := lineW - len("MODELS")
	if a.demo {
		n -= len(demoTag)
	}
	if len([]rune(srv+disk)) > n {
		disk = ""
		if srv = trunc(srv, n); n < 2 {
			srv = ""
		}
	}
	b.WriteString(titleSt.Render("MODELS"))
	if srv != "" {
		b.WriteString(dimSt.Render(srv))
	}
	if disk != "" {
		b.WriteString(dimSt.Render(disk))
	}
	b.WriteString(a.demoTitle())
	multi := len(a.alive) > 1
	switch {
	case a.ollErr != nil && len(a.rows) == 0:
		b.WriteString("\n" + dimSt.Render("ollama not reachable, is it running?"))
	case len(a.rows) == 0:
		b.WriteString("\n" + dimSt.Render("nothing loaded, run a model and it shows up here"))
	default:
		// name, vram and ttl first: in a half-width pane on a 100-column
		// terminal the tail gets cut, and the cpu/overdue warnings live in ttl
		head := fmt.Sprintf("%-20s %6s  %-18s %8s %6s", "NAME", "VRAM", "TTL", "SIZE", "QUANT")
		if multi {
			head = fmt.Sprintf("%-20s %6s  %-18s %-9s %6s", "NAME", "VRAM", "TTL", "FROM", "QUANT")
		}
		b.WriteString("\n" + dimSt.Render("  "+trunc(head, lineW)))
		for i, r := range a.rows {
			line := trunc(a.modelLine(r, multi), lineW)
			switch {
			case i == a.sel:
				b.WriteString("\n" + selSt.Render("▸ "+line))
			case a.hasVerdict(i):
				b.WriteString("\n" + warnSt.Render("! "+line))
			case overdue(r), partialCPU(r):
				b.WriteString("\n" + warnSt.Render("  "+line))
			default:
				b.WriteString("\n  " + line)
			}
		}
		if n := a.noteLine(lineW); n != "" {
			b.WriteString("\n" + dimSt.Render("  "+trunc(n, lineW)))
		}
		if l := a.verdictLine(lineW); l != "" {
			v, _ := a.verdictFor(a.sel)
			b.WriteString("\n" + verdictStyle(v.Level).Render(l))
		}
		if l := a.fitLine(lineW); l != "" {
			b.WriteString("\n" + dimSt.Render(l))
		}
		if l := a.agentLine(lineW); l != "" {
			b.WriteString("\n" + dimSt.Render(l))
		}
	}
	return b.String()
}

// noteLine is the selected row's whole ttl text when its line in the
// models pane cuts it, so live numbers like "draft 71%" still show.
// Empty when it fits.
func (a *App) noteLine(lineW int) string {
	if a.sel >= len(a.rows) {
		return ""
	}
	r := a.rows[a.sel]
	if t := ttlFor(r); !strings.Contains(trunc(a.modelLine(r, len(a.alive) > 1), lineW), t) {
		return t
	}
	return ""
}

// modelLine is plain text; styling happens per whole row so truncation
// can't cut an ansi sequence in half.
func (a *App) modelLine(r sources.Row, multi bool) string {
	vram := "—"
	switch {
	case r.VRAM > 0:
		vram = gib(r.VRAM)
	case r.CPU == 100:
		vram = "cpu"
	}
	ttl := trunc(ttlFor(r), 18)
	if multi {
		return fmt.Sprintf("%-20s %6s  %-18s %-9s %6s", trunc(clean(r.Name), 20), vram, ttl, r.From, clean(r.Quant))
	}
	return fmt.Sprintf("%-20s %6s  %-18s %8s %6s", trunc(clean(r.Name), 20), vram, ttl, clean(r.Size), clean(r.Quant))
}

func ttlFor(r sources.Row) string {
	switch {
	case overdue(r):
		return "overdue, press u"
	case r.Expires.IsZero() && r.Note != "":
		return clean(r.Note)
	case r.Expires.IsZero():
		return "—"
	}
	ttl := time.Until(r.Expires).Round(time.Second).String()
	if partialCPU(r) {
		return fmt.Sprintf("cpu %d%% · %s", r.CPU, ttl)
	}
	return ttl
}

func trunc(s string, w int) string {
	r := []rune(s)
	if len(r) <= w || w < 2 {
		return s
	}
	return string(r[:w-1]) + "…"
}

// clean drops C0 (tab and newline too, every cell is one line), DEL and
// C1 from strings a server or client sent, so a model name can't move
// the cursor, retitle the window or write the clipboard. Invalid utf-8
// comes out as U+FFFD, so a lone 0x9b byte can't act as CSI either.
func clean(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 0x20 && r != 0x7f && !(r >= 0x80 && r <= 0x9f) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func overdue(r sources.Row) bool {
	return !r.Expires.IsZero() && time.Now().After(r.Expires)
}

// partialCPU is a model split across GPU and system RAM, as opposed to
// fully offloaded (0%) or fully on CPU (100%, which isn't a warning, just
// how the model was loaded).
func partialCPU(r sources.Row) bool {
	return r.CPU > 0 && r.CPU < 100
}

func modelInfos(rows []sources.Row) []proxy.ModelInfo {
	out := make([]proxy.ModelInfo, len(rows))
	for i, r := range rows {
		out[i] = proxy.ModelInfo{Name: r.Name, Ctx: r.Ctx, CPU: r.CPU, Ollama: r.Ollama}
	}
	return out
}

// notifyOverflow fires a desktop notification the first time a model's
// requests start running over context, then stays quiet on that model
// for a minute so a burst of rejected requests doesn't flood the desktop.
func (a *App) notifyOverflow() {
	if a.notify == nil {
		return
	}
	recent := a.store.Recent(32)
	newest := a.lastOverflowCheck
	for i := len(recent) - 1; i >= 0; i-- { // oldest first
		r := recent[i]
		if !r.When.After(a.lastOverflowCheck) || !r.Overflowed() {
			continue
		}
		if r.When.After(newest) {
			newest = r.When
		}
		if last, ok := a.lastOverflowNotify[r.Model]; ok && r.When.Sub(last) < time.Minute {
			continue
		}
		msg := fmt.Sprintf("%s is over context, requests are being rejected", r.Model)
		if r.Cut {
			msg = fmt.Sprintf("%s got a prompt over its context and cut it in half", r.Model)
		} else if !r.Overflow {
			msg = fmt.Sprintf("%s is at %d%% of its context, older messages may be dropped", r.Model, r.CtxPercent())
		}
		a.notify(msg)
		a.lastOverflowNotify[r.Model] = r.When
	}
	a.lastOverflowCheck = newest
}

// ctxMarker is the short requests-pane label for a request that used up
// (or blew past) the model's context window.
func ctxMarker(r proxy.Request) string {
	switch {
	case r.Overflow:
		return "ctx over, rejected"
	case r.Cut:
		return "ctx over, cut"
	case r.CtxPercent() >= 90:
		return fmt.Sprintf("ctx %d%%", r.CtxPercent())
	}
	return ""
}

// cacheMarker says how much of a prompt the server already had. Under 1k
// tokens reading it all again takes no time, so a low share means nothing.
func cacheMarker(r proxy.Request) string {
	if p := r.CachedPercent(); p >= 0 && r.PromptTk >= 1000 {
		return fmt.Sprintf("cached %d%%", p)
	}
	return ""
}

func (a *App) gpuPane() string {
	var b strings.Builder
	b.WriteString(titleSt.Render("GPU") + a.demoTitle())
	switch {
	case !a.gpu.Available():
		b.WriteString("\n" + dimSt.Render("no gpu tool found (nvidia-smi / rocm-smi)"))
	case a.gpuErr != nil:
		b.WriteString("\n" + dimSt.Render("gpu read failed: "+a.gpuErr.Error()))
	default:
		var totMiB int
		for i, g := range a.gpus {
			totMiB += g.MemTotal
			pct := 0
			if g.MemTotal > 0 {
				pct = g.MemUsed * 100 / g.MemTotal
			}
			st := lipgloss.NewStyle()
			if pct >= a.memAlert || g.Temp >= a.tempAlert {
				st = warnSt
			}
			b.WriteString("\n" + g.Name + "\n" + st.Render(fmt.Sprintf(
				"util %3s  mem %d/%d MiB (%d%%)  %s  %s",
				naPct(g.Util), g.MemUsed, g.MemTotal, pct, naTemp(g.Temp), naWatt(g.Power))))
			if t := a.throttleText(i); t != "" {
				b.WriteString("\n" + warnSt.Render(t))
			}
			if t := a.gpuHist[g.Name]; t != nil && len(t.util) > 1 {
				from := len(t.util) - max(0, min(len(t.util), ((a.w-6)/2-2-len("util   mem "))/2))
				b.WriteString("\n" + dimSt.Render("util ") + selSt.Render(sparkPct(t.util[from:])) +
					dimSt.Render("  mem ") + selSt.Render(sparkPct(t.mem[from:])))
			}
		}
		// how much of that the loaded models account for
		var modelB int64
		for _, r := range a.rows {
			modelB += r.VRAM
		}
		if modelB > 0 && totMiB > 0 {
			b.WriteString("\n" + dimSt.Render(fmt.Sprintf("models holding %s of %.1fG",
				gib(modelB), float64(totMiB)/1024)))
		}
	}
	return b.String()
}

// naPct/naTemp/naWatt render the -1 sentinel gpu.Read uses for fields
// nvidia-smi reports as "[N/A]" instead of showing a false zero.
func naPct(v int) string {
	if v < 0 {
		return "n/a"
	}
	return fmt.Sprintf("%d%%", v)
}

func naTemp(v int) string {
	if v < 0 {
		return "n/a"
	}
	return fmt.Sprintf("%d°C", v)
}

func naWatt(v float64) string {
	if v < 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.0fW", v)
}

func samples(gs []gpu.Stats) []proxy.GPUSample {
	out := make([]proxy.GPUSample, len(gs))
	for i, g := range gs {
		out[i] = proxy.GPUSample{
			Name: g.Name, Util: g.Util, MemUsed: g.MemUsed,
			MemTotal: g.MemTotal, Temp: g.Temp, Power: g.Power,
		}
	}
	return out
}

func (a *App) requestsPane() string {
	var b strings.Builder
	b.WriteString(titleSt.Render("REQUESTS"))
	if err := a.store.Err(); err != nil {
		b.WriteString("\n" + warnSt.Render("proxy failed: "+err.Error()))
		return b.String()
	}
	live, nfin := a.liveRows(a.reqRows())
	reqs := a.store.Recent(nfin)
	if len(reqs) == 0 && len(live) == 0 {
		b.WriteString("\n" + dimSt.Render("none yet. point your client at http://"+a.listen+" (e.g. OLLAMA_HOST="+a.listen+") to see live requests"))
		return b.String()
	}
	b.WriteString("\n" + dimSt.Render(fmt.Sprintf("%-9s %-26s %10s %6s %8s  %s", "TIME", "MODEL", "TOK/S", "OUT", "PROMPT", "TOTAL")))
	for _, l := range live {
		b.WriteString("\n" + l)
	}
	for _, r := range reqs {
		line := fmt.Sprintf("%-9s %-26s %10.1f %6d %8d  %s",
			r.When.Format("15:04:05"), trunc(clean(r.Model), 26), r.TokSec, r.OutTk, r.PromptTk, r.Total.Round(10*time.Millisecond))
		if m := ctxMarker(r); m != "" {
			line += "  " + warnSt.Render(m)
		}
		if m := cacheMarker(r); m != "" && lipgloss.Width(line)+2+len(m) <= a.w-6 {
			line += "  " + dimSt.Render(m)
		}
		b.WriteString("\n" + line)
	}
	return b.String()
}

func (a *App) byModelPane() string {
	var b strings.Builder
	b.WriteString(titleSt.Render("BY MODEL"))
	stats := a.store.ByModel()
	if len(stats) == 0 {
		b.WriteString("\n" + dimSt.Render("no traffic yet"))
		return b.String()
	}
	head := fmt.Sprintf("%-26s %6s %10s %9s %9s %10s", "MODEL", "REQS", "AVG TOK/S", "P50", "P95", "TOKENS OUT")
	wide := a.w-6 >= len(head)+8
	if wide {
		head += "  CACHED"
	}
	b.WriteString("\n" + dimSt.Render(head))
	for _, m := range stats {
		b.WriteString(fmt.Sprintf("\n%-26s %6d %10.1f %9.1f %9.1f %10d",
			trunc(clean(m.Model), 26), m.Count, m.AvgTok, m.P50, m.P95, m.OutTk))
		if !wide {
			continue
		}
		c := "—"
		if m.Cached >= 0 {
			c = fmt.Sprintf("%d%%", m.Cached)
		}
		b.WriteString(fmt.Sprintf("  %6s", c))
	}
	return b.String()
}

func (a *App) throughputPane() string {
	rates := a.store.TokRates(60)
	title := titleSt.Render("TOK/S")
	lr, lok := a.liveTotal()
	if len(rates) == 0 {
		if lok {
			return title + " " + selSt.Render(fmt.Sprintf("%.1f live", lr))
		}
		return title + " " + dimSt.Render("waiting for traffic")
	}
	peak := 0.0
	for _, v := range rates {
		if v > peak {
			peak = v
		}
	}
	p50, p95 := a.store.Percentiles()
	suffix := fmt.Sprintf("(peak %.0f · p50 %.0f · p95 %.0f", peak, p50, p95)
	if a.energyWh > 0 {
		suffix += fmt.Sprintf(" · %.1f Wh", a.energyWh)
		if tok := a.sessionTokens(); tok > 0 {
			suffix += fmt.Sprintf(" · %.0f tok/Wh", float64(tok)/a.energyWh)
		}
	}
	suffix += ")"
	w := a.w - len(suffix) - 16
	if w < 8 {
		w = 8
	}
	last, tag := rates[len(rates)-1], ""
	if lok {
		last, tag = lr, "live "
	}
	return fmt.Sprintf("%s %s  %.1f %s%s", title, selSt.Render(sparkline(rates, w)), last, tag,
		dimSt.Render(suffix))
}

func (a *App) inspectorPane() string {
	var b strings.Builder
	b.WriteString(titleSt.Render("INSPECT"))
	reqs := a.store.Recent(1)
	switch {
	case !a.inspect:
		b.WriteString("\n" + dimSt.Render("start mtop with -inspect to capture prompts and completions"))
		return b.String()
	case len(reqs) == 0:
		b.WriteString("\n" + dimSt.Render("no requests yet"))
		return b.String()
	}
	r := reqs[0]
	b.WriteString(dimSt.Render("  " + r.When.Format("15:04:05") + " " + clean(r.Model)))
	b.WriteString("\n" + dimSt.Render(fmt.Sprintf("load %s · prompt %s · %d→%d tok · %.1f tok/s",
		r.Load.Round(time.Millisecond), r.PromptEval.Round(time.Millisecond), r.PromptTk, r.OutTk, r.TokSec)))
	if r.TTFT > 0 {
		b.WriteString(dimSt.Render(" · ttft " + r.TTFT.Round(time.Millisecond).String()))
	}
	if r.Cached != nil {
		b.WriteString(dimSt.Render(fmt.Sprintf(" · %d cached", *r.Cached)))
	}

	switch {
	case r.Cut:
		b.WriteString("\n" + warnSt.Render(fmt.Sprintf("over the %d context, cut to %d tokens", r.Ctx, r.PromptTk)))
	case r.Ctx > 0 && ctxMarker(r) != "":
		b.WriteString("\n" + warnSt.Render(fmt.Sprintf("context %d/%d (%d%%), older messages likely dropped",
			r.PromptTk, r.Ctx, r.CtxPercent())))
	case r.Overflow:
		b.WriteString("\n" + warnSt.Render("context over, older messages likely dropped"))
	}
	b.WriteString("\n\n" + titleSt.Render("prompt") + "\n" + wrap(r.Prompt, a.w-6))
	if r.Thinking != "" {
		b.WriteString("\n\n" + titleSt.Render("thinking") + "\n" + dimSt.Render(wrap(r.Thinking, a.w-6)))
	}
	b.WriteString("\n\n" + titleSt.Render("completion") + "\n" + wrap(r.Completion, a.w-6))
	return b.String()
}

// wrap hard-wraps text to width and caps the height so the pane can't
// blow past the screen. ponytail: dumb wrap, good enough for eyeballing.
func wrap(s string, width int) string {
	if width < 10 {
		width = 10
	}
	if s == "" {
		return dimSt.Render("(empty)")
	}
	var out []string
	for _, line := range strings.Split(s, "\n") {
		r := []rune(clean(strings.ReplaceAll(line, "\t", "    "))) // slice runes, not bytes, so we don't cut a utf-8 char
		for len(r) > width {
			out = append(out, string(r[:width]))
			r = r[width:]
		}
		out = append(out, string(r))
		if len(out) >= 12 {
			out = append(out, dimSt.Render("…"))
			return strings.Join(out, "\n")
		}
	}
	return strings.Join(out, "\n")
}

func gib(n int64) string {
	return fmt.Sprintf("%.1fG", float64(n)/(1<<30))
}
