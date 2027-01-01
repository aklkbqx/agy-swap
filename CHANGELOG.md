# Changelog

## 3.3.1

### Fixes

- Finish a manual switch started from the daemon. It could wait for itself and time out.
- Report an error when a switch or a breaker reset cannot be saved. A damaged auto-swap state file is kept as a copy.
- Close the running agent before an in-place handoff changes the account. If the agent does not exit, the session and the active account stay as they were.
- Reuse a fresh sign-in when the computer's clock is wrong. When Google rejects a saved sign-in, refresh it once and try again.
- Keep the daemon available to its own clients after repeated failed sign-in attempts by other programs.
- Hide more kinds of credentials in handoff briefs, including private key fragments, PGP keys and workspace names.
- Keep a prompt you have typed but not sent when an idle session is closed to free memory or after recovery.
- Keep account links working after repeated invalid links.
- Leave a pane alone during recovery when you started using it while its session waited to restart.
- Wait a few minutes before trying `/compact` again when it fails because quota ran out. Routine quota updates used to cancel the wait.
- Leave iOS simulators running when memory is low. Run `agy-swap watchdog --shutdown-simulators` to allow the watchdog to shut them down.
- Use `AGY_SWAP_CA_BUNDLE` in the Windows installer. Both installers now warn when `AGY_SWAP_INSECURE=1` turns off certificate checks.
- Website update for v3.3.1.

## 3.3.0

### Features

- Run `agy-swap quota explain` to see how saved quota windows and cooldowns affect the quota you can use. Run `agy-swap forecast` to see when each model pool resets.
- Preview which account would take over and why with `agy-swap auto-swap simulate`. It uses saved quota and leaves the active account unchanged.
- Check saved preferences and see where defaults apply with `agy-swap config check`.

### Fixes

- Show weekly and five-hour quota separately for unified sign-ins. Distinguish the selected account from the active session and show when automatic switching is off. Refs #125.
- Keep automatic account selection within the chosen profile and preserve saved settings when restoring older backups. Values already lost from a backup cannot be recovered.
- Website update for v3.3.0.

### Known limitation

- Quota readings for Pro, Starter and Ultra still need comparison with `/usage` on live accounts. Refs #125.

## 3.2.1

### Fixes

- Keep the resume command visible after leaving agy. The shell prompt no longer covers the last lines agy printed. Refs #122.
- Stop showing a session as waiting to switch after its next turn succeeds. Refs #123.
- Retry a delayed account switch when the minimum time between switches ends. A session that recovers first keeps its account. Refs #123.
- End agy and remove the session entry when the terminal closes. Sessions started with `nohup` keep running. Refs #123.
- Record a repeated blocked switch at most once every five minutes. Refs #123.
- Keep a running session marked as working when agy redraws the screen or resumes after a quota reload.
- Website update for v3.2.1.

## 3.2.0

### Features

- Preview account changes with `agy-swap sw 2 --dry-run`. Switch idle supervised sessions by default, select a single session with `--pid`, or use `--disk-only` to update saved credentials. JSON commands keep their previous disk-only default. Refs #121.
- See whether each session received a request, queued it, applied it or failed. Session activity and automatic switching status are shown separately.
- Website update for v3.2.0.

## 3.1.3

### Fixes

- Detect the sign-in saved by agy 1.5.31 when adding an account. Prefer the active unified session when older sign-in files are still present, and restore the previous session if login is cancelled. Thanks to @tk166 for the fix in #120. Refs #119.
- Refresh unified accounts and show remaining quota by model pool even when Google provides no Code Assist project or reset time.
- Website update for v3.1.3.

## 3.1.2

### Fixes

- Harden daemon and demo server network boundaries: fail closed on empty WebSocket Host headers, cap JSON request bodies at 256 KiB, enforce bounded per-IP connection rate limits and right-to-left trusted proxy parsing, canonicalize forwarded IPv6 addresses, and isolate child process-group cleanup.
- Harden handoff brief generation, CLI/TUI/HUD/Colab output, and local IPC: strip terminal ANSI escape sequences, bidirectional controls, carriage returns, and Markdown fence breakout sequences before emitting handoff briefs, keep click diagnostics opt-in, and enforce argument terminators across Git, browser, and SQLite helpers.
- Harden credential vaults, backups, OAuth transfers, IDE hub checks, and installers: enforce strict TLS without insecure overrides across `update`, `install-agy`, and OAuth downloads, verify local Antigravity hub process identities alongside PIDs, pin official `install-agy` hosts across HTTP redirects, fail closed on release checksum signature mismatches when a release signing key is configured, and tighten symlink and permission checks on storage, launchers, and temporary files.
- Website update: harden headers, Content Security Policy hashes, container execution, rate limiting, dependency pins, and metadata for v3.1.2.

## 3.1.1

### Fixes

- Stop premature auto-swaps when disk credentials already hold a healthy active account: adopt the active on-disk account during quota resolution instead of treating it as an untracked mismatch, and keep manual switches past the 15-minute lock window from triggering false session-hijack resets.
- Harden supervised auto-swap recovery, proactive compaction, session budgets, boot-gate locking, PTY handoffs, and pre-OOM watchdog handling across interactive, non-interactive, and multi-terminal sessions.
- Tighten local security and storage durability: use atomic file writes and restricted permissions across vault, backups, OAuth tokens, logs, history, and HUD IPC directories, tighten signed `agy-swap://` click validation and update checks, and harden daemon provider adapters and WebSocket supervision.
- Improve CLI, TUI, statusline HUD, TUI Studio, and read-only Colab fleet monitoring reliability across flag parsing, terminal state restoration, quota cache refreshes, and live probe timeouts.
- Harden `install.sh`, `install.ps1`, and release verification helpers for cross-platform installs and clean release metadata checks.
- Website update: tighten interactive guides, runtime walkthrough, install tabs, client telemetry handling, SEO checks, and synchronize all five locales, metadata, and generated terminal frames to v3.1.1.

## 3.1.0

### Changes

- Add unified `agy-statusline` HUD integration and interactive TUI Studio directly inside `agy-swap`, supporting signed OSC 8 `Cmd+Click` account chip switching (`agy-swap://`, with `allow_cooldown_click` disabled by default), active-turn-safe manual handoffs, OS click handler management (`agy-swap click-handler`), redacted 6-stage `agy-swap click-debug` diagnostics, and full tier, paid/non-paid, trial, Ultra Lite, and account eligibility parity between `agy-statusline` and `agy-swap`.
- Add Smart Adaptive Sync for quota polling: read active account quota directly from the local hub with zero extra cloud requests, default to smart activity-aware scheduling with parallel refreshes, and separate Smart Sync (`r`) from Force Refresh (`R`) on the dashboard.
- Add per-pane crash-recovery checkpoints, a crash-recovery slot scheduler, hard session budget guards, and a pre-OOM watchdog for multi-terminal supervised sessions.
- Harden Windows logged-in session detection: enumerate Antigravity and Gemini entries in Windows Credential Manager across alternate target names while excluding vault secrets, normalize flat OAuth JSON from Windows Credential Manager and token files into canonical sessions, and check Windows Credential Manager during unsaved-session detection (`agy-swap add`, `agy-swap status`) (#116).
- Harden supervised auto-swap against terminal banner replay and false triggers: deduplicate quota banner matches and ignore startup `-c`/`--resume` scrollback banners before the first live turn starts, prevent sibling `auto_429` cooldowns or expired-reset snapshots from clamping healthy quota into false proactive `Low quota` drains, stop plain prose lines matching `E...` from mimicking glog errors, block premature `hourly_budget_exceeded` and `daily_budget_exceeded` drains before tearing down healthy sessions, verify active disk tokens before counting background OAuth refreshes as user switches, require non-zero exit codes before intercepting clean exits, ignore teardown `SIGTERM` turn increments and subagent lifecycle lines, require real quota bucket `reset_at` rollovers before clearing ping-pong windows, and eliminate high-frequency redundant writes when reconciling log limits.
- Distinguish `Google AI Pro · Trial` plans (`PRO · TRIAL` / `Pro·trial`) from paid Pro subscriptions across CLI, TUI, recommendations, JSON, daemon snapshots, and the statusline HUD; ingest per-entry disabled flags and `groupedModels`/`agentModelSorts` model catalogs; enforce unified role/codename matching and `gemini-4-*` picker priority across auto-swap, manual `Cmd+Click`, and same-account switching; rank unrestricted paid accounts ahead of restricted or trial accounts; and surface positive-first per-pool model availability (`gem·ltd` and `Not included in plan` panels on desktop, compact, detail, and `accountStatus` views).
- Ask before auto-swapping when only one model pool runs out: if Gemini is exhausted or low on the active account while Claude/GPT still has quota (or the other way round), supervised sessions offer to continue on another model on the same account, swap to a backup account, refresh, or stop. Switching models keeps the conversation and does not count against swap budgets or dwell time. A timeout or non-interactive run swaps to a backup account on the current model; if no backup is ready, a timeout continues on the first listed model instead of stopping the session. Set `auto_swap.same_account_model_policy` to `auto` to switch models without asking, or `off` to keep swapping accounts directly.
- Stop auto-swap status notices from overlapping the `agy` screen: while `agy` is running, the reason auto-swap is paused is no longer printed into its terminal, appears once instead of twice, shows in the `agy-swap statusline` segment, and is printed after `agy` exits.
- A rate-limit error that does not name a model family now cools down only the family of the model in use, so the other pool on that account stays available.
- Harden supervised auto-swap and concurrent multi-terminal recovery: isolate 429 cooldowns and zero-progress tracking per account without tripping global circuit breakers during normal quota rotation, allow `A->B->A` swaps after verified pool resets, escalate repeated `rate_limit` / capacity errors cleanly via the retried-error gate, add a 15-minute manual-switch lock TTL and cumulative `dwell_wait` cap, bound `boot_gate` critical memory-pressure backoff to 1s without holding `.boot-gate.lock` across sleeps, automatically prune stale dead-process session state files, preserve manual switches while a supervised session is paused or running, adopt already-rotated accounts during dwell or budget waits, keep zero-network proactive eligibility checks free of network probes, enforce fail-closed verification and terms-of-service suspension handling, guard cross-account `--resume` against disk token drift, isolate per-account local identities on login and token repair, move clean-summary handoff briefs to neutral `~/.gemini/handoffs/` storage with neutral prompts, and skip `reauth_required` accounts during quota refreshes.
- Add a rotating, secret-safe supervisor diagnostic journal (`~/.gemini/agy-swap/journals/supervisor.jsonl`) and `agy-swap logs` CLI viewer (`--limit`, `--pid`, `--stage`, `--account`, `--json`) recording `boot_gate` phase timings, swap trigger sources, candidate rejection reasons, handoff/drain durations, token repairs, quota backoffs, circuit trips, and daemon events with automatic token and prompt redaction.
- Harden local credential storage, daemon switching, TUI responsiveness, and Windows installers: synchronize `swapd` provider breakers two-way and refresh multi-pane snapshots concurrently, move TUI vault warm-up off the UI thread and tail-read `history-v1.jsonl`, pass macOS Keychain updates over stdin (`security -i`) instead of process arguments, enforce deterministic sorted file rollback on restore, enforce `--` argument terminators and profile path safety across daemon provider adapters, respect `X-Forwarded-For` priority in the demo server, and require `https://` mirrors with canonical path checks in `install.ps1` and `install.sh`.
- Add a unified inline runtime TUI during `agy-swap run` and `agy-swap run --auto-swap`: render same-account model switching, model compatibility prompts, bound project profiles, circuit-breaker halts, live quota-reset wait countdowns, and compact switch receipts as console cards (`↑`/`↓`, `Enter`, `1`-`9`, `s`, `w`, `f`, `r`, `q`, `y`/`n`, `Ctrl+C`) across all 5 languages (`ui.language`), `NO_COLOR`, `AGY_SWAP_ASCII=1`, and non-interactive fallbacks, isolating interactive prompts onto an alternate screen with debounced terminal resizing while restoring cooked terminal CRLF output around child handoffs to prevent resize corruption and staircase output (#115, #117).
- Add a native, strictly read-only Google Colab slot and GPU fleet monitor (`agy-swap colab [status|watch|doctor]`, `--live`, `--slot`, `--account`, `--verbose`, `--width`, `--no-color`, `--json`, `--once`, `--events-only`, and `agy-swap statusline render --colab`) that maps isolated Colab CLI slots to saved accounts, inspects passive `nvidia-smi` load telemetry and compute-unit balances without reading credential files or mutating remote VM sessions, scrubs JWT and token strings, isolates `--live` `sessions` probes behind temporary config files, and adds optional `colab.*` configuration keys (#118).
- Raise the minimum Go toolchain floor to Go 1.27.5 to pick up standard library fixes (GO-2026-7052, GO-2026-7051, GO-2026-7049, GO-2026-7038).
- Website update: unify guides, commands, security, comparison, and 404 routes into the shared dark/light theme and layout, add an interactive 5-step runtime TUI walkthrough alongside real terminal workflow footage and screenshots in `auto-swap-handoff`, document the unified statusline HUD, TUI Studio, Click-to-Switch, supervisor logs, and Colab slot monitoring, and sync all 5 locales, structured data, and terminal frames to v3.1.0.

## 3.0.2

### Changes

- Restore `agy-swap update` upgrades from all previous releases and Windows `install.ps1` installs by enforcing clean release build IDs (`release-vX.Y.Z`) and verifying exact `agy-swap vX.Y.Z` version output before staging release assets.
- Include the actual reported version string when update candidate self-tests detect a version mismatch.
- Remove retired Argon sample buckets from demo fixtures and align the README banners with the terminal console layout.
- Website update: align documentation guides and 404 pages with the Cobalt dark/light theme, remove retired Argon copy and demo frames, clean public section links, and sync metadata to `v3.0.2`.

## 3.0.1

### Changes

- Move the Go module path to `github.com/aklkbqx/agy-swap/v3` so Go 3.x releases stamp clean module provenance and `go install github.com/aklkbqx/agy-swap/v3/cmd/agy-swap@latest` resolves `v3.x` builds directly.
- Derive the Go module major-version suffix dynamically during source-build fallback updates in `agy-swap update`.
- Website update: update Go source install commands, release metadata, and localized documentation to `v3.0.1` and `/v3`.

## 3.0.0

### Changes

- Add tiered auto-swap handoffs: same-account recoveries after transient errors or refreshed sign-ins automatically reopen the existing conversation (`--resume`) and continue active work, while cross-account swaps default to a two-tier clean handoff pairing a redacted 48 KB brief (`auto_swap.handoff_max_bytes`, default `49152`, rune-aware for non-ASCII text) containing recent turns, active plans, checkpoint digests, scoped edited-file diffs, user choices, recent command errors, and `0600` staged artifacts with a private on-demand context file (up to 192 KB) in `~/.gemini/agy-swap/handoffs/`.
- Upgrade proactive pre-compact auto-swap and terminal switching: compact idle interactive macOS and Linux sessions at turn boundaries (`auto_swap.mode=turn-boundary`) before quota reaches zero (`auto_swap.pre_compact_pct`, `auto_swap.pre_compact_min_context_tokens` default `50000`) using live local-hub quota checks, switch directly at the turn boundary without running `/compact` when remaining quota reaches `auto_swap.switch_out_pct` on shorter non-swarm sessions (or `0%`), abort cleanly without erasing typed input or recalled history if you start typing, fall back to reactive handoffs on timeouts, `reactive-only` mode, unsupported CLI versions, or Windows (shown in an interactive startup banner), and reload the Antigravity IDE hub asynchronously without blocking CLI switches on IDE idle waits.
- Support opt-in cross-account `--resume` on confirmed paid accounts with automatic fallback: when both `auto_swap.handoff_mode=resume` and `auto_swap.allow_cross_account_resume=true` are set, reopen conversations and continue active work only when both source and target accounts are confirmed Pro or Ultra plans with no active swarm or subagent state, automatically fall back to the two-tier clean handoff for free-tier, unconfirmed, or swarm-active sessions (with an `agy-swap doctor` warning when `auto_swap.exclude_free_tier=false`), and perform a one-shot fallback to the pre-built clean brief if a resumed cross-account session fails before completing its first turn without spending swap budget or tripping the circuit breaker.
- Keep modes, language, swarm work, and isolated worktrees intact across multi-swap runs: preserve sticky `/goal`, `/boost`, `/swarm`, `/plan` (including `--mode plan`), `/teamwork`, and detected user language across relaunches with automatic single-prefix re-engagement and fallback, chain a canonical goal anchor and fresh git/task-tracker progress ledger across consecutive swaps without post-compaction stalls, harvest swarm board progress, unfinished subagent tails, interrupted tasks, and undelivered messages, rescue uncommitted changes from isolated worker worktrees read-only as redacted `0600` `.patch` files with apply commands, scrub worker identifiers, secrets, and nested reasoning blocks before writing handoff files, and revive active swarms automatically on same-account `--resume`.
- Stabilize concurrent multi-terminal relaunches and MCP sessions: serialize concurrent terminal launches behind an adaptive staggered boot gate (`auto_swap.boot_gate_enabled`, `auto_swap.boot_gate_min_gap_ms`, `auto_swap.boot_gate_hold_cap_ms`, with `AGY_SWAP_DISABLE_BOOT_GATE=1` opt-out) with zero delay for a lone terminal, macOS memory-pressure backoff, and coordinated Antigravity IDE hub reloads, protect MCP OAuth token storage with blind integrity checks that restore only after truncation or corruption while excluding MCP tokens from backups, stop MCP authentication errors from triggering Google account swaps, reap lingering child processes before draining, and cap retained supervised logs and handoff files on disk.
- Harden fail-closed account safety, pacing, and overnight endurance: immediately persist an open host-wide circuit breaker on terms-of-service halts, account-verification challenges (`VERIFY`), or suspended-account signals while preserving `suspended` eligibility across token-invalidation errors, synchronize per-account local identity files atomically under the session lock, enforce hourly/daily swap budgets, a 3-second pacing jitter floor (`auto_swap.pace_jitter_min_ms`), zero-progress and ping-pong/cascade circuit breakers, and per-account 429 cooldowns (`auto_swap.account_cooldown_after_429_seconds`, honoring exact `Resets in` durations when reported), run a three-stage proactive swarm drain (`auto_swap.swarm_drain_deadline_seconds`, default `120`) before proactive compaction and switching, extend overnight wait-for-reset to a 6-hour default (`auto_swap.max_wait_seconds`, default `21600`, range `300..28800`) including waiting for the active account's own pool or daily-budget reset with automatic same-account `--resume`, default interactive sessions to `auto_swap.model_policy=ask` (`auto_swap.model_prompt_timeout_seconds`, default `60`) with `same-model-only` and `allow-fallback` options, preserve the active `/model` across clean-summary relaunches, fix Windows model-prompt timeouts, and handle supervised logs cleanly in non-interactive `-p` runs.
- Speed up quota loading and cut upstream API calls: store volatile quota snapshots, project caches, and backoff timestamps in a separate `quota-cache.json` cache file so refreshes write once without touching `accounts.json`, reuse per-account isolated HTTP/2 connections while keeping distinct accounts completely isolated, deduplicate concurrent refreshes across terminals with per-account file locks, eliminate background polling of inactive accounts in `safe` mode while pre-warming one standby backup only when the active account drops below 25%, decode live quota pushed via `agy-swap statusline render`, respect `Retry-After` headers across processes, display 5-hour quota windows on compact and short terminal panes, and show time-aware reset indicators (`reset · verify` / `reset passed`) once a window reset passes.
- Improve cross-terminal session repair and visibility: repair mismatched or stale saved tokens on `agy-swap run` while respecting `--sync-session` for unsaved sign-ins, sync per-account local identity during token repair and recovery, adopt already-switched active accounts across concurrent terminals without dwell waits or token ping-pong, serialize concurrent conversation-owner writes and quota refresh checks, display account and stale status in `agy-swap auto-swap sessions`, and warn with active PIDs when background sessions hold other accounts.
- Improve blocked auto-swap recovery, cross-family switching, swarm deadlock handling, and pool visibility: print a rate-limited live notice when a swap is waiting on dwell, budget, or cooldown limits and re-check automatically as soon as an eligible account or reset becomes ready without waiting for another error, align the relaunched model with the target pool family during cross-family quota switches, recover automatically when all swarm workers pause on quota limits, pin handoff capture to the coordinator conversation during subagent and swarm runs so briefs keep your goal and recent turns, and display exact single-pool readiness (`gem only`, `3p only`, or `limited`) and active cooldowns in the terminal UI.
- Harden supervised quota detection, manual `/compact` handling, hot account addition, and multi-terminal recovery: expand quota, `HTTP 429`, `503`, `pre-invocation hook:`, and `reset after` / `retry after` parsing with PTY quota-banner fallback, enter wait-for-reset reliably even before cached snapshots update, synthesize unused 100% Claude/GPT pools on newly added accounts, stop local MCP tool-registry errors from restarting live sessions, isolate manual `/compact` runs and reset transcript token counts on completed checkpoints without waiting for `Stream completed`, skip `/compact` at `0%` quota even during active swarms, keep proactive swaps from killing live sessions under `model_policy=ask` without a same-model backup, probe newly added accounts before saving and wake waiting or low sessions within seconds without overwriting active supervised sessions, keep proactive swaps and multi-terminal exits from tripping false circuit breakers, enforce `SessionLock` and boot-gate ordering on token repairs, and align TUI standby indicators with real model eligibility (#115).
- Detect already logged-in `agy` sessions reliably on Windows: decode both UTF-8 and UTF-16LE Windows Credential Manager blobs across alternate Antigravity target names, tolerate UTF-8 BOMs in file-backed token stores, and fall back to `~/.gemini/oauth_creds.json` during active session detection and unsaved-session guards (#116).
- Website update: publish five terminal workflow recordings for switching, dashboard controls, CLI commands, profiles and limits, and diagnostics alongside Dark and Light five-language terminal story frames, updated v3.0 guides for supervised auto-swap and Windows setup, and improved clipboard copy fallback for v3.0.0.

## 2.28.0

### Changes

- Redesign the interactive terminal dashboard into a vertical Obsidian console capped at 112 columns: pair an active session relay strip and multi-pool telemetry bay featuring slim numerals and continuous line meters above a single-line tabular account ledger, with a compact layout for narrower panes and full ASCII fallbacks.
- Add a live five-language interface switcher (`L` for English, Thai, Japanese, Korean, and Simplified Chinese) stored in settings (`ui.language`) alongside `M` motion control (`ui.motion`), keeping idle terminals at zero frames per second by default and animating only the header rule during manual quota refreshes.
- Expand the Doctor view into a two-column health and interface reference screen and include language and motion actions directly inside the Ctrl-K command palette.
- Upgrade supervised CLI handoff briefs (`clean-summary`): read `transcript_full.jsonl` when present, match each terminal's conversation ID from its own supervised log file first, allocate the configurable `auto_swap.handoff_max_bytes` budget (default 16 KB, up to 64 KB) across latest user requests, live step checklists, active plans, post-checkpoint edits and commands, checkpoint digests, and workspace git diffs, stage recent user uploads and plan artifacts privately with `0600` permissions and redaction, ignore startup experiment-polling noise, and resume active work directly on relaunch (#115).
- Speed up supervised auto-swap transitions and surface live status: poll supervised process logs every 100 ms, escalate child termination 350 ms after store-flush and stream-stop markers appear (with a 2 s hard cap), prepare handoff briefs in parallel with candidate selection, skip blocking session reconciliation on immediate swaps, extend configurable cooldown waiting up to `auto_swap.max_wait_seconds` (default 2 hours), show Antigravity-styled operator transition output with live countdowns (`NO_COLOR` and `AGY_SWAP_REDUCED_MOTION` compatible), and add `agy-swap auto-swap sessions` plus enriched `auto-swap status` (#115).
- Improve multi-terminal reliability and log hygiene: stop lagging terminals from tripping the rapid-429 circuit breaker against a newly switched account, exclude the exhausted source account during fallback selection, record `LastSwapAt` upon swap completion, pass `agy conversations` through the managed wrapper with automatic wrapper upgrades, and prune or skip expired dead `cli-swap-*.log` files (#115).
- Website update: synchronize release metadata and terminal story frames for v2.28.0.

## 2.27.0

### Changes

- Continuous supervised CLI auto-swapping (`agy-swap run --auto-swap`): remove the per-process restart limit, monitor a per-process `--log-file` on interactive `agy` runs to react quickly to quota exhaustion, refresh expired OAuth tokens in place before falling back to an account switch, wait in cancellable slices when dwell, budget, or cooldown limits block an immediate swap, and adopt already-switched active accounts across concurrent terminals under a shared lock (#113).
- Tier-aware account rotation and fresher quota recovery: add `auto_swap.tier_policy` (`same-tier-first`, `same-tier-only`, `highest-paid`) and display tier policy in `agy-swap auto-swap status`, reconcile stale log-derived cooldowns automatically once a newer quota snapshot shows available capacity, and expand CLI log parsing for newer Gemini 4 model streams and `RESOURCE_EXHAUSTED` reset messages (#113).
- Automatic `agy` launcher delegation and faster non-IDE switches: when `auto_swap.enabled` is turned on, delegate interactive runs from the managed `agy` wrapper to `agy-swap run --auto-swap` automatically (passing through `--version`, `--help`, `--hub`, and subcommands, with `AGY_SWAP_NO_AUTO=1` opt-out), skip Antigravity IDE hub-restart delays when no IDE hub is running, clear stale in-flight stream guards on stream exit or error, and prioritize the newest conversation turns in handoff briefs (#113).
- Website update: synchronize release metadata and terminal story frames for v2.27.0.

## 2.26.0

### Changes

- Isolate network connections and local session state across accounts: each account refresh uses its own short-lived HTTP transport with no shared keep-alive sockets, removes the browser user-agent header on OAuth calls, aligns the Antigravity client user-agent, routes consumer and GCP credentials to their matching endpoints, supports public PKCE WIF refreshes, keeps `google_accounts.json` free of prior account lists, and isolates per-account local installation identifiers (#112).
- Switch the `agy` launcher wrapper and login flow from `WSL_INTEROP=1` to `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`, backfill `auth_method` on stored tokens, maintain all three keyring bypass marker paths, and encrypt Windows vault entries with DPAPI while falling back cleanly to file session storage when a token exceeds the Windows Credential Manager size limit (#112).
- Cut unnecessary quota traffic and protect restricted accounts: default to serialized refreshes with inter-account jitter, set the TUI default `quota.poll_mode` to `safe` so idle accounts are not polled in the background, cache project metadata on disk for 24 hours, run `onboardUser` only during `agy-swap add`, separate suspended accounts from verification-required accounts, exclude both from polling and rotation, and add `agy-swap account protect` and `unprotect` (#112).
- Add configurable Antigravity IDE reload modes (`ide.reload_mode`: `hub-restart`, `app-restart`, `manual`, `rpc-fast`) plus `--restart-ide` and `--no-restart-ide` flags on `switch` and `next`, guard hub reloads behind an in-flight stream check targeting live hub PIDs, restrict `state.vscdb` onboarding updates to offline IDE states, and read active-account quota directly from the running local hub when available (#112).
- Add supervised CLI auto-swapping with clean-context handoff (`agy-swap run --auto-swap`, `agy-swap auto-swap enable|disable|status|reset`): accept `agy` flags directly on `agy-swap run` without requiring `now` or `--`, drain the previous CLI process cleanly across macOS, Linux, and Windows before switching, generate a redacted private handoff brief so the new account starts a fresh conversation trajectory, and enforce non-bypassable dwell, hourly/daily budget, hysteresis, and global circuit-breaker limits (#112).
- Expand `agy-swap doctor` with safety posture checks covering circuit breaker state, suspended accounts, protected primary accounts, Antigravity IDE telemetry settings, legacy wrappers, and Windows DPAPI vault entries, and fix live verification helpers for Docker-stamped `version.json` metadata and `go install` version strings (#112).
- Website update: synchronize release metadata for v2.26.0.

## 2.25.1

### Fixes

- Target macOS 13.0 as the minimum deployment version for darwin release builds and verify the Mach-O minimum OS metadata during release checks so macOS 13 and 14 users can run shipped binaries (#111).
- Harden session locking and rollback during account switches, logins, and logouts: release the session lock across interactive login prompts, restore mirrored Keychain entries on cancellation, clear Antigravity IDE state on logout, and roll back vault writes if saving account state fails (#111).
- Decouple Antigravity IDE hub reloads from Keychain mirroring settings, scope process reloads to the current user, and canonicalize symlinked project paths in directory bindings and `agy-swap run` (#111).
- Keep the terminal UI responsive and stable across edge cases: scroll wide detail views, Profiles, and History cleanly, respond immediately to terminal resizes, handle EOF and `SIGTERM` cleanly during interactive prompts, isolate pointer and wheel events inside open modals, confirm logouts, pause cleanly after output commands, and fix Windows navigation keys and surrogate pairs (#111).
- Improve CLI reliability and JSON automation: support `--flag=value` syntax, add structured JSON output for `metrics` and mutation commands, exit non-zero when `target check --json` fails, require confirmation or `--yes`/`--force` for destructive `remove` and `limit` actions, prompt without echo for backup passphrases, and guard against clock skew and missing reset timestamps in quota forecasts and statusline (#111).
- Harden `agy-swap doctor`, `install-agy`, `self-update`, installers, and local storage: expand doctor diagnostics, enforce HTTPS and atomic replacement in `install-agy`, add IPv6 DoH fallback in the updater, retry interrupted file locks, preserve explicit zero notification settings, and tighten installer checksum and error handling (#111).
- Website update: synchronize release metadata and terminal story frames for v2.25.1.

## 2.25.0

### Changes

- Add a quiet daily version check against `https://agy-swap.aklkbqx.com/version.json` cached for 24 hours (`update-check.json`) on interactive TUI and CLI runs, showing `vX.Y.Z ↑` in the TUI header when a newer stable release is available; sends only the tool version, OS, CPU architecture, and install channel (`brew`, `binary`, or `go-install`) with no account data or identifiers, and can be disabled with `AGY_SWAP_NO_UPDATE_CHECK=1` or `DO_NOT_TRACK=1` (#110).
- Update `README.md`, `SECURITY.md`, `docs/architecture.md`, and localized README files (`docs/i18n/README.*.md`) to document the daily version check and opt-out environment variables (#110).
- Website update: update localized copy, guides, and terminal frames for v2.25.0 and document the daily version check.

## 2.24.0

### Changes

- Add Thai, Japanese, Chinese (Simplified), and Korean README translations (`docs/i18n/README.*.md`) with a language selector bar and guide links in `README.md` (#109).
- Website update: add Korean localization (`/ko/`), complete localized crawler shells and translated structured data, nine workflow and reference guides (`/guides/`, `/compare/`, `/security/`, `/commands/`), video structured data, expanded AI crawler references (`/llms-full.txt`), and release frames for v2.24.0.

## 2.23.8

### Changes

- Website update: add localized Thai, Japanese, and Chinese home and install pages, multilingual sitemap alternates, author metadata, and release frames for v2.23.8.
- Link the author open-source hub (`aklkbqx.com`) in `README.md`.

## 2.23.7

### Fixes

- Wait for the terminal input poller to stop before restoring terminal state and returning from the interactive UI, preventing a file-descriptor race on exit and preserving buffered shell keystrokes.
- Website update: add search engine ownership verification metadata and synchronize release frames for v2.23.7.

## 2.23.6

### Changes

- Document multi-account workflows, canonical installer URLs, and isolated concurrent `agy` CLI sessions in `README.md`, and update the Homebrew formula description and homepage (#108).
- Website update: add a Homebrew install tab, rename the Go install tab to `Source` across all supported languages, and expand install and FAQ documentation (#108).

## 2.23.5

### Fixes

- Keep the manual quota refresh light inside the top header bar and wrap live terminal diffs in synchronized-output markers (`DECSET 2026`), so refreshing no longer repaints unchanged account rows or tears across frames (#106).
- Let a manual refresh (`r` or the action palette) cancel and replace an in-flight background quota read so forced refreshes always run and `"Refreshing quota…"` never stays stuck on the status bar (#106).
- Stream quota updates into the terminal UI as each account finishes instead of waiting for the slowest account in the batch, skip stale disk writes when a refresh has been cancelled, and keep cached vault presence state across local tier and delete actions (#106).
- Coalesce queued mouse-wheel bursts, prioritize pending input events ahead of frame timers, and cut per-frame rendering allocations so scrolling and key navigation stay responsive during sync (#106).
- Write frames to the terminal outside the input loop and keep only the newest unsent frame, so keys, mouse input and quitting respond at once when the terminal reads output slowly during a refresh, and the screen catches up to the final state instead of replaying old frames (#107).
- Repaint only the changed part of a row, so a selection move or a refresh frame sends 36 to 65 percent fewer bytes to the terminal and stays smoother on a slow one (#107).
- Website update: synchronize release metadata and terminal story frames for v2.23.5 (#106).

## 2.23.4

### Fixes

- Pre-warm vault presence checks and resolve active-account hints in background workers so rendering and account updates never block on keychain or file lookups, and cache missing fallback lookups until the vault entry changes (#105).
- Coalesce queued mouse movement and drag events so fast pointer motion updates to the latest position without delaying keyboard input (#105).
- Keep terminal UI ticks unblocked while background log-activity checks walk slow disks, skip redundant log scans when another process updates the account list, reuse fitted gauge-panel measurements during layout sizing, and lower the idle active-indicator frame rate (#105).
- Link recorded delivery summaries for `v2.22.1` and `v2.23.0` through `v2.23.3` in the release history index and remove a stale version note from the project overview (#105).
- Require Go 1.27.4 or newer for builds and `go install` to address standard-library HTTP vulnerability GO-2026-6859 (#105).
- Website update: synchronize the Go 1.27.4 requirement, release metadata, and terminal story frames for v2.23.4 (#105).

## 2.23.3

### Fixes

- Run terminal UI credential checks, log activity polling, and account switches in the background, and cache vault presence checks across frames so the interface stays responsive (#104).
- Read piped JSON in `agy-swap statusline` only when standard input is not a terminal so running the command interactively returns immediately (#104).
- Skip redundant session reconciliation on interactive terminal UI startup and metadata-only commands, skip log scans on direct `switch` and `remove` commands, and keep parsed log cache data in memory when unchanged (#104).
- Isolate account state during concurrent quota refreshes and active-session resolution, block direct backup, verification, target, binding, and update shortcuts in demo mode, and enforce per-IP demo session limits behind a loopback reverse proxy (#104).
- Website update: synchronize release metadata and terminal story frames for v2.23.3 (#104).

## 2.23.2

### Changes

- Website update: append the release version to showcase media URLs so browsers load updated clips and posters immediately (#104).
- CLI commands, account switching and quota behavior are unchanged.

## 2.23.1

### Changes

- Re-record the terminal UI and CLI showcase demos (`switch`, `dashboard`, and `cli`) to include the `Ctrl+K` action palette, `?` keyboard guide, and `agy-swap donate` (#104).
- Reorganize the README into quick-reference tables for environment variables, keyboard shortcuts, ranking policies, and network endpoints, and expand the GitHub Sponsors section (#104).
- Website update: add `agy-swap limit` and `agy-swap donate [--open]` to the command reference and suppress unintended scrollbars on tab strips (#104).

## 2.23.0

### Changes

- Add `agy-swap limit clear <account> [--group <family>]` to remove manual cooldown overrides, and clarify `limits` versus `limit` in CLI help and the README (#104).
- In the terminal UI, press `e` in Backup to start an encrypted export, press `Esc` in sub-views (`Profiles`, `History`, `Settings`, `Doctor`, `Backup`) to return to the Dashboard instead of quitting, and use `f` to create a project binding in Settings so `b` always returns to the Dashboard (#104).
- Speed up startup and session checks by matching active tokens by hash before reading the vault, caching parsed vault data in memory, reading only the first 8 KB when inspecting `agy` binaries, skipping unchanged IDE onboarding email writes, and appending history records in place when within size and retention limits (#104).
- Website update: refine theme loading, keyboard focus management, scroll handling, and translations for v2.23.0 (#104).

### Fixes

- Accept binaries built by the `go install` fallback (`go-install` build ID) when `agy-swap update` verifies the new executable (#104).
- Route extended commands (`profile`, `history`, `doctor`, `backup`, `bind`, `webhook`, `tui`) when preceded by boolean flags such as `--json` or `--no-color`, and print `--help` without refreshing active sessions (#104).
- Refresh quotas and load the account store once instead of twice when running `agy-swap limits --refresh` (#104).
- Preserve the resolved binary path when upgrading an existing `agy` wrapper or symlink, persist rotated refresh token hashes after quota checks, fit terminal footer keycaps to narrow widths, and sort `history stats` event counts alphabetically (#104).

## 2.22.2

### Changes

- Website update: synchronize release metadata and translations for v2.22.2.
- CLI commands, account switching and quota behavior are unchanged.

## 2.22.1

### Changes

- Website update: refine keyboard focus rings on dropdowns and tabs, and synchronize release metadata for v2.22.1.
- CLI commands, account switching and quota behavior are unchanged.

## 2.22.0

### Changes

- Add `agy-swap donate` (and `agy-swap sponsor`) to print the GitHub Sponsors link or open it directly with `--open` (#102).
- List the GitHub Sponsors link in the `?` keyboard guide, add a `Sponsor & donate` entry to the `Ctrl+K` action palette, and include a website update (#102).

### Fixes

- Keep non-interactive commands from refreshing expired credentials or wrapping `agy` binaries before running read-only flags such as `--help` and `--version` (#101).
- Clear stale `google_accounts.json` entries when signing out, and print a clear cancellation message when `Ctrl+C` interrupts `run now` or a suspended TUI command (#101).

## 2.21.0

### Changes

- Switching accounts now switches the Antigravity IDE too, on macOS and Linux. agy-swap writes the session the IDE reads, updates the account name the IDE shows, and restarts the IDE's background `agy` service so the new account takes effect without restarting the IDE. To do this it wraps `~/.gemini/bin/agy` the same way it already wraps `~/.local/bin/agy`; the original binary is kept as `.agy.real` beside it. Work an agent is doing in the IDE when you switch stops.
- If the IDE or `agy` is signed in to an account you have not saved, agy-swap leaves that session alone. After you sign out, agy-swap does not sign you back in.
- On macOS and Linux the active session is also copied into the system keychain, because the IDE reads it from there. On macOS this runs `/usr/bin/security` again, which v2.17.1 had stopped doing.
- `agy-swap update` and the installers work on networks that inspect TLS or block GitHub downloads. Set `AGY_SWAP_RELEASE_MIRROR` to a copy of the release files (both installers and `update`). Point `AGY_SWAP_CA_BUNDLE` at your company's root certificate (shell installer and `update`). After a TLS error that looks like a redirected DNS answer, `update` looks the host up again over DNS-over-HTTPS (`AGY_SWAP_DOH_URL`) and ignores private addresses; the shell installer retries once with curl's DNS-over-HTTPS.
- When GitHub's release information cannot be reached, `update` reads the latest version from agy-swap.aklkbqx.com. It uses that version only when it is a stable release whose checksum file can be downloaded. Checksums are downloaded before the binary, and the update stops if the checksum file does not list the binary.
- If a TLS certificate error blocks the download and Go is installed, `update` builds the release with `go install` instead (not on Windows). That binary is not compared with the release checksum, and its build ID reads `go-install`. Set `AGY_SWAP_NO_GO_FALLBACK=1` to turn it off.

### Fixes

- Windows: console input settings are restored after `agy` sign-in, and cancelling a sign-in leaves the terminal usable (#98).

## 2.20.1

### Fixes

- Windows: after an interactive `agy` sign-in, the terminal goes back to normal. Output no longer staircases and confirmation prompts no longer freeze in Windows Terminal, PowerShell or an OpenSSH session (#98).
- Windows: the TUI no longer holds the keyboard while a child program runs, so sign-in prompts receive every key you type (#98).
- Line prompts accept Enter from any terminal, whether it sends `\r`, `\n` or both (#98).

## 2.20.0

### Changes

- Synchronize the website delivery, installers and release metadata for v2.20.0 (#96).
- CLI commands, account switching and quota behavior are unchanged.

## 2.19.0

### Changes

- The website uses the official Google Antigravity mark, an open command reference and product-specific quota examples. Color identifies the brand, actions and actual states (#97).
- Navigation and install tabs share animated selection indicators; quota examples and native terminal transitions explain the workflow, with static reduced-motion states (#97).
- Showcase clips pause outside the viewport and in hidden tabs, preserve an explicit pause, and provide a retry after media-loading errors. Feedback is available in English, Thai, Japanese and Chinese (#97).
- First-run installation commands have their own copy controls. Native story frames and release metadata are aligned with this version; CLI commands and account-switching behavior are unchanged (#97).
- Terminal loading failures show a recovery action, and video metadata loading has an explicit status in all four website languages (#97).

## 2.18.4

### Fixes

- Media recording forces truecolor even when the invoking shell sets `NO_COLOR`, and tapes explicitly capture at 25 FPS (#90).
- Media recording validates all tapes and posters in staging before replacing existing clips, so a failed command or encoder preserves the previous assets (#90).
- Duplicate Tool MP4s are no longer tracked; recordings keep README GIFs and Site runtime media in their repositories, and write local MP4 output to ignored `dist/media/` (#90).
- Release builds stage and verify a complete set before replacing the output directory. Asset verification rejects extra files, mixed versions and invalid checksum manifests; the local Homebrew formula is generated outside the upload directory (#90).
- Showcase pauses playback when reduced motion is enabled, uses custom play/pause and seek controls without download links, and adds a readable CLI transcript in all four site languages (#90).
- Regression tests exercise demo CLI arguments through the executable, media failures, release staging, and Showcase playback and keyboard behavior (#90).
- Standalone Tool checkouts skip Site story-frame tests when the paired repository is absent (#92).

## 2.18.3

### Changes

- `make media` records the switch, keyboard-guide and CLI clips with VHS from `scripts/tapes/`, using the demo binary and fictional `@example.invalid` accounts. Each command runs in a fresh demo home, and the script refuses to keep a clip that did not run the demo binary or that contains a failing command (#90).
- The demo binary passes its arguments to the CLI, so `list`, `status`, `recommend` and `switch` work there, and it keeps its seeded quota instead of refreshing from Google (#90).
- README opens with the switch clip and adds a short walkthrough with all three clips (#90).

## 2.18.2

### Changes

- Website: smooth scrolling for the mouse wheel, trackpad, keyboard and in-page links on every page, with reduced motion respected.
- Website: the install page gets linkable sections for choosing a platform and for the first run.

## 2.18.1

### Fixes

- Website: the terminal on the home page uses the same truecolor palette as the TUI instead of the 256-color fallback, and its digits, borders and line height now match the TUI. The social preview image was regenerated (#86).

## 2.18.0

### Changes

- `agy-swap install-agy` downloads the Google Antigravity CLI (`agy`) for your system, checks its SHA-512 checksum, installs it and wraps it for session sync. The TUI command palette and `agy-swap add` offer it when `agy` is missing (#85).
- `install-agy --dir <path>` installs `agy` somewhere else and remembers that path. `add`, `run now`, `target list`, `target check` and the wrapper all find `agy` through `AGY_SWAP_AGY_BIN`, that saved path, `PATH` and the usual install folders, and leave symlinks working (#85).

### Fixes

- Windows: in an SSH session without a password, where Credential Manager is unavailable, switching and clearing now fall back to the `0600` session files instead of failing (#85).
- Windows installer: adds the install folder to your user `Path`, removes older copies of `agy-swap.exe` that would shadow the new one, and syncs the session after installing (#85).
- `agy-swap account migrate --force` no longer reports accounts already in `vault.json` as left in old storage (#85).

## 2.17.2

### Changes

- TUI: motion runs at 60 frames per second instead of 30, so the selection, meters, dialogs and toasts move more smoothly. The timer stops as soon as nothing is moving (#82).
- TUI: in a truecolor terminal, moving edges blend across character cells instead of jumping a whole row or column at a time (#82).
- Website: the terminal on the home page plays the same transitions as the TUI, and stays still when reduced motion is on (#82).

### Fixes

- TUI: hovering an account highlights its whole four-row card, and the highlight no longer shows the terminal's own background in the gap by the divider (#82).

## 2.17.1

### Fixes

- macOS and Linux: switching accounts, clearing the session and adding an account no longer run `/usr/bin/security`, so the login keychain stops asking for a password (#79). agy-swap keeps Antigravity on its file-based session (`antigravity-oauth-token`, mode `0600`) so neither side reads an old Keychain entry.
- A background `agy` process that refreshes its token in another folder no longer moves new workspaces off the account you picked (#79). `agy-swap --sync-session` saves the refreshed token to the right account and puts your chosen account back.
- When `~/.local/bin/agy` exists, agy-swap wraps it so every `agy` run starts and ends with `agy-swap --sync-session`. Nothing to configure (#79).

## 2.17.0

### Changes

- TUI: the mouse can do what the keys do. Hover shows what a click would do (an account gets a faint tint, the divider or rule lights, a footer key lights) without moving the selection. Click a key hint in the footer to press it, a dialog button to choose it (the choice follows the pointer), a palette row to run it, or beside a dialog or the palette to close it. Under a dialog only the dialog and the key hints answer. kitty, foot, Ghostty and WezTerm show a hand over targets and a resize pointer over the divider and rule. `AGY_SWAP_MOUSE=0` turns mouse reporting off.
- TUI: quota stays close to live. Instead of every account once a minute, the account Antigravity is using is read every 20 seconds and the others every 2 minutes, an account is read again right after one of its pools resets (an account whose shared pools are used up waits for that), and the account in use is read within about 10 seconds of Antigravity writing to its logs (only the logs' sizes and times are checked, at most one read every 10 seconds). Countdowns tick every minute. Another agy-swap process changing the accounts reloads the screen.
- Quota reads remember each account's Code Assist project and tier for 15 minutes, so most reads are one request instead of two; any failed read forgets them. An account Google refuses (HTTP 429 or 5xx) backs off, doubling from 20 seconds to 10 minutes with jitter. Reset times are moved onto this machine's clock when it differs from Google's (from the replies' `Date` header) by 5 seconds or more.
- TUI: a list or gauge panel taller than its room scrolls instead of hiding accounts behind "▲ 3 more": a bar at its right edge shows where you are, the mouse wheel over it scrolls it, and moving the selection brings the selected account back into view. Where everything fits, the wheel still moves the selection.
- TUI: the rule between the list and the gauges on a narrow window moves: drag it with the mouse, or press `[` / `]` to shorten or lengthen the list, and double-click it or press `=` to reset. It moves only as far as it changes what shows, so it never opens empty space; its place is remembered like the side-by-side divider's.
- TUI: on a narrow window a click on an account selects it and a second click switches to it, as in the side-by-side layout.
- TUI: the quota overview page is gone; the dashboard shows the same accounts, statuses and meters. `v` now only verifies a backup on the Backup page, and Argon shows in its gauge panel.

### Fixes

- Quota shown in the TUI could be about two minutes old: the minute timer fired as snapshots turned a minute old and skipped them for a whole round. Snapshots a few seconds short of a minute now count as due.
- TUI: the profiles, history, settings, health check and backup pages keep a blank row above and below their content, like the dashboard, so their title no longer sits against the header and long content stops short of the status line (#74).
- TUI: on a narrow window, where the list sits above the gauges, the list title and the rule between list and gauges have a blank row on each side instead of touching the rows next to them (#74).
- TUI: the selection band no longer slides onto the wrong account when the list reflows (while the rule is dragged, or the list scrolls); it slides only when the selection moves.

## 2.16.0

### Features

- TUI: a new look. The screen has no line frame: the header (logo, active account) and the footer (status line, key hints) are solid bars that run edge to edge and close into a solid frame with a one-column rail down each side (outside the content's two columns of air), quota pools are solid cards with their state colour as a bar down the left edge, and one quiet divider separates the list from the gauges. Keys are chips (` Enter `) instead of `[Enter]`, at the same width. Without colour, cards keep their outline and keys stay `[Enter]`.
- TUI: the body is painted black (`#0a0c10`, the website's background) instead of showing the terminal's own background, and every gray is one ramp of cool grays above it: bars and cards, then the selection tint, then key chips and quiet lines.
- TUI: even spacing everywhere: one row above and below and two columns either side of the content in the bars, the cards and the body (inside the side rails), and two columns either side of the divider; bar text lines up with the body. Side-by-side cards are the same width and end flush with the column. From 32 rows the header has a blank row between the logo and the active account line.
- TUI: on a terminal wider than 160 columns the dashboard keeps 160 columns and stays centred; mouse clicks and divider drags follow it. From 92 to 119 columns each pool card puts its percentage beside the bars (about seven rows a pool instead of sixteen).
- TUI: Enter (and a double click or the palette's switch action) asks before switching, naming the account; Enter on the account already in use just says so.
- TUI: every question (switch, delete, remove profile, clear history, reset settings, update) and the help screen use one dialog. ←/→, ↑/↓ or Tab choose a button, Enter presses it, `y`/`n` still work and Esc cancels. The chosen button is drawn as `[ Label ]`; questions that delete or reset something start on Cancel. Dialogs, the command palette and forms sit on a dimmed backdrop; the status line and key hints stay lit.
- TUI: a calmer account list: no initials before each name (the header keeps them) and no dot before accounts that are not in use. The selected account carries an orange bar `┃` down every line of its block on a lighter tint, with a row of padding above and below and a column on the right inside the tint, and a blank row of margin outside it. The account Antigravity is using has the word `ACTIVE` beside its name and a blue `●` (in the list, the quota overview and the header); green, yellow and red now only say how much quota is left. The website legend uses the same marks.
- TUI: motion where it helps the eye follow a change, mostly 120–250 ms. The selection band slides to the next account; meters, percentages and big digits ease to new values, and the detail eases from the last account's numbers; a dialog, the palette or a form opens from its centre over a dimming backdrop; a toast rises into place and its bottom edge counts down; after a switch the active dot pulses and `ACTIVE` sweeps in; the chip of a pressed key lights; the divider lights while dragged; the search caret blinks; a status word that changes flashes once; start-up and a change of view wipe in from the top; a choice in a dialog slides from one button to the next; while a refresh you started with `r` runs, a soft diagonal light sweeps across the whole screen; and while nothing else moves the active account's dot breathes slowly (truecolor terminals, ten frames a second, only its row repainted). Redraws now rewrite only the rows that changed. `AGY_SWAP_REDUCED_MOTION=1` turns all motion off.
- TUI: background quota refreshes (on start, every minute, after adding an account) run silently; only a failed refresh says so. A refresh started with `r` still shows its progress and result. The account detail drops the session token countdown and "updated just now", and says "updated … ago" in yellow only when the numbers are more than five minutes old.
- Site: the legend and walkthrough describe the new screen in every language: the blue dot and `ACTIVE` for the live account, a switch confirmed with Switch, quota refreshed in the background, and the colour roles; the story frames show the new look.

### Fixes

- macOS: switching accounts no longer asks for the keychain password every time. agy-swap reset the access list of Antigravity's `gemini` keychain item on each switch, and macOS asks for the password whenever an access list changes. It now updates the item and keeps its access list, and opens a new item to Antigravity only when it creates one (#68).
- TUI: switching no longer blanks the screen for a moment. The switch runs inside the dashboard with a "Switching to …" status line instead of leaving the full-screen view while the session is written (#70).
- TUI: the right-most column of every row was wiped after drawing (an erase-to-end-of-line sent while the cursor waited on the last column), so the bars and cards stopped one column short and the right margin looked narrower than the left. The same happened to the bottom-right corner after the last row. Full-width rows are no longer followed by an erase.
- TUI: the logo and the active account line no longer touch, and on a tall window a pool card gets at most one row of air between its sections.

## 2.15.0

### Features

- Gemini 4 Argon: Google gives some Pro accounts a weekly Argon pool of their own. agy-swap now reads it, keeps it apart from the Gemini pool, and shows it in `list`, `limits`, its own TUI gauge panel and a new Argon column in the quota overview. `--family argon` (in `next`, `recommend`, `limit --group`, profiles and the policy setting) picks accounts by Argon quota; on an account without one (Ultra counts Argon against the Gemini pool), it reads the Gemini pool.
- A used-up Argon pool does not bench an account: the status word, plain `next` and `recommend` still judge the shared Gemini and Claude/GPT pools.
- Quota pools and limit windows that Google adds later (for example a daily or monthly limit) are kept and listed instead of being dropped.
- `AGY_SWAP_USER_AGENT` overrides the client string sent to Google, for the case where a future Antigravity release changes which pools Google reports.

### Fixes

- The Gemini weekly limit was missing for many accounts (#50): Google only reports the Gemini and Argon pools to a recent Antigravity client, and agy-swap now identifies as one.
- TUI: with three pools side by side, the third panel was not drawn; panels now sit two to a row.
- The Gemini quota read from the model list (when Google's summary leaves Gemini out) no longer takes the Argon models' quota.

## 2.14.0

### Features

- An account that Google wants verified before Antigravity can use it now shows `VERIFY`, in the TUI and in `list`, instead of staying pending. The state is saved with the account and clears after a successful refresh.
- `w` in the TUI and the new `agy-swap verify <account>` command open Google's verification page in the system browser, so there is no long link to copy. The CLI also prints the link on a line of its own. Only `https` pages on google.com are opened.
- `add` checks the new account once after saving it. When Google wants it verified, it says so, prints the link and offers to open it.

### Fixes

- TUI: after adding an account, the quota refreshes at once.
- TUI: an account that needs verification no longer says "Needs re-auth" or suggests `agy-swap add`, which did not help.
- `AGY_SWAP_QUOTA_DEBUG=1` describes Google's account check (field names, reason codes and link hosts only).

### Security

- Builds require Go 1.27.3, which fixes GO-2026-6809 (crypto/x509 now distrusts compromised intermediate certificates). `go.mod` declares `go 1.27.3`, so `go install` uses it too.

## 2.13.1

### Fixes

- TUI: each limit bar in the big gauge panels is one row again. Two rows read as two separate bars in terminals that leave a gap between lines.
- TUI: the selected account row is tinted the same gray in a truecolor terminal as in a 256-color one and on the website, instead of a brown that almost disappeared into the background.

## 2.13.0

### Features

- TUI: the dashboard is rebuilt around the two quota pools. Each account shows a Gemini and a Claude/GPT meter with a status word (READY, LOW, GEMINI ONLY, CLAUDE, GPT ONLY, LIMITED, NO TOKEN, ATTENTION), and the detail side draws one gauge per pool with big digits, a bar and the reset time. Accounts that need attention are grouped under their own divider, and a NO TOKEN row names the fix (`agy-swap add`).
- TUI: the dashboard uses the whole window. Digits grow up to twice their size, bars get thicker, the account list gets wider with longer bars, and on small windows the gauges degrade step by step to plain limit lines (down to 28 by 12).
- TUI: resize the accounts list against the detail panel by dragging the divider with the mouse or with `[` and `]` (`=` resets). Clicking an account selects it.
- TUI: `AGY_SWAP_ASCII=1` draws the dashboard with ASCII characters only. It is chosen automatically on a Linux console, a dumb terminal or a non-UTF-8 locale; `AGY_SWAP_ASCII=0` turns it off.
- TUI: every screen shows its own key hints, the welcome and help screens open with the logo and credit, and warnings are shown in yellow instead of as errors.

### Fixes

- TUI: the account list is no longer repeated under the gauges, and the divider runs down to the status line on tall windows.

## 2.12.2

### Fixes

- Quota: Gemini quota shows again. Google's quota summary can leave the Gemini group out while the model list still carries the Gemini quota, so agy-swap now reads it from the model list when the summary has none. Gemini limits there do not say whether they are weekly or 5-hour, so a reset within five hours is shown as the 5-hour limit and a later reset as weekly. Refs #50.
- Quota: a limit that Google marks disabled (for example the 5-hour limit while the weekly limit is used up) is no longer drawn as 100% remaining. Refs #55.

### Development

- `AGY_SWAP_QUOTA_DEBUG=1` prints, per account, which quota buckets were kept or skipped and why, the field names of Google's quota summary, and the quota of each model in the model list (percentages and reset times only). It is off by default.

## 2.12.1

### Site

- The pinned terminal on the home page now uses a 63-column frame on wide screens, so it fills its stage instead of leaving empty bands on both sides. It still lists every account. Phones keep the narrower frames.
- The command-line tool is unchanged; the version moves in step with the site.

## 2.12.0

### Site

- The website is redesigned as a flat operator deck. The headline now says what agy-swap does (switch Google Antigravity accounts from the terminal), a pinned terminal follows three scroll steps (accounts, quota, switch), and the page adds a before/after comparison, a legend for the terminal marks, every command grouped by job, direct answers on where tokens are stored, and an install section with all three install paths. English, Thai, Japanese and Chinese stay in step, and `install.html` shares the same components.
- Removed the WebGL scene, smooth-scroll library and decorative layers (gradient text, orbs, dot grid, tilted cards). The main script is about 76 kB.
- The command-line tool is unchanged in this release; the version moves in step with the site.

## 2.11.11

### Fixes

- Credentials: synchronize `~/.gemini/jetski-standalone-oauth-token` alongside `~/.gemini/antigravity-cli/antigravity-oauth-token`, `~/.gemini/oauth_creds.json` and `~/.gemini/google_accounts.json`. Session detection falls back to the standalone token when the primary CLI token is absent or unreadable, and account switches, logouts and login rollbacks update or restore both token files atomically. Refs #48 (reported in #41).

### Development

- `make release-check` now runs `make install` so the local `-dev` binary is installed to `~/.local/bin/agy-swap` before the review gate, and `releasetool bump` updates the release `BuildID` test fixture alongside `Version`.

## 2.11.10

### Fixes

- List: quota pools use compact `Weekly` and `5-Hour` labels with aligned percentages. Reset countdowns now include the local day, date, time and UTC offset; expired snapshots retain their timestamp beside `refresh due`. Saved account order, switch indices, quota colors and the TUI are unchanged. Refs #45.
- Version: CLI and TUI show the stable version without a parenthesized build label; local development builds use the existing `-dev` suffix.

### Development

- Release checks run the Site's configured test script, matching its Node test runner and file isolation.

## 2.11.9

### Fixes

- Login: `agy-swap add` and `a` in the TUI no longer freeze while `agy` asks for input or changes terminal settings. On macOS and Linux, `agy` now owns the terminal while it runs, and agy-swap takes the terminal back as soon as it exits, so the TUI resumes normally after a login. Without a controlling terminal, and on Windows, nothing changes. Reported in #41.

## 2.11.8

### Fixes

- Next: `agy-swap next` (and `n` in the TUI) no longer "rotates" to the account that is already active under the `balanced` policy. It now leaves the active account whenever another account is eligible, and `balanced` picks the eligible account with the most quota. With a single eligible account the behavior is unchanged.

## 2.11.7

### Fixes

- Limits: `limit set` and cooldown parsing reject durations above the 7-day ceiling in every syntax. Oversized values previously overflowed and were accepted as short or negative cooldowns (for example `9223372036854775807` became -1 minute and `213503982336d` became 33 hours).
- Update: for Homebrew installations, `agy-swap update` now confirms that the linked binary reports the new version. When the tap has not refreshed yet, it runs `brew update` once and retries; it no longer reports a successful update that did not happen.

### Site

- The saved or system theme is applied before first paint, so light-theme visitors no longer see a dark flash; without a saved choice the page follows OS theme changes.
- Unknown addresses return a real 404 page instead of the homepage, and `/install` opens the install page.

## 2.11.6

### Fixes

- Install: `go.mod` now declares `go 1.27.2`. `go install github.com/aklkbqx/agy-swap/v2/cmd/agy-swap@latest` applies the go directive (not the toolchain line), so builds from source now use a toolchain with the v2.11.5 standard-library security fixes; with the default `GOTOOLCHAIN=auto` an older go command downloads it. Source builds require Go 1.27.2 or later.
- Release tooling reads the release floor from the newer of the go directive and an optional toolchain line.

### Tests

- End-to-end tests for `switch` (index, email, alias, unknown and ambiguous targets, failed writes keeping the previous session), `remove` (confirmation and vault cleanup), `status`, `list`, `logout` and `add --token -` (verified identity, mismatch and empty input). These commands previously had no coverage.

### Site

- The install page states the Go 1.27.2 requirement in every locale, guarded by a test against `go.mod`. The lazy desktop-only 3D scene chunk has an explicit, tested size limit instead of a recurring build warning.

## 2.11.5

### Security

- Build with Go 1.27.2. The module now declares `toolchain go1.27.2`, which fixes nine standard-library vulnerabilities reachable from the HTTPS client (GO-2026-6603, GO-2026-6605, GO-2026-6607, GO-2026-6608, GO-2026-6610, GO-2026-6611, GO-2026-6612, GO-2026-6613, GO-2026-6617). v2.11.4 executables were built with Go 1.27.0.
- Update `golang.org/x/sys` to v0.49.0 and `golang.org/x/term` to v0.47.0.

### Fixes

- Install: `go install` uses the v2 module path, `go install github.com/aklkbqx/agy-swap/v2/cmd/agy-swap@latest`. The previous unsuffixed path can only resolve v1 versions and installed v1.8.2.
- Release: assets are built only from a clean, annotated `vX.Y.Z` tag with a toolchain at or above the module floor, after govulncheck passes. Every asset's Go build information must record the v2 module path, the exact tag and a patched Go version.
- Development: `make qa` runs golangci-lint (installed, or a pinned version through `go run`); `make vuln` runs govulncheck.

## 2.11.4

### Fixes

- Windows: use ASCII installer output so saved UTF-8 scripts run directly under Windows PowerShell 5.1 without an encoding workaround. Require exact version tokens and a successful binary self-test before replacement. Preserve checksum verification, backup and cleanup behavior; add native installation and rejection regressions.
- Docs: reconcile Issue #4 closure, native v2.11.3 CLI/TUI verification and the active Windows upgrade through current checkpoints and dated historical follow-ups.

## 2.11.3

### Maintenance

- Publish GitHub contributor guidance and product documentation, with Issues/Milestones, resumable checkpoints, reviewed plans and delivery evidence.
- Curate source-linked project knowledge, decisions and historical proposals, including the real logo and v2.11.2 workstream records.
- Add a local read-only release-history helper covering all observed tags/Releases, with pagination, immutable-history validation, private-data exclusion and regression tests.
- Record every historical version without inventing missing Releases or extending security support beyond latest stable.

## 2.11.2

- Windows: prepare compact active-session JSON before switching, preserve refreshed identity and provider fields, reject oversized Credential Manager payloads before writes, and restore exact previous credentials after OAuth-file failures.
- Release: asset builds generate a local Homebrew formula; tap commits and pushes require explicit `make publish-homebrew-tap`. Publication checks the actual remote tip and refuses dirty/diverged taps, unrelated unpublished commits, and invalid or duplicate checksums.
- Tests: make website TUI story snapshots independent of inherited terminal color capabilities while keeping production truecolor support.
- Docs and site: correct active-session versus saved-vault behavior, Doctor's storage/recovery effects in all four locales, local-only AGY Live instructions, and latest-stable-only security support with accurate network use.
- Installers: the default install commands now point at a release only after its downloads are published.

## 2.11.1

- Installers & updater: detect Homebrew-managed installations, delegate to `brew upgrade`, and clean up shadowing binaries at `~/.local/bin/agy-swap`.
- Installers: default standalone updates to the existing installed binary location instead of forcing `~/.local/bin`.
- Site: redirect `/install.sh` and `/install.ps1` to canonical GitHub sources and update website commands to use domain routes.
- Release: automate Homebrew tap formula synchronization during asset build.

## 2.11.0

- TUI: partitioned accounts into `READY` and `ATTENTION REQUIRED` sections with warning marker (`⚠`), token health status override, and repair guidance in account detail.
- TUI: eliminated stacked duplicate rule under table header when account groups are active, opening sections directly with the `── READY ──` divider.
- TUI: interactive split resizing: drag the vertical divider (`│`) with mouse in real time, double-click divider to reset, and navigate accounts via mouse wheel.
- TUI: discoverable split controls with `+`, `-`, `[`, `]`, `alt-left`, `alt-right`, and footer keycaps indicator `[[]/[]] Resize` in wide layout.
- TUI: 0ms vault token check on startup to partition missing vault credentials without waiting for background network quota refresh.
- TUI: wider default left accounts table proportion (46%, min 48 columns) preventing quota meter truncation on standard viewports.

## 2.10.0

- TUI: unified operator deck redesign with TrueColor palette engine, rounded container borders (`╭─╮`, `╰─╯`), brand pill header, active capsule, and pill keycaps footer.
- TUI: precision Unicode fractional quota meters (`█ ▉ ▊ ▋ ▌ ▍ ▎ ▏`) with clear track and reset countdown.
- TUI: modern chevron cursor (`❯`) for account selection across stacked and wide views.
- TUI: header displays dev build indicator (`v2.10.0-dev`) when running from local dev installation.

## 2.9.1

- Docs and site: saved account tokens are described as they are stored, in `vault.json` (`0600`, not encrypted), with `AGY_SWAP_VAULT=keychain` for the OS credential store. SECURITY.md no longer claims an encrypted fallback.
- CLI: `doctor` reports where saved tokens are stored; messages, the palette, the help screen, and the first-run note say "the vault" instead of "the OS vault".
- Internal: `internal/app` uses `internal/config` for paths and version checks; unused release-client code is removed.
- Site: the live arc draws as a line with a little sparkle over a faint guide, and the session ring appears only on the switch beat.
- AGY Live (local): the browser terminal shrinks to the TUI's 28x12 minimum.
- Backups: encrypted export reports an encoding error instead of writing empty output.
- Internal: golangci-lint now checks the whole codebase with no baseline; dead helpers are removed.

## 2.9.0

- AGY Live, the interactive terminal demo, now runs only on your own machine with `make live`.
- Site: the story, commands, and install band follow one scroll clock, with an arc drawn down the margin on every device and a particle arc in 3D on capable desktops. Wheel scrolling is smoothed while touch and reduced motion stay native.
- Site: one floating glass capsule serves as the navbar on both pages. Cards, panels, dropdowns, and buttons share one radius scale and one set of glass tokens. Buttons use a soft orange gradient with white text, and a quiet backdrop fills the empty background. The AU/BU/GU account coins are gone.
- Site: the dev server picks a free port instead of pinning 5173.
- TUI: narrow quota views keep the reset window (`43% · 2d 4h`) and show account health before the email.
- Site: the browser tab title follows the selected language.
- Docs: a shorter README, plus CONTRIBUTING, SECURITY, CODE_OF_CONDUCT, architecture, and development guides.
- Internal: atomic writes, file locks, and the release-check client moved into `internal/store`, `internal/client`, and `internal/config`. Behavior is unchanged.
- Keep local working instructions, planning documents, worktrees, and environment files out of Git while allowing environment examples.
- Stop tracking the previously committed internal implementation plan.
- Site: story terminals size to the drawn screen, so the hero has no empty strip and the pinned terminal keeps its right border.

## 2.8.8

- TUI: toasts and dialogs keep the frame's side borders instead of blanking whole rows; the success toast sits above the status rule.
- TUI: the quota view labels the selected account once instead of repeating its email above the detail block.
- Site: "How it works" pins one terminal while its three steps scroll past, with a progress rule on the current step. Small or short screens keep each step's frame inline.
- Site: removed decorative filler: the gradient route line, hero glow, gradient headline text, and uppercase eyebrow labels. The independence note moved into the hero footnote.
- Site: the feature list now covers the credential vault, rollback-protected switching, `doctor`, and backups instead of repeating the story. Install uses the same heading-and-content layout, with first-run commands shown as code.
- Site: the AGY Live status dot follows the connection state; terminal key labels, footer copy, and install link text are translated in every language; Thai, Japanese, and Chinese quota and account terms are consistent.
- Site: fixed the skip link peeking out at the top edge, the wordmark using an unloaded font, the install page's smaller wordmark, and low-contrast selected dropdown text in light theme.

## 2.8.7

- Use one accessible dropdown component for the navbar language menu and the system picker on both install surfaces.

## 2.8.6

- Render the hero and three account-flow scenes in the same xterm emulator as AGY Live, using frames produced by the Go TUI instead of HTML/CSS terminal facsimiles.
- Give desktop scenes the native wide two-pane layout, retain native tablet and mobile layouts, and keep the terminal frame fully visible at each size.

## 2.8.5

- Align the full install notes header and page sections with the landing page's 1536px container and responsive gutters. Keep install command content at the same readable width on both pages.
- Refresh the native TUI story frames and social preview for this release version.

## 2.8.4

- Replace the handmade hero preview and three story illustrations with responsive snapshots from the actual Go TUI renderer: account list, quota view, and a completed account switch.
- Keep the snapshots in sync with the release version and native demo data through a deterministic Go fixture test. Add a narrower native layout for 320px screens and refresh the social preview.

## 2.8.3

- Replace the decorative account-card image in the homepage hero with a terminal-style account and quota preview using the demo's sample account values.
- Keep the interactive Go TUI in AGY Live, remove the unused hero image, and refresh the social preview to show the terminal.

## 2.8.2

- Self-host Manrope for Latin text, Noto Sans Thai for Thai text, and JetBrains Mono for technical labels and commands; retain system CJK fallbacks.
- Refine the hero and install heading rhythm for Thai and Japanese, keep the narrowest mobile header within the viewport, and update the social preview to match the new type.

## 2.8.1

- Give the account artwork more vertical space on narrow screens so the privacy note remains clear and unobstructed.

## 2.8.0

- Give Google Antigravity a distinct place in the homepage headline while keeping agy-swap's orange action color and independent-product attribution.
- Connect the hero, account, quota-refresh, switching, live demo, and install sections with a scroll-drawn signal path. Keep the route static and subdued when reduced motion is preferred.
- Move the hero explanation and actions beside the headline, add localized account-to-session chapters, and refresh the social preview for the new layout.

## 2.7.0

- Open AGY Live automatically when its section approaches the viewport. Keep the real, isolated Go TUI visible from the first render, with a retry action if the demo gateway is unavailable.
- Replace the standalone install notes markup with a Vite page that shares the site's language, theme, platform picker, and copyable install commands.
- Add a custom agy-swap wordmark, favicon, and account-switch artwork. Give each homepage scene its own restrained two-depth scroll motion, with a static reduced-motion experience.
- Use a warm white primary action in the dark theme and refine the homepage copy and visual hierarchy around the actual account-switch workflow.

## 2.6.1

- Replace the outdated social preview that showed the removed account picker with the current panorama headline and account artwork. Update the homepage and install page image metadata and dimensions.

## 2.6.0

- Run the actual Go TUI in the browser against isolated, disposable demo accounts. Native keys and mobile key buttons switch the sample session; blocked system actions stay inside the demo.
- Replace the browser-side account picker and generated terminal fixtures with a private WebSocket/PTy gateway and lazy terminal renderer.
- Add layered 2D scroll artwork, retain the typing headline, and update the responsive copy and deployment runbook.

## 2.5.1

Use Vite's default localhost binding for site development so another server bound to localhost cannot take precedence over agy-swap on the same port.

## 2.5.0

Make the website demo a direct, clickable 2D account switcher. Visitors can select a sample account, inspect Accounts or Quota, and switch the simulated local session; the terminal remains available for keyboard exploration. Remove the 3D model, textures, and repeated eyebrow labels. Add a reduced-motion-aware typing title, restrained parallax with generated account/session artwork, and an updated social preview. Review the page against product-specific anti-slop criteria and verify desktop, mobile, and Thai layouts.

## 2.4.1

Fix the guided website demo so the terminal visibly updates to the selected
account after the sample switch. The demo now loads the full dashboard fixture
before applying the switch, including when visitors jump directly to step 3.

## 2.4.0

This release makes the website easier to understand and use on a first visit.

- Explain the account-health and local-session workflow in the hero, search metadata, README, and install notes.
- Add a three-step first-run path from installation to the first account switch.
- Replace the long scroll-driven showcase with three named demo steps and a readable mobile preview. Keep the 3D terminal as an optional desktop view.
- Show one install command at a time for the selected operating system and move advanced methods into troubleshooting.
- Align English, Thai, Japanese, and Chinese interface copy with quota snapshots and explicit refresh behavior.

## 2.3.3

This patch keeps the agy CLI from asking for the macOS login password on every launch.

- Publish the shared `gemini` / `antigravity` session item with `/usr/bin/security add-generic-password -U -A`, the same code identity the agy CLI uses to read it.
- Update that item in place. A delete followed by a create drops Always Allow on the next launch.
- Leave the agy-swap account vault on the in-process Keychain path. That vault is a different item and stays with the agy-swap binary.

## 2.3.2

This patch keeps saved account tokens when the vault file is shared by two processes, when it is corrupt, or when a quota refresh fails.

- Serialize `vault.json` with a cross-process file lock and replace it through the existing atomic write path, including on Windows.
- Refuse to rewrite a vault file that cannot be parsed, so one save cannot erase the other accounts.
- Delete a replaced vault entry only after `accounts.json` has been saved. A failed copy or a failed save leaves the previous secret in place.
- Keep the last quota snapshot when `agy-swap next` cannot refresh an account, so a fresh cache can still be selected.
- Store the refreshed token hash and a non-secret access expiry with the account. The detail pane shows that expiry without reading the vault on every frame.
- Reject a refreshed token whose email does not match the account before the account record is changed.
- Pause the TUI key reader before a suspended login command takes stdin, and leave unread input in the terminal buffer.

## 2.3.1

This patch release permanently eliminates repeated macOS Keychain authorization prompts, cascades of permission dialogs on launch, and orphaned keychain items.

- **Deterministic Secret Refs**: Switched account secret references from randomized nonce strings (`account:<email>:<nonce>`) to stable deterministic refs (`account:<email>`), preserving access authorization across token refreshes and account updates.
- **In-Memory Token Hashing**: Added SHA-256 token hashing (`token_hash`) for active account identification in memory, completely eliminating the startup loop over all managed accounts.
- **Secure File Vault (`0600`) & Hybrid Vault**: Added `fileAccountVault` (`~/.gemini/agy-swap/vault.json` with strict `0600` permissions) and hybrid vault fallback for a 100% zero-prompt experience on macOS matching Antigravity and GitHub CLI standards.
- **Keychain Orphan Cleaner**: Added automatic detection and cleanup of obsolete orphaned keychain items left behind by previous versions in macOS `login.keychain-db`.


## 2.3.0

This minor release introduces interactive split resizing for wide TUI displays, persistent layout preferences, and dynamic account table column expansion.

- Interactive split resizing via keyboard (`[` / `]` or `<` / `>` for fine step, `{` / `}` for large step, and `=` to reset).
- Command Palette actions for widening, narrowing, and resetting the pane split.
- Layout split preference persisted in `settings.json` under `ui.split_offset` and configurable via CLI (`agy-swap config set ui.split_offset <val>`).
- Dynamic account column widths with increased health column cap (up to 32 characters) to prevent text truncation on wider displays.

## 2.2.1

This patch release fixes macOS Keychain secret retrieval and deletion by performing all operations in-process through Security.framework instead of external CLI calls, eliminating repeated OS authorization prompts, and adds automated single-command version bumping.

- Read and delete macOS Keychain secrets directly via Security.framework in-process to align code identity and partition lists with writes.
- Prevent recurring system permission prompts on Darwin caused by `/usr/bin/security` partition list mismatches.
- Add opt-in Keychain probe test for real keychain round-trip verification.
- Add automated single-command version bumping (`make bump` and `scripts/bump-version.sh`) across all code, documentation, and fixture surfaces.
- Add `make install` to compile and install directly into active local CLI path.

## 2.2.0

This minor release adds working account policies, reserve accounts, and directory
binding actions while fixing account storage, backup recovery, quota selection,
and browser demo reliability.

- Detect concurrent account creation and stale account/settings writes. Serialize
  history changes and recover interrupted account/settings imports together.
- Share backup validation across CLI and TUI. Reject malformed encrypted data and
  invalid settings before import; preserve credentials during metadata merges.
  New encrypted backups use PBKDF2-SHA256 and AES-GCM; legacy backups remain readable.
- Combine manual, log, and API cooldowns. Require fresh, known available quota for
  automatic selection. Implement sticky, balanced, and round-robin policies,
  profile reserves, notification thresholds, and prompt/recommend/auto bindings.
- Verify new account identity through Google userinfo, persist refreshed OAuth
  credentials even when quota retrieval fails, repair session files on switching,
  and record successful switches. Restore prior sessions when login fails.
- Write macOS credentials through Security.framework without secret process
  arguments. Report plaintext fallback when the OS vault is unavailable.
- Correct family quota metrics, unknown statusline values, refresh behavior,
  child exit codes, and concurrent log attribution. JSON errors exit nonzero.
- Preserve UTF-8 input and letter case in forms; fix Tab and Shift-Tab navigation.
- Verify release asset contents against checksums, prevent unintended downgrades,
  test downloaded binaries before installation, and roll back failed replacement.
- Preserve manual demo navigation during scrolling and ignore stale async loads.
  Pack 51,114 renderer fixtures into shared rows/frames and fit the 3D terminal on
  mobile screens. Update all four site translations and storage claims.

Existing account files and legacy encrypted backups remain supported. Automatic
selection now fails when no account has verified fresh capacity; use an explicit
`switch ACCOUNT` when intentionally overriding that safeguard. OS credential vault
failure can leave tokens in local plaintext files with restricted permissions;
Antigravity's own session files also contain credentials. Backups with secrets
must be encrypted. Older vault entries are retained for backup recovery.
