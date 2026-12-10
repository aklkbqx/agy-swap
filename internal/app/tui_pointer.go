package app

import (
	"strconv"
	"strings"
	"time"
)

// tuiPointerState is what a pointer event needs from the TUI loop: the drags
// in progress, the last click (for double clicks) and a way to press a key,
// switch accounts and set the pointer shape.
type tuiPointerState struct {
	dragging         *bool   // the divider or the rule
	thumb            *string // the scroll view whose thumb is dragged
	grab, thumbTop   *int
	lastTime         *time.Time
	lastCol, lastRow *int
	press            func(key string)
	confirmSwitch    func()
	shape            func(shape string)
	now              func() time.Time // the clock, for tests
}

// tuiPointer applies a "mouse:<action>:<col>:<row>" event. It reports whether
// the screen needs drawing again.
func (a *Application) tuiPointer(state *tuiState, key string, ptr *tuiPointerState) bool {
	parts := strings.Split(key, ":")
	if len(parts) != 4 {
		return false
	}
	action := parts[1]
	col, _ := strconv.Atoi(parts[2])
	row, _ := strconv.Atoi(parts[3])
	line, x := state.pointerAt(col, row)
	hit, onTarget := state.hitAt(line, x)
	rawHitKind := hit.kind
	switch state.mode {
	case tuiDialogOpen:
		if hit.kind != hitButton {
			hit, onTarget = tuiHit{}, false
		}
	case tuiPalette:
		if hit.kind != hitPalette {
			hit, onTarget = tuiHit{}, false
		}
	case tuiLangPicker:
		if hit.kind != hitLang {
			hit, onTarget = tuiHit{}, false
		}
	case tuiForm:
		if hit.kind != hitAction {
			hit, onTarget = tuiHit{}, false
		}
	case tuiSearch:
		// Under search input mode, never leak footer chip clicks as keystrokes.
		hit, onTarget = tuiHit{}, false
	}
	now := time.Now()
	if ptr.now != nil {
		now = ptr.now()
	}
	switch action {
	case "move":
		if *ptr.dragging || *ptr.thumb != "" {
			return false
		}
		return a.tuiHover(state, hit, onTarget, ptr)
	case "drag":
		switch {
		case *ptr.dragging:
			if state.stacked() {
				state.dragStackRule(row)
			} else if baseLeft, _, _, _, wide := state.wideSplitBounds(); wide {
				state.setSplit(x + 1 - 5 - baseLeft)
			} else {
				state.dragStackRule(row)
			}
			state.message, state.messageType = state.splitMessage(), "info"
			return true
		case *ptr.thumb != "":
			state.scrollToThumb(*ptr.thumb, line-*ptr.thumbTop-*ptr.grab)
			return true
		}
		return false
	case "up":
		if *ptr.dragging || *ptr.thumb != "" {
			*ptr.dragging, state.dragging, *ptr.thumb = false, false, ""
			return true
		}
		return false
	case "down":
	default:
		return false
	}
	double := now.Sub(*ptr.lastTime) < 350*time.Millisecond && absInt(col-*ptr.lastCol) <= 2 && absInt(row-*ptr.lastRow) <= 1
	*ptr.lastTime, *ptr.lastCol, *ptr.lastRow = now, col, row
	if !onTarget {
		// A click beside a dialog, palette, language switcher, or form closes it, as Esc does.
		// Never treat footer chip clicks inside tuiForm as keystrokes or form dismissals.
		if state.mode == tuiDialogOpen || state.mode == tuiPalette || state.mode == tuiLangPicker || (state.mode == tuiForm && rawHitKind != hitChip) {
			ptr.press("esc")
		}
		return false
	}
	switch hit.kind {
	case hitDivider, hitRule:
		if state.mode != tuiBrowse {
			return false
		}
		if double {
			state.resetSplit()
			state.message, state.messageType = "Split reset to default", "info"
			*ptr.dragging, state.dragging = false, false
		} else {
			*ptr.dragging, state.dragging = true, true
			state.message, state.messageType = state.splitMessage(), "info"
		}
	case hitAccount:
		if state.mode != tuiBrowse {
			return false
		}
		// A click selects an account; a second click on it switches.
		if strings.EqualFold(hit.key, state.selectedEmail) && double {
			state.markSelectionTouched()
			ptr.confirmSwitch()
		} else {
			state.selectedEmail = hit.key
			state.markSelectionTouched()
		}
	case hitScrollbar:
		sc := state.scrollState(hit.key)
		at, size := scrollThumb(sc.offset, sc.total, sc.view)
		switch r := line - hit.top; {
		case r < at:
			state.scrollBy(hit.key, -sc.view) // the track above the thumb pages up
		case r >= at+size:
			state.scrollBy(hit.key, sc.view)
		default:
			*ptr.thumb, *ptr.grab, *ptr.thumbTop = hit.key, r-at, hit.top
		}
	case hitChip:
		ptr.press(hit.key)
		return false
	case hitButton:
		if state.mode == tuiDialogOpen && state.dialog != nil {
			state.dialog.Index = hit.index
			ptr.press("enter")
		}
		return false
	case hitPalette:
		if state.mode == tuiPalette {
			state.paletteIndex = hit.index
			ptr.press("enter")
		}
		return false
	case hitLang:
		if state.mode == tuiLangPicker {
			state.selectLangAt(hit.index)
			ptr.press("enter")
		}
		return false
	case hitTab:
		if state.mode == tuiBrowse {
			switch hit.key {
			case "dashboard":
				ptr.press("g")
			case "profiles":
				ptr.press("p")
			case "history":
				ptr.press("h")
			case "settings":
				ptr.press("s")
			case "doctor":
				ptr.press("o")
			case "backup":
				ptr.press("b")
			}
		}
		return false
	case hitAction:
		switch {
		case state.mode == tuiForm && state.form != nil:
			switch hit.key {
			case "form-field":
				if hit.index >= 0 && hit.index < len(state.form.Fields) {
					already := state.form.Index == hit.index
					state.form.Index = hit.index
					if already && len(state.form.Fields[hit.index].Options) > 0 {
						ptr.press("right")
						return false
					}
				}
			case "form-submit":
				ptr.press("ctrl-s")
				return false
			case "form-cancel":
				ptr.press("esc")
				return false
			default:
				return false
			}
		case state.mode != tuiBrowse:
			return false
		case hit.key == "profile-select":
			if hit.index == state.profileIndex && double {
				ptr.press("e")
				return false
			}
			state.profileIndex = hit.index
			state.beginAnimation("focus", 140*time.Millisecond)
		case hit.key == "history-select":
			state.historyIndex = hit.index
			state.beginAnimation("focus", 140*time.Millisecond)
		case hit.key == "settings-section":
			if hit.index == state.settingsIndex && double {
				ptr.press("enter")
				return false
			}
			state.settingsIndex = hit.index
			state.beginAnimation("focus", 140*time.Millisecond)
		case hit.key == "doctor-action":
			state.doctorIndex = hit.index
			ptr.press("enter")
			return false
		case hit.key == "backup-action":
			state.backupIndex = hit.index
			ptr.press("enter")
			return false
		case strings.HasPrefix(hit.key, "key:"):
			ptr.press(strings.TrimPrefix(hit.key, "key:"))
			return false
		default:
			return false
		}
	default:
		return false
	}
	return true
}

// tuiHover follows the pointer: it shows what a click would do without
// changing anything a key would see, except that over a dialog button or a
// palette row the choice follows the pointer, as in a menu.
func (a *Application) tuiHover(state *tuiState, hit tuiHit, onTarget bool, ptr *tuiPointerState) bool {
	if !onTarget {
		hit = tuiHit{}
	}
	changed := false
	switch {
	case hit.kind == hitButton && state.mode == tuiDialogOpen && state.dialog != nil && state.dialog.Index != hit.index:
		state.dialog.Index, changed = hit.index, true
	case hit.kind == hitPalette && state.mode == tuiPalette && state.paletteIndex != hit.index:
		state.paletteIndex, changed = hit.index, true
	case hit.kind == hitLang && state.mode == tuiLangPicker && state.langIndex != hit.index:
		state.selectLangAt(hit.index)
		changed = true
	}
	if hit.kind != state.hover.kind || hit.key != state.hover.key || hit.index != state.hover.index {
		state.hover, changed = hit, true
	}
	if shape := pointerShape(hit.kind); ptr.shape != nil && tuiPointerShapes() && shape != state.shape {
		state.shape = shape
		ptr.shape(shape)
	}
	return changed
}
