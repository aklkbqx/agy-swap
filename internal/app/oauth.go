package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type HTTPService struct {
	client      *http.Client
	dohClient   *http.Client
	insecure    *http.Client
	accountPool accountTransportPool
	errOut      io.Writer
	warnOnce    sync.Once
	oauthURL    string
	cloudAPI    string
	aicodeAPI   string
	userInfoURL string
	// skew is Google's clock minus this machine's, in nanoseconds, from the
	// Date header of the last reply.
	skew atomic.Int64
}

// clockSkewFloor is the smallest gap between clocks worth correcting: the
// Date header has whole seconds and a reply takes time to arrive.
const clockSkewFloor = 5 * time.Second

// clockSkew is how far Google's clock is ahead of this machine's, or zero
// when the two agree within clockSkewFloor.
func (h *HTTPService) clockSkew() time.Duration {
	skew := time.Duration(h.skew.Load())
	if skew > -clockSkewFloor && skew < clockSkewFloor {
		return 0
	}
	return skew
}

// clockSkewLimit is the largest gap accepted from a Date header. A bigger one
// is more likely a broken header than a real clock difference.
const clockSkewLimit = 24 * time.Hour

// expirySkewLimit caps how much earlier than its saved expiry a token is
// refreshed. Expiry times are written with this machine's clock, so applying a
// large skew in full would make a token that was just issued look expired.
const expirySkewLimit = 15 * time.Minute

// expirySkew is the part of clockSkew that counts against a saved expiry.
func (h *HTTPService) expirySkew() time.Duration {
	return min(max(h.clockSkew(), 0), expirySkewLimit)
}

func NewHTTPService(errOut io.Writer) *HTTPService {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 32
	transport.MaxIdleConnsPerHost = 16
	transport.IdleConnTimeout = 90 * time.Second
	if rootCAs := loadCustomRootCAs(); rootCAs != nil {
		transport.TLSClientConfig = &tls.Config{
			RootCAs:    rootCAs,
			MinVersion: tls.VersionTLS12,
		}
	}
	dohTransport := newDoHBackedTransport(transport)
	insecureTransport := transport.Clone()
	insecureTransport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // explicit user opt-in only
	return &HTTPService{
		client:      &http.Client{Transport: transport, CheckRedirect: enforceHTTPSReleaseRedirects},
		dohClient:   &http.Client{Transport: dohTransport, CheckRedirect: enforceHTTPSReleaseRedirects},
		insecure:    &http.Client{Transport: insecureTransport, CheckRedirect: enforceHTTPSReleaseRedirects},
		accountPool: accountTransportPool{maxEntries: defaultAccountTransportPoolCap},
		errOut:      errOut,
		oauthURL:    oauthTokenURL,
		cloudAPI:    cloudCodeAPI,
		aicodeAPI:   aicodeAPI,
		userInfoURL: "https://www.googleapis.com/oauth2/v1/userinfo",
	}
}

func loadCustomRootCAs() *x509.CertPool {
	caPath := strings.TrimSpace(os.Getenv("AGY_SWAP_CA_BUNDLE"))
	if caPath == "" {
		caPath = strings.TrimSpace(os.Getenv("CURL_CA_BUNDLE"))
	}
	if caPath == "" {
		return nil
	}
	pemBytes, err := os.ReadFile(caPath)
	if err != nil || len(pemBytes) == 0 {
		return nil
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil
	}
	return pool
}

func allowInsecureTLS() bool {
	value := os.Getenv("AGY_SWAP_INSECURE_TLS")
	if value == "" {
		value = os.Getenv("AGY_SWAP_ALLOW_INSECURE_SSL")
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func cloneRequestForRetry(request *http.Request) (*http.Request, error) {
	clone := request.Clone(request.Context())
	if request.GetBody != nil {
		body, bodyErr := request.GetBody()
		if bodyErr != nil {
			return nil, bodyErr
		}
		clone.Body = body
	}
	return clone, nil
}

// withIsolatedAccount binds an ephemeral HTTP client with TLS session
// resumption disabled to ctx so separate Google accounts never share a
// TCP socket, TLS session ticket, or HTTP/2 connection, while requests within
// the same account can still reuse their own socket.
func (h *HTTPService) withIsolatedAccount(ctx context.Context) (context.Context, func()) {
	if h == nil || h.client == nil {
		return ctx, func() {}
	}
	base, ok := h.client.Transport.(*http.Transport)
	if !ok || base == nil {
		return ctx, func() {}
	}
	entry := newAccountTransport(base, h.client.Timeout, false)
	return context.WithValue(ctx, isolatedAccountTransportKey{}, entry), entry.closeIdle
}

func disallowHTTPRedirects(_ *http.Request, _ []*http.Request) error {
	return http.ErrUseLastResponse
}

func isLoopbackRedirectHost(host string) bool {
	h := strings.TrimSpace(host)
	if strings.EqualFold(h, "localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func enforceHTTPSReleaseRedirects(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if req != nil && req.URL != nil {
		scheme := strings.ToLower(strings.TrimSpace(req.URL.Scheme))
		originatedHTTP := len(via) > 0 && via[0] != nil && via[0].URL != nil && strings.EqualFold(via[0].URL.Scheme, "http")
		allowLoopbackHTTP := originatedHTTP && scheme == "http" && isLoopbackRedirectHost(req.URL.Hostname())
		if scheme != "https" && !allowLoopbackHTTP {
			return fmt.Errorf("refusing non-https or downgrade redirect to %s://%s", req.URL.Scheme, req.URL.Host)
		}
		if len(via) > 0 && via[len(via)-1] != nil && via[len(via)-1].URL != nil {
			prev := via[len(via)-1].URL
			if !strings.EqualFold(req.URL.Scheme, prev.Scheme) || !strings.EqualFold(req.URL.Host, prev.Host) {
				req.Header.Del("Authorization")
				req.Header.Del("Cookie")
			}
		}
	}
	return nil
}

func chainRedirectCheck(base func(*http.Request, []*http.Request) error, extra func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	if extra == nil {
		return base
	}
	return func(req *http.Request, via []*http.Request) error {
		if base != nil {
			if err := base(req, via); err != nil {
				return err
			}
		}
		return extra(req, via)
	}
}

func clientWithRedirectPolicy(base *http.Client, noRedirect bool, extraCheck func(*http.Request, []*http.Request) error) *http.Client {
	if base == nil {
		return nil
	}
	if noRedirect {
		copied := *base
		copied.CheckRedirect = disallowHTTPRedirects
		return &copied
	}
	if base.CheckRedirect != nil {
		if extraCheck == nil {
			return base
		}
		copied := *base
		copied.CheckRedirect = chainRedirectCheck(base.CheckRedirect, extraCheck)
		return &copied
	}
	copied := *base
	copied.CheckRedirect = chainRedirectCheck(enforceHTTPSReleaseRedirects, extraCheck)
	return &copied
}

func (h *HTTPService) do(request *http.Request) (*http.Response, error) {
	return h.doWithRedirectPolicyAndTLS(request, false, true, nil)
}

func (h *HTTPService) doStrictTLS(request *http.Request) (*http.Response, error) {
	return h.doWithRedirectPolicyAndTLS(request, false, false, nil)
}

func (h *HTTPService) doStrictTLSWithRedirectCheck(request *http.Request, extraCheck func(*http.Request, []*http.Request) error) (*http.Response, error) {
	return h.doWithRedirectPolicyAndTLS(request, false, false, extraCheck)
}

func (h *HTTPService) doNoRedirect(request *http.Request) (*http.Response, error) {
	return h.doWithRedirectPolicyAndTLS(request, true, true, nil)
}

func (h *HTTPService) doWithRedirectPolicyAndTLS(request *http.Request, noRedirect, allowInsecure bool, extraCheck func(*http.Request, []*http.Request) error) (*http.Response, error) {
	iso := h.activeAccountTransportFor(request)
	primary := h.client
	dohClient := h.dohClient
	if iso != nil {
		primary = iso.client
		if h.dohClient != nil {
			dohClient = iso.dohClient
		} else {
			dohClient = nil
		}
	}
	primary = clientWithRedirectPolicy(primary, noRedirect, extraCheck)
	dohClient = clientWithRedirectPolicy(dohClient, noRedirect, extraCheck)
	response, err := primary.Do(request)
	if err == nil {
		return response, nil
	}
	if dohClient != nil && shouldRetryViaDoH(request, err) {
		if dohClone, cloneErr := cloneRequestForRetry(request); cloneErr == nil {
			if dohResp, dohErr := dohClient.Do(dohClone); dohErr == nil {
				return dohResp, nil
			}
		}
	}
	if !allowInsecure || !allowInsecureTLS() || !isTLSVerifyError(err) {
		return response, err
	}
	clone, cloneErr := cloneRequestForRetry(request)
	if cloneErr != nil {
		return nil, err
	}
	insecureClient := h.insecure
	if iso != nil {
		insecureClient = iso.insecureClient()
	}
	insecureClient = clientWithRedirectPolicy(insecureClient, noRedirect, extraCheck)
	if insecureClient == nil {
		return response, err
	}
	h.warnOnce.Do(func() {
		if h.errOut != nil {
			_, _ = fmt.Fprintln(h.errOut, "Warning: AGY_SWAP_INSECURE_TLS is enabled; TLS certificate verification is disabled.")
		}
	})
	return insecureClient.Do(clone)
}

const maxRetryAfterDuration = 30 * time.Minute

// parseRetryAfter parses an HTTP Retry-After header value (either delta-seconds
// or an HTTP-date) relative to now and clamps the result to [0, 30m].
func parseRetryAfter(header string, now time.Time) time.Duration {
	trimmed := strings.TrimSpace(header)
	if trimmed == "" {
		return 0
	}
	if secs, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
		if secs <= 0 {
			return 0
		}
		maxSecs := int64(maxRetryAfterDuration / time.Second)
		if secs >= maxSecs {
			return maxRetryAfterDuration
		}
		return time.Duration(secs) * time.Second
	} else if errors.Is(err, strconv.ErrRange) {
		if secs > 0 {
			return maxRetryAfterDuration
		}
		return 0
	}
	when, err := http.ParseTime(trimmed)
	if err != nil {
		return 0
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	delay := when.Sub(now)
	if delay <= 0 {
		return 0
	}
	if delay > maxRetryAfterDuration {
		return maxRetryAfterDuration
	}
	return delay
}

func retryAfterDuration(err error) (time.Duration, bool) {
	if err == nil {
		return 0, false
	}
	var cloud *cloudError
	if errors.As(err, &cloud) && cloud.RetryAfter > 0 {
		return cloud.RetryAfter, true
	}
	var status *httpStatusError
	if errors.As(err, &status) && status.RetryAfter > 0 {
		return status.RetryAfter, true
	}
	return 0, false
}

func (h *HTTPService) observeResponseDate(response *http.Response) time.Time {
	if response != nil {
		if date, err := http.ParseTime(response.Header.Get("Date")); err == nil {
			if skew := time.Until(date); skew.Abs() <= clockSkewLimit {
				h.skew.Store(int64(skew))
			}
			return date
		}
	}
	return time.Now().UTC()
}

// httpStatusError is a non-2xx answer. It keeps at most 64 KiB of the body.
type httpStatusError struct {
	Status     int
	Body       []byte
	RetryAfter time.Duration
}

func (e *httpStatusError) Error() string { return fmt.Sprintf("HTTP %d", e.Status) }

// cloudError keeps Google's error body: it can say why an account cannot use
// Antigravity and link the page that fixes it.
type cloudError struct {
	Method     string
	Status     int
	Body       []byte
	RetryAfter time.Duration
}

func (e *cloudError) Error() string { return fmt.Sprintf("%s failed (HTTP %d)", e.Method, e.Status) }

func (h *HTTPService) jsonRequest(ctx context.Context, method, endpoint string, headers map[string]string, body any, timeout time.Duration, limit int64) (map[string]any, int, error) {
	var bodyReader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		bodyReader = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return nil, 0, err
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	requestCtx, cancel := context.WithTimeout(request.Context(), timeout)
	defer cancel()
	request = request.WithContext(requestCtx)
	response, err := h.doNoRedirect(request)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = response.Body.Close() }()
	retryNow := h.observeResponseDate(response)
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 64*1024))
		retryAfter := parseRetryAfter(response.Header.Get("Retry-After"), retryNow)
		return nil, response.StatusCode, &httpStatusError{
			Status:     response.StatusCode,
			Body:       body,
			RetryAfter: retryAfter,
		}
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, response.StatusCode, err
	}
	if int64(len(data)) > limit {
		return nil, response.StatusCode, fmt.Errorf("response exceeds %d bytes", limit)
	}
	var result map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&result); err != nil {
		return nil, response.StatusCode, err
	}
	if result == nil {
		return nil, response.StatusCode, fmt.Errorf("invalid JSON object")
	}
	return result, response.StatusCode, nil
}

func decodeToken(value string) map[string]any {
	if value == "" {
		return nil
	}
	raw := []byte(value)
	if strings.HasPrefix(value, "go-keyring-base64:") {
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, "go-keyring-base64:"))
		if err != nil {
			return nil
		}
		raw = decoded
	}
	var result map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&result) != nil {
		return nil
	}
	return result
}

func tokenObject(token map[string]any) map[string]any {
	if token == nil {
		return nil
	}
	return getMap(token["token"])
}

func decodeJWTClaims(jwt string) map[string]any {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return nil
	}
	payload := parts[1]
	if rem := len(payload) % 4; rem != 0 {
		payload += strings.Repeat("=", 4-rem)
	}
	data, err := base64.URLEncoding.DecodeString(payload)
	if err != nil {
		return nil
	}
	var claims map[string]any
	if json.Unmarshal(data, &claims) != nil {
		return nil
	}
	return claims
}

// extractEmailHint only decodes local metadata. It does not verify a JWT signature
// and must never establish the identity of a newly imported credential.
func extractEmailHint(tokenData string) string {
	decoded := decodeToken(tokenData)
	if decoded == nil {
		return ""
	}
	idToken := getString(decoded, "id_token")
	if inner := tokenObject(decoded); inner != nil {
		idToken = firstString(getString(inner, "id_token"), idToken)
	}
	claims := decodeJWTClaims(idToken)
	if claims == nil {
		return ""
	}
	issuer := getString(claims, "iss")
	verified, ok := claims["email_verified"].(bool)
	if !oneOf(issuer, "accounts.google.com", "https://accounts.google.com") || !ok || !verified {
		return ""
	}
	return normalizeEmail(getString(claims, "email"))
}

func oauthAuthMethod(decoded map[string]any) string {
	if decoded == nil {
		return "consumer"
	}
	if strings.TrimSpace(getString(decoded, "wif_provider")) != "" || oauthClientID(decoded) == wifOAuthClientID {
		return "wif"
	}
	if method := strings.ToLower(strings.TrimSpace(getString(decoded, "auth_method"))); method != "" {
		return method
	}
	if oauthClientID(decoded) == gcpOAuthClientID {
		return "gcp"
	}
	return "consumer"
}

func summarizeOAuthErrorBody(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return ""
	}
	var out string
	var parsed map[string]any
	if json.Unmarshal([]byte(trimmed), &parsed) == nil {
		errCode := cleanDisplayText(getString(parsed, "error"))
		errDesc := cleanDisplayText(getString(parsed, "error_description"))
		switch {
		case errCode != "" && errDesc != "":
			out = errCode + ": " + errDesc
		case errCode != "":
			out = errCode
		case errDesc != "":
			out = errDesc
		}
	}
	if out == "" {
		out = cleanDisplayText(trimmed)
	}
	collapsed := strings.Join(strings.Fields(out), " ")
	if len(collapsed) > 200 {
		return collapsed[:200]
	}
	return collapsed
}

func oauthClientID(decoded map[string]any) string {
	var idToken string
	if decoded != nil {
		if strings.TrimSpace(getString(decoded, "wif_provider")) != "" {
			return wifOAuthClientID
		}
		idToken = getString(decoded, "id_token")
		if inner := tokenObject(decoded); inner != nil {
			idToken = firstString(getString(inner, "id_token"), idToken)
		}
	}
	claims := decodeJWTClaims(idToken)
	aud := claims["aud"]
	switch value := aud.(type) {
	case string:
		if _, ok := oauthClientSecrets[value]; ok {
			return value
		}
		if value == wifOAuthClientID {
			return value
		}
	case []any:
		// A token can list several audiences. WIF takes precedence in any order.
		var client string
		for _, raw := range value {
			item, _ := raw.(string)
			if item == wifOAuthClientID {
				return item
			}
			if _, found := oauthClientSecrets[item]; found && client == "" {
				client = item
			}
		}
		if client != "" {
			return client
		}
	}
	if decoded != nil && strings.EqualFold(strings.TrimSpace(getString(decoded, "auth_method")), "gcp") {
		return gcpOAuthClientID
	}
	return defaultOAuthClientID
}

func tokenExpiry(inner map[string]any) (time.Time, bool) {
	if expiry := getString(inner, "expiry"); expiry != "" {
		parsed, err := parseUTC(expiry)
		return parsed, err == nil
	}
	if millis, ok := numberInt(inner["expiry_date"]); ok && millis > 0 {
		return time.UnixMilli(millis).UTC(), true
	}
	return time.Time{}, false
}

// oauthRefreshClientCandidates lists the OAuth clients to try when refreshing
// tokenData, most likely first. The token's id_token names its client when it
// has one; unified-plan tokens have none, so the GCP client used by agy's
// unified sign-in is tried right after the default guess.
func oauthRefreshClientCandidates(decoded map[string]any) []string {
	primary := oauthClientID(decoded)
	out := []string{primary}
	if primary == wifOAuthClientID || !isUnifiedPayload(decoded) {
		return out
	}
	for _, id := range []string{gcpOAuthClientID, defaultOAuthClientID} {
		if id == "" || id == primary {
			continue
		}
		out = append(out, id)
	}
	return out
}

func (h *HTTPService) accessTokenData(ctx context.Context, tokenData string) (string, string, error) {
	return h.accessTokenDataWith(ctx, tokenData, false)
}

// accessTokenDataWith returns a usable access token, refreshing it when it is
// about to expire. forceRefresh skips the expiry check, for a token that
// Google has already rejected.
func (h *HTTPService) accessTokenDataWith(ctx context.Context, tokenData string, forceRefresh bool) (string, string, error) {
	decoded := decodeToken(tokenData)
	inner := tokenObject(decoded)
	if inner == nil {
		return "", tokenData, fmt.Errorf("refresh token is unavailable")
	}
	if access := getString(inner, "access_token"); access != "" && !forceRefresh {
		if expiry, ok := tokenExpiry(inner); ok {
			if expiry.Sub(time.Now().UTC().Add(h.expirySkew())) > 60*time.Second {
				return access, tokenData, nil
			}
		}
	}
	refresh := getString(inner, "refresh_token")
	if refresh == "" {
		return "", tokenData, fmt.Errorf("refresh token is unavailable")
	}
	// A unified-plan token (agy >= 1.5.31) carries no id_token, so the client
	// that minted it cannot be read from the token itself. Try the known
	// clients in turn; a token minted for another client answers
	// invalid_client / unauthorized_client and the next one succeeds.
	candidates := oauthRefreshClientCandidates(decoded)
	var (
		response *http.Response
		retryNow time.Time
		cancelFn context.CancelFunc
	)
	for i, clientID := range candidates {
		values := url.Values{"client_id": {clientID}, "refresh_token": {refresh}, "grant_type": {"refresh_token"}}
		if clientID != wifOAuthClientID {
			if secret := oauthClientSecrets[clientID]; secret != "" {
				values.Set("client_secret", secret)
			}
		}
		request, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, h.oauthURL, strings.NewReader(values.Encode()))
		if reqErr != nil {
			return "", tokenData, reqErr
		}
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("User-Agent", cloudUserAgent())
		requestCtx, cancel := context.WithTimeout(request.Context(), 15*time.Second)
		resp, doErr := h.doNoRedirect(request.WithContext(requestCtx))
		if doErr != nil {
			cancel()
			return "", tokenData, fmt.Errorf("OAuth refresh failed: %w", doErr)
		}
		retryNow = h.observeResponseDate(resp)
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			// The response body is read after the loop, so its context has to
			// stay alive until then.
			response, cancelFn = resp, cancel
			break
		}
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		_ = resp.Body.Close()
		cancel()
		detail := summarizeOAuthErrorBody(errBody)
		var failure struct {
			Code string `json:"error"`
		}
		clientMismatch := json.Unmarshal(errBody, &failure) == nil && (failure.Code == "invalid_client" || failure.Code == "unauthorized_client") &&
			(resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized)
		if clientMismatch && i+1 < len(candidates) {
			continue
		}
		retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"), retryNow)
		statusErr := &httpStatusError{
			Status:     resp.StatusCode,
			RetryAfter: retryAfter,
		}
		if detail != "" {
			return "", tokenData, fmt.Errorf("OAuth refresh failed (%w): %s", statusErr, detail)
		}
		return "", tokenData, fmt.Errorf("OAuth refresh failed (%w)", statusErr)
	}
	if response == nil {
		return "", tokenData, fmt.Errorf("OAuth refresh failed")
	}
	defer cancelFn()
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(response.Body, 4*1024*1024+1))
	if err != nil {
		return "", tokenData, fmt.Errorf("OAuth refresh failed: %w", err)
	}
	if len(data) > 4*1024*1024 {
		return "", tokenData, fmt.Errorf("OAuth refresh failed: response too large")
	}
	var result map[string]any
	if json.Unmarshal(data, &result) != nil {
		return "", tokenData, fmt.Errorf("OAuth refresh failed: invalid response")
	}
	access := getString(result, "access_token")
	if access == "" {
		return "", tokenData, fmt.Errorf("OAuth refresh returned no access token")
	}
	// Preserve provider fields and a rotated refresh token for subsequent requests.
	for _, key := range []string{"access_token", "refresh_token", "id_token", "scope", "token_type"} {
		if value := getString(result, key); value != "" {
			inner[key] = value
		}
	}
	if seconds, ok := getFloat(result["expires_in"]); ok && seconds > 0 && seconds <= 365*24*3600 {
		expiry := time.Now().UTC().Add(time.Duration(seconds) * time.Second)
		inner["expiry"], inner["expiry_date"] = isoTime(expiry), expiry.UnixMilli()
	} else {
		delete(inner, "expiry")
		delete(inner, "expiry_date")
	}
	encoded, err := json.Marshal(decoded)
	if err != nil {
		return "", tokenData, err
	}
	return access, "go-keyring-base64:" + base64.StdEncoding.EncodeToString(encoded), nil
}
func (h *HTTPService) cloudEndpointFor(authMethod string) string {
	if h == nil {
		return cloudCodeAPI
	}
	if h.cloudAPI == cloudCodeAPI && strings.EqualFold(strings.TrimSpace(authMethod), "gcp") {
		return gcpCloudCodeAPI
	}
	return h.cloudAPI
}

func safeTransportError(method string, err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if errors.Is(urlErr.Err, context.Canceled) {
			return fmt.Errorf("%s failed: %w", method, context.Canceled)
		}
		if errors.Is(urlErr.Err, context.DeadlineExceeded) {
			return fmt.Errorf("%s failed: %w", method, context.DeadlineExceeded)
		}
		if urlErr.Timeout() {
			return fmt.Errorf("%s failed: timeout", method)
		}
		return fmt.Errorf("%s failed: network error", method)
	}
	return fmt.Errorf("%s failed: %w", method, err)
}

func (h *HTTPService) aicodeEndpoint() string {
	if h == nil {
		return ""
	}
	if h.aicodeAPI != "" {
		if h.aicodeAPI == aicodeAPI && h.cloudAPI != "" && h.cloudAPI != cloudCodeAPI {
			return ""
		}
		return h.aicodeAPI
	}
	if h.cloudAPI != "" && h.cloudAPI != cloudCodeAPI {
		return ""
	}
	return aicodeAPI
}

func (h *HTTPService) aicodeGet(ctx context.Context, access, method string) (map[string]any, error) {
	base := h.aicodeEndpoint()
	if base == "" {
		return nil, fmt.Errorf("AICode endpoint disabled")
	}
	result, status, err := h.jsonRequest(ctx, http.MethodGet, base+method, map[string]string{"Authorization": "Bearer " + access, "User-Agent": cloudUserAgent()}, nil, 15*time.Second, 4*1024*1024)
	if err != nil {
		if status != 0 {
			var statusErr *httpStatusError
			var body []byte
			var retryAfter time.Duration
			if errors.As(err, &statusErr) {
				body = statusErr.Body
				retryAfter = statusErr.RetryAfter
			}
			return nil, &cloudError{Method: method, Status: status, Body: body, RetryAfter: retryAfter}
		}
		return nil, safeTransportError(method, err)
	}
	return result, nil
}

func (h *HTTPService) cloudPost(ctx context.Context, access, method string, body any) (map[string]any, error) {
	return h.cloudPostFor(ctx, access, "", method, body)
}

func (h *HTTPService) cloudPostFor(ctx context.Context, access, authMethod, method string, body any) (map[string]any, error) {
	result, status, err := h.jsonRequest(ctx, http.MethodPost, h.cloudEndpointFor(authMethod)+method, map[string]string{"Authorization": "Bearer " + access, "Content-Type": "application/json", "User-Agent": cloudUserAgent()}, body, 15*time.Second, 4*1024*1024)
	if err != nil {
		if status != 0 {
			var statusErr *httpStatusError
			var body []byte
			var retryAfter time.Duration
			if errors.As(err, &statusErr) {
				body = statusErr.Body
				retryAfter = statusErr.RetryAfter
			}
			return nil, &cloudError{Method: method, Status: status, Body: body, RetryAfter: retryAfter}
		}
		return nil, fmt.Errorf("%s failed: %w", method, err)
	}
	return result, nil
}

func (h *HTTPService) cloudOperationURLFor(authMethod, name string) (string, error) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(name), "/")
	if trimmed == "" || strings.Contains(trimmed, "..") || strings.ContainsAny(trimmed, "?#\\") || !strings.HasPrefix(trimmed, "operations/") {
		return "", fmt.Errorf("invalid operation name")
	}
	base := strings.TrimSuffix(h.cloudEndpointFor(authMethod), ":")
	if idx := strings.LastIndex(base, "/v1internal"); idx >= 0 {
		return base[:idx+len("/v1internal")] + "/" + trimmed, nil
	}
	return strings.TrimRight(base, "/") + "/" + trimmed, nil
}

func (h *HTTPService) cloudGet(ctx context.Context, access, operationName string) (map[string]any, error) {
	return h.cloudGetFor(ctx, access, "", operationName)
}

func (h *HTTPService) cloudGetFor(ctx context.Context, access, authMethod, operationName string) (map[string]any, error) {
	endpoint, err := h.cloudOperationURLFor(authMethod, operationName)
	if err != nil {
		return nil, err
	}
	result, status, err := h.jsonRequest(ctx, http.MethodGet, endpoint, map[string]string{"Authorization": "Bearer " + access, "User-Agent": cloudUserAgent()}, nil, 15*time.Second, 4*1024*1024)
	if err != nil {
		if status != 0 {
			var statusErr *httpStatusError
			var body []byte
			var retryAfter time.Duration
			if errors.As(err, &statusErr) {
				body = statusErr.Body
				retryAfter = statusErr.RetryAfter
			}
			return nil, &cloudError{Method: "getOperation", Status: status, Body: body, RetryAfter: retryAfter}
		}
		return nil, fmt.Errorf("getOperation failed: %w", err)
	}
	return result, nil
}

func (h *HTTPService) userInfo(ctx context.Context, access string) map[string]any {
	result, _, err := h.jsonRequest(ctx, http.MethodGet, h.userInfoURL, map[string]string{"Authorization": "Bearer " + access, "User-Agent": cloudUserAgent()}, nil, 5*time.Second, 4*1024*1024)
	if err != nil {
		return nil
	}
	return result
}

func verifiedUserInfo(info map[string]any) bool {
	verified, _ := info["email_verified"].(bool)
	if !verified {
		verified, _ = info["verified_email"].(bool)
	}
	return verified && normalizeEmail(getString(info, "email")) != ""
}
