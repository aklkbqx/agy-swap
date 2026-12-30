package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// Only explicitly supported flags are safe on read-only diagnostics.
func inspectionArgs(argv, positional []string, allowed ...string) error {
	if len(positional) != 1 {
		return errors.New("expected one subcommand")
	}
	args := normalizeExtendedArgv(expandFlagEquals(argv))
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if arg == "--json" || !strings.HasPrefix(arg, "-") {
			continue
		}
		if !oneOf(arg, allowed...) || i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") || strings.TrimSpace(args[i+1]) == "" {
			return errors.New("unsupported option or missing value for read-only command")
		}
		i++
	}
	return nil
}

// Avoid Load and credential reconciliation here. Both can write local state
// (restore recovery, lock files or a refreshed session) even without a switch.
func (a *Application) inspectionSnapshot() (*Accounts, AppSettings, error) {
	s := a.store
	if _, err := os.Stat(s.restoreJournalPath()); !errors.Is(err, os.ErrNotExist) {
		return nil, AppSettings{}, errors.New("cannot inspect accounts during a restore")
	}
	settings, err := s.readSettingsUnlocked()
	if err != nil {
		return nil, AppSettings{}, errors.New("cannot read settings")
	}
	accounts, err := s.readAccountsUnlocked()
	if err != nil {
		return nil, AppSettings{}, errors.New("cannot read saved accounts")
	}
	s.hydrateQuotaCache(accounts)
	return accounts, settings, nil
}

func (a *Application) cmdQuotaExplain(opts extendedOptions) int {
	const cmd = "quota explain"
	accounts, s, err := a.inspectionSnapshot()
	if err != nil {
		return a.extendedError(cmd, opts, err)
	}
	email := a.credentials.StoredActiveEmail()
	if opts.Account != "" {
		email, err = resolveConfiguredTarget(opts.Account, accounts, s)
		if err != nil {
			return a.extendedError(cmd, opts, errors.New("cannot resolve account"))
		}
	}
	acc, ok := accounts.Get(email)
	if !ok || acc == nil {
		return a.extendedError(cmd, opts, errors.New("no saved active account found, use --account ACCOUNT"))
	}
	now := a.renderTime().UTC()
	rows := quotaReports(acc, s, opts.Family, now)
	observed := ""
	if when, e := parseUTC(getString(getMap(acc["quota_snapshot"]), "observed_at")); e == nil && !when.IsZero() {
		observed = isoTime(when)
	}
	if opts.JSON {
		return a.extendedResult(cmd, opts, map[string]any{"email": email, "observed_at": observed, "pools": rows}, nil)
	}
	fmt.Fprintf(a.Out, "%s · observed %s\n", email, firstString(observed, "unknown"))
	printQuotaReport(a.Out, rows, true, resolveRunTUIWidth(a.Out))
	return 0
}

func printQuotaReport(out io.Writer, rows []quotaPoolReport, explain bool, width int) {
	if len(rows) == 0 {
		fmt.Fprintln(out, "  Quota unknown. Run agy-swap limits --refresh.")
		return
	}
	for _, row := range rows {
		remaining := "unknown"
		if row.Remaining != nil {
			remaining = formatQuotaPercent(*row.Remaining)
		}
		status := row.Confidence
		if row.CooldownReason != "" {
			status = "cooldown"
		}
		heading := fmt.Sprintf("  %s  %s", row.Label, remaining)
		if visibleWidth(heading)+len(status)+4 <= width {
			fmt.Fprintf(out, "%s  (%s)\n", heading, status)
		} else {
			fmt.Fprintf(out, "%s\n    (%s)\n", heading, status)
		}
		printTime := func(label, when string) {
			sep := " "
			if visibleWidth(label)+len(when)+5 > width {
				sep = "\n    "
			}
			fmt.Fprintln(out, "    "+label+sep+when)
		}
		if row.CooldownUntil != "" {
			printTime("cooldown until", row.CooldownUntil)
		}
		label := "reset"
		if row.LimitingWindow != "" {
			label = row.LimitingWindow + " reset"
		}
		printTime(label, firstString(row.ResetAt, "unknown"))
		if row.NextResetAt != "" && row.NextResetAt != row.ResetAt {
			printTime("next reset", row.NextResetAt)
		}
		if !explain {
			continue
		}
		for _, w := range row.Windows {
			when := "reset " + firstString(w.ResetAt, "unknown")
			if w.Expired {
				when = "reset passed"
			}
			sep := "  "
			if width < 52 {
				sep = "\n      "
			}
			fmt.Fprintf(out, "    %s  %s%s%s\n", w.Window, formatQuotaPercent(w.Remaining), sep, when)
		}
	}
}

func formatQuotaPercent(pct float64) string {
	return strings.TrimRight(strings.TrimRight(strconv.FormatFloat(pct, 'f', 2, 64), "0"), ".") + "%"
}
