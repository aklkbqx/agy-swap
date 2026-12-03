package app

import "testing"

func TestIsRealAgyLogErrorLineFatalGlogPrefixAndFalsePositiveGuard(t *testing.T) {
	cases := []struct {
		name string
		line string
		want bool
	}{
		{
			name: "standard error glog line",
			line: "E1203 13:10:51.346870 19016 errorreport.go:282] agent executor error: Individual quota reached.",
			want: true,
		},
		{
			name: "fatal glog line from errorreport",
			line: "F1203 13:10:51.346870 19016 errorreport.go:282] fatal quota failure",
			want: true,
		},
		{
			name: "fatal glog line from non-noise source",
			line: "F1203 13:10:51.346870 19016 executor.go:88] unrecoverable auth failure",
			want: true,
		},
		{
			name: "fatal glog line from noise source still filtered",
			line: "F1203 13:10:51.346870 19016 llm_monitor.go:88] monitor fatal error",
			want: false,
		},
		{
			name: "fatal glog line from runner noise source still filtered",
			line: "F1203 13:10:51.346870 19016 runner.go:961] monitor runner failed",
			want: false,
		},
		{
			name: "plain line starting with F must not false-positive",
			line: "Forwarding user message to conversation 42c2c025-e94f-44a6-9e68-6012cd10d0e2",
			want: false,
		},
		{
			name: "plain Failed line without executor marker must not false-positive",
			line: "Failed to load optional workspace theme",
			want: false,
		},
		{
			name: "info glog line ignored",
			line: "I1203 13:10:51.346870 19016 server.go:100] Started request",
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isRealAgyLogErrorLine(tc.line); got != tc.want {
				t.Fatalf("isRealAgyLogErrorLine(%q) = %v, want %v", tc.line, got, tc.want)
			}
		})
	}
}

func TestIsQuotaExhaustedOutputLineExpandedMarkers(t *testing.T) {
	wantTrue := []string{
		"Weekly quota reached. Resets in 2h.",
		"Usage limit reached. Try again in 30m.",
		"transport error (HTTP 429): Too Many Requests",
		"RESOURCE_EXHAUSTED (code 429): quota reached",
		"Credits exhausted for this account",
		"Insufficient quota to complete request",
		"Out of quota on Gemini pool",
		"Capacity exhausted on this model",
	}
	for _, line := range wantTrue {
		if !isQuotaExhaustedOutputLine(line) {
			t.Fatalf("isQuotaExhaustedOutputLine(%q) = false, want true", line)
		}
	}
	wantFalse := []string{
		"502 bad gateway: quota reached",
		"normal assistant output about HTTP status codes",
		"",
	}
	for _, line := range wantFalse {
		if isQuotaExhaustedOutputLine(line) {
			t.Fatalf("isQuotaExhaustedOutputLine(%q) = true, want false", line)
		}
	}
}
