<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/banner-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/banner-light.svg" />
  <img alt="agy/swap v3.3.0: Local account switcher and quota console for Google Antigravity" src="docs/assets/banner-dark.svg" width="100%" />
</picture>

# agy-swap

Switch Google Antigravity accounts from your terminal without signing out in a browser.

Check live 5-hour and weekly quota for Gemini and Claude/GPT, press `Enter` to switch both the `agy` CLI and the Antigravity IDE (macOS and Linux; CLI only on Windows), or run supervised `auto-swap` to hand off long sessions before quota hits zero.

[![Release](https://img.shields.io/github/v/release/aklkbqx/agy-swap?color=2457C5&label=Release&labelColor=0D1017&style=flat-square)](https://github.com/aklkbqx/agy-swap/releases)
[![License: MIT](https://img.shields.io/badge/License-MIT-1C2230?labelColor=0D1017&style=flat-square)](LICENSE)
[![Platforms](https://img.shields.io/badge/Platforms-macOS%20%C2%B7%20Linux%20%C2%B7%20Windows-1C2230?labelColor=0D1017&style=flat-square)](#install)
[![Website](https://img.shields.io/badge/Website-agy--swap.aklkbqx.com-2457C5?labelColor=0D1017&style=flat-square)](https://agy-swap.aklkbqx.com)

[Website](https://agy-swap.aklkbqx.com) · [Guides](https://agy-swap.aklkbqx.com/guides/) · [Reference](docs/reference.md) · [Changelog](CHANGELOG.md) · [ไทย](docs/i18n/README.th.md) · [日本語](docs/i18n/README.ja.md) · [简体中文](docs/i18n/README.zh-CN.md) · [한국어](docs/i18n/README.ko.md)

> [!WARNING]
> **Account ban risk:** Rotating or auto-swapping multiple Google accounts can trigger `VERIFY` checks or account bans under Google's multi-account and Terms of Service rules. Use at your own risk.

![Switching accounts in agy-swap](docs/assets/switch.gif)

## At a glance

| When you need to | What agy-swap does |
| :--- | :--- |
| Switch CLI and IDE together | Updates `agy` CLI, Antigravity IDE, and Jetski in place on macOS and Linux (CLI on Windows) with file locking, rollback protection, and non-blocking IDE hub reloads |
| Check quota before a long task | Shows 5-hour and weekly `Gemini` and `Claude/GPT` capacity with local reset countdowns and `READY`, `LOW`, `GEMINI ONLY`, `CLAUDE/GPT ONLY`, `LIMITED`, and `VERIFY` states |
| Keep a long CLI run going past 0% | `agy-swap run --auto-swap` compacts idle sessions before quota runs out, writes a redacted handoff brief, and continues on the next ready account |
| Work across repos or multiple terminals | Binds project directories to account policies (`profile` / `bind`), stops background token refreshes from overwriting your active session (`--sync-session`), and adopts already-switched accounts across terminals |
| Protect your primary account | Keeps chosen accounts out of auto-rotation (`account protect`), isolates per-account HTTP transports and local IDs, and halts on `VERIFY` or terms-of-service challenges |
| Script or inspect from your shell | Rotates accounts (`next --family claude`), explains recommendations (`recommend`), renders a clickable `statusline` HUD (`Cmd+Click` fleet chips and TUI Studio), runs `doctor` and `click-debug`, exports AES-GCM `backup`, and outputs `--json` |
| Monitor Google Colab GPU slots | Inspects isolated Colab CLI slots, compute-unit balances, and passive `nvidia-smi` GPU load (`agy-swap colab`, `--live`, `watch`, `doctor`, and `statusline render --colab`) strictly read-only without touching VM sessions |

## Install

```bash
# Homebrew (macOS and Linux)
brew install aklkbqx/agy-swap/agy-swap

# Shell (macOS and Linux, verifies SHA-256)
curl -fsSL --proto '=https' --tlsv1.2 https://agy-swap.aklkbqx.com/install.sh | bash
```

```powershell
# Windows PowerShell (verifies SHA-256)
irm https://agy-swap.aklkbqx.com/install.ps1 | iex
```

```bash
# Build from source (Go 1.27.5+)
go install github.com/aklkbqx/agy-swap/v3/cmd/agy-swap@latest
```

Behind a corporate TLS proxy or internal mirror? See [docs/reference.md](docs/reference.md#install-and-restricted-networks) or the [install page](https://agy-swap.aklkbqx.com/install.html).

## Quick start

```bash
agy-swap install-agy          # optional: install the official agy CLI (SHA-512 verified)
agy-swap add                  # sign in with Google and save an account
agy-swap                      # open the TUI, inspect quota, press Enter to switch
agy-swap run --auto-swap      # optional: run agy with supervised quota handoffs
```

## What is new in v3.1

- Unified `agy-statusline` HUD and interactive TUI Studio (`agy-swap statusline ui`) are built directly into `agy-swap`, supporting signed OSC 8 `Cmd+Click` account chip switching (`agy-swap://`), OS click-handler management (`agy-swap click-handler`), and redacted 6-stage `agy-swap click-debug` diagnostics.
- Per-pool model availability now surfaces positive-first model support (`Pro·trial`, `gem·ltd`, and `Not included in plan`), enforces unified model-catalog matching across auto-swap and manual switches, and offers interactive inline TUI cards for same-account model switching (`auto_swap.same_account_model_policy`), model compatibility checks, live cooldown countdowns, bound directory profiles, and compact switch receipts across all 5 languages during `agy-swap run --auto-swap`.
- Supervised diagnostics add a rotating, secret-safe journal (`agy-swap logs`) alongside stricter startup banner replay, token verification, and single-pool cooldown guards, building on v3.0's 112-column Obsidian console, 5-language live switcher (`L`), and turn-boundary context handoffs in `~/.gemini/handoffs/`.

See the full release notes in [CHANGELOG.md](CHANGELOG.md).

## Interactive terminal console

Run `agy-swap` with no arguments to inspect every saved account, filter live, switch sessions, check diagnostics, or adjust settings. Mouse clicks, scroll wheel, tab switches, and dragging the section hairline work alongside full keyboard control.

![Keyboard guide and command palette](docs/assets/dashboard.gif)

| Key | Action |
| :--- | :--- |
| `↑` / `↓` or `1`-`9` | Move selection or jump directly to an account slot |
| `Enter` | Switch active CLI and IDE session (with confirmation dialog) |
| `/` | Filter saved accounts by name, email, alias, or tag |
| `r` | Refresh live quota across accounts |
| `n` | Switch to the next eligible account |
| `w` | Open the Google verification link for a `VERIFY` account |
| `L` | Switch the TUI interface live between EN, TH, JA, KO, and ZH |
| `M` | Toggle subtle TUI motion (`0fps` idle by default) |
| `Ctrl+K` or `:` | Open the searchable command palette |
| `?` | Open the full keyboard shortcut guide |

## Supervised auto-swap

When a long `agy` session approaches its quota limit, `agy-swap run --auto-swap` handles the handoff instead of leaving you stuck mid-task.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/autoswap-flow-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/autoswap-flow-light.svg" />
  <img alt="Supervised auto-swap flow: quota check, idle turn-boundary pre-compact, redacted 0600 handoff brief, switch to next ready account, and fail-closed circuit breaker on VERIFY or ToS halts" src="docs/assets/autoswap-flow-dark.svg" width="100%" />
</picture>

```bash
agy-swap account protect me@gmail.com   # keep your primary account out of automatic rotation
agy-swap auto-swap enable               # auto-delegate interactive agy runs (opt out: AGY_SWAP_NO_AUTO=1)
agy-swap run --auto-swap                # run a supervised session explicitly
agy-swap auto-swap status               # inspect budgets, tier policy, cooldowns, and breaker state
agy-swap auto-swap sessions             # list active supervised terminals and their active accounts
```

Auto-swap respects tier policies (`same-tier-first`, `same-tier-only`, `highest-paid`), preserves your active `/model` across clean-summary relaunches, enforces per-account 429 cooldowns and hourly/daily swap caps, and stops immediately if any account hits a `VERIFY` or terms-of-service halt.

Interactive prompts, live cooldown countdowns, project profiles, and safety notices during `agy-swap run` render inline using the same dark console card styling (`↑`/`↓`, `Enter`, `1`-`9`, `s`, `w`, `f`, `r`, `q`, `y`/`n`, `Ctrl+C`), clearing cleanly into a one-line receipt once settled.

![Inline runtime TUI prompts, live waits, and receipts during supervised auto-swap](docs/assets/runtime.gif)

## CLI, profiles, limits, and diagnostics

### Everyday CLI and scripts

Every core workflow also runs non-interactively, and extended commands accept `--json` for shell scripts and status bars.

```bash
agy-swap list                          # saved accounts, status badges, and quota bars
agy-swap status                        # active account and sync state
agy-swap recommend                     # explain the safest next account choice
agy-swap switch 2                      # update credentials and idle supervised sessions
agy-swap sw 2 --dry-run                # preview affected sessions
agy-swap sw 2 --disk-only              # leave running sessions alone
agy-swap next --family claude          # refresh and rotate to the next eligible account
agy-swap statusline install            # configure prompt quota for Starship, tmux, or zsh
agy-swap statusline ui                 # open interactive TUI Studio and Cmd+Click chip config
agy-swap colab                         # inspect Colab CLI slots, GPU load, and compute units
agy-swap colab --live                  # run read-only live Colab probes (whoami, sessions, usage)
agy-swap sessions                      # inspect active local agy sessions and macOS session budget
```

![CLI commands in a terminal](docs/assets/cli.gif)

### Project profiles and quota windows

Bind individual repositories to preferred accounts or model families, inspect exact 5-hour and weekly reset windows, or apply manual cooldowns.

```bash
agy-swap profile list                  # list workspace account profiles
agy-swap profile show work             # inspect rules and ranking policy for a profile
agy-swap bind work                     # bind the current directory to a profile
agy-swap limits --refresh              # inspect 5-hour and weekly quota windows
agy-swap quota explain                 # Explain the saved quota limits and cooldowns.
agy-swap forecast                      # Show when each model pool resets.
agy-swap config check                  # Check saved settings and defaults without changing them.
agy-swap auto-swap simulate            # Preview a switch using saved quota without switching accounts.
agy-swap limit set 1 6h --group claude # set or clear manual cooldowns (limit clear to remove)
```

![Profiles and quota limits](docs/assets/profiles.gif)

### Diagnostics and recovery

Check vault permissions, keychain readiness, wrapper integrity, circuit-breaker posture, and verification links in one command.

```bash
agy-swap doctor                        # check vault, wrapper, IDE sync, and safety posture
agy-swap click-debug                   # inspect live Cmd+Click statusline switching trace
agy-swap logs                          # view recent secret-redacted supervisor journal events
agy-swap verify dev@company.com        # open the Google verification URL for a VERIFY account
agy-swap backup export                 # create an AES-GCM encrypted vault backup
agy-swap update                        # update agy-swap to the latest verified release
```

![Diagnostics and account verification](docs/assets/doctor.gif)

For IDE reload modes (`hub-restart`, `app-restart`, `manual`, `rpc-fast`), parallel CLI windows with isolated `HOME` (`AGY_SWAP_SKIP_SYNC=1`), `watch`, `history`, `forecast`, `metrics`, shell `completion`, and environment variables, see [docs/reference.md](docs/reference.md) and the [command reference](https://agy-swap.aklkbqx.com/commands/).

## Security and account safety

- `agy-swap` is a local session switcher, not an API router or OAuth proxy. Prompts and model inference never pass through `agy-swap`; every request still runs through the official `agy` CLI or Antigravity IDE.
- Switching updates local session files (`~/.gemini` and your OS keychain mirror) and reads quota from Google's endpoint. Google's own multi-account, billing, and acceptable-use rules still apply, so `agy-swap` cannot promise zero account risk.
- Saved tokens live in `vault.json` (`0600`, not encrypted on Unix; DPAPI-encrypted on Windows). Set `AGY_SWAP_VAULT=keychain` to store them in macOS Keychain, Windows Credential Manager, or Linux Secret Service instead. Private handoff briefs and staged artifacts use `0600` permissions and redact consumer emails and local identifiers.
- `agy-swap` collects no usage telemetry and sends no crash reports. Eligible interactive and networked commands run a cached daily `/version.json` check (sending only tool version, OS, architecture, and install channel); disable it with `AGY_SWAP_NO_UPDATE_CHECK=1` or `DO_NOT_TRACK=1`.

Full security details, network endpoints, and vulnerability reporting live in [SECURITY.md](SECURITY.md) and [agy-swap.aklkbqx.com/security/](https://agy-swap.aklkbqx.com/security/).

## Guides and documentation

- [Quota limits, 5-hour windows, and HTTP 429 recovery](https://agy-swap.aklkbqx.com/guides/antigravity-quota-limits/)
- [Switch both the agy CLI and Antigravity IDE](https://agy-swap.aklkbqx.com/guides/switch-accounts-cli-ide/)
- [Directory bindings and parallel CLI sessions](https://agy-swap.aklkbqx.com/guides/parallel-sessions/)
- [Troubleshooting HTTP 429, Keychain, VERIFY, and corporate proxies](https://agy-swap.aklkbqx.com/guides/troubleshooting/)
- [Shell prompt statusline for Starship, tmux, and zsh](https://agy-swap.aklkbqx.com/guides/statusline-automation/)
- [Statusline HUD, TUI Studio, and Cmd+Click switching](docs/statusline.md)
- [Supervised auto-swap, turn-boundary pre-compact, and context handoffs](https://agy-swap.aklkbqx.com/guides/auto-swap-handoff/)
- [Install and run agy-swap on Windows (PowerShell, DPAPI, and session detection)](https://agy-swap.aklkbqx.com/guides/windows-setup/)
- [Compare agy-swap with manual login and alternatives](https://agy-swap.aklkbqx.com/compare/)
- [Full CLI, TUI, and proxy reference](docs/reference.md)

## Contributing, support, and license

- Contribute via [CONTRIBUTING.md](CONTRIBUTING.md), [docs/development.md](docs/development.md), and [docs/architecture.md](docs/architecture.md).
- Optional support: [GitHub Sponsors](https://github.com/sponsors/aklkbqx) (or run `agy-swap donate --open`).
- MIT License by [Akalak Kruaboon](https://aklkbqx.com/). See [LICENSE](LICENSE).
