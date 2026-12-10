package app

import (
	"strings"
	"testing"
	"time"
)

func mastheadTestApp(ver string) *Application {
	p := makePalette(true)
	return &Application{
		Version:     ver,
		p:           p,
		color:       true,
		renderClock: func() time.Time { return poolNow },
	}
}

func TestMastheadMatrixNoTeleportDoubleLogoOrMissingTabs(t *testing.T) {
	clearTrueColorEnv(t)
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "truecolor")
	a := mastheadTestApp("3.0.2")

	views := []tuiView{tuiViewDashboard, tuiViewProfiles, tuiViewHistory, tuiViewSettings, tuiViewDoctor, tuiViewBackup}
	emails := []string{
		"",
		"work@studio.dev",
		"alpha@example.invalid",
		"developer.name@example.io",
		"very.long.developer.account@company.example.com",
	}
	updates := []string{"", "3.0.3"}

	for _, langInfo := range tuiLangOrder {
		lang := langInfo.Code
		subtitle := tuiT(lang, "subtitle")
		for fw := 48; fw <= 120; fw++ {
			g := newTUIGeometry(fw-2, 34)
			for _, upd := range updates {
				for _, email := range emails {
					var baselineTabX int
					var baselineSubCol int
					for vIdx, view := range views {
						state := newTUIState(NewAccounts(), "")
						state.lang = lang
						state.langIndex = tuiLangIndexFor(lang)
						state.view = view
						state.active = email
						state.availableUpdate = upd

						rows, hits := a.tuiMastheadLinesWithHits("3.0.2", state, g, false)
						if len(rows) != 2 {
							t.Fatalf("lang=%s fw=%d view=%d email=%q upd=%q: rows=%d, want 2", lang, fw, view, email, upd, len(rows))
						}
						for rIdx, row := range rows {
							if w := visibleWidth(row); w != fw {
								t.Fatalf("lang=%s fw=%d view=%d row %d width=%d, want %d: %q", lang, fw, view, rIdx, w, fw, row)
							}
						}
						plain0 := stripEscapes(rows[0])
						plain1 := stripEscapes(rows[1])

						// 1. Subtitle must never teleport to the right of the tab underline (3+ consecutive '━').
						if subIdx := strings.Index(plain1, subtitle); subIdx >= 0 {
							if barIdx := strings.Index(plain1, "━━━"); barIdx >= 0 && subIdx > barIdx {
								t.Fatalf("lang=%s fw=%d view=%d email=%q upd=%q: subtitle teleported right of underline:\n%s\n%s",
									lang, fw, view, email, upd, plain0, plain1)
							}
						}

						// 2. Zero double logo: compact mark on row 0 must never coexist with row 1 mark.
						if strings.Contains(plain0, "┗━●") && strings.Contains(plain1, "┗") {
							t.Fatalf("lang=%s fw=%d view=%d email=%q upd=%q: double stacked logo:\n%s\n%s",
								lang, fw, view, email, upd, plain0, plain1)
						}

						// 3. Collect tab and language chip hitboxes.
						var tabHits []tuiHit
						var langHits []tuiHit
						for _, h := range hits {
							switch h.kind {
							case hitTab:
								tabHits = append(tabHits, h)
							case hitChip:
								if h.key == "L" {
									langHits = append(langHits, h)
								}
							}
						}
						if fw >= 68 {
							if len(tabHits) != 6 {
								t.Fatalf("lang=%s fw=%d view=%d email=%q upd=%q: got %d tab hits, want 6\n%s\n%s",
									lang, fw, view, email, upd, len(tabHits), plain0, plain1)
							}
							// Desktop tabX and subtitle start column must stay invariant across all 6 tabs.
							firstTabX := tabHits[0].left
							subCol := strings.Index(plain1, subtitle)
							if vIdx == 0 {
								baselineTabX = firstTabX
								baselineSubCol = subCol
							} else {
								if firstTabX != baselineTabX {
									t.Fatalf("lang=%s fw=%d view=%d email=%q upd=%q: tabX jumped %d -> %d",
										lang, fw, view, email, upd, baselineTabX, firstTabX)
								}
								if subCol != baselineSubCol {
									t.Fatalf("lang=%s fw=%d view=%d email=%q upd=%q: subtitle col jumped %d -> %d",
										lang, fw, view, email, upd, baselineSubCol, subCol)
								}
							}
						} else if len(tabHits) != 6 {
							t.Fatalf("lang=%s fw=%d view=%d email=%q upd=%q: compact masthead got %d tab hits, want 6\n%s\n%s",
								lang, fw, view, email, upd, len(tabHits), plain0, plain1)
						}

						// 4. Language chip hit target must never overlap any tab hit target,
						// and when registered must correspond to an actual L:XX chip on row 0.
						for _, lh := range langHits {
							for _, th := range tabHits {
								rowOverlap := lh.top < th.bottom && th.top < lh.bottom
								colOverlap := lh.left < th.right && th.left < lh.right
								if rowOverlap && colOverlap {
									t.Fatalf("lang=%s fw=%d view=%d: hitChip(L) %+v overlaps hitTab(%s) %+v\n%s",
										lang, fw, view, lh, th.key, th, plain0)
								}
							}
							chipSlice := visibleSpan(plain0, lh.left, lh.right)
							if !strings.Contains(chipSlice, "L:") {
								t.Fatalf("lang=%s fw=%d view=%d: phantom hitChip(L) at [%d,%d) saw %q in %q",
									lang, fw, view, lh.left, lh.right, chipSlice, plain0)
							}
						}
					}
				}
			}
		}
	}
}

func TestMastheadLongEmailStaysVisibleWithoutEllipsis(t *testing.T) {
	clearTrueColorEnv(t)
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "truecolor")
	a := mastheadTestApp("3.0.2")

	for _, tc := range []struct {
		email     string
		localPart string
	}{
		{"alpha@example.invalid", "alpha"},
		{"developer.name@example.io", "developer.name"},
	} {
		for fw := 101; fw <= 112; fw++ {
			g := newTUIGeometry(fw-2, 34)
			state := newTUIState(NewAccounts(), "")
			state.lang = "en"
			state.active = tc.email
			rows, _ := a.tuiMastheadLinesWithHits("3.0.2", state, g, false)
			plain0 := stripEscapes(rows[0])
			if strings.Contains(plain0, "…") {
				t.Fatalf("fw=%d email=%q: masthead cut with ellipsis: %q", fw, tc.email, plain0)
			}
			if !strings.Contains(plain0, tc.email) && !strings.Contains(plain0, "● "+tc.localPart) {
				t.Fatalf("fw=%d email=%q: masthead dropped email instead of showing full or local-part: %q", fw, tc.email, plain0)
			}
		}
	}
	// At max desktop width (112), 21-25 char emails should show in full without losing subtitle.
	for _, email := range []string{"alpha@example.invalid", "developer.name@example.io"} {
		state := newTUIState(NewAccounts(), "")
		state.active = email
		lines := a.tuiLines(state, 110, 34)
		top := stripEscapes(strings.Join(lines[:3], "\n"))
		if !strings.Contains(top, email) {
			t.Fatalf("fw=112 email=%q: full email missing from masthead:\n%s", email, top)
		}
		if !strings.Contains(top, "Antigravity Console") {
			t.Fatalf("fw=112 email=%q: subtitle missing:\n%s", email, top)
		}
	}
}

func TestEmptyStateSurfacesUnmanagedActiveSession(t *testing.T) {
	clearTrueColorEnv(t)
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "truecolor")
	a := mastheadTestApp("3.0.2")
	state := newTUIState(NewAccounts(), "")
	state.active = "unmanaged@example.invalid"

	plain := stripEscapes(strings.Join(a.tuiLines(state, 98, 34), "\n"))
	if !strings.Contains(plain, "Welcome to agy-swap") {
		t.Fatalf("empty state missing welcome heading:\n%s", plain)
	}
	if !strings.Contains(plain, "unmanaged@example.invalid") {
		t.Fatalf("empty state must surface unmanaged active session email in body:\n%s", plain)
	}
}

func TestEmptyStateDashboardFooterShowsAddAndDropsNoOps(t *testing.T) {
	a := mastheadTestApp("3.0.2")
	state := newTUIState(NewAccounts(), "")
	state.view = tuiViewDashboard

	footer := stripEscapes(a.tuiFooterLines(state, 98)[0])
	if !strings.Contains(footer, "Add") {
		t.Fatalf("empty dashboard footer missing Add action: %q", footer)
	}
	for _, noop := range []string{"Move", "Swap", "Sync"} {
		if strings.Contains(footer, noop) {
			t.Fatalf("empty dashboard footer still renders no-op %q: %q", noop, footer)
		}
	}
}

func TestFitKeycapsDropsOneLowestPriorityHintAtATime(t *testing.T) {
	a := mastheadTestApp("3.0.2")
	hints := []keyHint{
		{"[↑↓]", "Move", 4},
		{"[Enter]", "Swap", 5},
		{"[/]", "Search", 2},
		{"[r]", "Sync", 3},
		{"[^K]", "Palette", 4},
		{"[L]", "EN", 4},
		{"[M]", "Motion", 2},
		{"[?]", "Help", 3},
		{"[q]", "Quit", 5},
	}
	// Full width is 99 cols; at 97 cols only one keep=2 hint (Motion) needs to drop, keeping Search.
	out := stripEscapes(a.fitKeycaps(hints, 97))
	if !strings.Contains(out, "Search") {
		t.Fatalf("fitKeycaps(97) dropped Search unnecessarily: %q", out)
	}
	if strings.Contains(out, "Motion") {
		t.Fatalf("fitKeycaps(97) overflowed or failed to drop Motion: %q", out)
	}
}

func TestEmptyProfilesWithZeroAccountsDoesNotAskForSelectedAccount(t *testing.T) {
	a := mastheadTestApp("3.0.2")
	state := newTUIState(NewAccounts(), "")
	state.view = tuiViewProfiles
	state.settingsLoaded = true

	plain := stripEscapes(strings.Join(a.tuiProfileViewRows(state, 80, 20), "\n"))
	if strings.Contains(plain, "selected account") {
		t.Fatalf("empty profiles with 0 accounts must not reference 'selected account':\n%s", plain)
	}
}

func TestMastheadCenteredIconTabsAndASCIIFallback(t *testing.T) {
	clearTrueColorEnv(t)
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "truecolor")
	a := mastheadTestApp("3.1.0")

	// 1. Desktop (80..112): all 6 icon tabs sit centered inside the content width.
	for _, fw := range []int{80, 96, 112} {
		g := newTUIGeometry(fw-2, 34)
		state := newTUIState(NewAccounts(), "")
		state.lang = "en"
		state.active = "work@studio.dev"
		rows, hits := a.tuiMastheadLinesWithHits("3.1.0", state, g, false)
		var tabs []tuiHit
		for _, h := range hits {
			if h.kind == hitTab {
				tabs = append(tabs, h)
			}
		}
		if len(tabs) != 6 {
			t.Fatalf("desktop fw=%d: got %d hitTab targets, want 6", fw, len(tabs))
		}
		for i := 1; i < len(tabs); i++ {
			if tabs[i].left < tabs[i-1].right {
				t.Fatalf("desktop fw=%d: tab %d overlaps tab %d (%+v vs %+v)", fw, i-1, i, tabs[i-1], tabs[i])
			}
		}
		mid := float64(tabs[0].left+tabs[len(tabs)-1].right) / 2.0
		wantMid := float64(g.contentWidth) / 2.0
		if diff := mid - wantMid; diff < -8 || diff > 8 {
			t.Fatalf("desktop fw=%d: icon tabs midpoint=%.1f not centered near %.1f\n%s", fw, mid, wantMid, stripEscapes(rows[0]))
		}
	}

	// 2. Compact (50x24): all 6 icon tabs render with valid hitboxes and no clipping.
	state := newTUIState(NewAccounts(), "")
	compact := a.tuiLines(state, 48, 24)
	compactTop := stripEscapes(compact[0])
	for _, icon := range []string{"◉", "◫", "◷", "❖", "✚", "▣"} {
		if !strings.Contains(compactTop, icon) {
			t.Fatalf("compact 50x24 masthead missing icon %q:\n%s", icon, compactTop)
		}
	}
	var compactTabs int
	for _, h := range state.hits {
		if h.kind == hitTab {
			compactTabs++
		}
	}
	if compactTabs != 6 {
		t.Fatalf("compact 50x24 recorded %d hitTab targets, want 6", compactTabs)
	}

	// 3. ASCII fallback renders every tab icon as pure printable ASCII without width drift.
	asciiRow := stripEscapes(asciiLine("◉ ◫ ◷ ❖ ✚ ▣"))
	if asciiRow != "o # @ * + B" {
		t.Fatalf("asciiLine(tabs) = %q, want %q", asciiRow, "o # @ * + B")
	}
	for _, r := range asciiRow {
		if r > 126 {
			t.Fatalf("asciiLine(tabs) left non-ASCII rune %q in %q", r, asciiRow)
		}
	}
}

func TestMastheadTabsDisplayLocalizedTextLabelsOnDesktop(t *testing.T) {
	clearTrueColorEnv(t)
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "truecolor")
	a := mastheadTestApp("3.1.0")

	g := newTUIGeometry(110, 34) // fw = 112 desktop
	// 1. No active email (LOCAL): full English labels render beside centered icons.
	state := newTUIState(NewAccounts(), "")
	state.lang = "en"
	rows, hits := a.tuiMastheadLinesWithHits("3.1.0", state, g, false)
	plain0 := stripEscapes(rows[0])
	for _, want := range []string{"◉ Accounts", "◫ Profiles", "◷ History", "❖ Settings", "✚ Doctor", "▣ Backup"} {
		if !strings.Contains(plain0, want) {
			t.Fatalf("desktop LOCAL masthead missing full label %q:\n%s", want, plain0)
		}
	}

	// 2. With standard/long email in EN & TH: every tab still displays a clear word label
	// and active underline width matches the labeled pill width.
	for _, tc := range []struct {
		lang  string
		email string
		wants []string
	}{
		{"en", "work@studio.dev", []string{"◉ ", "◫ ", "◷ ", "❖ ", "✚ ", "▣ ", "Acct", "Prof", "Hist", "Set", "Doc", "Bak"}},
		{"en", "developer.name@example.io", []string{"◉ ", "◫ ", "◷ ", "❖ ", "✚ ", "▣ ", "Bak"}},
		{"th", "work@studio.dev", []string{"◉ บัญชี", "ประวัติ", "ตั้งค่า", "สำรอง"}},
	} {
		st := newTUIState(NewAccounts(), "")
		st.lang = tc.lang
		st.langIndex = tuiLangIndexFor(tc.lang)
		st.active = tc.email
		st.view = tuiViewBackup
		r, h := a.tuiMastheadLinesWithHits("3.1.0", st, g, false)
		p0 := stripEscapes(r[0])
		p1 := stripEscapes(r[1])
		for _, want := range tc.wants {
			if !strings.Contains(p0, want) {
				t.Fatalf("lang=%s email=%q masthead missing %q:\n%s", tc.lang, tc.email, want, p0)
			}
		}
		var backupHit *tuiHit
		for i := range h {
			if h[i].kind == hitTab && h[i].key == "backup" {
				backupHit = &h[i]
				break
			}
		}
		if backupHit == nil || (backupHit.right-backupHit.left) < 6 {
			t.Fatalf("lang=%s email=%q backup tab hitbox too narrow for labeled pill: %+v\n%s", tc.lang, tc.email, backupHit, p0)
		}
		underW := len([]rune(stripEscapes(p1)))
		_ = underW
		if !strings.Contains(p1, strings.Repeat("━", backupHit.right-backupHit.left)) {
			t.Fatalf("lang=%s email=%q underline shorter than labeled pill width (%d):\n%s\n%s",
				tc.lang, tc.email, backupHit.right-backupHit.left, p0, p1)
		}
	}
	_ = hits
}

func TestCompactMastheadDoesNotDuplicateSyncing(t *testing.T) {
	a := mastheadTestApp("3.1.0")
	for _, fw := range []int{48, 56, 67} {
		g := newTUIGeometry(fw-2, 24)
		st := newTUIState(NewAccounts(), "")
		st.lang = "en"
		st.active = "work@studio.dev"
		st.refreshing = true
		rows, _ := a.tuiMastheadLinesWithHits("3.1.0", st, g, false)
		if len(rows) != 2 {
			t.Fatalf("fw=%d: rows=%d, want 2", fw, len(rows))
		}
		p0 := stripEscapes(rows[0])
		p1 := stripEscapes(rows[1])
		syncLabel := tuiT("en", "syncing")
		if strings.Contains(p0, syncLabel) && strings.Contains(p1, syncLabel) {
			t.Fatalf("fw=%d: compact masthead duplicated %q on both rows:\n%s\n%s", fw, syncLabel, p0, p1)
		}
		if !strings.Contains(p0, syncLabel) && !strings.Contains(p1, syncLabel) {
			t.Fatalf("fw=%d: compact masthead omitted %q:\n%s\n%s", fw, syncLabel, p0, p1)
		}
	}
}
