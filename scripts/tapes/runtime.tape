Output "docs/assets/runtime.mp4"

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

Type "agy-swap run --auto-swap"
Sleep 450ms
Enter

# Start draining card + transition to interactive Same-Account Model Switch card
Sleep 2.8s

# Navigate from [s] swap backup up through the model options
Up
Sleep 1.4s

Up
Sleep 1.4s

Down
Sleep 1.2s

# Confirm continuing on gemini-4-flash on the same account
Enter

# Live Quota Reset Wait card ticking down under the switched receipt
Sleep 3.8s

# Interactive Model Compatibility prompt
Sleep 1.4s

Down
Sleep 1.2s

# Choose [w] Wait for same model -> final switch receipt
Type "w"
Sleep 2.0s
