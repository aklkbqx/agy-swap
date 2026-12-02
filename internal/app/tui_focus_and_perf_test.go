package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewTUIStateFocusesActiveAccount(t *testing.T) {
	t.Run("focuses matching active account instead of first row", func(t *testing.T) {
		accounts := NewAccounts()
		tokA := tokenBlob(t, "a@example.com", true, "rt-a", time.Now().Add(time.Hour))
		tokB := tokenBlob(t, "b@example.com", true, "rt-b", time.Now().Add(time.Hour))
		tokC := tokenBlob(t, "c@example.com", true, "rt-c", time.Now().Add(time.Hour))
		accounts.Set("a@example.com", Account{"email": "a@example.com", "name": "Alpha", "token_hash": hashToken(tokA)})
		accounts.Set("b@example.com", Account{"email": "b@example.com", "name": "Beta", "token_hash": hashToken(tokB)})
		accounts.Set("c@example.com", Account{"email": "c@example.com", "name": "Gamma", "token_hash": hashToken(tokC)})

		state := newTUIState(accounts, tokB)
		if state.active != "b@example.com" {
			t.Fatalf("state.active = %q, want b@example.com", state.active)
		}
		if state.selectedEmail != "b@example.com" {
			t.Fatalf("state.selectedEmail = %q, want b@example.com", state.selectedEmail)
		}
	})

	t.Run("falls back to first account when current session is empty or unsaved", func(t *testing.T) {
		accounts := NewAccounts()
		tokA := tokenBlob(t, "a@example.com", true, "rt-a", time.Now().Add(time.Hour))
		tokB := tokenBlob(t, "b@example.com", true, "rt-b", time.Now().Add(time.Hour))
		accounts.Set("a@example.com", Account{"email": "a@example.com", "name": "Alpha", "token_hash": hashToken(tokA)})
		accounts.Set("b@example.com", Account{"email": "b@example.com", "name": "Beta", "token_hash": hashToken(tokB)})

		emptyState := newTUIState(accounts, "")
		if emptyState.selectedEmail != "a@example.com" {
			t.Fatalf("empty current: selectedEmail = %q, want a@example.com", emptyState.selectedEmail)
		}

		unsavedTok := tokenBlob(t, "unsaved@example.com", true, "rt-unsaved", time.Now().Add(time.Hour))
		unsavedState := newTUIState(accounts, unsavedTok)
		if unsavedState.selectedEmail != "a@example.com" {
			t.Fatalf("unsaved current: selectedEmail = %q, want a@example.com", unsavedState.selectedEmail)
		}
	})

	t.Run("scrolls overflow list so active account #20 is visible on first frame", func(t *testing.T) {
		a := rowsApp()
		accounts := sizesAccounts(30)
		targetEmail := "user20@example.invalid"
		targetTok := tokenBlob(t, targetEmail, true, "rt-20", time.Now().Add(time.Hour))
		accounts.ByEmail[targetEmail]["token_hash"] = hashToken(targetTok)

		state := newTUIState(accounts, targetTok)
		if state.selectedEmail != targetEmail {
			t.Fatalf("selectedEmail = %q, want %s", state.selectedEmail, targetEmail)
		}
		rows, _ := a.tuiAccountRowsHits(state, 56, 8, 2, true)
		joined := stripEscapes(strings.Join(rows, "\n"))
		if !strings.Contains(joined, "User 20") {
			t.Fatalf("first scrolled frame omitted active User 20:\n%s", joined)
		}
	})
}

func TestTUIAsyncActiveFocusRespectsUserNavigation(t *testing.T) {
	t.Run("async resolution focuses active account when user has not moved yet", func(t *testing.T) {
		accounts := NewAccounts()
		accounts.Set("a@example.com", Account{"email": "a@example.com", "name": "Alpha"})
		accounts.Set("b@example.com", Account{"email": "b@example.com", "name": "Beta"})
		opaqueCurrent := `{"token":{"access_token":"opaque-at","refresh_token":"opaque-rt"}}`

		state := newTUIState(accounts, opaqueCurrent)
		if !state.initialFocusPending {
			t.Fatal("expected initialFocusPending=true when current is non-empty and local active is unresolved")
		}
		if state.selectedEmail != "a@example.com" {
			t.Fatalf("initial fallback selectedEmail = %q, want a@example.com", state.selectedEmail)
		}
		if !state.focusActiveInitial("B@EXAMPLE.COM") {
			t.Fatal("expected focusActiveInitial to apply resolved account")
		}
		if state.selectedEmail != "b@example.com" {
			t.Fatalf("selectedEmail after async resolve = %q, want b@example.com", state.selectedEmail)
		}
		if state.initialFocusPending {
			t.Fatal("expected initialFocusPending to clear after applying active focus")
		}
	})

	t.Run("user navigation or pointer click prevents async override", func(t *testing.T) {
		accounts := sizesAccounts(3)
		opaqueCurrent := `{"token":{"access_token":"opaque-at","refresh_token":"opaque-rt"}}`

		// Case 1: keyboard move
		stMove := newTUIState(accounts, opaqueCurrent)
		stMove.move(1) // now on user01@example.invalid
		if stMove.focusActiveInitial("user02@example.invalid") {
			t.Fatal("focusActiveInitial overrode user keyboard move")
		}
		if stMove.selectedEmail != "user01@example.invalid" {
			t.Fatalf("selectedEmail = %q, want user01@example.invalid", stMove.selectedEmail)
		}

		// Case 2: boundary jump
		stBoundary := newTUIState(accounts, opaqueCurrent)
		stBoundary.moveToBoundary(false)
		if stBoundary.focusActiveInitial("user02@example.invalid") {
			t.Fatal("focusActiveInitial overrode user boundary jump")
		}

		// Case 3: mouse click via tuiPointer
		a := rowsApp()
		stPtr := newTUIState(accounts, opaqueCurrent)
		stPtr.width, stPtr.height = 140, 40
		rig := newPointerRig(a, stPtr)
		hit := rig.find(t, hitAccount, "user01@example.invalid")
		rig.at("down", hit.top, hit.left+2)
		if stPtr.focusActiveInitial("user02@example.invalid") {
			t.Fatal("focusActiveInitial overrode pointer click")
		}
		if stPtr.selectedEmail != "user01@example.invalid" {
			t.Fatalf("selectedEmail after pointer click = %q, want user01@example.invalid", stPtr.selectedEmail)
		}

		// Case 4: explicit markSelectionTouched
		stMark := newTUIState(accounts, opaqueCurrent)
		stMark.markSelectionTouched()
		if stMark.focusActiveInitial("user02@example.invalid") {
			t.Fatal("focusActiveInitial ran after markSelectionTouched")
		}
	})
}

func clearTUIEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"HC_TERMINAL_ID",
		"HC_TERMINAL_SOCKET",
		"TERM",
		"TERM_PROGRAM",
		"AGY_SWAP_MOUSE",
		"AGY_SWAP_MOUSE_HOVER",
		"AGY_SWAP_REDUCED_MOTION",
		"AGY_SWAP_AMBIENT",
	} {
		t.Setenv(key, "")
	}
}

func TestTUITerminalCapsInHerdrDisableHoverMotionAndAmbientByDefault(t *testing.T) {
	t.Run("herdr terminal disables hover motion ambient and sets 50ms pacing", func(t *testing.T) {
		clearTUIEnv(t)
		t.Setenv("HC_TERMINAL_ID", "t123")
		t.Setenv("TERM_PROGRAM", "ghostty")

		caps := detectTUITerminalCaps()
		if !caps.mouse {
			t.Fatal("expected click/scroll mouse tracking enabled by default in Herdr")
		}
		if caps.mouseHover {
			t.Fatal("expected mouseHover=false by default in Herdr")
		}
		if caps.pointerShapes {
			t.Fatal("expected pointerShapes=false by default in Herdr")
		}
		if caps.motion {
			t.Fatal("expected motion=false by default in Herdr")
		}
		if caps.ambient {
			t.Fatal("expected ambient=false by default in Herdr")
		}
		if caps.frameInterval != 50*time.Millisecond {
			t.Fatalf("frameInterval = %v, want 50ms", caps.frameInterval)
		}
	})

	t.Run("explicit overrides work inside herdr while keeping frame pacing", func(t *testing.T) {
		clearTUIEnv(t)
		t.Setenv("HC_TERMINAL_ID", "t123")
		t.Setenv("TERM_PROGRAM", "ghostty")
		t.Setenv("AGY_SWAP_REDUCED_MOTION", "0")
		t.Setenv("AGY_SWAP_MOUSE_HOVER", "1")

		caps := detectTUITerminalCaps()
		if !caps.motion {
			t.Fatal("AGY_SWAP_REDUCED_MOTION=0 must re-enable motion in Herdr")
		}
		if !caps.mouseHover {
			t.Fatal("AGY_SWAP_MOUSE_HOVER=1 must re-enable hover in Herdr")
		}
		if caps.frameInterval <= 0 {
			t.Fatalf("expected paced frameInterval > 0 in Herdr, got %v", caps.frameInterval)
		}

		t.Setenv("AGY_SWAP_MOUSE", "0")
		capsNoMouse := detectTUITerminalCaps()
		if capsNoMouse.mouse || capsNoMouse.mouseHover {
			t.Fatalf("AGY_SWAP_MOUSE=0 must disable both mouse and hover, got %+v", capsNoMouse)
		}
	})

	t.Run("direct ghostty terminal keeps full caps and zero artificial interval", func(t *testing.T) {
		clearTUIEnv(t)
		t.Setenv("TERM_PROGRAM", "ghostty")

		caps := detectTUITerminalCaps()
		if !caps.mouse || !caps.mouseHover || !caps.pointerShapes || !caps.motion || !caps.ambient {
			t.Fatalf("unexpected direct ghostty caps: %+v", caps)
		}
		if caps.frameInterval != 0 {
			t.Fatalf("direct ghostty frameInterval = %v, want 0", caps.frameInterval)
		}
	})
}

type syncedBuffer struct {
	mu     sync.Mutex
	writes []string
}

func (s *syncedBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	s.writes = append(s.writes, string(p))
	s.mu.Unlock()
	return len(p), nil
}

func (s *syncedBuffer) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.writes...)
}

func TestFrameWriterMinIntervalCoalescesBurstAndFlushesCleanly(t *testing.T) {
	buf := &syncedBuffer{}
	writer := newTUIFrameWriterWithMinInterval(buf, false, 40*time.Millisecond)

	writer.submit([]string{"frame-0"}, 16)
	deadline := time.Now().Add(time.Second)
	for len(buf.snapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(buf.snapshot()) != 1 {
		t.Fatalf("expected immediate first write, got %d writes", len(buf.snapshot()))
	}

	for i := 1; i <= 10; i++ {
		writer.submit([]string{fmt.Sprintf("frame-%d", i)}, 16)
		time.Sleep(time.Millisecond)
	}
	writer.flush()
	if writer.busy() {
		t.Fatal("writer still busy after flush")
	}
	writes := buf.snapshot()
	if len(writes) < 2 || len(writes) > 3 {
		t.Fatalf("expected coalesced burst to produce 2-3 writes total, got %d (%q)", len(writes), writes)
	}
	lastWrite := writes[len(writes)-1]
	if !strings.Contains(lastWrite, "frame-10") {
		t.Fatalf("final write did not contain newest frame-10: %q", lastWrite)
	}
	writer.close()
}

func TestLogScannerIncrementalAppendMatchesColdScanAndHandlesPartialLine(t *testing.T) {
	paths := testPaths(t)
	logDir := filepath.Join(paths.Home, ".gemini", "antigravity-cli", "log")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logDir, "cli-swap-inc.log")
	base := time.Now().Add(-10 * time.Minute)
	stamp := func(d time.Duration) string {
		v := base.Add(d)
		return fmt.Sprintf("I%02d%02d %02d:%02d:%02d", int(v.Month()), v.Day(), v.Hour(), v.Minute(), v.Second())
	}

	part1 := stamp(0) + " applyAuthResult: email=inc@example.com\n" +
		stamp(1*time.Second) + " resolving model claude-sonnet-4\n" +
		stamp(2*time.Second) + " label = \"Claude Sonnet 4\"\n" +
		stamp(3*time.Second) + " Sending user message to conversation 11111111-1111-1111-1111-111111111111\n" +
		stamp(4*time.Second) + " RESOURCE_EXHAUSTED Resets in" // incomplete line without newline
	if err := os.WriteFile(logPath, []byte(part1), 0o600); err != nil {
		t.Fatal(err)
	}

	scanner := NewLogScanner(paths)
	if _, _, err := scanner.Scan(); err != nil {
		t.Fatal(err)
	}

	// Ensure mtime/size changes clearly on append, completing the split line and adding a second limited model.
	part2 := " 1h\n" +
		stamp(5*time.Second) + " Stream goroutine exited for 11111111-1111-1111-1111-111111111111\n" +
		stamp(10*time.Second) + " resolving model gemini-2.5-flash\n" +
		stamp(11*time.Second) + " label = \"Gemini 2.5 Flash\"\n" +
		stamp(12*time.Second) + " RESOURCE_EXHAUSTED Resets in 2h\n"
	f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, writeErr := f.WriteString(part2); writeErr != nil {
		_ = f.Close()
		t.Fatal(writeErr)
	}
	_ = f.Close()

	incLimits, incEvidence, err := scanner.Scan()
	if err != nil {
		t.Fatal(err)
	}

	// Compare against a completely cold scan using a separate LogCache file.
	coldPaths := paths
	coldPaths.LogCache = filepath.Join(paths.ConfigDir, "cold-cache.json")
	coldLimits, coldEvidence, err := NewLogScanner(coldPaths).Scan()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(incLimits, coldLimits) {
		t.Fatalf("incremental limits != cold limits:\ninc:  %#v\ncold: %#v", incLimits, coldLimits)
	}
	if !reflect.DeepEqual(incEvidence, coldEvidence) {
		t.Fatalf("incremental evidence != cold evidence:\ninc:  %#v\ncold: %#v", incEvidence, coldEvidence)
	}
	if incLimits["inc@example.com"]["claude-sonnet-4"].Model == "" || incLimits["inc@example.com"]["gemini-2-5-flash"].Model == "" {
		t.Fatalf("expected both limited models in incremental result, got %#v", incLimits["inc@example.com"])
	}

	rawCache, err := os.ReadFile(paths.LogCache)
	if err != nil {
		t.Fatal(err)
	}
	var diskCache persistentLogCache
	if unmarshalErr := json.Unmarshal(rawCache, &diskCache); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if diskCache.Version != 2 {
		t.Fatalf("log cache version = %d, want 2", diskCache.Version)
	}
	entry := diskCache.Files[filepath.Clean(logPath)]
	if entry.ScannedOffset <= 0 {
		t.Fatalf("expected positive scanned_offset in cache entry, got %#v", entry)
	}

	// Truncating/replacing with smaller content must reset and re-scan cleanly.
	shrunk := stamp(20*time.Second) + " applyAuthResult: email=shrunk@example.com\n" +
		stamp(21*time.Second) + " label = \"Gemini 2.5 Flash\"\n" +
		stamp(22*time.Second) + " RESOURCE_EXHAUSTED Resets in 30m\n"
	if truncWriteErr := os.WriteFile(logPath, []byte(shrunk), 0o600); truncWriteErr != nil {
		t.Fatal(truncWriteErr)
	}
	truncLimits, _, err := scanner.Scan()
	if err != nil {
		t.Fatal(err)
	}
	if truncLimits["shrunk@example.com"] == nil || truncLimits["inc@example.com"] != nil {
		t.Fatalf("expected truncated file full rescan, got %#v", truncLimits)
	}
}

func TestSyncAutoSwapMarkerSkipsRedundantRewrite(t *testing.T) {
	dir := t.TempDir()
	syncAutoSwapMarker(dir, true)
	marker := autoSwapMarkerPath(dir)
	past := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(marker, past, past); err != nil {
		t.Fatal(err)
	}
	syncAutoSwapMarker(dir, true)
	info, err := os.Stat(marker)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(past) {
		t.Fatalf("syncAutoSwapMarker rewrote existing enabled marker: got mtime %v, want %v", info.ModTime(), past)
	}
}

func TestReconcileActiveSessionSkipsVaultOnSteadyState(t *testing.T) {
	t.Setenv("AGY_SWAP_SKIP_SYNC", "0")
	t.Setenv("AGY_SWAP_SESSION_STORE", "file")
	app, _, _ := newSessionGuardTestApp(t)
	ctx := context.Background()

	tok := sampleTokenWithRefresh("at-steady", "rt-steady", time.Now().Add(time.Hour))
	acc := Account{"email": "steady@example.com", "name": "Steady"}
	app.saveAccountSecret(ctx, acc, tok)
	accounts := NewAccounts()
	accounts.Set("steady@example.com", acc)
	if err := app.store.Save(accounts); err != nil {
		t.Fatal(err)
	}
	if !app.credentials.writeOAuthFiles(tok, "steady@example.com") {
		t.Fatal("failed to seed oauth files")
	}

	cv := &countingVault{AccountVault: app.vault}
	app.vault = cv
	app.reconcileActiveSession(ctx)
	if got := atomic.LoadInt32(&cv.gets); got != 0 {
		t.Fatalf("expected 0 vault reads in steady-state reconcileActiveSession, got %d", got)
	}
}

func TestTUIStartupRefreshTargetsRespectSafePollMode(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	accounts := NewAccounts()
	activeAcc := scheduledAccount(now.Add(-2*time.Minute), 0.7, 0.7, now.Add(48*time.Hour))
	activeAcc["email"] = "active@example.com"
	activeAcc["token_data"] = "tok-active"
	accounts.Set("active@example.com", activeAcc)

	healthyIdle := scheduledAccount(now.Add(-10*time.Minute), 0.9, 0.9, now.Add(48*time.Hour))
	healthyIdle["email"] = "idle@example.com"
	healthyIdle["token_data"] = "tok-idle"
	accounts.Set("idle@example.com", healthyIdle)

	noSnap := Account{"email": "nosnap@example.com", "token_data": "tok-nosnap"}
	accounts.Set("nosnap@example.com", noSnap)

	state := newTUIState(accounts, "")
	state.active = "active@example.com"
	got := state.startupRefreshEmails(now, "safe")
	// Safe cold-start must NOT sweep unsynced inactive accounts (nosnap@example.com).
	want := []string{"active@example.com"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("startupRefreshEmails(safe) = %#v, want %#v", got, want)
	}
	// When the active account itself has no snapshot yet, safe mode refreshes it alone.
	state.active = "nosnap@example.com"
	if activeNoSnap := state.startupRefreshEmails(now, "safe"); !reflect.DeepEqual(activeNoSnap, []string{"nosnap@example.com"}) {
		t.Fatalf("startupRefreshEmails(safe, active unsynced) = %#v, want [nosnap@example.com]", activeNoSnap)
	}

	// When active is fresh (<55s) and every account already has a healthy snapshot,
	// return a non-nil empty slice so no Google API calls run on open.
	freshActive := scheduledAccount(now.Add(-10*time.Second), 0.8, 0.8, now.Add(48*time.Hour))
	freshActive["email"] = "active@example.com"
	freshActive["token_data"] = "tok-active"
	allFresh := NewAccounts()
	allFresh.Set("active@example.com", freshActive)
	allFresh.Set("idle@example.com", healthyIdle)
	freshState := newTUIState(allFresh, "")
	freshState.active = "active@example.com"
	freshGot := freshState.startupRefreshEmails(now, "safe")
	if freshGot == nil || len(freshGot) != 0 {
		t.Fatalf("expected non-nil empty slice when nothing is due, got %#v", freshGot)
	}
}

func TestWithIsolatedAccountReusesSocketWithinSingleAccountOnly(t *testing.T) {
	var mu sync.Mutex
	var addrsA, addrsB []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		switch r.Header.Get("X-Account") {
		case "A":
			addrsA = append(addrsA, r.RemoteAddr)
		case "B":
			addrsB = append(addrsB, r.RemoteAddr)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	httpSvc := NewHTTPService(io.Discard)
	ctxA, closeA := httpSvc.withIsolatedAccount(context.Background())
	for range 2 {
		req, _ := http.NewRequestWithContext(ctxA, http.MethodGet, srv.URL, nil)
		req.Header.Set("X-Account", "A")
		resp, err := httpSvc.do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	closeA()

	ctxB, closeB := httpSvc.withIsolatedAccount(context.Background())
	reqB, _ := http.NewRequestWithContext(ctxB, http.MethodGet, srv.URL, nil)
	reqB.Header.Set("X-Account", "B")
	respB, err := httpSvc.do(reqB)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, respB.Body)
	_ = respB.Body.Close()
	closeB()

	mu.Lock()
	defer mu.Unlock()
	if len(addrsA) != 2 || addrsA[0] != addrsA[1] {
		t.Fatalf("expected single-account requests to reuse socket, got addrsA=%v", addrsA)
	}
	if len(addrsB) != 1 || addrsB[0] == addrsA[0] {
		t.Fatalf("expected separate account B to use disjoint socket from A: A=%v B=%v", addrsA, addrsB)
	}
}
