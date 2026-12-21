package app

import (
	"context"
	"fmt"
	"io"
)

func writeSwitchTabLine(w io.Writer, pid int, project, turnState, autoSwapState, waitReason, label, reason string) {
	if w == nil {
		return
	}
	proj := firstString(project, "-")
	extra := ""
	if reason != "" {
		extra = " (" + reason + ")"
	}
	fmt.Fprintf(w, "  pid=%-6d  %-18s  turn=%-12s  autoswap=%-16s  → %s%s\n",
		pid, proj, turnState, formatAutoSwapTag(autoSwapState, waitReason), label, extra)
}

func (a *Application) renderSwitchDryRun(res switchResult) {
	fmt.Fprintf(a.Out, "[dry-run] No changes will be made.\n")
	fmt.Fprintf(a.Out, "Account   : %s → %s (scope=%s, reload=%s)\n", firstString(res.From, "<none>"), res.To, res.Scope, firstString(res.ReloadMode, "default"))
	if len(res.Tabs) > 0 {
		fmt.Fprintf(a.Out, "Tabs (%d):\n", len(res.Tabs))
		for _, tab := range res.Tabs {
			writeSwitchTabLine(a.Out, tab.PID, tab.Project, tab.TurnState, tab.AutoSwapState, tab.WaitReason, tab.Outcome, tab.Reason)
		}
	}
	if res.QuotaSummary != "" {
		fmt.Fprintf(a.Out, "Quota     : %s\n", res.QuotaSummary)
	}
}

func (a *Application) confirmActiveSwitchTabs(ctx context.Context, tabs []switchTabPlan) bool {
	activeCount := countActiveWorkingTabs(tabs)
	if activeCount == 0 {
		return true
	}
	fmt.Fprintf(a.Err, "%s⚠ Active supervised session(s) (%d):%s\n", a.p.Yellow, activeCount, a.p.Reset)
	for _, tab := range tabs {
		if tab.Eligible && tab.PlannedAction != "unchanged" && (tab.TurnState != "idle" || tab.HasSubagents) {
			writeSwitchTabLine(a.Err, tab.PID, tab.Project, tab.TurnState, tab.AutoSwapState, tab.WaitReason, tab.PlannedAction, tab.SkipReason)
		}
	}
	if !a.stdinTTY {
		fmt.Fprintf(a.Err, "%sRefusing to switch active session(s) in non-interactive mode (use --force or --all-idle).%s\n", a.p.Red, a.p.Reset)
		return false
	}
	answer, readErr := a.readLine(ctx, fmt.Sprintf("Queue/affect %d active session(s)? [y/N]: ", activeCount))
	if readErr != nil {
		fmt.Fprintln(a.Out, "Cancelled.")
		return false
	}
	yes, ok := parseYesNo(answer, false)
	if !ok || !yes {
		fmt.Fprintln(a.Out, "Cancelled.")
		return false
	}
	return true
}

func (a *Application) renderSwitchResult(plan switchPlan, res switchResult) {
	if plan.ApplyDisk {
		fmt.Fprintf(a.Out, "%s✓ Successfully switched to %s.%s\n", a.p.Green, res.To, a.p.Reset)
	}
	fmt.Fprintf(a.Out, "Account   : %s → %s (scope=%s)\n", firstString(res.From, "<none>"), res.To, res.Scope)
	if len(res.Tabs) > 0 {
		fmt.Fprintf(a.Out, "Tabs (%d, scope=%s):\n", len(res.Tabs), res.Scope)
		for _, tab := range res.Tabs {
			writeSwitchTabLine(a.Out, tab.PID, tab.Project, tab.TurnState, tab.AutoSwapState, tab.WaitReason, tab.Outcome, tab.Reason)
		}
	}
	if res.QuotaSummary != "" {
		fmt.Fprintf(a.Out, "Quota     : %s\n", res.QuotaSummary)
	}
	if plan.VerifyWarning != "" || len(res.Warnings) > 0 {
		if _, verify := accountEligibility(plan.account); verify {
			fmt.Fprintf(a.Out, "%s⚠ %s needs Google verification before Antigravity can use it. Run 'agy-swap verify %s'.%s\n", a.p.Yellow, res.To, res.To, a.p.Reset)
		}
	}
}

func (a *Application) printSwitchUsage(w io.Writer) {
	fmt.Fprintln(w, `usage: agy-swap switch|sw [ACCOUNT] [flags]

Switch the active Google account on disk and optionally notify live supervised
agy CLI sessions. All legacy flags (--switch, --switch-to, --restart-ide,
--no-restart-ide) remain supported.

flags:
  --all-idle          Switch disk and idle supervised sessions (CLI default)
  --all               Switch disk and notify all eligible supervised sessions
                      (busy sessions queue at turn boundary unless --force)
  --disk-only         Switch disk credentials and IDE hub only (--json default)
  --pid PID           Target one live supervised session PID
  --dry-run           Preview account change and tab actions without mutating
  --no-reload         Alias for --no-restart-ide
  --no-restart-ide    Skip IDE hub reload
  --restart-ide       Restart Antigravity IDE after switching
  --force             Skip active-session confirmation and force busy switch
  --refresh           Fetch live quota after switching (default uses cache)
  --json              Emit structured JSON (preserves existing keys)
  -h, --help          Show this help`)
}
