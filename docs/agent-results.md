# Which local model can run a coding agent on your card?

These are results from [`mtop agent`](../README.md#testing-a-model-as-a-coding-agent), which gives a model 14 small coding jobs with file tools, three times each, and runs the code to see if it works. Eight jobs are small fixes. Six are bigger, like a rename across files or an undo feature.

VRAM is how much more GPU memory was in use once the model had loaded with a 32k context. Compare it with what's free on your card.

## What to try first

| Free VRAM | Model | Runs that worked |
|---|---|---|
| 6 GB | qwen3.5:4b | 34 of 42 |
| 8 GB | qwen3.5:9b | 37 of 42 |
| 10 GB | gemma4:12b | 38 of 42 |
| 14 GB | gpt-oss:20b | 41 of 42 |
| 20 GB | qwen3.8:27b | 41 of 42 |

## RTX 5090, 32 GB

32k context, everything on the GPU, December 2026.

| Model | Quant | VRAM | Small fixes | Bigger jobs | Total | Decode | Ollama | Good for |
|---|---|---|---|---|---|---|---|---|
| qwen3.8:27b | Q4_K_M | 19.3 GB | 24/24 | 17/18 | 41/42 | 185 tok/s | 0.40.26 | small fixes and bigger jobs |
| gpt-oss:20b | MXFP4 | 13.3 GB | 24/24 | 17/18 | 41/42 | 216 tok/s | 0.32.13 | small fixes and bigger jobs |
| gemma4:12b | Q4_K_M | 9.6 GB | 22/24 | 16/18 | 38/42 | 239 tok/s | 0.40.26 | small fixes and bigger jobs |
| qwen3.5:9b | Q4_K_M | 7.6 GB | 24/24 | 13/18 | 37/42 | 138 tok/s | 0.32.13 | small fixes, hit and miss on bigger jobs |
| qwen3.5:4b | Q4_K_M | 5.1 GB | 24/24 | 10/18 | 34/42 | 234 tok/s | 0.40.26 | small fixes, hit and miss on bigger jobs |
| qwen3-coder:30b | Q4_K_M | 20.8 GB | 21/24 | 13/18 | 34/42 | 151 tok/s | 0.32.13 | small fixes, hit and miss on bigger jobs |
| devstral-small-2:24b | Q4_K_M | 20.0 GB | 19/24 | 9/18 | 28/42 | 72 tok/s | 0.40.26 | hit and miss on both |
| qwen3:8b | Q4_K_M | 9.8 GB | 19/24 | 2/18 | 21/42 | 151 tok/s | 0.32.13 | hit and miss on small fixes |
| qwen3:8b-q8_0 | Q8_0 | 12.9 GB | 17/24 | 4/18 | 21/42 | | 0.32.13 | hit and miss on small fixes |
| llama3.1:8b | Q4_K_M | 9.1 GB | 2/24 | 0/18 | 2/42 | | 0.32.13 | |
| qwen3:0.6b | Q4_K_M | 4.5 GB | 0/24 | 0/18 | 0/42 | | 0.32.13 | |

VRAM was measured on Ollama 0.40.26 for every model. Speeds from different Ollama versions aren't a fair race.

Why runs failed:

- gemma4:12b changed code that was already right in two of four.
- qwen3.5:9b ran out of turns or tokens in all five.
- qwen3.5:4b got stuck repeating a call in five of eight.
- qwen3-coder:30b wrote its tool calls as plain text in six of eight, which is often a chat template problem.
- devstral-small-2:24b said it was done when it wasn't in 12 of 14.
- qwen3:8b at Q4 tried edits that didn't match the file. At Q8 it mostly said it was done when it wasn't.
- llama3.1:8b also got its edits wrong, 69 of 99 in failed runs.

## How to read the scores

"Good for" means at least 80% of the runs worked, and "hit and miss" at least 50%. The same model moves a few points between tests: qwen3:8b got 21 here and 18 another time. Treat two models a few points apart as equal.

## Add your card

Results from smaller cards, AMD and Apple Silicon are the most useful ones.

```
mtop agent -md qwen3.5:9b
```

That runs the full test and prints a table with your GPU, server and context under it. Paste it into [a new issue](https://github.com/eladser/mtop/issues/new?title=Agent%20results%3A%20) and I'll add it here with your name. If you've already run the test, `mtop agent -last -md qwen3.5:9b` prints the saved one.

Two things keep results comparable: leave the runs at three, and close anything else that uses the GPU, or the tok/s will read low.
