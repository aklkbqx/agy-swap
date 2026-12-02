package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func setupFakeLocalHub(t *testing.T, handler http.HandlerFunc) (home string, server *httptest.Server) {
	t.Helper()
	t.Cleanup(func() {
		if localHubTransport != nil {
			localHubTransport.CloseIdleConnections()
		}
	})
	server = httptest.NewServer(handler)
	t.Cleanup(server.Close)

	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}

	home = t.TempDir()
	daemonDir := filepath.Join(home, ".gemini", "antigravity", "daemon")
	if mkErr := os.MkdirAll(daemonDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	raw, err := json.Marshal(map[string]any{
		"pid":       os.Getpid(),
		"httpPort":  port,
		"csrfToken": "hub-csrf-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(daemonDir, fmt.Sprintf("hub_%d.json", os.Getpid())), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return home, server
}

func TestFetchLocalHubQuotaForActiveSkipsNonActiveWithoutRPC(t *testing.T) {
	var totalCalls atomic.Int32
	home, _ := setupFakeLocalHub(t, func(w http.ResponseWriter, r *http.Request) {
		totalCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/exa.language_server_pb.LanguageServerService/GetAuthStatus":
			fmt.Fprint(w, `{"email":"active@example.invalid","tier":{"id":"g1-pro-tier","name":"Google AI Pro"}}`)
		case "/exa.language_server_pb.LanguageServerService/RetrieveUserQuotaSummary":
			fmt.Fprint(w, `{"groups":[{"buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.8,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	// 1. Non-active account must return (nil, false) in O(1) with ZERO RPCs.
	snap, ok := fetchLocalHubQuotaForActive(context.Background(), home, "backup@example.invalid", "active@example.invalid")
	if ok || snap != nil {
		t.Fatalf("expected non-active email to be gated out, got ok=%v snap=%v", ok, snap)
	}
	if calls := totalCalls.Load(); calls != 0 {
		t.Fatalf("expected 0 hub RPCs for non-active email, got %d", calls)
	}

	// 2. Active account (case/whitespace insensitive) hits the local hub and returns snapshot.
	snap, ok = fetchLocalHubQuotaForActive(context.Background(), home, " ACTIVE@Example.INVALID ", "active@example.invalid")
	if !ok || snap == nil {
		t.Fatal("expected active email to succeed via local hub")
	}
	if calls := totalCalls.Load(); calls != 2 {
		t.Fatalf("expected 2 hub RPCs (GetAuthStatus + RetrieveUserQuotaSummary), got %d", calls)
	}

	// 3. Empty activeEmail MUST NOT scan local hubs per account (0 RPCs).
	snap, ok = fetchLocalHubQuotaForActive(context.Background(), home, "active@example.invalid", "")
	if ok || snap != nil {
		t.Fatalf("expected empty activeEmail to be gated out, got ok=%v snap=%v", ok, snap)
	}
	if calls := totalCalls.Load(); calls != 2 {
		t.Fatalf("expected 0 extra hub RPCs when activeEmail is empty, total=%d want 2", calls)
	}
	// Direct fetchLocalHubQuota still works when callers explicitly invoke it.
	snap, ok = fetchLocalHubQuota(context.Background(), home, "active@example.invalid")
	if !ok || snap == nil {
		t.Fatal("expected direct fetchLocalHubQuota to succeed")
	}
	if calls := totalCalls.Load(); calls != 4 {
		t.Fatalf("expected 4 total hub RPCs after direct fetchLocalHubQuota call, got %d", calls)
	}
}

func TestCallLocalHubRPCReusesKeepAliveConnection(t *testing.T) {
	if localHubTransport == nil {
		t.Fatal("expected package-level localHubTransport")
	}
	if localHubTransport.DisableKeepAlives {
		t.Fatal("expected localHubTransport.DisableKeepAlives == false")
	}
	if localHubTransport.MaxIdleConnsPerHost <= 0 || localHubTransport.IdleConnTimeout != 30*time.Second {
		t.Fatalf("unexpected localHubTransport settings: MaxIdleConns=%d MaxIdleConnsPerHost=%d IdleConnTimeout=%v",
			localHubTransport.MaxIdleConns, localHubTransport.MaxIdleConnsPerHost, localHubTransport.IdleConnTimeout)
	}

	var mu sync.Mutex
	var remoteAddrs []string
	var failOnce atomic.Bool
	home, _ := setupFakeLocalHub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		remoteAddrs = append(remoteAddrs, r.RemoteAddr)
		mu.Unlock()
		if r.URL.Path == "/exa.language_server_pb.LanguageServerService/TransientFail" && failOnce.CompareAndSwap(false, true) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"temporary"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/exa.language_server_pb.LanguageServerService/GetAuthStatus":
			fmt.Fprint(w, `{"email":"active@example.invalid","tier":{"id":"g1-pro-tier","name":"Google AI Pro"}}`)
		case "/exa.language_server_pb.LanguageServerService/RetrieveUserQuotaSummary":
			fmt.Fprint(w, `{"groups":[{"buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.72,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	// Two consecutive fetchLocalHubQuotaForActive calls (4 RPCs) plus one error RPC
	// should all reuse the same loopback keep-alive TCP socket.
	if _, ok := fetchLocalHubQuotaForActive(context.Background(), home, "active@example.invalid", "active@example.invalid"); !ok {
		t.Fatal("first fetchLocalHubQuotaForActive failed")
	}
	hubs := discoverRunningIDEHubs(home)
	if len(hubs) != 1 {
		t.Fatalf("expected 1 hub, got %d", len(hubs))
	}
	if _, err := callLocalHubRPC(context.Background(), hubs[0], "TransientFail"); err == nil {
		t.Fatal("expected TransientFail RPC to return error")
	}
	if _, ok := fetchLocalHubQuotaForActive(context.Background(), home, "active@example.invalid", "active@example.invalid"); !ok {
		t.Fatal("second fetchLocalHubQuotaForActive failed")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(remoteAddrs) != 5 {
		t.Fatalf("expected 5 RPCs, got %d (%v)", len(remoteAddrs), remoteAddrs)
	}
	for i := 1; i < len(remoteAddrs); i++ {
		if remoteAddrs[i] != remoteAddrs[0] {
			t.Fatalf("expected keep-alive socket reuse across local hub RPCs, got remoteAddrs=%v", remoteAddrs)
		}
	}
}
