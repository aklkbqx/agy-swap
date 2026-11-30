## Design Context

### Users

Operators who manage several Google Antigravity accounts from a terminal. The
primary job is to identify account health quickly, switch the active session,
and recover from quota or token problems without leaving the TUI.

### Brand Personality

Focused, technical, and dependable. The interface should feel like an
operator console: calm under pressure, information-dense, and explicit about
state.

### Aesthetic Direction

Layered Obsidian dark terminal-first operator console with Cobalt (`#5B9BFF`) as the primary focus and action anchor, Sage (`#779C89`) for healthy quota, Amber (`#BFA373`) for low reserve, and Coral (`#BD7E7A`) for depleted/verification states. Horizontal bands, typography hierarchy, and a draggable section hairline carry structure without heavy box frames. ASCII-safe stand-ins preserve exact cell alignment when Unicode block or box glyphs are unavailable, and motion defaults to 0fps idle with brief user-triggered transitions.

### Design Principles

- Make account identity, selection, active session, and quota reserve readable in one scan.
- Use fixed tabular columns and measured terminal widths across all five locales (`EN`, `TH`, `JA`, `KO`, `ZH`).
- Reserve color for state and action, never decoration, with complete no-color and ASCII fallbacks.
- Keep idle terminals at 0fps and coalesce differential PTY writes so slow panes stay responsive.
- Keep destructive actions explicit in centered confirmation dialogs and preserve keyboard-first navigation alongside full mouse support.

### Dashboard Model (Horizon v7)

- **Shared & Extended Pools:** Accounts track shared Gemini and Claude/GPT pools (5-hour and weekly windows) plus optional weekly Argon capacity on Pro plans. Thresholds are consistent across TUI and CLI: above 30% Sage, 30% or below Amber, 10% or below Coral, and 0% depleted with time until reset (`Back in ...`).
- **Frame & Surfaces:** Content caps at 112 columns centered in wider terminals. Obsidian surfaces step subtly without hard borders: canvas (`#080A0F`), masthead/footer bar (`#0C0F16`), Telemetry Bay & overlay panel (`#0D1017`), command well (`#121620`), selection fill (`#141F33`), and hairline borders (`#1C2230` / `#2A3347`), mapping cleanly to 256-color palettes when truecolor is absent.
- **Masthead & Language Switcher (`L`):** Displays the two-row Switchtrack mark (`agy/swap`), version, centered view tabs (`Accounts`, `Profiles`, `History`, `Settings`, `Doctor`) with a Cobalt underline, active account/sync status, and interactive `[L:XX]` language pill. Pressing `L` opens the live-preview Language Switcher (`English`, `ไทย`, `日本語`, `한국어`, `中文`), persisting `ui.language` in `settings.json` on Enter and reverting on Esc (`l` remains Logout).
- **Relay Strip & Telemetry Bay:** Desktop panes (`>= 72` cols) show the selected account index, tier badge, and auto-swap relay candidate above a side-by-side Dual/Tri-Pool Telemetry Bay featuring 3-row box-drawn slim numerals (`╭─╮`), continuous line meters (`━╸─`), reset countdowns, and bottom tick rulers. Below 72 cols (such as `50×24` tmux panes), the bay compacts automatically while preserving weekly/5-hour status.
- **Tabular Ledger & Attention Partition:** Single-line rows show Cobalt selection bar `▎`, status glyph (`●` active, `○` ready, `◇` syncing, `△` verify/warning, `×` limited, `·` pending), name, email, tier badge, Gemini and C/G line meters, soonest reset, and localized state. Accounts needing verification (`w`) or credentials sort under `ATTENTION REQUIRED`.
- **Doctor & Controls:** Doctor (`o`) presents a two-column summary of health checks alongside the runtime/interface contract (`[L]` language, `[M]` motion, fallback glyph legend). Footer surfaces show context status left, `[M]` motion state and `0fps idle` right, and Cobalt primary key chips (`Enter`, `^K`, `L`, `M`) alongside secondary hints.
- **Motion (`M`) & Pointer Model:** Terminals stay at 0fps when idle by default (`AGY_SWAP_AMBIENT=1` enables optional active-dot breathing). A manual refresh animates only Row 3's hairline with a soft Cobalt sweep while keeping body rows unchanged for minimal diff writes; `M` toggles subtle transitions (`ui.motion`) and persists to `settings.json`. Mouse clicks, wheel scrolling, hover highlights, tab switches, and vertical dragging of the section hairline all map 1:1 to keyboard equivalents.
- **Quotas & Resiliency:** Active and pooled quotas stay current across log-triggered updates and throttled background checks, while zero-width combining marks (such as Thai vowels/tones) and wide CJK glyphs preserve exact column widths across all frame buffers.
