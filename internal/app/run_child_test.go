package app

import (
	"bytes"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestChildTriggerBlockedLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 3, 13, 10, 0, 0, time.UTC)
	trig := &childTrigger{}
	if trig.isBlocked() {
		t.Fatal("fresh childTrigger must not be blocked")
	}

	info := agyErrorInfo{
		Class:   agyErrClassQuota,
		Action:  agyErrActionSwitch,
		Family:  "gemini",
		ResetIn: 4*time.Hour + 44*time.Minute,
	}
	trig.setBlockedTrigger(info, "Gemini 4 Neon (XHigh)", "gemini", "model_mismatch", "no backup account can run Gemini 4 Neon (XHigh)", now)
	if !trig.isBlocked() {
		t.Fatal("expected isBlocked() after setBlockedTrigger")
	}
	b, ok := trig.blockedSnapshot()
	if !ok || b.info.Class != agyErrClassQuota || b.info.ResetIn != info.ResetIn || b.label != "Gemini 4 Neon (XHigh)" || b.family != "gemini" || !b.at.Equal(now) {
		t.Fatalf("unexpected blockedSnapshot: %+v, ok=%v", b, ok)
	}
	snap := trig.snapshot()
	if snap.BlockedStatus != "model_mismatch" || snap.BlockedReason == "" {
		t.Fatalf("unexpected snapshot blocked fields: %+v", snap)
	}

	trig.clearBlocked()
	if trig.isBlocked() {
		t.Fatal("clearBlocked must clear isBlocked()")
	}
	if _, ok := trig.blockedSnapshot(); ok {
		t.Fatal("clearBlocked must clear blockedSnapshot()")
	}

	// Setting a real trigger also clears any pending blocked payload.
	trig.setBlockedTrigger(info, "Gemini 4 Neon (XHigh)", "gemini", "no_candidate", "no backup", now)
	if !trig.set(info, "Gemini 4 Neon (XHigh)", "gemini") {
		t.Fatal("expected set() to succeed")
	}
	if trig.isBlocked() {
		t.Fatal("set() must clear blocked state")
	}
}

func TestTeeScanChildInvokesTriggerDrainHookOnSwapTrigger(t *testing.T) {
	var dst bytes.Buffer
	var wg sync.WaitGroup
	var drainCalls atomic.Int32
	trig := &childTrigger{
		onTrigger: func() {
			drainCalls.Add(1)
		},
	}
	retried := newRetriedErrorGate()
	input := "Individual quota reached. Please upgrade your subscription.\nResets in 4h44m15s.\n"
	wg.Add(1)
	teeScanChild(&wg, io.NopCloser(strings.NewReader(input)), &dst, retried, trig)
	wg.Wait()

	if drainCalls.Load() != 1 {
		t.Fatalf("onTrigger calls = %d, want 1", drainCalls.Load())
	}
	out := trig.snapshot()
	if out.Class != agyErrClassQuota || out.Family != "gemini" || out.ResetIn != 4*time.Hour+44*time.Minute+15*time.Second {
		t.Fatalf("unexpected outcome: %+v", out)
	}
}

func TestTeeScanChildStdoutIgnoresPlainProseToSButHaltsOnStructuredError(t *testing.T) {
	t.Run("plain stdout prose quoting terms of service does not trip fatal halt", func(t *testing.T) {
		var dst bytes.Buffer
		var wg sync.WaitGroup
		var fatalCalls atomic.Int32
		trig := &childTrigger{
			onFatal: func(agyErrorInfo, string) {
				fatalCalls.Add(1)
			},
		}
		retried := newRetriedErrorGate()
		input := "Please review the terms of service and policy violation docs.\nVerify your account settings in the README.\n"
		wg.Add(1)
		teeScanChildStream(&wg, io.NopCloser(strings.NewReader(input)), &dst, retried, trig, false)
		wg.Wait()

		if fatalCalls.Load() != 0 {
			t.Fatalf("plain stdout prose triggered %d fatal halts, want 0", fatalCalls.Load())
		}
		if out := trig.snapshot(); out.Class != agyErrClassNone {
			t.Fatalf("expected no trigger on plain stdout prose, got %+v", out)
		}
	})

	t.Run("structured glog ToS error on stdout still trips fatal halt", func(t *testing.T) {
		var dst bytes.Buffer
		var wg sync.WaitGroup
		var fatalCalls atomic.Int32
		trig := &childTrigger{
			onFatal: func(agyErrorInfo, string) {
				fatalCalls.Add(1)
			},
		}
		retried := newRetriedErrorGate()
		input := "E1203 13:10:00.000000 1 errorreport.go:282] agent executor error: TOS_VIOLATION: account suspended\n"
		wg.Add(1)
		teeScanChildStream(&wg, io.NopCloser(strings.NewReader(input)), &dst, retried, trig, false)
		wg.Wait()

		if fatalCalls.Load() != 1 {
			t.Fatalf("structured glog ToS line triggered %d fatal halts, want 1", fatalCalls.Load())
		}
		if out := trig.snapshot(); out.Class != agyErrClassTOS {
			t.Fatalf("expected agyErrClassTOS, got %+v", out)
		}
	})
}

func TestTeeScanChildStreamOver4MiBLineAndTriggers(t *testing.T) {
	bigLine := strings.Repeat("x", 5*1024*1024)
	trailing := "Individual quota reached. Please upgrade your subscription.\nResets in 1h0m0s.\n"

	pr, pw := io.Pipe()
	var dst bytes.Buffer
	var wg sync.WaitGroup
	var drainCalls atomic.Int32
	trig := &childTrigger{
		onTrigger: func() {
			drainCalls.Add(1)
		},
	}
	retried := newRetriedErrorGate()

	wg.Add(1)
	go teeScanChildStream(&wg, pr, &dst, retried, trig, false)

	writeDone := make(chan error, 1)
	go func() {
		_, err := io.WriteString(pw, bigLine+"\n"+trailing)
		_ = pw.Close()
		writeDone <- err
	}()

	select {
	case err := <-writeDone:
		if err != nil {
			t.Fatalf("pipe writer error: %v", err)
		}
	case <-time.After(5 * time.Second):
		_ = pw.Close()
		_ = pr.Close()
		t.Fatal("teeScanChildStream deadlocked on >4 MiB line")
	}
	wg.Wait()

	if !strings.Contains(dst.String(), bigLine) {
		t.Fatalf("dst missing >4 MiB line (got len=%d)", dst.Len())
	}
	if drainCalls.Load() != 1 {
		t.Fatalf("onTrigger calls after >4 MiB line = %d, want 1", drainCalls.Load())
	}
	if got := trig.snapshot(); got.Class != agyErrClassQuota || got.ResetIn != time.Hour {
		t.Fatalf("unexpected trigger after >4 MiB line: %+v", got)
	}
}

func TestWireChildStdioClosesOutPipeOnStderrPipeError(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	cmd := exec.Command("true")
	var prebound bytes.Buffer
	cmd.Stderr = &prebound // forces cmd.StderrPipe() to fail

	outPipe, errPipe := a.wireChildStdio(cmd, true, false)
	if outPipe != nil || errPipe != nil {
		t.Fatalf("expected nil pipes when StderrPipe fails, got (%v, %v)", outPipe, errPipe)
	}
	if cmd.Stdout != a.Out || cmd.Stderr != a.Err {
		t.Fatal("expected fallback stdout/stderr wiring on StderrPipe error")
	}
}
