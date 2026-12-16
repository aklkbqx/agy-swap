package app

import (
	"bytes"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

func TestScreenTrackerMouseModesAndRowResolution(t *testing.T) {
	s := &screenTracker{}
	s.setTermSize(40, 142)
	if s.mouseSGREnabled() || s.isAltScreen() {
		t.Fatal("initial screen tracker should not report alt-screen or SGR mouse")
	}

	// agy real alt-screen sequence uses ?1002h / ?1003h + ?1006h rather than ?1000h.
	_, _ = s.Write([]byte("\x1b[?1049h\x1b[?1002h\x1b[?1006h"))
	if !s.isAltScreen() || !s.mouseSGREnabled() {
		t.Fatalf("expected altScreen=true and mouseSGREnabled=true on ?1002h+?1006h")
	}

	// CSI H moves cursor dynamically; output text builds row signature index.
	_, _ = s.Write([]byte("\x1b[38;1H⬢ Studio Ultra  9%\x1b[39;1HDev Pro  95%  Ship Pro  100%  FLEET 3/4 READY"))
	row := s.resolveFleetTargetRow("Dev Pro  95%  Ship Pro", 0)
	if row != 39 {
		t.Fatalf("resolveFleetTargetRow by signature = %d, want 39", row)
	}
	if fb := s.resolveFleetTargetRow("unmatched-signature", 1); fb != 39 {
		t.Fatalf("resolveFleetTargetRow fallback (40 - 1) = %d, want 39", fb)
	}

	// Exiting alt-screen/SGR disables click interception.
	_, _ = s.Write([]byte("\x1b[?1002l\x1b[?1006l\x1b[?1049l"))
	if s.isAltScreen() || s.mouseSGREnabled() {
		t.Fatalf("expected mouseSGREnabled=false after reset")
	}

	// Compound private mode ?1002;1006h enables and ?1003h+?1006h enables.
	_, _ = s.Write([]byte("\x1b[?1002;1006h"))
	if !s.mouseSGREnabled() {
		t.Fatalf("expected compound ?1002;1006h to enable SGR mouse")
	}
	_, _ = s.Write([]byte("\x1b[?1002l"))
	if s.mouseSGREnabled() {
		t.Fatalf("expected disabling ?1002l without ?1000/?1003 to disable mouseSGREnabled")
	}
	_, _ = s.Write([]byte("\x1b[?1003h"))
	if !s.mouseSGREnabled() {
		t.Fatalf("expected ?1003h + ?1006h to enable mouseSGREnabled")
	}
	_, _ = s.Write([]byte("\x1b[?1003l\x1b[?1000h"))
	if !s.mouseSGREnabled() {
		t.Fatalf("expected ?1000h + ?1006h to enable mouseSGREnabled")
	}
}

func TestPTYClickFilterSwallowsMatchedAndPassesThroughEverythingElse(t *testing.T) {
	now := time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	pid := 61601
	keyBeta := hudipc.AccountKey("beta@example.invalid")
	keyGamma := hudipc.AccountKey("gamma@example.invalid")

	if err := hudipc.WriteHitMap(stateDir, hudipc.HitMap{
		PID:          pid,
		Width:        142,
		TotalRows:    2,
		RowSignature: "Beta  95%  Gamma",
		UpdatedAtMs:  now.UnixMilli(),
		Targets: []hudipc.HitTarget{
			{Kind: "account", AccountKey: keyBeta, Alias: "Beta", Status: "ready", RowFromBottom: 0, StartCol: 1, EndCol: 14},
			{Kind: "cancel_pending", AccountKey: keyGamma, Alias: "Gamma", Status: "pending", RowFromBottom: 0, StartCol: 18, EndCol: 34},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var childOut bytes.Buffer
	screen := &screenTracker{now: func() time.Time { return now }}
	screen.setTermSize(40, 142)
	in := newPTYInput(&childOut)
	clickCh := make(chan hudipc.SwitchRequest, 8)
	filter := newPTYClickFilter(screen, stateDir, "", pid, clickCh)
	filter.now = func() time.Time { return now }
	in.clickFilter = filter

	// Inline mode (mouseSGREnabled == false): even matching SGR coordinates pass through untouched.
	sgrBetaPress := []byte("\x1b[<0;5;39M")
	sgrBetaRelease := []byte("\x1b[<0;5;39m")
	_ = in.forwardUser(sgrBetaPress)
	_ = in.forwardUser(sgrBetaRelease)
	if !bytes.Equal(childOut.Bytes(), append(append([]byte(nil), sgrBetaPress...), sgrBetaRelease...)) {
		t.Fatalf("inline mode must pass through SGR sequences verbatim, got %q", childOut.String())
	}
	if len(clickCh) != 0 {
		t.Fatalf("inline mode must not emit click requests")
	}

	// Enter alt-screen + enable ?1002h + ?1006h and render the Fleet row at screen row 39.
	childOut.Reset()
	_, _ = screen.Write([]byte("\x1b[?1049h\x1b[?1002h\x1b[?1006h\x1b[39;1HBeta  95%  Gamma  FLEET 2/2"))

	// Bare Escape forwards immediately with 0 delay.
	_ = in.forwardUser([]byte{0x1b})
	if !bytes.Equal(childOut.Bytes(), []byte{0x1b}) {
		t.Fatalf("bare Escape must be forwarded immediately without buffering, got %q", childOut.Bytes())
	}
	childOut.Reset()

	// Matched left-click (chunk-split across two forwardUser calls!) is swallowed and triggers switch.
	_ = in.forwardUser([]byte("\x1b[<0;6;3"))
	_ = in.forwardUser([]byte("9M"))
	_ = in.forwardUser([]byte("\x1b[<0;6;39m"))
	if childOut.Len() != 0 {
		t.Fatalf("matched click press+release must be swallowed, leaked %q", childOut.String())
	}
	select {
	case req := <-clickCh:
		if req.Action != "switch" || req.AccountKey != keyBeta || req.Source != "pty" {
			t.Fatalf("unexpected PTY click SwitchRequest: %+v", req)
		}
	default:
		t.Fatal("expected SwitchRequest from matched left click")
	}

	// cancel_pending target emits Action="cancel".
	_ = in.forwardUser([]byte("\x1b[<0;20;39M\x1b[<0;20;39m"))
	select {
	case req := <-clickCh:
		if req.Action != "cancel" || req.AccountKey != keyGamma || req.Source != "pty" {
			t.Fatalf("expected cancel request for cancel_pending target, got %+v", req)
		}
	default:
		t.Fatal("expected cancel SwitchRequest")
	}

	// Non-matching clicks, wheel scroll (64), right-click (2), drag (32) pass straight through.
	childOut.Reset()
	passthrough := [][]byte{
		[]byte("\x1b[<0;5;10M\x1b[<0;5;10m"),   // wrong row
		[]byte("\x1b[<0;80;39M\x1b[<0;80;39m"), // wrong col
		[]byte("\x1b[<64;5;39M"),               // wheel up
		[]byte("\x1b[<2;5;39M\x1b[<2;5;39m"),   // right click
		[]byte("\x1b[<32;5;39M"),               // drag
	}
	var want bytes.Buffer
	for _, seq := range passthrough {
		want.Write(seq)
		_ = in.forwardUser(seq)
	}
	if !bytes.Equal(childOut.Bytes(), want.Bytes()) {
		t.Fatalf("expected non-matching/wheel/right/drag events passed through verbatim:\ngot:  %q\nwant: %q", childOut.Bytes(), want.Bytes())
	}
	if len(clickCh) != 0 {
		t.Fatalf("non-matching/wheel/right/drag events must not trigger switch")
	}

	// Stale HitMap (>60s) passes clicks through without intercepting.
	childOut.Reset()
	filter.now = func() time.Time { return now.Add(61 * time.Second) }
	_ = in.forwardUser(sgrBetaPress)
	_ = in.forwardUser(sgrBetaRelease)
	if childOut.Len() == 0 || len(clickCh) != 0 {
		t.Fatalf("stale HitMap (>60s) must pass clicks through without triggering")
	}
}

func TestPTYClickPreservesRowOnMidRowCursorReposition(t *testing.T) {
	now := time.Date(2026, 12, 7, 13, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	pid := 91920
	keyBeta := hudipc.AccountKey("b@example.invalid")

	if err := hudipc.WriteHitMap(stateDir, hudipc.HitMap{
		PID:          pid,
		Width:        142,
		TotalRows:    2,
		RowSignature: "● On da track ULTRA",
		UpdatedAtMs:  now.UnixMilli(),
		Targets: []hudipc.HitTarget{
			{Kind: "account", AccountKey: keyBeta, Alias: "Beta", Status: "ready", RowFromBottom: 0, StartCol: 3, EndCol: 14},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var childOut bytes.Buffer
	screen := &screenTracker{now: func() time.Time { return now }}
	screen.setTermSize(40, 142)
	in := newPTYInput(&childOut)
	clickCh := make(chan hudipc.SwitchRequest, 4)
	filter := newPTYClickFilter(screen, stateDir, "", pid, clickCh)
	filter.now = func() time.Time { return now }
	in.clickFilter = filter

	// Simulate Ink/TUI drawing the left signature at col 1, then repositioning mid-row to col 60
	// via CUP (\x1b[24;60H) and CHA (\x1b[90G) to paint right-aligned chips without wiping row 24.
	_, _ = screen.Write([]byte("\x1b[?1049h\x1b[?1002h\x1b[?1006h\x1b[24;1H● On da track ULTRA\x1b[24;60HFLEET 2/6\x1b[90GREADY"))

	if gotRow := screen.resolveFleetTargetRow("● On da track ULTRA", 0); gotRow != 24 {
		t.Fatalf("expected row 24 preserved after mid-row cursor jumps, got %d", gotRow)
	}

	_ = in.forwardUser([]byte("\x1b[<0;6;24M\x1b[<0;6;24m"))
	select {
	case req := <-clickCh:
		if req.Action != "switch" || req.AccountKey != keyBeta || req.Source != "pty" {
			t.Fatalf("unexpected SwitchRequest after mid-row cursor jump: %+v", req)
		}
	default:
		t.Fatal("expected click to match row 24 after mid-row CUP/CHA repositioning")
	}
}

func TestPTYClickMatchesMultiRowStatuslineWithStackBelowAndLeftIndent(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 25, 0, 0, time.UTC)
	stateDir := t.TempDir()
	pid := 92921
	keyTase10 := hudipc.AccountKey("tasekaya10@gmail.com")
	keyTase05 := hudipc.AccountKey("tasekaya05@gmail.com")

	if err := hudipc.WriteHitMap(stateDir, hudipc.HitMap{
		PID:          pid,
		Width:        120,
		TotalRows:    3,
		RowSignature: "● Tase 05 100%  ● Prod. TasK",
		RowSignatures: map[int]string{
			0: "● Tase 05 100%  ● Prod. TasK",
			1: "GEM 5h  ━━━━━━  21% ↻1h26m",
		},
		RowStartCols: map[int]int{
			0: 0,
			1: 0,
		},
		UpdatedAtMs: now.UnixMilli(),
		Targets: []hudipc.HitTarget{
			{Kind: "swap_ready", AccountKey: keyTase10, Alias: "Tase 10", Status: "ready", RowFromBottom: 1, StartCol: 95, EndCol: 112},
			{Kind: "account", AccountKey: keyTase05, Alias: "Tase 05", Status: "ready", RowFromBottom: 0, StartCol: 1, EndCol: 14},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var childOut bytes.Buffer
	screen := &screenTracker{now: func() time.Time { return now }}
	screen.setTermSize(40, 120)
	in := newPTYInput(&childOut)
	clickCh := make(chan hudipc.SwitchRequest, 4)
	filter := newPTYClickFilter(screen, stateDir, "", pid, clickCh)
	filter.now = func() time.Time { return now }
	in.clickFilter = filter

	// Simulate agy rendering our 3-row HUD with a 2-space left indent + CSI 2C gaps on rows 32..34,
	// stacked ABOVE agy's own footer/input rows 35..40.
	_, _ = screen.Write([]byte(
		"\x1b[?1049h\x1b[?1002h\x1b[?1006h" +
			"\x1b[32;3HTase 09 · ULTRA" +
			"\x1b[33;3HGEM 5h\x1b[2C━━━━━━\x1b[2C21% ↻1h26m\x1b[33;97HSWAP READY Tase 10" +
			"\x1b[34;3H● Tase 05 100%\x1b[2C● Prod. TasKy 100%" +
			"\x1b[38;1H> input prompt\x1b[40;1Hagy default footer",
	))

	// Click on "Tase 05" chip on row 34, accounting for the +2 indent (col 4 -> adjCol 2).
	_ = in.forwardUser([]byte("\x1b[<0;4;34M\x1b[<0;4;34m"))
	select {
	case req := <-clickCh:
		if req.AccountKey != keyTase05 || req.Source != "pty" {
			t.Fatalf("unexpected SwitchRequest for row 34 account chip: %+v", req)
		}
	default:
		t.Fatal("expected click on indented row 34 account chip to trigger switch")
	}

	// Click on "SWAP READY Tase 10" on row 33 (row_from_bottom=1), col 98 (adjCol 96).
	_ = in.forwardUser([]byte("\x1b[<0;98;33M\x1b[<0;98;33m"))
	select {
	case req := <-clickCh:
		if req.AccountKey != keyTase10 || req.Source != "pty" {
			t.Fatalf("unexpected SwitchRequest for row 33 swap_ready badge: %+v", req)
		}
	default:
		t.Fatal("expected click on row 33 swap_ready badge to trigger switch")
	}

	// Clicking agy's own footer on row 40 must pass through without matching.
	childOut.Reset()
	_ = in.forwardUser([]byte("\x1b[<0;4;40M\x1b[<0;4;40m"))
	if len(clickCh) != 0 || childOut.Len() == 0 {
		t.Fatalf("expected click on row 40 footer to pass through unchanged")
	}
}

func TestPTYClickDebugEventsTraceAllOutcomesWithoutScrollNoise(t *testing.T) {
	t.Setenv("AGY_SWAP_CLICK_DEBUG", "verbose")
	now := time.Date(2026, 12, 8, 12, 30, 0, 0, time.UTC)
	stateDir := t.TempDir()
	swapDir := t.TempDir()
	pid := 93931
	keyBeta := hudipc.AccountKey("beta@example.invalid")

	if err := hudipc.WriteHitMap(stateDir, hudipc.HitMap{
		PID:          pid,
		Width:        120,
		TotalRows:    2,
		RowSignature: "● Beta 95%",
		RowSignatures: map[int]string{
			0: "● Beta 95%",
		},
		RowStartCols: map[int]int{0: 0},
		UpdatedAtMs:  now.UnixMilli(),
		Targets: []hudipc.HitTarget{
			{Kind: "account", AccountKey: keyBeta, Alias: "Beta", Status: "ready", RowFromBottom: 0, StartCol: 1, EndCol: 12},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var childOut bytes.Buffer
	screen := &screenTracker{now: func() time.Time { return now }}
	screen.setTermSize(40, 120)
	in := newPTYInput(&childOut)
	bridge := &ptyBridge{screen: screen, input: in}
	clickCh := bridge.enableManualClick(stateDir, swapDir, pid)
	in.clickFilter.now = func() time.Time { return now }

	// Disabled SGR click emits mouse_ignored_disabled, while scroll wheel emits nothing.
	_ = in.forwardUser([]byte("\x1b[<0;5;39M\x1b[<64;5;39M"))

	// Enabling alt-screen + SGR emits mode_change; X10 mouse emits x10_mouse_unsupported.
	_, _ = screen.Write([]byte("\x1b[?1049h\x1b[?1002h\x1b[?1006h\x1b[39;1H● Beta 95%  FLEET 1/1"))
	_ = in.forwardUser([]byte("\x1b[M !!"))

	// Shift+LeftClick (btn=4) emits mouse_non_left_btn.
	_ = in.forwardUser([]byte("\x1b[<4;5;39M"))

	// Miss on row 10 emits click_press_miss + click_release_unarmed; drag/scroll emit nothing.
	_ = in.forwardUser([]byte("\x1b[<0;5;10M\x1b[<0;5;10m\x1b[<32;5;39M\x1b[<64;5;39M"))

	// Hit press + release mismatch (release on row 10) emits click_press_hit + click_release_mismatch.
	_ = in.forwardUser([]byte("\x1b[<0;5;39M\x1b[<0;5;10m"))

	// Hit press + matching release emits click_dispatched.
	_ = in.forwardUser([]byte("\x1b[<0;5;39M\x1b[<0;5;39m"))
	select {
	case <-clickCh:
	default:
		t.Fatal("expected SwitchRequest on matched click")
	}

	// Stale hitmap (>60s) emits click_press_miss with reason=hitmap_stale.
	in.clickFilter.now = func() time.Time { return now.Add(61 * time.Second) }
	_ = in.forwardUser([]byte("\x1b[<0;5;39M\x1b[<0;5;39m"))

	events, err := hudipc.ReadClickDebugEvents(swapDir, hudipc.ClickDebugFilter{Component: "pty", Limit: 50})
	if err != nil {
		t.Fatalf("ReadClickDebugEvents: %v", err)
	}
	seen := make(map[string]hudipc.ClickDebugEvent)
	for _, ev := range events {
		seen[ev.Event] = ev
		if ev.Event == "click_press_miss" && ev.Reason == "hitmap_stale" {
			seen["stale_miss"] = ev
		}
		if ev.Event == "click_press_miss" && ev.Reason == "no_target_match" {
			seen["coord_miss"] = ev
			if _, hasNearby := ev.Data["nearby_rows"]; !hasNearby {
				t.Fatalf("expected nearby_rows on click_press_miss, got %+v", ev.Data)
			}
			if _, hasEval := ev.Data["evaluated_targets"]; !hasEval {
				t.Fatalf("expected evaluated_targets on click_press_miss, got %+v", ev.Data)
			}
		}
	}
	for _, want := range []string{
		"filter_init",
		"mouse_ignored_disabled",
		"mode_change",
		"x10_mouse_unsupported",
		"mouse_non_left_btn",
		"coord_miss",
		"click_release_unarmed",
		"click_press_hit",
		"click_release_mismatch",
		"click_dispatched",
		"stale_miss",
	} {
		if _, ok := seen[want]; !ok {
			t.Fatalf("missing expected PTY debug event %q in %+v", want, events)
		}
	}
	if modEv := seen["mouse_non_left_btn"]; modEv.Data["shift"] != true {
		t.Fatalf("expected shift=true on btn=4 event, got %+v", modEv.Data)
	}
}

func TestScreenTrackerCSI0KPreservesRowPrefix(t *testing.T) {
	s := &screenTracker{}
	s.setTermSize(42, 120)
	_, _ = s.Write([]byte("\x1b[39;1H● Beta 95%\x1b[K"))
	if row := s.resolveFleetTargetRow("● Beta 95%", 0); row != 39 {
		t.Fatalf("CSI 0 K erased prefix text: row=%d, want 39", row)
	}
	_, _ = s.Write([]byte("\r\x1b[K"))
	if row := s.resolveFleetTargetRow("● Beta 95%", -1); row != 0 {
		t.Fatalf("\\r CSI K should clear row, got row=%d", row)
	}
	_, _ = s.Write([]byte("\x1b[39;1H● Beta 95%\x1b[2K"))
	if row := s.resolveFleetTargetRow("● Beta 95%", -1); row != 0 {
		t.Fatalf("CSI 2 K should clear row, got row=%d", row)
	}
}

func TestScreenTrackerCSI0JClearsRowsBelowCursor(t *testing.T) {
	s := &screenTracker{}
	s.setTermSize(42, 120)
	_, _ = s.Write([]byte("\x1b[39;1H● Beta 95%  FLEET\n"))
	_, _ = s.Write([]byte("\x1b[34;1H● Beta 95%  FLEET\n\x1b[35;1H\x1b[J"))
	if row := s.resolveFleetTargetRow("● Beta 95%", 0); row != 34 {
		t.Fatalf("stale row 39 hijacked click after CSI 0 J: got row=%d, want 34", row)
	}
}

func TestPTYClickFilterHandlesLeftDragWhileArmed(t *testing.T) {
	now := time.Now().UTC()
	stateDir := t.TempDir()
	swapDir := t.TempDir()
	pid := 93932
	keyBeta := hudipc.AccountKey("beta@example.invalid")

	if err := hudipc.WriteHitMap(stateDir, hudipc.HitMap{
		PID:          pid,
		Width:        120,
		TotalRows:    1,
		RowSignature: "● Beta 95%",
		RowSignatures: map[int]string{
			0: "● Beta 95%",
		},
		RowStartCols: map[int]int{0: 0},
		UpdatedAtMs:  now.UnixMilli(),
		Targets: []hudipc.HitTarget{
			{Kind: "account", AccountKey: keyBeta, Alias: "Beta", Status: "ready", RowFromBottom: 0, StartCol: 1, EndCol: 12},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var childOut bytes.Buffer
	screen := &screenTracker{now: func() time.Time { return now }}
	screen.setTermSize(42, 120)
	_, _ = screen.Write([]byte("\x1b[?1049h\x1b[?1002h\x1b[?1006h\x1b[39;1H● Beta 95%  \n"))

	in := newPTYInput(&childOut)
	bridge := &ptyBridge{screen: screen, input: in}
	clickCh := bridge.enableManualClick(stateDir, swapDir, pid)
	in.clickFilter.now = func() time.Time { return now }

	// Armed press -> 1-cell drag (btn=32) -> release on same chip.
	_ = in.forwardUser([]byte("\x1b[<0;5;39M\x1b[<32;6;39M\x1b[<0;6;39m"))
	select {
	case req := <-clickCh:
		if req.AccountKey != keyBeta {
			t.Fatalf("AccountKey = %q, want %q", req.AccountKey, keyBeta)
		}
	default:
		t.Fatal("expected click dispatch after left drag while armed")
	}
	if childOut.Len() != 0 {
		t.Fatalf("armed drag leaked bytes to child: %q", childOut.String())
	}

	// Unarmed drag still passes through verbatim.
	_ = in.forwardUser([]byte("\x1b[<32;6;39M"))
	if childOut.String() != "\x1b[<32;6;39M" {
		t.Fatalf("unarmed drag = %q, want verbatim passthrough", childOut.String())
	}
}
