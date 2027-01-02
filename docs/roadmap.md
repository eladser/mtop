# mtop roadmap

## 1.0 (shipped)

- Ollama: loaded models, VRAM, ttl, on-disk count
- GPU via nvidia-smi
- Pass-through proxy on :4321 for per-request tok/s, tokens, duration
- Throughput sparkline
- Model unload: select + `u`, overdue markers, `-idle-unload` for the ones ollama forgets
- Single binary, zero config, win/linux/mac

## 1.1 (shipped)

- llama.cpp, LM Studio and vLLM show up next to ollama, detected on their usual ports
- OpenAI-style endpoints (`/v1/*`) counted by the proxy, so llama.cpp and LM Studio clients get tok/s too
- AMD GPUs through rocm-smi; Apple Silicon shows unified-memory use
- Per-model stats view on `c`: requests, avg tok/s, p50/p95, tokens out
- `/metrics` on the proxy port, prometheus format
- Status-line alerts when GPU memory or temperature gets ugly
- `~/.mtop.conf` for remote hosts

## 1.2 (shipped)

- Apple GPU utilization from powermetrics when mtop runs as root, memory-only otherwise
- Per-model VRAM rolled up against the GPU total in the GPU pane
- `mtop compare`: same prompt across a few models, tok/s side by side
- Desktop notifications for the GPU alerts (`-notify`)
- GPU stats in the `/metrics` output, not just request counters
- Requests survive a restart with `-history`

## 1.3 (shipped)

- Watch more than one host: `-ollama` takes a comma-list and stacks each box's models in the panes, labelled by host
- GPU util and memory as sparklines over time, the same treatment the tok/s line gets
- `compare -openai <url>` runs the comparison against an OpenAI-style server (llama.cpp, LM Studio, vLLM), not just ollama
- `-mem-alert` and `-temp-alert` flags instead of the hardcoded 93% and 87°C
- request inspector (`i`, with `-inspect`): the last request's prompt, completion, and load/prompt/decode timing
- session energy on the TOK/S line: watt-hours used and tokens per watt-hour, estimated from GPU power

## 1.4 (shipped)

- `/v1/responses` requests recorded by the proxy
- llama.cpp router mode lists every loaded model
- LM Studio's v1 REST API, v0 as the fallback

## 1.5 (shipped)

- Partial-offload warning: `cpu 38%` on a model that's split between VRAM and system RAM
- Context-overflow warning on requests (`ctx 97%`, `ctx over, rejected`), from server errors, ollama's silent truncation, and prompt tokens against the known context size
- llama-swap, Lemonade and SGLang next to the others, with unload on llama-swap and Lemonade
- AMD through amd-smi (rocm-smi still works); AMD and Intel on Windows through performance counters
- Offload and overflow in `/metrics` and `-notify`
- Bubble Tea v2
- Reasoning models: thinking counted and shown; inspector capture for OpenAI-style and `/v1/responses` traffic

## 1.6 (shipped)

- Requests in flight with live tok/s, time to first token and decode time
- A line that says why the selected model is slow
- `mtop --demo`

## 1.7 (shipped)

- How much context fits on the GPU, for Ollama models

## 1.8 (shipped)

- Grafana dashboard, and `/metrics` counters that hold up under `rate()`
- The context fit line for llama.cpp routers
- Prefix cache hit rate for vLLM and SGLang

## 1.9 (shipped)

- `mtop agent`: small coding jobs for a model, checked by running the code, with saved results
- Tool calls and loops of a live agent, in the models pane, `-notify`, `/metrics` and Grafana

## 1.10 (shipped)

- Anthropic-style requests, so Claude Code on a local model shows up
- How much of each prompt came from the cache, in the requests pane, `/metrics` and Grafana
- A line that says why an agent's prompt was read again
- Ollama's request queue, from 0.41

## Later / maybe

- powermetrics without sudo (a small signed helper, or live with the requirement)
- Per-model VRAM on the non-ollama servers, if they ever expose it
- A pane for embedding/reranker traffic, if that ever feels missing in practice
