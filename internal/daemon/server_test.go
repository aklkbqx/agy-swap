package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/daemon/providers"
	"github.com/coder/websocket"
)

type mockProvider struct {
	id       string
	snap     providers.ProviderSnapshot
	swapFn   func(req providers.SwapRequest) (providers.SwapResult, error)
	refCount int
}

func (m *mockProvider) ID() string { return m.id }
func (m *mockProvider) Snapshot(_ context.Context) (providers.ProviderSnapshot, error) {
	return m.snap, nil
}
func (m *mockProvider) Refresh(_ context.Context) (providers.ProviderSnapshot, error) {
	m.refCount++
	return m.snap, nil
}
func (m *mockProvider) Swap(_ context.Context, req providers.SwapRequest) (providers.SwapResult, error) {
	if m.swapFn != nil {
		return m.swapFn(req)
	}
	return providers.SwapResult{Provider: m.id, Switched: true, Mode: "global", To: req.Account}, nil
}
func (m *mockProvider) BuildIsolatedLaunch(account string, extraArgs []string) ([]string, map[string]string, error) {
	return append([]string{m.id, "--acct", account}, extraArgs...), nil, nil
}
func (m *mockProvider) Doctor(_ context.Context) []providers.DoctorCheck {
	return []providers.DoctorCheck{{Provider: m.id, Name: "mock", Status: "ok", Message: "ok"}}
}

type mockTelemetry struct {
	sessions []FleetSession
	budget   MemoryBudget
}

func (m mockTelemetry) LocalSessions(_ context.Context) ([]FleetSession, MemoryBudget) {
	return m.sessions, m.budget
}
func (m mockTelemetry) HistoryAndForecast(_ context.Context, _ int) (any, any, error) {
	return []map[string]any{{"kind": "swap"}}, []map[string]any{{"email": "a@example.test"}}, nil
}

func startTestServer(t *testing.T, hc HCClient, agyProv *mockProvider, claudeProv *mockProvider) (*Server, DiscoveryInfo, context.CancelFunc) {
	t.Helper()
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".gemini", "agy-swap")
	reg := providers.NewRegistry(agyProv, claudeProv)
	srv, err := NewServer(ServerConfig{
		Host:           "127.0.0.1",
		Port:           0, // ephemeral loopback port
		Version:        "3.0.0-test",
		HomeDir:        home,
		ConfigDir:      cfgDir,
		PollInterval:   time.Hour,
		CoalesceWindow: 60 * time.Millisecond,
		Registry:       reg,
		HC:             hc,
		Telemetry:      mockTelemetry{budget: MemoryBudget{Supported: true, CompressorMB: 512, MaxCompressorMB: 3072}},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	info, err := srv.Start(ctx)
	if err != nil {
		cancel()
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
	})
	return srv, info, cancel
}

func TestLoopbackOnlyHostValidation(t *testing.T) {
	for _, bad := range []string{"0.0.0.0", "192.168.1.10", "example.com", "::"} {
		if _, err := ValidateLoopbackHost(bad); err == nil {
			t.Fatalf("expected non-loopback host %q to be rejected", bad)
		}
	}
	for _, good := range []string{"", "127.0.0.1", "::1", "localhost"} {
		if _, err := ValidateLoopbackHost(good); err != nil {
			t.Fatalf("expected loopback host %q to succeed, got %v", good, err)
		}
	}
}

func TestHTTPAuthOriginEndpointsAndCleanShutdown(t *testing.T) {
	hc := &mockHC{
		avail: true,
		terms: []HCTerminal{
			{Address: "t-1", PID: 42, CWD: "/tmp/repo", Labels: map[string]string{"agent.kind": "agy", "herdr.account": "a@example.test"}},
		},
	}
	hc.terms[0].Status.State = "working"

	agy := &mockProvider{
		id: "agy",
		snap: providers.ProviderSnapshot{
			ID: "agy", Name: "Antigravity", Available: true, ActiveAccount: "a@example.test", Health: providers.HealthReady,
			RemainingPct: providers.FloatPtr(60),
			Accounts:     []providers.AccountSnapshot{{Provider: "agy", ID: "a@example.test", Active: true, Eligible: true, RemainingPct: providers.FloatPtr(60)}},
		},
	}
	claude := &mockProvider{
		id: "claude",
		snap: providers.ProviderSnapshot{
			ID: "claude", Name: "Claude", Available: true, ActiveAccount: "c@example.test", Health: providers.HealthReady,
			RemainingPct: providers.FloatPtr(90), RecommendedID: "c@example.test",
			Accounts: []providers.AccountSnapshot{{Provider: "claude", ID: "c@example.test", Active: true, Eligible: true, RemainingPct: providers.FloatPtr(90)}},
		},
	}
	srv, info, cancel := startTestServer(t, hc, agy, claude)
	baseURL := fmt.Sprintf("http://%s:%d", info.Host, info.Port)

	// Verify discovery & 0600 token file exist.
	tokenBytes, err := os.ReadFile(info.TokenFile)
	if err != nil {
		t.Fatalf("read token file: %v", err)
	}
	tok := strings.TrimSpace(string(tokenBytes))
	if len(tok) != 64 || tok != srv.Token() {
		t.Fatalf("expected 64-hex boot token, got len=%d", len(tok))
	}

	// 1. GET /v1/health succeeds unauthenticated.
	resp, err := http.Get(baseURL + "/v1/health")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("health failed: status=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	// 2. GET /v1/snapshot rejects missing auth (401).
	resp, _ = http.Get(baseURL + "/v1/snapshot")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// 3. Rejects non-loopback Origin (403).
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/v1/snapshot", nil)
	req.Header.Set("X-Swap-Token", tok)
	req.Header.Set("Origin", "https://evil.example")
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback origin, got %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// 4. Accepts Authorization: Bearer and X-Swap-Token.
	for _, hdr := range [][2]string{{"Authorization", "Bearer " + tok}, {"X-Swap-Token", tok}} {
		req, _ = http.NewRequest(http.MethodGet, baseURL+"/v1/snapshot", nil)
		req.Header.Set(hdr[0], hdr[1])
		resp, err = http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("snapshot via %s failed: %v", hdr[0], err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if strings.Contains(string(body), tok) {
			t.Fatalf("snapshot response leaked boot token!")
		}
	}

	// 5. POST /v1/swap blocked by Active-Turn Guard (409) when pane is working, succeeds with force=true.
	doJSON := func(method, path string, payload any) (int, APIEnvelope) {
		raw, _ := json.Marshal(payload)
		r, _ := http.NewRequest(method, baseURL+path, bytes.NewReader(raw))
		r.Header.Set("X-Swap-Token", tok)
		r.Header.Set("Content-Type", "application/json")
		res, e := http.DefaultClient.Do(r)
		if e != nil {
			t.Fatalf("%s %s: %v", method, path, e)
		}
		defer func() { _ = res.Body.Close() }()
		var env APIEnvelope
		_ = json.NewDecoder(res.Body).Decode(&env)
		return res.StatusCode, env
	}

	code, env := doJSON(http.MethodPost, "/v1/swap", map[string]any{"provider": "agy", "account": "b@example.test"})
	if code != http.StatusConflict || !strings.Contains(env.Error, "actively working") {
		t.Fatalf("expected 409 active-turn guard, got %d %+v", code, env)
	}
	code, env = doJSON(http.MethodPost, "/v1/swap", map[string]any{"provider": "agy", "account": "b@example.test", "force": true})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("expected 200 forced swap, got %d %+v", code, env)
	}

	// 6. Circuit breaker blocks swap (409) until POST /v1/breaker/reset.
	srv.Governor().TripHost("TOS_VIOLATION test")
	code, _ = doJSON(http.MethodPost, "/v1/swap", map[string]any{"provider": "agy", "account": "b@example.test"})
	if code != http.StatusConflict {
		t.Fatalf("expected 409 when host breaker open, got %d", code)
	}
	code, env = doJSON(http.MethodPost, "/v1/breaker/reset", map[string]any{})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("breaker reset failed: %d %+v", code, env)
	}

	// 7. POST /v1/auto-swap stamps hc labels instantaneously.
	code, env = doJSON(http.MethodPost, "/v1/auto-swap", map[string]any{
		"terminal_id": "t-1", "enabled": true, "scope": "pane", "failover_chain": []string{"agy", "claude"},
	})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("auto-swap pane toggle failed: %d %+v", code, env)
	}
	if hc.terms[0].Labels["herdr.auto_swap"] != "on" || hc.terms[0].Labels["herdr.failover_chain"] != "agy,claude" {
		t.Fatalf("unexpected hc labels: %+v", hc.terms[0].Labels)
	}

	// 8. POST /v1/refresh rate-limits immediate duplicate requests (429).
	code, _ = doJSON(http.MethodPost, "/v1/refresh", map[string]any{"provider": "agy"})
	if code != http.StatusOK {
		t.Fatalf("first refresh failed: %d", code)
	}
	code, _ = doJSON(http.MethodPost, "/v1/refresh", map[string]any{"provider": "agy"})
	if code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on immediate repeat refresh, got %d", code)
	}

	// 9. GET /v1/history (returns both events & history aliases + forecast) & /v1/doctor.
	code, env = doJSON(http.MethodGet, "/v1/history", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("history failed: %d %+v", code, env)
	}
	if histData, ok := env.Data.(map[string]any); !ok || histData["events"] == nil || histData["history"] == nil || histData["forecast"] == nil {
		t.Fatalf("expected events, history, and forecast keys in /v1/history data, got %+v", env.Data)
	}
	code, env = doJSON(http.MethodGet, "/v1/doctor", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("doctor failed: %d %+v", code, env)
	}

	// 10. Clean shutdown removes swapd.json & swapd.token.
	cancel()
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer shutCancel()
	_ = srv.Shutdown(shutCtx)
	if _, err := os.Stat(info.TokenFile); !os.IsNotExist(err) {
		t.Fatalf("expected swapd.token removed on shutdown")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(info.TokenFile), "swapd.json")); !os.IsNotExist(err) {
		t.Fatalf("expected swapd.json removed on shutdown")
	}
}

func TestWebSocketAuthModesOriginRejectionAndCoalescing(t *testing.T) {
	agy := &mockProvider{id: "agy", snap: providers.ProviderSnapshot{ID: "agy", Available: true, Accounts: []providers.AccountSnapshot{}}}
	claude := &mockProvider{id: "claude", snap: providers.ProviderSnapshot{ID: "claude", Available: true, Accounts: []providers.AccountSnapshot{}}}
	srv, info, _ := startTestServer(t, &mockHC{}, agy, claude)
	wsURL := fmt.Sprintf("ws://%s:%d/v1/events", info.Host, info.Port)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Non-loopback Origin rejected with HTTP 403.
	_, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {"https://attacker.example"}, "X-Swap-Token": {srv.Token()}},
	})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin WS, got resp=%v err=%v", resp, err)
	}
	if resp.Body != nil {
		_ = resp.Body.Close()
	}

	// 2. X-Swap-Token header auth -> receives initial snapshot immediately.
	c1, c1Resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"X-Swap-Token": {srv.Token()}},
	})
	if c1Resp != nil && c1Resp.Body != nil {
		_ = c1Resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("header-auth WS dial failed: %v", err)
	}
	defer func() { _ = c1.Close(websocket.StatusNormalClosure, "") }()
	_, raw, err := c1.Read(ctx)
	if err != nil {
		t.Fatalf("read initial snapshot: %v", err)
	}
	var initEvt Event
	if json.Unmarshal(raw, &initEvt) != nil || initEvt.Type != "snapshot" {
		t.Fatalf("expected initial snapshot event, got %s", string(raw))
	}

	// 3. First-frame JSON auth (no header, matching QuickJS WebSocket constraints).
	c2, c2Resp, err := websocket.Dial(ctx, wsURL, nil)
	if c2Resp != nil && c2Resp.Body != nil {
		_ = c2Resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("first-frame WS dial failed: %v", err)
	}
	defer func() { _ = c2.Close(websocket.StatusNormalClosure, "") }()
	authFrame, _ := json.Marshal(map[string]string{"type": "auth", "token": srv.Token()})
	if err = c2.Write(ctx, websocket.MessageText, authFrame); err != nil {
		t.Fatalf("write auth frame: %v", err)
	}
	_, raw2, err := c2.Read(ctx)
	if err != nil {
		t.Fatalf("read after first-frame auth: %v", err)
	}
	if !strings.Contains(string(raw2), `"type":"snapshot"`) {
		t.Fatalf("expected snapshot after first-frame auth, got %s", string(raw2))
	}

	// 4. Bad first-frame token closes with PolicyViolation (1008).
	cBad, cBadResp, err := websocket.Dial(ctx, wsURL, nil)
	if cBadResp != nil && cBadResp.Body != nil {
		_ = cBadResp.Body.Close()
	}
	if err != nil {
		t.Fatalf("bad-auth dial: %v", err)
	}
	_ = cBad.Write(ctx, websocket.MessageText, []byte(`{"type":"auth","token":"wrong"}`))
	_, _, badErr := cBad.Read(ctx)
	if websocket.CloseStatus(badErr) != websocket.StatusPolicyViolation {
		t.Fatalf("expected StatusPolicyViolation (1008), got %v", badErr)
	}

	// 5. Burst coalescing: 20 rapid snapshot publishes collapse to <=2 frames (well under QuickJS limit 8).
	for i := 0; i < 20; i++ {
		srv.hub.Publish(Event{Type: "delta", Data: map[string]int{"i": i}})
	}
	readCtx, readCancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer readCancel()
	received := 0
	for {
		_, _, rErr := c1.Read(readCtx)
		if rErr != nil {
			break
		}
		received++
	}
	if received < 1 || received > 3 {
		t.Fatalf("expected coalesced burst of 1..3 frames, got %d", received)
	}
}

func TestRedactHandoffTextAndPlist(t *testing.T) {
	dirty := "email=alice@corp.test token=ya29.abcdef1234567890 refresh=1//abcdef1234567890 key=sk-ant-api03-1234567890abcdef123456 jwt=eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abc123def456"
	clean := RedactHandoffText(dirty)
	for _, leak := range []string{"alice@corp.test", "ya29.", "1//abcdef", "sk-ant-", "eyJhbGci"} {
		if strings.Contains(clean, leak) {
			t.Fatalf("RedactHandoffText failed to scrub %q: %s", leak, clean)
		}
	}
	plist := GenerateLaunchAgentPlist("/usr/local/bin/agy-swap", "/Users/tester", 37919)
	if !strings.Contains(plist, "com.aklkbqx.agy-swapd") || !strings.Contains(plist, "127.0.0.1") || !strings.Contains(plist, "37919") {
		t.Fatalf("unexpected plist XML:\n%s", plist)
	}
}

func TestSyncProviderBreakerClearsHostWhenHealthy(t *testing.T) {
	gov := NewGovernor(t.TempDir())
	gov.SyncProviderBreaker("agy", true, "suspended account detected")
	st := gov.State()
	if !st.HostOpen {
		t.Fatalf("expected HostOpen=true when suspended reason synced")
	}
	gov.SyncProviderBreaker("agy", false, "")
	st = gov.State()
	if st.HostOpen {
		t.Fatalf("expected HostOpen=false after SyncProviderBreaker(agy, false), got %+v", st)
	}
	if _, ok := st.ByProvider["agy"]; ok {
		t.Fatalf("expected agy removed from ByProvider")
	}
}

func TestHandleRefreshAndBreakerResetRejectInvalidJSONAndUnknownProvider(t *testing.T) {
	reg := providers.NewRegistry()
	srv, err := NewServer(ServerConfig{
		HomeDir:   t.TempDir(),
		ConfigDir: t.TempDir(),
		Registry:  reg,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	handler := srv.routes()

	// Unknown provider must return 404 without consuming AllowRefresh("_all") or similar.
	req := httptest.NewRequest(http.MethodPost, "/v1/refresh", strings.NewReader(`{"provider":"does-not-exist"}`))
	req.Header.Set("X-Swap-Token", srv.Token())
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST /v1/refresh unknown provider status = %d, want 404", rec.Code)
	}

	// Malformed JSON on /v1/refresh and /v1/breaker/reset must return 400.
	for _, path := range []string{"/v1/refresh", "/v1/breaker/reset"} {
		badReq := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{invalid`))
		badReq.Header.Set("X-Swap-Token", srv.Token())
		badRec := httptest.NewRecorder()
		handler.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("POST %s malformed JSON status = %d, want 400", path, badRec.Code)
		}
	}
}

func TestWSHubRejectsServeAfterClose(t *testing.T) {
	hub := NewWSHub("tok", 250*time.Millisecond)
	hub.Close()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.ServeWS(w, r, nil)
	}))
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"X-Swap-Token": []string{"tok"}, "Origin": []string{"http://127.0.0.1"}},
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err == nil {
		_, _, readErr := conn.Read(ctx)
		_ = conn.CloseNow()
		if readErr == nil {
			t.Fatalf("expected closed hub to close websocket connection")
		}
	}
	if hub.ClientCount() != 0 {
		t.Fatalf("expected 0 clients after Close, got %d", hub.ClientCount())
	}
}
