package demoserver

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDemoHealthMethodAndSecurityHeaders(t *testing.T) {
	srv := New(Config{
		Origin:   "https://agy-swap.aklkbqx.com",
		Binary:   "/bin/sh",
		TempRoot: t.TempDir(),
	})

	reqGet := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/demo/health", nil)
	recGet := httptest.NewRecorder()
	srv.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /demo/health = %d, want 200", recGet.Code)
	}
	if got := recGet.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}

	reqPost := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/demo/health", nil)
	recPost := httptest.NewRecorder()
	srv.ServeHTTP(recPost, reqPost)
	if recPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /demo/health = %d, want 405", recPost.Code)
	}
}

func TestDemoServerTrustedProxyAndHandshakeRateLimit(t *testing.T) {
	srv := New(Config{
		Origin:         "https://agy-swap.aklkbqx.com",
		Binary:         "/bin/sh",
		TempRoot:       t.TempDir(),
		MaxSessions:    20,
		MaxPerIP:       20,
		MaxConnsPerMin: 4,
	})

	// Untrusted peer cannot spoof client IP via X-Forwarded-For.
	untrustedReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/demo/ws", nil)
	untrustedReq.RemoteAddr = "203.0.113.5:54321"
	untrustedReq.Header.Set("X-Forwarded-For", "198.51.100.9")
	if got := clientIPWithTrusted(untrustedReq, srv.trustedProxies); got != "203.0.113.5" {
		t.Fatalf("untrusted XFF clientIP = %q, want 203.0.113.5", got)
	}

	// Trusted loopback/Docker proxy peer honors leftmost untrusted XFF hop.
	trustedReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/demo/ws", nil)
	trustedReq.RemoteAddr = "172.18.0.2:12345"
	trustedReq.Header.Set("X-Forwarded-For", "198.51.100.9, 172.18.0.2")
	if got := clientIPWithTrusted(trustedReq, srv.trustedProxies); got != "198.51.100.9" {
		t.Fatalf("trusted XFF clientIP = %q, want 198.51.100.9", got)
	}

	// Handshake attempts beyond MaxConnsPerMin return 429 before WebSocket accept.
	got429 := false
	for i := 0; i < 8; i++ {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/demo/ws", nil)
		r.RemoteAddr = "203.0.113.42:1000"
		r.Header.Set("Origin", "https://agy-swap.aklkbqx.com")
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Connection", "Upgrade")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code == http.StatusTooManyRequests {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatal("expected /demo/ws handshake rate limit to return 429")
	}
}
