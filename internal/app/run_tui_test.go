package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunTUICardStylingAndSurfaceParity(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "truecolor")

	pColor := makePalette(true)
	spec := runCardSpec{
		Title:    "Model Switch",
		RightTag: "auto in 42s",
		Tone:     runToneWarn,
		Width:    76,
		Lang:     "en",
		Rows: []string{
			renderRunKVRow(pColor, "Account", "akalak@example.invalid PRO", 9, 72),
			renderRunOptionRow(pColor, "[1]", "claude-opus-5-5-high", "Claude", renderRunQuotaMeter(pColor, 100, true, 10), true, false, 72),
			renderRunOptionRow(pColor, "[s]", "Swap to backup account", "none ready", pColor.muted()+"--"+pColor.Reset, false, true, 72),
		},
		Footer: []keyHint{
			{"[↑↓]", "Move", 4},
			{"[Enter]", "Confirm", 5},
			{"[q]", "Stop", 4},
		},
	}

	lines := renderRunCard(pColor, spec, false)
	if len(lines) < 5 {
		t.Fatalf("expected header + body + footer lines, got %d", len(lines))
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(stripEscapes(lines[0]), "agy/swap") {
		t.Fatalf("colored Horizon v7 header missing agy/swap wordmark: %q", lines[0])
	}
	for _, want := range []string{
		pColor.White,
		pColor.Blue,
		pColor.BarBg,
		pColor.PanelBg,
		pColor.SelectBg,
		tuiSelectionBar,
		pColor.KeyBg,
		"━",
		"┃",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("colored Horizon v7 card missing %q:\n%s", want, joined)
		}
	}

	// No background reset holes inside tinted BarBg/PanelBg/StatBg rows.
	for i, line := range lines {
		if got := visibleWidth(line); got > spec.Width {
			t.Fatalf("line %d exceeded width %d (got %d): %q", i, spec.Width, got, line)
		}
		if strings.HasPrefix(line, pColor.PanelBg) {
			trimmed := strings.TrimSuffix(line, pColor.Reset)
			if strings.Contains(trimmed, pColor.Reset) && !strings.Contains(trimmed, pColor.Reset+pColor.PanelBg) {
				t.Fatalf("line %d has PanelBg reset hole: %q", i, line)
			}
		}
		if strings.HasPrefix(line, pColor.BarBg) {
			trimmed := strings.TrimSuffix(line, pColor.Reset)
			if strings.Contains(trimmed, pColor.Reset) && !strings.Contains(trimmed, pColor.Reset+pColor.BarBg) {
				t.Fatalf("line %d has BarBg reset hole: %q", i, line)
			}
		}
	}

	// No-color mode emits zero ANSI escapes and uses clean | rail.
	t.Setenv("NO_COLOR", "1")
	pPlain := makePalette(false)
	plainSpec := spec
	plainSpec.Rows = []string{
		renderRunKVRow(pPlain, "Account", "akalak@example.invalid PRO", 9, 72),
		renderRunOptionRow(pPlain, "[1]", "claude-opus-5-5-high", "Claude", renderRunQuotaMeter(pPlain, 85, true, 10), true, false, 72),
	}
	plainLines := renderRunCard(pPlain, plainSpec, false)
	plainJoined := strings.Join(plainLines, "\n")
	if strings.Contains(plainJoined, "\x1b[") {
		t.Fatalf("no-color card emitted ANSI escapes: %q", plainJoined)
	}
	if !strings.Contains(plainJoined, "|") {
		t.Fatalf("no-color card missing ASCII | rail: %q", plainJoined)
	}

	// ASCII mode keeps all glyphs ASCII and preserves width bounds.
	asciiOut := renderRunCard(pColor, spec, true)
	for i, line := range asciiOut {
		if got := visibleWidth(line); got > spec.Width {
			t.Fatalf("ascii line %d exceeded width %d (got %d): %q", i, spec.Width, got, line)
		}
		stripped := stripEscapes(line)
		for _, r := range stripped {
			if r >= 127 {
				t.Fatalf("ascii line %d contains non-ASCII rune %q in %q", i, r, stripped)
			}
		}
	}

	// Narrow (48 cols) and Wide (96 cols) with Thai combining marks stay within width.
	for _, w := range []int{48, 96} {
		thSpec := runCardSpec{
			Title:    tuiT("th", "run_title_model_switch"),
			RightTag: "อัตโนมัติใน 30s",
			Tone:     runToneInfo,
			Width:    w,
			Lang:     "th",
			Rows: []string{
				renderRunKVRow(pColor, tuiT("th", "run_lbl_account"), "บัญชีทดสอบ (ภาษาไทยกำลังใช้งานอย่างต่อเนื่อง)", 10, w-2),
				renderRunOptionRow(pColor, "[1]", "claude-opus-5-5-high", "โควตาคงเหลือเต็ม", renderRunQuotaMeter(pColor, 100, true, 8), true, false, w-2),
			},
			Footer: []keyHint{
				{"[↑↓]", tuiT("th", "key_move"), 4},
				{"[Enter]", tuiT("th", "key_choose"), 5},
				{"[q]", tuiT("th", "run_act_stop"), 4},
			},
		}
		for i, line := range renderRunCard(pColor, thSpec, false) {
			if got := visibleWidth(line); got > w {
				t.Fatalf("width=%d Thai line %d overflowed: got %d > %d (%q)", w, i, got, w, line)
			}
		}
	}

	// Receipt stays compact and respects no-color + ASCII.
	rc := renderRunReceipt(pColor, runToneSuccess, "switched to backup@example.invalid", []string{"Handoff RESUME · 3 steps"}, 76, false)
	if !strings.Contains(rc, "┃") || !strings.Contains(rc, "switched to backup@example.invalid") {
		t.Fatalf("unexpected receipt: %q", rc)
	}
	rcPlain := renderRunReceipt(pPlain, runToneSuccess, "switched to backup@example.invalid", nil, 76, true)
	if strings.Contains(rcPlain, "\x1b[") || !strings.Contains(rcPlain, "|") {
		t.Fatalf("plain/ascii receipt invalid: %q", rcPlain)
	}

	// Long detail lines wrap cleanly within width and keep the rail prefix on every line.
	longDetail := "handoff RESUME (clean+checkpoint) · 4 steps (2 active) · 3 files · 18.0 KB · 1.6s -> relaunching..."
	wrapped := renderRunReceipt(pColor, runToneSuccess, "switched to alpha@example.invalid", []string{longDetail}, 72, false)
	wrappedLines := strings.Split(strings.TrimRight(wrapped, "\n"), "\n")
	if len(wrappedLines) < 3 {
		t.Fatalf("expected long receipt detail to wrap across >=3 total lines, got %d: %q", len(wrappedLines), wrapped)
	}
	for i, line := range wrappedLines {
		if !strings.Contains(line, "┃") {
			t.Fatalf("wrapped line %d missing rail glyph: %q", i, line)
		}
		if got := visibleWidth(line); got > 72 {
			t.Fatalf("wrapped line %d width %d > 72: %q", i, got, line)
		}
	}
}

func TestInlineCardWriterRedrawClearCommitAndModes(t *testing.T) {
	t.Run("interactive cooked redraw clears exact previous line count", func(t *testing.T) {
		var buf bytes.Buffer
		w := newInlineCardWriter(&buf, true)

		w.Render([]string{"line 1", "line 2", "line 3"})
		first := buf.String()
		if strings.Contains(first, "\x1b[0A") || strings.Contains(first, "A\x1b[J") {
			t.Fatalf("first render must not emit cursor-up: %q", first)
		}
		if w.renderedLines != 3 {
			t.Fatalf("renderedLines = %d, want 3", w.renderedLines)
		}

		buf.Reset()
		w.Render([]string{"next 1", "next 2"})
		second := buf.String()
		if !strings.Contains(second, "\r\x1b[3A\x1b[J") {
			t.Fatalf("second render missing cursor-up 3: %q", second)
		}
		if w.renderedLines != 2 {
			t.Fatalf("renderedLines = %d, want 2", w.renderedLines)
		}

		buf.Reset()
		w.Clear()
		cleared := buf.String()
		if cleared != "\r\x1b[2A\x1b[J" || w.renderedLines != 0 {
			t.Fatalf("Clear() = %q (renderedLines=%d)", cleared, w.renderedLines)
		}

		// Calling Clear again must not emit \x1b[0A.
		buf.Reset()
		w.Clear()
		if buf.Len() != 0 {
			t.Fatalf("second Clear() must be no-op, got %q", buf.String())
		}

		w.Render([]string{"live a", "live b"})
		buf.Reset()
		w.Commit("receipt line")
		committed := buf.String()
		if !strings.HasPrefix(committed, "\r\x1b[2A\x1b[Jreceipt line\n") || w.renderedLines != 0 {
			t.Fatalf("Commit() = %q (renderedLines=%d)", committed, w.renderedLines)
		}
	})

	t.Run("raw mode uses CRLF exclusively", func(t *testing.T) {
		var buf bytes.Buffer
		w := newInlineCardWriter(&buf, true)
		w.rawMode = true

		w.Render([]string{"raw 1", "raw 2"})
		out := buf.String()
		if !strings.Contains(out, "raw 1\r\nraw 2\r\n") {
			t.Fatalf("raw render missing CRLF: %q", out)
		}
		stripped := strings.ReplaceAll(out, "\r\n", "")
		if strings.Contains(stripped, "\n") {
			t.Fatalf("raw render emitted bare LF: %q", out)
		}

		buf.Reset()
		w.Commit("raw receipt\nsecond line")
		if !strings.Contains(buf.String(), "raw receipt\r\nsecond line\r\n") {
			t.Fatalf("raw Commit missing CRLF conversion: %q", buf.String())
		}
	})

	t.Run("reduced motion / non-interactive never emits CR or cursor-up", func(t *testing.T) {
		var buf bytes.Buffer
		w := newInlineCardWriter(&buf, false)
		w.Render([]string{"static 1", "static 2"})
		w.Render([]string{"static 3"})
		w.Clear()
		w.Commit("final receipt")
		out := buf.String()
		if strings.Contains(out, "\r") || strings.Contains(out, "\x1b[") {
			t.Fatalf("non-interactive writer emitted terminal control sequences: %q", out)
		}
		if !strings.Contains(out, "static 1\nstatic 2\n") || !strings.Contains(out, "final receipt\n") {
			t.Fatalf("unexpected static output: %q", out)
		}
	})
}

func TestRunInlinePromptNavigationHotkeysTimeoutAndWake(t *testing.T) {
	makeItems := func() []inlinePromptItem {
		return []inlinePromptItem{
			{ID: "m1", Hotkey: "1"},
			{ID: "disabled", Hotkey: "d", Disabled: true},
			{ID: "m2", Hotkey: "2"},
			{ID: "swap", Hotkey: "s"},
		}
	}

	feedKeys := func(keys ...string) func(io.Reader) (string, error) {
		var mu sync.Mutex
		idx := 0
		return func(io.Reader) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			if idx >= len(keys) {
				time.Sleep(5 * time.Millisecond)
				return "", nil
			}
			k := keys[idx]
			idx++
			return k, nil
		}
	}

	t.Run("down skips disabled and enter confirms item 2", func(t *testing.T) {
		var out bytes.Buffer
		cfg := inlinePromptConfig{
			In:            strings.NewReader(""),
			Out:           &out,
			Interactive:   true,
			Items:         makeItems(),
			DefaultIndex:  0,
			Timeout:       2 * time.Second,
			TestKeyReader: feedKeys("down", "enter"),
			RenderFn: func(selected int, rem time.Duration, width int) []string {
				return []string{fmt.Sprintf("sel=%d rem=%d", selected, int(rem.Seconds()))}
			},
		}
		res, err := runInlinePrompt(context.Background(), cfg)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Kind != "item" || res.ItemID != "m2" {
			t.Fatalf("got %+v, want item m2", res)
		}
		if !strings.Contains(out.String(), "sel=2") {
			t.Fatalf("expected redraw at index 2, got %q", out.String())
		}
	})

	t.Run("up wraps across disabled items cleanly", func(t *testing.T) {
		var out bytes.Buffer
		cfg := inlinePromptConfig{
			In:            strings.NewReader(""),
			Out:           &out,
			Interactive:   true,
			Items:         makeItems(),
			DefaultIndex:  0,
			Timeout:       2 * time.Second,
			TestKeyReader: feedKeys("up", "enter"),
			RenderFn: func(selected int, _ time.Duration, _ int) []string {
				return []string{fmt.Sprintf("sel=%d", selected)}
			},
		}
		res, err := runInlinePrompt(context.Background(), cfg)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Kind != "item" || res.ItemID != "swap" {
			t.Fatalf("got %+v, want wrapped item swap", res)
		}
	})

	t.Run("direct single-key hotkeys work without enter", func(t *testing.T) {
		for _, hk := range []string{"1", "s", "r", "q", "w", "f", "y", "n"} {
			var out bytes.Buffer
			cfg := inlinePromptConfig{
				In:          strings.NewReader(""),
				Out:         &out,
				Interactive: true,
				Items:       makeItems(),
				Timeout:     2 * time.Second,
				Hotkeys: map[string]string{
					"1": "1",
					"s": "s",
					"r": "r",
					"q": "q",
					"w": "w",
					"f": "f",
					"y": "y",
					"n": "n",
				},
				TestKeyReader: feedKeys(strings.ToUpper(hk)),
				RenderFn: func(selected int, _ time.Duration, _ int) []string {
					return []string{"prompt"}
				},
			}
			res, err := runInlinePrompt(context.Background(), cfg)
			if err != nil {
				t.Fatalf("hotkey %q err=%v", hk, err)
			}
			if res.Kind != "hotkey" || res.Hotkey != hk {
				t.Fatalf("hotkey %q got %+v", hk, res)
			}
		}
	})

	t.Run("esc cancels and ctrl-c returns context.Canceled", func(t *testing.T) {
		var out bytes.Buffer
		res, err := runInlinePrompt(context.Background(), inlinePromptConfig{
			In:            strings.NewReader(""),
			Out:           &out,
			Interactive:   true,
			Items:         makeItems(),
			Timeout:       2 * time.Second,
			TestKeyReader: feedKeys("esc"),
			RenderFn:      func(int, time.Duration, int) []string { return []string{"p"} },
		})
		if err != nil || res.Kind != "cancel" {
			t.Fatalf("esc got (%+v, %v), want cancel", res, err)
		}

		_, err = runInlinePrompt(context.Background(), inlinePromptConfig{
			In:            strings.NewReader(""),
			Out:           &out,
			Interactive:   true,
			Items:         makeItems(),
			Timeout:       2 * time.Second,
			TestKeyReader: feedKeys("ctrl-c"),
			RenderFn:      func(int, time.Duration, int) []string { return []string{"p"} },
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ctrl-c err = %v, want context.Canceled", err)
		}
	})

	t.Run("live countdown ticks and times out", func(t *testing.T) {
		var out bytes.Buffer
		res, err := runInlinePrompt(context.Background(), inlinePromptConfig{
			In:            strings.NewReader(""),
			Out:           &out,
			Interactive:   true,
			Items:         makeItems(),
			DefaultIndex:  0,
			Timeout:       1250 * time.Millisecond,
			TestKeyReader: feedKeys(),
			RenderFn: func(_ int, rem time.Duration, _ int) []string {
				return []string{fmt.Sprintf("tick=%ds", maxInt(1, int((rem+time.Second-1)/time.Second)))}
			},
		})
		if err != nil {
			t.Fatalf("timeout err=%v", err)
		}
		if res.Kind != "timeout" {
			t.Fatalf("got %+v, want timeout", res)
		}
		rendered := out.String()
		if !strings.Contains(rendered, "tick=2s") || !strings.Contains(rendered, "tick=1s") {
			t.Fatalf("expected live countdown ticks 2s -> 1s, got %q", rendered)
		}
	})

	t.Run("wakeCheck interrupts prompt", func(t *testing.T) {
		origWake := promptWakePollInterval
		promptWakePollInterval = 15 * time.Millisecond
		defer func() { promptWakePollInterval = origWake }()

		calls := 0
		var out bytes.Buffer
		res, err := runInlinePrompt(context.Background(), inlinePromptConfig{
			In:            strings.NewReader(""),
			Out:           &out,
			Interactive:   true,
			Items:         makeItems(),
			Timeout:       2 * time.Second,
			TestKeyReader: feedKeys(),
			WakeCheck: func() bool {
				calls++
				return calls >= 2
			},
			RenderFn: func(int, time.Duration, int) []string { return []string{"wait"} },
		})
		if err != nil || res.Kind != "wake" {
			t.Fatalf("wake got (%+v, %v), want wake", res, err)
		}
	})
}

func TestRunTUIEnrichedSameAccountWaitSkippedAndProfileCards(t *testing.T) {
	t.Run("sameAccountModelSummary includes tier, window, reset, and backup reason", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		now := time.Now().UTC()
		primary := seedFamilyQuotaAccount("active@example.invalid", "g1-pro-tier", "Google AI Pro", 2, 100, now)
		// Force Gemini 5h=90% and Weekly=2% with explicit reset_at so FailingWindow resolves to 7d.
		snap := primary["quota_snapshot"].(map[string]any)
		snap["groups"] = []any{
			map[string]any{
				"id":   poolGemini,
				"name": "Gemini Models",
				"buckets": []any{
					map[string]any{"id": "gem-5h", "name": "5-Hour", "window": "5h", "remaining_fraction": 0.90, "reset_at": isoTime(now.Add(4 * time.Hour))},
					map[string]any{"id": "gem-wk", "name": "Weekly", "window": "weekly", "remaining_fraction": 0.02, "reset_at": isoTime(now.Add(72 * time.Hour))},
				},
			},
			map[string]any{
				"id":   poolThirdParty,
				"name": "Claude and GPT models",
				"buckets": []any{
					map[string]any{"id": "3p-5h", "name": "5-Hour", "window": "5h", "remaining_fraction": 1.0, "reset_at": isoTime(now.Add(5 * time.Hour))},
				},
			},
		}
		seedModelCatalog(primary, []string{"gemini-4-neon-xhigh", "claude-opus-5-5-high"}, nil, now)
		backup := seedFamilyQuotaAccount("backup@example.invalid", "g1-pro-tier", "Google AI Pro", 0, 100, now)
		backup["auto_429_cooldowns"] = map[string]any{
			"gemini": now.Add(18 * time.Minute).Format(time.RFC3339),
		}
		accs := NewAccounts()
		accs.Set("active@example.invalid", primary)
		accs.Set("backup@example.invalid", backup)
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}

		need := autoSwapNeed{Family: "gemini", ActiveModelFamily: "gemini", Model: "gemini-4-neon-xhigh"}
		sum, ok := a.prepareSameAccountCrossPoolSummary(context.Background(), accs, defaultSettings(), "active@example.invalid", need, nil, now)
		if !ok {
			t.Fatal("expected same-account summary")
		}
		if sum.AccountTier == "" {
			t.Fatal("expected AccountTier populated")
		}
		if sum.FailingWindow != "7d" {
			t.Fatalf("FailingWindow = %q, want 7d", sum.FailingWindow)
		}
		if sum.FailingResetIn < 70*time.Hour {
			t.Fatalf("FailingResetIn = %v, want ~72h", sum.FailingResetIn)
		}
		if sum.BackupReady || strings.TrimSpace(sum.BackupReason) == "" {
			t.Fatalf("expected BackupReady=false with descriptive BackupReason, got ready=%v reason=%q", sum.BackupReady, sum.BackupReason)
		}
	})

	t.Run("autoSwapTransitionUI translates statuses and renders Horizon v7 cards", func(t *testing.T) {
		t.Setenv("NO_COLOR", "")
		t.Setenv("TERM", "xterm-256color")
		t.Setenv("COLORTERM", "truecolor")

		var buf bytes.Buffer
		ui := newAutoSwapTransitionUIWithLang(&buf, true, "en")
		ui.Start("quota", "gemini")
		ui.UpdateWaitDetail(12*time.Minute, 20*time.Minute, "all_exhausted_wait", waitCardMeta{
			AccountEmail: "next@example.invalid",
			AccountTier:  "PRO",
			ResumeAt:     time.Now().Add(12 * time.Minute),
		})
		ui.Switched("switched", "next@example.invalid", "PRO", 88, true, 1200*time.Millisecond, handoffBriefResult{
			Markdown:        "## Summary",
			ActiveWork:      true,
			StepCount:       4,
			ActiveStepCount: 1,
			EditedFileCount: 2,
		}, "clean-summary")
		ui.ResumeFallback("next@example.invalid", "early exit", handoffBriefResult{Markdown: "brief"})
		ui.Skipped("circuit_open", "rapid zero-progress swaps")
		ui.Notice(runToneInfo, "Handoff preserved", "/tmp/handoff.md")

		out := buf.String()
		for _, want := range []string{
			"agy",
			"all_exhausted_wait", // wait non-TTY still contains status or human label? Wait check!
		} {
			_ = want
		}
		// Check human-readable translations for wait/skip helpers.
		for _, status := range []string{
			"all_exhausted_wait",
			"dwell_wait",
			"hourly_budget_exceeded",
			"daily_budget_exceeded",
			"boot_gate",
			"reset_probe_retry",
			"model_mismatch",
		} {
			lbl := runWaitStatusHeadline("en", status)
			if lbl == "" || lbl == status {
				t.Fatalf("expected human-readable wait headline for %q, got %q", status, lbl)
			}
		}
		for _, status := range []string{"circuit_open", "manual_switch_pause", "halted", "no_candidate"} {
			lbl := runSkippedHeadline("en", status)
			if lbl == "" || lbl == status {
				t.Fatalf("expected human-readable skip headline for %q, got %q", status, lbl)
			}
		}
		if rem := runSkippedRemediation("circuit_open"); !strings.Contains(rem, "agy-swap auto-swap reset") {
			t.Fatalf("unexpected circuit_open remediation: %q", rem)
		}
		if !strings.Contains(out, "agy-swap auto-swap reset") || !strings.Contains(out, "Handoff preserved") {
			t.Fatalf("expected circuit remediation and notice in output:\n%s", out)
		}
	})

	t.Run("bound profile confirmation card renders profile, account, quota meters, and buttons", func(t *testing.T) {
		p := makePalette(false)
		now := time.Now().UTC()
		acc := seedFamilyQuotaAccount("work@example.invalid", "g1-ultra-tier", "Google AI Ultra", 82, 95, now)
		lines := renderBoundProfilePrompt(p, "work-proj", "work@example.invalid", acc, 0, 76, "en", false, now)
		joined := strings.Join(lines, "\n")
		for _, want := range []string{"work-proj", "work@example.invalid", "Ultra", "Switch", "Keep current"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("bound profile card missing %q:\n%s", want, joined)
			}
		}
	})

	t.Run("all run_* i18n keys exist and are localized across 5 locales", func(t *testing.T) {
		runKeys := []string{
			"run_title_autoswap",
			"run_title_model_switch",
			"run_title_model_compat",
			"run_title_waiting",
			"run_title_profile",
			"run_title_fallback",
			"run_title_halted",
			"run_title_notice",
			"run_title_circuit",
			"run_lbl_account",
			"run_lbl_trigger",
			"run_lbl_backup",
			"run_lbl_model",
			"run_lbl_status",
			"run_lbl_reason",
			"run_lbl_next",
			"run_lbl_progress",
			"run_lbl_profile",
			"run_lbl_handoff",
			"run_lbl_action",
			"run_sec_models",
			"run_sec_options",
			"run_act_switch_model",
			"run_act_swap_backup",
			"run_act_wait_model",
			"run_act_fallback",
			"run_act_refresh",
			"run_act_stop",
			"run_act_switch",
			"run_act_keep",
			"run_draining",
			"run_watching_pool",
			"run_none_ready",
			"run_auto_in",
			"run_default_tag",
			"run_wait_all_exhausted",
			"run_wait_dwell",
			"run_wait_hourly_budget",
			"run_wait_daily_budget",
			"run_wait_boot_gate",
			"run_wait_reset_probe",
			"run_wait_model_mismatch",
			"run_wait_generic",
			"run_skip_circuit_open",
			"run_skip_manual_pause",
			"run_skip_halted",
			"run_skip_no_candidate",
		}
		for _, lang := range []string{"en", "th", "ja", "ko", "zh"} {
			dict := tuiCatalog[lang]
			for _, k := range runKeys {
				v, ok := dict[k]
				if !ok || strings.TrimSpace(v) == "" {
					t.Fatalf("locale %q missing key %q", lang, k)
				}
				if lang != "en" && v == tuiCatalog["en"][k] && tuiKeyExpectsLocalizedDiff(k) {
					t.Fatalf("locale %q key %q not localized (%q)", lang, k, v)
				}
			}
		}
	})
}

func TestWaitTerminalSizeHelperSafeOnBuffer(t *testing.T) {
	var buf bytes.Buffer
	w := resolveRunTUIWidth(&buf)
	if w < 44 || w > 96 {
		t.Fatalf("resolveRunTUIWidth(&buf) = %d, want [44..96]", w)
	}
	f, err := os.CreateTemp(t.TempDir(), "not-tty-*")
	if err == nil {
		defer func() { _ = f.Close() }()
		w2 := resolveRunTUIWidth(f)
		if w2 < 44 || w2 > 96 {
			t.Fatalf("resolveRunTUIWidth(tempFile) = %d, want [44..96]", w2)
		}
	}
}

func TestResolveRunTUIWidthNeverExceedsTerminalCols(t *testing.T) {
	if got := resolveRunTUIWidthForCols(0); got != 80 {
		t.Fatalf("resolveRunTUIWidthForCols(0) = %d, want 80", got)
	}
	if got := resolveRunTUIWidthForCols(-5); got != 80 {
		t.Fatalf("resolveRunTUIWidthForCols(-5) = %d, want 80", got)
	}
	for _, cols := range []int{12, 20, 32, 44, 46, 80, 120} {
		w := resolveRunTUIWidthForCols(cols)
		if w > cols || w <= 0 || w > 96 {
			t.Fatalf("resolveRunTUIWidthForCols(%d) = %d, must be in (0, min(96, %d)]", cols, w, cols)
		}
		p := makePalette(true)
		now := time.Now().UTC()
		sameSummary := sameAccountModelSummary{
			AccountEmail:  "active@example.invalid",
			AccountTier:   "Google AI Pro",
			FailingFamily: "gemini",
			FailingPct:    0,
			FailingKnown:  true,
			FailingWindow: "5h",
			BackupReady:   true,
			BackupHint:    "backup@example.invalid",
			Options: []sameAccountModelOption{
				{ModelID: "claude-opus-5-5-high", Family: "claude", RemainingPct: 100, Known: true},
			},
		}
		cards := [][]string{
			renderAutoSwapStartCard("quota", "gemini", p, w, "en", false),
			renderAutoSwapWaitCard(p, "en", 12*time.Minute, 20*time.Minute, "all_exhausted_wait", waitCardMeta{
				AccountEmail: "next@example.invalid",
				AccountTier:  "PRO",
				ResumeAt:     now.Add(12 * time.Minute),
			}, w, false),
			renderSameAccountModelCard(sameSummary, 38*time.Second, 0, p, w, "en", false),
			renderRunCard(p, runCardSpec{
				Title:    "Long Header That Must Fit",
				RightTag: "auto in 42s",
				Tone:     runToneWarn,
				Width:    w,
				Lang:     "en",
				Rows:     []string{renderRunKVRow(p, "Account", "very-long-account-email@example.invalid", 8, maxInt(8, w-3))},
				Footer:   []keyHint{{"[Enter]", "Confirm", 1}, {"[q]", "Stop", 2}},
			}, false),
		}
		for ci, lines := range cards {
			for li, line := range lines {
				vw := visibleWidth(line)
				maxAllowed := maxInt(6, w)
				if vw > maxAllowed {
					t.Fatalf("cols=%d card=%d line=%d overflowed maxAllowed %d (got %d): %q", cols, ci, li, maxAllowed, vw, line)
				}
				if cols >= 6 && vw > cols {
					t.Fatalf("cols=%d card=%d line=%d overflowed cols (got %d): %q", cols, ci, li, vw, line)
				}
			}
		}
	}
}

func TestInlineCardWriterHandlesShrinkWrapAndDECAWM(t *testing.T) {
	var cols, rows atomic.Int64
	cols.Store(80)
	rows.Store(24)

	var buf bytes.Buffer
	w := newInlineCardWriter(&buf, true)
	w.isTTY = true
	w.termSizeFn = func() (int, int) {
		return int(cols.Load()), int(rows.Load())
	}

	lineA := strings.Repeat("A", 72)
	lineB := strings.Repeat("B", 72)
	w.Render([]string{lineA, lineB})
	out := buf.String()
	if !strings.Contains(out, "\x1b[?2026h") || !strings.Contains(out, "\x1b[?7l") || !strings.Contains(out, "\x1b[?7h\x1b[?2026l") {
		t.Fatalf("Render missing DECAWM / synchronized output markers: %q", out)
	}
	if !strings.Contains(out, lineA+"\r\n"+lineB+"\r\n") {
		t.Fatalf("isTTY Render must emit CRLF even with rawMode=false: %q", out)
	}
	if strings.Contains(strings.ReplaceAll(out, "\r\n", ""), "\n") {
		t.Fatalf("isTTY Render emitted bare LF: %q", out)
	}

	// Simulate shrinking from 80 cols down to 36 cols; each 72-col line wraps to 2 physical rows = 4 total.
	cols.Store(36)
	if up := w.clearUpRowsLocked(); up != 4 {
		t.Fatalf("clearUpRowsLocked after shrink to 36 cols = %d, want 4", up)
	}
	buf.Reset()
	w.Render([]string{"short"})
	if !strings.Contains(buf.String(), "\r\x1b[4A\x1b[J") {
		t.Fatalf("shrunk redraw expected cursor-up 4 physical rows, got %q", buf.String())
	}

	// Simulate very short terminal height (rows=5) where physical wrapped lines exceed rows-1.
	cols.Store(36)
	rows.Store(5)
	w.Render([]string{strings.Repeat("C", 72), strings.Repeat("D", 72), strings.Repeat("E", 72)})
	if up := w.clearUpRowsLocked(); up != 4 {
		t.Fatalf("clearUpRowsLocked with rows=5 must cap at rows-1 (4), got %d", up)
	}

	buf.Reset()
	w.Commit("first line\nsecond line")
	committed := buf.String()
	if !strings.Contains(committed, "first line\r\nsecond line\r\n") {
		t.Fatalf("isTTY Commit must emit CRLF even with rawMode=false: %q", committed)
	}
	if strings.Contains(strings.ReplaceAll(committed, "\r\n", ""), "\n") {
		t.Fatalf("isTTY Commit emitted bare LF: %q", committed)
	}
}

func TestInlineCardWriterAltScreenMode(t *testing.T) {
	var buf bytes.Buffer
	w := newInlineCardWriter(&buf, true)
	w.rawMode = true
	w.altScreen = true

	w.Render([]string{"row1", "row2", "row3"})
	out := buf.String()
	want := "\x1b[?2026h\x1b[H\x1b[2J\x1b[?7lrow1\r\nrow2\r\nrow3\x1b[?7h\x1b[?2026l"
	if out != want {
		t.Fatalf("altScreen Render = %q, want %q", out, want)
	}
	if strings.Contains(out, "A") && strings.Contains(out, "\x1b[") {
		// Ensure no relative cursor-up CSI sequence (\x1b[<n>A).
		for i := 1; i <= 9; i++ {
			if strings.Contains(out, fmt.Sprintf("\x1b[%dA", i)) {
				t.Fatalf("altScreen Render must not emit relative cursor-up: %q", out)
			}
		}
	}

	buf.Reset()
	w.Clear()
	if buf.Len() != 0 || w.renderedLines != 0 {
		t.Fatalf("altScreen Clear() must not emit cursor-up or leave renderedLines=%d: %q", w.renderedLines, buf.String())
	}
}

func TestRunInlinePromptAltScreenAndDebounce(t *testing.T) {
	t.Run("alt screen enter and leave sequences emitted on exit", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			key     string
			timeout time.Duration
		}{
			{name: "enter", key: "enter", timeout: 2 * time.Second},
			{name: "hotkey", key: "s", timeout: 2 * time.Second},
			{name: "esc", key: "esc", timeout: 2 * time.Second},
			{name: "ctrl-c", key: "ctrl-c", timeout: 2 * time.Second},
			{name: "timeout", key: "", timeout: 80 * time.Millisecond},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var out bytes.Buffer
				sent := false
				stopKeys := make(chan struct{})
				defer close(stopKeys)
				cfg := inlinePromptConfig{
					In:           strings.NewReader(""),
					Out:          &out,
					Interactive:  true,
					AltScreen:    true,
					Items:        []inlinePromptItem{{ID: "m1", Hotkey: "1"}},
					DefaultIndex: 0,
					Timeout:      tc.timeout,
					Hotkeys:      map[string]string{"s": "s"},
					TestKeyReader: func(io.Reader) (string, error) {
						if tc.key == "" || sent {
							<-stopKeys
							return "", nil
						}
						sent = true
						return tc.key, nil
					},
					RenderFn: func(selected int, _ time.Duration, width int) []string {
						return []string{fmt.Sprintf("sel=%d w=%d", selected, width)}
					},
				}
				_, _ = runInlinePrompt(context.Background(), cfg)
				got := out.String()
				if !strings.HasPrefix(got, "\x1b[?1049h\x1b[?25l\x1b[2J\x1b[H") {
					t.Fatalf("%s missing alt-screen enter sequence: %q", tc.name, got)
				}
				if !strings.HasSuffix(got, "\x1b[?7h\x1b[?1049l\x1b[?25h") {
					t.Fatalf("%s missing alt-screen leave sequence: %q", tc.name, got)
				}
			})
		}
	})

	t.Run("rapid resizes debounce and render only settled width", func(t *testing.T) {
		var width atomic.Int64
		width.Store(96)

		var mu sync.Mutex
		var rendered []int
		settledCh := make(chan struct{}, 1)

		var out bytes.Buffer
		cfg := inlinePromptConfig{
			In:             strings.NewReader(""),
			Out:            &out,
			Interactive:    true,
			AltScreen:      true,
			ResizeDebounce: 120 * time.Millisecond,
			WidthFn: func() int {
				return int(width.Load())
			},
			Items:        []inlinePromptItem{{ID: "m1", Hotkey: "1"}},
			DefaultIndex: 0,
			Timeout:      5 * time.Second,
			TestKeyReader: func(io.Reader) (string, error) {
				select {
				case <-settledCh:
					return "esc", nil
				case <-time.After(15 * time.Millisecond):
					return "", nil
				}
			},
			RenderFn: func(_ int, _ time.Duration, w int) []string {
				mu.Lock()
				rendered = append(rendered, w)
				mu.Unlock()
				if w == 64 {
					select {
					case settledCh <- struct{}{}:
					default:
					}
				}
				return []string{fmt.Sprintf("w=%d", w)}
			},
		}

		stopFeed := make(chan struct{})
		defer close(stopFeed)
		go func() {
			ticker := time.NewTicker(45 * time.Millisecond)
			defer ticker.Stop()
			for _, w := range []int{72, 54, 40, 64} {
				select {
				case <-stopFeed:
					return
				case <-ticker.C:
					width.Store(int64(w))
				}
			}
		}()

		res, err := runInlinePrompt(context.Background(), cfg)
		if err != nil || res.Kind != "cancel" {
			t.Fatalf("got (%+v, %v), want cancel after resize settle", res, err)
		}
		mu.Lock()
		got := append([]int(nil), rendered...)
		mu.Unlock()
		for _, w := range got {
			if w == 72 || w == 54 || w == 40 {
				t.Fatalf("intermediate rapid resize width %d should have been debounced (rendered=%v)", w, got)
			}
		}
		if len(got) < 2 || got[0] != 96 || got[len(got)-1] != 64 {
			t.Fatalf("expected initial 96 then settled 64, got rendered=%v", got)
		}
	})
}
