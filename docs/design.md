# mtop design notes

## What it is

A live terminal dashboard for the local-AI stack. You run models with Ollama, llama.cpp, LM Studio, vLLM, llama-swap, Lemonade or SGLang; mtop shows what's actually happening: loaded models, VRAM, tok/s, request log, GPU state. The thing people otherwise approximate with `nvtop` + server logs + guesswork.

Tagline: "htop for your local AI."

## Why

Everyone running local models eventually asks "why is this slow", "what's eating my VRAM", or "is it even using the GPU". The existing answers are either chat clients (oterm, parllama), one-shot benchmarks, cluster-ops tooling (DCGM, the inference-cluster llmtop), or a full Grafana stack nobody sets up for their desktop. Nothing owned the single-machine view when this started, so mtop does.

## Layout

```
+----------------------------+------------------------------+
| MODELS                     | GPU                          |
| name, from, size, quant,   | util %, mem used/total,      |
| vram, ttl                  | temp, power                  |
+----------------------------+------------------------------+
| REQUESTS (live)  /  BY MODEL (toggle with c)              |
+-----------------------------------------------------------+
| TOK/S sparkline · last · peak · p50 · p95                 |
+-----------------------------------------------------------+
```

Keyboard-driven, htop conventions, dark, no mouse.

## Data sources

| Server | What | How |
|--------|------|-----|
| Ollama | loaded models, VRAM, ttl | `GET /api/ps`, `/api/tags` |
| Ollama | per-request tokens + timings | through the proxy only. Ollama's `/metrics` (0.41 and newer) covers the whole server and gives mtop the queue; `eval_count`/`eval_duration` ride on the response itself, so only the caller sees them |
| llama.cpp | model from `/props`; running and queued requests from `/metrics`, the share of draft tokens accepted when a draft model is loaded, plus kv-cache use on builds that still report it | `/metrics` needs `--metrics` on launch |
| LM Studio | loaded models, quant, plus context length on v1 | `GET /api/v1/models`, one row per entry in `loaded_instances`; installs older than 0.4 fall back to `GET /api/v0/models`, rows with `state: "loaded"` |
| vLLM | model + cache use + running count | `/metrics`, prometheus text, model name from the label |
| llama-swap | running models, their state and ttl | `GET /running`; `u` unloads with `POST /api/models/unload/{model}` |
| Lemonade | loaded models, device (cpu/gpu/npu), ctx size; running requests and tok/s only when one model is loaded, since those numbers are server-wide | `GET /v1/health`, plus `/v1/stats` on v2026.43.3 and later; `u` unloads with `POST /v1/unload` |
| SGLang | model + kv-cache use + running count | model path from `GET /get_model_info`, the rest from `/metrics`, prometheus text |
| GPU | util, mem, temp, power | `nvidia-smi` / `amd-smi` / `rocm-smi` query output, no cgo. Windows AMD and Intel: PDH performance counters (util and memory only). Apple Silicon: unified-memory from `sysctl` + `vm_stat`, plus gpu utilization from `powermetrics` when mtop runs as root |

The proxy is the only piece that needs anything from the user: one env var (`OLLAMA_HOST=127.0.0.1:4321`, or `/v1` as an OpenAI base url). Bytes pass through untouched; the tap reads each line looking for the final chunk (ollama) or the usage block (openai-style). It stops buffering at 1 MiB if it hasn't found one, so a giant response still reaches the client whole, it just doesn't get counted. Ollama's tok/s comes from its own timings. For streamed openai-style requests it's decode-only: llama.cpp's `predicted_per_second` when the last chunk carries `timings` (also alongside a usage block), otherwise output tokens over the time since the first content chunk (`/v1/responses`, Ollama's `/v1`, LM Studio and vLLM send no timings), and wall time only when there was no first chunk or the window is under 50ms. Non-streamed requests stay wall time, as does `mtop compare -openai`. A stream with no usage block falls back to counting content chunks, marked estimated. `/v1/responses` is tapped the same way, off its usage object.

The same tap feeds the live rows. Each generation request is registered with the store before the upstream round trip (a server that sends headers only at the first token would otherwise hide the whole prefill), the tap counts content-bearing chunks as it parses them anyway (no extra goroutines or I/O), and the request is swapped for its finished record in one step. A chunk isn't always one token, so live counts show `~`. A non-streamed response is one object with the whole text and never counts. The first response chunk's model name replaces the one from the request body, which is how llama.cpp's alias gets through. A streaming flight that goes 10 minutes without a chunk stops being listed, in case a body was never closed; its record is still kept when it ends. The request record also carries TTFT, the time to the first content chunk. With `-inspect` the tap also buffers up to 2 KB each of prompt, thinking and completion, in memory only; none of it reaches the history file. Without the proxy the models and GPU panes still work, and the requests pane says how to fix itself.

Agent health comes from the request side. A client sends the whole conversation with every request, so the last assistant message holds the calls the model made the turn before. Each one is checked against the tool list in the same request: a known name, arguments that parse, the required ones present and of the right type. The same call with the same result 3 times in a row (or a pair of calls taking turns) is a loop, the rule `mtop agent` uses too. Arguments and results are only hashed and nothing is kept between requests but counts and tool names. It runs beside the stream, about 1 ms for a 130 KB conversation, and skips bodies over 8 MiB and requests without a tool list.

Traffic through the proxy is plain http with no auth. Fine on loopback, a bad idea anywhere else, so binding `-listen` to a non-loopback address prints a warning.

The proxy forwards everything to ollama, including the endpoints that delete or pull models, so it checks the Host and Origin on the way in. A request has to come in with a loopback Host (or the address you bound to), and any Origin header has to be local. That stops a web page you have open from POSTing to the proxy or rebinding dns to read it. The browser shares your loopback, so binding to 127.0.0.1 isn't enough by itself. CLI clients and SDKs send neither header and call with a loopback Host, so nothing changes for them.

mtop only touches the sleep-exempt llama.cpp endpoints (`/health`, `/props`, `/models`, `/metrics`). `/slots` is deliberately not polled: it wakes a sleeping server and resets `--sleep-idle-seconds`, so models would never unload. On a router, `/props` and `/metrics` are probed per loaded model with `?model=<id>&autoload=false`, never for an unloaded one.

`/metrics` on the proxy port re-exports what the tap has seen plus the last GPU read, prometheus format.

`mtop compare "<prompt>" model...` is a separate subcommand, not part of the dashboard. It sends the prompt to each model in turn (sequential, so they don't share the GPU mid-run) and prints tok/s, tokens, and total time, fastest first. Useful for "is the bigger model actually worth the slowdown" without eyeballing the requests pane.

`mtop agent <model>...` is the other subcommand. It gives a model 14 small coding tasks with five tools (list, read, edit, write, run tests) and judges the result by running hidden tests, never by reading the answer. The tasks are JavaScript because goja runs it in-process: nothing to install, and code a model wrote gets no disk, network or process access. Each check runs in a child process of mtop itself, so an endless loop or a memory blowup can be killed. Every task ships with a reference fix and wrong ones, and CI proves the tests accept the first and reject the rest. Ollama goes through `/api/chat`, the only route there that can set the context size, everything else through `/v1/chat/completions`. A run ends at 20 turns, 32k output tokens, 15 minutes or a loop. The verdict needs all the tasks and three runs of each, since the same seed doesn't repeat exactly. Results land in `~/.mtop/agent`, one JSON file per test, and `-last` compares two of them by their 95% ranges.

With `-history` the proxied requests get appended to `~/.mtop/history.jsonl` and read back on the next start, so the stats panes aren't empty after a restart. The file is trimmed to the last 256 on load. `-notify` fires a desktop notification (osascript, notify-send, or a powershell toast, whatever the OS has) the first time a GPU crosses the alert line.

`-ollama` takes a comma-list to watch several boxes at once; rows get tagged by host. `-inspect` keeps the prompt and completion text (control bytes stripped so a model can't smuggle escape sequences into the terminal, 2 KB cap) so pressing `i` shows the last request in full with its load/prompt/decode split. The GPU pane carries util and memory sparklines, and the TOK/S line totals session watt-hours and tokens-per-Wh from GPU power, an estimate since it reads the whole card, not just inference.

## Stack

Go + bubbletea + lipgloss. It's what this genre of tool is built with, the rendering problems are solved, and it cross-compiles to single static binaries for all three platforms in one CI job. goja, a JavaScript engine in Go, runs the code in `mtop agent`; it takes the download from about 3.6 to 7 MB.

## Unloading models

Ollama is supposed to evict idle models and sometimes doesn't. A model can sit past its expiry holding VRAM until someone runs `ollama stop`. mtop marks those rows overdue. `u` unloads the selected model with a generate call carrying `keep_alive: 0`, which is all `ollama stop` does anyway. `-idle-unload 15m` does the same automatically, off the last traffic seen through the proxy. llama-swap and Lemonade have their own unload endpoints. The rest don't expose one, so `u` on their rows just says so.

## Non-goals

- Not a chat client.
- Not a cloud-spend tracker.
- Not cluster ops.
- No telemetry, no accounts, no cloud. Local tool for local AI.

## Known risks

Ollama could ship a built-in `ollama top` someday. If it does, mtop still has the part ollama won't build: one view across every local server plus the GPU. The proxy needs a one-line config change and some people won't bother, which is fine, half the tool works without it. And a live row counts chunks, not tokens, so its rate can under-read when a server batches several tokens into one chunk; the `~` says so.

