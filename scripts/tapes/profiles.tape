Output "docs/assets/profiles.mp4"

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
Type 'export PS1="\[\e[38;2;91;155;255m\]$(printf "\342\235\257")\[\e[0m\] "' Enter
Type "clear" Enter
Sleep 400ms
Show

# Shot 1: inspect workspace profiles and policy recommendation
Type "agy-swap profile list" Enter
Sleep 2.0s

Type "agy-swap profile show work" Enter
Sleep 2.4s

Type "agy-swap recommend --family claude" Enter
Sleep 2.8s

# Clean transition for detailed quota limits table
Hide
Type "clear" Enter
Sleep 250ms
Show

# Shot 2: inspect detailed 5-hour and weekly pool limits
Type "agy-swap limits" Enter
Sleep 3.0s
