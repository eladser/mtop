# vhs docs/demo.tape   (vhs v2: go install charm.land/vhs/v2@latest)
#
# no ollama, gpu or traffic needed, mtop --demo fakes all of it. Run from
# the repo root with a built ./mtop.exe (./mtop elsewhere). The scenario
# loops every 40s and the cues below are tuned to it: live rows and the cpu
# verdict on qwen3:8b from the start, the agent going in circles on
# llama3.1:8b from ~10s to ~13s, the thermal throttle line from ~20s, the
# re-read verdict on the llama.cpp row from ~22s to ~26s and its queue verdict
# from ~32s. The window has to be at
# least 100x30; Height 720 is about 31 rows at FontSize 18.
#
# vhs writes demo-raw.gif, this crops the empty bottom rows and shrinks it:
#   ffmpeg -y -i demo-raw.gif -filter_complex "crop=1106:624:20:16,fps=8,split[a][b];[a]palettegen=max_colors=40:stats_mode=diff[p];[b][p]paletteuse=dither=none:diff_mode=rectangle" docs/img/demo.gif

Output demo-raw.gif

Set Shell "powershell"
Set FontFamily "Cascadia Mono"
Set FontSize 18
Set Width 1165
Set Height 720
Set Padding 12
Set Framerate 10
Set TypingSpeed 0
Env COLORTERM "truecolor"
Set Theme { "name": "Campbell", "black": "#0C0C0C", "red": "#C50F1F", "green": "#13A10E", "yellow": "#C19C00", "blue": "#0037DA", "magenta": "#881798", "cyan": "#3A96DD", "white": "#CCCCCC", "brightBlack": "#767676", "brightRed": "#E74856", "brightGreen": "#16C60C", "brightYellow": "#F9F1A5", "brightBlue": "#3B78FF", "brightMagenta": "#B4009E", "brightCyan": "#61D6D6", "brightWhite": "#F2F2F2", "background": "#0C0C0C", "foreground": "#CCCCCC", "selection": "#FFFFFF", "cursor": "#FFFFFF" }

# vhs sets NO_COLOR, which turns mtop monochrome
Hide
Type "Remove-Item env:NO_COLOR; cls; ./mtop.exe --demo"
Enter
Sleep 1.5s
Show

# live rows streaming, qwen3:8b with 38% on the CPU
Sleep 1s
Type "j"
Type "j"
Sleep 6s

# the agent on llama3.1:8b gets stuck on edit_file, then moves on
Type "k"
Sleep 6.5s
Type "j"
Sleep 6.5s

# thermal throttle line is up by now (3-poll debounce); the llama.cpp row
# gets the re-read verdict right away and the queue verdict at ~32s
Type "j"
Sleep 14.5s
Type "q"
Sleep 500ms
