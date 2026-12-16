package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLogScannerExtractsResetAfterAndHTTP429Variants(t *testing.T) {
	now := time.Now()
	stamp := now.Format("0102 15:04:05.000000")

	cases := []struct {
		name    string
		errLine string
		wantFam string
		minWait time.Duration
	}{
		{
			name:    "will reset after duration",
			errLine: "E" + stamp + ` 1001 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): You have exhausted your capacity on this model. Your quota will reset after 1h41m25s.: RESOURCE_EXHAUSTED (code 429): You have exhausted your capacity on this model. Your quota will reset after 1h41m25s.`,
			wantFam: "gemini",
			minWait: 100 * time.Minute,
		},
		{
			name:    "HTTP 429 retry after without RESOURCE_EXHAUSTED",
			errLine: "E" + stamp + ` 1002 errorreport.go:282] agent executor error: transport error (HTTP 429): Too Many Requests. Retry after 25m.`,
			wantFam: "gemini",
			minWait: 23 * time.Minute,
		},
		{
			name:    "quota reached try again in",
			errLine: "E" + stamp + ` 1003 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Third-party quota reached. Try again in 2h10m.`,
			wantFam: "claude",
			minWait: 128 * time.Minute,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			logPath := filepath.Join(dir, "cli-swap-test.log")
			content := "I" + stamp + " 1 server_oauth.go:221] applyAuthResult: email=u@example.invalid, authMethod=consumer\n" +
				"I" + stamp + " 1 model_config_manager.go:375] Propagating selected model override to backend: label=\"Gemini 4 Neon (XHigh)\"\n" +
				tc.errLine + "\n"
			if err := os.WriteFile(logPath, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(logPath)
			if err != nil {
				t.Fatal(err)
			}
			ev, err := scanLogFile(logPath, info)
			if err != nil {
				t.Fatalf("scanLogFile failed: %v", err)
			}
			userEv := ev["u@example.invalid"]
			if len(userEv) == 0 {
				t.Fatalf("expected evidence for u@example.invalid, got %#v", ev)
			}
			found := false
			for _, rec := range userEv {
				if rec.State == "limited" && rec.Family == tc.wantFam && rec.Limit != nil {
					resetAt, parseErr := parseUTC(rec.Limit.ResetAt)
					if parseErr != nil {
						t.Fatalf("invalid reset_at %q: %v", rec.Limit.ResetAt, parseErr)
					}
					if rem := time.Until(resetAt); rem < tc.minWait {
						t.Fatalf("remaining = %v, want >= %v", rem, tc.minWait)
					}
					found = true
				}
			}
			if !found {
				t.Fatalf("expected limited %q record in %#v", tc.wantFam, userEv)
			}
		})
	}
}

func TestLogScannerRetainsTrailingLineWithoutNewlineAcrossScans(t *testing.T) {
	home := t.TempDir()
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	paths := Paths{Home: home, ConfigDir: t.TempDir(), LogCache: filepath.Join(home, "log-cache.json")}
	now := time.Now()
	stamp := now.Format("0102 15:04:05.000000")
	logPath := filepath.Join(logDir, "cli-swap-partial.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	content := "I" + stamp + " 1 server_oauth.go:221] applyAuthResult: email=u@example.invalid, authMethod=consumer\n" +
		"I" + stamp + " 1 model_config_manager.go:375] Propagating selected model override to backend: label=\"Gemini 4 Neon\"\n" +
		"E" + stamp + " 1 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 2h0m."
	if err := os.WriteFile(logPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	sc := NewLogScanner(paths)
	_, ev1, err := sc.Scan()
	if err != nil {
		t.Fatal(err)
	}
	_, ev2, err := sc.Scan()
	if err != nil {
		t.Fatal(err)
	}
	for idx, ev := range []map[string]map[string]EvidenceRecord{ev1, ev2} {
		recs := ev["u@example.invalid"]
		limited := false
		for _, r := range recs {
			if r.State == "limited" && r.Family == "gemini" {
				limited = true
			}
		}
		if !limited {
			t.Fatalf("scan #%d dropped trailing partial-line limited record: %#v", idx+1, ev)
		}
	}
}

func TestLogScannerClearsOrphanPendingOnAuthSwitch(t *testing.T) {
	now := time.Now()
	stamp := now.Format("0102 15:04:05.000000")
	logPath := filepath.Join(t.TempDir(), "cli-swap-authswitch.log")
	content := "I" + stamp + " 1 server_oauth.go:221] applyAuthResult: email=a@example.invalid, authMethod=consumer\n" +
		"I" + stamp + " 1 model_config_manager.go:375] Propagating selected model override to backend: label=\"Claude Opus 5.5\"\n" +
		"I" + stamp + " 1 server.go:1887] Sending user message to conversation 11111111-1111-1111-1111-111111111111\n" +
		"I" + stamp + " 2 server_oauth.go:221] applyAuthResult: email=b@example.invalid, authMethod=consumer\n" +
		"I" + stamp + " 2 model_config_manager.go:375] Propagating selected model override to backend: label=\"Gemini 4 Neon\"\n" +
		"E" + stamp + " 2 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 2h0m.\n"
	if err := os.WriteFile(logPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := scanLogFile(logPath, info)
	if err != nil {
		t.Fatal(err)
	}
	if len(ev["a@example.invalid"]) != 0 {
		t.Fatalf("orphan pending must not attribute B's 429 to A: %#v", ev["a@example.invalid"])
	}
	foundB := false
	for _, r := range ev["b@example.invalid"] {
		if r.State == "limited" && r.Family == "gemini" {
			foundB = true
		}
	}
	if !foundB {
		t.Fatalf("expected gemini limited on B, got %#v", ev["b@example.invalid"])
	}
}

func TestLogScannerSameSecondOrderingAndGlogPrecedence(t *testing.T) {
	now := time.Now()
	day := now.Format("0102")
	hhmmss := now.Format("15:04:05")
	logPath := filepath.Join(t.TempDir(), "cli-swap-samesec.log")
	content := "I" + day + " " + hhmmss + ".100000 1 server_oauth.go:221] applyAuthResult: email=u@example.invalid, authMethod=consumer\n" +
		"I" + day + " " + hhmmss + ".100000 1 model_config_manager.go:375] Propagating selected model override to backend: label=\"Gemini 4 Neon\"\n" +
		"I" + day + " " + hhmmss + ".100000 1 server.go:1887] Sending user message to conversation 22222222-2222-2222-2222-222222222222\n" +
		"I" + day + " " + hhmmss + ".150000 1 trace.go:1] streamGenerateContent ResponseID: r-1\n" +
		"I" + day + " " + hhmmss + ".200000 1 server.go:2] Stream completed for 22222222-2222-2222-2222-222222222222\n" +
		"E" + day + " " + hhmmss + ".800000 1 errorreport.go:282] agent executor error (payload ts 2025-01-01 00:00:00): transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 2h0m.\n"
	if err := os.WriteFile(logPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := scanLogFile(logPath, info)
	if err != nil {
		t.Fatal(err)
	}
	gotLimited := false
	for _, r := range ev["u@example.invalid"] {
		if r.State == "limited" && r.Limit != nil {
			obs, err := parseUTC(r.ObservedAt)
			if err != nil || obs.Year() == 2025 {
				t.Fatalf("glog header timestamp hijacked by body date: %q", r.ObservedAt)
			}
			gotLimited = true
		}
	}
	if !gotLimited {
		t.Fatalf("same-second later limited event was dropped after earlier available: %#v", ev)
	}
}
