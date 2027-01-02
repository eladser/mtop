# Changelog

## 1.10.0 (2027-01-07)

### Added
- Anthropic-style requests (`/v1/messages`), so Claude Code on a local model shows up like any other client: requests live and finished, tok/s, context warnings, the inspector, and its tool calls and loops. Point it at mtop with `ANTHROPIC_BASE_URL=http://127.0.0.1:4321`.
- How much of each prompt came from the server's cache. Requests with a prompt of 1,000 tokens or more show `cached 95%`, the per-model view (`c`) has the share over all requests, and the inspector has the token count. Read from Ollama (`prompt_eval_cached_count`), OpenAI-style chat and `/v1/responses` (`cached_tokens`), Anthropic-style replies (`cache_read_input_tokens`) and llama.cpp's timings (`cache_n`). A server that doesn't report it shows nothing.
- A why-slow line when the server reads a long prompt again although it had seen it: `re-read 12k tokens: system prompt changed`. It names what changed (system prompt, tools, an earlier message, a system message added later) or says `cache not reused` when the client changed nothing. It stays up for at least 30 seconds and shows from 4,000 tokens up, for servers that report cached tokens. mtop keeps hashes of recent prompts to compare, never the text.
- `3 requests queued` in the why-slow line for Ollama 0.41 and newer, when one model is loaded.
- `mtop_tokens_cached_total` per model in `/metrics`, for models whose server reports it, with a new panel in the Grafana dashboard.
- `mtop --demo` has an agent whose system prompt changes mid-session.

### Fixed
- On terminals under 192 columns the GPU graphs outgrew their pane, and the memory graph wrapped onto a second line.
- No warning when Ollama cut a prompt in half. A long chat loses its oldest messages and ends up near 100% of the context, which mtop already flagged. When that isn't enough, because the system prompt and tools alone are too big, Ollama keeps half the context and drops the rest: 2,050 tokens of a 4k context, whatever was sent. mtop read that as half empty. Those requests now say `ctx over, cut`. Claude Code sends 12,000 tokens before the first question, so on a 4k context it hit this every time.
- Models with a separate draft model, `gemma4` for example, showed the wrong VRAM on Ollama 0.40 and older: 1.4 GB for a `gemma4:12b` that takes 9.6 GB, and no warning when part of it ran on CPU. Those versions report the draft's size instead of the model's, so mtop now shows `—` and says `VRAM needs Ollama 0.41`, which reports it right.

## 1.9.0 (2026-12-24)

### Added
- `mtop agent <model>` gives a model 14 small coding jobs, 3 runs each, with tools to list, read, edit and write files and run the tests, and checks the result by running the code. The tasks are JavaScript and run inside mtop in a sandbox with no disk or network, so there's nothing to install. The scorecard lists passes per task and why runs failed, valid tool calls, edits applied, loops, prefill and decode speed at several context sizes, VRAM and energy, and ends with a verdict: small fixes and bigger jobs are each `good for` (80% of runs or more), `hit and miss on` (50% or more) or `not good for`. Several models run one after the other and end in a table side by side. `-quick` runs three tasks once, without a verdict. Tested on Ollama 0.32, llama.cpp b13044 and vLLM 0.35.0; `-openai` takes the url of any other OpenAI-style server.
- Results are saved in `~/.mtop/agent` with the model's digest, quant, server version, driver and context. `mtop agent -last <model>` shows the last one and what changed since the run before, and says better or worse only when the 95% ranges of the two don't overlap. `-md` prints a Markdown table, `-card out.svg` draws an image, `-json` prints everything and `-keep` includes every message.
- Agent health for live traffic through the proxy. The selected model shows `tools 97% valid · 1 loop`: calls to a tool that exists with the arguments it asks for, and how often the agent got stuck. The same call with the same result three times in a row, or two calls taking turns, turns the why-slow line into `agent repeating edit_file, 4x` until it moves on. Works with Ollama's `/api/chat`, `/v1/chat/completions` and `/v1/responses`.
- `-notify` covers an agent stuck in a loop, at most once a minute per model.
- `mtop_tool_calls_total` (`model`, `valid`) and `mtop_agent_loops_total` (`model`) in `/metrics`, with two new panels in the Grafana dashboard.
- `mtop --demo` has an agent that gets stuck on an edit and recovers.

### Fixed
- The proxy could cut off a response when the server answered before reading the whole request, an early 401 for example.
- A one-token reply read as 1,000,000 tok/s, because Ollama and llama.cpp report 1µs for it. Those replies, and requests without a speed such as rejected ones, no longer count in the tok/s averages, percentiles and `mtop_tok_per_s`.

## 1.8.0 (2026-12-07)

### Added
- `/metrics` has `# HELP` and `# TYPE` lines, a `mtop_tokens_in_total` counter for prompt tokens, and `mtop_ttft_seconds`, time to first token per model (p50, p95, sum and count).
- GPU metrics carry an `index` label next to `gpu`, so two identical cards no longer collide on one series.
- A Grafana dashboard, `docs/grafana/mtop.json`: GPU stats, decode tok/s and time to first token per model, request and token rates, tokens per joule, CPU offload and context overflows, with data source, instance and model pickers. Import it from Dashboards → New → Import.
- vLLM and SGLang rows show the prefix cache hit rate (`· prefix 73%`): vLLM's since the server started, from `vllm:prefix_cache_hits` over `vllm:prefix_cache_queries`, SGLang's from `sglang:cache_hit_rate`.
- The context fit line for models on a llama.cpp router started with `--models-memory-margin` (llama.cpp b11930 and later), and their VRAM in the models table. The router measures each model's memory at two context sizes; the difference gives what a token of context costs, and the trained context comes from `/models`. Tested with llama-server b13044 on an RTX 5090: qwen3 0.6B came out at 114,688 bytes a token, which is what its 28 layers and 8 KV heads cost in f16.

### Changed
- A model already at its full trained context reads `full 40k fits on GPU` instead of `no room to grow on GPU`. llama.cpp's `--fit` loads models that way whenever they fit.
- `mtop_tok_per_s` is per model (`model` label) and has `_sum` and `_count`, so `rate(mtop_tok_per_s_sum[5m]) / rate(mtop_tok_per_s_count[5m])` gives the mean over any window. The global quantile lines without a model are gone.
- `mtop_ctx_overflow_total` lists every model mtop has seen, at 0 until one overflows, so `rate()` catches the first overflow.
- GPU temperature and power are left out where the platform can't read them, instead of showing -1.

### Fixed
- `mtop_requests_total` and `mtop_tokens_out_total` were counted from the last 256 requests, so they stalled or dropped once the buffer was full and Grafana's `rate()` read each drop as a counter reset. They count every request since mtop started now. Requests loaded with `-history` don't count.
- GPU temperature read 0°C on NVIDIA driver 621, whose `nvidia-smi` prints it with decimals (`34.91`), so the temperature alert never fired.
- Prometheus running in Docker Desktop or Podman got a 403 from `/metrics`, because the proxy only accepts a loopback Host to stop DNS rebinding. `host.docker.internal` and `host.containers.internal` now reach `/metrics`, and nothing else.

## 1.7.0 (2026-12-02)

### Added
- How much context fits on the GPU, for each loaded Ollama model. The selected model gets a line under the models table: `ctx 4k · up to 22k fits on GPU`, `ctx 4k · full 40k fits on GPU` when its whole trained context fits, or `no room to grow on GPU`. It's worked out from what a token of context costs in KV cache (layer and KV head counts from `/api/show`, with sliding-window, MLA and hybrid recurrent layers counted the way llama.cpp allocates them), the VRAM free right now, and the 1 GiB llama.cpp's `--fit` leaves free on each GPU. Tested against Ollama 0.32 on an RTX 5090: reloading a model at the context mtop gave kept it all on the GPU. Ollama doesn't report its KV cache type or parallel slots, so mtop reads `OLLAMA_KV_CACHE_TYPE` and `OLLAMA_NUM_PARALLEL` from its own environment. No fit for an Ollama on another machine, MLX models, Apple unified memory, or the other servers, which don't expose layer shapes.
- The `38% of model on CPU` verdict says which context would put the whole model on the GPU (`fits at ctx 16k`), or `GPU too full` when even a small one wouldn't.

### Changed
- `mtop --demo` runs on a simulated 16 GB card, with qwen3:8b at its full 40k context spilling 38% to CPU where qwen3:32b used to be.

## 1.6.0 (2026-11-17)

### Added
- Requests in flight show at the top of the requests pane with a `▶`: elapsed time, output chunks so far (`~42`), a live tok/s once a stream has 3 chunks, and at 100 columns the TTFT and decode time (`ttft 0.42s · dec 3.5s`). A request that is still waiting shows `prefill`, a non-streamed one `not streaming`. The TOK/S line shows the summed live rate. More live requests than fit collapse into a `+N more live` row.
- The inspector shows the request's TTFT, and `-history` records it.
- `mtop --demo` runs on simulated models, traffic and a GPU, so there is something to look at without a server. It opens no port and writes no files, and nothing in it uses the config. Titles and the status line are marked DEMO.
- The Lemonade row shows running requests and tok/s from `/v1/stats` (v2026.43.3 and later). Lemonade reports them server-wide, so they only show with one model loaded.
- The llama.cpp row shows queued requests (`3 queued`) and, with a draft model, the share of draft tokens accepted since the server started (`draft 71%`).
- On a llama.cpp router each loaded model gets its own slots, context size and running/queued counts, so context-overflow warnings work there too.
- A why-slow line under the models table for the selected model: `rejected: context full`, `prompt cut to fit context`, `38% of model on CPU`, `3 requests queued` / `6 requests, 4 slots`, `context 94% full`. Other models with a verdict get a `!` and a warn color. Queue detection needs llama.cpp, vLLM or SGLang; Ollama doesn't report slots or a queue.
- A `hw thermal slowdown`, `hw power brake` or `hw slowdown` line in the GPU pane when nvidia-smi reports a hardware throttle flag for 3 polls in a row with the card at 30% util or more. NVIDIA only.

### Changed
- tok/s for streamed OpenAI-style requests (llama.cpp, LM Studio, vLLM, SGLang, Ollama's `/v1`, `/v1/responses`) is decode-only now: llama.cpp's own `predicted_per_second` when it sends one, otherwise output tokens over the time since the first token, so prompt processing and model load no longer count. `-history` mixes the old wall-time numbers and the new ones. Non-streamed requests, Ollama's native API and `mtop compare -openai` are unchanged.

### Fixed

- A llama.cpp router showed a phantom `none` row instead of its loaded models.
- The llama.cpp row read `kv 0%` on current llama.cpp, which dropped the kv-cache gauge from `/metrics`. The kv figure only shows when the server reports it.
- Notes too long for the TTL column (llama.cpp's `3 queued` and `draft 71%`, Lemonade's tok/s) were cut off with no way to see the rest. The selected model's full note now shows on a dim line under the table when its row cuts it.
- Model names, notes, size and quant from a server, and model names in proxied requests, reached the terminal as sent, so an escape sequence in one could clear the screen, change the window title or write the clipboard. Control characters are dropped from them now.
- With three servers up and models on disk, the models pane title wrapped onto a second line in a 100-column terminal and pushed the status line off screen. The title drops the disk count first, then cuts the server list, so it stays on one line.
- The inspector showed prompt, thinking and completion text as sent, so escape sequences in them reached the terminal. They are dropped now, and tabs become spaces.
- A long model name (a Hugging Face path, say) wrapped the requests and by-model panes and pushed the status line off screen. Names are cut to 26 columns.
- The status line was wider than an 80-column terminal and wrapped. It drops help hints until it fits.
- tok/s on short replies read too high: the first token counted as decoded. The first token now opens the timing window instead of filling it.
- Bubble Tea updated to v2.1.1 for GHSA-qc58-pfg9-7pph.
- CI ran with the repo's default token permissions; it gets a read-only token now.
- The data sources table in `docs/design.md` still listed LM Studio's v0 endpoint and llama.cpp's `/slots`, and had no llama-swap, Lemonade or SGLang rows.

## 1.5.0 (2026-09-30)

### Added
- Partial-offload warning: an Ollama model split between GPU and system RAM gets a warn-colored row and `cpu 38%` next to its ttl. A model fully on CPU shows `cpu` in the VRAM column.
- Context-overflow warning in the requests pane (`ctx 97%`, or `ctx over, rejected`) and the inspector. Three signals: a 4xx context error from llama.cpp, vLLM, SGLang or Ollama; Ollama prompts at 90% or more of `context_length`, which it truncates silently; and `usage.prompt_tokens` (or llama.cpp timings) against the context size llama.cpp, LM Studio and Lemonade report.
- llama-swap (found through `-llamacpp`, or `-llamaswap`), Lemonade (`-lemonade`, :13305) and SGLang (`-sglang`, :30000). `u` unloads on llama-swap and Lemonade.
- AMD GPUs via amd-smi, ROCm 6 and 7 output.
- AMD and Intel GPUs on Windows through performance counters: util and memory, no temperature or power.
- `/metrics` gains `mtop_model_cpu_percent` and `mtop_ctx_overflow_total`.
- `-notify` also fires when a model loads partly on CPU and when a model's requests run over context (once a minute per model at most).
- Reasoning models: thinking tokens count toward tok/s estimates (`reasoning_content` and `reasoning` deltas), and the inspector shows the thinking text separately from the answer, for Ollama native, OpenAI-style and `/v1/responses` traffic.
- The inspector captures the completion for OpenAI-style and `/v1/responses` requests too, not just Ollama native.

### Changed
- amd-smi is preferred over rocm-smi when both are installed.
- Models pane shows NAME, VRAM and TTL first, so the cpu and overdue markers stay visible in a narrow terminal.
- Bubble Tea v2 and Lip Gloss v2.
- The proxy peeks at request bodies (for the model name) up to 8 MiB; anything larger passes through unlabelled.

### Fixed
- A llama.cpp router showed a phantom `none` row instead of its loaded models.
- An older Lemonade on :8000 showed up as vLLM.
- The by-model view reshuffled rows that tied.
- llama-swap on :8080 also showed up as a second llama.cpp row.
- Captured prompt and completion text was written to the history file with `-history -inspect` (1.3 and 1.4). It stays in memory now, and old history lines still load.
- The inspector never captured prompts sent as content-part arrays (`[{"type":"text",...}]`) or as `/v1/responses` `input`.

## 1.4.0 (2026-09-30)

### Added
- The proxy records `/v1/responses` requests, streamed and not.
- llama.cpp router mode: a llama-server started without `-m` lists every loaded model instead of one "(model)" row.
- LM Studio's v1 REST API (`/api/v1/models`, 0.4 and later), with a fallback to v0 for older installs.

### Fixed
- A llama.cpp router showed a phantom `none` row instead of its loaded models.
- vLLM kv-cache always read 0% on vLLM 0.12+, which renamed the metric to `vllm:kv_cache_usage_perc`. Both names are read now.
- Any server answering on a probed port (a dev server on :8000, say) showed up as a phantom vllm or llama.cpp row. Non-2xx responses now count as nothing there.
- Streamed OpenAI-style requests without a `usage` block weren't recorded. They are now, using llama.cpp's own timings when present and a chunk-count estimate otherwise (marked as estimated). The proxy still passes the stream through untouched.
- nvidia-smi fields reported as `[N/A]` showed as 0; they show as `n/a` and stay out of the energy total.
- An unreadable rocm-smi response left the GPU pane blank with no error.
- Model names with unusual characters could break the unload request.

## 1.3.0 (2026-06-18)

### Added
- Multi-host: `-ollama` takes a comma list and stacks models and GPUs from each box.
- GPU util and memory sparklines.
- Request inspector (`-inspect`, then `i`): last prompt, completion, and a load/prompt/decode split.
- Session energy on the TOK/S line: watt-hours and tokens per watt-hour.
- `compare -openai <url>` for llama.cpp, LM Studio or vLLM.
- `-mem-alert` and `-temp-alert` thresholds.

## 1.2.0 (2026-06-11)

### Added
- `mtop compare "<prompt>" model1 model2`: same prompt, several ollama models, tok/s side by side.
- `-notify`: desktop notification when a GPU crosses the alert line.
- `-history`: recent requests kept in `~/.mtop/history.jsonl` across restarts.
- Real GPU utilization on Apple Silicon when run with sudo.
- GPU pane shows VRAM held by loaded models; `/metrics` includes GPU gauges.

## 1.1.3 (2026-06-10)

### Security
- The proxy only answers loopback callers and rejects cross-origin requests, so a browser tab can't drive the ollama API through it.

### Fixed
- A llama.cpp router showed a phantom `none` row instead of its loaded models.
- `/metrics` per-model rows and percentiles could disagree under load.
- Footer showed the proxy address with `-no-proxy`.
- The 1 MiB stream cap wasn't applied to the final flush.

## 1.1.2 (2026-06-10)

### Fixed
- A llama.cpp router showed a phantom `none` row instead of its loaded models.
- Proxy stops buffering after 1 MiB while looking for the final chunk.
- `~/.mtop.conf` values no longer leak into the environment of child processes.
- Warning when the proxy binds beyond loopback.
- golang.org/x/text updated past known CVEs.

## 1.1.1 (2026-06-10)

### Fixed
- A llama.cpp router showed a phantom `none` row instead of its loaded models.
- Model rows wrapped and broke the layout with more than one server up.

## 1.1.0 (2026-06-10)

### Added
- llama.cpp, LM Studio and vLLM sources.
- OpenAI-style requests counted by the proxy.
- AMD GPUs via rocm-smi; unified memory on Apple Silicon.
- Per-model stats table (`c`), `/metrics` endpoint, alert colors, `~/.mtop.conf`.

## 1.0.0 (2026-06-09)

First release: models, GPU, requests and throughput panes, per-request tok/s through a pass-through proxy, model unload, and `-idle-unload`.
