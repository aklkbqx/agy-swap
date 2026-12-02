package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newTLSHTTPServiceForServer(srv *httptest.Server) *HTTPService {
	svc := NewHTTPService(io.Discard)
	baseTr := srv.Client().Transport.(*http.Transport).Clone()
	svc.client = &http.Client{Transport: baseTr}
	return svc
}

func TestWithIsolatedAccountForCrossAccountIsolationAndReuse(t *testing.T) {
	var mu sync.Mutex
	addrsByAcct := map[string][]string{}
	resumedByAcct := map[string][]bool{}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		acct := r.Header.Get("X-Account")
		mu.Lock()
		addrsByAcct[acct] = append(addrsByAcct[acct], r.RemoteAddr)
		if r.TLS != nil {
			resumedByAcct[acct] = append(resumedByAcct[acct], r.TLS.DidResume)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	// Pin TLS 1.2 so session resumption is deterministic without relying on
	// asynchronous TLS 1.3 post-handshake NewSessionTicket timing.
	srv.TLS = &tls.Config{
		MinVersion: tls.VersionTLS12,
		MaxVersion: tls.VersionTLS12,
	}
	srv.StartTLS()
	defer srv.Close()

	svc := newTLSHTTPServiceForServer(srv)
	defer svc.CloseIdleConnections()

	ctxA1, closeA1 := svc.withIsolatedAccountFor(context.Background(), "Alpha@Example.COM")
	ctxA2, closeA2 := svc.withIsolatedAccountFor(context.Background(), " alpha@example.com ")
	ctxB, closeB := svc.withIsolatedAccountFor(context.Background(), "beta@example.com")

	isoA1 := svc.activeAccountTransportFor(&http.Request{})
	if isoA1 != nil {
		t.Fatal("expected nil isolated transport for plain request")
	}
	reqProbeA1, _ := http.NewRequestWithContext(ctxA1, http.MethodGet, srv.URL, nil)
	reqProbeA2, _ := http.NewRequestWithContext(ctxA2, http.MethodGet, srv.URL, nil)
	reqProbeB, _ := http.NewRequestWithContext(ctxB, http.MethodGet, srv.URL, nil)

	isoA1 = svc.activeAccountTransportFor(reqProbeA1)
	isoA2 := svc.activeAccountTransportFor(reqProbeA2)
	isoB := svc.activeAccountTransportFor(reqProbeB)

	if isoA1 == nil || isoA2 == nil || isoB == nil {
		t.Fatalf("expected non-nil pooled account transports: A1=%v A2=%v B=%v", isoA1, isoA2, isoB)
	}
	if isoA1 != isoA2 {
		t.Fatal("expected same normalized email to reuse the same pooled accountTransport")
	}
	if isoA1 == isoB {
		t.Fatal("expected distinct emails to have distinct accountTransport instances")
	}
	if isoA1.client == isoB.client || isoA1.client.Transport == isoB.client.Transport {
		t.Fatal("Account A and Account B must NEVER share an http.Client or http.Transport")
	}
	if isoA1.dohClient == nil || isoB.dohClient == nil {
		t.Fatal("expected each accountTransport to have a private dohClient")
	}
	if isoA1.dohClient == isoB.dohClient || isoA1.dohClient == svc.dohClient || isoB.dohClient == svc.dohClient {
		t.Fatal("Account A, Account B, and shared HTTPService must NEVER share a dohClient")
	}
	if isoA1.dohClient.Transport == isoB.dohClient.Transport || isoA1.dohClient.Transport == svc.dohClient.Transport {
		t.Fatal("Account A, Account B, and shared HTTPService must NEVER share a DoH transport")
	}

	trA := isoA1.client.Transport.(*http.Transport)
	trB := isoB.client.Transport.(*http.Transport)
	if !trA.ForceAttemptHTTP2 || trA.MaxIdleConns != 4 || trA.MaxIdleConnsPerHost != 2 || trA.IdleConnTimeout != 90*time.Second {
		t.Fatalf("unexpected transport tuning on pooled transport: H2=%v maxIdle=%d maxIdlePerHost=%d idleTimeout=%v",
			trA.ForceAttemptHTTP2, trA.MaxIdleConns, trA.MaxIdleConnsPerHost, trA.IdleConnTimeout)
	}
	if trA.TLSClientConfig == nil || trA.TLSClientConfig.ClientSessionCache == nil {
		t.Fatal("expected pooled account transport to have a private TLS ClientSessionCache")
	}
	if trB.TLSClientConfig == nil || trB.TLSClientConfig.ClientSessionCache == nil {
		t.Fatal("expected Account B pooled transport to have a private TLS ClientSessionCache")
	}
	if trA.TLSClientConfig.ClientSessionCache == trB.TLSClientConfig.ClientSessionCache {
		t.Fatal("Account A and Account B must NEVER share a TLS ClientSessionCache")
	}

	doReq := func(ctx context.Context, acct string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Account", acct)
		resp, err := svc.do(req)
		if err != nil {
			t.Fatalf("request for %s failed: %v", acct, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	// Same account across two calls (even after closeA1 no-op) reuses its socket.
	doReq(ctxA1, "A")
	closeA1()
	doReq(ctxA2, "A")
	closeA2()

	// Account B gets its own socket and fresh TLS handshake (never resumed from A).
	doReq(ctxB, "B")
	closeB()

	// Close idle TCP sockets so next Account A request must re-dial and resume its own TLS session.
	svc.CloseIdleAccountTransports()
	ctxA3, closeA3 := svc.withIsolatedAccountFor(context.Background(), "alpha@example.com")
	doReq(ctxA3, "A")
	closeA3()

	mu.Lock()
	defer mu.Unlock()
	if len(addrsByAcct["A"]) != 3 {
		t.Fatalf("expected 3 requests for A, got %v", addrsByAcct["A"])
	}
	if addrsByAcct["A"][0] != addrsByAcct["A"][1] {
		t.Fatalf("expected Account A to reuse pooled socket across calls: %v", addrsByAcct["A"])
	}
	if addrsByAcct["A"][2] == addrsByAcct["A"][0] {
		t.Fatalf("expected CloseIdleAccountTransports to close Account A idle socket before 3rd call: %v", addrsByAcct["A"])
	}
	if len(resumedByAcct["A"]) != 3 || !resumedByAcct["A"][2] {
		t.Fatalf("expected Account A to resume its private TLS session after idle close, got resumed=%v", resumedByAcct["A"])
	}
	if len(addrsByAcct["B"]) != 1 || addrsByAcct["B"][0] == addrsByAcct["A"][0] {
		t.Fatalf("expected Account B to use disjoint socket from A: A=%v B=%v", addrsByAcct["A"], addrsByAcct["B"])
	}
	if len(resumedByAcct["B"]) != 1 || resumedByAcct["B"][0] {
		t.Fatalf("expected Account B NOT to resume Account A TLS session, got resumed=%v", resumedByAcct["B"])
	}
}

func TestWithIsolatedAccountForEmptyEmailFallsBackToEphemeral(t *testing.T) {
	var mu sync.Mutex
	var addrs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		addrs = append(addrs, r.RemoteAddr)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := NewHTTPService(io.Discard)
	ctx1, close1 := svc.withIsolatedAccountFor(context.Background(), "   ")
	req1, _ := http.NewRequestWithContext(ctx1, http.MethodGet, srv.URL, nil)
	iso1 := svc.activeAccountTransportFor(req1)
	if iso1 == nil {
		t.Fatal("expected ephemeral accountTransport for empty email")
	}
	tr1 := iso1.client.Transport.(*http.Transport)
	if tr1.TLSClientConfig == nil || tr1.TLSClientConfig.ClientSessionCache != nil {
		t.Fatal("expected ephemeral fallback to keep TLS ClientSessionCache disabled (nil)")
	}
	resp1, err := svc.do(req1)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp1.Body)
	_ = resp1.Body.Close()
	close1()

	ctx2, close2 := svc.withIsolatedAccountFor(context.Background(), "")
	req2, _ := http.NewRequestWithContext(ctx2, http.MethodGet, srv.URL, nil)
	iso2 := svc.activeAccountTransportFor(req2)
	if iso2 == iso1 {
		t.Fatal("expected empty email fallback to create fresh ephemeral transport per call")
	}
	resp2, err := svc.do(req2)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp2.Body)
	_ = resp2.Body.Close()
	close2()

	if len(svc.accountPool.entries) != 0 {
		t.Fatalf("expected empty email calls not to pollute accountPool, got %d entries", len(svc.accountPool.entries))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(addrs) != 2 || addrs[0] == addrs[1] {
		t.Fatalf("expected separate ephemeral calls to use distinct sockets, got %v", addrs)
	}
}

func TestWithIsolatedAccountForUsesPrivateDoHAndInsecureClients(t *testing.T) {
	var errBuf bytes.Buffer
	svc := NewHTTPService(&errBuf)
	var sharedDoHCalls, sharedInsecureCalls, acctDoHCalls, acctInsecureCalls atomic.Int32

	svc.dohClient = &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			sharedDoHCalls.Add(1)
			return nil, errors.New("shared dohClient must not be used for isolated account")
		}),
	}
	svc.insecure = &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			sharedInsecureCalls.Add(1)
			return nil, errors.New("shared insecure client must not be used for isolated account")
		}),
	}

	ctxA, closeA := svc.withIsolatedAccountFor(context.Background(), "alpha@example.com")
	defer closeA()
	probeReq, _ := http.NewRequestWithContext(ctxA, http.MethodGet, "https://cloudcode-pa.googleapis.com/v1internal:test", nil)
	isoA := svc.activeAccountTransportFor(probeReq)
	if isoA == nil {
		t.Fatal("expected isolated accountTransport")
	}

	// Verify DoH fallback uses isoA.dohClient, NEVER svc.dohClient.
	tlsErr := &url.Error{
		Op:  "Get",
		URL: "https://cloudcode-pa.googleapis.com/v1internal:test",
		Err: errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority"),
	}
	isoA.client = &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return nil, tlsErr
		}),
	}
	isoA.dohClient = &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			acctDoHCalls.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
				Header:     make(http.Header),
			}, nil
		}),
	}

	resp, err := svc.do(probeReq)
	if err != nil {
		t.Fatalf("expected private DoH client to recover, got err=%v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	if acctDoHCalls.Load() != 1 {
		t.Fatalf("expected 1 private DoH call, got %d", acctDoHCalls.Load())
	}
	if sharedDoHCalls.Load() != 0 {
		t.Fatalf("shared h.dohClient was called %d times for isolated account!", sharedDoHCalls.Load())
	}

	// Verify allowInsecureTLS fallback uses isoA's private insecure client, NEVER svc.insecure.
	t.Setenv("AGY_SWAP_INSECURE_TLS", "1")
	isoA.dohClient = &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return nil, errors.New("doh failed")
		}),
	}
	// Check lazy creation of private insecure client on a real accountTransport first.
	ctxB, closeB := svc.withIsolatedAccountFor(context.Background(), "beta@example.com")
	defer closeB()
	probeB, _ := http.NewRequestWithContext(ctxB, http.MethodGet, "https://cloudcode-pa.googleapis.com/v1internal:test", nil)
	isoB := svc.activeAccountTransportFor(probeB)
	insecB := isoB.insecureClient()
	if insecB == nil || insecB == svc.insecure {
		t.Fatal("expected beta accountTransport to lazily build its own private insecure client")
	}
	insecTrB := insecB.Transport.(*http.Transport)
	if insecTrB.TLSClientConfig == nil || !insecTrB.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("expected private insecure transport to enable InsecureSkipVerify")
	}

	// Now verify h.do routes isolated insecure retry to isoA.insecure, not svc.insecure.
	isoA.insecure = &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			acctInsecureCalls.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"insecure":true}`)),
				Header:     make(http.Header),
			}, nil
		}),
	}
	req2, _ := http.NewRequestWithContext(ctxA, http.MethodGet, "https://cloudcode-pa.googleapis.com/v1internal:test", nil)
	resp2, err := svc.do(req2)
	if err != nil {
		t.Fatalf("expected private insecure client to recover, got err=%v", err)
	}
	_, _ = io.Copy(io.Discard, resp2.Body)
	_ = resp2.Body.Close()

	if acctInsecureCalls.Load() != 1 {
		t.Fatalf("expected 1 private insecure call, got %d", acctInsecureCalls.Load())
	}
	if sharedInsecureCalls.Load() != 0 {
		t.Fatalf("shared h.insecure was called %d times for isolated account!", sharedInsecureCalls.Load())
	}
}

func TestAccountTransportPoolLRUEvictionClosesEvictedIdleConns(t *testing.T) {
	closedCh := make(chan string, 32)
	var mu sync.Mutex
	addrByAcct := map[string]string{}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		addrByAcct[r.Header.Get("X-Account")] = r.RemoteAddr
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	srv.Config.ConnState = func(c net.Conn, state http.ConnState) {
		if state == http.StateClosed && c != nil && c.RemoteAddr() != nil {
			closedCh <- c.RemoteAddr().String()
		}
	}
	srv.Start()
	defer srv.Close()

	now := time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC)
	svc := NewHTTPService(io.Discard)
	svc.accountPool.maxEntries = 3
	svc.accountPool.now = func() time.Time { return now }
	defer svc.CloseIdleConnections()

	hit := func(email string) {
		t.Helper()
		ctx, closeISO := svc.withIsolatedAccountFor(context.Background(), email)
		defer closeISO()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Account", email)
		resp, err := svc.do(req)
		if err != nil {
			t.Fatalf("request for %s failed: %v", email, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	// Warm 3 distinct accounts (cap = 3).
	hit("a@example.com")
	now = now.Add(time.Second)
	hit("b@example.com")
	now = now.Add(time.Second)
	hit("c@example.com")

	// Touch A again so B becomes the least-recently-used entry.
	now = now.Add(time.Second)
	hit("a@example.com")

	mu.Lock()
	addrA1 := addrByAcct["a@example.com"]
	addrB := addrByAcct["b@example.com"]
	mu.Unlock()

	// Adding D exceeds cap=3 and must evict B and close B's idle connection.
	now = now.Add(time.Second)
	hit("d@example.com")

	svc.accountPool.mu.Lock()
	poolLen := len(svc.accountPool.entries)
	_, hasA := svc.accountPool.entries["a@example.com"]
	_, hasB := svc.accountPool.entries["b@example.com"]
	_, hasC := svc.accountPool.entries["c@example.com"]
	_, hasD := svc.accountPool.entries["d@example.com"]
	svc.accountPool.mu.Unlock()

	if poolLen != 3 || !hasA || hasB || !hasC || !hasD {
		t.Fatalf("unexpected LRU pool state after evicting B: len=%d A=%v B=%v C=%v D=%v", poolLen, hasA, hasB, hasC, hasD)
	}

	// Confirm B's idle TCP connection was closed upon eviction.
	deadline := time.After(2 * time.Second)
	closedB := false
	for !closedB {
		select {
		case addr := <-closedCh:
			if addr == addrB {
				closedB = true
			}
		case <-deadline:
			t.Fatalf("expected evicted Account B idle socket %s to be closed", addrB)
		}
	}

	// Confirm A's warm socket remained intact and reusable.
	now = now.Add(time.Second)
	hit("a@example.com")
	mu.Lock()
	addrA2 := addrByAcct["a@example.com"]
	mu.Unlock()
	if addrA2 != addrA1 {
		t.Fatalf("expected non-evicted Account A to keep its warm socket: before=%s after=%s", addrA1, addrA2)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		header string
		want   time.Duration
	}{
		{name: "empty", header: "", want: 0},
		{name: "whitespace", header: "   ", want: 0},
		{name: "zero seconds", header: "0", want: 0},
		{name: "negative seconds", header: "-15", want: 0},
		{name: "delta seconds", header: "120", want: 120 * time.Second},
		{name: "delta seconds trimmed", header: "  45  ", want: 45 * time.Second},
		{name: "exact cap", header: "1800", want: 30 * time.Minute},
		{name: "above cap clamped", header: "7200", want: 30 * time.Minute},
		{name: "int64 overflow clamped", header: "99999999999999999999999999999", want: 30 * time.Minute},
		{name: "negative overflow ignored", header: "-99999999999999999999999999999", want: 0},
		{name: "http-date RFC1123", header: now.Add(95 * time.Second).Format(http.TimeFormat), want: 95 * time.Second},
		{name: "http-date RFC850", header: now.Add(2 * time.Minute).Format(time.RFC850), want: 2 * time.Minute},
		{name: "http-date ANSIC", header: now.Add(3 * time.Minute).Format(time.ANSIC), want: 3 * time.Minute},
		{name: "http-date above cap clamped", header: now.Add(2 * time.Hour).Format(http.TimeFormat), want: 30 * time.Minute},
		{name: "http-date in past", header: now.Add(-30 * time.Second).Format(http.TimeFormat), want: 0},
		{name: "http-date equal to now", header: now.Format(http.TimeFormat), want: 0},
		{name: "float invalid", header: "12.5", want: 0},
		{name: "garbage invalid", header: "not-a-valid-retry-after", want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseRetryAfter(tc.header, now); got != tc.want {
				t.Fatalf("parseRetryAfter(%q) = %v, want %v", tc.header, got, tc.want)
			}
		})
	}
}

func TestRetryAfterPropagatedThroughJSONCloudAndOAuthErrors(t *testing.T) {
	serverDate := time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", serverDate.Format(http.TimeFormat))
		switch r.URL.Path {
		case "/v1internal:retrieveUserQuotaSummary":
			w.Header().Set("Retry-After", serverDate.Add(2*time.Minute).Format(http.TimeFormat))
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
		case "/v1internal/operations/op-123":
			w.Header().Set("Retry-After", "90")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"try later"}}`))
		case "/oauth/token":
			w.Header().Set("Retry-After", "75")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate_limit_exceeded"}`))
		case "/no-retry-after":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"no header"}`))
		default:
			w.Header().Set("Retry-After", "45")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"direct"}`))
		}
	}))
	defer srv.Close()

	svc := NewHTTPService(io.Discard)
	svc.cloudAPI = srv.URL + "/v1internal:"
	svc.oauthURL = srv.URL + "/oauth/token"

	// 1. jsonRequest populates httpStatusError.RetryAfter.
	_, status, err := svc.jsonRequest(context.Background(), http.MethodGet, srv.URL+"/direct", nil, nil, 5*time.Second, 64*1024)
	if status != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d (err=%v)", status, err)
	}
	var statusErr *httpStatusError
	if !errors.As(err, &statusErr) || statusErr.RetryAfter != 45*time.Second {
		t.Fatalf("expected httpStatusError with RetryAfter=45s, got %#v", statusErr)
	}
	if d, ok := retryAfterDuration(err); !ok || d != 45*time.Second {
		t.Fatalf("retryAfterDuration = (%v, %v), want (45s, true)", d, ok)
	}

	// 2. cloudPostFor forwards HTTP-date Retry-After onto cloudError.
	_, err = svc.cloudPostFor(context.Background(), "tok", "", "retrieveUserQuotaSummary", map[string]any{"project": "p"})
	var cloudErr *cloudError
	if !errors.As(err, &cloudErr) || cloudErr.Status != http.StatusTooManyRequests || cloudErr.RetryAfter != 2*time.Minute {
		t.Fatalf("expected cloudError with RetryAfter=2m, got %#v (err=%v)", cloudErr, err)
	}
	if d, ok := retryAfterDuration(err); !ok || d != 2*time.Minute {
		t.Fatalf("retryAfterDuration(cloudPostFor) = (%v, %v), want (2m, true)", d, ok)
	}

	// 3. cloudGetFor forwards delta-seconds Retry-After onto cloudError.
	_, err = svc.cloudGetFor(context.Background(), "tok", "", "operations/op-123")
	cloudErr = nil
	if !errors.As(err, &cloudErr) || cloudErr.Status != http.StatusServiceUnavailable || cloudErr.RetryAfter != 90*time.Second {
		t.Fatalf("expected cloudError(getOperation) with RetryAfter=90s, got %#v (err=%v)", cloudErr, err)
	}
	if d, ok := retryAfterDuration(err); !ok || d != 90*time.Second {
		t.Fatalf("retryAfterDuration(cloudGetFor) = (%v, %v), want (90s, true)", d, ok)
	}

	// 4. accessTokenData wraps httpStatusError with RetryAfter.
	tokenPayload, _ := json.Marshal(map[string]any{
		"token": map[string]any{
			"refresh_token": "r-123",
		},
	})
	encodedToken := "go-keyring-base64:" + base64.StdEncoding.EncodeToString(tokenPayload)
	_, _, err = svc.accessTokenData(context.Background(), encodedToken)
	if d, ok := retryAfterDuration(err); !ok || d != 75*time.Second {
		t.Fatalf("retryAfterDuration(accessTokenData) = (%v, %v), want (75s, true)", d, ok)
	}

	// 5. Missing Retry-After returns (0, false).
	_, _, err = svc.jsonRequest(context.Background(), http.MethodGet, srv.URL+"/no-retry-after", nil, nil, 5*time.Second, 64*1024)
	if d, ok := retryAfterDuration(err); ok || d != 0 {
		t.Fatalf("expected (0, false) when Retry-After absent, got (%v, %v)", d, ok)
	}
	if d, ok := retryAfterDuration(nil); ok || d != 0 {
		t.Fatalf("expected (0, false) for nil err, got (%v, %v)", d, ok)
	}
}

func TestAccountTransportPoolConcurrentSafety(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	svc := NewHTTPService(io.Discard)
	svc.accountPool.maxEntries = 4
	defer svc.CloseIdleConnections()

	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	for i := range 12 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			email := fmt.Sprintf("user-%d@example.com", id%8)
			for range 5 {
				ctx, closeISO := svc.withIsolatedAccountFor(context.Background(), email)
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
				if err != nil {
					errCh <- err
					closeISO()
					return
				}
				resp, err := svc.do(req)
				if err != nil {
					errCh <- err
					closeISO()
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				closeISO()
				if id%3 == 0 {
					svc.CloseIdleAccountTransports()
				}
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent pooled request failed: %v", err)
	}
	svc.accountPool.mu.Lock()
	n := len(svc.accountPool.entries)
	svc.accountPool.mu.Unlock()
	if n > 4 {
		t.Fatalf("expected pool size <= 4, got %d", n)
	}
}
