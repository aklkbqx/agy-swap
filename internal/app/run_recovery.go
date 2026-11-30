package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// runNowSession is the fixed state of one `run now` invocation that the
// supervisor loop and its recovery steps share.
type runNowSession struct {
	opts           extendedOptions
	settings       AppSettings
	command        string
	execPath       string
	handoffMode    string
	cwd            string
	autoSwapActive bool
	interactiveTTY bool
	isAgyTarget    bool
	ui             *autoSwapTransitionUI
}

// runRecovery is what the next launch needs after a recovery.
type runRecovery struct {
	Args    []string
	History recoveryHistory
}

// resolveRunExecutable finds the command a run target names, falling back to
// the managed agy install when agy is not on PATH.
func (a *Application) resolveRunExecutable(settings AppSettings, target string) (command, path string, err error) {
	command, err = resolveRunTarget(settings, target)
	if err != nil {
		return "", "", err
	}
	path, err = exec.LookPath(command)
	if err != nil && (command == "agy" || command == "agy.exe" || target == "" || target == "agy") {
		if resolved := a.resolveAgyExecutable(); resolved != "" {
			path, err = resolved, nil
		}
	}
	if err != nil {
		return "", "", fmt.Errorf("%s is not available: %w (run 'agy-swap install-agy' to install Antigravity CLI)", command, err)
	}
	return command, path, nil
}

// prepareRunAccounts signs in the requested or bound account before launch.
// ok is false when the run must stop with code.
func (a *Application) prepareRunAccounts(ctx context.Context, opts extendedOptions, settings AppSettings) (code int, ok bool) {
	err := a.prepareRunAccount(ctx, opts.Account, settings)
	if err == nil && opts.Account == "" {
		err = a.prepareBoundRun(ctx, settings, opts.Profile)
	}
	if err == nil {
		return 0, true
	}
	if errors.Is(err, context.Canceled) && !opts.JSON {
		fmt.Fprintln(a.Out, "Cancelled.")
		return 1, false
	}
	return a.extendedError("run now", opts, err), false
}

// superviseRunNow launches the target and, under auto-swap, recovers each time
// the supervisor stops it on an error, until a session ends on its own or
// recovery gives up.
func (a *Application) superviseRunNow(ctx context.Context, s *runNowSession) int {
	currentArgs := append([]string(nil), s.opts.RunArgs...)
	var history recoveryHistory
	for attempt := 0; ; attempt++ {
		launchTime := autoSwapNow()
		var sessionEmail string
		if s.autoSwapActive {
			if accsBefore, loadErr := a.store.Load(false); loadErr == nil {
				sessionEmail = a.activeEmail(ctx, accsBefore, a.credentials.Current(ctx))
			}
		}

		childArgs, sessionLogPath, createdSessionLog := a.prepareSessionLog(s, currentArgs, attempt, launchTime)
		child := a.runManagedChild(ctx, s.execPath, childArgs, s.autoSwapActive, launchTime, sessionEmail, sessionLogPath)
		if createdSessionLog {
			if info, statErr := os.Stat(sessionLogPath); statErr == nil && info.Size() == 0 {
				_ = os.Remove(sessionLogPath)
			}
		}

		if !s.autoSwapActive || child.Trigger == "" || ctx.Err() != nil {
			a.reconcileActiveSession(context.Background())
			return a.finishRunExit(ctx, s.command, s.opts, child.WaitErr)
		}
		next, code, relaunch := a.recoverRunNow(ctx, s, child, history, sessionEmail, sessionLogPath, currentArgs)
		if !relaunch {
			return code
		}
		currentArgs, history = next.Args, next.History
	}
}

// prepareSessionLog picks the agy log file the supervisor watches for this
// launch, adding --log-file when the user did not pass one. created reports a
// file agy-swap made and should remove if agy never wrote to it.
func (a *Application) prepareSessionLog(s *runNowSession, args []string, attempt int, launchTime time.Time) (childArgs []string, logPath string, created bool) {
	childArgs = append([]string(nil), args...)
	if !s.autoSwapActive || !s.interactiveTTY || !s.isAgyTarget {
		return childArgs, "", false
	}
	if explicit, has := hasLogFileFlag(childArgs); has && explicit != "" {
		return childArgs, explicit, false
	}
	if !isRealAgyBinary(s.execPath) || strings.TrimSpace(a.paths.Home) == "" {
		return childArgs, "", false
	}
	logDir := filepath.Join(a.paths.Home, ".gemini", "antigravity-cli", "log")
	if os.MkdirAll(logDir, 0o700) != nil {
		return childArgs, "", false
	}
	logPath = filepath.Join(logDir, fmt.Sprintf("cli-swap-%d-%d-%d.log", os.Getpid(), attempt, launchTime.UnixNano()))
	return append([]string{"--log-file", logPath}, childArgs...), logPath, true
}

// recoverRunNow carries out the recovery step for a session the supervisor
// stopped: retry or refresh on the same account, switch to another, or halt.
// relaunch is false when the run ends with code instead.
func (a *Application) recoverRunNow(ctx context.Context, s *runNowSession, child runChildOutcome, prev recoveryHistory, sessionEmail, sessionLogPath string, currentArgs []string) (next runRecovery, code int, relaunch bool) {
	stop := func() (runRecovery, int, bool) {
		a.reconcileActiveSession(context.Background())
		return runRecovery{}, a.finishRunExit(ctx, s.command, s.opts, child.WaitErr), false
	}
	swapStart := time.Now()
	class := child.Class
	step := decideRecovery(class, prev, autoSwapNow())
	bannerFamily := ""
	if class == agyErrClassQuota || class == agyErrClassRateLimit {
		bannerFamily = child.Family
	}
	s.ui.Start(child.Trigger, bannerFamily)
	if step == recoveryHalt {
		s.ui.Skipped("halted", recoveryHaltReason(class))
		if _, exit, _ := stop(); exit != 0 {
			return runRecovery{}, exit, false
		}
		// agy can exit 0 after a graceful stop; the run still failed.
		return runRecovery{}, 1, false
	}

	convID := sessionConversationID(sessionLogPath, currentArgs, a.paths.Home, s.cwd)
	briefCh := a.startHandoffBrief(s, convID)

	accounts, loadErr := a.store.Load(true)
	if loadErr != nil {
		return stop()
	}
	if sessionEmail == "" {
		sessionEmail = a.activeEmail(ctx, accounts, a.credentials.Current(ctx))
	}
	if step == recoveryRefresh && !a.refreshSessionAccount(ctx, accounts, sessionEmail) {
		step = recoverySwitch
	}
	if step == recoveryRetry {
		// Upstream errors usually clear within seconds; give them that
		// before the same account starts the next request.
		autoSwapWaitSleep(ctx, recoveryRetryDelay)
		if ctx.Err() != nil {
			return stop()
		}
	}

	targetFamily := firstString(s.opts.Family, child.Family)
	targetEmail, adopted := sessionEmail, false
	if step == recoverySwitch {
		need := autoSwapNeed{Family: targetFamily, Model: firstString(child.Label, child.Model)}
		outcome, cancelled := a.awaitAutoSwapTarget(ctx, s, sessionEmail, need)
		if cancelled {
			return stop()
		}
		if !outcome.Swapped {
			s.ui.Skipped(outcome.Status, outcome.Reason)
			return stop()
		}
		targetEmail, adopted = outcome.TargetEmail, outcome.Adopted
	}

	handoffFile, briefRes := a.collectHandoffBrief(s, briefCh)
	tierLabel, remPct, remKnown := a.targetQuotaSummary(targetEmail, targetFamily)
	switchMode := "switched"
	switch {
	case step == recoveryRefresh:
		switchMode = "refreshed"
	case step == recoveryRetry:
		switchMode = "retried"
	case adopted:
		switchMode = "adopted"
	}
	s.ui.Switched(switchMode, targetEmail, tierLabel, remPct, remKnown, time.Since(swapStart), briefRes, s.handoffMode)

	args := buildHandoffRelaunchArgsForState(s.opts.RunArgs, s.handoffMode, handoffFile, convID, briefRes.ActiveWork, recoveryPromptLead(class, step))
	return runRecovery{Args: args, History: recoveryHistory{Class: class, At: autoSwapNow(), Step: step}}, 0, true
}

// sessionConversationID finds the conversation the stopped session was in:
// from its log, from the launch arguments, or the latest one for cwd.
func sessionConversationID(logPath string, args []string, home, cwd string) string {
	if id := extractConversationIDFromLog(logPath); id != "" {
		return id
	}
	if id := extractConversationArg(args); id != "" {
		return id
	}
	return findLatestConversationID(home, cwd)
}

type handoffBriefMsg struct {
	res handoffBriefResult
	err error
}

// startHandoffBrief builds the clean-summary handoff in the background while
// the swap runs. It returns nil in resume mode, which needs no brief.
func (a *Application) startHandoffBrief(s *runNowSession, convID string) <-chan handoffBriefMsg {
	if s.handoffMode == "resume" {
		return nil
	}
	ch := make(chan handoffBriefMsg, 1)
	budget := s.settings.AutoSwap.HandoffMaxBytes
	if budget <= 0 {
		budget = defaultHandoffMaxBytes
	}
	go func(home, cwd string) {
		res, err := buildCleanHandoffBrief(home, convID, cwd, budget)
		ch <- handoffBriefMsg{res: res, err: err}
	}(a.paths.Home, s.cwd)
	return ch
}

// collectHandoffBrief waits for the brief and writes it where the relaunched
// session can read it. file is "" when there is no brief to hand over.
func (a *Application) collectHandoffBrief(s *runNowSession, briefCh <-chan handoffBriefMsg) (file string, res handoffBriefResult) {
	if s.handoffMode == "resume" {
		fmt.Fprintln(a.Err, "agy-swap: warning: --handoff=resume reuses conversation trajectory across accounts.")
		return "", handoffBriefResult{}
	}
	if briefCh == nil {
		return "", handoffBriefResult{}
	}
	msg := <-briefCh
	if msg.err != nil {
		return "", handoffBriefResult{}
	}
	if written, err := writeHandoffBrief(a.paths.Home, s.cwd, msg.res.Markdown); err == nil {
		file = written
	}
	return file, msg.res
}

// refreshSessionAccount refreshes email's sign-in and makes it active again.
// It reports whether the same account can carry on.
func (a *Application) refreshSessionAccount(ctx context.Context, accounts *Accounts, email string) bool {
	if email == "" || a.quota == nil {
		return false
	}
	if failures := a.quota.RefreshEmails(ctx, accounts, []string{email}); failures[email] != "" {
		return false
	}
	reloaded, err := a.store.Load(false)
	if err != nil {
		return false
	}
	acc := reloaded.ByEmail[email]
	if acc == nil {
		return false
	}
	tok, err := a.accountToken(ctx, acc)
	return err == nil && tok != "" && a.applyAccountWithMode(ctx, tok, email, "manual")
}

// awaitAutoSwapTarget asks for a swap target and, while the guardrails say to
// wait (dwell, hourly budget, no candidate yet), waits up to MaxWaitSeconds,
// stopping early once another session moves the account. cancelled reports
// ctx ending during the wait.
func (a *Application) awaitAutoSwapTarget(ctx context.Context, s *runNowSession, sessionEmail string, need autoSwapNeed) (outcome autoSwapOutcome, cancelled bool) {
	maxWait := s.settings.AutoSwap.MaxWaitSeconds
	if maxWait <= 0 {
		maxWait = 7200
	}
	outcome = a.resolveOrAttemptAutoSwapFor(ctx, sessionEmail, s.opts.Profile, need, autoSwapNow())
	for !outcome.Swapped && outcome.WaitSeconds > 0 && outcome.WaitSeconds <= maxWait &&
		(outcome.Status == "dwell_wait" || outcome.Status == "hourly_budget_exceeded" || outcome.Status == "no_candidate") {
		remaining := time.Duration(outcome.WaitSeconds) * time.Second
		adoptedEarly := false
		for remaining > 0 && !adoptedEarly {
			s.ui.UpdateWait(remaining, outcome.Status)
			slice := min(remaining, 5*time.Second)
			autoSwapWaitSleep(ctx, slice)
			if ctx.Err() != nil {
				s.ui.ClearWait()
				return outcome, true
			}
			remaining -= slice
			adoptedEarly = a.activeSessionMovedOff(ctx, sessionEmail)
		}
		outcome = a.resolveOrAttemptAutoSwapFor(ctx, sessionEmail, s.opts.Profile, need, autoSwapNow())
		if adoptedEarly && outcome.Swapped {
			break
		}
	}
	s.ui.ClearWait()
	return outcome, false
}

// activeSessionMovedOff reports whether the signed-in account is no longer
// sessionEmail, meaning another session already switched.
func (a *Application) activeSessionMovedOff(ctx context.Context, sessionEmail string) bool {
	if sessionEmail == "" {
		return false
	}
	accs, err := a.store.Load(false)
	if err != nil {
		return false
	}
	now := a.activeEmail(ctx, accs, a.credentials.Current(ctx))
	return now != "" && !strings.EqualFold(now, sessionEmail)
}

// targetQuotaSummary is the tier and remaining quota shown for the account a
// recovery lands on.
func (a *Application) targetQuotaSummary(email, family string) (tier string, pct float64, known bool) {
	accs, err := a.store.Load(false)
	if err != nil {
		return "", 0, false
	}
	acc := accs.ByEmail[email]
	if acc == nil {
		return "", 0, false
	}
	pct, known = accountFamilyRemainingPct(acc, family)
	return accountTierDisplayLabel(acc), pct, known
}
