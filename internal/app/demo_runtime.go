package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

type demoRuntimeFixtures struct {
	sameSummary     sameAccountModelSummary
	mismatchSummary modelMismatchSummary
	cleanBrief      handoffBriefResult
	resumeBrief     handoffBriefResult
	waitMeta        waitCardMeta
}

func newDemoRuntimeFixtures(now time.Time) demoRuntimeFixtures {
	return demoRuntimeFixtures{
		sameSummary: sameAccountModelSummary{
			AccountEmail:   "beta@example.invalid",
			AccountTier:    "Ultra",
			FailingFamily:  "claude",
			FailingModel:   "claude-sonnet-4-6",
			FailingPct:     0,
			FailingKnown:   true,
			FailingWindow:  "weekly",
			FailingResetIn: 22*time.Hour + 43*time.Minute,
			Options: []sameAccountModelOption{
				{ModelID: "gemini-4-pro", Family: "gemini", PoolID: "gemini", RemainingPct: 43, Known: true},
				{ModelID: "gemini-4-flash", Family: "gemini", PoolID: "gemini", RemainingPct: 93, Known: true},
			},
			BackupReady: true,
			BackupHint:  "alpha@example.invalid [Pro]",
		},
		mismatchSummary: modelMismatchSummary{
			RequiredModel: "gemini-4-pro",
			CooldownSame: []modelMismatchCandidate{
				{Email: "alpha@example.invalid", Tier: "Pro", Pct: 86, Known: true, Wait: 12*time.Minute + 18*time.Second},
			},
			Fallbacks: []modelMismatchCandidate{
				{
					Email:      "beta@example.invalid",
					Tier:       "Ultra",
					Pct:        93,
					Known:      true,
					Match:      modelMatchAbsent,
					ModelsHint: []string{"claude-sonnet-4-6", "gemini-4-flash"},
				},
			},
		},
		cleanBrief: handoffBriefResult{
			ActiveWork:      true,
			StepCount:       4,
			ActiveStepCount: 2,
			EditedFileCount: 3,
			Markdown:        strings.Repeat("x", 18*1024),
		},
		resumeBrief: handoffBriefResult{
			ActiveWork:      true,
			StepCount:       3,
			ActiveStepCount: 1,
			EditedFileCount: 2,
			Markdown:        strings.Repeat("x", 11*1024),
		},
		waitMeta: waitCardMeta{
			AccountEmail: "alpha@example.invalid",
			AccountTier:  "Pro",
			ResumeAt:     now.Add(15 * time.Minute),
		},
	}
}

func renderDemoRuntimeStatic(out io.Writer, fix demoRuntimeFixtures, p palette, width int, lang string, ascii bool) {
	cards := [][]string{
		renderAutoSwapStartCard("proactive_low_quota", "claude", p, width, lang, ascii),
		renderSameAccountModelCard(fix.sameSummary, 60*time.Second, 0, p, width, lang, ascii),
		renderAutoSwapWaitCard(p, lang, 14*time.Minute+58*time.Second, 20*time.Minute, "all_exhausted_wait", fix.waitMeta, width, ascii),
		renderModelMismatchCard(fix.mismatchSummary, 58*time.Second, true, 0, p, width, lang, ascii),
	}
	for i, card := range cards {
		if i > 0 {
			_, _ = io.WriteString(out, "\n")
		}
		_, _ = io.WriteString(out, strings.Join(card, "\n")+"\n")
	}
	_, _ = io.WriteString(out, "\n"+renderAutoSwapSwitchedReceipt("model_switched", "beta@example.invalid", "Ultra", 93, true, 1200*time.Millisecond, fix.resumeBrief, "resume", p, width, ascii))
	_, _ = io.WriteString(out, renderAutoSwapSwitchedReceipt("switched", "alpha@example.invalid", "Pro", 86, true, 1600*time.Millisecond, fix.cleanBrief, "clean+checkpoint", p, width, ascii))
}

func (a *Application) runDemoRuntimeSameAccount(ctx context.Context, ui *autoSwapTransitionUI, fix demoRuntimeFixtures, p palette, lang string, ascii bool) (bool, error) {
	sameItems, sameHotkeys, sameDef := buildSameAccountPromptItems(fix.sameSummary)
	res, err := runInlinePrompt(ctx, inlinePromptConfig{
		In:           a.In,
		Out:          a.Out,
		Interactive:  true,
		Items:        sameItems,
		DefaultIndex: sameDef,
		Timeout:      60 * time.Second,
		Hotkeys:      sameHotkeys,
		RenderFn: func(selected int, rem time.Duration, w int) []string {
			return renderSameAccountModelCard(fix.sameSummary, rem, selected, p, w, lang, ascii)
		},
	})
	if err != nil {
		return false, err
	}
	choice := sameAccountChoiceFromPromptResult(res, fix.sameSummary)
	switch choice.Action {
	case "switch_model":
		optPct := 93.0
		for _, opt := range fix.sameSummary.Options {
			if opt.ModelID == choice.ModelID {
				optPct = opt.RemainingPct
				break
			}
		}
		ui.Switched("model_switched", fix.sameSummary.AccountEmail, fix.sameSummary.AccountTier, optPct, true, 1200*time.Millisecond, fix.resumeBrief, "resume")
	case "stop":
		ui.Skipped("manual_switch_pause", "Stopped by operator")
		return false, nil
	default:
		ui.Switched("switched", "alpha@example.invalid", "Pro", 86, true, 1500*time.Millisecond, fix.cleanBrief, "clean+checkpoint")
	}
	return true, nil
}

func runDemoRuntimeWait(ctx context.Context, ui *autoSwapTransitionUI, fix demoRuntimeFixtures) bool {
	for _, rem := range []time.Duration{
		14*time.Minute + 58*time.Second,
		14*time.Minute + 57*time.Second,
		14*time.Minute + 56*time.Second,
	} {
		ui.UpdateWaitDetail(rem, 20*time.Minute, "all_exhausted_wait", fix.waitMeta)
		if !demoSleep(ctx, 900*time.Millisecond) {
			return false
		}
	}
	ui.ClearWait()
	return true
}

func (a *Application) runDemoRuntimeMismatch(ctx context.Context, ui *autoSwapTransitionUI, fix demoRuntimeFixtures, p palette, lang string, ascii bool) error {
	mismatchItems, mismatchHotkeys, mismatchDef := buildModelMismatchPromptItems(fix.mismatchSummary, true)
	mRes, err := runInlinePrompt(ctx, inlinePromptConfig{
		In:           a.In,
		Out:          a.Out,
		Interactive:  true,
		Items:        mismatchItems,
		DefaultIndex: mismatchDef,
		Timeout:      60 * time.Second,
		Hotkeys:      mismatchHotkeys,
		RenderFn: func(selected int, rem time.Duration, w int) []string {
			return renderModelMismatchCard(fix.mismatchSummary, rem, true, selected, p, w, lang, ascii)
		},
	})
	if err != nil {
		return err
	}
	mChoice := modelMismatchChoiceFromPromptResult(mRes, fix.mismatchSummary, true)
	switch mChoice.Action {
	case "fallback":
		ui.Switched("switched", "beta@example.invalid", "Ultra", 93, true, 1400*time.Millisecond, fix.cleanBrief, "clean+checkpoint")
	case "stop":
		ui.Skipped("halted", "Stopped by operator")
	default:
		ui.Switched("switched", "alpha@example.invalid", "Pro", 86, true, 1600*time.Millisecond, fix.cleanBrief, "clean+checkpoint")
	}
	return nil
}

// RunDemoRuntime drives an interactive Horizon v7 inline runtime TUI walkthrough
// against fictional @example.invalid fixtures for live terminal recordings.
func (a *Application) RunDemoRuntime(ctx context.Context, _ []string) int {
	if a == nil || a.Out == nil {
		return 1
	}
	now := time.Now().UTC()
	if a.renderClock != nil {
		now = a.renderClock().UTC()
	}

	p := makePalette(a.color)
	ascii := tuiUseASCII(os.Getenv)
	width := resolveRunTUIWidth(a.Out)
	const lang = "en"
	fix := newDemoRuntimeFixtures(now)

	interactive := a.stdinTTY && a.stdoutTTY && readerIsTerminalFile(a.In) && writerTerminal(a.Out)
	if !interactive {
		renderDemoRuntimeStatic(a.Out, fix, p, width, lang, ascii)
		return 0
	}

	ui := newAutoSwapTransitionUIWithLang(a.Out, a.color, lang)
	ui.reducedMotion = false
	if ui.live != nil {
		ui.live.interactive = true
	}

	_, _ = fmt.Fprintf(a.Out, "%sagy%s  %sbeta@example.invalid [Ultra]%s · claude-sonnet-4-6 · quota exhausted\n", p.Blue, p.Reset, p.muted(), p.Reset)
	ui.Start("proactive_low_quota", "claude")
	if !demoSleep(ctx, 1100*time.Millisecond) {
		return 0
	}
	ui.ClearWait()

	cont, err := a.runDemoRuntimeSameAccount(ctx, ui, fix, p, lang, ascii)
	if err != nil {
		return 1
	}
	if !cont || !demoSleep(ctx, 1200*time.Millisecond) {
		return 0
	}
	if !runDemoRuntimeWait(ctx, ui, fix) {
		return 0
	}
	if err := a.runDemoRuntimeMismatch(ctx, ui, fix, p, lang, ascii); err != nil {
		return 1
	}
	_ = demoSleep(ctx, 1800*time.Millisecond)
	return 0
}

func demoSleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
