# agy-swap reference

Detailed build instructions, corporate network options, IDE switching internals, TUI shortcuts, CLI examples, and network endpoints for [agy-swap](../README.md). For credential handling and vulnerability reporting, see [SECURITY.md](../SECURITY.md).

## Install and restricted networks

### Build from source

Requirements: Go 1.27.5 or later (with the default `GOTOOLCHAIN=auto`, an older `go` command downloads it first). macOS source builds require Xcode Command Line Tools and `CGO_ENABLED=1` for Keychain writes.

```bash
# Install directly from module source
go install github.com/aklkbqx/agy-swap/v3/cmd/agy-swap@latest

# Or clone and build a local binary
git clone https://github.com/aklkbqx/agy-swap.git
cd agy-swap
go build -trimpath -ldflags "-s -w -X main.version=3.3.1 -X main.buildID=local" -o agy-swap ./cmd/agy-swap
./agy-swap version
```

### On a restricted network

Corporate networks that inspect TLS (Zscaler, Fortinet, Netskope), block GitHub downloads, or redirect DNS can use these environment variables with `install.sh` and `agy-swap update` (the PowerShell installer supports `AGY_SWAP_CA_BUNDLE`, `AGY_SWAP_RELEASE_MIRROR` and `AGY_SWAP_INSECURE`):

| Variable | What it does |
| :--- | :--- |
| `AGY_SWAP_CA_BUNDLE` | Trust a custom root certificate PEM file (`install.sh` and the updater also read `CURL_CA_BUNDLE`; `install.ps1` needs `curl.exe`, included with Windows 10 and later). Safest option for TLS inspection (updater and `install-agy` always verify TLS) |
| `AGY_SWAP_RELEASE_MIRROR` | Download release binaries and `checksums.txt` from an internal HTTPS mirror URL |
| `AGY_SWAP_DOH_URL` | Override the HTTPS DNS-over-HTTPS resolver used after a TLS error (defaults to Cloudflare `1.1.1.1`, then Google `8.8.8.8`, ignoring private IP answers) |
| `AGY_SWAP_GO_FALLBACK=1` | Build the release with `go install` after any download error (needs Go on your PATH; does not run on Windows) |
| `AGY_SWAP_NO_GO_FALLBACK=1` | Disable the automatic `go install` fallback on TLS certificate errors |
| `AGY_SWAP_INSECURE=1` | Skip TLS certificate checks in `install.sh` / `install.ps1` only as a last resort. The checksum comes over the same unchecked connection, so it catches a damaged download but not a tampered one (ignored by `agy-swap update` and `install-agy`) |

Trust your company's root certificate:

```bash
curl -fsSL --cacert /path/to/company-ca.pem https://agy-swap.aklkbqx.com/install.sh \
  | AGY_SWAP_CA_BUNDLE=/path/to/company-ca.pem bash
```

Or install from an internal release mirror:

```bash
AGY_SWAP_RELEASE_MIRROR=https://mirror.example.com/agy-swap bash install.sh
```

The installers expect release files at the mirror's top level. `agy-swap update` tries GitHub first, then `vX.Y.Z/` on the mirror, then the mirror's top level. When a TLS certificate error blocks the download and Go is on your PATH, `agy-swap update` falls back to `go install` (this does not run on Windows; Go verifies the source module checksum, though the compiled binary is not compared against the release checksum).

## Switch the CLI and the IDE together

One switch moves the `agy` CLI, the Antigravity IDE (on macOS and Linux), and Jetski to the same Google account without signing out of the IDE or opening a browser. Windows switches the CLI session only.

| Component | How agy-swap updates it |
| :--- | :--- |
| Session files | Writes the active OAuth session under `~/.gemini` (`0600`) where the CLI, the IDE, and Jetski read it |
| System keychain | Mirrors the active session into the system keychain (`/usr/bin/security` on macOS, `secret-tool` on Linux when installed) |
| IDE account label | Updates the signed-in email shown in the IDE's `state.vscdb` when `sqlite3` is installed |
| CLI and IDE wrapper | Wraps `~/.local/bin/agy` and `~/.gemini/bin/agy` (plus `AGY_SWAP_AGY_BIN` or `install-agy --dir`) so `agy-swap --sync-session` runs before and after `agy`. The original binary is kept at `~/.local/libexec/agy` or `.agy.real` beside it (symlinks keep their target) |
| IDE version metadata | Updates size and modification time in `agy.version.json` so the IDE accepts the wrapper while keeping the version and checksum intact |
| Background service | Writes `~/.gemini/antigravity-cli/cache/agy-swap-hub-reload` and stops the background `agy` service with `pkill` so the wrapper restarts it under the new account (active IDE agent work stops on switch) |

- When the CLI or the IDE refreshes a token, agy-swap saves the updated token back to the matching account on the next run.
- If the IDE or `agy` is signed in to an unsaved account, agy-swap leaves it alone and `agy-swap add` offers to save it. After `agy-swap logout`, agy-swap does not sign you back in until you pick an account.
- To remove the wrapper, uninstall agy-swap first, then move `.agy.real` (or `~/.local/libexec/agy`) back over `agy` or reinstall `agy`.

## Terminal UI reference

### Account status and quota pools

Each account row shows a status badge and two quota bars: `Gem` (Gemini) and `C/G` (Claude and GPT), each displaying the tighter of its weekly and 5-hour windows. Any additional custom pool returned by Google appears automatically in the detail pane.

| Status badge | Meaning |
| :--- | :--- |
| `READY` | Both Gemini and Claude/GPT pools have more than 30% remaining (green) |
| `LOW` | At least one pool is at 30% or less (yellow; 10% or less turns red) |
| `GEMINI ONLY` / `CLAUDE/GPT ONLY` | The other model pool is exhausted (`0%`) |
| `LIMITED` | Both main model pools are exhausted |
| `NO TOKEN` | Account has no saved credential token |
| `VERIFY` | Google requires account verification before use (press `w` to open the verification URL) |

### Responsive layout and live refresh

- Wide (`120+` cols): account list on the left, side-by-side pool panels with large digits on the right (up to 160 cols).
- Medium (`92-119` cols): account list on the left, stacked pool panels on the right.
- Stacked (`64-91` cols) and compact (`28-63` cols): single-column layout with selected account gauges below the list.
- Live quota refresh: defaults to `quota.poll_mode = "smart"` (refreshes the active account from a matching local IDE hub on activity, verifies standby accounts once after reset boundaries pass or when stale past `quota.candidate_stale_seconds`, and supports `safe`, `balanced`, or `live` modes). Code Assist project IDs are cached for 24 hours, batch refreshes run with `quota.max_concurrency = 4` (clamped `1..8`), and volatile quota snapshots live in a separate `quota-cache.json` cache file.

### Environment variables

| Variable | Effect |
| :--- | :--- |
| `AGY_SWAP_VAULT` | Store saved tokens in `keychain` (macOS Keychain, Windows Credential Manager, Linux Secret Service) or `file` (`vault.json`) |
| `AGY_SWAP_NO_UPDATE_CHECK=1` | Disable the cached daily `/version.json` check (also honors `DO_NOT_TRACK=1`) |
| `AGY_SWAP_REDUCED_MOTION=1` | Disable UI transitions and animations |
| `AGY_SWAP_ASCII=1` / `0` | Force ASCII borders on or off |
| `AGY_SWAP_MOUSE=0` | Disable mouse clicks, wheel scrolling, and drag resizing |
| `AGY_SWAP_QUOTA_DEBUG=1` | Print quota endpoint diagnostics with `agy-swap list --refresh` |
| `AGY_SWAP_USER_AGENT` | Override the HTTP User-Agent sent to Google quota endpoints |
| `AGY_SWAP_DISABLE_BOOT_GATE=1` | Disable the adaptive staggered boot gate across concurrent supervised terminals for a single run |

### Keyboard and mouse shortcuts

| Key / Input | Action |
| :--- | :--- |
| `↑` / `↓` or `j` / `k` | Move selection up or down |
| `1` - `9` | Jump to account slot 1-9 |
| `Enter` | Open the switch confirmation dialog for the highlighted account |
| `n` | Refresh quotas and switch to the next eligible account |
| `r` / `R` | Smart sync quotas (`r` reuses recent `<15s` cache; `R` force-refreshes every account) |
| `/` | Filter accounts by name or email |
| `Ctrl+K` or `:` | Open the command palette |
| `p` / `h` / `s` / `o` / `b` | Open Profiles, History, Settings, Doctor, or Backup (`Esc` or `b` returns to Dashboard) |
| `a` / `d` / `e` | Add an account (`a`), delete the selected account (`d`), or edit / export encrypted backup (`e`) |
| `w` | Open Google's verification page for an account marked `VERIFY` |
| `m` / `u` | Migrate legacy tokens to the vault (`m`) or update `agy-swap` (`u`) |
| `[` / `]` and `=` | Resize the split pane width/height, or press `=` to reset |
| `?` | Show or hide the shortcut guide (includes the GitHub Sponsors link) |
| `q` / `Esc` | Close an active dialog/sub-view, or press `q` on the Dashboard to quit |
| Mouse click and drag | Click an account to select (click again to switch), click footer keycaps or dialog buttons, drag the pane divider to resize (double-click to reset), or scroll with the wheel |

## CLI reference

| Command | What it does |
| :--- | :--- |
| `add` | Sign in with Google and save the account |
| `list` | List saved accounts with status and quota health |
| `switch <account>` | Switch the local session by email, alias, or slot number |
| `next` | Refresh quotas, then switch to the next eligible account |
| `status` | Show the active account |
| `limits` | Show quota and local reserve limits for every account (`--refresh` updates first) |
| `limit <set\|clear>` | Set or clear a manual cooldown or reserve limit for one account |
| `verify <account>` | Open Google's verification page for an account marked `VERIFY` |
| `profile` / `bind` | Define account profiles and bind project directories to them |
| `recommend` | Explain which account is safest to use now |
| `run now` | Launch the configured CLI with the recommended or bound account |
| `auto-swap` | Manage supervised CLI auto-swapping, inspect active sessions, and reset the circuit breaker |
| `install-agy` | Download and install the Google Antigravity CLI (`agy`), verifying its SHA-512 checksum |
| `colab` | Inspect Google Colab CLI slots, rented GPUs, compute units, and GPU load (`--live`, `watch`, `doctor`) |
| `doctor` | Check local storage, credentials, vault, and platform readiness |
| `statusline` | Render the statusline HUD, open TUI Studio (`statusline ui`), or configure prompt integration (also invoked via the `agy-statusline` symlink) |
| `click-handler` | Install, inspect, or remove the OS URL handler (`agy-swap://`) for `Cmd+Click` fleet chip switching |
| `click-debug` | Inspect live click-to-switch readiness and redacted click traces (`--limit`, `--pid`, `--stage`, `--clear`, `--json`) |
| `backup` | Export or import accounts (with optional AES-GCM secret encryption) |
| `update` | Update `agy-swap` to the latest release |
| `donate` | Print the GitHub Sponsors link, or open it in your browser with `--open` |

### Accounts and switching

```bash
# Add an account through browser sign-in, or pass a token on stdin
agy-swap add
printf '%s' "$TOKEN" | agy-swap add --token -

# List saved accounts with status and quota pools
agy-swap list
agy-swap list --verbose

# Switch by email, alias, or 1-based slot number
agy-swap switch dev@company.com
agy-swap switch 2
agy-swap sw 2 --dry-run
agy-swap sw 2 --pid 1234

# Refresh and switch to the next eligible account (optionally for one model family)
agy-swap next
agy-swap next --family claude

# Show the active account or sign out
agy-swap status
agy-swap logout
```

`list` keeps accounts in saved order so numeric slots match `switch`. Reset times show both the countdown and local timestamp (`resets in 2d 19h 6m (Fri 16 Oct 14:06 +0700)`), or `refresh due` once the timestamp has passed.

### Switching supervised sessions

Run `agy-swap sw 2 --dry-run` to preview the account change and the action for each supervised session. Local `make install` also provides `agys 2`. Use `agy-swap switch --help` for all options.

| Scope | What changes |
| --- | --- |
| `--all-idle` (text default) | Updates saved credentials and notifies idle sessions. Skips busy sessions, sessions with active subagents and sessions whose activity is unknown. |
| `--disk-only` (JSON default) | Updates saved credentials and applies the configured IDE reload policy. |
| `--pid PID` | Notifies only the selected supervisor. When it applies the switch, it updates the shared credentials. |
| `--all` | Updates saved credentials and notifies all eligible sessions. Busy sessions queue the change. Use `--force` only if you intend to interrupt active work. |

Each tab reports `requested` until the supervisor confirms a result. A request can still complete after the command returns. `queued` means the supervisor is waiting for idle time, `applied` means credentials were updated, and `failed` means the switch could not be applied. Older supervisors may never report a result or honor reload overrides.

Choose one scope. Use `--no-reload` to skip the IDE reload or `--refresh` to fetch current quota after switching. The default summary uses cached quota. In `sessions` and `click-debug`, `turn_state` describes activity and `autoswap_state` shows whether automatic switching is blocked.

### Quota and manual cooldowns

```bash
# Show cached quota for every account, or refresh from Google first
agy-swap limits
agy-swap limits --refresh --verbose

# Set or clear a manual cooldown for a specific model family
agy-swap limit set 1 6h --group claude
agy-swap limit clear dev@company.com --group claude
```

### Profiles, aliases, and project bindings

```bash
# Assign short aliases
agy-swap alias set work dev@company.com
agy-swap alias set personal user@example.com

# Create a profile with a primary account, reserve fallback, and policy
agy-swap profile set work-profile work --family gemini --policy sticky --reserve personal --threshold 15

# Bind a repository path to a profile and run
agy-swap bind set /path/to/my-repo work-profile --mode recommend
agy-swap recommend --profile work-profile --refresh
agy-swap run now
```

### Run two agy CLI sessions on different accounts at once

Antigravity stores one shared session per OS user under `~/.gemini` and the login keychain. To run a second `agy` CLI terminal concurrently on another Google account on macOS or Linux without touching your active `agy-swap` session or keychain, give that terminal an isolated `HOME` directory and enable `agy`'s file-backed token store inside it:

```bash
AGY_BIN="$HOME/.local/libexec/agy"
[ -x "$AGY_BIN" ] || AGY_BIN="$(command -v agy)"

PROFILE_HOME="$HOME/.agy-homes/account-b"
mkdir -p "$PROFILE_HOME/.gemini/antigravity-cli/cache"
touch -t 203601010000 "$PROFILE_HOME/.gemini/antigravity-cli/cache/antigravity-keyring-unavailable"

HOME="$PROFILE_HOME" AGY_SWAP_SKIP_SYNC=1 WSL_INTEROP=1 "$AGY_BIN"
```

On the first run, `agy` signs in for `$PROFILE_HOME` and keeps that session in `$PROFILE_HOME/.gemini`, while your normal terminals and the Antigravity IDE continue switching through `agy-swap`.

### Inspect saved quotas and settings

`agy-swap quota explain` shows how the saved limits and cooldowns affect the active account. Use `--account` to inspect another account. Run `agy-swap limits --refresh` first if you need fresh data.

`agy-swap forecast` lists reset times by model pool. Use `agy-swap forecast --refresh` to request a fresh reading.

`agy-swap auto-swap simulate` uses saved quota to explain whether a switch would happen. You can narrow the preview with `--profile`, `--family` or `--model`. It leaves the active account unchanged. A real switch checks availability again.

`agy-swap config check` reports saved settings and defaults without rewriting the configuration.

### Supervised CLI auto-swapping

When `auto_swap.enabled` is turned on, interactive `agy` launches run under `agy-swap run --auto-swap` automatically (passing through `--version`, `--help`, `--hub`, `conversations`, and subcommands, with `AGY_SWAP_NO_AUTO=1` to opt out for a single run).

```bash
# Enable or disable automatic supervised swapping
agy-swap auto-swap enable
agy-swap auto-swap disable

# Show budgets, circuit state, active supervised sessions, and the latest handoff brief
agy-swap auto-swap status

# List running agy CLI sessions across terminals with account email, auto-swap status, and stale indicators
agy-swap auto-swap sessions
agy-swap auto-swap sessions --json

# Clear a tripped safety circuit breaker after reviewing accounts
agy-swap auto-swap reset

# Adjust handoff, pacing, boot gate, swarm drain, and safety settings
agy-swap config set auto_swap.mode turn-boundary
agy-swap config set auto_swap.handoff_mode clean-summary
agy-swap config set auto_swap.pre_compact_pct 12
agy-swap config set auto_swap.pre_compact_min_context_tokens 50000
agy-swap config set auto_swap.idle_before_inject_ms 2000
agy-swap config set auto_swap.readiness_deadline_ms 10000
agy-swap config set auto_swap.account_cooldown_after_429_seconds 900
agy-swap config set auto_swap.pace_jitter_min_ms 3000
agy-swap config set auto_swap.handoff_max_bytes 49152
agy-swap config set auto_swap.max_wait_seconds 21600
agy-swap config set auto_swap.boot_gate_enabled true
agy-swap config set auto_swap.boot_gate_min_gap_ms 2000
agy-swap config set auto_swap.boot_gate_hold_cap_ms 8000
agy-swap config set auto_swap.swarm_drain_deadline_seconds 120
agy-swap config set auto_swap.model_policy ask
agy-swap config set auto_swap.same_account_model_policy ask
agy-swap config set auto_swap.model_prompt_timeout_seconds 60
```

Key pacing, boot-gate, drain, and endurance defaults:

| Setting | Default | Valid range / notes |
| :--- | :--- | :--- |
| `auto_swap.boot_gate_enabled` | `true` | Enables adaptive staggered launch pacing across concurrent supervised terminals (bypass for one run with `AGY_SWAP_DISABLE_BOOT_GATE=1`) |
| `auto_swap.boot_gate_min_gap_ms` | `2000` | `0..15000` ms minimum spacing between staggered terminal launches |
| `auto_swap.boot_gate_hold_cap_ms` | `8000` | `2000..30000` ms cap on how long one booting terminal holds the boot gate |
| `auto_swap.swarm_drain_deadline_seconds` | `120` | `15..600` s Stage-2 wait for active swarm workers to settle before proactive compaction and switching |
| `auto_swap.max_wait_seconds` | `21600` | `300..28800` s (5 minutes to 8 hours; default 6 hours) ceiling when waiting for quota or budget reset |
| `auto_swap.pace_jitter_min_ms` | `3000` | `3000..30000` ms minimum pacing jitter floor between switches (`pace_jitter_max_ms` caps up to `60000` ms) |

Supervised recoveries and switches follow a tiered handoff strategy:

- Same-account recoveries after transient upstream errors, refreshed sign-ins, or overnight post-reset waits automatically reopen the existing conversation (`--resume`) and continue active work, reviving active swarm or subagent sessions automatically without spending cross-account swap budget.
- Under `auto_swap.mode=turn-boundary` (default), when an interactive macOS or Linux session is idle at a turn boundary with remaining quota at or below `auto_swap.pre_compact_pct`, conversation context at or above `auto_swap.pre_compact_min_context_tokens` (default `50000`), and a healthy backup account ready, `agy-swap` injects `/compact` once per account and waits for the fresh compaction checkpoint before switching (`clean+checkpoint`). If remaining quota drops to or below `auto_swap.switch_out_pct` (default `5`) on a shorter non-swarm conversation (or reaches `0%`), `agy-swap` switches directly at the turn boundary without injecting `/compact` so the session rotates before hitting a 429 error. When active swarm workers are running, `agy-swap` runs a three-stage proactive drain: prompt the coordinator to wrap up workers, wait up to `auto_swap.swarm_drain_deadline_seconds` (default `120`) for workers to settle, and then compact and switch. Setting `auto_swap.mode=reactive-only` skips proactive compaction and reserve-floor switching. On timeout, `agy` version mismatch, typing activity, or Windows (which shows a clean-summary banner), `agy-swap` falls back to reactive handoffs without retrying compaction.
- Cross-account switches default to a two-tier clean handoff (`auto_swap.handoff_mode=clean-summary`). During subagent or swarm runs, `agy-swap` pins handoff capture to the coordinator conversation so briefs keep your goal, recent turns, and active plan instead of following a child worker log. Tier 1 writes a redacted 48 KB brief (`auto_swap.handoff_max_bytes`, default `49152`) carrying the canonical goal anchor, sticky modes (`/goal`, `/boost`, `/swarm`, `/plan`, `--mode plan`, `/teamwork`), detected user language, recent conversation turns, active plans and step checklists, compaction checkpoint digests, fresh git and task-tracker status, scoped edited-file diffs, deduplicated user decisions, recent command errors, swarm board progress, unfinished subagent tails, interrupted task logs, and undelivered messages, alongside `0600` staged artifacts under `~/.gemini/handoffs/media/`. When isolated worker worktrees hold uncommitted or unmerged changes, `agy-swap` inspects them read-only without editing your repository, writes redacted `0600` unified `.patch` files under the handoff staging directory, and prints `git apply --check` or `git cherry-pick` commands in Tier 1. Tier 2 writes an accompanying `0600` on-demand context file (up to 192 KB) in `~/.gemini/handoffs/` with line-range pointers in the brief. All cross-account handoff files and multi-swap chain ledgers strip saved emails, worker and trajectory identifiers, nested reasoning blocks, and detected credentials before writing.
- Opting in to cross-account `--resume` by setting both `auto_swap.handoff_mode=resume` and `auto_swap.allow_cross_account_resume=true` is gated strictly fail-closed: both the source and target accounts must be confirmed paid plans (Pro or Ultra) with no active swarm or subagent state. Any free-tier, unconfirmed, or swarm-active cross-account switch automatically uses the two-tier clean handoff with staged patches (`agy-swap doctor` warns if `auto_swap.exclude_free_tier=false`). If a resumed cross-account session fails before completing its first turn, `agy-swap` falls back once to the pre-built clean handoff brief without spending swap budget or tripping the circuit breaker.
- Concurrent supervised terminals share an adaptive staggered boot gate (`auto_swap.boot_gate_enabled`, default `true`) that adds zero delay for a single uncontended terminal, staggers concurrent relaunches and cross-account peer adoptions (`auto_swap.boot_gate_min_gap_ms` default `2000`, `auto_swap.boot_gate_hold_cap_ms` default `8000`), slows down under macOS memory pressure, and coordinates Antigravity IDE hub reloads. Set `AGY_SWAP_DISABLE_BOOT_GATE=1` to bypass the boot gate for a single run. Around every launch and swap, `agy-swap` guards MCP OAuth token storage with blind integrity checks (never rolling back valid live token refreshes, restoring only if the file is truncated or corrupt, and excluding MCP tokens from `agy-swap backup export`), ignores MCP-scoped auth errors so they never trigger Google account swaps, reaps lingering descendant processes before draining, and caps retained supervised log and handoff files on disk.
- Account safety stays fail-closed across long unattended runs: terms-of-service halts, account-verification challenges (`VERIFY`), and suspended-account signals immediately persist an open host-wide circuit breaker on disk until you review accounts and run `agy-swap auto-swap reset`, while preserving `suspended` account eligibility across token-invalidation errors. Per-account local identity files synchronize atomically inside the session lock, pacing jitter enforces a 3-second floor (`auto_swap.pace_jitter_min_ms`, minimum `3000`), and consecutive zero-progress or ping-pong swap loops trip the circuit breaker automatically.

When quota runs out or auth expires, `agy-swap` applies per-account 429 cooldown (`auto_swap.account_cooldown_after_429_seconds`), verifies applied credentials and repairs stale tokens before relaunching, preserves the active `/model` across clean-summary relaunches, and checks model availability on candidate accounts before switching. When a quota error targets a different model family than the active model, `agy-swap` aligns the relaunched model to the target family so the new account starts cleanly. If a swap is temporarily blocked by dwell, budget, or cooldown limits, `agy-swap` prints a rate-limited live status notice and re-checks automatically as soon as an eligible account or quota reset becomes available. When all workers in a swarm pause on quota limits, `agy-swap` recovers and rotates instead of waiting indefinitely. Under the default `auto_swap.model_policy=ask`, interactive sessions ask whether to wait for the same model, approve a fallback account, refresh catalogs, or stop while keeping the handoff brief; `same-model-only` waits or stops without falling back, and `allow-fallback` selects a ready fallback candidate automatically. When the active account runs low on one model pool while another pool on the same account still has quota (for example Gemini at `0%` with Claude/GPT available, or the reverse), `agy-swap` asks before compacting or swapping accounts under the default `auto_swap.same_account_model_policy=ask`: pick a listed model to continue the same conversation on the same account without spending swap budget or dwell time, swap to a backup account on the current model (also the choice after `auto_swap.model_prompt_timeout_seconds` or in non-interactive runs; if no backup account is ready, the timeout keeps the session on the first listed model instead), refresh, or stop. `auto` switches to the first listed model without asking, and `off` swaps accounts directly. Passing `--family` keeps recovery inside that family. While `agy` is running, `agy-swap` never prints into its screen; the reason auto-swap is paused shows in the `agy-swap statusline` segment and is printed after `agy` exits. When every saved account is exhausted or the daily swap budget is reached, `agy-swap` sleeps without polling upstream APIs for up to `auto_swap.max_wait_seconds` (default `21600`, 6 hours, range `300..28800`), including waiting for the active account's own pool reset and resuming the same conversation once quota returns. If another terminal already rotated to a different account, `agy-swap run` prints a one-line warning with the background PIDs and adopts the active saved account or restores the last healthy session without waiting out the dwell timer.

Interactive runtime cards (`same-account` model switch, model compatibility check, bound project profile startup prompt, circuit-breaker halts, live cooldown wait countdowns, and compact switch receipts) share the main console layout and obey `ui.language`, `NO_COLOR`, `AGY_SWAP_ASCII=1`, and `AGY_SWAP_REDUCED_MOTION=1`:

| Control | Context | Action |
| :--- | :--- | :--- |
| `↑` / `↓` and `Enter` | Model switch, compatibility, profile prompts | Moves selection highlight and confirms the active option |
| `1`–`9` or `s` / `f` | Same-account model switch & compatibility fallback | Selects a numbered option or switches directly to the ready backup account |
| `w` / `r` / `q` (`Esc`) | Interactive runtime cards | Waits for matching model (`w`), refreshes catalogs (`r`), or stops and preserves the handoff brief (`q`) |
| `y` / `n` | Bound directory profile startup prompt | Applies the bound profile account or keeps the active session |
| `Ctrl+C` | Wait cards & interactive prompts | Exits cleanly and restores raw terminal mode while preserving any generated handoff brief |

Non-interactive streams and reduced-motion setups print a clean static summary card without redraw sequences and apply card defaults automatically after `auto_swap.model_prompt_timeout_seconds`.

### Memory watchdog

On macOS, `agy-swap watchdog` parks the largest idle agy sessions when memory pressure stays high. `install-agent` runs it in the background after you sign in.

```bash
# Check once without changing anything
agy-swap watchdog --once --dry-run

# Run it in the background
agy-swap watchdog install-agent
```

iOS Simulators are left running by default. Add `--shutdown-simulators` to let the watchdog shut down every booted simulator first, including any you are using. If you installed the background agent before v3.3.1, run `install-agent` again to add the option.

### Diagnostics, statusline, backups, and support

```bash
# Check storage, credentials, and platform readiness
agy-swap doctor

# Enable statusline configuration, open TUI Studio, inspect Cmd+Click readiness, or export Prometheus metrics
agy-swap statusline install
agy-swap statusline ui
agy-swap click-handler status
agy-swap click-debug --limit 20
agy-swap metrics prometheus

# Export accounts (metadata only, or encrypted with a passphrase on stdin)
agy-swap backup export --output agy-swap-backup.json
printf '%s' "$BACKUP_PASSPHRASE" | agy-swap backup export --include-secrets --passphrase-stdin --output agy-secrets.json
agy-swap backup import agy-swap-backup.json --merge

# Print or open the GitHub Sponsors page
agy-swap donate
agy-swap donate --open
```

### Google Colab slot and GPU monitor

Inspect local Google Colab CLI credentials (`~/.config/colab-cli/` and `~/.config/colab-cli-accounts/<slot>/`), rented GPUs, compute-unit balances, and passive `nvidia-smi` GPU load without modifying VM sessions or reading secret credential files:

```bash
# Passive local inventory (slots, joined agy-swap accounts, rented GPUs, load telemetry)
agy-swap colab
agy-swap colab status --slot slot2 --json
agy-swap colab status --account user@example.com
agy-swap colab --dir ~/.config/colab-cli-accounts
agy-swap colab --verbose   # or -v for endpoint, project/lease, and last activity details
agy-swap colab --width 145 # override render width (60..240; auto-detects terminal width, or COLUMNS/104 fallback)
agy-swap colab --no-color  # plain monochrome output (also honors NO_COLOR; AGY_SWAP_ANSI_16=1 forces 16-color ANSI)

# Run read-only live probes (whoami, sessions, usage) with ephemeral config isolation
agy-swap colab --live

# Watch slot and GPU state transitions (add --once for a single tick or --events-only for diffs)
agy-swap colab watch --interval 2s
agy-swap colab watch --once --json

# Audit Colab directories, file permissions, auth readiness, and fallback proxy syntax
agy-swap colab doctor

# Append a passive GPU badge to the statusline output
agy-swap statusline render --colab
```

Optional overrides can be persisted via `agy-swap config set` (all zero-valued by default) or set with environment variables (`AGY_SWAP_COLAB_DIR`, `AGY_SWAP_COLAB_ACCOUNTS_DIR`, `AGY_SWAP_COLAB_HISTORY_DIR`, `AGY_SWAP_COLAB_LEDGER_PATH`, `AGY_SWAP_COLAB_CACHE_PATH`, `AGY_SWAP_COLAB_FALLBACK_PROXY`):

| Setting | Default | Valid range / notes |
| :--- | :--- | :--- |
| `colab.accounts_dir` | `~/.config/colab-cli-accounts` | Directory containing per-slot Colab CLI profiles |
| `colab.ledger_path` | `~/.local/state/colab_gpu_ledger.json` | Optional GPU ledger JSON for project/owner enrichment |
| `colab.fallback_proxy` | `""` | Optional `http`, `https`, `socks5`, or `socks5h` proxy URL retried on `--live` failures (set `""` to clear) |
| `colab.live_timeout_seconds` | `12` | `2..120` s per-command timeout for `--live` probes |
| `colab.stale_after_seconds` | `900` | `30..86400` s age threshold before passive GPU load is marked stale |

Display and safety notes:

- The terminal view uses a dark OLED TrueColor palette with automatic terminal-width adaptation (`60..240` columns; dynamic resize during `colab watch`), 16-color fallback (`AGY_SWAP_ANSI_16=1` or `TERM=dumb`), and plain output under `--no-color` / `NO_COLOR`.
- Optional ledger enrichment deduplicates canonical `sessions` entries against legacy `instances` entries so already-stopped runtimes do not trigger false drift alerts.
- `--live` probes are restricted to an explicit read-only allowlist (`whoami`, `sessions`, `usage`), isolate `colab sessions` with an ephemeral temporary `--config` file, and never read `adc.json`, `.oauth_pending.json`, or `vault.json`.

## How account selection works

### Eligibility rules

`recommend` ranks eligible accounts first. An account is eligible when its quota snapshot is no older than 10 minutes (`quota.candidate_stale_seconds`, default `600`), its remaining quota is above `0%` and at or above the policy reserve threshold, and no manual or log cooldown is active. Without `--family`, the tighter of the Gemini and Claude/GPT pools governs readiness; in the terminal UI, unrestricted accounts with quota in only one pool show `gem only` or `3p only`, plan-restricted accounts show `gem·ltd` alongside their available model summary (and `n/a` / `Not included in plan` when Claude/GPT is excluded), `Google AI Pro · Trial` accounts stay grouped separately under `PRO · TRIAL` without outranking paid Ultra/Pro reserves, and accounts with both pools exhausted show `limited`. See [docs/statusline.md](statusline.md) for statusline reserve chip click behavior (`allow_cooldown_click` defaults to `false`). `recommend --apply`, `next`, and bound runs lazily verify top candidates in ranked order and stop once a ready account is confirmed instead of refreshing every saved account.

### Ranking policies

| Policy | Behavior |
| :--- | :--- |
| `sticky` | Keeps the active account (or profile primary) until it becomes ineligible; `next` still rotates away from the active account |
| `balanced` | Picks the eligible account with the highest remaining quota |
| `round-robin` | Advances through eligible accounts in saved order |

### Project bindings

Directory bindings apply when running `agy-swap run now` (overridden by `--account`). `recommend` mode prints a suggestion, `prompt` mode asks before switching, and `auto` mode switches automatically when `policy.allow_apply=true`. Profiles update the shared local Antigravity session and do not isolate concurrent processes.

## Network endpoints

agy-swap sends no usage telemetry. It contacts only operational endpoints needed for updates and the command you run:

| Endpoint | When contacted |
| :--- | :--- |
| Google OAuth and Code Assist APIs | Sign-in, token refresh, verified email check, and quota polling |
| GitHub Releases | `agy-swap update` and `agy-swap doctor --refresh` |
| `agy-swap.aklkbqx.com` | Cached 24-hour `/version.json` check on eligible commands (`TUI`, `watch`, `limits`, `add`, `next`), plus fallback version lookup during `agy-swap update` when GitHub is unreachable |
| DNS-over-HTTPS (`1.1.1.1`, `8.8.8.8`, or `AGY_SWAP_DOH_URL`) | Host lookup retry only after a TLS error |
| Custom mirror, Go proxy, or Google CLI download | Only when `AGY_SWAP_RELEASE_MIRROR`, the `go install` fallback, or `install-agy` is used |

Set `AGY_SWAP_NO_UPDATE_CHECK=1` or `DO_NOT_TRACK=1` to disable the daily version check (also skipped automatically in dev builds, CI, and `demo` mode). Release updates and `install-agy` always enforce strict TLS verification (`AGY_SWAP_CA_BUNDLE` is honored); `AGY_SWAP_INSECURE=1` only relaxes installer script downloads when used as a last resort. For credential storage details and vulnerability reporting, see [SECURITY.md](../SECURITY.md).
