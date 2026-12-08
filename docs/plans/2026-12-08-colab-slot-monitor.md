# Native Google Colab Slot & GPU Monitor (`agy-swap colab`)

- **Date**: 2026-12-08
- **Branch**: `feat/colab-slot-monitor`
- **Status**: `VERIFIED`
- **Module**: `github.com/aklkbqx/agy-swap/v3/internal/colab` + `internal/app` wiring

## Problem & Motivation

Users managing multiple Google accounts with `agy-swap` often also isolate Google Colab CLI credentials across a default slot (`~/.config/colab-cli/`) and per-account slots (`~/.config/colab-cli-accounts/<slot>/`) to run GPU workloads (`A100`, `G4`, `L4`, `T4`). Currently `agy-swap` has no visibility into which account maps to which local Colab slot, which GPU each slot has rented, its compute-unit balance/burn rate, or passive GPU utilization/VRAM load.

## Design Goals & Constraints

1. **Zero Extra Dependencies**: Pure Go standard library (`go.mod` / `go.sum` untouched).
2. **Cross-Platform**: Linux, macOS, and Windows via `os.UserHomeDir()` + `filepath.Join`; Unix `0700`/`0600` mode audits gated on `runtime.GOOS != "windows"`.
3. **Strictly Read-Only & Secret-Zero**:
   - Never reads `adc.json`, `.oauth_pending.json`, or `vault.json` contents (`os.Stat` only).
   - Never stores, logs, or serializes JWT `token` or secret keys (`ScrubSecrets` + explicit projection).
   - `--live` probes allow ONLY `whoami`, `sessions`, `usage` and isolate `colab sessions` with an ephemeral temp `--config` directory so upstream `google-colab-cli` stale-session pruning can never mutate real `sessions.json` files.
   - Never runs `colab exec`, `stop`, `restart-kernel`, `new`, `rm`, `upload`, or `status` on any Colab VM.
4. **Passive Zero-Touch GPU Load Telemetry**: Tail-reads `~/.config/colab-cli/history/<session>.jsonl` (progressive `256 KiB -> 1 MiB -> 4 MiB` backward scan, bounded code prefix scan to prevent regex backtracking) and optional ledger `keepalive_log` to extract `nvidia-smi` GPU utilization, VRAM used/total, temperature, power, model name, and latest activity.
5. **Non-Breaking CLI Integration**:
   - New extended command: `agy-swap colab [status|watch|doctor]` (`--live`, `--json`, `--jsonl`, `--once`, `--interval`, `--live-interval`, `--events-only`, `--slot`, `--account`, `--verbose` / `-v`, `--width`, `--no-color`).
   - Opt-in statusline badge: `agy-swap statusline render --colab` (default output unchanged).
   - Optional zero-default `AppSettings.Colab` config keys (`colab.accounts_dir`, `colab.ledger_path`, `colab.fallback_proxy`, `colab.live_timeout_seconds`, `colab.stale_after_seconds`).
   - Adaptive OLED Bullet-Chart Grid TUI (`60..240` columns, dynamic terminal resize in `watch`, nominal Colab VRAM fallback for partial `nvidia-smi` logs, 16-color and `--no-color` fallback) and canonical `sessions` vs legacy `instances` ledger deduplication.
   - Leaves existing `list`, `status`, `doctor`, and default `config show` outputs untouched.

## Verification Gates

- `gofmt -l cmd internal` empty
- `go vet ./...` clean
- `golangci-lint run ./...` clean (including `govet shadow`, `errcheck`, `gocritic`, `revive`)
- `go test -race ./internal/colab ./internal/app` green
- Cross-compile check for `linux/amd64`, `darwin/arm64`, `windows/amd64`
- `./scripts/tui-smoke.sh ./agy-swap` green
