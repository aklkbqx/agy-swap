package app

import (
	"context"
	"strings"
)

// beginSwitchConfirm opens the switch confirmation for the selected account.
// The account Antigravity already uses gets a message instead of a question.
func (s *tuiState) beginSwitchConfirm() bool {
	email, account, ok := s.selectedAccount()
	if !ok {
		return false
	}
	if strings.EqualFold(email, s.active) {
		s.message, s.messageType = "Already using "+email, "info"
		return false
	}
	s.openDialog(confirmDialog("switch", email, tuiText(firstString(account["name"], email))))
	return true
}

// tuiSwitchSelected points the shared Antigravity session at the selected
// account and returns the toast to show. It reads nothing from the terminal,
// so the dashboard stays on screen while it runs.
func (a *Application) tuiSwitchSelected(ctx context.Context, state *tuiState) (message, kind string) {
	email, account, ok := state.selectedAccount()
	if !ok {
		return "", ""
	}
	return a.tuiSwitchAccount(ctx, email, account)
}

func (a *Application) tuiSwitchAccount(ctx context.Context, email string, account Account) (message, kind string) {
	if email == "" || account == nil {
		return "", ""
	}
	res, err := a.executeSwitch(ctx, switchRequest{
		Target:       email,
		Scope:        switchScopeDisk,
		Source:       "tui",
		RecordManual: true,
		ApplyDisk:    true,
	})
	if err != nil {
		if strings.Contains(err.Error(), "failed to switch account") {
			return "Could not switch to " + email, "error"
		}
		return "Switch failed: " + strings.TrimPrefix(err.Error(), "failed to read account credential: "), "error"
	}
	if ineligible, verify := accountEligibility(account); verify {
		hint := ""
		if ineligible.URL != "" {
			hint = " · press w"
		}
		return "Switched to " + email + " · needs Google verification" + hint, "warning"
	}
	if res.AlreadyUsing {
		return "Already using " + email, "info"
	}
	return "Switched to " + email, "success"
}
