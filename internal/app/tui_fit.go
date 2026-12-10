package app

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// compactDuration drops the minutes once a duration runs into days, so a
// weekly reset fits a seven-column cell ("5d 3h" instead of "5d 3h 0m").
func compactDuration(seconds float64) string {
	minutes := int(math.Floor(seconds / 60))
	if minutes < 0 {
		minutes = 0
	}
	if days := minutes / (24 * 60); days > 0 {
		return fmt.Sprintf("%dd %dh", days, (minutes%(24*60))/60)
	}
	return formatDuration(seconds)
}

// durationFor returns the full duration when it fits width columns and the
// compact form otherwise.
func durationFor(seconds float64, width int) string {
	if full := formatDuration(seconds); visibleWidth(full) <= width {
		return full
	}
	return compactDuration(seconds)
}

// firstFitting returns the first candidate no wider than width, or the last
// candidate when none fits.
func firstFitting(width int, candidates ...string) string {
	for _, c := range candidates {
		if visibleWidth(c) <= width {
			return c
		}
	}
	return candidates[len(candidates)-1]
}

// tightSlashLabel closes up " / " in a column title that is wider than its cell.
func tightSlashLabel(label string, width int) string {
	if visibleWidth(label) <= width {
		return label
	}
	return strings.ReplaceAll(label, " / ", "/")
}

// mastheadRow1 describes the second masthead row: the brand line on the left
// (with and without its subtitle), the tab strip start column, and the active
// tab's underline position.
type mastheadRow1 struct {
	left, brandOnly string
	verOnRow1       bool
	tabX, minGap    int
	actX, actW      int
	width           int
	now             time.Time
}

// mastheadUnderlineRow lays out masthead row 1. The subtitle stays anchored on
// the left under the brand mark and never jumps across or right of the tab
// underline; when space left of tabX is tight it drops cleanly to brandOnly.
func mastheadUnderlineRow(p palette, lang string, state *tuiState, r mastheadRow1) string {
	muted := p.muted()
	anchorX := r.tabX
	if anchorX <= 0 {
		anchorX = r.actX
	}
	gap := maxInt(1, r.minGap)
	leftLimit := maxInt(6, anchorX-gap)
	if r.verOnRow1 {
		leftLimit = maxInt(6, anchorX-1)
	}
	left := r.left
	if !r.verOnRow1 && visibleWidth(left) > leftLimit {
		left = r.brandOnly
	}
	left = truncateVisible(left, leftLimit, p)

	actX, actW := r.actX, r.actW
	sliding := false
	if state != nil {
		targetX, targetW := float64(r.actX), float64(r.actW)
		if state.motionEnabled && !oneOfMode(state.mode, tuiDialogOpen, tuiPalette, tuiForm, tuiLangPicker) {
			now := r.now
			if now.IsZero() {
				now = time.Now()
			}
			curX := state.follow("tab:x", targetX, tuiMotionSlide, now)
			curW := state.follow("tab:w", targetW, tuiMotionSlide, now)
			actX = int(math.Round(curX))
			actW = maxInt(1, int(math.Round(curW)))
			sliding = math.Abs(targetX-curX) >= 0.4
		} else {
			state.settle("tab:x", targetX)
			state.settle("tab:w", targetW)
		}
	}
	minActX := visibleWidth(left) + 1
	if r.width-actW < minActX {
		actX = maxInt(0, r.width-actW)
	} else {
		actX = minInt(r.width-actW, maxInt(minActX, actX))
	}

	under := p.Blue + strings.Repeat("━", actW) + p.Reset
	if sliding && actW >= 2 {
		peak := firstString(p.Peak, p.White)
		if r.actX >= actX {
			under = p.Blue + strings.Repeat("━", actW-1) + peak + "━" + p.Reset
		} else {
			under = peak + "━" + p.Blue + strings.Repeat("━", actW-1) + p.Reset
		}
	}
	rightMeta := ""
	if state != nil && !state.refreshing && state.accounts != nil && state.accounts.Len() > 0 {
		metaText := tuiT(lang, "idle_0fps")
		if actX+actW+2+visibleWidth(metaText) <= r.width {
			rightMeta = muted + metaText + p.Reset
		}
	}
	row := left + strings.Repeat(" ", maxInt(1, actX-visibleWidth(left))) + under
	if rightMeta != "" {
		if rGap := r.width - actX - actW - visibleWidth(rightMeta); rGap >= 2 {
			row += strings.Repeat(" ", rGap) + rightMeta
		}
	}
	return row
}
