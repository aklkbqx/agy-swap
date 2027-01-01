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
