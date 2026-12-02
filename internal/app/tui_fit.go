package app

import (
	"fmt"
	"math"
	"strings"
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
// (with and without its subtitle) and the active tab's underline position.
type mastheadRow1 struct {
	left, brandOnly string
	verOnRow1       bool
	actX, actW      int
	width           int
}

// mastheadUnderlineRow lays out masthead row 1. The subtitle sits left of the
// active-tab underline when it fits, otherwise right of it; with no room
// either side it is left out rather than cut.
func mastheadUnderlineRow(p palette, lang string, state *tuiState, r mastheadRow1) string {
	muted := p.muted()
	under := p.Blue + strings.Repeat("━", r.actW) + p.Reset
	leftLimit := maxInt(6, r.actX-2)
	if r.verOnRow1 {
		leftLimit = maxInt(6, r.actX-1)
	}
	rightMeta, rightMetaW := "", 0
	if state != nil && !state.refreshing && state.accounts != nil && state.accounts.Len() > 0 {
		metaText := tuiT(lang, "idle_0fps")
		if r.actX+r.actW+2+visibleWidth(metaText) <= r.width {
			rightMeta = muted + metaText + p.Reset
			rightMetaW = 2 + visibleWidth(metaText)
		}
	}
	afterUnder := ""
	left := r.left
	if !r.verOnRow1 && visibleWidth(r.left) > leftLimit {
		subtitle := muted + tuiT(lang, "subtitle") + p.Reset
		left = r.brandOnly
		if r.actX+r.actW+2+visibleWidth(subtitle)+rightMetaW <= r.width {
			afterUnder = "  " + subtitle
		}
	}
	left = truncateVisible(left, leftLimit, p)
	row := left + strings.Repeat(" ", maxInt(1, r.actX-visibleWidth(left))) + under + afterUnder
	if rightMeta != "" {
		if rGap := r.width - r.actX - r.actW - visibleWidth(afterUnder) - visibleWidth(rightMeta); rGap >= 2 {
			row += strings.Repeat(" ", rGap) + rightMeta
		}
	}
	return row
}
