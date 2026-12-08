package colab

import (
	"bytes"
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func float64Ptr(v float64) *float64 {
	return &v
}

func intPtr(v int) *int {
	return &v
}

func buildTestRichSnapshot(now time.Time) Snapshot {
	obsTS := now.Add(-2 * time.Minute).UTC().Format(time.RFC3339)
	actTS := now.Add(-1 * time.Minute).UTC().Format(time.RFC3339)
	localNaive := now.Add(-27 * time.Minute).Local().Format("2006-01-02 15:04:05")

	snap := Snapshot{
		SchemaVersion:  SchemaVersion,
		GeneratedAtUTC: now.UTC().Format(time.RFC3339),
		LiveProbed:     false,
		Slots: []SlotInfo{
			{
				Slot:         "default",
				AuthType:     "oauth2_keyring",
				AuthStatus:   "ready",
				ConfigDir:    "/home/testuser/.config/colab-cli",
				SessionsFile: "/home/testuser/.config/colab-cli/sessions.json",
				Email:        "primary@example.com",
				EmailSource:  "cache",
				Account: &AccountRef{
					Email:  "primary@example.com",
					Active: true,
					Tier:   "Google AI Pro",
					Index:  0,
				},
				Usage: UsageInfo{
					BalanceUnits:      float64Ptr(2004.44),
					UsageRatePerHr:    float64Ptr(9.59),
					ActiveAssignments: intPtr(1),
					ObservedAtUTC:     obsTS,
					Source:            "cache",
				},
				GPUs: []GPURental{
					{
						Slot:          "default",
						SessionName:   "orcasim-hlm05v2-a100-4b16",
						GPUType:       "A100",
						EndpointID:    "m-s-abcdef1234567890",
						Variant:       "GPU",
						Source:        "both",
						Running:       "true",
						Project:       "orcasim",
						SharingPolicy: "shared",
						Purpose:       "模型微调训练与多卡推理精度验证数据集导出任务超长标题测试",
						Load: GPULoadInfo{
							Status:            "busy",
							GPUModel:          "NVIDIA A100-SXM4-40GB",
							GPUUtilPct:        float64Ptr(84),
							VRAMUsedMiB:       float64Ptr(24780.8),
							VRAMTotalMiB:      float64Ptr(40960),
							TempC:             float64Ptr(58),
							PowerW:            float64Ptr(245),
							ObservedAtUTC:     actTS,
							TelemetrySource:   "history",
							LastActivity:      "python /home/testuser/work/train.py --epochs 10",
							LastActivityAtUTC: actTS,
						},
					},
					{
						Slot:        "default",
						SessionName: "cpu-helper",
						GPUType:     "CPU",
						Variant:     "DEFAULT",
						Source:      "local",
					},
				},
			},
			{
				Slot:        "slot2",
				AuthType:    "adc",
				AuthStatus:  "ready",
				ConfigDir:   "/home/testuser/.config/colab-cli-accounts/slot2",
				Email:       "worker2@example.com",
				EmailSource: "readme",
				Account: &AccountRef{
					Email:  "worker2@example.com",
					Active: false,
					Tier:   "Google AI Ultra",
					Index:  1,
				},
				Usage: UsageInfo{
					BalanceUnits:   float64Ptr(1321.33),
					UsageRatePerHr: float64Ptr(9.67),
					ObservedAtUTC:  obsTS,
					Source:         "cache",
				},
				GPUs: []GPURental{
					{
						Slot:          "slot2",
						SessionName:   "formo3d-rtx6k-session",
						GPUType:       "G4",
						EndpointID:    "m-s-g4xyz9876543210",
						Variant:       "GPU",
						Source:        "cloud",
						IsForeign:     true,
						Project:       "formo3d",
						SharingPolicy: "locked",
						Purpose:       "Blender Cycles bake",
						LastExecAt:    localNaive,
						Load: GPULoadInfo{
							Status:          "warm",
							GPUModel:        "NVIDIA RTX PRO 6000 Blackwell",
							VRAMUsedMiB:     float64Ptr(18636.8),
							VRAMTotalMiB:    float64Ptr(98304),
							TempC:           float64Ptr(41),
							TelemetrySource: "keepalive_log",
							LastActivity:    "render_batch",
						},
					},
					{
						Slot:        "slot2",
						SessionName: "ghost-ledger",
						GPUType:     "T4",
						Variant:     "GPU",
						Source:      "ledger_only",
					},
				},
			},
			{
				Slot:       "slot3",
				AuthType:   "adc",
				AuthStatus: "pending_auth",
				Email:      "pending@example.com",
				Account: &AccountRef{
					Email: "pending@example.com",
					Tier:  "Free",
					Index: 2,
				},
			},
			{
				Slot:       "slot4",
				AuthType:   "adc",
				AuthStatus: "unconfigured",
			},
		},
		Unbound: []AccountRef{
			{Email: "unbound1@example.com", Active: true, Tier: "Google AI Pro", Index: 3},
			{Email: "unbound2@example.com", Active: false, Tier: "Free", Index: 4},
		},
		Alerts: []AlertItem{
			{
				Level:   "warn",
				Code:    "foreign_gpu",
				Slot:    "slot2",
				Message: "Foreign GPU runtime detected on slot2",
			},
		},
	}
	snap.Summary = snap.ComputeSummary()
	return snap
}

func assertMinimalistLayoutAligned(t *testing.T, rendered string, wantWidth int) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(rendered, "\n"), "\n")
	wantRule := strings.Repeat("─", wantWidth)
	sawRule := false
	for idx, line := range lines {
		plain := stripANSI(line)
		if strings.HasPrefix(plain, "╭") || strings.HasPrefix(plain, "╰") || strings.HasPrefix(plain, "│") {
			t.Errorf("line %d unexpectedly contains heavy box border: %q", idx+1, plain)
		}
		gotW := displayWidth(line)
		if gotW > wantWidth {
			t.Errorf("line %d exceeds max width %d (got %d): %q", idx+1, wantWidth, gotW, plain)
		}
		if plain == wantRule {
			sawRule = true
		}
	}
	if !sawRule {
		t.Fatalf("expected hairline rule of width %d in output:\n%s", wantWidth, stripANSI(rendered))
	}
}

func TestRenderFullWidthsAndZeroDebugNoise(t *testing.T) {
	now := time.Date(2026, 12, 8, 8, 30, 0, 0, time.UTC)
	snap := buildTestRichSnapshot(now)

	widths := []int{60, 72, 86, 96, 104, 108}
	for _, w := range widths {
		for _, color := range []bool{false, true} {
			out := RenderFull(snap, color, w)
			assertMinimalistLayoutAligned(t, out, w)

			plain := stripANSI(out)
			if !color && out != plain {
				t.Errorf("color=false emitted ANSI escape sequences at width=%d", w)
			}
			if color && !strings.Contains(out, "\x1b[") {
				t.Errorf("color=true did not emit ANSI escape sequences at width=%d", w)
			}

			for _, forbidden := range []string{"email_src=", "src=cache", "src=local", "ledger=active", "/home/", "shared", "—", "ago"} {
				if strings.Contains(plain, forbidden) {
					t.Errorf("width=%d color=%v leaked forbidden token %q in output:\n%s", w, color, forbidden, plain)
				}
			}
			if strings.Contains(plain, "↳") {
				t.Errorf("width=%d non-verbose mode unexpectedly rendered verbose sub-line:\n%s", w, plain)
			}

			for _, want := range []string{
				"COLAB FLEET",
				"2/4 ready · 2 GPUs (1×A100, 1×G4) · 3,325.8 CU",
				"default",
				"primary@example.com",
				"slot2",
				"worker2@example.com",
				"slot3",
				"pending@example.com",
				"slot4",
				"unidentified",
				"A100",
				"G4[?]",
				"24.2/40G",
				"18.2/96G",
				"foreign",
				"ledger!",
				"Pro",
				"Ultra",
				"Free",
				"UNBOUND",
				"★ unbound1@example.com",
				"ALERTS",
			} {
				if !strings.Contains(plain, want) {
					t.Errorf("width=%d missing %q in output:\n%s", w, want, plain)
				}
			}
			if w >= 96 && (!strings.Contains(plain, "foreign") || !strings.Contains(plain, "ledger!")) {
				t.Errorf("width=%d missing priority tags foreign/ledger! in output:\n%s", w, plain)
			}

			if w >= 86 {
				if !strings.Contains(plain, "GPU ━━━━━━━─  84%") {
					t.Errorf("width=%d missing 8-cell sleek GPU bar in output:\n%s", w, plain)
				}
			} else {
				if !strings.Contains(plain, "          GPU ━━━━━─  84%") {
					t.Errorf("width=%d missing indented 2-line 6-cell GPU bar in output:\n%s", w, plain)
				}
			}
		}
	}

	// Verify a non-foreign locked GPU displays the compact "locked" trailing tag.
	lockedSnap := snap
	lockedSnap.Slots = append([]SlotInfo(nil), snap.Slots...)
	lockedSnap.Slots[0].GPUs = append([]GPURental(nil), snap.Slots[0].GPUs...)
	lockedSnap.Slots[0].GPUs[0].SharingPolicy = "locked"
	lockedOut := RenderFullWithOptions(lockedSnap, RenderOptions{Width: 104, Color: false})
	if !strings.Contains(lockedOut, "locked") {
		t.Errorf("expected non-foreign locked GPU to show locked tag:\n%s", lockedOut)
	}

	// Verbose mode adds ↳ sub-lines with endpoint, project/lease, last activity, and purpose.
	verboseOut := RenderFullWithOptions(snap, RenderOptions{Width: 104, Color: false, Verbose: true})
	assertMinimalistLayoutAligned(t, verboseOut, 104)
	for _, want := range []string{
		"↳ m-s-abcdef1234567890 · orcasim/shared · python ~/work/train.py",
		"↳ m-s-g4xyz9876543210 · formo3d/locked · render_batch · Blender Cycles bake",
	} {
		if !strings.Contains(verboseOut, want) {
			t.Errorf("verbose output missing %q:\n%s", want, verboseOut)
		}
	}

	// Default width when <= 0 is 104, clamping below 60 and above 108.
	assertMinimalistLayoutAligned(t, RenderFull(snap, false, 0), 104)
	assertMinimalistLayoutAligned(t, RenderFull(snap, false, 40), 60)
	assertMinimalistLayoutAligned(t, RenderFull(snap, false, 180), 108)
}

func TestRenderFullBadgesEmptyOfflineAndLedgerDriftAlerts(t *testing.T) {
	now := time.Date(2026, 12, 8, 8, 30, 0, 0, time.UTC)

	emptySnap := Snapshot{
		SchemaVersion:  SchemaVersion,
		GeneratedAtUTC: now.UTC().Format(time.RFC3339),
		Slots: []SlotInfo{
			{
				Slot:       "default",
				AuthStatus: "ready",
				Email:      "user@example.com",
				Account:    &AccountRef{Email: "user@example.com", Active: false},
			},
			{
				Slot:       "slot2",
				AuthStatus: "pending_auth",
			},
		},
		Alerts: []AlertItem{
			{
				Level:       "warn",
				Code:        "ledger_drift",
				Slot:        "default",
				SessionName: "orcasim-w42r6-t4-de3a",
				Message:     `ledger active session "orcasim-w42r6-t4-de3a" missing from local sessions.json`,
			},
		},
	}
	emptySnap.Summary = emptySnap.ComputeSummary()

	out := RenderFull(emptySnap, false, 104)
	assertMinimalistLayoutAligned(t, out, 104)
	for _, want := range []string{
		"1/2 ready · 0 GPUs",
		"local · ",
		"pending auth",
		"▲ default: orcasim-w42r6-t4-de3a active in ledger, missing locally",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in empty/drift output, got:\n%s", want, out)
		}
	}
	if strings.Contains(out, "—") {
		t.Errorf("unexpected em-dash placeholder in empty output:\n%s", out)
	}
	// Tight spacing between consecutive 0-GPU slots (no blank line between default and slot2).
	if strings.Contains(out, "user@example.com\n\nslot2") {
		t.Errorf("expected consecutive 0-GPU slots without blank line:\n%s", out)
	}

	// Test WARM, ACTIVE, IDLE, STALE, NO TELEMETRY states and compact VRAM/age formatting.
	badgeSnap := Snapshot{
		SchemaVersion:  SchemaVersion,
		GeneratedAtUTC: now.UTC().Format(time.RFC3339),
		LiveProbed:     true,
		Slots: []SlotInfo{
			{
				Slot:       "slot2",
				AuthStatus: "ready",
				GPUs: []GPURental{
					{
						Slot:        "slot2",
						SessionName: "s-warm",
						GPUType:     "L4",
						Variant:     "GPU",
						Source:      "local",
						Load: GPULoadInfo{
							Status:        "warm",
							VRAMUsedMiB:   float64Ptr(18636.8),
							VRAMTotalMiB:  float64Ptr(24576),
							ObservedAtUTC: now.Add(-1 * time.Minute).UTC().Format(time.RFC3339),
						},
					},
					{
						Slot:        "slot2",
						SessionName: "s-active",
						GPUType:     "T4",
						Variant:     "GPU",
						Source:      "local",
						Load: GPULoadInfo{
							Status:        "active",
							VRAMUsedMiB:   float64Ptr(1228.8),
							VRAMTotalMiB:  float64Ptr(23040),
							ObservedAtUTC: now.Add(-14 * time.Second).UTC().Format(time.RFC3339),
						},
					},
					{
						Slot:        "slot2",
						SessionName: "s-idle",
						GPUType:     "A100",
						Variant:     "GPU",
						Source:      "local",
						Load: GPULoadInfo{
							Status:        "idle",
							ObservedAtUTC: now.Add(-2 * time.Minute).UTC().Format(time.RFC3339),
						},
					},
					{
						Slot:        "slot2",
						SessionName: "s-stale",
						GPUType:     "A100",
						Variant:     "GPU",
						Source:      "local",
						Load: GPULoadInfo{
							Status:        "stale",
							ObservedAtUTC: now.Add(-27 * time.Minute).UTC().Format(time.RFC3339),
						},
					},
					{
						Slot:        "slot2",
						SessionName: "s-none",
						GPUType:     "T4",
						Variant:     "GPU",
						Source:      "local",
						Load:        GPULoadInfo{Status: "unknown"},
					},
				},
			},
		},
	}
	badgeSnap.Summary = badgeSnap.ComputeSummary()
	badgeOut := RenderFull(badgeSnap, false, 104)
	assertMinimalistLayoutAligned(t, badgeOut, 104)
	for _, want := range []string{
		"1 ready · 5 GPUs (2×A100, 1×L4, 2×T4)",
		"18.2/24G",
		"1.2/22.5G",
		"14s",
		"1m",
		"2m",
		"27m",
		" ········  --%",
		"live · ",
	} {
		if !strings.Contains(badgeOut, want) {
			t.Errorf("expected %q in rendered output:\n%s", want, badgeOut)
		}
	}
}

func TestRenderStatuslineSegmentAndDoctor(t *testing.T) {
	snap := Snapshot{
		Slots: []SlotInfo{
			{
				Slot: "default",
				GPUs: []GPURental{
					{Slot: "default", GPUType: "CPU", Variant: "DEFAULT", Source: "local"},
					{Slot: "default", GPUType: "T4", Variant: "GPU", Source: "ledger_only"},
				},
			},
			{
				Slot: "slot2",
				GPUs: []GPURental{
					{Slot: "slot2", GPUType: "A100", Variant: "GPU", Source: "both"},
					{Slot: "slot2", GPUType: "G4", Variant: "GPU", Source: "cloud"},
				},
			},
			{
				Slot: "slot3",
				GPUs: []GPURental{
					{Slot: "slot3", GPUType: "A100", Variant: "GPU", Source: "both"},
				},
			},
		},
	}
	got := RenderStatuslineSegment(snap)
	want := "GPUs 3 (slot2:A100+G4 slot3:A100)"
	if got != want {
		t.Errorf("RenderStatuslineSegment mismatch: got %q, want %q", got, want)
	}

	emptyGot := RenderStatuslineSegment(Snapshot{
		Slots: []SlotInfo{
			{
				Slot: "default",
				GPUs: []GPURental{
					{Slot: "default", GPUType: "CPU", Variant: "CPU", Source: "local"},
					{Slot: "default", GPUType: "A100", Variant: "GPU", Source: "ledger_only"},
				},
			},
		},
	})
	if emptyGot != "GPUs 0" {
		t.Errorf("expected GPUs 0 when only CPU/ledger_only present, got %q", emptyGot)
	}

	okReport := DoctorReport{
		Healthy:  true,
		Errors:   0,
		Warnings: 0,
		Checks: []DoctorCheck{
			{Name: "permissions", Status: "ok", Message: "All isolated slot modes are 0700/0600"},
		},
		Snapshot: Snapshot{Summary: Summary{TotalSlots: 2, ReadySlots: 2}},
	}
	okOut := RenderDoctor(okReport, false, 96)
	assertMinimalistLayoutAligned(t, okOut, 96)
	if !strings.Contains(okOut, "COLAB DOCTOR") || !strings.Contains(okOut, "[OK]") || !strings.Contains(okOut, "Health: OK") {
		t.Errorf("unexpected ok doctor output:\n%s", okOut)
	}

	warnReport := DoctorReport{
		Healthy:  false,
		Errors:   1,
		Warnings: 2,
		Checks: []DoctorCheck{
			{Name: "permissions", Status: "warn", Message: "slot2 dir mode 0755"},
			{Name: "foreign_gpu", Status: "error", Message: "1 unregistered runtime"},
		},
		Snapshot: Snapshot{Summary: Summary{TotalSlots: 2, ReadySlots: 1}},
	}
	warnOut := RenderDoctor(warnReport, true, 80)
	assertMinimalistLayoutAligned(t, warnOut, 80)
	plainWarn := stripANSI(warnOut)
	if !strings.Contains(plainWarn, "[WARN]") || !strings.Contains(plainWarn, "[ERR]") {
		t.Errorf("missing warn/err badges in doctor output:\n%s", plainWarn)
	}
	if !strings.Contains(plainWarn, "Health: 1 errors, 2 warnings") {
		t.Errorf("missing health summary totals in doctor output:\n%s", plainWarn)
	}
}

func TestDiffSnapshotsAllEventsAndJitterFilter(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)

	prev := Snapshot{
		Slots: []SlotInfo{
			{
				Slot:       "default",
				AuthStatus: "ready",
				GPUs: []GPURental{
					{
						Slot:        "default",
						SessionName: "s1",
						EndpointID:  "ep-1",
						GPUType:     "A100",
						Variant:     "GPU",
						Source:      "both",
						Running:     "true",
						Load: GPULoadInfo{
							Status:     "busy",
							GPUUtilPct: float64Ptr(60),
						},
					},
					{
						Slot:        "default",
						SessionName: "s-rel",
						EndpointID:  "ep-rel",
						GPUType:     "T4",
						Variant:     "GPU",
						Source:      "local",
					},
					{
						Slot:        "default",
						SessionName: "s-foreign-old",
						EndpointID:  "ep-fold",
						GPUType:     "L4",
						Variant:     "GPU",
						Source:      "cloud",
						IsForeign:   true,
					},
				},
			},
			{
				Slot:       "slot2",
				AuthStatus: "ready",
			},
			{
				Slot:       "slot3",
				AuthStatus: "pending_auth",
			},
		},
	}

	// Small util jitter (+10%) should NOT emit GPU_UPDATED.
	minorCurr := Snapshot{
		Slots: []SlotInfo{
			{
				Slot:       "default",
				AuthStatus: "ready",
				GPUs: []GPURental{
					{
						Slot:        "default",
						SessionName: "s1",
						EndpointID:  "ep-1",
						GPUType:     "A100",
						Variant:     "GPU",
						Source:      "both",
						Running:     "true",
						Load: GPULoadInfo{
							Status:     "busy",
							GPUUtilPct: float64Ptr(70),
						},
					},
					{
						Slot:        "default",
						SessionName: "s-rel",
						EndpointID:  "ep-rel",
						GPUType:     "T4",
						Variant:     "GPU",
						Source:      "local",
					},
					{
						Slot:        "default",
						SessionName: "s-foreign-old",
						EndpointID:  "ep-fold",
						GPUType:     "L4",
						Variant:     "GPU",
						Source:      "cloud",
						IsForeign:   true,
					},
				},
			},
			{
				Slot:       "slot2",
				AuthStatus: "ready",
			},
			{
				Slot:       "slot3",
				AuthStatus: "pending_auth",
			},
		},
	}
	if jitterEvents := DiffSnapshots(prev, minorCurr, now); len(jitterEvents) != 0 {
		t.Fatalf("expected 0 events on minor 10%% util jitter, got %+v", jitterEvents)
	}

	// Full transition set across all 8 event types.
	curr := Snapshot{
		Slots: []SlotInfo{
			{
				Slot:       "default",
				AuthStatus: "ready",
				GPUs: []GPURental{
					{
						Slot:        "default",
						SessionName: "s1",
						EndpointID:  "ep-1",
						GPUType:     "A100",
						Variant:     "GPU",
						Source:      "both",
						Running:     "true",
						Load: GPULoadInfo{
							Status:     "busy",
							GPUUtilPct: float64Ptr(90), // +30% >= 25% -> GPU_UPDATED
						},
					},
					{
						Slot:        "default",
						SessionName: "s-new",
						EndpointID:  "ep-new",
						GPUType:     "A100",
						Variant:     "GPU",
						Source:      "both",
					},
					{
						Slot:        "default",
						SessionName: "s-foreign-new",
						EndpointID:  "ep-fnew",
						GPUType:     "G4",
						Variant:     "GPU",
						Source:      "cloud",
						IsForeign:   true,
					},
				},
			},
			// slot2 removed -> SLOT_REMOVED
			{
				Slot:       "slot3",
				AuthStatus: "ready", // pending_auth -> ready -> SLOT_AUTH_CHANGED
			},
			{
				Slot:       "slot4",
				AuthStatus: "ready", // SLOT_ADDED
			},
		},
	}

	events := DiffSnapshots(prev, curr, now)
	seen := make(map[string]bool)
	for _, ev := range events {
		seen[ev.EventType] = true
	}

	expectedTypes := []string{
		"SLOT_ADDED",
		"SLOT_REMOVED",
		"SLOT_AUTH_CHANGED",
		"GPU_RENTED",
		"GPU_RELEASED",
		"GPU_UPDATED",
		"FOREIGN_GPU_DETECTED",
		"FOREIGN_GPU_CLEARED",
	}
	for _, et := range expectedTypes {
		if !seen[et] {
			t.Errorf("missing expected event type %q in %+v", et, events)
		}
	}

	// Verify deterministic ordering by running twice.
	events2 := DiffSnapshots(prev, curr, now)
	if len(events) != len(events2) {
		t.Fatalf("non-deterministic event count")
	}
	for i := range events {
		if events[i].EventType != events2[i].EventType || events[i].Slot != events2[i].Slot || events[i].EndpointID != events2[i].EndpointID {
			t.Fatalf("non-deterministic order at %d: %+v vs %+v", i, events[i], events2[i])
		}
	}
}

func TestRenderWatchScreenLast6Events(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	snap := buildTestRichSnapshot(now)
	var events []WatchEvent
	for i := 1; i <= 8; i++ {
		events = append(events, WatchEvent{
			TimestampUTC: now.Add(time.Duration(i) * time.Second).UTC().Format(time.RFC3339),
			EventType:    "GPU_UPDATED",
			Slot:         "default",
			Summary:      "event-marker-" + string(rune('0'+i)),
		})
	}
	screen := RenderWatchScreen(snap, events, true, false, 96)
	assertMinimalistLayoutAligned(t, screen, 96)
	if strings.Contains(screen, "event-marker-1") || strings.Contains(screen, "event-marker-2") {
		t.Errorf("expected only last 6 events in watch screen, found older events:\n%s", screen)
	}
	for i := 3; i <= 8; i++ {
		want := "event-marker-" + string(rune('0'+i))
		if !strings.Contains(screen, want) {
			t.Errorf("missing recent event %q in watch screen", want)
		}
	}
	if !strings.Contains(screen, "Live: on") {
		t.Errorf("missing bottom live hint bar:\n%s", screen)
	}
}

func TestRunWatchOnceJSONAndEventsOnly(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	snap := buildTestRichSnapshot(now)
	snap.Alerts = append(snap.Alerts, AlertItem{Level: "info", Code: "test", Message: "ok"})

	var calls int
	fn := func(ctx context.Context, live bool) Snapshot {
		calls++
		return snap
	}

	// --once --events-only: outputs nothing, returns nil.
	var evBuf bytes.Buffer
	if err := RunWatch(context.Background(), WatchOptions{
		Once:       true,
		EventsOnly: true,
		Out:        &evBuf,
		SnapshotFn: fn,
	}); err != nil {
		t.Fatalf("RunWatch --once --events-only failed: %v", err)
	}
	if evBuf.Len() != 0 {
		t.Errorf("expected empty output for --once --events-only, got %q", evBuf.String())
	}

	// --once --json: emits scrubbed NDJSON snapshot record.
	snapWithSecret := snap
	snapWithSecret.Slots[0].GPUs[0].Purpose = "clean"
	var jsonBuf bytes.Buffer
	if err := RunWatch(context.Background(), WatchOptions{
		Once: true,
		JSON: true,
		Out:  &jsonBuf,
		SnapshotFn: func(ctx context.Context, live bool) Snapshot {
			return snapWithSecret
		},
	}); err != nil {
		t.Fatalf("RunWatch --once --json failed: %v", err)
	}
	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(jsonBuf.Bytes()), &rec); err != nil {
		t.Fatalf("invalid JSON output %q: %v", jsonBuf.String(), err)
	}
	if rec["type"] != "snapshot" {
		t.Errorf("expected type=snapshot, got %v", rec["type"])
	}

	// --once text: renders dashboard.
	var textBuf bytes.Buffer
	if err := RunWatch(context.Background(), WatchOptions{
		Once:       true,
		Width:      96,
		Out:        &textBuf,
		SnapshotFn: fn,
	}); err != nil {
		t.Fatalf("RunWatch --once text failed: %v", err)
	}
	assertMinimalistLayoutAligned(t, textBuf.String(), 96)
	if calls != 2 {
		t.Errorf("expected 2 snapshot calls across once tests, got %d", calls)
	}

	// --once with Verbose: true renders ↳ verbose lines.
	var verboseBuf bytes.Buffer
	if err := RunWatch(context.Background(), WatchOptions{
		Once:       true,
		Verbose:    true,
		Width:      104,
		Out:        &verboseBuf,
		SnapshotFn: fn,
	}); err != nil {
		t.Fatalf("RunWatch --once --verbose failed: %v", err)
	}
	if !strings.Contains(verboseBuf.String(), "↳ ") {
		t.Errorf("expected verbose sub-line in RunWatch --once --verbose:\n%s", verboseBuf.String())
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func TestRunWatchMultiTickJSONEventsAndScrubbing(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	var tick atomic.Int32
	var liveCalls atomic.Int32

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var out syncBuffer
	done := make(chan error, 1)
	go func() {
		done <- RunWatch(ctx, WatchOptions{
			Interval:     15 * time.Millisecond,
			Live:         true,
			LiveInterval: 25 * time.Millisecond,
			JSON:         true,
			Out:          &out,
			SnapshotFn: func(ctx context.Context, live bool) Snapshot {
				if live {
					liveCalls.Add(1)
				}
				n := tick.Add(1)
				s := buildTestRichSnapshot(now.Add(time.Duration(n) * time.Second))
				if n >= 2 {
					s.Slots[0].AuthStatus = "pending_auth"
				}
				if n >= 3 {
					cancel()
				}
				return s
			},
		})
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunWatch returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatalf("RunWatch timed out waiting for cancellation")
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) < 3 {
		t.Fatalf("expected multiple NDJSON records, got %d:\n%s", len(lines), out.String())
	}
	sawSnapshot := false
	sawEvent := false
	for _, line := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("invalid NDJSON line %q: %v", line, err)
		}
		if rec["type"] == "snapshot" {
			sawSnapshot = true
		}
		if rec["type"] == "event" {
			sawEvent = true
		}
	}
	if !sawSnapshot || !sawEvent {
		t.Errorf("expected both snapshot and event records, sawSnapshot=%v sawEvent=%v", sawSnapshot, sawEvent)
	}
	if liveCalls.Load() < 1 {
		t.Errorf("expected live probe calls >= 1, got %d", liveCalls.Load())
	}

	// Verify WatchEvent.Details secret scrubbing via writeWatchJSONRecord directly.
	var scrubBuf bytes.Buffer
	ev := WatchEvent{
		TimestampUTC: now.UTC().Format(time.RFC3339),
		EventType:    "SLOT_AUTH_CHANGED",
		Slot:         "default",
		Summary:      "auth changed",
		Details: map[string]any{
			"token":         "ya29.secret-jwt",
			"refresh_token": "1//secret-refresh",
			"safe_key":      "ok",
		},
	}
	if err := writeWatchJSONRecord(&scrubBuf, "event", ev.TimestampUTC, nil, &ev); err != nil {
		t.Fatalf("writeWatchJSONRecord failed: %v", err)
	}
	scrubbedStr := scrubBuf.String()
	if strings.Contains(scrubbedStr, "ya29.secret-jwt") || strings.Contains(scrubbedStr, "1//secret-refresh") {
		t.Errorf("secret leaked in NDJSON event record: %s", scrubbedStr)
	}
	if !strings.Contains(scrubbedStr, "safe_key") {
		t.Errorf("non-secret detail lost during scrubbing: %s", scrubbedStr)
	}
}

func TestRunWatchTTYAltScreenRestoreAndNoGoroutineLeak(t *testing.T) {
	beforeGoroutines := runtime.NumGoroutine()
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	snap := buildTestRichSnapshot(now)

	var ticks atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var out syncBuffer
	done := make(chan error, 1)
	go func() {
		done <- RunWatch(ctx, WatchOptions{
			Interval: 15 * time.Millisecond,
			IsTTY:    true,
			Color:    true,
			Width:    96,
			Out:      &out,
			SnapshotFn: func(ctx context.Context, live bool) Snapshot {
				if ticks.Add(1) >= 3 {
					cancel()
				}
				return snap
			},
		})
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunWatch TTY returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatalf("RunWatch TTY timed out")
	}

	rendered := out.String()
	if !strings.HasPrefix(rendered, "\x1b[?1049h\x1b[?25l") {
		t.Errorf("expected alt-screen enter sequence at start, got prefix %q", rendered[:minInt(len(rendered), 32)])
	}
	if !strings.HasSuffix(rendered, "\x1b[?25h\x1b[?1049l") {
		t.Errorf("expected alt-screen restore sequence at end, got suffix %q", rendered[maxInt(0, len(rendered)-32):])
	}

	// Allow runtime scheduler a brief moment to park finished goroutine.
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= beforeGoroutines+1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	afterGoroutines := runtime.NumGoroutine()
	if afterGoroutines > beforeGoroutines+2 {
		t.Errorf("possible goroutine leak: before=%d after=%d", beforeGoroutines, afterGoroutines)
	}
}

func minInt(a int, b int) int {
	if a < b {
		return a
	}
	return b
}
