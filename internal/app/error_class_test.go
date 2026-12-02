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
			name:   "account verification required with 403",
			line:   "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: transport error (PermissionDenied, HTTP 403): VALIDATION_REQUIRED: Please verify your account to continue.",
			class:  agyErrClassVerify,
			action: agyErrActionHalt,
		},
		{
			name:   "verify your account message",
			line:   "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: verify your account before using Antigravity",
			class:  agyErrClassVerify,
			action: agyErrActionHalt,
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
		{name: "conversation title generation 429", line: "E1202 14:56:44.915254    3375 errorreport.go:282] conversation title generation for 35ff1bea-3410-47de-ab24-8e29c293b27c: transport error (ResourceExhausted, HTTP 429): You have exhausted your capacity on this model. Your quota will reset after 2h23m20s.: RESOURCE_EXHAUSTED (code 429): You have exhausted your capacity on this model. Your quota will reset after 2h23m20s."},
		{name: "conversation title source noise", line: "E1202 14:56:45.451926    3375 conversation_title.go:219] Conversation title generation failed for 35ff1bea-3410-47de-ab24-8e29c293b27c: transport error (ResourceExhausted, HTTP 429): You have exhausted your capacity on this model."},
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
		agyErrClassVerify:           false,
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

func TestIsRealAgyLogErrorLineIgnoresConversationTitle(t *testing.T) {
	line := "E1202 14:56:45.451926    3375 conversation_title.go:219] Conversation title generation failed for 35ff1bea-3410-47de-ab24-8e29c293b27c: transport error (ResourceExhausted, HTTP 429): You have exhausted your capacity on this model."
	if isRealAgyLogErrorLine(line) {
		t.Fatalf("isRealAgyLogErrorLine(%q) = true, want false", line)
	}
}

func TestErrorClassVerifyRequiredHaltsAndNeverSwaps(t *testing.T) {
	lines := []string{
		"E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: transport error (PermissionDenied, HTTP 403): VALIDATION_REQUIRED: Please verify your account",
		"E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: Please verify your account to continue",
		"VALIDATION_REQUIRED: verification needed",
	}
	for _, line := range lines {
		info := classifyAgyErrorLine(line)
		if info.Class != agyErrClassVerify || info.Action != agyErrActionHalt {
			t.Fatalf("classifyAgyErrorLine(%q) = %+v, want verify_required/halt", line, info)
		}
		if info.Class.canSwap() {
			t.Fatalf("verify_required must never swap")
		}
	}
	perm := classifyAgyErrorLine("E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: transport error (PermissionDenied, HTTP 403): The caller does not have permission: PERMISSION_DENIED (code 7)")
	if perm.Class != agyErrClassPermission || !perm.Class.canSwap() {
		t.Fatalf("generic permission denied should remain swappable permission, got %+v", perm)
	}
}

func TestErrorClassPostResumeFatalLine(t *testing.T) {
	cases := []struct {
		name string
		line string
		want bool
	}{
		{"400 invalid argument", "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: generating and executing: transport error (InvalidArgument, HTTP 400): Request contains an invalid argument.: INVALID_ARGUMENT (code 3)", true},
		{"bad request plain", "transport error (InvalidArgument, HTTP 400): bad request", true},
		{"loadtrajectory failure", "E1129 09:12:01.000001  1234 errorreport.go:282] LoadTrajectory failed for conv-123: not found", true},
		{"loadtrajectory from cascade_manager", "E1129 09:12:01.000001  1234 cascade_manager.go:95] LoadTrajectory failed for conv-123: not found", true},
		{"loadtrajectory from server", "E1129 09:12:01.000001  1234 server.go:120] LoadTrajectory failed for conv-123: not found", true},
		{"conversation not found from store_client", "E1129 09:12:01.000001  1234 store_client.go:84] conversation 35ff1bea-3410-47de-ab24-8e29c293b27c not found", true},
		{"non-trajectory error from server ignored", "E1129 09:12:01.000001  1234 server.go:120] HTTP 400 INVALID_ARGUMENT", false},
		{"non-trajectory error from store_client ignored", "E1129 09:12:01.000001  1234 store_client.go:84] HTTP 403 PERMISSION_DENIED", false},
		{"failed to ensure trajectory", "E1129 09:12:01.000001  1234 errorreport.go:282] Failed to ensure trajectory 1b2c loaded in GetTrajectory: failed to load trajectory 1b2c: trajectory 1b2c not found in any store: file does not exist", true},
		{"conversation id not found", "E1129 09:12:01.000001  1234 errorreport.go:282] conversation 35ff1bea-3410-47de-ab24-8e29c293b27c not found", true},
		{"model unavailable", "E1130 12:54:13.303762  316027 errorreport.go:282] failed to construct executor: unknown model key MODEL_PLACEHOLDER_M535: model not found", true},
		{"permission denied", "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: transport error (PermissionDenied, HTTP 403): PERMISSION_DENIED", true},
		{"tos violation must halt not fallback", "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: transport error (PermissionDenied, HTTP 403): TOS_VIOLATION: account suspended", false},
		{"verify required must halt not fallback", "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: transport error (PermissionDenied, HTTP 403): VALIDATION_REQUIRED: verify your account", false},
		{"info line ignored", "I1129 09:12:01.000001  1234 server.go:120] LoadTrajectory completed", false},
		{"noise source ignored", "E1129 09:12:01.000001  1234 search_web.go:88] HTTP 400 INVALID_ARGUMENT", false},
		{"context canceled ignored", "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: context canceled", false},
		{"quota line is not post-resume fatal", "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 3h.", false},
		{"empty line", "  ", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isPostResumeFatalLine(tc.line); got != tc.want {
				t.Fatalf("isPostResumeFatalLine(%q) = %v, want %v", tc.line, got, tc.want)
			}
		})
	}
}
