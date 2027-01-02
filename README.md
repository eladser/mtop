![mtop - htop for your local AI](docs/img/banner.png)

[![release](https://img.shields.io/github/v/release/eladser/mtop)](https://github.com/eladser/mtop/releases)
[![winget](https://img.shields.io/winget/v/eladser.mtop)](https://winstall.app/apps/eladser.mtop)
[![license](https://img.shields.io/github/license/eladser/mtop)](LICENSE)

![demo](docs/img/demo.gif)

One terminal window for whatever you're running locally (Ollama, llama.cpp, LM Studio, vLLM, llama-swap, Lemonade, SGLang). It shows the loaded models and how much VRAM they're sitting on, the GPU, and the requests going through with their tok/s, live while they stream. When a model is slow and mtop can tell why (spilled to CPU, context full, requests queueing, an agent's prompt read from scratch again), it says so under the models table. For Ollama models it also works out how much context still fits on the GPU, from the model's layer shapes and the VRAM that's free right now. Hit `c` to flip the middle pane to per-model stats.

It also answers "can this model run a coding agent on my card?". [`mtop agent`](#testing-a-model-as-a-coding-agent) gives a model small coding jobs and checks the work, and when your own agent goes through the proxy, mtop tells you if it's stuck.

It'll also kick out models that won't leave. Pick one, press `u`, gone. Ollama is supposed to unload idle models on its own and usually does, but every so often `ollama ps` shows something that expired ten minutes ago still parked on 8 gigs. mtop flags those as overdue. `-idle-unload 15m` clears them for you.

## Install

macOS or Linux:

```
brew install eladser/tap/mtop
```

Windows:

```
scoop bucket add eladser https://github.com/eladser/scoop-bucket
scoop install mtop
winget install eladser.mtop
```

Or grab a binary from [releases](https://github.com/eladser/mtop/releases), or build it with `go install github.com/eladser/mtop@latest`.

Run `mtop`. It looks for the usual servers on their usual ports, no config file to write.

No model server running? `mtop --demo` plays a looping 40-second scenario on simulated models, traffic and a GPU, so you can see every pane. It opens no port and touches no server.

## Seeing requests

Most local servers don't expose per-request numbers anywhere. The data only exists in the response stream as it streams. So mtop runs a little pass-through proxy on `127.0.0.1:4321` and reads the numbers off the wire. Point your client at it:

```
OLLAMA_HOST=127.0.0.1:4321              # ollama clients
base_url = "http://127.0.0.1:4321/v1"   # openai-style clients
ANTHROPIC_BASE_URL=http://127.0.0.1:4321  # claude code
```

For Claude Code on an Ollama model, `OLLAMA_HOST=127.0.0.1:4321 ollama launch claude` sets everything up.

Your client gets the exact same bytes back. By default the proxy forwards to ollama; `-target` aims it at llama.cpp or LM Studio instead. The models and GPU panes don't need any of this.

A request still streaming sits at the top of the pane with a `▶`: how long it's been going, tokens so far and the live tok/s, plus time to first token and decode time if the terminal is wide enough. For streamed OpenAI-style requests the final tok/s is decode only, so a slow prompt or a cold model load doesn't drag it down.

The same port answers `/metrics` in prometheus format: requests, prompt, cached and output tokens, tok/s and time to first token per model, tool calls and agent loops, CPU offload, context overflows and the GPU gauges. [docs/grafana/mtop.json](docs/grafana/mtop.json) is a Grafana dashboard for it (Dashboards → New → Import, or import ID [26183](https://grafana.com/grafana/dashboards/26183) from grafana.com). Prometheus in Docker Desktop or Podman scrapes `host.docker.internal:4321` (or `host.containers.internal:4321`); on Linux run it with `network_mode: host` and scrape `127.0.0.1:4321`.

![mtop's Grafana dashboard](docs/img/grafana.png)

### When your agent gets stuck

Point a coding agent at the proxy and the selected model gets one more line: `tools 97% valid · 1 loop`. A call is valid when the tool exists and the arguments are the ones it asks for. A loop is the same call getting the same result three times in a row, or two calls taking turns. While it lasts, the line under the models table reads `agent repeating edit_file, 4x`, and `-notify` sends a notification. Both counts are in `/metrics` and the Grafana dashboard.

![mtop with an agent stuck in a loop](docs/img/screenshot.png)

mtop reads this from the requests, since the agent sends the whole conversation every time. It keeps counts and tool names only. It works for agents that use Ollama's own API, an OpenAI-style one or an Anthropic-style one like Claude Code.

### When every turn starts with a long wait

An agent sends its whole conversation every turn. The server skips what it already read, so a turn is quick until something near the top changes and it has to start over. mtop shows how much of each prompt came from the cache, and names what broke it:

![mtop showing a prompt that was read again because the system prompt changed](docs/img/reread.png)

This is Claude Code on qwen3.8:27b and an RTX 5090. Each new session put something different in the system prompt and waited about 4s for its first token. With `CLAUDE_CODE_ATTRIBUTION_HEADER=0`, new sessions reuse the cache and wait 0.4s. The [FAQ](#faq) has the other causes.

## Keys

| key | does |
|-----|------|
| `↑`/`↓`, `k`/`j` | move the selection |
| `u` | unload the selected model |
| `c` | swap recent requests for per-model stats |
| `i` | inspector: the last request's prompt, thinking (reasoning models), completion, and timing breakdown (needs `-inspect`) |
| `q` | quit |

## Testing a model as a coding agent

`mtop agent` gives a model 14 small coding jobs, three times each, on your own server and GPU. It gets tools to list, read, edit and write files and to run the tests, and a job counts only when the code works afterwards:

```
$ mtop agent qwen3:8b
qwen3:8b  Q4_K_M  ollama 0.32.13  RTX 5090 32 GB  ctx 32k  all on GPU  3 runs a task

  fix a one-line bug                   3/3    4 turns
  add a parameter                      0/3    stopped with the tests failing
  rename across files                  1/3    stopped with the tests failing
  edit one of two look-alikes          3/3    3 turns
  quotes and backslashes               0/3    edits didn't match the file (17 of 17)
  fix from a failing test              3/3    7 turns
  the file isn't what you were told    1/3    edits didn't match the file (7 of 7)
  find the right file                  2/3    ran out of tokens
  leave correct code alone             3/3    2 turns
  a small bug after a long read        2/3    edits didn't match the file (11 of 11)
  a bug far from where it shows        0/3    stopped with the tests failing
  a feature with several rules         0/3    stopped with the tests failing
  merge copies that differ             0/3    stopped with the tests failing
  docs that are out of date            0/3    stopped with the tests failing

  tasks       18/42
  tool calls  248/257 valid
  edits       46/111 applied
  loops       4/42 runs
  quit early  16/42 runs
  gpu         peak 17.0 of 32 GB, 14 Wh per finished task

  verdict     hit and miss on small fixes, not good for bigger jobs
              56 of 84 edits in failed runs didn't match the file

  ctx           prefill         decode  first token
  4k        12369 tok/s      183 tok/s         0.6s
  16k       10175 tok/s      148 tok/s         2.0s
  32k       10176 tok/s      148 tok/s         2.7s
```

Small fixes and bigger jobs (a rename across files, an undo feature, merging copies) are graded apart: `good for` means 80% of the runs or more worked, `hit and miss on` 50% or more.

Give it several models and it ends with a table side by side. `-quick` runs three jobs once, for a first impression without a verdict. On an RTX 5090 a full test took between 2 and 45 minutes, depending on the model. Ctrl+C prints what's done so far.

It loads Ollama models with a 32k context, or what fits on the GPU if that's less (`-ctx` changes it). It asks every server mtop knows for the model; `-openai http://127.0.0.1:8080/v1` picks one. vLLM has to be started with `--enable-auto-tool-choice` and the `--tool-call-parser` for your model.

Results are saved in `~/.mtop/agent`. After a new quant, driver or Ollama version, run it again and `mtop agent -last qwen3:8b` shows what changed. Models don't answer the same way twice, so it only says better or worse when the difference is bigger than chance. `-md` prints a Markdown table for an issue or a post, and `-card out.svg` draws this:

![mtop agent's results for two models](docs/img/agent.svg)

Results for eleven models on an RTX 5090 are in [docs/agent-results.md](docs/agent-results.md), and you can add your own card there.

The jobs are JavaScript, and mtop runs the code itself in a sandbox with no disk or network. They're in [internal/agent/tasks](internal/agent/tasks) if you want to see what's asked. It's a test of small edits with tools: 14 jobs can tell a model that works from one that doesn't, and can't rank two good ones.

## Comparing models

`mtop compare` runs the same prompt past a few ollama models, one at a time so they're not fighting for the GPU, and prints how each did:

```
$ mtop compare "explain tcp in one sentence" qwen3:0.6b smollm2:135m
MODEL                         TOK/S      OUT      TOTAL
qwen3:0.6b                    798.1      175      446ms
smollm2:135m                  795.3       29     10.72s
```

tok/s is decode speed; TOTAL is wall-clock and includes the model load on the first call. Point it at another box with `-ollama`, or compare models on an OpenAI-style server with `-openai http://127.0.0.1:8080/v1`.

## Flags

```
-ollama       ollama base url, or a comma list to watch a few boxes at once
-llamacpp     llama.cpp server url        (default http://127.0.0.1:8080, empty to skip)
-lmstudio     lm studio url               (default http://127.0.0.1:1234, empty to skip)
-vllm         vllm url                    (default http://127.0.0.1:8000, empty to skip)
-llamaswap    llama-swap url, only if it's not on the -llamacpp url
-lemonade     lemonade url                (default http://127.0.0.1:13305, empty to skip)
-sglang       sglang url                  (default http://127.0.0.1:30000, empty to skip)
-listen       proxy listen address        (default 127.0.0.1:4321)
-target       proxy upstream              (defaults to the ollama url)
-idle-unload  unload models idle this long, e.g. 15m (default off)
-notify       desktop notification on a gpu alert, cpu offload, context overflow, or an agent stuck in a loop
-history      keep recent requests across restarts (~/.mtop/history.jsonl)
-mem-alert    gpu memory percent for the alert line (default 93)
-temp-alert   gpu temperature for the alert line (default 87)
-inspect      capture prompt, thinking and completion text (kept in memory, never written to history)
-no-proxy     don't run the proxy
--demo        run on simulated models, traffic and a GPU (no server needed)
```

The TOK/S line also tracks session energy: watt-hours used and tokens per watt-hour, from whole-GPU power. It's an estimate (the whole card, not just inference), so read it as a rough efficiency number, not a meter.

Every flag has an `MTOP_*` env var too, and `~/.mtop.conf` can hold them so you're not retyping a homelab box:

```
MTOP_OLLAMA=http://homelab:11434
```

## FAQ

**Does the proxy add latency?**
No. Bytes go straight through and the counters get read on the way past. Same response, same speed.

**Requests pane says "none yet".**
Your client is talking to the server directly. Send it through the proxy and they'll show up. The models and GPU panes work regardless.

**What's "overdue"?**
Ollama said it'd unload a model by a certain time and didn't. Press `u`, or set `-idle-unload` and stop thinking about it.

**A model row says `cpu 38%`.**
38% of that model didn't fit in VRAM and runs from system RAM, which is why it's slow. Free some VRAM, pick a smaller quant, or lower `num_ctx`. For Ollama models the `↳` line says how far: `38% of model on CPU · fits at ctx 16k` means reload it with `num_ctx` 16384 (or `OLLAMA_CONTEXT_LENGTH`) and it's all on the GPU. `GPU too full` means no context is small enough, the weights themselves don't fit next to what else is loaded. `cpu` in the VRAM column means it's all on CPU. Ollama and Lemonade report this; llama.cpp and LM Studio don't expose their offload split, so their rows never show it.

**VRAM is `—` and the line below says `VRAM needs Ollama 0.41`.**
The model comes with a separate draft model, like `gemma4` does, and Ollama 0.40 and older report the draft's size instead of the model's. They also call it all on GPU when it isn't. Update Ollama and the number and the CPU warning are back.

**There's a `↳` line under the models table.**
That's mtop's guess at why the selected model is slow: `38% of model on CPU`, `context 94% full`, `prompt cut to fit context`, `3 requests queued`. Other models with a reason get a `!`. Queueing shows for llama.cpp, vLLM, SGLang and Ollama 0.41 or newer. Ollama counts requests for the whole server, so there it needs exactly one model loaded. A `hw thermal slowdown` or `hw power brake` line in the GPU pane means the card is throttling itself (NVIDIA only).

**It says `re-read 12k tokens`.**
An agent sends the whole conversation every turn, and the server normally skips the part it already read. This time it couldn't, and on a slow card that's most of the wait. The server can only reuse a prompt up to the first difference, so a small change near the top costs everything after it. The rest of the line says what it was:

- `system prompt changed`: often a clock or a version in the first lines. Claude Code puts a tag there that depends on your first message, so a new session usually starts from zero; `CLAUDE_CODE_ATTRIBUTION_HEADER=0` turns it off (`ollama launch claude` already does).
- `tools changed`: a tool or MCP server was added, removed or edited.
- `earlier message changed`: the agent rewrote its history, to clear old tool results for example.
- `system message added`: Ollama moves every system message to the top, so one sent later in the chat pushes everything else down. Claude Code does this when it starts a subagent.
- `cache not reused`: the client sent the same start, but the server had dropped it. Usually another client used the model in between.

**What's `ctx 4k · up to 22k fits on GPU`?**
The selected Ollama model runs with a 4k context and could load with up to 22k and still sit entirely on the GPU. Ollama picks the context from total VRAM (4k under 23 GB, 32k up to 47 GB, 256k above), so on a 12 or 16 GB card you're often running 4k with room to spare. `full 40k fits` means the model's whole trained context fits. `no room to grow` means it's already at the edge.

mtop works it out from the KV cache each token of context costs (layer and head counts from `/api/show`, with sliding-window, MLA and hybrid models counted properly), the VRAM free right now, and the 1 GB margin llama.cpp keeps free when it places layers. It errs low: on Windows the driver will also evict other apps' VRAM, so a few k more usually fits. Ollama doesn't report its KV cache type or parallel slots, so mtop reads `OLLAMA_KV_CACHE_TYPE` and `OLLAMA_NUM_PARALLEL` from its own environment. If Ollama runs with different values (a systemd unit with its own env, say), the number is off by that factor. An Ollama on another machine gets no fit, since the GPU mtop reads is this one's.

A llama.cpp router started with `--models-memory-margin` gets the same line for each loaded model. The router measures every model's memory at two context sizes, and the difference is what a token of context costs, read straight from llama.cpp instead of worked out. Without that flag, and on single-model llama.cpp, LM Studio and vLLM, there's nothing to read, so no fit.

**A request says `ctx 97%`.**
The prompt filled 97% of the model's context window. Ollama quietly drops the oldest part of a prompt that doesn't fit, so from 90% up the model has probably lost the start of the conversation. `ctx over, cut` means even that wasn't enough and Ollama cut the prompt to half the context, which breaks most agents. `ctx over, rejected` means the server refused it outright. Raise the context size or send less.

**llama.cpp shows up thinner than ollama.**
Start it with `--metrics` for running and queued requests, the share of draft tokens accepted when you run a draft model (`-md`), and kv-cache use on builds that still report it. Without that flag it only hands out the model name.

**Does mtop wake a sleeping llama.cpp?**
No. It only reads `/health`, `/props`, `/models` and `/metrics`, which the server exempts from `--sleep-idle-seconds`. Each `/metrics` scrape does reset the server's throughput gauge window, so your own Prometheus sees a shorter averaging window while mtop runs.

**AMD? Intel? Mac?**
On Linux, AMD works with `amd-smi` or `rocm-smi`. On Windows, AMD and Intel GPUs come from the system performance counters: util and memory, temp and power show `n/a`. Apple Silicon gives you the unified-memory figure on its own. GPU utilization there comes from `powermetrics`, which needs root, so run mtop with `sudo` on a Mac if you want that number too.

**tok/s looks different between ollama and openai-style requests.**
Ollama and llama.cpp report their own generation timings, so that number is real decode speed. For other streamed OpenAI-style requests mtop divides the output tokens by the time since the first one, which comes close. Without streaming there's only the total time, prompt processing included, so those read lower.

**Does it phone home?**
Never. No accounts, no telemetry, it only talks to your own servers. The proxy also turns away cross-origin and non-loopback callers, so a browser tab can't reach through it to your ollama.

[MIT](LICENSE). If it's useful to you, [ko-fi.com/eladser](https://ko-fi.com/eladser).
