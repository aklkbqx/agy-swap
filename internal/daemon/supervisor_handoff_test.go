package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/daemon/providers"
)

// flakyHC fails the calls named in its fields and otherwise behaves like mockHC.
type flakyHC struct {
	*mockHC
	sendErr error
	// getErrAfter fails GetTerminal once this many calls succeeded; -1 disables it.
	getErrAfter int
	gets        int
}

func (f *flakyHC) Send(ctx context.Context, addr, text string) error {
	if f.sendErr != nil {
		return f.sendErr
	}
	return f.mockHC.Send(ctx, addr, text)
}

func (f *flakyHC) GetTerminal(ctx context.Context, addr string) (HCTerminal, error) {
	f.gets++
	if f.getErrAfter >= 0 && f.gets > f.getErrAfter {
		return HCTerminal{}, errors.New("pane lookup failed")
	}
	return f.mockHC.GetTerminal(ctx, addr)
}

func newHandoffFixture(t *testing.T, foreground string, swapErr error) (*Supervisor, *flakyHC, *[]string) {
	t.Helper()
	home := t.TempDir()
	term := HCTerminal{Address: "pane-1", CWD: "/tmp/proj", Labels: map[string]string{"agent.kind": "claude"}}
	term.Foreground.Name = foreground
	hc := &flakyHC{mockHC: &mockHC{avail: true, terms: []HCTerminal{term}}, getErrAfter: -1}
	swaps := &[]string{}
	agy := &mockProvider{
		id:   "agy",
		snap: providers.ProviderSnapshot{ID: "agy", Available: true},
		swapFn: func(req providers.SwapRequest) (providers.SwapResult, error) {
			*swaps = append(*swaps, req.Account)
			if swapErr != nil {
				return providers.SwapResult{}, swapErr
			}
			// The agent must already be closed when the shared account changes.
			if got, _ := hc.mockHC.GetTerminal(context.Background(), "pane-1"); !got.IsIdleShell() {
				t.Errorf("account switched while %q was still running", got.Foreground.Name)
			}
			return providers.SwapResult{Provider: "agy", Switched: true, Mode: "global", To: req.Account}, nil
		},
	}
	sup := NewSupervisor(hc, providers.NewRegistry(agy), NewGovernor(home), NewHandoffEngine(home, filepath.Join(home, ".gemini", "agy-swap")), false)
	sup.shellPollInterval = 2 * time.Millisecond
	sup.shellWaitTimeout = 30 * time.Millisecond
	sup.exitGraceDelay = 2 * time.Millisecond
	return sup, hc, swaps
}

func runHandoff(sup *Supervisor) (HandoffResult, error) {
	return sup.ExecuteHandoff(context.Background(), HandoffRequest{
		TerminalID: "pane-1", CWD: "/tmp/proj", SourceProvider: "claude",
		TargetProvider: "agy", TargetAccount: "next@example.test", Placement: "in-place",
	})
}

func TestHandoffKeepsAccountWhenAgentDoesNotExit(t *testing.T) {
	sup, hc, swaps := newHandoffFixture(t, "claude", nil)
	hc.neverReturnToShell = true
	res, err := runHandoff(sup)
	if err == nil || !strings.Contains(err.Error(), "idle shell") || res.Executed {
		t.Fatalf("want idle shell error, got res=%+v err=%v", res, err)
	}
	if len(*swaps) != 0 {
		t.Fatalf("active account was switched to %v although the agent is still running", *swaps)
	}
}

func TestHandoffStopsWhenExitCannotBeSent(t *testing.T) {
	sup, hc, swaps := newHandoffFixture(t, "claude", nil)
	hc.sendErr = errors.New("pane is gone")
	_, err := runHandoff(sup)
	if !errors.Is(err, hc.sendErr) {
		t.Fatalf("send failure was not reported: %v", err)
	}
	if len(*swaps) != 0 || len(hc.interrupted) != 0 {
		t.Fatalf("handoff continued after the failed send: swaps=%v interrupted=%v", *swaps, hc.interrupted)
	}
}

func TestHandoffStopsWhenPaneStateIsUnknown(t *testing.T) {
	sup, hc, swaps := newHandoffFixture(t, "claude", nil)
	hc.getErrAfter = 1 // the brief lookup works, the check before typing does not
	if _, err := runHandoff(sup); err == nil {
		t.Fatal("handoff typed into a pane it could not inspect")
	}
	if len(*swaps) != 0 || len(hc.sent["pane-1"]) != 0 {
		t.Fatalf("want no side effects, got swaps=%v sent=%v", *swaps, hc.sent["pane-1"])
	}
}

func TestHandoffSwitchesAfterAgentExitsThenLaunches(t *testing.T) {
	sup, hc, swaps := newHandoffFixture(t, "claude", nil)
	res, err := runHandoff(sup)
	if err != nil || !res.Executed {
		t.Fatalf("handoff failed: res=%+v err=%v", res, err)
	}
	if !slices.Equal(*swaps, []string{"next@example.test"}) {
		t.Fatalf("swaps=%v", *swaps)
	}
	if sent := hc.sent["pane-1"]; len(sent) != 2 || sent[0] != "/exit" || !strings.Contains(sent[1], "agy") {
		t.Fatalf("sent=%v", sent)
	}
}

func TestHandoffDoesNotLaunchWhenSwitchFails(t *testing.T) {
	swapErr := errors.New("credential store locked")
	sup, hc, _ := newHandoffFixture(t, "claude", swapErr)
	res, err := runHandoff(sup)
	if !errors.Is(err, swapErr) || res.Executed {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if sent := hc.sent["pane-1"]; !slices.Equal(sent, []string{"/exit"}) {
		t.Fatalf("sent=%v, want only /exit", sent)
	}
}
