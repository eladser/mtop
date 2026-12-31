# Which local model can run a coding agent on your card?

These are results from [`mtop agent`](../README.md#testing-a-model-as-a-coding-agent), which gives a model 14 small coding jobs with file tools, three times each, and runs the code to see if it works. Eight jobs are small fixes. Six are bigger, like a rename across files or an undo feature.

VRAM is what the loaded model takes with a 32k context, so compare it with what's free on your card.

## RTX 5090, 32 GB

Ollama 0.32.13, 32k context, everything on the GPU, December 2026.

| Model | Quant | VRAM | Small fixes | Bigger jobs | Total | Decode | Good for |
|---|---|---|---|---|---|---|---|
| gpt-oss:20b | MXFP4 | 12.0 GB | 24/24 | 17/18 | 41/42 | 216 tok/s | small fixes and bigger jobs |
| qwen3.5:9b | Q4_K_M | 6.2 GB | 24/24 | 13/18 | 37/42 | 138 tok/s | small fixes, hit and miss on bigger jobs |
| qwen3-coder:30b | Q4_K_M | 20.3 GB | 21/24 | 13/18 | 34/42 | 151 tok/s | small fixes, hit and miss on bigger jobs |
| qwen3:8b | Q4_K_M | 9.3 GB | 19/24 | 2/18 | 21/42 | 151 tok/s | hit and miss on small fixes |
| qwen3:8b-q8_0 | Q8_0 | 12.4 GB | 17/24 | 4/18 | 21/42 | | hit and miss on small fixes |
| llama3.1:8b | Q4_K_M | 8.6 GB | 2/24 | 0/18 | 2/42 | | |
| qwen3:0.6b | Q4_K_M | 4.0 GB | 0/24 | 0/18 | 0/42 | | |

Why runs failed:

- qwen3.5:9b ran out of turns or tokens in all five.
- qwen3-coder:30b wrote its tool calls as plain text in six of eight, which is often a chat template problem.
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
