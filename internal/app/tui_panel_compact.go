package app

import (
	"fmt"
	"time"
)

func compactWindowTag(name string) string {
	switch name {
	case "daily":
		return "1d"
	case "monthly":
		return "mo"
	default:
		return "pln"
	}
}

func compactPoolShortName(poolID, winTag string) string {
	switch poolID {
	case "gemini":
		return "Gem " + winTag
	case "third_party":
		return "C/G " + winTag
	case "argon":
		return "Arg " + winTag
	default:
		return "Pool " + winTag
	}
}

func renderCompactPoolWindowRow(p palette, shortName string, lim poolLimit, innerW int, now time.Time) string {
	muted := p.muted()
	tone := tuiHorizonPoolTone(p, poolStateFor(lim.fraction), lim.fraction)
	pct := fmt.Sprintf("%4s", poolPercent(lim.fraction))
	labelW := 7
	durW := 7
	gap := "  "
	if innerW < 34 {
		labelW = 6
		durW = 4
		gap = " "
	}
	dur := ""
	if !lim.resetAt.IsZero() && lim.resetAt.After(now) {
		dur = durationFor(lim.resetAt.Sub(now).Seconds(), durW)
	}
	railW := maxInt(4, innerW-(1+labelW+1+1+4+len(gap)+durW+1))
	bar := renderMeter(meterLine, lim.fraction, railW, tone, p.Track, p.Reset)
	durCell := fmt.Sprintf("%*s", durW, dur)
	return " " + p.Gray + fitVisible(shortName, labelW, p) + p.Reset + " " + bar + " " + tone + pct + p.Reset + gap + muted + durCell + p.Reset
}

func renderCompactPoolPausedRow(p palette, lang, shortName string, innerW int) string {
	muted := p.muted()
	labelW := 7
	if innerW < 34 {
		labelW = 6
	}
	avail := maxInt(6, innerW-(1+labelW+1+1))
	note := firstFitting(avail, tuiT(lang, "paused_weekly"), tuiT(lang, "used_up"))
	return " " + p.Gray + fitVisible(shortName, labelW, p) + p.Reset + " " + muted + note + p.Reset
}

func renderCompactPoolResetRow(p palette, shortName string, innerW int) string {
	muted := p.muted()
	labelW := 7
	if innerW < 34 {
		labelW = 6
	}
	avail := maxInt(6, innerW-(1+labelW+1+1))
	note := firstFitting(avail, "reset?")
	return " " + p.Gray + fitVisible(shortName, labelW, p) + p.Reset + " " + muted + note + p.Reset
}

func (a *Application) tuiHorizonCompactSummaryRow(state *tuiState, lang string, account Account) string {
	p := a.p
	if note := accountPositiveModelSummary(account); note != "" {
		return " " + p.muted() + note + p.Reset
	}
	mode, _ := a.tuiSwapMode(state, lang)
	return " " + p.muted() + tuiT(lang, "relay_prefix") + " " + mode + p.Reset
}

func renderCompactBayStateCard(p palette, lang string, view tuiAccountView, width int) ([]string, bool) {
	if view.verify != nil {
		msg := "verify [w]"
		if view.verify.URL == "" {
			msg = "run 'agy' to verify"
		}
		return tuiWrapPanelSurface(p, []string{
			" " + p.Red + p.Bold + "△ " + tuiT(lang, "verify_required") + p.Reset,
			" " + p.secondary() + msg + p.Reset,
		}, width, p.Red), true
	}
	if view.needsAttention {
		return tuiWrapPanelSurface(p, []string{
			" " + p.Yellow + p.Bold + "△ " + tuiT(lang, "sign_in") + p.Reset,
			" " + p.secondary() + "agy-swap add" + p.Reset,
		}, width, p.Yellow), true
	}
	if len(view.pools) == 0 {
		return tuiWrapPanelSurface(p, []string{
			" " + p.muted() + tuiT(lang, "quota_unknown") + " (r)" + p.Reset,
		}, width, ""), true
	}
	return nil, false
}

func renderCompactBayPoolRows(p palette, lang string, pools []poolView, innerW, maxRows int, now time.Time) []string {
	var rows []string
	if maxRows <= 2 {
		// Ultra-short pane (e.g., 28x12): surface the tighter/limiting window per pool.
		for _, pool := range pools {
			if len(rows) >= maxRows {
				break
			}
			winTag := "wk"
			switch {
			case pool.limitingWindow == "daily" || pool.limitingWindow == "monthly":
				winTag = compactWindowTag(pool.limitingWindow)
			case pool.limitingWindow == "5h":
				winTag = "5h"
			case pool.limitingWindow == "" && !pool.weekly.present && !pool.fiveHour.present:
				winTag = "pln"
			}
			shortName := compactPoolShortName(pool.id, winTag)
			if poolLimitingResetPassed(pool) {
				rows = append(rows, renderCompactPoolResetRow(p, shortName, innerW))
			} else {
				rows = append(rows, renderCompactPoolWindowRow(p, shortName, pool.limiting, innerW, now))
			}
		}
		return rows
	}

	for _, pool := range pools {
		if len(rows) >= maxRows {
			break
		}
		if pool.weekly.present {
			shortName := compactPoolShortName(pool.id, "wk")
			if pool.weeklyResetPassed {
				rows = append(rows, renderCompactPoolResetRow(p, shortName, innerW))
			} else {
				rows = append(rows, renderCompactPoolWindowRow(p, shortName, pool.weekly, innerW, now))
			}
		}
		if len(rows) < maxRows {
			switch {
			case pool.fiveHour.present && pool.fiveHourResetPassed:
				rows = append(rows, renderCompactPoolResetRow(p, compactPoolShortName(pool.id, "5h"), innerW))
			case pool.fiveHour.present:
				rows = append(rows, renderCompactPoolWindowRow(p, compactPoolShortName(pool.id, "5h"), pool.fiveHour, innerW, now))
			case pool.paused:
				rows = append(rows, renderCompactPoolPausedRow(p, lang, compactPoolShortName(pool.id, "5h"), innerW))
			}
		}
		if len(rows) < maxRows && pool.other.present {
			rows = append(rows, renderCompactPoolWindowRow(p, compactPoolShortName(pool.id, compactWindowTag(pool.otherWindow)), pool.other, innerW, now))
		}
	}
	return rows
}

// tuiHorizonCompactBay renders the compact PanelBg bay for narrow panes (50x24 & 28x12),
// displaying both weekly and 5h windows per pool when vertical room allows, and
// surfacing the limiting window (often 5h) on ultra-short panes.
func (a *Application) tuiHorizonCompactBay(state *tuiState, width, maxRows int) []string {
	if maxRows <= 0 {
		return nil
	}
	lang := tuiStateLang(state)
	p := a.p
	now := a.renderTime()
	email, account, ok := state.selectedAccount()
	if !ok {
		return nil
	}
	view := a.tuiAccountView(state, email, now)
	if card, handled := renderCompactBayStateCard(p, lang, view, width); handled {
		return card
	}
	innerW := width
	innerMax := maxRows
	if p.PanelBg == "" {
		innerW = maxInt(8, width-4)
		if maxRows > 0 {
			innerMax = maxInt(1, maxRows-2)
		}
	}
	pools := tuiOrderPoolsForBay(state.tweenPools("detail", view.pools, now))
	rows := renderCompactBayPoolRows(p, lang, pools, innerW, innerMax, now)
	if innerMax > 2 && len(rows) < innerMax {
		rows = append(rows, a.tuiHorizonCompactSummaryRow(state, lang, account))
	}
	if len(rows) > innerMax {
		rows = rows[:innerMax]
	}
	return tuiWrapPanelSurface(p, rows, width, "")
}
