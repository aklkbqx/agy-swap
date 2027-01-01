package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func authStatus(handler http.Handler, path string, headers map[string]string) int {
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w.Code
}

func TestValidTokenWorksDuringAuthCooldown(t *testing.T) {
	srv, info, _ := startTestServer(t, nil, &mockProvider{id: "antigravity"}, &mockProvider{id: "claude"})
	handler := srv.routes()
	trip := func() {
		t.Helper()
		for i := 0; i < defaultAuthMaxFails+5; i++ {
			authStatus(handler, "/v1/history", nil)
		}
		if got := authStatus(handler, "/v1/history", map[string]string{"X-Swap-Token": "wrong"}); got != http.StatusTooManyRequests {
			t.Fatalf("invalid token during cooldown = %d, want 429", got)
		}
	}

	trip()
	if got := authStatus(handler, "/v1/history", map[string]string{"X-Swap-Token": srv.Token()}); got != http.StatusOK {
		t.Fatalf("valid token during cooldown = %d, want 200", got)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := fmt.Sprintf("ws://%s:%d/v1/events", info.Host, info.Port)
	for name, header := range map[string]http.Header{
		"header token":      {"X-Swap-Token": {srv.Token()}},
		"first frame token": nil,
	} {
		trip()
		conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: header})
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if err != nil {
			t.Fatalf("%s: dial during cooldown: %v", name, err)
		}
		if header == nil {
			frame := fmt.Sprintf(`{"type":"auth","token":%q}`, srv.Token())
			if err := conn.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
				t.Fatalf("%s: write auth frame: %v", name, err)
			}
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatalf("%s: no snapshot during cooldown: %v", name, err)
		}
		_ = conn.CloseNow()
	}
}

func TestCrossSiteRequestsAreRejectedAndNotCounted(t *testing.T) {
	srv, _, _ := startTestServer(t, nil, &mockProvider{id: "antigravity"}, &mockProvider{id: "claude"})
	handler := srv.routes()
	for i := 0; i < defaultAuthMaxFails*2; i++ {
		for _, path := range []string{"/v1/health", "/v1/history", "/v1/events"} {
			if got := authStatus(handler, path, map[string]string{"Sec-Fetch-Site": "cross-site"}); got != http.StatusForbidden {
				t.Fatalf("cross-site %s = %d, want 403", path, got)
			}
		}
	}
	if got := authStatus(handler, "/v1/history", nil); got != http.StatusUnauthorized {
		t.Fatalf("cross-site requests used up the auth budget: got %d, want 401", got)
	}
	for _, site := range []string{"same-origin", "same-site", "none"} {
		if got := authStatus(handler, "/v1/history", map[string]string{"Sec-Fetch-Site": site, "X-Swap-Token": srv.Token()}); got != http.StatusOK {
			t.Fatalf("Sec-Fetch-Site %s = %d, want 200", site, got)
		}
	}
}

func TestWebSocketAcceptsAuthorizationBearerHeader(t *testing.T) {
	srv, info, _ := startTestServer(t, nil, &mockProvider{id: "antigravity"}, &mockProvider{id: "claude"})
	handler := srv.routes()
	trip := func() {
		t.Helper()
		for i := 0; i < defaultAuthMaxFails+5; i++ {
			authStatus(handler, "/v1/history", nil)
		}
	}
	trip()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := fmt.Sprintf("ws://%s:%d/v1/events", info.Host, info.Port)

	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + srv.Token()}},
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("valid Bearer WS dial during cooldown failed: %v", err)
	}
	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatalf("valid Bearer WS did not receive snapshot: %v", err)
	}
	_ = conn.CloseNow()

	// Valid Bearer auth resets the cooldown, so trip it again before verifying 429 on invalid Bearer.
	trip()
	badConn, badResp, badErr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer wrong-token"}},
	})
	if badConn != nil {
		_ = badConn.CloseNow()
	}
	if badResp != nil && badResp.Body != nil {
		_ = badResp.Body.Close()
	}
	if badErr == nil || badResp == nil || badResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("invalid Bearer WS during cooldown = (resp=%v, err=%v), want 429", badResp, badErr)
	}
}

func TestWebSocketFirstFrameHonorsCooldown(t *testing.T) {
	srv, info, _ := startTestServer(t, nil, &mockProvider{id: "antigravity"}, &mockProvider{id: "claude"})
	handler := srv.routes()
	for i := 0; i < defaultAuthMaxFails+5; i++ {
		authStatus(handler, "/v1/history", nil)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := fmt.Sprintf("ws://%s:%d/v1/events", info.Host, info.Port)
	conn, resp, err := websocket.Dial(ctx, wsURL, nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("first-frame dial failed: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"auth","token":"wrong"}`)); err != nil {
		t.Fatalf("write bad auth frame: %v", err)
	}
	_, _, readErr := conn.Read(ctx)
	if status := websocket.CloseStatus(readErr); status != websocket.StatusTryAgainLater {
		t.Fatalf("invalid first-frame during cooldown close status = %v (err=%v), want StatusTryAgainLater (%v)", status, readErr, websocket.StatusTryAgainLater)
	}
}

func TestWebSocketPendingAuthHoldCannotStarveValidClient(t *testing.T) {
	srv, info, _ := startTestServer(t, nil, &mockProvider{id: "antigravity"}, &mockProvider{id: "claude"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := fmt.Sprintf("ws://%s:%d/v1/events", info.Host, info.Port)

	var idle []*websocket.Conn
	defer func() {
		for _, c := range idle {
			_ = c.CloseNow()
		}
	}()
	for i := 0; i < maxWSPendingAuth; i++ {
		c, resp, err := websocket.Dial(ctx, wsURL, nil)
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if err != nil {
			t.Fatalf("idle conn %d dial failed: %v", i, err)
		}
		idle = append(idle, c)
	}
	var (
		valid *websocket.Conn
		resp  *http.Response
		err   error
	)
	deadline := time.Now().Add(2 * time.Second)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		valid, resp, err = websocket.Dial(ctx, wsURL, nil)
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if err == nil {
			break
		}
		if resp == nil || resp.StatusCode != http.StatusServiceUnavailable || !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("context ended waiting for pending auth eviction: %v", ctx.Err())
		case <-ticker.C:
		}
	}
	if err != nil {
		t.Fatalf("valid client starved by idle pending auth connections: %v", err)
	}
	defer func() { _ = valid.CloseNow() }()
	frame := fmt.Sprintf(`{"type":"auth","token":%q}`, srv.Token())
	if err := valid.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
		t.Fatalf("write valid auth frame: %v", err)
	}
	if _, _, err := valid.Read(ctx); err != nil {
		t.Fatalf("valid client did not receive snapshot: %v", err)
	}
}
