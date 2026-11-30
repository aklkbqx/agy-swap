package app

import "testing"

// Lines below are taken from real agy logs (identities removed). Each class
// maps to one recovery action; noise from background subsystems maps to none.
func TestClassifyAgyErrorLine(t *testing.T) {
	cases := []struct {
		name   string
		line   string
		class  agyErrorClass
		action agyErrorAction
		family string
		model  string
	}{
		{
			name:   "model key missing from this account's catalog",
			line:   "E1130 12:54:13.303762  316027 errorreport.go:282] failed to construct executor: unknown model key MODEL_PLACEHOLDER_M535: model not found",
			class:  agyErrClassModelUnavailable,
			action: agyErrActionSwitchModelCapable,
			model:  "MODEL_PLACEHOLDER_M535",
		},
		{
			name:   "model key missing, short form",
			line:   "E1130 12:54:13.305120  316027 errorreport.go:282] unknown model key MODEL_PLACEHOLDER_M535: model not found",
			class:  agyErrClassModelUnavailable,
			action: agyErrActionSwitchModelCapable,
			model:  "MODEL_PLACEHOLDER_M535",
		},
		{
			name:   "gemini individual quota",
			line:   "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 3h2m1s.: RESOURCE_EXHAUSTED (code 8): Individual quota reached.",
			class:  agyErrClassQuota,
			action: agyErrActionSwitch,
			family: "gemini",
		},
		{
			name:   "third-party quota",
			line:   "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Third-party quota reached. Please switch to Gemini models or upgrade your subscription to increase your limits. Resets in 4h0m0s.: RESOURCE_EXHAUSTED",
			class:  agyErrClassQuota,
			action: agyErrActionSwitch,
			family: "claude",
		},
		{
			name:   "short per-model capacity window",
			line:   "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): You have exhausted your capacity on this model. Your quota will reset after 0m42s.: RESOURCE_EXHAUSTED (code 8)",
			class:  agyErrClassRateLimit,
			action: agyErrActionBackoffThenSwitch,
		},
		{
			name:   "server capacity",
			line:   "agent executor error: transport error (ResourceExhausted, HTTP 429): MODEL_CAPACITY_EXHAUSTED",
			class:  agyErrClassRateLimit,
			action: agyErrActionBackoffThenSwitch,
		},
		{
			name:   "upstream 503 during generation",
			line:   "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: generating and executing: transport error (Unavailable, HTTP 503): The service is currently unavailable.",
			class:  agyErrClassTransient,
			action: agyErrActionRetrySame,
		},
		{
			name:   "deadline during generation",
			line:   "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: generating and executing: Post \"https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent\": context deadline exceeded",
			class:  agyErrClassTransient,
			action: agyErrActionRetrySame,
		},
		{
			name:   "expired token",
			line:   "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: transport error (Unauthenticated, HTTP 401): Request had invalid authentication credentials.",
			class:  agyErrClassAuth,
			action: agyErrActionRefreshThenSwitch,
		},
		{
			name:   "executor not logged in",
			line:   "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: error getting token source: You are not logged into Antigravity.",
			class:  agyErrClassAuth,
			action: agyErrActionRefreshThenSwitch,
		},
		{
			name:   "permission denied",
			line:   "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: transport error (PermissionDenied, HTTP 403): The caller does not have permission: PERMISSION_DENIED (code 7)",
			class:  agyErrClassPermission,
			action: agyErrActionSwitch,
		},
		{
			name:   "terms of service violation",
			line:   "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: transport error (PermissionDenied, HTTP 403): This account has been disabled for violating the Terms of Service: TOS_VIOLATION",
			class:  agyErrClassTOS,
			action: agyErrActionHalt,
		},
		{
			name:   "account not provisioned",
			line:   "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: transport error (FailedPrecondition, HTTP 400): User has not been onboarded: FAILED_PRECONDITION (code 9)",
			class:  agyErrClassNotProvisioned,
			action: agyErrActionOnboardThenSwitch,
		},
		{
			name:   "malformed request is not an account problem",
			line:   "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: generating and executing: transport error (InvalidArgument, HTTP 400): Request contains an invalid argument.: INVALID_ARGUMENT (code 3): Request contains an invalid argument.",
			class:  agyErrClassBadRequest,
			action: agyErrActionNone,
		},
		{
			name:   "unrecognised executor failure",
			line:   "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: generating and executing: something new went wrong",
			class:  agyErrClassUnknown,
			action: agyErrActionRetryThenSwitch,
		},
		// Background subsystems: none of these say the account cannot work.
		{name: "background model poll over TLS", line: "E1129 09:12:01.000001  1234 errorreport.go:282] Failed to poll FetchAvailableModels: failed to get load code assist response: Post \"https://daily-cloudcode-pa.googleapis.com/v1internal:loadCodeAssist\": tls: failed to verify certificate: x509: OSStatus -26276"},
		// Every session logs this at startup before token storage loads.
		{name: "startup token source not ready", line: "E1128 20:27:37.012930      95 errorreport.go:282] error getting token source: You are not logged into Antigravity."},
		{name: "background experiments poll while logged out", line: "E1129 09:12:01.000001  1234 errorreport.go:282] Failed to poll ListExperiments: error getting token source: You are not logged into Antigravity."},
		{name: "background loadCodeAssist TLS", line: "E1129 09:12:01.000001  1234 errorreport.go:282] failed to get load code assist response: Post \"https://daily-cloudcode-pa.googleapis.com/v1internal:loadCodeAssist\": tls: failed to verify certificate: x509: OSStatus -26276"},
		{name: "background user info timeout", line: "E1129 09:12:01.000001  1234 errorreport.go:282] Post \"https://daily-cloudcode-pa.googleapis.com/v1internal:fetchUserInfo\": context deadline exceeded"},
		{name: "model config fetch", line: "E1129 09:12:01.000001  1234 server.go:120] failed to get model config: failed to get load code assist response: tls: failed to verify certificate"},
		{name: "web search tool quota", line: "E1129 09:12:01.000001  1234 search_web.go:88] error searching web: transport error (ResourceExhausted, HTTP 429): You have exhausted your capacity on this model. Your quota will reset after 0m42s.: RESOURCE_EXHAUSTED (code 8)"},
		{name: "rules noise", line: "E1129 09:12:01.000001  1234 rules.go:51] Invalid rule trigger: CORTEX_MEMORY_TRIGGER_UNSPECIFIED"},
		{name: "trajectory lookup", line: "E1129 09:12:01.000001  1234 errorreport.go:282] Failed to ensure trajectory 1b2c loaded in GetTrajectory: failed to load trajectory 1b2c: trajectory 1b2c not found in any store: file does not exist"},
		{name: "connector token refresh", line: "E1129 09:12:01.000001  1234 connector.go:77] Failed to refresh token for notion: Post \"https://mcp.notion.com/token\": tls: failed to verify certificate"},
		{name: "telemetry", line: "E1129 09:12:01.000001  1234 client.go:40] Post \"https://play.googleapis.com/log\": dial tcp: i/o timeout"},
		{name: "llm monitor", line: "E1129 09:12:01.000001  1234 llm_monitor.go:12] agent executor error: transport error (Unavailable, HTTP 503)"},
		{name: "info line", line: "I1129 09:12:01.000001  1234 server.go:120] model not found in cache, fetching"},
		{name: "empty", line: "   "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyAgyErrorLine(tc.line)
			if got.Class != tc.class || got.Action != tc.action {
				t.Fatalf("classifyAgyErrorLine() = class %q action %q, want class %q action %q", got.Class, got.Action, tc.class, tc.action)
			}
			if got.Family != tc.family {
				t.Fatalf("family = %q, want %q", got.Family, tc.family)
			}
			if got.Model != tc.model {
				t.Fatalf("model = %q, want %q", got.Model, tc.model)
			}
		})
	}
}

// Every class that asks for a switch must say so, so the supervisor can treat
// classes uniformly.
func TestAgyErrorClassTriggersSwap(t *testing.T) {
	swap := map[agyErrorClass]bool{
		agyErrClassQuota:            true,
		agyErrClassRateLimit:        true,
		agyErrClassTransient:        true,
		agyErrClassAuth:             true,
		agyErrClassModelUnavailable: true,
		agyErrClassPermission:       true,
		agyErrClassTOS:              false,
		agyErrClassNotProvisioned:   true,
		agyErrClassUnknown:          true,
		agyErrClassBadRequest:       false,
		agyErrClassNone:             false,
	}
	for class, want := range swap {
		if got := class.canSwap(); got != want {
			t.Errorf("%q.canSwap() = %v, want %v", class, got, want)
		}
	}
}
