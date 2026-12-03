package app

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPoolWakeAndLoginInProgressSentinels(t *testing.T) {
	paths := testPaths(t)

	// Pool wake stamp must be non-secret JSON and advance on repeated touches.
	touchPoolWake(paths, "account_added")
	raw, err := os.ReadFile(paths.PoolWakePath())
	if err != nil {
		t.Fatalf("read pool wake: %v", err)
	}
	if strings.Contains(string(raw), "@") || strings.Contains(string(raw), "token") {
		t.Fatalf("pool wake stamp must not contain emails or tokens: %q", string(raw))
	}
	var stamp poolWakeStamp
	if err := json.Unmarshal(raw, &stamp); err != nil {
		t.Fatalf("unmarshal pool wake: %v", err)
	}
	if stamp.Event != "account_added" || stamp.TsNs <= 0 {
		t.Fatalf("unexpected pool wake stamp: %+v", stamp)
	}

	// Login-in-progress sentinel tracks live PID and cleans up idempotently.
	if hasLiveLoginInProgress(paths) {
		t.Fatal("expected no live login sentinel initially")
	}
	cleanup := writeLoginInProgress(paths)
	if !hasLiveLoginInProgress(paths) {
		t.Fatal("expected live login sentinel after writeLoginInProgress")
	}
	cleanup()
	cleanup() // idempotent
	if hasLiveLoginInProgress(paths) {
		t.Fatal("expected sentinel cleared after cleanup")
	}

	// Dead PID sentinel must be treated as inactive.
	origAlive := sessionProcessAliveFunc
	t.Cleanup(func() { sessionProcessAliveFunc = origAlive })
	sessionProcessAliveFunc = func(pid int) bool { return pid == 77777 }

	if err := atomicWriteJSON(paths.LoginInProgressPath(), loginInProgressRecord{
		PID:       88888,
		StartedAt: isoTime(time.Now().UTC()),
	}); err != nil {
		t.Fatal(err)
	}
	if hasLiveLoginInProgress(paths) {
		t.Fatal("dead PID sentinel must not report live")
	}

	// Stale sentinel (>5m) must be treated as inactive even if PID is alive (PID reuse guard).
	if err := atomicWriteJSON(paths.LoginInProgressPath(), loginInProgressRecord{
		PID:       77777,
		StartedAt: isoTime(time.Now().UTC().Add(-10 * time.Minute)),
	}); err != nil {
		t.Fatal(err)
	}
	if hasLiveLoginInProgress(paths) {
		t.Fatal("stale login sentinel (>5m) must not report live")
	}
}

func TestSaveTokenAccountDetailProbesBeforeSaveAndEmitsWake(t *testing.T) {
	f := newCLIFixture(t, "existing@example.invalid")
	f.userInfo = "newpro@example.invalid"

	var sawNewOnDiskDuringProbe atomic.Bool
	var modelsFetched atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			// During probe, newpro@example.invalid must NOT be persisted in accounts.json yet.
			if raw, err := os.ReadFile(f.paths.Accounts); err == nil && strings.Contains(string(raw), "newpro@example.invalid") {
				sawNewOnDiskDuringProbe.Store(true)
			}
			fmt.Fprint(w, `{"cloudaicompanionProject":"proj-new","paidTier":{"id":"g1-pro-tier","name":"Google AI Pro"}}`)
		case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
			fmt.Fprint(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-5h","displayName":"5-Hour","window":"5h","remainingFraction":1.0,"resetTime":"2030-01-01T05:00:00Z"}]}]}`)
		case strings.HasSuffix(r.URL.Path, "fetchAvailableModels"):
			modelsFetched.Store(true)
			fmt.Fprint(w, `{"models":{"gemini-2.5-pro":{"quotaInfo":{"remainingFraction":1.0,"resetTime":"2030-01-01T05:00:00Z"}}}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	f.a.http.cloudAPI = server.URL + "/"
	f.a.quota = NewQuotaService(f.a.http, f.a.store)
	f.a.quota.SetVault(f.vault)

	token := tokenBlob(t, "newpro@example.invalid", true, "refresh-newpro", time.Now().Add(time.Hour))
	if code := f.run(token, "add", "--token", "-"); code != 0 {
		t.Fatalf("code=%d out=%s err=%s", code, f.out, f.errOut)
	}
	if sawNewOnDiskDuringProbe.Load() {
		t.Fatal("saveTokenAccountDetail wrote accounts.json BEFORE quota/eligibility probe completed")
	}
	if !modelsFetched.Load() {
		t.Fatal("expected initial probe to fetch model catalog for newly added account")
	}
	if !strings.Contains(f.out.String(), "Pro") {
		t.Fatalf("expected real Pro tier badge printed after probe, got:\n%s", f.out.String())
	}

	accs, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	acc, ok := accs.Get("newpro@example.invalid")
	if !ok {
		t.Fatal("newpro@example.invalid missing from store")
	}
	if getMap(acc["quota_snapshot"]) == nil {
		t.Fatal("expected quota_snapshot hydrated from quota-cache.json immediately after add")
	}
	if _, _, hasCatalog := storedModelCatalog(acc); !hasCatalog {
		t.Fatal("expected model catalog stored in quota_snapshot immediately after add")
	}
	rawWake, err := os.ReadFile(f.paths.PoolWakePath())
	if err != nil {
		t.Fatalf("expected .pool-wake after add: %v", err)
	}
	var stamp poolWakeStamp
	if err := json.Unmarshal(rawWake, &stamp); err != nil || stamp.Event != "account_added" {
		t.Fatalf("unexpected .pool-wake stamp: %q err=%v", string(rawWake), err)
	}
}

type conflictInjectingVault struct {
	inner     AccountVault
	onFirst   func()
	setCalls  int
	triggered bool
}

func (v *conflictInjectingVault) Get(ctx context.Context, ref string) (string, bool) {
	return v.inner.Get(ctx, ref)
}
func (v *conflictInjectingVault) Set(ctx context.Context, ref, secret string) bool {
	v.setCalls++
	ok := v.inner.Set(ctx, ref, secret)
	if !v.triggered && v.onFirst != nil {
		v.triggered = true
		v.onFirst()
	}
	return ok
}
func (v *conflictInjectingVault) Delete(ctx context.Context, ref string) bool {
	return v.inner.Delete(ctx, ref)
}

func TestSaveTokenAccountDetailClearsReauthAndHandlesTransientFailureAndConflict(t *testing.T) {
	f := newCLIFixture(t, "reauth@example.invalid")
	f.userInfo = "reauth@example.invalid"

	// Mark existing account as reauth_required with future backoff_until.
	accs, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	acc := accs.ByEmail["reauth@example.invalid"]
	acc["token_status"] = tokenStatusReauthRequired
	acc["backoff_until"] = isoTime(time.Now().UTC().Add(30 * time.Minute))
	if err := f.a.store.Save(accs); err != nil {
		t.Fatal(err)
	}

	// Simulate transient 500 during ProbeForAdd AND a real errStoreConflict between Load and Save.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":{"message":"transient backend error"}}`)
	}))
	t.Cleanup(server.Close)
	f.a.http.cloudAPI = server.URL + "/"
	f.a.quota = NewQuotaService(f.a.http, f.a.store)
	f.a.quota.SetVault(f.vault)

	vaultWrapper := &conflictInjectingVault{
		inner: f.vault,
		onFirst: func() {
			// Mutate accounts.json AFTER saveTokenAccountDetail loaded it so attempt 0 hits errStoreConflict.
			if other, loadErr := f.a.store.Load(false); loadErr == nil {
				other.ByEmail["reauth@example.invalid"]["note"] = "concurrent-update"
				_ = f.a.store.Save(other)
			}
		},
	}
	f.a.vault = vaultWrapper

	freshTok := tokenBlob(t, "reauth@example.invalid", true, "refresh-fresh", time.Now().Add(time.Hour))
	if code := f.run(freshTok, "add", "--token", "-"); code != 0 {
		t.Fatalf("expected save to succeed despite transient quota 500 and errStoreConflict: code=%d out=%s err=%s", code, f.out, f.errOut)
	}
	if vaultWrapper.setCalls != 1 {
		t.Fatalf("expected conflict retry to reuse vault secret without double-writing, setCalls=%d", vaultWrapper.setCalls)
	}

	reloaded, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	updated, ok := reloaded.Get("reauth@example.invalid")
	if !ok {
		t.Fatal("reauth@example.invalid missing after save")
	}
	if getString(updated, "note") != "concurrent-update" {
		t.Fatalf("expected concurrent update preserved across errStoreConflict retry, got note=%q", getString(updated, "note"))
	}
	if isAccountReauthRequired(updated) {
		t.Fatal("expected reauth_required cleared after verified re-add even when initial quota probe failed transiently")
	}
	if getString(updated, "backoff_until") != "" {
		t.Fatalf("expected stale backoff_until cleared on re-add, got %q", getString(updated, "backoff_until"))
	}
	if !StatFingerprint(f.paths.PoolWakePath()).Exists {
		t.Fatal("expected .pool-wake emitted after saving newly re-authed account")
	}
}

func TestSaveTokenAccountDetailVerifyRequiredDoesNotEmitPoolWake(t *testing.T) {
	f := newCLIFixture(t)
	f.withCloud(t, true)
	f.userInfo = "verifyme@example.invalid"

	token := tokenBlob(t, "verifyme@example.invalid", true, "refresh-verifyme", time.Now().Add(time.Hour))
	if code := f.run(token, "add", "--token", "-"); code != 0 {
		t.Fatalf("code=%d out=%s err=%s", code, f.out, f.errOut)
	}
	accs, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	inelig, ok := accountEligibility(accs.ByEmail["verifyme@example.invalid"])
	if !ok || inelig.Suspended {
		t.Fatalf("expected verify_required eligibility saved atomically, got ok=%v inelig=%+v", ok, inelig)
	}
	if StatFingerprint(f.paths.PoolWakePath()).Exists {
		t.Fatal("verify_required account should not emit .pool-wake")
	}
}

func TestAddLoginFlowPreservesActiveSessionWhenSupervisorLive(t *testing.T) {
	origAlive := sessionProcessAliveFunc
	t.Cleanup(func() { sessionProcessAliveFunc = origAlive })
	sessionProcessAliveFunc = func(pid int) bool { return pid == 424242 || pid == os.Getpid() }

	f := newCLIFixture(t, "active@example.invalid")
	f.userInfo = "fresh@example.invalid"
	f.withCloud(t, false)
	if err := WriteSessionStateFile(f.paths, SessionStateRecord{
		PID:     424242,
		Account: "active@example.invalid",
		State:   "waiting_reset",
	}); err != nil {
		t.Fatal(err)
	}

	activeToken := f.tokens["active@example.invalid"]
	f.backend.token = activeToken
	if !f.a.credentials.writeOAuthFiles(activeToken, "active@example.invalid") {
		t.Fatal("failed to seed active oauth files")
	}
	freshToken := tokenBlob(t, "fresh@example.invalid", true, "refresh-fresh", time.Now().Add(time.Hour))

	var sentinelSeenDuringLogin atomic.Bool
	f.a.loginTimeout = 5 * time.Second
	f.a.loginPollInterval = 10 * time.Millisecond
	f.a.loginCommand = func(ctx context.Context) *exec.Cmd {
		if hasLiveLoginInProgress(f.paths) {
			sentinelSeenDuringLogin.Store(true)
		}
		// Simulate interactive agy writing the newly authenticated token and exiting.
		f.backend.token = freshToken
		_ = f.a.credentials.writeOAuthFiles(freshToken, "")
		return exec.CommandContext(ctx, "true")
	}
	f.a.In = strings.NewReader("\n")
	f.a.lineReader = bufio.NewReader(f.a.In)

	if code := f.a.addLoginFlow(context.Background()); code != 0 {
		t.Fatalf("code=%d out=%s err=%s", code, f.out, f.errOut)
	}
	if !sentinelSeenDuringLogin.Load() {
		t.Fatal("expected .login-in-progress sentinel to be live while loginCommand ran")
	}
	if hasLiveLoginInProgress(f.paths) {
		t.Fatal("expected .login-in-progress sentinel cleaned up after addLoginFlow returned")
	}
	// Disk active session must stay on active@example.invalid (NOT hijacked to fresh@example.invalid).
	if got := f.backend.token; got != activeToken {
		t.Fatalf("expected active session preserved for live supervisor, backend token changed")
	}
	if got := f.a.credentials.StoredActiveEmail(); got != "active@example.invalid" {
		t.Fatalf("StoredActiveEmail() = %q, want active@example.invalid", got)
	}
	// Newly added account must be saved with fresh quota and .pool-wake emitted.
	accs, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	if acc, ok := accs.Get("fresh@example.invalid"); !ok || getMap(acc["quota_snapshot"]) == nil {
		t.Fatalf("expected fresh@example.invalid saved with quota_snapshot, ok=%v acc=%#v", ok, acc)
	}
	if !StatFingerprint(f.paths.PoolWakePath()).Exists {
		t.Fatal("expected .pool-wake emitted so waiting supervisor wakes immediately")
	}
	if !strings.Contains(f.out.String(), "Supervised auto-swap session") {
		t.Fatalf("expected clear notice that supervised sessions were notified, got:\n%s", f.out.String())
	}
}

func TestAddLoginFlowDoesNotStealOrClobberConcurrentSupervisorSwap(t *testing.T) {
	origAlive := sessionProcessAliveFunc
	t.Cleanup(func() { sessionProcessAliveFunc = origAlive })
	sessionProcessAliveFunc = func(pid int) bool { return pid == 424242 || pid == os.Getpid() }

	f := newCLIFixture(t, "active@example.invalid", "peer@example.invalid")
	if err := WriteSessionStateFile(f.paths, SessionStateRecord{
		PID:     424242,
		Account: "active@example.invalid",
		State:   "active",
	}); err != nil {
		t.Fatal(err)
	}
	activeToken := f.tokens["active@example.invalid"]
	f.backend.token = activeToken
	if !f.a.credentials.writeOAuthFiles(activeToken, "active@example.invalid") {
		t.Fatal("failed to seed active oauth files")
	}
	accs, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	peerToken, err := f.a.accountToken(context.Background(), accs.ByEmail["peer@example.invalid"])
	if err != nil || peerToken == "" {
		t.Fatalf("peer token missing: %v", err)
	}

	// Simulate another supervisor auto-swapping to peer@example.invalid while loginCommand runs and exits without user login.
	f.a.loginTimeout = 5 * time.Second
	f.a.loginPollInterval = 10 * time.Millisecond
	f.a.loginCommand = func(ctx context.Context) *exec.Cmd {
		// Peer supervisor swaps disk session and advances runtime-state LastSwapAt/LastSwapEmail.
		f.backend.token = peerToken
		_ = f.a.credentials.writeOAuthFiles(peerToken, "peer@example.invalid")
		st := f.a.loadAutoSwapState()
		st.LastSwapAt = isoTime(time.Now().UTC().Add(time.Second))
		st.LastSwapEmail = "peer@example.invalid"
		f.a.saveAutoSwapState(st)
		return exec.CommandContext(ctx, "false")
	}
	f.a.In = strings.NewReader("\n")
	f.a.lineReader = bufio.NewReader(f.a.In)

	// Login must fail cleanly (NOT steal peer@example.invalid as a new login) AND must NOT clobber peer@example.invalid back to active@example.invalid.
	if code := f.a.addLoginFlow(context.Background()); code == 0 {
		t.Fatalf("expected addLoginFlow to ignore concurrent supervisor swap token and return non-zero, out=%s", f.out)
	}
	if got := f.a.credentials.StoredActiveEmail(); got != "peer@example.invalid" {
		t.Fatalf("restore() clobbered concurrent supervisor swap: StoredActiveEmail()=%q, want peer@example.invalid", got)
	}
	if got := f.backend.token; got != peerToken {
		t.Fatal("restore() clobbered concurrent supervisor swap backend token")
	}
}

func TestAddLoginFlowUnsavedSessionRespectsVerifyAndLiveSupervisor(t *testing.T) {
	t.Run("unsaved VERIFY session is saved without applying", func(t *testing.T) {
		f := newCLIFixture(t, "active@example.invalid")
		f.withCloud(t, true)
		f.userInfo = "verify-ide@example.invalid"

		activeToken := f.tokens["active@example.invalid"]
		f.backend.token = activeToken
		if !f.a.credentials.writeOAuthFiles(activeToken, "active@example.invalid") {
			t.Fatal("failed to seed active oauth files")
		}
		ideToken := tokenBlob(t, "verify-ide@example.invalid", true, "refresh-verify-ide", time.Now().Add(time.Hour))
		raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ideToken, "go-keyring-base64:"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(f.paths.IDEOAuthToken), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.paths.IDEOAuthToken, raw, 0o600); err != nil {
			t.Fatal(err)
		}

		f.a.In = strings.NewReader("y\n")
		f.a.lineReader = bufio.NewReader(f.a.In)
		if code := f.a.addLoginFlow(context.Background()); code != 0 {
			t.Fatalf("code=%d out=%s err=%s", code, f.out, f.errOut)
		}
		if f.backend.token != activeToken {
			t.Fatal("unsaved VERIFY account must NOT overwrite active session")
		}
		if got := f.a.credentials.StoredActiveEmail(); got != "active@example.invalid" {
			t.Fatalf("StoredActiveEmail()=%q, want active@example.invalid", got)
		}
	})

	t.Run("unsaved healthy session keeps active session when supervisor is live", func(t *testing.T) {
		origAlive := sessionProcessAliveFunc
		t.Cleanup(func() { sessionProcessAliveFunc = origAlive })
		sessionProcessAliveFunc = func(pid int) bool { return pid == 515151 }

		f := newCLIFixture(t, "active@example.invalid")
		f.withCloud(t, false)
		f.userInfo = "healthy-ide@example.invalid"
		if err := WriteSessionStateFile(f.paths, SessionStateRecord{
			PID:     515151,
			Account: "active@example.invalid",
			State:   "active",
		}); err != nil {
			t.Fatal(err)
		}

		activeToken := f.tokens["active@example.invalid"]
		f.backend.token = activeToken
		if !f.a.credentials.writeOAuthFiles(activeToken, "active@example.invalid") {
			t.Fatal("failed to seed active oauth files")
		}
		ideToken := tokenBlob(t, "healthy-ide@example.invalid", true, "refresh-healthy-ide", time.Now().Add(time.Hour))
		raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ideToken, "go-keyring-base64:"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(f.paths.IDEOAuthToken), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.paths.IDEOAuthToken, raw, 0o600); err != nil {
			t.Fatal(err)
		}

		f.a.In = strings.NewReader("y\n")
		f.a.lineReader = bufio.NewReader(f.a.In)
		if code := f.a.addLoginFlow(context.Background()); code != 0 {
			t.Fatalf("code=%d out=%s err=%s", code, f.out, f.errOut)
		}
		if f.backend.token != activeToken {
			t.Fatal("live supervisor active session must not be overwritten when saving unsaved IDE session")
		}
		if !StatFingerprint(f.paths.PoolWakePath()).Exists {
			t.Fatal("expected .pool-wake emitted after saving unsaved IDE session")
		}
	})
}

func TestBackupImportLimitClearAndUnprotectEmitPoolWake(t *testing.T) {
	t.Run("limit clear emits pool wake", func(t *testing.T) {
		f := newCLIFixture(t, "a@example.invalid")
		if code := f.run("", "limit", "set", "a@example.invalid", "30m"); code != 0 {
			t.Fatalf("limit set failed: %d %s", code, f.errOut)
		}
		if StatFingerprint(f.paths.PoolWakePath()).Exists {
			t.Fatal("limit set should not emit .pool-wake")
		}
		if code := f.run("", "limit", "clear", "a@example.invalid"); code != 0 {
			t.Fatalf("limit clear failed: %d %s", code, f.errOut)
		}
		raw, err := os.ReadFile(f.paths.PoolWakePath())
		if err != nil || !strings.Contains(string(raw), `"limit_cleared"`) {
			t.Fatalf("expected limit_cleared wake stamp, err=%v raw=%q", err, string(raw))
		}
	})

	t.Run("account unprotect emits pool wake while protect does not", func(t *testing.T) {
		f := newCLIFixture(t, "a@example.invalid")
		if code := f.run("", "account", "protect", "a@example.invalid"); code != 0 {
			t.Fatalf("protect failed: %d %s", code, f.errOut)
		}
		if StatFingerprint(f.paths.PoolWakePath()).Exists {
			t.Fatal("account protect should not emit .pool-wake")
		}
		if code := f.run("", "account", "unprotect", "a@example.invalid"); code != 0 {
			t.Fatalf("unprotect failed: %d %s", code, f.errOut)
		}
		raw, err := os.ReadFile(f.paths.PoolWakePath())
		if err != nil || !strings.Contains(string(raw), `"account_unprotected"`) {
			t.Fatalf("expected account_unprotected wake stamp, err=%v raw=%q", err, string(raw))
		}
	})

	t.Run("backup import emits pool wake", func(t *testing.T) {
		src := newCLIFixture(t, "imported@example.invalid")
		backupPath := filepath.Join(t.TempDir(), "backup.json")
		if code := src.run("", "backup", "export", backupPath); code != 0 {
			t.Fatalf("backup export failed: %d %s", code, src.errOut)
		}
		dst := newCLIFixture(t, "existing@example.invalid")
		if _, _, err := dst.a.importBackup(context.Background(), backupPath, "", true); err != nil {
			t.Fatalf("importBackup failed: %v", err)
		}
		raw, err := os.ReadFile(dst.paths.PoolWakePath())
		if err != nil || !strings.Contains(string(raw), `"backup_imported"`) {
			t.Fatalf("expected backup_imported wake stamp, err=%v raw=%q", err, string(raw))
		}
	})
}
