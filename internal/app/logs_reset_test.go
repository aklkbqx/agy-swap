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
