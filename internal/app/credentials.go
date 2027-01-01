package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type CredentialBackend interface {
	Get(context.Context) string
	Set(context.Context, string) bool
	Delete(context.Context) bool
}

// sessionPreparer adapts a validated token to a platform's active-session
// representation. Such backends require an authoritative store write; mirrored
// OAuth files alone cannot establish a successful switch.
type sessionPreparer interface {
	PrepareSession(string) (string, error)
}

type headlessSessionBackend interface {
	NoLogonSession() bool
}

type osCredentialBackend struct{}

func (osCredentialBackend) Get(ctx context.Context) string { return platformCredentialGet(ctx) }
func (osCredentialBackend) Set(ctx context.Context, token string) bool {
	return platformCredentialSet(ctx, token)
}
func (osCredentialBackend) Delete(ctx context.Context) bool { return platformCredentialDelete(ctx) }

type Credentials struct {
	paths   Paths
	backend CredentialBackend
}

func NewCredentials(paths Paths) *Credentials {
	return &Credentials{paths: paths, backend: osCredentialBackend{}}
}

func (c *Credentials) Secure(ctx context.Context) string { return c.backend.Get(ctx) }

func (c *Credentials) useFileSessionStore() bool {
	if c == nil {
		return false
	}
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("AGY_SWAP_SESSION_STORE")))
	if mode == "keychain" || mode == "os" {
		return false
	}
	_, isOS := c.backend.(osCredentialBackend)
	if !isOS {
		return false
	}
	if mode == "file" {
		return true
	}
	return runtime.GOOS != "windows"
}

// shouldMirrorOSKeyring reports whether file-session operations should also
// mirror the active OAuth token into the OS keyring (macOS Keychain / Linux
// Secret Service) so Antigravity IDE processes spawned without WSL_INTEROP=1
// read the exact same account token. Unit tests running against temporary
// directories skip OS keyring calls unless AGY_SWAP_MIRROR_OS_KEYRING=1 is set.
func (c *Credentials) shouldMirrorOSKeyring() bool {
	if c == nil || runtime.GOOS == "windows" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AGY_SWAP_MIRROR_OS_KEYRING"))) {
	case "1", "true":
		return true
	case "0", "false":
		return false
	}
	if _, isOS := c.backend.(osCredentialBackend); !isOS {
		return false
	}
	if currentSwapExecutable() == "" || strings.TrimSpace(c.paths.Home) == "" {
		return false
	}
	realHome, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(realHome) == "" {
		return false
	}
	return filepath.Clean(c.paths.Home) == filepath.Clean(realHome)
}

func (c *Credentials) shouldReloadIDEHubs() bool {
	return c.shouldReloadIDEHubsForBinary(currentSwapExecutable())
}

func (c *Credentials) shouldReloadIDEHubsForBinary(swapBin string) bool {
	if c == nil || runtime.GOOS == "windows" || strings.TrimSpace(swapBin) == "" || strings.TrimSpace(c.paths.Home) == "" {
		return false
	}
	if shouldSkipSyncForEnv() || os.Getenv("AGY_SWAP_SKIP_HUB_RELOAD") == "1" {
		return false
	}
	realHome, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(realHome) == "" {
		return false
	}
	return filepath.Clean(c.paths.Home) == filepath.Clean(realHome)
}

func signalRunningIDEHubs() {
	pkillBin, err := exec.LookPath("pkill")
	if err != nil || pkillBin == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	args := []string{"-TERM"}
	if uid := os.Getuid(); uid >= 0 {
		args = append(args, "-u", strconv.Itoa(uid))
	}
	args = append(args, "-f", `(\.agy\.real|libexec/agy).*--hub`)
	_ = exec.CommandContext(ctx, pkillBin, args...).Run()
}

// hubReloadMarkerPath is the file agy-swap rewrites just before it stops the
// IDE's background agy hub after a switch. The session-guard wrapper restarts
// the hub only when this file changed while the hub was running.
func (c *Credentials) hubReloadMarkerPath() string {
	if c == nil || c.paths.OAuthToken == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(c.paths.OAuthToken), "cache", "agy-swap-hub-reload")
}

// reloadRunningIDEHubsTargeted writes the reload marker and sends SIGTERM
// strictly to discovered `agy --hub` PIDs from daemon/hub_*.json, falling back
// to pkill only when no discovery descriptor is present.
func (c *Credentials) reloadRunningIDEHubsTargeted(home string) {
	if !c.shouldReloadIDEHubs() {
		return
	}
	marker := c.hubReloadMarkerPath()
	if marker == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		return
	}
	if err := os.WriteFile(marker, []byte(strconv.FormatInt(time.Now().UnixNano(), 10)), 0o600); err != nil {
		return
	}
	if hubs := discoverRunningIDEHubs(home); len(hubs) > 0 {
		signaled := false
		for _, hub := range hubs {
			if isIDEHubProcess(hub.PID) {
				_ = signalProcessTerm(hub.PID)
				signaled = true
			}
		}
		if signaled {
			return
		}
	}
	signalRunningIDEHubs()
}

// stopRunningIDEHubs terminates running IDE hubs without touching the reload
// marker so the session-guard wrapper exits cleanly instead of restarting them.
func (c *Credentials) stopRunningIDEHubs() {
	if !c.shouldReloadIDEHubs() {
		return
	}
	signalRunningIDEHubs()
}

func (c *Credentials) keyringMarkerPath() string {
	if c == nil || c.paths.OAuthToken == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(c.paths.OAuthToken), "cache", "antigravity-keyring-unavailable")
}

func (c *Credentials) keyringMarkerPaths() []string {
	if c == nil {
		return nil
	}
	var out []string
	seen := make(map[string]struct{}, 6)
	add := func(marker string) {
		if strings.TrimSpace(marker) == "" {
			return
		}
		clean := filepath.Clean(marker)
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	// Explicitly cover all three Antigravity marker locations:
	// ~/.gemini/cache (agy --hub DefaultKeyringMarkerPath),
	// ~/.gemini/antigravity-cli/cache (CLI), and ~/.gemini/antigravity/cache (IDE/ACP).
	if strings.TrimSpace(c.paths.Home) != "" {
		add(filepath.Join(c.paths.Home, ".gemini", "cache", "antigravity-keyring-unavailable"))
		add(filepath.Join(c.paths.Home, ".gemini", "antigravity-cli", "cache", "antigravity-keyring-unavailable"))
		add(filepath.Join(c.paths.Home, ".gemini", "antigravity", "cache", "antigravity-keyring-unavailable"))
	}
	for _, tokenPath := range []string{c.paths.OAuthToken, c.paths.IDEOAuthToken, c.paths.JetskiToken} {
		if tokenPath == "" {
			continue
		}
		add(filepath.Join(filepath.Dir(tokenPath), "cache", "antigravity-keyring-unavailable"))
	}
	return out
}

func (c *Credentials) writeKeyringBypassMarker() {
	future := time.Now().Add(10 * 365 * 24 * time.Hour)
	for _, marker := range c.keyringMarkerPaths() {
		if info, err := os.Stat(marker); err == nil && time.Until(info.ModTime()) > 5*365*24*time.Hour {
			continue
		}
		if err := ensurePrivateDir(filepath.Dir(marker)); err != nil {
			continue
		}
		if _, err := os.Stat(marker); err != nil {
			_ = os.WriteFile(marker, []byte("file-session\n"), 0o600)
		}
		_ = os.Chtimes(marker, future, future)
	}
}

// ensureKeyringBypassMarker maintains the antigravity-keyring-unavailable
// marker with a far-future modification timestamp so Antigravity's
// CompositeTokenStorage uses antigravity-oauth-token directly without invoking
// /usr/bin/security or triggering macOS Keychain password dialogs.
func (c *Credentials) ensureKeyringBypassMarker() {
	if !c.useFileSessionStore() {
		return
	}
	c.writeKeyringBypassMarker()
}

func (c *Credentials) readSecureSession(ctx context.Context) string {
	if c == nil {
		return ""
	}
	return normalizeSessionToken(c.Secure(ctx))
}

func (c *Credentials) Current(ctx context.Context) string {
	if fileTok := c.readOAuthToken(); fileTok != "" {
		if !c.useFileSessionStore() {
			if secure := c.readSecureSession(ctx); secure != "" {
				fileRefresh := tokenRefreshToken(fileTok)
				if fileRefresh != "" && tokenRefreshToken(secure) == fileRefresh && tokenIsStrictlyFresher(fileTok, secure) {
					return secure
				}
			}
		}
		return fileTok
	}
	if !c.useFileSessionStore() {
		if secure := c.readSecureSession(ctx); secure != "" {
			return secure
		}
	}
	return readOAuthCredentialsFallback(c.paths.OAuthCredentials)
}

// StoredActiveEmail returns the last identity written by the Antigravity
// credential flow. It is a local hint used to paint the active badge before a
// remote userinfo lookup completes; callers still verify it against accounts.
func (c *Credentials) StoredActiveEmail() string {
	data, err := os.ReadFile(c.paths.GoogleAccounts)
	if err != nil {
		return ""
	}
	var parsed map[string]any
	if json.Unmarshal(data, &parsed) != nil {
		return ""
	}
	return normalizeEmail(getString(parsed, "active"))
}

func (c *Credentials) Set(ctx context.Context, token string) bool {
	return c.backend.Set(ctx, token)
}
func (c *Credentials) Delete(ctx context.Context) bool { return c.backend.Delete(ctx) }

// agy 1.5.31 keeps the marker of a unified sign-in beside the token file, 1.5.32 one folder up.
func (c *Credentials) unifiedMarkerPaths() []string {
	if c == nil || c.paths.OAuthToken == "" {
		return nil
	}
	return []string{
		c.paths.OAuthToken + "-unified-session",
		filepath.Join(filepath.Dir(filepath.Dir(c.paths.OAuthToken)), "antigravity-unified-session"),
	}
}

// agy selects its unified file only while a marker exists.
func (c *Credentials) unifiedTokenPath() string {
	if c == nil || c.paths.OAuthToken == "" {
		return ""
	}
	path := c.paths.OAuthToken + "-unified"
	for _, marker := range c.unifiedMarkerPaths() {
		if info, err := os.Lstat(marker); err == nil && info.Mode().IsRegular() {
			return path
		}
	}
	return ""
}

// Login can create the marker for the first time. Snapshot both files even
// before activation, without making inactive tokens a source for reads.
func (c *Credentials) loginBackupPaths() []string {
	paths := c.sessionFilePaths(true)
	if c.paths.OAuthToken != "" {
		path := c.paths.OAuthToken + "-unified"
		if c.unifiedTokenPath() == "" {
			paths = append(paths, path)
		}
		paths = append(paths, c.unifiedMarkerPaths()...)
	}
	return paths
}

// Derive identity from the target only. The previous file may belong to
// a different account.
func unifiedPayload(decoded map[string]any, email string) map[string]any {
	out := make(map[string]any, len(decoded)+2)
	for k, v := range decoded {
		out[k] = v
	}
	out["unified"] = true
	if email = strings.TrimSpace(email); email != "" {
		out["id_token_email"] = email
	}
	return out
}

func (c *Credentials) oauthTokenPaths() []string {
	if c == nil {
		return nil
	}
	paths := make([]string, 0, 4)
	for _, path := range []string{c.unifiedTokenPath(), c.paths.OAuthToken, c.paths.IDEOAuthToken, c.paths.JetskiToken} {
		if path != "" {
			paths = append(paths, path)
		}
	}
	return paths
}

func (c *Credentials) sessionFilePaths(includeGoogleAccounts bool) []string {
	paths := make([]string, 0, 7)
	paths = append(paths, c.oauthTokenPaths()...)
	paths = append(paths, c.readOnlyExtraTokenPaths()...)
	if c != nil && c.paths.OAuthCredentials != "" {
		paths = append(paths, c.paths.OAuthCredentials)
	}
	if includeGoogleAccounts && c != nil && c.paths.GoogleAccounts != "" {
		paths = append(paths, c.paths.GoogleAccounts)
	}
	return paths
}

func (c *Credentials) readOnlyExtraTokenPaths() []string {
	if c == nil || strings.TrimSpace(c.paths.Home) == "" {
		return nil
	}
	existing := make(map[string]struct{}, 4)
	for _, p := range c.oauthTokenPaths() {
		existing[filepath.Clean(p)] = struct{}{}
	}
	var extras []string
	add := func(p string) {
		if strings.TrimSpace(p) == "" {
			return
		}
		clean := filepath.Clean(p)
		if _, dup := existing[clean]; dup {
			return
		}
		existing[clean] = struct{}{}
		extras = append(extras, clean)
	}
	add(filepath.Join(c.paths.Home, ".gemini", "antigravity-oauth-token"))
	if runtime.GOOS == "windows" && currentSwapExecutable() != "" {
		if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
			if realHome, err := os.UserHomeDir(); err == nil && strings.EqualFold(filepath.Clean(c.paths.Home), filepath.Clean(realHome)) {
				add(filepath.Join(appData, ".gemini", "antigravity-oauth-token"))
			}
		}
	}
	return extras
}

func normalizeSessionToken(raw string) string {
	cleaned := bytes.TrimSpace(bytes.TrimPrefix([]byte(raw), []byte{0xEF, 0xBB, 0xBF}))
	if len(cleaned) == 0 {
		return ""
	}
	text := string(cleaned)
	payload := cleaned
	canReuseText := false
	if strings.HasPrefix(text, "go-keyring-base64:") {
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(text, "go-keyring-base64:"))
		if err != nil {
			return ""
		}
		payload = bytes.TrimSpace(bytes.TrimPrefix(decoded, []byte{0xEF, 0xBB, 0xBF}))
		if len(payload) == 0 {
			return ""
		}
		// Only reuse the original wrapper when decoded bytes had no inner BOM/whitespace
		// that downstream decodeToken() would reject.
		canReuseText = bytes.Equal(decoded, payload)
	}
	var parsed map[string]any
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	if dec.Decode(&parsed) != nil || parsed == nil {
		return ""
	}
	var trailing any
	if dec.Decode(&trailing) != io.EOF {
		return ""
	}
	if inner := tokenObject(parsed); inner != nil {
		if strings.TrimSpace(getString(inner, "access_token")) != "" || strings.TrimSpace(getString(inner, "refresh_token")) != "" {
			if canReuseText {
				return text
			}
			return "go-keyring-base64:" + base64.StdEncoding.EncodeToString(payload)
		}
		return ""
	}
	if strings.TrimSpace(getString(parsed, "access_token")) == "" && strings.TrimSpace(getString(parsed, "refresh_token")) == "" {
		return ""
	}
	authMethod := "consumer"
	if oauthClientID(parsed) == gcpOAuthClientID {
		authMethod = "gcp"
	}
	wrapped := map[string]any{
		"token":       parsed,
		"auth_method": authMethod,
	}
	encoded, err := json.Marshal(wrapped)
	if err != nil {
		return ""
	}
	return "go-keyring-base64:" + base64.StdEncoding.EncodeToString(encoded)
}

func readOAuthTokenFromFile(path string) string {
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return normalizeSessionToken(string(data))
}

// readOAuthCredentialsFallback reads ~/.gemini/oauth_creds.json as a last-resort
// session source when neither antigravity-oauth-token nor the OS keyring holds a
// session (for example after an existing Windows CLI login). Flat OAuth JSON is
// wrapped into the canonical {"token": {...}, "auth_method": ...} structure so
// downstream token/userinfo/save helpers handle it identically.
func readOAuthCredentialsFallback(path string) string {
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return normalizeSessionToken(string(data))
}

func tokenIsStrictlyFresher(existingToken, candidateToken string) bool {
	if hashToken(existingToken) == hashToken(candidateToken) {
		return false
	}
	candInner := tokenObject(decodeToken(candidateToken))
	if candInner == nil || getString(candInner, "access_token") == "" {
		return false
	}
	existInner := tokenObject(decodeToken(existingToken))
	if existInner == nil {
		return true
	}
	existExp, existOK := tokenExpiry(existInner)
	candExp, candOK := tokenExpiry(candInner)
	return existOK && candOK && candExp.After(existExp)
}

func (c *Credentials) readOAuthToken() string {
	best := ""
	bestRefresh := ""
	allPaths := append(c.oauthTokenPaths(), c.readOnlyExtraTokenPaths()...)
	for _, path := range allPaths {
		candidate := readOAuthTokenFromFile(path)
		if !hasOAuthSession(candidate) {
			continue
		}
		if best == "" {
			best = candidate
			bestRefresh = tokenRefreshToken(candidate)
			continue
		}
		if bestRefresh != "" && tokenRefreshToken(candidate) == bestRefresh && tokenIsStrictlyFresher(best, candidate) {
			best = candidate
		}
	}
	return best
}

func (c *Credentials) writeOAuthFiles(tokenData, email string) bool {
	decoded := decodeToken(tokenData)
	inner := tokenObject(decoded)
	if inner == nil || getString(inner, "access_token") == "" {
		return false
	}
	if strings.TrimSpace(getString(decoded, "auth_method")) == "" && strings.TrimSpace(getString(decoded, "wif_provider")) == "" {
		if oauthClientID(decoded) == gcpOAuthClientID {
			decoded["auth_method"] = "gcp"
		} else {
			decoded["auth_method"] = "consumer"
		}
	}
	snapshot, err := snapshotFiles(c.sessionFilePaths(email != "")...)
	if err != nil {
		return false
	}
	creds := map[string]any{"access_token": getString(inner, "access_token"), "refresh_token": getString(inner, "refresh_token"), "scope": firstString(inner["scope"], "https://www.googleapis.com/auth/cloud-platform openid https://www.googleapis.com/auth/userinfo.email"), "token_type": firstString(inner["token_type"], "Bearer"), "id_token": getString(inner, "id_token")}
	if expiry, ok := inner["expiry_date"]; ok {
		creds["expiry_date"] = expiry
	} else {
		creds["expiry_date"] = 0
	}
	unifiedPath := c.unifiedTokenPath()
	for _, tokenPath := range c.oauthTokenPaths() {
		var payload any = decoded
		if unifiedPath != "" && tokenPath == unifiedPath {
			payload = unifiedPayload(decoded, email)
		}
		if err := atomicWriteJSON(tokenPath, payload); err != nil {
			_ = restoreFiles(snapshot)
			return false
		}
	}
	if err := atomicWriteJSON(c.paths.OAuthCredentials, creds); err != nil {
		_ = restoreFiles(snapshot)
		return false
	}
	if email != "" {
		// Keep "old" empty so local session files never accumulate a cross-account roster.
		ga := map[string]any{"active": email, "old": []any{}}
		if err := atomicWriteJSON(c.paths.GoogleAccounts, ga); err != nil {
			_ = restoreFiles(snapshot)
			return false
		}
	}
	return true
}

func (c *Credentials) syncIdentityUnlocked(email, installID, installUUID string) {
	installID = strings.TrimSpace(installID)
	installUUID = strings.TrimSpace(installUUID)
	if installID == "" && installUUID == "" {
		installID, installUUID = lookupStoredAccountIdentity(c.paths.Accounts, email)
	}
	if installID != "" || installUUID != "" {
		syncAccountIdentityFiles(c.paths.Home, installID, installUUID)
	}
}

// applyUnlockedWithIdentity writes OAuth session files, google_accounts.json,
// and per-account installation identity files atomically while the caller
// holds SessionLock so identity and active credentials can never split-brain.
func (c *Credentials) applyUnlockedWithIdentity(ctx context.Context, tokenData, email, installID, installUUID string, autoReload bool) bool {
	if decodeToken(tokenData) == nil {
		return false
	}
	email = normalizeEmail(email)
	if email == "" {
		return false
	}
	if !tokenMatchesEmail(tokenData, email) {
		return false
	}
	if c.useFileSessionStore() {
		prevEmail := c.StoredActiveEmail()
		prevRefresh := tokenRefreshToken(c.readOAuthToken())
		c.ensureKeyringBypassMarker()
		if !c.writeOAuthFiles(tokenData, email) {
			return false
		}
		c.syncIdentityUnlocked(email, installID, installUUID)
		if c.shouldMirrorOSKeyring() {
			if !c.Set(ctx, tokenData) {
				_ = c.Delete(ctx)
			}
		}
		if autoReload && (!strings.EqualFold(prevEmail, email) || (prevRefresh != "" && prevRefresh != tokenRefreshToken(tokenData))) {
			c.reloadRunningIDEHubsTargeted(c.paths.Home)
		}
		return true
	}
	prepared := tokenData
	requireSecure := false
	if preparer, ok := c.backend.(sessionPreparer); ok {
		requireSecure = true
		var err error
		prepared, err = preparer.PrepareSession(tokenData)
		if err != nil {
			// When a Windows token exceeds WinCred's 2560B blob limit on the real OS
			// backend, fall back cleanly to file-based session storage with keyring
			// bypass markers while keeping explicit preparedSessionBackend rejections intact.
			if _, isOS := c.backend.(osCredentialBackend); isOS && errors.Is(err, errWindowsCredentialTooLarge) {
				_ = c.Delete(ctx)
				c.writeKeyringBypassMarker()
				if !c.writeOAuthFiles(tokenData, email) {
					return false
				}
				c.syncIdentityUnlocked(email, installID, installUUID)
				return true
			}
			return false
		}
	}
	previous := c.Secure(ctx)
	if previous == prepared {
		if !c.writeOAuthFiles(tokenData, email) {
			return false
		}
		c.syncIdentityUnlocked(email, installID, installUUID)
		return true
	}
	updated := c.Set(ctx, prepared)
	if !updated {
		current := c.Secure(ctx)
		switch {
		case current == prepared:
			updated = true
		case previous != "":
			if current != previous {
				_ = c.Set(ctx, previous)
			}
			return false
		case current != "":
			return false
		case requireSecure:
			if hb, ok := c.backend.(headlessSessionBackend); ok && hb.NoLogonSession() {
				c.writeKeyringBypassMarker()
				if !c.writeOAuthFiles(tokenData, email) {
					return false
				}
				c.syncIdentityUnlocked(email, installID, installUUID)
				return true
			}
			return false
		}
	}
	if c.writeOAuthFiles(tokenData, email) {
		c.syncIdentityUnlocked(email, installID, installUUID)
		return true
	}
	if updated {
		if previous != "" {
			_ = c.Set(ctx, previous)
		} else {
			_ = c.Delete(ctx)
		}
	}
	return false
}

func tokenMatchesEmail(tokenData, email string) bool {
	target := normalizeEmail(email)
	if claimed := extractEmailHint(tokenData); claimed != "" && claimed != target {
		return false
	}
	// Unified sign-ins can lack an ID token. Unsigned metadata can veto a
	// conflicting target, but must never identify an imported account.
	decoded := decodeToken(tokenData)
	if isUnifiedPayload(decoded) {
		hint := normalizeEmail(getString(decoded, "id_token_email"))
		return hint == "" || hint == target
	}
	return true
}

func (c *Credentials) Apply(ctx context.Context, tokenData, email string) bool {
	return c.ApplyWithIdentity(ctx, tokenData, email, "", "")
}

func (c *Credentials) ApplyWithIdentity(ctx context.Context, tokenData, email, installID, installUUID string) bool {
	lock, err := acquireFileLock(c.paths.SessionLock)
	if err != nil {
		return false
	}
	defer func() { _ = lock.Close() }()
	return c.applyUnlockedWithIdentity(ctx, tokenData, email, installID, installUUID, true)
}

func (c *Credentials) ApplyWithoutReload(ctx context.Context, tokenData, email string) bool {
	return c.ApplyWithoutReloadWithIdentity(ctx, tokenData, email, "", "")
}

func (c *Credentials) ApplyWithoutReloadWithIdentity(ctx context.Context, tokenData, email, installID, installUUID string) bool {
	lock, err := acquireFileLock(c.paths.SessionLock)
	if err != nil {
		return false
	}
	defer func() { _ = lock.Close() }()
	return c.applyUnlockedWithIdentity(ctx, tokenData, email, installID, installUUID, false)
}

const tokenStatusReauthRequired = "reauth_required"

// isAccountReauthRequired reports whether account is quarantined pending
// interactive re-authentication (e.g. after HTTP 400 invalid_grant / 401).
func isAccountReauthRequired(account Account) bool {
	if account == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(getString(account, "token_status")), tokenStatusReauthRequired)
}

// setAccountReauthRequired marks account's in-memory token_status as
// reauth_required, returning true when the field changed.
func setAccountReauthRequired(account Account) bool {
	if account == nil || isAccountReauthRequired(account) {
		return false
	}
	account["token_status"] = tokenStatusReauthRequired
	return true
}

// clearAccountReauthRequiredOnAccount clears token_status on account in memory,
// returning true when the field was previously set.
func clearAccountReauthRequiredOnAccount(account Account) bool {
	if account == nil {
		return false
	}
	if _, ok := account["token_status"]; !ok {
		return false
	}
	delete(account, "token_status")
	return true
}

// markAccountReauthRequired persists token_status="reauth_required" for email
// in accounts.json so auto-swap and polling quarantine revoked accounts until
// re-login or a verified refresh.
func (a *Application) markAccountReauthRequired(email string) bool {
	return a.updateAccountTokenStatus(email, tokenStatusReauthRequired)
}

// clearAccountReauthRequired clears persisted token_status for email in
// accounts.json after fresh login or verified token refresh.
func (a *Application) clearAccountReauthRequired(email string) bool {
	return a.updateAccountTokenStatus(email, "")
}

func (a *Application) updateAccountTokenStatus(email, status string) bool {
	if a == nil || a.store == nil || strings.TrimSpace(email) == "" {
		return false
	}
	for attempt := 0; attempt < 2; attempt++ {
		accounts, err := a.store.Load(false)
		if err != nil || accounts == nil {
			return false
		}
		acc, ok := accounts.Get(email)
		if !ok || acc == nil {
			return false
		}
		changed := false
		if status == "" {
			changed = clearAccountReauthRequiredOnAccount(acc)
		} else if !strings.EqualFold(strings.TrimSpace(getString(acc, "token_status")), status) {
			acc["token_status"] = status
			changed = true
		}
		if !changed {
			return true
		}
		accounts.Set(email, acc)
		saveErr := a.store.Save(accounts)
		if saveErr == nil {
			return true
		}
		if !errors.Is(saveErr, errStoreConflict) {
			return false
		}
	}
	return false
}

func (c *Credentials) deleteOAuthFiles() bool {
	ok := true
	for _, path := range c.sessionFilePaths(true) {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			ok = false
		}
	}
	return ok
}

func (c *Credentials) clearUnlocked(ctx context.Context) bool {
	if c.useFileSessionStore() {
		if c.shouldMirrorOSKeyring() {
			_ = c.Delete(ctx)
		}
		ok := c.deleteOAuthFiles()
		c.ensureKeyringBypassMarker()
		return ok && c.readOAuthToken() == ""
	}
	_ = c.Delete(ctx)
	_ = c.deleteOAuthFiles()
	return c.Secure(ctx) == "" && c.readOAuthToken() == ""
}
func (c *Credentials) Clear(ctx context.Context) bool {
	lock, err := acquireFileLock(c.paths.SessionLock)
	if err != nil {
		return false
	}
	defer func() { _ = lock.Close() }()
	ok := c.clearUnlocked(ctx)
	clearIDEOnboardingStateOffline(c.paths.Home)
	c.stopRunningIDEHubs()
	return ok
}
