Output "docs/assets/dashboard.mp4"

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

# Inspect Wide Operator Deck
Sleep 2.0s

# Live account filter with '/'
Type "/"
Sleep 400ms
Type "beta"
Sleep 1.8s
Escape
Sleep 1.0s

# Manual quota refresh sweep with 'r'
Type "r"
Sleep 2.0s

# Open Command Palette with Ctrl+K and filter actions
Ctrl+K
Sleep 1.8s
Type "quota"
Sleep 1.8s
Backspace 5
Sleep 350ms
Type "profile"
Sleep 1.8s
Escape
Sleep 1.0s

# Open Keyboard Guide with '?'
Type "?"
Sleep 2.6s
Escape
Sleep 600ms

# Clean exit
Type "q"
Sleep 400ms
