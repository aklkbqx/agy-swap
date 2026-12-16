package hud

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

var osc8OpenRe = regexp.MustCompile(`\x1b\]8;[^;\x07\x1b]*;([^\x07\x1b]+)(?:\x07|\x1b\\)`)

func extractOSC8URIs(s string) []string {
	matches := osc8OpenRe.FindAllStringSubmatch(s, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) > 1 && m[1] != "" {
			out = append(out, m[1])
		}
	}
	return out
}

func sliceDisplayCols(plainLine string, startCol, endCol int) string {
	if startCol <= 0 || endCol < startCol {
		return ""
	}
	var out strings.Builder
	col := 0
	for i := 0; i < len(plainLine); {
		r, size := utf8.DecodeRuneInString(plainLine[i:])
		i += size
		rw := runeWidth(r)
		if rw == 0 {
			if col >= startCol && col <= endCol {
				out.WriteRune(r)
			}
			continue
		}
		runeStart := col + 1
		runeEnd := col + rw
		col += rw
		if runeEnd >= startCol && runeStart <= endCol {
			out.WriteRune(r)
		}
	}
	return out.String()
}

func writeClickTestFixture(t *testing.T, now time.Time) (swapDir, stateDir string, data *StatusLineData) {
	t.Helper()
	swapDir = writeMockAgySwap(t, now)
	stateDir = t.TempDir()

	// Add a 6th account in quota-cache backoff so all statuses (ready, partial, cooldown) appear.
	accPath := filepath.Join(swapDir, "accounts.json")
	rawAcc, err := os.ReadFile(accPath)
	if err != nil {
		t.Fatal(err)
	}
	var accs map[string]map[string]any
	if unmErr := json.Unmarshal(rawAcc, &accs); unmErr != nil {
		t.Fatal(unmErr)
	}
	accs["casey@example.com"] = map[string]any{
		"email":      "casey@example.com",
		"name":       "Ice Box",
		"secret_ref": "vault:6",
	}
	updatedAcc, err := json.Marshal(accs)
	if err != nil {
		t.Fatal(err)
	}
	if writeErr := os.WriteFile(accPath, updatedAcc, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}

	qc := map[string]any{
		"casey@example.com": map[string]any{
			"backoff_until": now.Add(4 * time.Hour).Format(time.RFC3339),
		},
	}
	qcBytes, err := json.Marshal(qc)
	if err != nil {
		t.Fatal(err)
	}
	if writeErr := os.WriteFile(filepath.Join(swapDir, "quota-cache.json"), qcBytes, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}

	data = &StatusLineData{
		ConversationID:    "conv-click-1",
		ConversationTitle: "Click HUD",
		Email:             "alex@example.com",
		TerminalWidth:     168,
		Model:             &ModelInfo{ID: "gemini-pro-orchestrator", DisplayName: "Orchestrator"},
		Workspace:         &WorkspaceInfo{CurrentDir: "/Users/demo", ProjectDir: "/Users/demo"},
		ContextWindow: &ContextInfo{
			ContextWindowSize: 1_000_000,
			UsedPercentage:    f64Ptr(28),
		},
		Quota: map[string]QuotaBucket{
			"gemini-5h":     {RemainingFraction: f64Ptr(0.09), ResetInSeconds: i64Ptr(3600)},
			"gemini-weekly": {RemainingFraction: f64Ptr(0.47), ResetInSeconds: i64Ptr(86400)},
			"3p-5h":         {RemainingFraction: f64Ptr(1.0), ResetInSeconds: i64Ptr(5 * 3600)},
			"3p-weekly":     {RemainingFraction: f64Ptr(1.0), ResetInSeconds: i64Ptr(7 * 86400)},
		},
	}
	return swapDir, stateDir, data
}

func assertHitMapAligned(t *testing.T, rendered string, hm hudipc.HitMap) {
	t.Helper()
	lines := strings.Split(rendered, "\n")
	if hm.TotalRows != len(lines) {
		t.Fatalf("HitMap TotalRows=%d, rendered lines=%d", hm.TotalRows, len(lines))
	}
	if len(hm.Targets) == 0 {
		t.Fatalf("expected non-empty HitMap targets")
	}
	for _, tgt := range hm.Targets {
		rowIdx := len(lines) - 1 - tgt.RowFromBottom
		if rowIdx < 0 || rowIdx >= len(lines) {
			t.Fatalf("invalid RowFromBottom=%d for TotalRows=%d", tgt.RowFromBottom, len(lines))
		}
		plain := stripANSI(lines[rowIdx])
		slice := sliceDisplayCols(plain, tgt.StartCol, tgt.EndCol)
		if slice == "" {
			t.Fatalf("empty display column slice [%d..%d] for target %+v on %q", tgt.StartCol, tgt.EndCol, tgt, plain)
		}
		switch tgt.Kind {
		case "account", "cancel_pending":
			if !strings.Contains(slice, tgt.Alias) {
				t.Fatalf("column slice [%d..%d]=%q does not contain alias %q (line=%q)", tgt.StartCol, tgt.EndCol, slice, tgt.Alias, plain)
			}
		case "swap_ready":
			if !strings.Contains(slice, "SWAP READY") && !strings.Contains(slice, "⇄") && !strings.Contains(slice, "next ") {
				t.Fatalf("column slice [%d..%d]=%q does not match swap badge on %q", tgt.StartCol, tgt.EndCol, slice, plain)
			}
		default:
			t.Fatalf("unexpected hit target kind %q", tgt.Kind)
		}
	}
}

func stubLiveSupervisorPIDs(t *testing.T, pids ...int) {
	t.Helper()
	orig := isSupervisorAncestor
	allowed := make(map[int]bool, len(pids))
	for _, p := range pids {
		allowed[p] = true
	}
	isSupervisorAncestor = func(pid int) bool {
		return allowed[pid]
	}
	t.Cleanup(func() {
		isSupervisorAncestor = orig
	})
}

func TestClickOSC8AndHitMapCockpit(t *testing.T) {
	stubLiveSupervisorPIDs(t, 42424)
	now := time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC)
	swapDir, stateDir, data := writeClickTestFixture(t, now)

	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"AGY_SWAP_SUPERVISOR_PID":  "42424",
		"TERM":                     "xterm-256color",
	})
	rendered := Render(data, now, env)
	if !strings.Contains(rendered, "\x1b]8;id=as-") || !strings.Contains(rendered, "\x1b]8;;\x1b\\") {
		t.Fatalf("expected signed OSC 8 hyperlinks in live render, got %q", rendered)
	}

	secPath := hudipc.ClickSecretPath(swapDir)
	secInfo, err := os.Stat(secPath)
	if err != nil {
		t.Fatalf("expected .click-secret to be created at %s: %v", secPath, err)
	}
	if secInfo.Mode().Perm() != 0o600 {
		t.Fatalf("expected .click-secret mode 0600, got %o", secInfo.Mode().Perm())
	}
	sec, err := hudipc.LoadClickSecret(swapDir)
	if err != nil {
		t.Fatalf("LoadClickSecret failed: %v", err)
	}

	uris := extractOSC8URIs(rendered)
	if len(uris) < 5 {
		t.Fatalf("expected at least 5 signed URIs (ready + partial + swap_ready), got %d: %v", len(uris), uris)
	}
	for _, uri := range uris {
		if strings.Contains(uri, "@") || strings.Contains(uri, "example.com") {
			t.Fatalf("click URI must never expose raw email: %q", uri)
		}
		act, parseErr := hudipc.ParseClickURL(uri)
		if parseErr != nil {
			t.Fatalf("ParseClickURL(%q) failed: %v", uri, parseErr)
		}
		if act.SupervisorPID != 42424 {
			t.Fatalf("expected pid 42424 in URI %q, got %d", uri, act.SupervisorPID)
		}
		if !hudipc.VerifyClickToken(sec, act.Action, act.AccountKey, act.SupervisorPID, act.Bucket, act.Signature, now) {
			t.Fatalf("VerifyClickToken failed for parsed action %+v", act)
		}
	}

	cooldownKey := hudipc.AccountKey("casey@example.com")
	hm, ok := hudipc.ReadHitMap(stateDir, 42424)
	if !ok {
		t.Fatalf("expected hitmap-42424.json in %s", stateDir)
	}
	if hm.RowSignature == "" {
		t.Fatalf("expected non-empty RowSignature in HitMap: %+v", hm)
	}
	assertHitMapAligned(t, rendered, hm)

	var foundReady, foundPartial, foundSwapReady, foundCooldown bool
	for _, tgt := range hm.Targets {
		switch {
		case tgt.Kind == "swap_ready":
			foundSwapReady = true
		case tgt.AccountKey == cooldownKey:
			foundCooldown = true
		case tgt.Status == "ready":
			foundReady = true
		case tgt.Status == "partial":
			foundPartial = true
		}
	}
	if !foundReady || !foundPartial || !foundSwapReady {
		t.Fatalf("missing expected clickable targets: ready=%v partial=%v swap_ready=%v (%+v)", foundReady, foundPartial, foundSwapReady, hm.Targets)
	}
	if foundCooldown {
		t.Fatalf("cooldown chip should NOT be clickable by default")
	}

	// Enabling AllowCooldownClick promotes cooldown chips to clickable targets.
	cfgAllowCool := UserConfig{AllowCooldownClick: true}
	outCool := Render(data, now.Add(time.Minute), env, RenderOptions{Config: &cfgAllowCool})
	hmCool, ok := hudipc.ReadHitMap(stateDir, 42424)
	if !ok {
		t.Fatalf("expected hitmap update with AllowCooldownClick")
	}
	assertHitMapAligned(t, outCool, hmCool)
	hasCooldown := false
	for _, tgt := range hmCool.Targets {
		if tgt.AccountKey == cooldownKey {
			hasCooldown = true
		}
	}
	if !hasCooldown {
		t.Fatalf("expected cooldown account %s in HitMap when AllowCooldownClick=true: %+v", cooldownKey, hmCool.Targets)
	}
}

func TestClickHitMapAcrossLayoutsAndPTYMode(t *testing.T) {
	stubLiveSupervisorPIDs(t, 51515, 61616, 71717)
	now := time.Date(2026, 11, 18, 16, 10, 0, 0, time.UTC)
	swapDir, stateDir, data := writeClickTestFixture(t, now)

	layouts := []LayoutID{LayoutCockpit, LayoutStacked, LayoutDashboard, LayoutTicker, LayoutZen}
	for idx, lid := range layouts {
		subState := filepath.Join(stateDir, string(lid))
		env := envMap(map[string]string{
			"AGY_SWAP_DIR":             swapDir,
			"AGY_STATUSLINE_STATE_DIR": subState,
			"AGY_SWAP_SUPERVISOR_PID":  "51515",
			"TERM":                     "xterm-256color",
		})
		cfg := UserConfig{Layout: lid}
		out := Render(data, now.Add(time.Duration(idx)*time.Minute), env, RenderOptions{Config: &cfg})
		hm, ok := hudipc.ReadHitMap(subState, 51515)
		if !ok {
			t.Fatalf("layout %s: expected HitMap to be written", lid)
		}
		assertHitMapAligned(t, out, hm)
	}

	// PTY-only mode: zero OSC 8 hyperlinks, HitMap still accurate.
	ptyState := filepath.Join(stateDir, "pty-only")
	ptyEnv := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": ptyState,
		"AGY_SWAP_SUPERVISOR_PID":  "61616",
		"TERM":                     "xterm-256color",
	})
	cfgPTY := UserConfig{ClickSwitch: ClickSwitchPTY}
	outPTY := Render(data, now, ptyEnv, RenderOptions{Config: &cfgPTY})
	if strings.Contains(outPTY, "\x1b]8;") {
		t.Fatalf("ClickSwitchPTY must not emit OSC 8 sequences, got %q", outPTY)
	}
	hmPTY, ok := hudipc.ReadHitMap(ptyState, 61616)
	if !ok {
		t.Fatalf("ClickSwitchPTY must still write HitMap")
	}
	assertHitMapAligned(t, outPTY, hmPTY)

	// Env override AGY_STATUSLINE_CLICK_SWITCH=off suppresses both OSC 8 and HitMap.
	offState := filepath.Join(stateDir, "env-off")
	offEnv := envMap(map[string]string{
		"AGY_SWAP_DIR":                swapDir,
		"AGY_STATUSLINE_STATE_DIR":    offState,
		"AGY_SWAP_SUPERVISOR_PID":     "71717",
		"AGY_STATUSLINE_CLICK_SWITCH": "off",
		"TERM":                        "xterm-256color",
	})
	outOff := Render(data, now, offEnv)
	if strings.Contains(outOff, "\x1b]8;") {
		t.Fatalf("AGY_STATUSLINE_CLICK_SWITCH=off should suppress OSC 8, got %q", outOff)
	}
	if _, ok := hudipc.ReadHitMap(offState, 71717); ok {
		t.Fatalf("AGY_STATUSLINE_CLICK_SWITCH=off should not write HitMap")
	}
}

func TestClickSuppressedInOffPrivacyNoColorAndPreviews(t *testing.T) {
	stubLiveSupervisorPIDs(t, 81818, 81819, 81820, 91919)
	now := time.Date(2026, 11, 18, 16, 20, 0, 0, time.UTC)
	swapDir, _, data := writeClickTestFixture(t, now)

	cases := []struct {
		name string
		cfg  UserConfig
		env  map[string]string
	}{
		{
			name: "ClickSwitchOff",
			cfg:  UserConfig{ClickSwitch: ClickSwitchOff},
			env:  map[string]string{"TERM": "xterm-256color", "AGY_SWAP_SUPERVISOR_PID": "81818"},
		},
		{
			name: "HideAccount",
			cfg:  UserConfig{HideAccount: true},
			env:  map[string]string{"TERM": "xterm-256color", "AGY_SWAP_SUPERVISOR_PID": "81819"},
		},
		{
			name: "NO_COLOR",
			cfg:  UserConfig{},
			env:  map[string]string{"NO_COLOR": "1", "AGY_SWAP_SUPERVISOR_PID": "81820"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolatedSwap := t.TempDir()
			if accRaw, err := os.ReadFile(filepath.Join(swapDir, "accounts.json")); err == nil {
				_ = os.WriteFile(filepath.Join(isolatedSwap, "accounts.json"), accRaw, 0o600)
			}
			isolatedState := t.TempDir()
			envMapData := map[string]string{
				"AGY_SWAP_DIR":             isolatedSwap,
				"AGY_STATUSLINE_STATE_DIR": isolatedState,
			}
			for k, v := range tc.env {
				envMapData[k] = v
			}
			out := Render(data, now, envMap(envMapData), RenderOptions{Config: &tc.cfg})
			if strings.Contains(out, "\x1b]8;") {
				t.Fatalf("%s must not emit OSC 8 hyperlinks, got %q", tc.name, out)
			}
			if _, err := os.Stat(hudipc.ClickSecretPath(isolatedSwap)); err == nil {
				t.Fatalf("%s must not create .click-secret", tc.name)
			}
			if hmPath := hudipc.HitMapPath(isolatedState, 81818); hmPath != "" {
				if _, err := os.Stat(hmPath); err == nil {
					t.Fatalf("%s must not write HitMap", tc.name)
				}
			}
		})
	}

	// RenderDemo & RenderLivePreviewWithConfig never emit OSC 8 or write secrets/hitmaps.
	demoSwap := t.TempDir()
	demoState := t.TempDir()
	previewEnv := envMap(map[string]string{
		"AGY_SWAP_DIR":             demoSwap,
		"AGY_STATUSLINE_STATE_DIR": demoState,
		"AGY_SWAP_SUPERVISOR_PID":  "91919",
		"TERM":                     "xterm-256color",
	})
	demoOut := RenderDemo(142, "idle", "horizon", false, now, previewEnv)
	if strings.Contains(demoOut, "\x1b]8;") {
		t.Fatalf("RenderDemo must not emit OSC 8 hyperlinks")
	}
	livePreviewOut := RenderLivePreviewWithConfig(142, "", "idle", UserConfig{}, now, previewEnv)
	if strings.Contains(livePreviewOut, "\x1b]8;") {
		t.Fatalf("RenderLivePreviewWithConfig must not emit OSC 8 hyperlinks")
	}
	if _, err := os.Stat(hudipc.ClickSecretPath(demoSwap)); err == nil {
		t.Fatalf("previews must not create .click-secret")
	}
	if _, err := os.Stat(hudipc.HitMapPath(demoState, 91919)); err == nil {
		t.Fatalf("previews must not write HitMap")
	}
}

func TestLiveSupervisorHUDBadges(t *testing.T) {
	stubLiveSupervisorPIDs(t, 33344)
	now := time.Date(2026, 11, 18, 16, 30, 0, 0, time.UTC)
	swapDir, stateDir, data := writeClickTestFixture(t, now)
	supPID := 33344
	sessDir := filepath.Join(swapDir, "sessions")
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sessFile := filepath.Join(sessDir, "33344.json")

	writeSess := func(st hudipc.SessionHUDState) {
		st.PID = supPID
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		if writeErr := os.WriteFile(sessFile, raw, 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}
	}

	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"AGY_SWAP_SUPERVISOR_PID":  "33344",
		"TERM":                     "xterm-256color",
	})

	// 1. Queued pending switch renders cancel chip, cancel URI, and 5s switched ✓ + blocked ⏸ badges.
	writeSess(hudipc.SessionHUDState{
		Account:              "alex@example.com",
		State:                "blocked",
		WaitReason:           "rate cooldown",
		SupportsManualSwitch: true,
		PendingSwitchEmail:   "sam@example.com",
		PendingSwitchAlias:   "Dev Pro",
		PendingSwitchAt:      now.Add(-1 * time.Second).Format(time.RFC3339),
		LastSwitchedEmail:    "alex@example.com",
		LastSwitchedAt:       now.Add(-2 * time.Second).Format(time.RFC3339),
		UpdatedAt:            now.Format(time.RFC3339),
	})

	out := Render(data, now, env)
	plain := stripANSI(out)
	if !strings.Contains(plain, "⇄ Dev Pro ◷turn") {
		t.Fatalf("expected queued switch badge on sam chip, got %q", plain)
	}
	if !strings.Contains(plain, "✓ Studio Ultra") {
		t.Fatalf("expected active identity switch pulse ✓, got %q", plain)
	}
	if !strings.Contains(plain, "⏸ rate cooldown") {
		t.Fatalf("expected blocked badge ⏸ rate cooldown, got %q", plain)
	}

	hm, ok := hudipc.ReadHitMap(stateDir, supPID)
	if !ok {
		t.Fatalf("expected HitMap with pending chip")
	}
	hasCancelTarget := false
	for _, tgt := range hm.Targets {
		if tgt.Kind == "cancel_pending" && tgt.AccountKey == hudipc.AccountKey("sam@example.com") {
			hasCancelTarget = true
		}
	}
	if !hasCancelTarget {
		t.Fatalf("expected cancel_pending target in HitMap: %+v", hm.Targets)
	}
	hasCancelURI := false
	for _, uri := range extractOSC8URIs(out) {
		act, err := hudipc.ParseClickURL(uri)
		if err == nil && act.Action == "cancel" && act.AccountKey == hudipc.AccountKey("sam@example.com") {
			hasCancelURI = true
		}
	}
	if !hasCancelURI {
		t.Fatalf("expected agy-swap://cancel?... URI in pending output")
	}

	// 2. Expired LastSwitchedAt (>5s) stops showing ✓ pulse.
	outAfterTTL := Render(data, now.Add(6*time.Second), env)
	if strings.Contains(stripANSI(outAfterTTL), "✓ Studio Ultra") {
		t.Fatalf("expected ✓ switch pulse to expire after 5s, got %q", stripANSI(outAfterTTL))
	}

	// 3. HideSupervisorState suppresses pending, switched ✓, and blocked ⏸ badges.
	cfgHideSup := UserConfig{HideSupervisorState: true}
	outHideSup := Render(data, now, env, RenderOptions{Config: &cfgHideSup})
	plainHideSup := stripANSI(outHideSup)
	if strings.Contains(plainHideSup, "◷turn") || strings.Contains(plainHideSup, "✓ Studio Ultra") || strings.Contains(plainHideSup, "⏸ rate cooldown") {
		t.Fatalf("HideSupervisorState should suppress supervisor badges, got %q", plainHideSup)
	}

	// 4. Unsupervised LastDiskSwitch (<8s) shows ✓ <alias> · restart agy when active quota isn't low.
	dataHealthy := *data
	dataHealthy.Quota = map[string]QuotaBucket{
		"gemini-5h":     {RemainingFraction: f64Ptr(0.85), ResetInSeconds: i64Ptr(3600)},
		"gemini-weekly": {RemainingFraction: f64Ptr(0.90), ResetInSeconds: i64Ptr(86400)},
	}
	if err := hudipc.WriteLastDiskSwitch(swapDir, hudipc.LastDiskSwitch{
		AccountKey: hudipc.AccountKey("sam@example.com"),
		Alias:      "Dev Pro",
		SwitchedAt: now.Add(-2 * time.Second).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	unsupEnv := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"TERM":                     "xterm-256color",
	})
	outUnsup := Render(&dataHealthy, now, unsupEnv)
	if !strings.Contains(stripANSI(outUnsup), "✓ Dev Pro · restart agy") {
		t.Fatalf("expected unsupervised disk switch banner, got %q", stripANSI(outUnsup))
	}
}

func TestStaleSupervisorPIDClearedInHUDAndFallsBackToDiskBanner(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 50, 0, 0, time.UTC)
	swapDir, stateDir, data := writeClickTestFixture(t, now)
	dataHealthy := *data
	dataHealthy.Quota = map[string]QuotaBucket{
		"gemini-5h":     {RemainingFraction: f64Ptr(0.85), ResetInSeconds: i64Ptr(3600)},
		"gemini-weekly": {RemainingFraction: f64Ptr(0.90), ResetInSeconds: i64Ptr(86400)},
	}
	if err := hudipc.WriteLastDiskSwitch(swapDir, hudipc.LastDiskSwitch{
		AccountKey: hudipc.AccountKey("sam@example.com"),
		Alias:      "Dev Pro",
		SwitchedAt: now.Add(-2 * time.Second).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	staleEnv := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"AGY_SWAP_SUPERVISOR_PID":  "99999999",
		"TERM":                     "xterm-256color",
	})
	rendered := Render(&dataHealthy, now, staleEnv)
	plain := stripANSI(rendered)
	if !strings.Contains(plain, "✓ Dev Pro · restart agy") {
		t.Fatalf("expected stale leaked supervisor PID to fall back to LastDiskSwitch banner, got %q", plain)
	}
	if hmPath := hudipc.HitMapPath(stateDir, 99999999); hmPath != "" {
		if _, err := os.Stat(hmPath); err == nil {
			t.Fatalf("stale supervisor PID must not write orphan HitMap at %s", hmPath)
		}
	}
	for _, uri := range extractOSC8URIs(rendered) {
		act, err := hudipc.ParseClickURL(uri)
		if err != nil {
			t.Fatalf("ParseClickURL(%q) failed: %v", uri, err)
		}
		if act.SupervisorPID != 0 {
			t.Fatalf("expected stale supervisor PID cleared to 0 in OSC 8 URI, got %d (%q)", act.SupervisorPID, uri)
		}
	}
}

func TestHitMapPerRowUnclippedSignatures(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 20, 0, 0, time.UTC)
	swapDir, stateDir, data := writeClickTestFixture(t, now)
	supPID := 71719
	stubLiveSupervisorPIDs(t, supPID)

	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"AGY_SWAP_SUPERVISOR_PID":  strconv.Itoa(supPID),
		"TERM":                     "xterm-256color",
		"COLUMNS":                  "122",
	})
	cfg := UserConfig{Layout: LayoutStacked}
	rendered := Render(data, now, env, RenderOptions{Config: &cfg})
	hm, ok := hudipc.ReadHitMap(stateDir, supPID)
	if !ok {
		t.Fatalf("expected HitMap written for %d", supPID)
	}
	assertHitMapAligned(t, rendered, hm)

	lines := strings.Split(rendered, "\n")
	if len(hm.RowSignatures) < 2 {
		t.Fatalf("expected per-row signatures for both row_from_bottom=0 and row_from_bottom=1, got %+v", hm.RowSignatures)
	}
	for rfb, sig := range hm.RowSignatures {
		if strings.Contains(sig, "…") {
			t.Fatalf("RowSignatures[%d]=%q must not contain trailing ellipsis", rfb, sig)
		}
		rowIdx := len(lines) - 1 - rfb
		if rowIdx < 0 || rowIdx >= len(lines) {
			t.Fatalf("invalid rfb=%d for %d lines", rfb, len(lines))
		}
		plain := stripANSI(lines[rowIdx])
		if !strings.Contains(plain, sig) {
			t.Fatalf("RowSignatures[%d]=%q must be a verbatim substring of %q", rfb, sig, plain)
		}
	}
	if hm.RowSignature != hm.RowSignatures[0] {
		t.Fatalf("expected legacy RowSignature=%q to prefer row_from_bottom=0 %q", hm.RowSignature, hm.RowSignatures[0])
	}
}

func TestLegacySupervisorWithoutManualSwitchCapabilityTreatedAsUnsupervised(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 30, 0, 0, time.UTC)
	swapDir, stateDir, data := writeClickTestFixture(t, now)
	dataHealthy := *data
	dataHealthy.Quota = map[string]QuotaBucket{
		"gemini-5h":     {RemainingFraction: f64Ptr(0.85), ResetInSeconds: i64Ptr(3600)},
		"gemini-weekly": {RemainingFraction: f64Ptr(0.90), ResetInSeconds: i64Ptr(86400)},
	}
	legacyPID := 71720
	stubLiveSupervisorPIDs(t, legacyPID)

	sessDir := filepath.Join(swapDir, "sessions")
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(hudipc.SessionHUDState{
		PID:                  legacyPID,
		Account:              "alex@example.com",
		State:                "active",
		SupportsManualSwitch: false,
		UpdatedAt:            now.Format(time.RFC3339),
	})
	if err := os.WriteFile(filepath.Join(sessDir, strconv.Itoa(legacyPID)+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := hudipc.WriteLastDiskSwitch(swapDir, hudipc.LastDiskSwitch{
		AccountKey: hudipc.AccountKey("sam@example.com"),
		Alias:      "Dev Pro",
		SwitchedAt: now.Add(-2 * time.Second).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"AGY_SWAP_SUPERVISOR_PID":  strconv.Itoa(legacyPID),
		"AGY_SWAP_CLICK_DEBUG":     "1",
		"TERM":                     "xterm-256color",
	})
	rendered := Render(&dataHealthy, now, env)
	if !strings.Contains(stripANSI(rendered), "✓ Dev Pro · restart agy") {
		t.Fatalf("expected legacy supervisor without supports_manual_switch to show disk banner, got %q", stripANSI(rendered))
	}
	if hmPath := hudipc.HitMapPath(stateDir, legacyPID); hmPath != "" {
		if _, err := os.Stat(hmPath); err == nil {
			t.Fatalf("legacy supervisor must not receive HitMap at %s", hmPath)
		}
	}
	for _, uri := range extractOSC8URIs(rendered) {
		act, err := hudipc.ParseClickURL(uri)
		if err != nil {
			t.Fatalf("ParseClickURL(%q) failed: %v", uri, err)
		}
		if act.SupervisorPID != 0 {
			t.Fatalf("expected legacy supervisor PID downgraded to 0 in OSC 8 URI, got %d (%q)", act.SupervisorPID, uri)
		}
	}

	events, err := hudipc.ReadClickDebugEvents(swapDir, hudipc.ClickDebugFilter{Component: "hud", Limit: 10})
	if err != nil {
		t.Fatalf("ReadClickDebugEvents: %v", err)
	}
	if len(events) != 1 || events[0].Event != "render_state" || events[0].Outcome != "downgraded" || events[0].Reason != "legacy_supervisor_no_manual_switch" {
		t.Fatalf("expected single downgraded render_state event for legacy supervisor, got %+v", events)
	}
}

func TestClickDebugLogsHitMapWriteAndSkipsBenchmarkSteadyState(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	swapDir, stateDir, data := writeClickTestFixture(t, now)

	// Unsupervised render without AGY_SWAP_SUPERVISOR_PID or verbose mode must perform zero click-debug disk writes.
	_ = Render(data, now, envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"TERM":                     "xterm-256color",
	}))
	if _, err := os.Stat(hudipc.ClickDebugLogPath(swapDir)); !os.IsNotExist(err) {
		t.Fatalf("expected zero click-debug writes without AGY_SWAP_SUPERVISOR_PID, got err=%v", err)
	}

	// Supervised render with live ancestor and default click-debug OFF produces zero click-debug disk writes.
	supPIDOff := 71720
	supPID := 71721
	stubLiveSupervisorPIDs(t, supPIDOff, supPID)
	_ = Render(data, now, envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"AGY_SWAP_SUPERVISOR_PID":  strconv.Itoa(supPIDOff),
		"TERM":                     "xterm-256color",
		"TERM_PROGRAM":             "SysHold",
		"COLUMNS":                  "122",
	}))
	if _, err := os.Stat(hudipc.ClickDebugLogPath(swapDir)); !os.IsNotExist(err) {
		t.Fatalf("expected zero click-debug writes when AGY_SWAP_CLICK_DEBUG is unset, got err=%v", err)
	}

	// Supervised render with AGY_SWAP_CLICK_DEBUG=1 writes hitmap_written diagnostic event.
	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"AGY_SWAP_SUPERVISOR_PID":  strconv.Itoa(supPID),
		"AGY_SWAP_CLICK_DEBUG":     "1",
		"TERM":                     "xterm-256color",
		"TERM_PROGRAM":             "SysHold",
		"COLUMNS":                  "122",
	})
	_ = Render(data, now, env)

	events, err := hudipc.ReadClickDebugEvents(swapDir, hudipc.ClickDebugFilter{Component: "hud", Limit: 10})
	if err != nil {
		t.Fatalf("ReadClickDebugEvents: %v", err)
	}
	if len(events) != 1 || events[0].Event != "hitmap_written" || events[0].SupPID != supPID {
		t.Fatalf("expected hitmap_written event for supPID=%d, got %+v", supPID, events)
	}
	if _, ok := events[0].Data["row_signatures"]; !ok {
		t.Fatalf("expected row_signatures in hitmap_written event data: %+v", events[0].Data)
	}
}
