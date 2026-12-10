package app

import (
	"strings"
	"testing"
)

// Every sub-view shares the masthead spacer above and keeps a blank row below.
func TestEveryPageKeepsARowOfAirAboveAndBelow(t *testing.T) {
	a, state := listApp()
	state.settingsLoaded = true
	for _, view := range []tuiView{tuiViewProfiles, tuiViewHistory, tuiViewSettings, tuiViewDoctor, tuiViewBackup} {
		state.view = view
		for _, height := range []int{6, 12, 30} {
			body := a.tuiViewBody(state, 98, height)
			if len(body) != height {
				t.Fatalf("view %d height %d: %d body rows", view, height, len(body))
			}
			if title := stripEscapes(body[0]); !strings.HasPrefix(title, "  "+tuiViewTitle(view)) {
				t.Fatalf("view %d height %d: title is not on the first body row: %q", view, height, title)
			}
			if strings.Contains(stripEscapes(body[2]), "────") {
				t.Fatalf("view %d height %d: unexpected static hairline under subtitle: %q", view, height, stripEscapes(body[2]))
			}
			if last := strings.TrimSpace(stripEscapes(body[height-1])); last != "" {
				t.Fatalf("view %d height %d: content reaches the last body row: %q", view, height, last)
			}
		}
	}
}
