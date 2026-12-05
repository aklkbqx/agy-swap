package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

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
			action: agyErrActionNone,
		},
		{
			name:   "server capacity",
			line:   "agent executor error: transport error (ResourceExhausted, HTTP 429): MODEL_CAPACITY_EXHAUSTED",
			class:  agyErrClassRateLimit,
			action: agyErrActionNone,
		},
		{
			name:   "upstream 503 during generation",
			line:   "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: generating and executing: transport error (Unavailable, HTTP 503): The service is currently unavailable.",
			class:  agyErrClassTransient,
			action: agyErrActionNone,
		},
		{
			name:   "deadline during generation",
			line:   "E1129 09:12:01.000001  1234 errorreport.go:282] agent executor error: generating and executing: Post \"https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent\": context deadline exceeded",
			class:  agyErrClassTransient,
			action: agyErrActionNone,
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
			action: agyErrActionNone,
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
		agyErrClassRateLimit:        false,
		agyErrClassTransient:        false,
		agyErrClassAuth:             true,
		agyErrClassModelUnavailable: true,
		agyErrClassPermission:       true,
		agyErrClassVerify:           false,
		agyErrClassTOS:              false,
		agyErrClassNotProvisioned:   true,
		agyErrClassUnknown:          false,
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

func TestErrorClassMCPNoiseAndCoreBackendToSVerifyFailClosed(t *testing.T) {
	t.Run("MCP noise sources never misclassify as Google auth", func(t *testing.T) {
		lines := []string{
			`E1202 02:10:48.100000 1234 mcp_manager.go:1480] failed to refresh mcp server notion: HTTP 401 unauthenticated`,
			`E1202 02:10:48.200000 1234 mcp_oauth.go:92] OAuth refresh failed: invalid_grant`,
			`E1202 02:10:48.300000 1234 mcp_client.go:214] token expired while calling remote tool`,
			`E1202 02:10:48.400000 1234 rpcs_plugin_auth.go:110] Not reloading plugin MCP servers: cannot get the signed-in user: unauthenticated`,
			`E1202 02:10:48.500000 1234 errorreport.go:282] MCP server "notion" returned HTTP 401 unauthenticated`,
			`E1202 02:10:48.600000 1234 errorreport.go:282] mcp oauth token refresh failed: invalid_grant`,
			`E1202 02:10:48.700000 1234 errorreport.go:282] agent executor error: mcp server context7 returned HTTP 401 token expired`,
			`Error: MCP client for tuhmo: invalid_grant (HTTP 401)`,
			`Post "https://mcp.notion.com/token": HTTP 401 invalid_grant`,
		}
		for _, line := range lines {
			got := classifyAgyErrorLine(line)
			if got.Class != agyErrClassNone {
				t.Fatalf("classifyAgyErrorLine(%q) = %+v, want agyErrClassNone", line, got)
			}
		}
	})

	t.Run("Google auth errors still classify as auth", func(t *testing.T) {
		lines := []string{
			`E1202 02:10:48.800000 1234 errorreport.go:282] agent executor error: transport error (Unauthenticated, HTTP 401): Request had invalid authentication credentials.`,
			`E1202 02:10:48.900000 1234 errorreport.go:282] agent executor error: error getting token source: You are not logged into Antigravity.`,
			`invalid_grant: token expired`,
		}
		for _, line := range lines {
			got := classifyAgyErrorLine(line)
			if got.Class != agyErrClassAuth || got.Action != agyErrActionRefreshThenSwitch {
				t.Fatalf("classifyAgyErrorLine(%q) = %+v, want auth/refresh_then_switch", line, got)
			}
		}
	})

	t.Run("core backend sources bypass noise filtering for ToS and Verify markers", func(t *testing.T) {
		cases := []struct {
			name  string
			line  string
			class agyErrorClass
		}{
			{"client.go tos_violation", `E1202 02:10:49.000000 1234 client.go:40] TOS_VIOLATION: blocked`, agyErrClassTOS},
			{"provider.go validation_required", `E1202 02:10:49.100000 1234 provider.go:88] VALIDATION_REQUIRED: verify your account`, agyErrClassVerify},
			{"server.go account_disabled", `E1202 02:10:49.200000 1234 server.go:120] account_disabled`, agyErrClassTOS},
			{"server_oauth.go account disabled", `F1202 02:10:49.300000 1234 server_oauth.go:44] account disabled by administrator`, agyErrClassTOS},
			{"store_client.go policy violation", `E1202 02:10:49.400000 1234 store_client.go:84] policy violation detected`, agyErrClassTOS},
			{"cascade_manager.go appeal_url", `E1202 02:10:49.500000 1234 cascade_manager.go:95] failed with appeal_url=https://support.google.com/appeal`, agyErrClassTOS},
			{"error_parsing.go appeals.google", `E1202 02:10:49.600000 1234 error_parsing.go:29] visit https://appeals.google.com/submit`, agyErrClassTOS},
			{"MCP text on executor line does not suppress ToS/Verify", `E1202 02:10:49.700000 1234 errorreport.go:282] agent executor error: mcp server call failed: VALIDATION_REQUIRED`, agyErrClassVerify},
			{"background loadCodeAssist with account_disabled", `E1202 02:10:49.800000 1234 errorreport.go:282] failed to get load code assist response: account_disabled`, agyErrClassTOS},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := classifyAgyErrorLine(tc.line)
				if got.Class != tc.class || got.Action != agyErrActionHalt {
					t.Fatalf("classifyAgyErrorLine(%q) = %+v, want class=%q action=%q", tc.line, got, tc.class, agyErrActionHalt)
				}
				if got.Class.canSwap() {
					t.Fatalf("%q must never be swappable", got.Class)
				}
				if isPostResumeFatalLine(tc.line) {
					t.Fatalf("ToS/Verify line must never trigger post-resume fallback: %q", tc.line)
				}
			})
		}
	})

	t.Run("always-ignore external sources stay ignored even with ToS/Verify text", func(t *testing.T) {
		lines := []string{
			`E1202 02:10:50.000000 1234 connector.go:77] VALIDATION_REQUIRED: verify your account on external connector`,
			`E1202 02:10:50.100000 1234 llm_monitor.go:10] TOS_VIOLATION`,
			`E1202 02:10:50.200000 1234 mcp_oauth.go:99] VALIDATION_REQUIRED`,
			`E1202 02:10:50.300000 1234 mcp_manager.go:100] account_disabled`,
			`I1202 02:10:50.400000 1234 server.go:10] TOS_VIOLATION documented in help`,
		}
		for _, line := range lines {
			if got := classifyAgyErrorLine(line); got.Class != agyErrClassNone {
				t.Fatalf("classifyAgyErrorLine(%q) = %+v, want agyErrClassNone", line, got)
			}
		}
	})
}

func TestErrorClassExpandedQuota429ResetAfter503MCPExclusionAndTightToS(t *testing.T) {
	cases := []struct {
		name      string
		line      string
		class     agyErrorClass
		action    agyErrorAction
		family    string
		wantReset string
	}{
		{
			name:      "reset after long duration upgrades to quota and parses ResetIn",
			line:      `E1203 19:00:39.408741 155065 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): You have exhausted your capacity on this model. Your quota will reset after 1h41m25s.: RESOURCE_EXHAUSTED (code 429)`,
			class:     agyErrClassQuota,
			action:    agyErrActionSwitch,
			wantReset: "1h41m25s",
		},
		{
			name:      "short reset after stays rate_limit and still parses ResetIn",
			line:      `E1129 09:12:01.000001 1234 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): You have exhausted your capacity on this model. Your quota will reset after 0m42s.: RESOURCE_EXHAUSTED (code 8)`,
			class:     agyErrClassRateLimit,
			action:    agyErrActionNone,
			wantReset: "42s",
		},
		{
			name:      "short RESOURCE_EXHAUSTED Resets in <5m stays rate_limit and never swaps",
			line:      `E1203 19:00:39.408741 155065 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): RESOURCE_EXHAUSTED (code 429): Resets in 45s`,
			class:     agyErrClassRateLimit,
			action:    agyErrActionNone,
			wantReset: "45s",
		},
		{
			name:      "MODEL_CAPACITY_EXHAUSTED with Resets in stays rate_limit and never swaps",
			line:      `E1203 19:00:39.408741 155065 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): MODEL_CAPACITY_EXHAUSTED: Resets in 30m`,
			class:     agyErrClassRateLimit,
			action:    agyErrActionNone,
			wantReset: "30m0s",
		},
		{
			name:      "weekly quota reached with Resets in",
			line:      `E1203 19:08:19.000000 1234 errorreport.go:282] agent executor error: Weekly quota reached. Resets in 2h15m.`,
			class:     agyErrClassQuota,
			action:    agyErrActionSwitch,
			wantReset: "2h15m0s",
		},
		{
			name:      "usage limit reached with try again in",
			line:      `E1203 19:08:19.000000 1234 errorreport.go:282] agent executor error: Usage limit reached. Try again in 30m.`,
			class:     agyErrClassQuota,
			action:    agyErrActionSwitch,
			wantReset: "30m0s",
		},
		{
			name:      "plain HTTP 429 Too Many Requests without RESOURCE_EXHAUSTED",
			line:      `E1203 19:08:19.000000 1234 errorreport.go:282] agent executor error: transport error (HTTP 429): Too Many Requests. Retry after 45s.`,
			class:     agyErrClassRateLimit,
			action:    agyErrActionNone,
			wantReset: "45s",
		},
		{
			name:   "credits exhausted",
			line:   `E1203 19:08:19.000000 1234 errorreport.go:282] agent executor error: Credits exhausted for this account.`,
			class:  agyErrClassQuota,
			action: agyErrActionSwitch,
		},
		{
			name:   "json quota exhausted",
			line:   `{"type":"error","status":"RESOURCE_EXHAUSTED","message":"quota exhausted"}`,
			class:  agyErrClassQuota,
			action: agyErrActionSwitch,
		},
		{
			name:   "model overloaded on executor",
			line:   `E1203 19:08:19.000000 1234 errorreport.go:282] agent executor error: model is overloaded due to high demand`,
			class:  agyErrClassRateLimit,
			action: agyErrActionNone,
		},
		{
			name:      "warning-level errorreport.go quota line",
			line:      `W1203 19:08:19.000000 1234 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 1h33m45s.`,
			class:     agyErrClassQuota,
			action:    agyErrActionSwitch,
			family:    "gemini",
			wantReset: "1h33m45s",
		},
		{
			name:      "pre-invocation hook context summarization quota",
			line:      `E1203 19:09:36.301303 165845 errorreport.go:282] pre-invocation hook: context summarization: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 1h32m28s.`,
			class:     agyErrClassQuota,
			action:    agyErrActionSwitch,
			family:    "gemini",
			wantReset: "1h32m28s",
		},
		{
			name:   "pre-invocation hook transient deadline",
			line:   `E1203 19:09:36.301303 165845 errorreport.go:282] pre-invocation hook: context summarization: context deadline exceeded`,
			class:  agyErrClassTransient,
			action: agyErrActionNone,
		},
		{
			name:   "bare errorreport UNAVAILABLE code 503",
			line:   `E1203 19:08:19.000000 1234 errorreport.go:282] UNAVAILABLE (code 503): The service is currently unavailable.`,
			class:  agyErrClassTransient,
			action: agyErrActionNone,
		},
		{
			name:  "local MCP tool registry unknown component must NOT trigger kill",
			line:  `E1203 18:31:34.000000 1234 errorreport.go:282] failed to construct executor: failed to resolve components: unknown component: tool "call_mcp_tool" not found in registry`,
			class: agyErrClassNone,
		},
		{
			name:  "local tool registry failure short form must NOT trigger kill",
			line:  `E1203 18:31:34.000000 1234 errorreport.go:282] failed to resolve components: unknown component: tool "call_mcp_tool" not found in registry`,
			class: agyErrClassNone,
		},
		{
			name:  "third-party non-Google URL mentioning policy violation must NOT trip global ToS breaker",
			line:  `E1203 19:00:00.000000 1234 errorreport.go:282] Post "https://api.stripe.com/v1/charges": policy violation — verify your account`,
			class: agyErrClassNone,
		},
		{
			name:  "MCP server error mentioning terms of service must NOT trip global ToS breaker",
			line:  `E1203 19:00:00.000000 1234 errorreport.go:282] mcp server "notion" returned error: violating the terms of service`,
			class: agyErrClassNone,
		},
		{
			name:  "post-tool hook mentioning policy violation must NOT trip global ToS breaker",
			line:  `E1203 19:00:00.000000 1234 errorreport.go:282] post-tool hook "lint" failed: policy violation`,
			class: agyErrClassNone,
		},
		{
			name:      "RESOURCE_EXHAUSTED Resets in >7d (7d 1h) stays quota and swappable",
			line:      `E1203 19:00:39.408741 155065 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): RESOURCE_EXHAUSTED (code 429): Resets in 7d 1h`,
			class:     agyErrClassQuota,
			action:    agyErrActionSwitch,
			wantReset: "169h0m0s",
		},
		{
			name:      "RESOURCE_EXHAUSTED Resets in 14d stays quota and swappable",
			line:      `E1203 19:00:39.408741 155065 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): RESOURCE_EXHAUSTED: Resets in 14d`,
			class:     agyErrClassQuota,
			action:    agyErrActionSwitch,
			wantReset: "336h0m0s",
		},
		{
			name:      "RESOURCE_EXHAUSTED Resets in 169h stays quota and swappable",
			line:      `E1203 19:00:39.408741 155065 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): RESOURCE_EXHAUSTED: Resets in 169h`,
			class:     agyErrClassQuota,
			action:    agyErrActionSwitch,
			wantReset: "169h0m0s",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyAgyErrorLine(tc.line)
			if got.Class != tc.class || got.Action != tc.action {
				t.Fatalf("classifyAgyErrorLine() = class=%q action=%q, want class=%q action=%q", got.Class, got.Action, tc.class, tc.action)
			}
			if tc.family != "" && got.Family != tc.family {
				t.Fatalf("family = %q, want %q", got.Family, tc.family)
			}
			if tc.wantReset != "" && got.ResetIn.String() != tc.wantReset {
				t.Fatalf("ResetIn = %v, want %s", got.ResetIn, tc.wantReset)
			}
		})
	}
}

func TestDetectFreshQuotaExhaustionFiltersShortAndCapacity(t *testing.T) {
	writeLog := func(t *testing.T, now time.Time, errLine string) Paths {
		t.Helper()
		paths := testPaths(t)
		logPath := filepath.Join(paths.Home, ".gemini", "antigravity-cli", "cli.log")
		if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
			t.Fatal(err)
		}
		prefix := fmt.Sprintf("I%02d%02d %02d:%02d:%02d", int(now.Month()), now.Day(), now.Hour(), now.Minute(), now.Second())
		content := strings.Join([]string{
			prefix + " applyAuthResult: email=user@example.com",
			prefix + ` label = "Gemini 4 Neon"`,
			prefix + " " + errLine,
		}, "\n") + "\n"
		if err := os.WriteFile(logPath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return paths
	}

	now := time.Now().Truncate(time.Second)
	since := now.Add(-time.Minute)

	t.Run("ignores short <=5m limit", func(t *testing.T) {
		paths := writeLog(t, now, "RESOURCE_EXHAUSTED Resets in 42s")
		hit, fam := detectFreshQuotaExhaustion(NewLogScanner(paths), "user@example.com", since)
		if hit {
			t.Fatalf("short 42s limit must not trigger quota exhaustion fallback, got hit=%v fam=%q", hit, fam)
		}
	})

	t.Run("ignores MODEL_CAPACITY_EXHAUSTED even >5m", func(t *testing.T) {
		paths := writeLog(t, now, "MODEL_CAPACITY_EXHAUSTED: Resets in 30m")
		hit, fam := detectFreshQuotaExhaustion(NewLogScanner(paths), "user@example.com", since)
		if hit {
			t.Fatalf("MODEL_CAPACITY_EXHAUSTED must not trigger quota exhaustion fallback, got hit=%v fam=%q", hit, fam)
		}
	})

	t.Run("triggers on >5m quota exhaustion", func(t *testing.T) {
		paths := writeLog(t, now, "RESOURCE_EXHAUSTED Resets in 1h")
		hit, fam := detectFreshQuotaExhaustion(NewLogScanner(paths), "user@example.com", since)
		if !hit || fam != "gemini" {
			t.Fatalf("detectFreshQuotaExhaustion = (%v, %q), want (true, gemini)", hit, fam)
		}
	})
}
