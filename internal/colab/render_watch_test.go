package colab

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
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
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("AGY_SWAP_ANSI_16", "")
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
				"▌ COLAB FLEET",
				"SLOT / GPU",
				"SESSION / ACCOUNT",
				"default  ●",
				"★  primary@example.com",
				"slot2    ●",
				"worker2@example.com",
				"slot3    ◌",
				"pending@example.com",
				"slot4    ▲",
				"unidentified",
				"└─ A100",
				"├─ G4[?]",
				"└─ T4",
				"24.2/40G",
				"18.2/96G",
				"foreign",
				"ledger!",
				"UNBOUND",
				"★  unbound1@example.com",
				"ALERTS",
			} {
				if !strings.Contains(plain, want) {
					t.Errorf("width=%d missing %q in output:\n%s", w, want, plain)
				}
			}
			if w >= 72 {
				for _, want := range []string{
					"2/4 ready · 2 GPUs (1×A100, 1×G4)",
					"Pro",
					"Ultra",
					"Free",
				} {
					if !strings.Contains(plain, want) {
						t.Errorf("width=%d missing %q in output:\n%s", w, want, plain)
					}
				}
			}
			if w >= 86 && !strings.Contains(plain, "2/4 ready · 2 GPUs (1×A100, 1×G4) · 3,325.8 CU") {
				t.Errorf("width=%d missing full CU KPI in output:\n%s", w, plain)
			}
			if color {
				if !strings.Contains(out, "\x1b[48;2;30;41;59m") {
					t.Errorf("width=%d expected elevated BG_HEADER #1E293B in colored output", w)
				}
				if !strings.Contains(out, "\x1b[38;2;34;197;94m▌") {
					t.Errorf("width=%d expected emerald header accent in colored output", w)
				}
				if !strings.Contains(out, "\x1b[1;38;2;167;139;250mA100"+ansiReset) {
					t.Errorf("width=%d expected violet busy A100 badge in colored output", w)
				}
				if !strings.Contains(out, "\x1b[1;38;2;245;158;11mG4[?]"+ansiReset) {
					t.Errorf("width=%d expected amber foreign G4[?] badge in colored output", w)
				}
				if !strings.Contains(out, "\x1b[38;2;244;63;94mT4"+ansiReset) {
					t.Errorf("width=%d expected rose ledger_only T4 badge in colored output", w)
				}
				if !strings.Contains(out, "\x1b[38;2;253;224;71;48;2;66;32;6m foreign "+ansiReset) {
					t.Errorf("width=%d expected OLED foreign micro-pill in colored output", w)
				}
			}
			if strings.Contains(plain, "● A100") || strings.Contains(plain, "● G4") {
				t.Errorf("width=%d unexpectedly emitted legacy floating GPU dot:\n%s", w, plain)
			}
			if w >= 88 {
				for _, hdr := range []string{"COMPUTE", "MEMORY", "INFO"} {
					if !strings.Contains(plain, hdr) {
						t.Errorf("width=%d missing wide column header %q:\n%s", w, hdr, plain)
					}
				}
				if strings.Contains(plain, "GPU ━") || strings.Contains(plain, "GPU ─") || strings.Contains(plain, "GPU ·") || strings.Contains(plain, "VRAM ") {
					t.Errorf("width=%d wide mode unexpectedly repeated GPU/VRAM label:\n%s", w, plain)
				}
				trackChar := "─"
				if color {
					trackChar = "━"
				}
				wantBar := "━━━━━━╸" + trackChar + "  84%"
				if w >= 100 {
					wantBar = "━━━━━━━━╸" + trackChar + "  84%"
				}
				if !strings.Contains(plain, wantBar) {
					t.Errorf("width=%d missing slider bar %q in output:\n%s", w, wantBar, plain)
				}
			} else {
				if !strings.Contains(plain, "BALANCE / INFO") {
					t.Errorf("width=%d missing narrow BALANCE / INFO header:\n%s", w, plain)
				}
				trackChar := "─"
				if color {
					trackChar = "━"
				}
				wantBar := "━━━━━━╸" + trackChar + "  84%"
				if !strings.Contains(plain, wantBar) {
					t.Errorf("width=%d missing 8-cell narrow slider bar %q in output:\n%s", w, wantBar, plain)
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
		"│           ↳ m-s-g4xyz9876543210 · formo3d/locked · render_batch · Blender Cycles bake",
	} {
		if !strings.Contains(verboseOut, want) {
			t.Errorf("verbose output missing %q:\n%s", want, verboseOut)
		}
	}

	// Default width when <= 0 is 104, clamping below 60 and above 240.
	assertMinimalistLayoutAligned(t, RenderFull(snap, false, 0), 104)
	assertMinimalistLayoutAligned(t, RenderFull(snap, false, 40), 60)
	assertMinimalistLayoutAligned(t, RenderFull(snap, false, 180), 180)
	assertMinimalistLayoutAligned(t, RenderFull(snap, false, 300), 240)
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
		"▲  default: orcasim-w42r6-t4-de3a active in ledger, missing locally",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in empty/drift output, got:\n%s", want, out)
		}
	}
	if strings.Contains(out, "—") {
		t.Errorf("unexpected em-dash placeholder in empty output:\n%s", out)
	}
	// Consistent 1-blank-line breathing room between consecutive 0-GPU slots.
	if !strings.Contains(out, "user@example.com\n\n  slot2") {
		t.Errorf("expected 1 blank line between consecutive 0-GPU slots:\n%s", out)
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
		" ··········  --%",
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

func TestRenderV21TreeRailsAlignmentSubcellAndNominalVRAM(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("AGY_SWAP_ANSI_16", "")
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)

	snap := Snapshot{
		SchemaVersion:  SchemaVersion,
		GeneratedAtUTC: now.UTC().Format(time.RFC3339),
		LiveProbed:     true,
		Slots: []SlotInfo{
			{
				Slot:       "default",
				AuthStatus: "ready",
				Email:      "one@example.com",
				Account:    &AccountRef{Email: "one@example.com", Active: true, Tier: "Google AI Pro"},
				Usage:      UsageInfo{BalanceUnits: float64Ptr(425.1), UsageRatePerHr: float64Ptr(2.7)},
				GPUs: []GPURental{
					{
						Slot:        "default",
						SessionName: "l4-partial-vram",
						GPUType:     "L4",
						Variant:     "GPU",
						Source:      "both",
						Load: GPULoadInfo{
							Status:        "warm",
							GPUUtilPct:    float64Ptr(35),
							VRAMUsedMiB:   float64Ptr(4403.2), // 4.3 GiB without VRAMTotalMiB -> nominal 22.5G
							ObservedAtUTC: now.Add(-1 * time.Minute).UTC().Format(time.RFC3339),
						},
					},
					{
						Slot:        "default",
						SessionName: "a100-tiny-vram",
						GPUType:     "A100",
						Variant:     "GPU",
						Source:      "both",
						Load: GPULoadInfo{
							Status:        "idle",
							GPUUtilPct:    float64Ptr(0),
							VRAMUsedMiB:   float64Ptr(512), // 0.5/40G -> 1.25% -> sub-cell ╸───────
							VRAMTotalMiB:  float64Ptr(40960),
							ObservedAtUTC: now.Add(-2 * time.Minute).UTC().Format(time.RFC3339),
						},
					},
				},
			},
			{
				Slot:       "slot2",
				AuthStatus: "ready",
				Email:      "two@example.com",
				Account:    &AccountRef{Email: "two@example.com", Active: false, Tier: "Google AI Pro"},
				Usage:      UsageInfo{BalanceUnits: float64Ptr(880.2), UsageRatePerHr: float64Ptr(9.7)},
				GPUs: []GPURental{
					{
						Slot:        "slot2",
						SessionName: "a100-mid-vram",
						GPUType:     "A100",
						Variant:     "GPU",
						Source:      "both",
						Load: GPULoadInfo{
							Status:        "busy",
							GPUUtilPct:    float64Ptr(75),
							VRAMUsedMiB:   float64Ptr(18227.2), // 17.8/40G
							VRAMTotalMiB:  float64Ptr(40960),
							ObservedAtUTC: now.Add(-10 * time.Second).UTC().Format(time.RFC3339),
						},
					},
				},
			},
			{
				Slot:       "slot3",
				AuthStatus: "ready",
				Email:      "three@example.com",
				Usage:      UsageInfo{BalanceUnits: float64Ptr(1981.8), UsageRatePerHr: float64Ptr(12.3)},
			},
		},
	}
	snap.Summary = snap.ComputeSummary()

	out := RenderFull(snap, false, 104)
	assertMinimalistLayoutAligned(t, out, 104)

	// Right-to-right CU & burn alignment + active bound ★  + tree rails + horizontal slider bars + sub-cell ╸ + nominal L4 VRAM + right-aligned VRAM.
	for _, want := range []string{
		"default  ●    ★  one@example.com",
		"425.1 CU   -2.7/h",
		"880.2 CU   -9.7/h",
		"1,981.8 CU  -12.3/h",
		"  ├─ L4         l4-partial-vram",
		"  └─ A100       a100-tiny-vram",
		"━━──────── 4.3/22.5G",
		"╸─────────   0.5/40G",
		"━━━━╸─────  17.8/40G",
		"──────────   0%",
		"   COMPUTE           MEMORY",
		"l4-partial-vram      ━━━╸──────  35%   ━━──────── 4.3/22.5G",
		"a100-tiny-vram       ──────────   0%   ╸─────────   0.5/40G",
		"a100-mid-vram        ━━━━━━━╸──  75%   ━━━━╸─────  17.8/40G",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in v3.1 output:\n%s", want, out)
		}
	}

	// Verify COMPUTE and MEMORY column headers align to exact start columns of their bars at W=104 (3-space gutter) and W=90 (2-space gutter).
	for _, wCheck := range []struct {
		w         int
		wantGap   string
		gpuPrefix string
	}{
		{w: 104, wantGap: "   COMPUTE", gpuPrefix: "l4-partial-vram      "},
		{w: 90, wantGap: "  COMPUTE", gpuPrefix: "l4-partial-vram     "},
	} {
		wOut := RenderFull(snap, false, wCheck.w)
		assertMinimalistLayoutAligned(t, wOut, wCheck.w)
		var hdrLine, gpuLine string
		for _, ln := range strings.Split(wOut, "\n") {
			if strings.Contains(ln, "SLOT / GPU") {
				hdrLine = ln
			}
			if strings.Contains(ln, wCheck.gpuPrefix) {
				gpuLine = ln
			}
		}
		if hdrLine == "" || gpuLine == "" {
			t.Fatalf("width=%d missing header or l4 row:\n%s", wCheck.w, wOut)
		}
		if !strings.Contains(hdrLine, wCheck.wantGap) {
			t.Errorf("width=%d header missing expected gutter %q: %q", wCheck.w, wCheck.wantGap, hdrLine)
		}
		compHdrPrefix, _, ok := strings.Cut(hdrLine, "COMPUTE")
		if !ok {
			t.Fatalf("width=%d header missing COMPUTE: %q", wCheck.w, hdrLine)
		}
		hdrComp := displayWidth(compHdrPrefix)
		gpuRowPrefix, _, ok := strings.Cut(gpuLine, wCheck.gpuPrefix)
		if !ok {
			t.Fatalf("width=%d row missing prefix %q: %q", wCheck.w, wCheck.gpuPrefix, gpuLine)
		}
		barComp := displayWidth(gpuRowPrefix) + displayWidth(wCheck.gpuPrefix)
		if hdrComp != barComp {
			t.Errorf("width=%d COMPUTE col=%d != gpuBar col=%d\nhdr: %q\nrow: %q", wCheck.w, hdrComp, barComp, hdrLine, gpuLine)
		}
		memHdrPrefix, _, ok := strings.Cut(hdrLine, "MEMORY")
		if !ok {
			t.Fatalf("width=%d header missing MEMORY: %q", wCheck.w, hdrLine)
		}
		hdrMem := displayWidth(memHdrPrefix)
		memMarker := "  35%" + strings.Repeat(" ", len(wCheck.wantGap)-len("COMPUTE"))
		memRowPrefix, _, ok := strings.Cut(gpuLine, memMarker)
		if !ok {
			t.Fatalf("width=%d missing memory gutter marker %q in %q", wCheck.w, memMarker, gpuLine)
		}
		barMem := displayWidth(memRowPrefix) + displayWidth(memMarker)
		if hdrMem != barMem {
			t.Errorf("width=%d MEMORY col=%d != vramBar col=%d\nhdr: %q\nrow: %q", wCheck.w, hdrMem, barMem, hdrLine, gpuLine)
		}
	}

	// Verify sessColW is capped at 26 even for long session names.
	longSessSnap := snap
	longSessSnap.Slots = append([]SlotInfo(nil), snap.Slots...)
	longSessSnap.Slots[0].GPUs = append([]GPURental(nil), snap.Slots[0].GPUs...)
	longSessSnap.Slots[0].GPUs[0].SessionName = "super-long-session-name-that-exceeds-twenty-six-chars"
	longSessOut := RenderFull(longSessSnap, false, 108)
	assertMinimalistLayoutAligned(t, longSessOut, 108)
	if !strings.Contains(longSessOut, "super-long-session-name-t…   ━━━╸") {
		t.Errorf("expected sessColW capped at 26 with 3-space gutter before bar:\n%s", longSessOut)
	}

	// Verify colored idle badge uses SKY, sub-cell ╸ uses SKY, and empty track uses fgTrack #334155 with ━.
	colored := RenderFull(snap, true, 104)
	if !strings.Contains(colored, "\x1b[38;2;56;189;248mA100"+ansiReset) {
		t.Errorf("expected SKY idle A100 badge in colored output")
	}
	if !strings.Contains(colored, "\x1b[38;2;56;189;248m╸"+ansiReset+"\x1b[38;2;51;65;85m━━━━━━━━━"+ansiReset) {
		t.Errorf("expected SKY sub-cell ╸ + #334155 ━ track in colored output")
	}

	// Verify 16-color fallback via AGY_SWAP_ANSI_16=1 and TERM=dumb.
	for _, envPair := range [][2]string{{"AGY_SWAP_ANSI_16", "1"}, {"TERM", "dumb"}} {
		t.Setenv(envPair[0], envPair[1])
		fb := RenderFull(snap, true, 104)
		if !strings.Contains(fb, "\x1b[") {
			t.Errorf("%s=%s expected 16-color ANSI escapes", envPair[0], envPair[1])
		}
		if strings.Contains(fb, "\x1b[38;2;") || strings.Contains(fb, "\x1b[48;2;") {
			t.Errorf("%s=%s unexpectedly emitted 24-bit TrueColor escape", envPair[0], envPair[1])
		}
		if !strings.Contains(fb, ansiCyan+"A100"+ansiReset) {
			t.Errorf("%s=%s expected 16-color cyan idle A100 badge", envPair[0], envPair[1])
		}
	}

	// Verify nominal VRAM helper across all documented Colab GPU types.
	if got := inferNominalVRAMMiB("A100-80GB", ""); got != 81920 {
		t.Errorf("A100-80GB nominal VRAM = %v, want 81920", got)
	}
	if got := inferNominalVRAMMiB("A100", "NVIDIA A100-SXM4-40GB"); got != 40960 {
		t.Errorf("A100-40GB nominal VRAM = %v, want 40960", got)
	}
	if got := inferNominalVRAMMiB("L4", ""); got != 23034 {
		t.Errorf("L4 nominal VRAM = %v, want 23034", got)
	}
	if got := inferNominalVRAMMiB("T4", ""); got != 15360 {
		t.Errorf("T4 nominal VRAM = %v, want 15360", got)
	}
	if got := inferNominalVRAMMiB("H100", ""); got != 81920 {
		t.Errorf("H100 nominal VRAM = %v, want 81920", got)
	}
	if got := inferNominalVRAMMiB("G4", "NVIDIA RTX PRO 6000"); got != 98304 {
		t.Errorf("G4 nominal VRAM = %v, want 98304", got)
	}
	if got := inferNominalVRAMMiB("V100", ""); got != 16384 {
		t.Errorf("V100 nominal VRAM = %v, want 16384", got)
	}
}

func TestRenderHardeningWidth86SanitizationAndDoctorWrap(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)

	// 1. High-density width=86 where single-line session width < 6 must fall back to 2-line layout so foreign/age never truncate.
	denseSnap := Snapshot{
		SchemaVersion:  SchemaVersion,
		GeneratedAtUTC: now.UTC().Format(time.RFC3339),
		Slots: []SlotInfo{
			{
				Slot:       "very-long-slot-name-exceeding-twenty-chars",
				AuthStatus: "ready",
				Email:      "\x1b]8;;https://evil.test\x07user\x1b[31m@example.com\x1b]8;;\x07\x9b31m",
				GPUs: []GPURental{
					{
						Slot:          "very-long-slot-name-exceeding-twenty-chars",
						SessionName:   "dense-session-name",
						EndpointID:    "m-s-中文端点名称超长测试0123456789",
						GPUType:       "A100",
						Variant:       "GPU",
						Source:        "cloud",
						IsForeign:     true,
						SharingPolicy: "locked\x1b[31m\x07",
						Load: GPULoadInfo{
							Status:        "busy",
							GPUUtilPct:    float64Ptr(99),
							VRAMUsedMiB:   float64Ptr(18636.8),
							VRAMTotalMiB:  float64Ptr(23034), // 18.2/22.5G -> 10 chars
							TempC:         float64Ptr(100),
							PowerW:        float64Ptr(250), // 100°/250W -> 9 chars
							ObservedAtUTC: now.Add(-27 * time.Minute).UTC().Format(time.RFC3339),
						},
					},
				},
			},
		},
		Unbound: []AccountRef{
			{Email: "\x1b]0;pwn\x1b\\unbound\x00@example.com", Tier: "Free"},
		},
	}
	denseSnap.Summary = denseSnap.ComputeSummary()

	denseOut := RenderFullWithOptions(denseSnap, RenderOptions{Width: 86, Color: false, Verbose: true})
	assertMinimalistLayoutAligned(t, denseOut, 86)
	for _, want := range []string{
		"27m foreign",
		"18.2/22.5G",
		"100°/250W",
		"user@example.com",
		"unbound @example.com",
		"locked",
	} {
		if !strings.Contains(denseOut, want) {
			t.Errorf("width=86 dense fallback missing %q:\n%s", want, denseOut)
		}
	}
	for _, forbidden := range []string{"\x1b", "\x9b", "\x07", "\x00", "evil.test", "pwn"} {
		if strings.Contains(denseOut, forbidden) {
			t.Errorf("sanitized output leaked control/OSC payload %q:\n%s", forbidden, denseOut)
		}
	}
	if !utf8.ValidString(denseOut) {
		t.Fatalf("rendered output with UTF-8 endpoint is invalid UTF-8")
	}

	// Verify col1W is capped at 20 so footer is not crushed.
	if !strings.Contains(denseOut, "  UNBOUND               unbound @example.com") {
		t.Errorf("expected col1W capped at 20 in UNBOUND footer:\n%s", denseOut)
	}

	// 2. Regex punctuation preservation, -0.04 -> "0", NaN/Inf safety.
	sanitized := sanitizeDisplayText(`"/home/alice/work", '/Users/bob/proj'`)
	if sanitized != `"~/work", '~/proj'` {
		t.Errorf("unixHomePathRe altered quotes/punctuation: got %q", sanitized)
	}
	if got := formatCompactFloat(-0.04); got != "0" {
		t.Errorf("formatCompactFloat(-0.04) = %q, want \"0\"", got)
	}
	if got := formatCompactFloat(math.NaN()); got != "--" {
		t.Errorf("formatCompactFloat(NaN) = %q, want \"--\"", got)
	}
	if got := formatFloatComma(math.Inf(1), 1); got != "--" {
		t.Errorf("formatFloatComma(+Inf) = %q, want \"--\"", got)
	}

	// 3. RenderDoctor wraps long check messages instead of truncating at 1 line.
	longMsg := "slot2 has an unusually verbose permission diagnostic explanation that definitely exceeds sixty columns and must wrap cleanly onto a second line"
	docOut := RenderDoctor(DoctorReport{
		Healthy:  false,
		Warnings: 1,
		Checks: []DoctorCheck{
			{Name: "permissions", Status: "warn", Message: longMsg},
		},
		Snapshot: Snapshot{Summary: Summary{TotalSlots: 1, ReadySlots: 1}},
	}, false, 64)
	assertMinimalistLayoutAligned(t, docOut, 64)
	if !strings.Contains(docOut, "second line") {
		t.Errorf("RenderDoctor truncated long check message instead of wrapping:\n%s", docOut)
	}
}

func TestRunWatchLivePassiveNoOscillation(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)

	makeBase := func(ts time.Time, live bool) Snapshot {
		s := Snapshot{
			SchemaVersion:  SchemaVersion,
			GeneratedAtUTC: ts.UTC().Format(time.RFC3339),
			LiveProbed:     live,
			Slots: []SlotInfo{
				{
					Slot:       "slot2",
					AuthStatus: "ready",
					Email:      "worker2@example.com",
					GPUs: []GPURental{
						{
							Slot:        "slot2",
							SessionName: "local-l4",
							EndpointID:  "ep-local-1",
							GPUType:     "L4",
							Variant:     "GPU",
							Source:      "local",
						},
					},
				},
			},
		}
		if live {
			s.Slots[0].GPUs[0].Source = "both"
			s.Slots[0].GPUs = append(s.Slots[0].GPUs, GPURental{
				Slot:        "slot2",
				SessionName: "?",
				EndpointID:  "ep-foreign-1",
				GPUType:     "A100",
				Variant:     "GPU",
				Source:      "cloud",
				IsForeign:   true,
			})
		}
		s.Summary = s.ComputeSummary()
		return s
	}

	// Standalone DiffSnapshots across live -> passive must not emit FOREIGN_GPU_CLEARED.
	if evs := DiffSnapshots(makeBase(now, true), makeBase(now.Add(2*time.Second), false), now.Add(2*time.Second)); len(evs) != 0 {
		t.Fatalf("expected 0 events on live->passive DiffSnapshots, got %+v", evs)
	}

	// RunWatch with Live=true: live -> passive -> passive -> live (with foreign cleared on final live).
	var seq atomic.Int32
	var clearedSeen atomic.Bool
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var out syncBuffer
	done := make(chan error, 1)
	go func() {
		done <- RunWatch(ctx, WatchOptions{
			Interval:     10 * time.Millisecond,
			Live:         true,
			LiveInterval: 35 * time.Millisecond,
			JSON:         true,
			EventsOnly:   true,
			Out:          &out,
			SnapshotFn: func(ctx context.Context, live bool) Snapshot {
				n := seq.Add(1)
				s := makeBase(now.Add(time.Duration(n)*time.Second), live)
				if live && n >= 4 {
					// Simulate foreign GPU genuinely clearing by the second live probe.
					s.Slots[0].GPUs = s.Slots[0].GPUs[:1]
					s.Summary = s.ComputeSummary()
					clearedSeen.Store(true)
				} else if clearedSeen.Load() {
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
		t.Fatalf("RunWatch timed out")
	}

	var clearedCount, detectedCount int
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec watchJSONRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("invalid NDJSON %q: %v", line, err)
		}
		if rec.Event != nil {
			switch rec.Event.EventType {
			case "FOREIGN_GPU_CLEARED":
				clearedCount++
			case "FOREIGN_GPU_DETECTED":
				detectedCount++
			default:
				t.Errorf("unexpected oscillation event: %+v", rec.Event)
			}
		}
	}
	if detectedCount != 0 || clearedCount != 1 {
		t.Fatalf("expected 0 detected and 1 real cleared event, got detected=%d cleared=%d\n%s", detectedCount, clearedCount, out.String())
	}
}

func TestRenderFullAdaptiveWidthsAndRightAlignedInfo(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("AGY_SWAP_ANSI_16", "")
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)

	snap := Snapshot{
		SchemaVersion:  SchemaVersion,
		GeneratedAtUTC: now.UTC().Format(time.RFC3339),
		LiveProbed:     true,
		Slots: []SlotInfo{
			{
				Slot:       "default",
				AuthStatus: "ready",
				Email:      "one@example.com",
				Account:    &AccountRef{Email: "one@example.com", Active: true, Tier: "Google AI Pro"},
				Usage:      UsageInfo{BalanceUnits: float64Ptr(880.2), UsageRatePerHr: float64Ptr(9.7)},
				GPUs: []GPURental{
					{
						Slot:        "default",
						SessionName: "orcasim-very-long-adaptive-session-name-123456",
						GPUType:     "A100",
						Variant:     "GPU",
						Source:      "both",
						Load: GPULoadInfo{
							Status:        "busy",
							GPUUtilPct:    float64Ptr(80),
							VRAMUsedMiB:   float64Ptr(20480),
							VRAMTotalMiB:  float64Ptr(40960),
							ObservedAtUTC: now.Add(-23 * time.Second).UTC().Format(time.RFC3339),
						},
					},
				},
			},
		},
		Alerts: []AlertItem{
			{
				Level:   "warn",
				Code:    "foreign_gpu",
				Slot:    "default",
				Message: "Long diagnostic warning message that wraps onto multiple lines cleanly with preserved ANSI styling across every single wrapped line",
			},
		},
	}
	snap.Summary = snap.ComputeSummary()

	cases := []struct {
		width      int
		wantBarW   int
		singleLine bool
		minSess    int
		maxSess    int
	}{
		{width: 72, wantBarW: 8, singleLine: false},
		{width: 104, wantBarW: 10, singleLine: true, minSess: 18, maxSess: 26},
		{width: 145, wantBarW: 14, singleLine: true, minSess: 27, maxSess: 36},
		{width: 180, wantBarW: 18, singleLine: true, minSess: 37, maxSess: 48},
	}

	for _, tc := range cases {
		for _, color := range []bool{false, true} {
			out := RenderFull(snap, color, tc.width)
			assertMinimalistLayoutAligned(t, out, tc.width)

			plain := stripANSI(out)
			lines := strings.Split(strings.TrimSuffix(plain, "\n"), "\n")

			// Exact hairline width.
			wantRule := strings.Repeat("─", tc.width)
			foundRule := false
			var hdrLine, slotLine, gpuLine string
			for _, ln := range lines {
				if ln == wantRule {
					foundRule = true
				}
				if strings.Contains(ln, "SLOT / GPU") {
					hdrLine = ln
				}
				if strings.Contains(ln, "default  ●") {
					slotLine = ln
				}
				if strings.Contains(ln, "└─ A100") {
					gpuLine = ln
				}
			}
			if !foundRule {
				t.Fatalf("width=%d color=%v missing exact hairline rule", tc.width, color)
			}
			if hdrLine == "" || slotLine == "" || gpuLine == "" {
				t.Fatalf("width=%d color=%v missing header/slot/gpu line:\n%s", tc.width, color, plain)
			}

			// Verify 80% bar has exact barW cells.
			steps := int(math.Round(0.8 * float64(tc.wantBarW*2)))
			filledCells := steps / 2
			halfCells := steps % 2
			emptyCells := tc.wantBarW - filledCells - halfCells
			trackChar := "─"
			if color {
				trackChar = "━"
			}
			halfChar := ""
			if halfCells > 0 {
				halfChar = "╸"
			}
			wantGPUBar := strings.Repeat("━", filledCells) + halfChar + strings.Repeat(trackChar, emptyCells) + "  80%"
			if !strings.Contains(plain, wantGPUBar) {
				t.Errorf("width=%d color=%v missing %d-cell bar %q in:\n%s", tc.width, color, tc.wantBarW, wantGPUBar, plain)
			}

			if tc.singleLine {
				// Both INFO header and GPU infoCell ("23s") must be flush to right edge tc.width, aligned under "-9.7/h".
				if displayWidth(hdrLine) != tc.width || !strings.HasSuffix(hdrLine, "INFO") {
					t.Errorf("width=%d color=%v INFO header not flush right (w=%d): %q", tc.width, color, displayWidth(hdrLine), hdrLine)
				}
				if displayWidth(slotLine) != tc.width || !strings.HasSuffix(slotLine, "-9.7/h") {
					t.Errorf("width=%d color=%v slot CU/burn not flush right (w=%d): %q", tc.width, color, displayWidth(slotLine), slotLine)
				}
				if displayWidth(gpuLine) != tc.width || !strings.HasSuffix(gpuLine, "23s") {
					t.Errorf("width=%d color=%v GPU infoCell not flush right (w=%d): %q", tc.width, color, displayWidth(gpuLine), gpuLine)
				}
				// Verify session column expanded into [minSess, maxSess].
				_, afterBadge, ok := strings.Cut(gpuLine, "└─ A100       ")
				if !ok {
					t.Fatalf("width=%d unexpected badge spacing in %q", tc.width, gpuLine)
				}
				beforeBar, _, ok := strings.Cut(afterBadge, wantGPUBar)
				if !ok {
					t.Fatalf("width=%d missing bar in %q", tc.width, gpuLine)
				}
				gutter := 3
				if tc.width >= 130 {
					gutter = 4
				}
				gotSessW := displayWidth(beforeBar) - gutter
				if gotSessW < tc.minSess || gotSessW > tc.maxSess {
					t.Errorf("width=%d sessColW=%d outside [%d,%d] in %q", tc.width, gotSessW, tc.minSess, tc.maxSess, gpuLine)
				}
			}

			// Verify every colored wrapped line resets ANSI cleanly at end of line.
			if color {
				for idx, rawLn := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
					if strings.Contains(rawLn, "\x1b[") && !strings.HasSuffix(rawLn, ansiReset) {
						t.Errorf("width=%d line %d has unclosed ANSI escape: %q", tc.width, idx+1, rawLn)
					}
				}
			}
		}
	}

	// RenderDoctor wrapped lines also close ANSI escapes on every wrapped line.
	docOut := RenderDoctor(DoctorReport{
		Healthy:  false,
		Warnings: 1,
		Checks: []DoctorCheck{
			{
				Name:    "permissions",
				Status:  "warn",
				Message: "Long doctor check message that wraps cleanly onto multiple lines with closed ANSI colors",
			},
		},
		Snapshot: Snapshot{Summary: Summary{TotalSlots: 1, ReadySlots: 1}},
	}, true, 64)
	assertMinimalistLayoutAligned(t, docOut, 64)
	for idx, rawLn := range strings.Split(strings.TrimSuffix(docOut, "\n"), "\n") {
		if strings.Contains(rawLn, "\x1b[") && !strings.HasSuffix(rawLn, ansiReset) {
			t.Errorf("doctor line %d has unclosed ANSI escape: %q", idx+1, rawLn)
		}
	}
}

func TestRunWatchDynamicWidthResize(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	var tick atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var out syncBuffer
	done := make(chan error, 1)
	go func() {
		done <- RunWatch(ctx, WatchOptions{
			Interval: 10 * time.Millisecond,
			Out:      &out,
			WidthFn: func() int {
				if tick.Load() <= 1 {
					return 104
				}
				return 145
			},
			SnapshotFn: func(ctx context.Context, live bool) Snapshot {
				n := tick.Add(1)
				if n >= 3 {
					cancel()
				}
				return Snapshot{
					SchemaVersion:  SchemaVersion,
					GeneratedAtUTC: now.Add(time.Duration(n) * time.Second).UTC().Format(time.RFC3339),
					Slots: []SlotInfo{
						{Slot: "default", AuthStatus: "ready"},
					},
					Summary: Summary{TotalSlots: 1, ReadySlots: 1},
				}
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
		t.Fatalf("RunWatch timed out")
	}

	rendered := out.String()
	if !strings.Contains(rendered, strings.Repeat("─", 104)) {
		t.Errorf("expected initial 104-col hairline in watch output:\n%s", rendered)
	}
	if !strings.Contains(rendered, strings.Repeat("─", 145)) {
		t.Errorf("expected resized 145-col hairline in watch output:\n%s", rendered)
	}
}

func TestRunWatchPreservesLiveSnapshotOnSessionsProbeError(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	bal := 12.5
	var tick atomic.Int32
	var out bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- RunWatch(ctx, WatchOptions{
			Interval:     5 * time.Millisecond,
			Live:         true,
			LiveInterval: time.Millisecond,
			JSON:         true,
			Out:          &out,
			SnapshotFn: func(_ context.Context, live bool) Snapshot {
				n := tick.Add(1)
				if n >= 3 {
					cancel()
					return Snapshot{}
				}
				if n == 1 {
					return Snapshot{
						SchemaVersion:  SchemaVersion,
						GeneratedAtUTC: now.Format(time.RFC3339),
						LiveProbed:     true,
						Slots: []SlotInfo{
							{
								Slot:       "slot0",
								AuthStatus: "ready",
								Email:      "slot0@example.com",
								Usage:      UsageInfo{BalanceUnits: &bal, Source: "live"},
								GPUs: []GPURental{{
									Slot:        "slot0",
									SessionName: "?",
									GPUType:     "T4",
									EndpointID:  "ep-foreign",
									Source:      "cloud",
									IsForeign:   true,
								}},
							},
							{
								Slot:       "slot1",
								AuthStatus: "ready",
								Email:      "slot1@example.com",
								GPUs: []GPURental{{
									Slot:       "slot1",
									EndpointID: "ep-ended",
									GPUType:    "L4",
									Source:     "cloud",
								}},
							},
						},
						Alerts: []AlertItem{{Level: "warn", Code: "foreign_gpu", Slot: "slot0", SessionName: "?"}},
					}
				}
				return Snapshot{
					SchemaVersion:  SchemaVersion,
					GeneratedAtUTC: now.Add(time.Second).Format(time.RFC3339),
					LiveProbed:     true,
					Slots: []SlotInfo{
						{
							Slot:       "slot0",
							AuthStatus: "ready",
							Email:      "slot0@example.com",
							ProbeError: "sessions: timeout",
						},
						{
							Slot:       "slot1",
							AuthStatus: "ready",
							Email:      "slot1@example.com",
							ProbeError: "usage: timeout", // sessions succeeded cleanly (no GPUs left)
						},
					},
				}
			},
		})
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunWatch error: %v", err)
		}
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("RunWatch timed out")
	}

	raw := out.String()
	if strings.Contains(raw, `"ep-foreign"`) == false {
		t.Fatalf("expected ep-foreign in watch output")
	}
	// Check second snapshot preserves slot0 foreign GPU while slot1 does not resurrect ep-ended.
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	var lastSnap Snapshot
	for _, line := range lines {
		var rec struct {
			Type     string    `json:"type"`
			Snapshot *Snapshot `json:"snapshot"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err == nil && rec.Type == "snapshot" && rec.Snapshot != nil {
			lastSnap = *rec.Snapshot
		}
	}
	if len(lastSnap.Slots) != 2 || len(lastSnap.Slots[0].GPUs) != 1 || lastSnap.Slots[0].GPUs[0].EndpointID != "ep-foreign" {
		t.Fatalf("slot0 failed sessions probe did not preserve foreign GPU: %+v", lastSnap.Slots)
	}
	if len(lastSnap.Slots[1].GPUs) != 0 {
		t.Fatalf("slot1 with usage-only error resurrected stopped cloud GPU: %+v", lastSnap.Slots[1].GPUs)
	}
}

func TestColabIsWideRuneEmojiAndSlotRowAlignment(t *testing.T) {
	if got := displayWidth("🚀"); got != 2 {
		t.Fatalf("displayWidth(🚀) = %d, want 2", got)
	}
	pal := newOLEDPalette(false)
	slots := []SlotInfo{
		{Slot: "default", AuthStatus: "ready", Email: "a@example.com"},
		{Slot: "alt", AuthStatus: "ready", Email: "verylongemail@example.com"},
	}
	layout := computeFleetLayout(Snapshot{Slots: slots}, time.Now(), 70, pal)
	bal := 10.0
	line := renderSlotHeaderLine(SlotInfo{
		Slot:       "default",
		AuthStatus: "ready",
		Email:      "a@example.com",
		Usage:      UsageInfo{BalanceUnits: &bal},
	}, layout, 70, pal)
	if w := displayWidth(line); w != 70 {
		t.Fatalf("renderSlotHeaderLine width = %d, want 70: %q", w, line)
	}
}
