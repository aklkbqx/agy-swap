# Statusline HUD and Click-to-Switch

The terminal HUD, interactive TUI Studio, and Click-to-Switch engine run directly inside `agy-swap` (`agy-swap statusline` or via the `agy-statusline` symlink). It reads local Antigravity state and non-secret quota metadata without invoking network refreshes during prompt draws.

![HUD showcase](assets/hud-showcase.png)

## Quick setup in `settings.json`

`agy-swap statusline install` edits only the `"statusLine"` object in `~/.gemini/antigravity-cli/settings.json` while preserving every other setting:

```json
{
  "statusLine": {
    "type": "command",
    "command": "/path/to/agy-swap statusline render",
    "enabled": true,
    "stack_with_default": true
  }
}
```

- Set `"stack_with_default": true` (default) to render the built-in Antigravity CLI row above the HUD.
- Set `"stack_with_default": false` (or pass `--replace` to `install`) to replace the default row.
- By default `install` writes a fail-open shell wrapper (exiting `0` if the binary is missing) and maintains compatibility symlinks such as `~/.local/bin/agy-statusline -> agy-swap`. Pass `--raw-command` to write a bare executable path instead.

## Click-to-Switch from live fleet chips

When running `agy` under `agy-swap run` (including interactive PTY sessions), Row 2 displays compact account chips across your saved reserve accounts.

- OSC 8 hyperlinks (`Cmd+Click` in iTerm2, Warp, Ghostty, WezTerm, Kitty, and compatible terminals) target `agy-swap://` via a signed per-session HMAC token and swap immediately when idle or queue cleanly for the next turn boundary when `agy` is busy.
- Only `ready` and `partial` account chips emit click targets by default (`"allow_cooldown_click": false` in `~/.config/agy-statusline/config.json`). Toggle `"allow_cooldown_click": true` if you want cooldown chips clickable too.
- Leaving standard inline mouse selection enabled preserves drag-to-select text and normal terminal scrollback instead of hijacking plain left-clicks.
- Manage the desktop URL handler with `agy-swap click-handler status`, `install`, or `uninstall`.
- Inspect live session readiness, handler binary timestamps, and sanitized click traces (with tokens and HMAC signatures automatically redacted) via:

```bash
agy-swap click-debug --limit 20
agy-swap click-debug --pid 55663 --stage supervisor --json
agy-swap click-debug --clear
```

## Interactive TUI Studio and `config.json`

Run `agy-swap statusline ui` (or `agy-statusline` in an interactive terminal) to launch TUI Studio with live preview across 3 workspace views (`v` cycles Atelier, Workbench, and Cards) and 6 tabs:

1. Themes (`21` palettes plus `auto` detection from `settings.json` `"colorScheme"`):

![Built-in color themes](assets/themes-gallery.png)

2. Layouts (`8` built-in archetypes: `cockpit`, `powerline`, `pills`, `stacked`, `centered`, `dashboard`, `ticker`, `zen`):

![Layout archetypes](assets/layouts-gallery.png)

3. Compose: arrange widgets across Row 1 / Row 2 / Row 3 and Left / Center / Right zones:

![Custom layout composer](assets/studio-compose.png)

4. Style: customize segment chrome (`plain`, `pills`, `powerline`, `powerline-ascii`, `brackets`), alignment, density, divider rules, meter format, gauge glyphs, blink behavior, click-to-switch preferences, and privacy masking.
5. Widgets: enable or disable individual telemetry blocks.
6. Setup: install (`--stack` / `--replace`), uninstall, tune Git SWR cache timing, adjust low-quota highlight thresholds (`10%-50%`), and inspect Doctor checks.

![TUI Studio walkthrough](assets/studio-demo.gif)

Preferences save atomically to `~/.config/agy-statusline/config.json` (or `$AGY_STATUSLINE_CONFIG_DIR/config.json`):

```bash
agy-swap statusline theme tokyo-night
agy-swap statusline layouts --compact --width 90
agy-swap statusline layout cockpit
agy-swap statusline config show
agy-swap statusline doctor
```

## Themes (`21` built-in palettes)

Theme resolution uses this order of precedence:

1. Explicit `--theme <name>` flag on `demo` or `render`
2. `AGY_STATUSLINE_THEME` environment variable
3. Persistent choice in `~/.config/agy-statusline/config.json`
4. `~/.gemini/antigravity-cli/settings.json` `"colorScheme"` auto-match
5. Fallback: `tokyo-night`

Built-in themes:

- Dark (`13`): `tokyo-night`, `catppuccin`, `catppuccin-frappe`, `gruvbox`, `nord`, `dracula`, `rose-pine`, `kanagawa`, `everforest`, `one-dark`, `solarized-dark`, `github-dark`, `cyberpunk`
- Light (`4`): `catppuccin-latte`, `solarized-light`, `github-light`, `rose-pine-dawn`
- Accessibility and native (`4`): `colorblind-dark`, `colorblind-light`, `terminal` (adaptive ANSI-16), `mono`

## Environment variables

| Variable | Values | Default | Effect |
| :--- | :--- | :--- | :--- |
| `AGY_STATUSLINE_THEME` | Any built-in theme or alias | Auto (`config` -> `settings.json` -> `tokyo-night`) | Selects the active color palette |
| `AGY_STATUSLINE_CONFIG_DIR` | Directory path | `$XDG_CONFIG_HOME/agy-statusline` or `~/.config/agy-statusline` | Overrides where persistent HUD `config.json` is stored |
| `AGY_STATUSLINE_SINGLE_LINE` | `1`, `true` | `0` | Forces single-row mode at all terminal widths |
| `AGY_STATUSLINE_NO_BLINK` | `1`, `true` | `0` | Disables SGR `5` blink alerts on low quota or top swap targets |
| `AGY_STATUSLINE_GIT_TTL_MS` | Integer (`>= 250`) | Adaptive (`1000` active / `1500` dirty / `8000` idle) | Overrides Git SWR cache TTL in milliseconds |
| `AGY_STATUSLINE_SYNC_GIT` | `1`, `true` | `0` | Forces synchronous Git status refresh instead of SWR background updates |
| `AGY_CLI_HIDE_ACCOUNT_INFO` | `1`, `true` | `0` | Hides active account alias/tier and Row 2 Fleet chips |
| `AGY_SWAP_DIR` | Directory path | `~/.gemini/agy-swap` | Overrides where non-secret `config.json`, `accounts.json`, and `quota-cache.json` are read |
| `AGY_STATUSLINE_STATE_DIR` | Directory path | `$XDG_CACHE_HOME/agy-statusline` or `~/Library/Caches/agy-statusline` | Overrides where `swap-cache.bin`, hit-map files, and Git caches are stored |
| `AGY_SETTINGS_PATH` | File path | `~/.gemini/antigravity-cli/settings.json` | Overrides which Antigravity CLI `settings.json` is read and updated |
| `NO_COLOR` | Any non-empty value | unset | Disables all ANSI colors and blink formatting |

## Privacy and safety

- When `~/.gemini/agy-swap/config.json` defines `"aliases"`, short alias names take priority over the Google profile name. Full email addresses are never printed in the statusline.
- The statusline never reads `vault.json`, `oauth_creds.json`, or OS keychain secrets. `swap-cache.bin` stores only boolean secret availability, tier tags, quota buckets, cooldowns, and model capability lists.
