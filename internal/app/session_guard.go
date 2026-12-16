package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func tokenRefreshToken(tokenData string) string {
	decoded := decodeToken(tokenData)
	inner := tokenObject(decoded)
	if inner == nil {
		inner = decoded
	}
	if inner == nil {
		return ""
	}
	return strings.TrimSpace(getString(inner, "refresh_token"))
}

// hasOAuthSession reports whether token holds an access or refresh token, as
// opposed to an empty or unrelated JSON file.
func hasOAuthSession(token string) bool {
	decoded := decodeToken(token)
	inner := tokenObject(decoded)
	if inner == nil {
		inner = decoded
	}
	if inner == nil {
		return false
	}
	return strings.TrimSpace(getString(inner, "access_token")) != "" || strings.TrimSpace(getString(inner, "refresh_token")) != ""
}

// unsavedSurfaceSession returns a session from any Antigravity surface (CLI,
// IDE, Jetski) whose token belongs to no saved account, or "" when there is
// none. reconcileActiveSession leaves such a session alone, and `add` offers to
// save it.
func (a *Application) unsavedSurfaceSession(ctx context.Context, accounts *Accounts) string {
	for _, p := range append(a.credentials.oauthTokenPaths(), a.credentials.readOnlyExtraTokenPaths()...) {
		token := readOAuthTokenFromFile(p)
		if hasOAuthSession(token) && matchAccountByToken(ctx, accounts, a.vault, token) == "" {
			return token
		}
	}
	if !a.credentials.useFileSessionStore() {
		if token := a.credentials.readSecureSession(ctx); hasOAuthSession(token) && matchAccountByToken(ctx, accounts, a.vault, token) == "" {
			return token
		}
	}
	if token := readOAuthCredentialsFallback(a.paths.OAuthCredentials); hasOAuthSession(token) && matchAccountByToken(ctx, accounts, a.vault, token) == "" {
		return token
	}
	return ""
}

func (a *Application) hasAnySurfaceSession() bool {
	if a == nil || a.credentials == nil {
		return false
	}
	for _, p := range append(a.credentials.oauthTokenPaths(), a.credentials.readOnlyExtraTokenPaths()...) {
		if hasOAuthSession(readOAuthTokenFromFile(p)) {
			return true
		}
	}
	if !a.credentials.useFileSessionStore() && hasOAuthSession(a.credentials.readSecureSession(context.Background())) {
		return true
	}
	return hasOAuthSession(readOAuthCredentialsFallback(a.paths.OAuthCredentials))
}

func (a *Application) matchAccountByToken(ctx context.Context, accounts *Accounts, token string) string {
	return matchAccountByToken(ctx, accounts, a.vault, token)
}

// matchAccountByToken identifies which saved account owns token using local
// metadata and vault entries (including matching by refresh_token after
// Antigravity refreshes access_token in place) without network requests.
func matchAccountByToken(ctx context.Context, accounts *Accounts, vault AccountVault, token string) string {
	token = strings.TrimSpace(token)
	if token == "" || accounts == nil || accounts.Len() == 0 {
		return ""
	}
	if local := localActiveEmail(accounts, token); local != "" {
		if _, ok := accounts.Get(local); ok {
			return normalizeEmail(local)
		}
	}
	currentHash := hashToken(token)
	for _, email := range accounts.Order {
		acc := accounts.ByEmail[email]
		if strings.TrimSpace(getString(acc, "token_hash")) != "" {
			continue
		}
		stored, err := accountToken(ctx, acc, vault)
		if err != nil || stored == "" {
			continue
		}
		if stored == token || (currentHash != "" && hashToken(stored) == currentHash) {
			return normalizeEmail(email)
		}
	}
	currentRefresh := tokenRefreshToken(token)
	if currentRefresh == "" {
		return ""
	}
	matchedEmail := ""
	for _, email := range accounts.Order {
		acc := accounts.ByEmail[email]
		if h := strings.TrimSpace(getString(acc, "refresh_hash")); h != "" {
			if h == hashToken(currentRefresh) {
				if matchedEmail != "" && !strings.EqualFold(matchedEmail, email) {
					return ""
				}
				matchedEmail = normalizeEmail(email)
			}
			continue
		}
		stored, err := accountToken(ctx, acc, vault)
		if err != nil || stored == "" {
			continue
		}
		if tokenRefreshToken(stored) == currentRefresh {
			if matchedEmail != "" && !strings.EqualFold(matchedEmail, email) {
				return ""
			}
			matchedEmail = normalizeEmail(email)
		}
	}
	return matchedEmail
}

func tokenAccessToken(tokenData string) string {
	decoded := decodeToken(tokenData)
	inner := tokenObject(decoded)
	if inner == nil {
		inner = decoded
	}
	if inner == nil {
		return ""
	}
	return strings.TrimSpace(getString(inner, "access_token"))
}

// tokensMatchCredential reports whether two encoded credentials represent the
// same OAuth access/refresh token pair (ignoring metadata backfills like
// auth_method written to disk for agy 1.5.18 compatibility).
func tokensMatchCredential(a, b string) bool {
	if a == b {
		return a != ""
	}
	accA, accB := tokenAccessToken(a), tokenAccessToken(b)
	if accA == "" || accA != accB {
		return false
	}
	return tokenRefreshToken(a) == tokenRefreshToken(b)
}

func shouldHarvestToken(existingToken, candidateToken string) bool {
	if strings.TrimSpace(candidateToken) == "" {
		return false
	}
	candInner := tokenObject(decodeToken(candidateToken))
	if candInner == nil || strings.TrimSpace(getString(candInner, "access_token")) == "" {
		return false
	}
	if strings.TrimSpace(existingToken) == "" {
		return true
	}
	if hashToken(existingToken) == hashToken(candidateToken) || tokensMatchCredential(existingToken, candidateToken) {
		return false
	}
	existInner := tokenObject(decodeToken(existingToken))
	if existInner == nil {
		return true
	}
	existExp, existOK := tokenExpiry(existInner)
	candExp, candOK := tokenExpiry(candInner)
	if existOK && candOK && candExp.Before(existExp) {
		return false
	}
	return true
}

// canSafelyHarvestToken validates that candidateToken is a non-corrupted OAuth
// credential belonging to ownerEmail before reconcileActiveSessionLoaded
// overwrites ownerAcc's vault entry. It requires:
//  1. valid decoded payload with non-empty access_token,
//  2. tokenMatchesEmail(candidateToken, ownerEmail),
//  3. matching refresh_token against existingToken OR a non-empty verified
//     email claim equal to ownerEmail, and
//  4. freshness approval from shouldHarvestToken.
func canSafelyHarvestToken(ownerEmail, existingToken, candidateToken string) bool {
	ownerEmail = normalizeEmail(ownerEmail)
	if ownerEmail == "" || strings.TrimSpace(candidateToken) == "" {
		return false
	}
	decoded := decodeToken(candidateToken)
	if decoded == nil {
		return false
	}
	inner := tokenObject(decoded)
	if inner == nil || strings.TrimSpace(getString(inner, "access_token")) == "" {
		return false
	}
	if !tokenMatchesEmail(candidateToken, ownerEmail) {
		return false
	}
	candRefresh := tokenRefreshToken(candidateToken)
	storedRefresh := tokenRefreshToken(existingToken)
	refreshMatches := storedRefresh != "" && candRefresh != "" && candRefresh == storedRefresh
	verifiedClaim := extractEmailHint(candidateToken)
	emailVerified := verifiedClaim != "" && verifiedClaim == ownerEmail
	if !refreshMatches && !emailVerified {
		return false
	}
	return shouldHarvestToken(existingToken, candidateToken)
}

// tokenRefreshBelongsToOtherAccount rejects mixed/poisoned blobs whose
// refresh_token belongs to a different saved account than ownerEmail.
func tokenRefreshBelongsToOtherAccount(ctx context.Context, accounts *Accounts, vault AccountVault, ownerEmail, candidateToken string) bool {
	candRefresh := tokenRefreshToken(candidateToken)
	if candRefresh == "" || accounts == nil {
		return false
	}
	candHash := hashToken(candRefresh)
	ownerEmail = normalizeEmail(ownerEmail)
	for _, email := range accounts.Order {
		if strings.EqualFold(normalizeEmail(email), ownerEmail) {
			continue
		}
		acc := accounts.ByEmail[email]
		if h := strings.TrimSpace(getString(acc, "refresh_hash")); h != "" {
			if h == candHash {
				return true
			}
			continue
		}
		stored, err := accountToken(ctx, acc, vault)
		if err == nil && stored != "" && tokenRefreshToken(stored) == candRefresh {
			return true
		}
	}
	return false
}

// tokenMatchesAccountMetadata reports whether token matches the saved
// account hashes (handling pretty-printed vs compact credential encodings
// without reading from the vault).
func tokenMatchesAccountMetadata(acc Account, token string) bool {
	if acc == nil || token == "" {
		return false
	}
	if storedHash := strings.TrimSpace(getString(acc, "token_hash")); storedHash != "" && storedHash == hashToken(token) {
		return true
	}
	storedAccess := strings.TrimSpace(getString(acc, "access_hash"))
	storedRefresh := strings.TrimSpace(getString(acc, "refresh_hash"))
	if storedAccess == "" || storedRefresh == "" {
		return false
	}
	return hashToken(tokenAccessToken(token)) == storedAccess &&
		hashToken(tokenRefreshToken(token)) == storedRefresh
}

// reconcileActiveSession keeps the file-backed Antigravity OAuth session aligned
// with the account selected in agy-swap while harvesting in-place token
// refreshes written by running agy processes.
func (a *Application) reconcileActiveSession(ctx context.Context) {
	_ = a.reconcileActiveSessionLoaded(ctx)
}

// reconcileActiveSessionLoaded performs active session reconciliation and
// returns the already-loaded *Accounts snapshot when available so CLI callers
// can reuse it without a duplicate Store.Load.
func (a *Application) reconcileActiveSessionLoaded(ctx context.Context) *Accounts {
	if a == nil || a.credentials == nil || a.store == nil || shouldSkipSyncForEnv() {
		return nil
	}
	if hasLiveLoginInProgress(a.paths) {
		return nil
	}
	// Run passive MCP OAuth token integrity check/snapshot strictly outside
	// SessionLock (LIFO defer runs after lock.Close()) so .mcp-oauth-guard.lock
	// remains a leaf lock across all commands.
	defer func() {
		_, _ = SnapshotOrRestoreMCPOAuthTokens(a.paths, false)
	}()
	lock, err := tryAcquireFileLock(a.paths.SessionLock)
	if err != nil {
		return nil
	}
	defer func() { _ = lock.Close() }()

	a.credentials.ensureKeyringBypassMarker()
	var settings AppSettings
	hasSettings := false
	if loaded, loadErr := a.loadSettings(); loadErr == nil {
		settings = loaded
		hasSettings = true
		a.applyQuotaSettings(settings)
		syncAutoSwapMarker(a.paths.ConfigDir, settings.AutoSwap.Enabled)
	}
	a.ensureAgyLauncherGuardLockedWithSettings(settings, hasSettings)

	surfacePaths := a.credentials.oauthTokenPaths()
	surfaceTokens := make([]string, len(surfacePaths))
	diskTokens := make([]string, 0, len(surfacePaths))
	for i, p := range surfacePaths {
		if tok := readOAuthTokenFromFile(p); tok != "" {
			surfaceTokens[i] = tok
			diskTokens = append(diskTokens, tok)
		}
	}
	if len(diskTokens) == 0 {
		// No session file is left: the user signed out. Do not sign them back in.
		return nil
	}
	accounts, err := a.store.Load(false)
	if err != nil || accounts.Len() == 0 {
		return accounts
	}

	var matchedOwners []string
	unsavedSession := false
	metadataUpdated := false
	for _, diskToken := range diskTokens {
		ownerEmail := matchAccountByToken(ctx, accounts, a.vault, diskToken)
		if ownerEmail == "" {
			if hasOAuthSession(diskToken) {
				unsavedSession = true
			}
			continue
		}
		matchedOwners = append(matchedOwners, ownerEmail)
		if ownerAcc, ok := accounts.Get(ownerEmail); ok {
			if !tokenMatchesAccountMetadata(ownerAcc, diskToken) {
				storedOwnerToken, _ := a.accountToken(ctx, ownerAcc)
				switch {
				case canSafelyHarvestToken(ownerEmail, storedOwnerToken, diskToken) &&
					!tokenRefreshBelongsToOtherAccount(ctx, accounts, a.vault, ownerEmail, diskToken):
					prevFields := captureSecretFields(ownerAcc)
					prevRef := getString(ownerAcc, "secret_ref")
					prevTokenStatus := getString(ownerAcc, "token_status")
					oldRef, stored := a.saveAccountSecret(ctx, ownerAcc, diskToken)
					if a.vault != nil && !stored {
						continue
					}
					clearAccountReauthRequiredOnAccount(ownerAcc)
					accounts.Set(ownerEmail, ownerAcc)
					if saveErr := a.store.Save(accounts); saveErr != nil {
						newRef := getString(ownerAcc, "secret_ref")
						restoreSecretFields(ownerAcc, prevFields)
						if prevTokenStatus != "" {
							ownerAcc["token_status"] = prevTokenStatus
						}
						accounts.Set(ownerEmail, ownerAcc)
						if stored && a.vault != nil {
							if prevRef != "" && prevRef == newRef && storedOwnerToken != "" {
								_ = a.vault.Set(ctx, prevRef, storedOwnerToken)
							} else if newRef != "" && newRef != prevRef {
								a.deleteReplacedSecrets(ctx, []string{newRef})
							}
						}
					} else if stored && oldRef != "" {
						a.deleteReplacedSecrets(ctx, []string{oldRef})
					}
				case storedOwnerToken != "" && getString(ownerAcc, "secret_ref") != "" && getString(ownerAcc, "access_hash") == "" && tokensMatchCredential(storedOwnerToken, diskToken):
					rememberTokenExpiry(ownerAcc, storedOwnerToken)
					metadataUpdated = true
				}
			}
		}
	}
	if !unsavedSession && !a.credentials.useFileSessionStore() {
		if secure := a.credentials.readSecureSession(ctx); hasOAuthSession(secure) && matchAccountByToken(ctx, accounts, a.vault, secure) == "" {
			unsavedSession = true
		}
	}
	if unsavedSession {
		// A sign-in for an account agy-swap has not saved (for example in the
		// IDE). Leave every surface alone so that token is not lost;
		// `agy-swap add` offers to save it.
		return accounts
	}
	if metadataUpdated {
		_ = a.store.Save(accounts)
	}

	storedActive := a.credentials.StoredActiveEmail()
	intendedEmail := storedActive
	if intendedEmail == "" && len(matchedOwners) > 0 {
		intendedEmail = matchedOwners[0]
	}
	if intendedEmail == "" {
		return accounts
	}
	intendedAcc, ok := accounts.Get(intendedEmail)
	if !ok {
		return accounts
	}
	if strings.EqualFold(storedActive, intendedEmail) && len(surfacePaths) > 0 {
		allMatch := true
		for _, tok := range surfaceTokens {
			if !tokenMatchesAccountMetadata(intendedAcc, tok) {
				allMatch = false
				break
			}
		}
		if allMatch {
			return accounts
		}
	}
	intendedToken, err := a.accountToken(ctx, intendedAcc)
	if err != nil || intendedToken == "" {
		return accounts
	}
	needsSync := !strings.EqualFold(storedActive, intendedEmail)
	if !needsSync {
		for _, tok := range surfaceTokens {
			if !tokensMatchCredential(tok, intendedToken) {
				needsSync = true
				break
			}
		}
	}
	if needsSync {
		if a.credentials.writeOAuthFiles(intendedToken, intendedEmail) {
			a.syncAccountLocalIdentityLocked(intendedEmail)
		}
		a.credentials.ensureKeyringBypassMarker()
		if a.credentials.shouldMirrorOSKeyring() {
			_ = a.credentials.Set(ctx, intendedToken)
		}
	}
	return accounts
}

func isNativeExecutable(data []byte) bool {
	if len(data) < 4 {
		return false
	}
	// ELF magic
	if bytes.Equal(data[:4], []byte{0x7f, 'E', 'L', 'F'}) {
		return true
	}
	// Mach-O 32/64/Universal magics
	switch {
	case bytes.Equal(data[:4], []byte{0xfe, 0xed, 0xfa, 0xce}),
		bytes.Equal(data[:4], []byte{0xce, 0xfa, 0xed, 0xfe}),
		bytes.Equal(data[:4], []byte{0xfe, 0xed, 0xfa, 0xcf}),
		bytes.Equal(data[:4], []byte{0xcf, 0xfa, 0xed, 0xfe}),
		bytes.Equal(data[:4], []byte{0xca, 0xfe, 0xba, 0xbe}),
		bytes.Equal(data[:4], []byte{0xbe, 0xba, 0xfe, 0xca}):
		return true
	}
	return false
}

func moveOrCopyExecutable(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err == nil {
		_ = os.Chmod(dst, 0o755)
		return nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".agy-swap-bin-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	_ = os.Chmod(dst, 0o755)
	_ = os.Remove(src)
	return nil
}

func shellQuoteDouble(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`")
	return `"` + replacer.Replace(value) + `"`
}

// buildAgyLauncherScriptForPaths returns the session-guard wrapper. For the
// IDE's --hub service it restarts the hub only when reloadMarker changed while
// the hub ran (agy-swap rewrites it right before it stops hubs after a switch),
// and gives up after ten restarts within ten seconds.
func buildAgyLauncherScriptForPaths(realCommand, preferredSwapCommand, reloadMarker string, skipPermsByDefault bool) string {
	return buildAgyLauncherScriptForPathsWithAutoSwap(realCommand, preferredSwapCommand, reloadMarker, "", skipPermsByDefault)
}

// buildAgyLauncherScriptForPathsWithAutoSwap builds the session-guard wrapper
// with optional transparent auto-swap delegation when autoSwapMarker exists or
// AGY_SWAP_AUTO=1 is set.
func buildAgyLauncherScriptForPathsWithAutoSwap(realCommand, preferredSwapCommand, reloadMarker, autoSwapMarker string, skipPermsByDefault bool) string {
	realExpr := `"$HOME/.local/libexec/agy"`
	if strings.TrimSpace(realCommand) != "" {
		realExpr = shellQuoteDouble(realCommand)
	}
	swapExpr := `"$HOME/.local/bin/agy-swap"`
	if strings.TrimSpace(preferredSwapCommand) != "" {
		swapExpr = shellQuoteDouble(preferredSwapCommand)
	}
	markerExpr := `""`
	if strings.TrimSpace(reloadMarker) != "" {
		markerExpr = shellQuoteDouble(reloadMarker)
	}
	autoMarkerExpr := `""`
	if strings.TrimSpace(autoSwapMarker) != "" {
		autoMarkerExpr = shellQuoteDouble(autoSwapMarker)
	}
	skipPermsCase := ""
	skipPermsInit := ""
	autoExecBlock := `    exec "$swap_command" run --auto-swap -- "$@"`
	execBlock := `"$real_command" "$@"`
	if skipPermsByDefault {
		skipPermsInit = "\nhas_skip_perms=0"
		skipPermsCase = `
    --dangerously-skip-permissions)
      has_skip_perms=1
      continue
      ;;`
		autoExecBlock = `    if [ "${AGY_NORMAL_MODE:-0}" != "1" ] && [ "$has_skip_perms" -eq 0 ]; then
      exec "$swap_command" run --auto-swap -- --dangerously-skip-permissions "$@"
    fi
    exec "$swap_command" run --auto-swap -- "$@"`
		execBlock = `if [ "$is_subcmd" -eq 1 ] || [ "${AGY_NORMAL_MODE:-0}" = "1" ] || [ "$has_skip_perms" -eq 1 ]; then
  "$real_command" "$@"
else
  "$real_command" --dangerously-skip-permissions "$@"
fi`
	}
	return `#!/bin/sh
# Managed by agy-swap session guard
real_command=` + realExpr + `
case "${1:-}" in
  --version|-v|--help|-h)
    exec "$real_command" "$@"
    ;;
esac
swap_command=` + swapExpr + `
reload_marker=` + markerExpr + `
auto_swap_marker=` + autoMarkerExpr + `
if [ ! -x "$swap_command" ]; then
  for candidate in "$HOME/.local/bin/agy-swap" /opt/homebrew/bin/agy-swap /usr/local/bin/agy-swap "$HOME/go/bin/agy-swap"; do
    if [ -x "$candidate" ]; then
      swap_command="$candidate"
      break
    fi
  done
fi
if [ ! -x "$swap_command" ]; then
  swap_command="$(command -v agy-swap 2>/dev/null || true)"
fi
is_hub=0` + skipPermsInit + `
is_subcmd=0
is_meta=0
expect_val=0
checked_pos=0
for arg in "$@"; do
  if [ "$arg" = "--" ]; then
    break
  fi
  if [ "$expect_val" -eq 1 ]; then
    expect_val=0
    continue
  fi
  if [ "$arg" = "--hub" ]; then
    is_hub=1
    break
  fi
  case "$arg" in
    --help|-h|--version|-v)
      is_meta=1
      break
      ;;` + skipPermsCase + `
    --add-dir|--agent|--conversation|--effort|--input-format|--json-schema|--log-file|--mode|--model|--output-format|--print|-p|--prompt|--print-timeout|--project|--prompt-interactive|-i|--resume|-r|--settings)
      expect_val=1
      continue
      ;;
    -*)
      continue
      ;;
    *)
      if [ "$checked_pos" -eq 0 ]; then
        checked_pos=1
        case "$arg" in
          acp|agent|agents|auth|changelog|config|conversations|help|install|login|logout|mcp|mic-serve|models|plugin|plugins|remote-control|update|usage)
            is_subcmd=1
            ;;
        esac
      fi
      ;;
  esac
done
if [ "$is_meta" -eq 1 ]; then
  exec "$real_command" "$@"
fi
if [ -n "${AGY_SWAP_SUPERVISOR_PID:-}" ]; then
  sup_pid_ok=0
  case "$AGY_SWAP_SUPERVISOR_PID" in
    ''|*[!0-9]*)
      ;;
    *)
      if kill -0 "$AGY_SWAP_SUPERVISOR_PID" 2>/dev/null; then
        cur_pid="$$"
        hop=0
        while [ "$hop" -lt 16 ] && [ -n "$cur_pid" ] && [ "$cur_pid" -gt 1 ] 2>/dev/null; do
          if [ "$cur_pid" = "$AGY_SWAP_SUPERVISOR_PID" ]; then
            sup_pid_ok=1
            break
          fi
          next_pid="$(ps -o ppid= -p "$cur_pid" 2>/dev/null | tr -d '[:space:]')"
          if [ -z "$next_pid" ] || [ "$next_pid" = "$cur_pid" ]; then
            break
          fi
          cur_pid="$next_pid"
          hop=$((hop + 1))
        done
      fi
      ;;
  esac
  if [ "$sup_pid_ok" -eq 0 ]; then
    unset AGY_SWAP_SUPERVISED AGY_SWAP_SUPERVISOR_PID AGY_SWAP_SKIP_SYNC
  fi
fi
if [ "${AGY_SWAP_SUPERVISED:-0}" != "1" ] && [ "${AGY_SWAP_NO_AUTO:-0}" != "1" ] && [ "$is_hub" -eq 0 ] && [ "$is_subcmd" -eq 0 ] && [ -n "$swap_command" ] && [ -x "$swap_command" ]; then
  if [ "${AGY_SWAP_AUTO:-0}" = "1" ] || { [ -n "$auto_swap_marker" ] && [ -f "$auto_swap_marker" ]; }; then
` + autoExecBlock + `
  fi
fi
if [ "${AGY_SWAP_SKIP_SYNC:-0}" != "1" ] && [ -n "$swap_command" ] && [ -x "$swap_command" ]; then
  "$swap_command" --sync-session >/dev/null 2>&1 || true
fi
export AGY_CLI_FORCE_FILE_TOKEN_STORAGE="${AGY_CLI_FORCE_FILE_TOKEN_STORAGE:-1}"
if [ "$is_hub" -eq 1 ]; then
  stopping=0
  hub_pid=""
  window_start="$(date +%s)"
  window_restarts=0
  trap 'stopping=1; if [ -n "$hub_pid" ]; then kill -TERM "$hub_pid" 2>/dev/null || true; wait "$hub_pid" 2>/dev/null || true; fi; exit 0' TERM INT HUP
  while [ "$stopping" -eq 0 ]; do
    marker_before="$(cat "$reload_marker" 2>/dev/null || true)"
    "$real_command" "$@" &
    hub_pid=$!
    wait "$hub_pid"
    status=$?
    hub_pid=""
    if [ "$stopping" -ne 0 ]; then
      exit 0
    fi
    marker_after="$(cat "$reload_marker" 2>/dev/null || true)"
    if [ -z "$reload_marker" ] || [ "$marker_after" = "$marker_before" ]; then
      exit "$status"
    fi
    now="$(date +%s)"
    if [ $((now - window_start)) -ge 10 ]; then
      window_start="$now"
      window_restarts=0
    fi
    window_restarts=$((window_restarts + 1))
    if [ "$window_restarts" -ge 10 ]; then
      exit "$status"
    fi
    sleep 0.1
    if [ "${AGY_SWAP_SKIP_SYNC:-0}" != "1" ] && [ -n "$swap_command" ] && [ -x "$swap_command" ]; then
      "$swap_command" --sync-session >/dev/null 2>&1 || true
    fi
  done
  exit 0
fi
` + execBlock + `
status=$?
if [ "${AGY_SWAP_SKIP_SYNC:-0}" != "1" ] && [ -n "$swap_command" ] && [ -x "$swap_command" ]; then
  "$swap_command" --sync-session >/dev/null 2>&1 || true
fi
exit "$status"
`
}

func currentSwapExecutable() string {
	self, err := os.Executable()
	if err != nil || strings.TrimSpace(self) == "" {
		return ""
	}
	base := strings.ToLower(filepath.Base(self))
	if strings.Contains(base, ".test") || strings.Contains(self, os.TempDir()) {
		return ""
	}
	return self
}

// syncAgyBinarySidecar updates Antigravity IDE's agy.version.json sidecar (when
// present next to agyBin) so doesSidecarMatchStats sees the wrapper's size,
// mtimeMs, and ino=0 while preserving the cached version and sha512.
func syncAgyBinarySidecar(agyBin string) {
	sidecarPath := strings.TrimSpace(agyBin) + ".version.json"
	if sidecarPath == ".version.json" {
		return
	}
	raw, err := os.ReadFile(sidecarPath)
	if err != nil || len(raw) == 0 {
		return
	}
	var sidecar map[string]any
	if json.Unmarshal(raw, &sidecar) != nil || sidecar == nil {
		return
	}
	info, err := os.Stat(agyBin)
	if err != nil || info.IsDir() {
		return
	}
	wantSize := info.Size()
	wantMtime := info.ModTime().UnixMilli()
	gotSize, sizeOK := sidecar["size"].(float64)
	gotMtime, mtimeOK := sidecar["mtimeMs"].(float64)
	gotIno, inoOK := sidecar["ino"].(float64)
	if sizeOK && int64(gotSize) == wantSize && mtimeOK && int64(gotMtime) == wantMtime && inoOK && int64(gotIno) == 0 {
		return
	}
	sidecar["size"] = wantSize
	sidecar["mtimeMs"] = wantMtime
	sidecar["ino"] = 0
	_ = atomicWriteJSON(sidecarPath, sidecar)
}

func readHeaderBytes(path string, maxBytes int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, maxBytes)
	n, err := f.Read(buf)
	if err != nil && err != io.EOF {
		return nil, err
	}
	return buf[:n], nil
}

func extractWrapperRealCommand(text string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "real_command=") {
			continue
		}
		val := strings.TrimSpace(strings.TrimPrefix(line, "real_command="))
		val = strings.TrimSuffix(strings.TrimPrefix(val, `"`), `"`)
		unquoted := strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\$`, `$`, "\\`", "`").Replace(val)
		if unquoted == "$HOME/.local/libexec/agy" {
			return ""
		}
		return unquoted
	}
	return ""
}

var writeLauncherWrapper = writeExecutableAtomically

func (a *Application) ensureAgyLauncherGuardForPath(agyBin string) {
	if a == nil || runtime.GOOS == "windows" || strings.TrimSpace(agyBin) == "" {
		return
	}
	if lockPath := strings.TrimSpace(a.paths.SessionLock); lockPath != "" {
		lock, err := tryAcquireFileLock(lockPath)
		if err != nil {
			return
		}
		defer func() { _ = lock.Close() }()
	}
	a.ensureAgyLauncherGuardForPathLocked(agyBin)
}

func isSafeLauncherPath(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	for i := 0; i < len(path); i++ {
		if path[i] < 0x20 || path[i] == 0x7f {
			return false
		}
	}
	return true
}

func (a *Application) ensureAgyLauncherGuardForPathLocked(agyBin string) {
	if a == nil || runtime.GOOS == "windows" || !isSafeLauncherPath(agyBin) {
		return
	}
	baseName := strings.ToLower(filepath.Base(agyBin))
	if strings.Contains(baseName, ".test") {
		return
	}
	lstat, err := os.Lstat(agyBin)
	if err != nil {
		return
	}
	home := strings.TrimSpace(a.paths.Home)
	defaultBin := ""
	defaultLibexec := ""
	if home != "" {
		defaultBin = filepath.Join(home, ".local", "bin", "agy")
		defaultLibexec = filepath.Join(home, ".local", "libexec", "agy")
	}
	preferredSwap := currentSwapExecutable()

	// If agyBin is a symlink to a native binary elsewhere, resolve the real target
	// and replace the symlink with a wrapper pointing directly to the resolved binary
	// so relative symlinks are never broken by moving them across directories.
	if lstat.Mode()&os.ModeSymlink != 0 {
		resolved, evalErr := filepath.EvalSymlinks(agyBin)
		if evalErr != nil || !isSafeLauncherPath(resolved) || filepath.Clean(resolved) == filepath.Clean(agyBin) {
			return
		}
		resolvedStat, statErr := os.Stat(resolved)
		if statErr != nil || !resolvedStat.Mode().IsRegular() {
			return
		}
		targetData, readErr := readHeaderBytes(resolved, 8192)
		if readErr != nil || len(targetData) == 0 {
			return
		}
		if !isNativeExecutable(targetData) {
			if strings.HasPrefix(string(targetData), "#!") {
				a.ensureAgyLauncherGuardForPathLocked(resolved)
			}
			return
		}
		autoMarker := autoSwapMarkerPath(a.paths.ConfigDir)
		script := buildAgyLauncherScriptForPathsWithAutoSwap(resolved, preferredSwap, a.credentials.hubReloadMarkerPath(), autoMarker, false)
		if writeLauncherWrapper(agyBin, []byte(script)) == nil {
			syncAgyBinarySidecar(agyBin)
		}
		return
	}
	if !lstat.Mode().IsRegular() {
		return
	}

	data, err := readHeaderBytes(agyBin, 8192)
	if err != nil || len(data) == 0 {
		return
	}

	libexecBin := defaultLibexec
	realRef := ""
	if filepath.Clean(agyBin) != filepath.Clean(defaultBin) || libexecBin == "" {
		libexecBin = filepath.Join(filepath.Dir(agyBin), ".agy.real")
		realRef = libexecBin
	}
	autoMarker := autoSwapMarkerPath(a.paths.ConfigDir)

	if isNativeExecutable(data) {
		if err := moveOrCopyExecutable(agyBin, libexecBin); err != nil {
			return
		}
		script := buildAgyLauncherScriptForPathsWithAutoSwap(realRef, preferredSwap, a.credentials.hubReloadMarkerPath(), autoMarker, false)
		if err := writeLauncherWrapper(agyBin, []byte(script)); err != nil {
			_ = moveOrCopyExecutable(libexecBin, agyBin)
			return
		}
		syncAgyBinarySidecar(agyBin)
		return
	}

	text := string(data)
	if !strings.HasPrefix(text, "#!") || (!strings.Contains(text, ".local/libexec/agy") && !strings.Contains(text, "Managed by agy-swap session guard")) {
		return
	}
	if strings.Contains(text, "--sync-session") && strings.Contains(text, "AGY_CLI_FORCE_FILE_TOKEN_STORAGE") && !strings.Contains(text, "WSL_INTEROP") && strings.Contains(text, "hub_pid") && strings.Contains(text, "reload_marker=") && strings.Contains(text, "auto_swap_marker=") && strings.Contains(text, "AGY_SWAP_SUPERVISED") && strings.Contains(text, "AGY_SWAP_SUPERVISOR_PID") && strings.Contains(text, "|usage)") && strings.Contains(text, "conversations") && !strings.Contains(text, "skip_perms_default=") && strings.Contains(text, "is_hub=0") && strings.Contains(text, "is_meta=0") && !strings.Contains(text, "python3 -") {
		syncAgyBinarySidecar(agyBin)
		return
	}
	if existingReal := extractWrapperRealCommand(text); isSafeLauncherPath(existingReal) {
		if realRef == "" {
			realRef = existingReal
		} else if _, statErr := os.Stat(realRef); statErr != nil {
			realRef = existingReal
		}
	}
	skipPerms := (strings.Contains(text, "AGY_NORMAL_MODE") || strings.Contains(text, "--dangerously-skip-permissions")) && !strings.Contains(text, "skip_perms_default=0")
	script := buildAgyLauncherScriptForPathsWithAutoSwap(realRef, preferredSwap, a.credentials.hubReloadMarkerPath(), autoMarker, skipPerms)
	if writeLauncherWrapper(agyBin, []byte(script)) == nil {
		syncAgyBinarySidecar(agyBin)
	}
}

func writeExecutableAtomically(path string, data []byte) error {
	if !isSafeLauncherPath(path) {
		return os.ErrInvalid
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".agy-swap-wrapper-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// ensureAgyLauncherGuard ensures ~/.local/bin/agy, ~/.gemini/bin/agy (used by
// Antigravity IDE), and any configured custom agy path delegate to their
// backing binary and run agy-swap --sync-session before and after each session.
func (a *Application) ensureAgyLauncherGuard() {
	if a == nil || runtime.GOOS == "windows" || strings.TrimSpace(a.paths.Home) == "" {
		return
	}
	if lockPath := strings.TrimSpace(a.paths.SessionLock); lockPath != "" {
		lock, err := tryAcquireFileLock(lockPath)
		if err != nil {
			return
		}
		defer func() { _ = lock.Close() }()
	}
	a.ensureAgyLauncherGuardLocked()
}

func (a *Application) ensureAgyLauncherGuardLocked() {
	var settings AppSettings
	hasSettings := false
	if a != nil && a.store != nil {
		if loaded, err := a.loadSettings(); err == nil {
			settings = loaded
			hasSettings = true
		}
	}
	a.ensureAgyLauncherGuardLockedWithSettings(settings, hasSettings)
}

func (a *Application) ensureAgyLauncherGuardLockedWithSettings(settings AppSettings, hasSettings bool) {
	if a == nil || runtime.GOOS == "windows" || strings.TrimSpace(a.paths.Home) == "" {
		return
	}
	defaultBin := filepath.Join(a.paths.Home, ".local", "bin", "agy")
	ideBin := filepath.Join(a.paths.Home, ".gemini", "bin", "agy")
	a.ensureAgyLauncherGuardForPathLocked(defaultBin)
	a.ensureAgyLauncherGuardForPathLocked(ideBin)

	if envBin := strings.TrimSpace(os.Getenv("AGY_SWAP_AGY_BIN")); isSafeLauncherPath(envBin) &&
		filepath.Clean(envBin) != filepath.Clean(defaultBin) &&
		filepath.Clean(envBin) != filepath.Clean(ideBin) {
		a.ensureAgyLauncherGuardForPathLocked(envBin)
	}
	if hasSettings {
		if target, ok := settings.Targets["agy"]; ok && target.Enabled {
			cmd := strings.TrimSpace(target.Command)
			if isSafeLauncherPath(cmd) && cmd != "agy" && filepath.IsAbs(cmd) &&
				filepath.Clean(cmd) != filepath.Clean(defaultBin) &&
				filepath.Clean(cmd) != filepath.Clean(ideBin) {
				a.ensureAgyLauncherGuardForPathLocked(cmd)
			}
		}
	}
}
