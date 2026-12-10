package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

type statuslineSwitchEntry struct {
	Index      int     `json:"index"`
	Email      string  `json:"email"`
	Alias      string  `json:"alias"`
	AccountKey string  `json:"account_key"`
	Active     bool    `json:"active"`
	Ready      bool    `json:"ready"`
	Remaining  float64 `json:"remaining_pct"`
	Known      bool    `json:"quota_known"`
}

func resolveTargetSupervisorPID(flagPID int) int {
	if flagPID > 0 {
		return flagPID
	}
	raw := strings.TrimSpace(os.Getenv(supervisorPIDEnv))
	if raw == "" {
		return 0
	}
	pid, err := strconv.Atoi(raw)
	if err != nil || pid <= 0 || !supervisorAncestorFunc(pid) {
		return 0
	}
	return pid
}

func (a *Application) buildStatuslineSwitchEntries(ctx context.Context, accounts *Accounts, settings AppSettings) []statuslineSwitchEntry {
	active := ""
	if a.credentials != nil {
		active = a.activeEmail(ctx, accounts, a.credentials.Current(ctx))
	}
	entries := make([]statuslineSwitchEntry, 0, len(accounts.Order))
	for i, email := range accounts.Order {
		acc := accounts.ByEmail[email]
		rem, _, _, known := snapshotMinimum(acc)
		_, inelig := accountEligibility(acc)
		ready := !inelig && !accountIsSuspended(acc) && !accountTokenReauthRequired(acc) && (!known || rem > 0)
		entries = append(entries, statuslineSwitchEntry{
			Index:      i + 1,
			Email:      email,
			Alias:      a.resolveAccountAlias(email, acc, settings),
			AccountKey: hudipc.AccountKey(email),
			Active:     active != "" && strings.EqualFold(email, active),
			Ready:      ready,
			Remaining:  rem,
			Known:      known,
		})
	}
	return entries
}

func (a *Application) printStatuslineSwitchList(entries []statuslineSwitchEntry) {
	for _, e := range entries {
		marker := " "
		if e.Active {
			marker = "⬢"
		}
		pctStr := "quota ?"
		if e.Known {
			pctStr = fmt.Sprintf("%.0f%%", max(0, min(100, e.Remaining)))
		}
		state := "ready"
		if !e.Ready {
			state = "limited"
		}
		fmt.Fprintf(a.Out, "  %2d) %s %-14s %-24s %s · %s\n", e.Index, marker, e.Alias, "<"+e.Email+">", pctStr, state)
	}
}

func (a *Application) resolvePickerTarget(raw string, accounts *Accounts, settings AppSettings) (email, alias string, err error) {
	q := strings.TrimSpace(raw)
	if q == "" {
		return "", "", errors.New("account target is required")
	}
	// Accept 12-char AccountKey first if supplied verbatim.
	if resolved, al, ok := a.resolveAccountByKeyOrEmail("", q); ok {
		return resolved, al, nil
	}
	resolved, resolveErr := resolveConfiguredTarget(q, accounts, settings)
	if resolveErr != nil {
		return "", "", errors.New(strings.TrimPrefix(resolveErr.Error(), errAmbiguous.Error()+": "))
	}
	if resolved == "" {
		return "", "", fmt.Errorf("account %q not found", q)
	}
	return resolved, a.resolveAccountAlias(resolved, accounts.ByEmail[resolved], settings), nil
}

func (a *Application) cmdStatuslineSwitch(ctx context.Context, opts extendedOptions, positional []string) int {
	if len(positional) > 1 {
		return a.extendedError("statusline switch", opts, errors.New("usage: agy-swap statusline switch [--list] [--pid PID] [--force] [ACCOUNT|cancel]"))
	}
	accounts, err := a.loadOrSyncAccounts(false)
	if err != nil {
		return a.extendedError("statusline switch", opts, err)
	}
	if accounts.Len() == 0 {
		return a.extendedError("statusline switch", opts, errors.New("no accounts found; run 'agy-swap add' first"))
	}
	settings, _ := a.loadSettings()
	entries := a.buildStatuslineSwitchEntries(ctx, accounts, settings)

	targetArg := strings.TrimSpace(opts.Account)
	if targetArg == "" && len(positional) > 0 {
		targetArg = strings.TrimSpace(positional[0])
	}
	if opts.List || strings.EqualFold(targetArg, "list") {
		if opts.JSON {
			return a.extendedResult("statusline switch", opts, map[string]any{"accounts": entries}, nil)
		}
		a.printStatuslineSwitchList(entries)
		return 0
	}

	targetPID := resolveTargetSupervisorPID(opts.PID)
	if strings.EqualFold(targetArg, "cancel") {
		return a.cancelPendingPickerSwitch(opts, targetPID)
	}

	if targetArg == "" {
		if !a.stdinTTY {
			return a.extendedError("statusline switch", opts, errors.New("specify an account, index, or alias (or rerun in a TTY / pass --list)"))
		}
		a.printStatuslineSwitchList(entries)
		line, readErr := a.readLine(ctx, "Switch to [1..N / alias / q]: ")
		if readErr != nil {
			return a.extendedError("statusline switch", opts, readErr)
		}
		targetArg = strings.TrimSpace(line)
		if targetArg == "" || strings.EqualFold(targetArg, "q") || strings.EqualFold(targetArg, "quit") {
			return 0
		}
	}

	targetEmail, targetAlias, resErr := a.resolvePickerTarget(targetArg, accounts, settings)
	if resErr != nil {
		return a.extendedError("statusline switch", opts, resErr)
	}
	return a.executePickerSwitch(ctx, opts, accounts, targetPID, targetEmail, targetAlias)
}

func (a *Application) cancelPendingPickerSwitch(opts extendedOptions, targetPID int) int {
	_, _, _, eligible, supReason := a.inspectLiveSupervisorSessionForPID(targetPID)
	if !eligible {
		a.logClickDebug(targetPID, "picker", "cancel", "skipped", supReason, map[string]any{
			"mode": "none",
		})
		return a.extendedError("statusline switch", opts, errors.New("no live supervised session to cancel"))
	}
	req := hudipc.SwitchRequest{
		RequestID:   fmt.Sprintf("picker-cancel-%d-%d", targetPID, autoSwapNow().UnixNano()),
		Action:      "cancel",
		Source:      "picker",
		RequestedAt: isoTime(autoSwapNow().UTC()),
	}
	if err := hudipc.WriteSwitchRequest(a.paths.ConfigDir, targetPID, req); err != nil {
		a.logClickDebug(targetPID, "picker", "cancel", "error", err.Error(), map[string]any{
			"mode":       "supervised",
			"request_id": req.RequestID,
			"write_err":  err.Error(),
		})
		return a.extendedError("statusline switch", opts, err)
	}
	sigErr := signalSupervisorManualSwitch(targetPID)
	a.logClickDebug(targetPID, "picker", "cancel", "ok", "", map[string]any{
		"mode":       "supervised",
		"request_id": req.RequestID,
		"signal_err": errText(sigErr),
	})
	if opts.JSON {
		return a.extendedResult("statusline switch", opts, map[string]any{"action": "cancel", "pid": targetPID}, nil)
	}
	fmt.Fprintf(a.Out, "Cancelled queued switch for supervised session %d.\n", targetPID)
	return 0
}

func (a *Application) executePickerSwitch(
	ctx context.Context,
	opts extendedOptions,
	accounts *Accounts,
	targetPID int,
	targetEmail, targetAlias string,
) int {
	accountKey := hudipc.AccountKey(targetEmail)
	_, _, _, eligible, supReason := a.inspectLiveSupervisorSessionForPID(targetPID)
	if eligible {
		req := hudipc.SwitchRequest{
			RequestID:   fmt.Sprintf("picker-%d-%d", targetPID, autoSwapNow().UnixNano()),
			Action:      "switch",
			AccountKey:  accountKey,
			TargetEmail: targetEmail,
			Source:      "picker",
			RequestedAt: isoTime(autoSwapNow().UTC()),
			Force:       opts.Force,
		}
		if err := hudipc.WriteSwitchRequest(a.paths.ConfigDir, targetPID, req); err != nil {
			a.logClickDebug(targetPID, "picker", "switch", "error", err.Error(), map[string]any{
				"mode":         "supervised",
				"request_id":   req.RequestID,
				"account_key":  accountKey,
				"target_email": targetEmail,
				"alias":        targetAlias,
				"force":        opts.Force,
				"write_err":    err.Error(),
			})
			return a.extendedError("statusline switch", opts, err)
		}
		sigErr := signalSupervisorManualSwitch(targetPID)
		a.logClickDebug(targetPID, "picker", "switch", "ok", "", map[string]any{
			"mode":         "supervised",
			"request_id":   req.RequestID,
			"account_key":  accountKey,
			"target_email": targetEmail,
			"alias":        targetAlias,
			"force":        opts.Force,
			"signal_err":   errText(sigErr),
		})
		if opts.JSON {
			return a.extendedResult("statusline switch", opts, map[string]any{
				"mode":        "supervised",
				"pid":         targetPID,
				"email":       targetEmail,
				"alias":       targetAlias,
				"account_key": accountKey,
				"force":       opts.Force,
			}, nil)
		}
		fmt.Fprintf(a.Out, "Queued switch to %s (%s) for supervised session %d.\n", targetAlias, targetEmail, targetPID)
		return 0
	}

	acc := accounts.ByEmail[targetEmail]
	if accountIsSuspended(acc) || accountTokenReauthRequired(acc) {
		a.logClickDebug(targetPID, "picker", "switch", "error", "account_requires_reauth", map[string]any{
			"mode":         "disk",
			"account_key":  accountKey,
			"target_email": targetEmail,
			"alias":        targetAlias,
			"force":        opts.Force,
		})
		return a.extendedError("statusline switch", opts, fmt.Errorf("account %s requires re-authentication", targetEmail))
	}
	if _, inelig := accountEligibility(acc); inelig {
		a.logClickDebug(targetPID, "picker", "switch", "error", "account_ineligible", map[string]any{
			"mode":         "disk",
			"account_key":  accountKey,
			"target_email": targetEmail,
			"alias":        targetAlias,
			"force":        opts.Force,
		})
		return a.extendedError("statusline switch", opts, fmt.Errorf("account %s is ineligible", targetEmail))
	}
	tok, tokErr := a.accountToken(ctx, acc)
	if tokErr != nil || strings.TrimSpace(tok) == "" {
		a.logClickDebug(targetPID, "picker", "switch", "error", "token_load_failed", map[string]any{
			"mode":         "disk",
			"account_key":  accountKey,
			"target_email": targetEmail,
			"alias":        targetAlias,
			"force":        opts.Force,
		})
		return a.extendedError("statusline switch", opts, fmt.Errorf("failed to load credentials for %s", targetEmail))
	}
	if !a.applyAccountWithModeManual(ctx, tok, targetEmail, "", true) {
		a.logClickDebug(targetPID, "picker", "switch", "error", "apply_credentials_failed", map[string]any{
			"mode":         "disk",
			"account_key":  accountKey,
			"target_email": targetEmail,
			"alias":        targetAlias,
			"force":        opts.Force,
		})
		return a.extendedError("statusline switch", opts, fmt.Errorf("failed to switch disk credentials to %s", targetEmail))
	}
	a.logClickDebug(targetPID, "picker", "switch", "ok", supReason, map[string]any{
		"mode":         "disk",
		"account_key":  accountKey,
		"target_email": targetEmail,
		"alias":        targetAlias,
		"force":        opts.Force,
	})
	_ = hudipc.WriteLastDiskSwitch(a.paths.ConfigDir, hudipc.LastDiskSwitch{
		AccountKey: accountKey,
		Alias:      targetAlias,
		SwitchedAt: isoTime(autoSwapNow().UTC()),
	})
	if opts.JSON {
		return a.extendedResult("statusline switch", opts, map[string]any{
			"mode":        "disk",
			"email":       targetEmail,
			"alias":       targetAlias,
			"account_key": accountKey,
		}, nil)
	}
	fmt.Fprintf(a.Out, "Switched active account to %s (%s).\n", targetAlias, targetEmail)
	return 0
}
