Output "docs/assets/switch.mp4"

Require agy-swap

Set Shell "bash"
Set FontFamily "JetBrains Mono"
Set FontSize 18
Set Width 1600
Set Height 960
Set Framerate 25
Set Padding 24
Set LineHeight 1.16
Set CursorBlink false
Set TypingSpeed 95ms
Set Theme { "name": "OperatorDeckCobalt", "black": "#1c2230", "red": "#bd7e7a", "green": "#779c89", "yellow": "#bfa373", "blue": "#5b9bff", "magenta": "#8ab8ff", "cyan": "#5b9bff", "white": "#f3f6fc", "brightBlack": "#7b88a3", "brightRed": "#d49a96", "brightGreen": "#8fb5a1", "brightYellow": "#d4b988", "brightBlue": "#8ab8ff", "brightMagenta": "#b4bfd4", "brightCyan": "#8ab8ff", "brightWhite": "#ffffff", "background": "#080A0F", "foreground": "#F3F6FC", "selectionBackground": "#141F33", "cursor": "#5B9BFF" }

Hide
Type "clear && agy-swap" Enter
Sleep 1.2s
Show

# Inspect Alpha User (active, Pro + Gemini 4 Argon panel)
Sleep 2.2s

# Move down to Gamma User (LOW, Argon used up)
Down
Sleep 2.0s

# Move back up to Alpha User
Up
Sleep 1.8s

# Move up to Beta User (GEMINI ONLY: Gemini left, Claude/GPT used up)
Up
Sleep 1.8s

# Open Switch Confirmation dialog
Enter
Sleep 2.0s

# Confirm Switch
Enter

# View switched toast & updated ACTIVE badge
Sleep 2.8s

# Clean exit
Type "q"
Sleep 400ms
