package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// cliFixture drives Application.Run end to end with isolated paths, a fake
// credential store and a local Google stand-in; no network or real accounts.
type cliFixture struct {
	a        *Application
	out      *bytes.Buffer
	errOut   *bytes.Buffer
	backend  *fakeCredentialBackend
	vault    fakeAccountVault
	paths    Paths
	tokens   map[string]string
	userInfo string
}

func newCLIFixture(t *testing.T, emails ...string) *cliFixture {
	t.Helper()
	f := &cliFixture{paths: testPaths(t), tokens: map[string]string{}, vault: fakeAccountVault{}, backend: &fakeCredentialBackend{}, out: &bytes.Buffer{}, errOut: &bytes.Buffer{}}
	store := NewStore(f.paths)
	accounts := NewAccounts()
	for _, email := range emails {
		f.tokens[email] = tokenBlob(t, email, true, "refresh-"+email, time.Now().Add(time.Hour))
		accounts.Set(email, newAccount(email, strings.Split(email, "@")[0], f.tokens[email]))
	}
	if err := store.Save(accounts); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"email":%q,"name":"Google User","verified_email":true}`, f.userInfo)
	}))
	t.Cleanup(server.Close)
	httpService := NewHTTPService(io.Discard)
	httpService.userInfoURL = server.URL
	credentials := NewCredentials(f.paths)
	credentials.backend = f.backend
	f.a = &Application{Version: "2.11.6", Out: f.out, Err: f.errOut, paths: f.paths, store: store, credentials: credentials, vault: f.vault, http: httpService, p: makePalette(false)}
	return f
}

func (f *cliFixture) run(stdin string, args ...string) int {
	f.out.Reset()
	f.errOut.Reset()
	f.a.In = strings.NewReader(stdin)
	f.a.lineReader = nil
	return f.a.Run(context.Background(), args)
}

func (f *cliFixture) savedEmails(t *testing.T) []string {
	t.Helper()
	accounts, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	return accounts.Order
}

func TestCLISwitchResolvesIndexEmailAndAlias(t *testing.T) {
	f := newCLIFixture(t, "alpha@example.com", "beta@example.com")
	for _, tc := range []struct{ target, email string }{
		{"2", "beta@example.com"},
		{"alpha@example.com", "alpha@example.com"},
	} {
		if code := f.run("", "switch", tc.target); code != 0 {
			t.Fatalf("switch %s: code %d, err %s", tc.target, code, f.errOut)
		}
		if f.backend.token != f.tokens[tc.email] || !strings.Contains(f.out.String(), "Successfully switched to "+tc.email) {
			t.Fatalf("switch %s did not activate %s: %s", tc.target, tc.email, f.out)
		}
	}
	if code := f.run("", "alias", "set", "work", "beta@example.com"); code != 0 {
		t.Fatalf("alias set: %s", f.errOut)
	}
	if code := f.run("", "switch", "work"); code != 0 || f.backend.token != f.tokens["beta@example.com"] {
		t.Fatalf("switch by alias: code %d, err %s", code, f.errOut)
	}
	history, err := os.ReadFile(f.paths.History)
	if err != nil || strings.Count(string(history), `"switch"`) != 3 {
		t.Fatalf("switches not recorded in history: %v\n%s", err, history)
	}
}

func TestCLISwitchRejectsBadTargetsWithoutTouchingTheSession(t *testing.T) {
	f := newCLIFixture(t, "alpha@example.com", "beta@example.com")
	for _, args := range [][]string{{"switch", "9"}, {"switch", "nobody@example.com"}, {"switch"}} {
		if code := f.run("", args...); code != 1 {
			t.Fatalf("%v: code %d", args, code)
		}
	}
	if f.backend.sets != 0 {
		t.Fatalf("rejected switch wrote the session %d times", f.backend.sets)
	}
	if code := f.run("", "switch", "9"); code != 1 || !strings.Contains(f.errOut.String(), "Account '9' not found") {
		t.Fatalf("unknown target message: %s", f.errOut)
	}
	if code := f.run("", "switch"); code != 1 || !strings.Contains(f.errOut.String(), "Interactive mode requires TTY") {
		t.Fatalf("missing target without TTY: %s", f.errOut)
	}
	empty := newCLIFixture(t)
	if code := empty.run("", "switch", "1"); code != 1 || !strings.Contains(empty.out.String(), "No accounts found") {
		t.Fatalf("empty store: code %d, out %s", code, empty.out)
	}
}

func TestCLISwitchFailureKeepsThePreviousSession(t *testing.T) {
	f := newCLIFixture(t, "alpha@example.com", "beta@example.com")
	if code := f.run("", "switch", "1"); code != 0 {
		t.Fatalf("initial switch: %s", f.errOut)
	}
	before, err := os.ReadFile(f.paths.OAuthToken)
	if err != nil {
		t.Fatal(err)
	}
	f.backend.failSet = true
	if code := f.run("", "switch", "2"); code != 1 || !strings.Contains(f.errOut.String(), "Failed to switch account") {
		t.Fatalf("failed write reported code %d: %s", code, f.errOut)
	}
	after, err := os.ReadFile(f.paths.OAuthToken)
	if err != nil || !bytes.Equal(before, after) || f.backend.token != f.tokens["alpha@example.com"] {
		t.Fatalf("previous session not preserved (err %v)", err)
	}
}

func TestCLIRemoveRequiresConfirmationAndDeletesTheVaultSecret(t *testing.T) {
	f := newCLIFixture(t, "alpha@example.com", "beta@example.com")
	accounts, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	beta := accounts.ByEmail["beta@example.com"]
	ref := accountSecretRef("beta@example.com")
	f.vault[ref] = f.tokens["beta@example.com"]
	beta["secret_ref"] = ref
	delete(beta, "token_data")
	if err := f.a.store.Save(accounts); err != nil {
		t.Fatal(err)
	}
	if code := f.run("n\n", "remove", "2"); code != 0 || len(f.savedEmails(t)) != 2 {
		t.Fatalf("declined removal changed accounts: code %d", code)
	}
	if code := f.run("y\n", "remove", "2"); code != 0 || !strings.Contains(f.out.String(), "Removed account 'beta@example.com'") {
		t.Fatalf("confirmed removal: code %d, out %s", code, f.out)
	}
	if saved := f.savedEmails(t); len(saved) != 1 || saved[0] != "alpha@example.com" {
		t.Fatalf("remaining accounts %v", saved)
	}
	if _, ok := f.vault[ref]; ok {
		t.Fatal("vault secret left behind after removal")
	}
	if code := f.run("y\n", "remove", "nobody@example.com"); code != 1 {
		t.Fatalf("unknown removal target accepted: code %d", code)
	}
}

func TestCLIStatusAndListReportTheActiveSession(t *testing.T) {
	f := newCLIFixture(t, "alpha@example.com", "beta@example.com")
	if code := f.run("", "status"); code != 0 || !strings.Contains(f.out.String(), "Not logged in") {
		t.Fatalf("logged-out status: %s", f.out)
	}
	if code := f.run("", "switch", "2"); code != 0 {
		t.Fatal(f.errOut)
	}
	if code := f.run("", "status"); code != 0 || !strings.Contains(f.out.String(), "Active Account:") || !strings.Contains(f.out.String(), "<beta@example.com>") {
		t.Fatalf("saved active status: %s", f.out)
	}
	if code := f.run("", "list"); code != 0 {
		t.Fatalf("list: %s", f.errOut)
	}
	for _, line := range strings.Split(f.out.String(), "\n") {
		if strings.Contains(line, "<alpha@example.com>") && strings.Contains(line, "(Active)") {
			t.Fatalf("inactive account marked active: %q", line)
		}
		if strings.Contains(line, "[2]") && !strings.Contains(line, "(Active)") {
			t.Fatalf("active account not marked: %q", line)
		}
	}
	// An outside login writes the session files the agy CLI reads first.
	f.userInfo = "gamma@example.com"
	gamma := tokenBlob(t, "gamma@example.com", true, "r", time.Now().Add(time.Hour))
	if !f.a.credentials.writeOAuthFiles(gamma, "gamma@example.com") {
		t.Fatal("could not simulate an outside login")
	}
	f.backend.token = gamma
	if code := f.run("", "status"); code != 0 || !strings.Contains(f.out.String(), "gamma@example.com") || !strings.Contains(f.out.String(), "Unsaved in agy-swap") {
		t.Fatalf("unsaved active status: %s", f.out)
	}
	empty := newCLIFixture(t)
	if code := empty.run("", "list"); code != 0 || !strings.Contains(empty.out.String(), "No accounts added yet") {
		t.Fatalf("empty list: %s", empty.out)
	}
}

func TestCLILogoutClearsEveryActiveCredential(t *testing.T) {
	f := newCLIFixture(t, "alpha@example.com")
	if code := f.run("", "switch", "1"); code != 0 {
		t.Fatal(f.errOut)
	}
	if code := f.run("", "logout"); code != 0 || !strings.Contains(f.out.String(), "Logged out") {
		t.Fatalf("logout: code %d, out %s, err %s", code, f.out, f.errOut)
	}
	if f.backend.token != "" {
		t.Fatal("secure credential survived logout")
	}
	for _, path := range []string{f.paths.OAuthToken, f.paths.IDEOAuthToken, f.paths.JetskiToken, f.paths.OAuthCredentials} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s survived logout: %v", path, err)
		}
	}
	if code := f.run("", "logout"); code != 0 || !strings.Contains(f.out.String(), "Already logged out") {
		t.Fatalf("second logout: %s", f.out)
	}
}

func TestCLIListCompactQuotaPools(t *testing.T) {
	// Reset ordering opposes saved ordering; list must retain switch slots.
	f := newCLIFixture(t, "zeta@example.com", "alpha@example.com")
	now := time.Date(2026, time.October, 13, 19, 0, 0, 0, time.FixedZone("ICT", 7*60*60))
	f.a.renderClock = func() time.Time { return now }
	accounts, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	for _, email := range accounts.Order {
		accounts.ByEmail[email]["quota_snapshot"] = map[string]any{
			"observed_at": "2026-10-13T12:00:00Z",
			"tier":        map[string]any{"id": "pro-tier", "name": "Pro"},
			"groups": []any{
				map[string]any{"id": "gemini", "name": "Gemini Models", "buckets": []any{
					map[string]any{"id": "gemini-weekly", "name": "Weekly Limit Remaining", "window": "weekly", "remaining_fraction": .1315, "reset_at": "2026-10-16T07:06:00Z"},
					map[string]any{"id": "gemini-5h", "name": "Five Hour Limit Remaining", "window": "5h", "remaining_fraction": .9119, "reset_at": "2026-10-13T11:13:00Z"},
				}},
				map[string]any{"id": "third_party", "name": "Claude and GPT models", "buckets": []any{
					map[string]any{"id": "3p-weekly", "name": "Weekly Limit Remaining", "window": "weekly", "remaining_fraction": 0.0, "reset_at": "2026-10-14T11:52:00Z"},
					map[string]any{"id": "3p-5h", "name": "Five Hour Limit Remaining", "window": "5h", "remaining_fraction": 1.0, "reset_at": "2026-10-13T16:44:00Z"},
				}},
			},
		}
	}
	getMap(getSlice(getMap(getSlice(getMap(accounts.ByEmail["alpha@example.com"]["quota_snapshot"])["groups"])[0])["buckets"])[0])["reset_at"] = "2026-10-13T13:00:00Z"
	if err := f.a.store.Save(accounts); err != nil {
		t.Fatal(err)
	}
	if code := f.run("", "switch", "2"); code != 0 {
		t.Fatal(f.errOut)
	}
	if code := f.run("", "list"); code != 0 {
		t.Fatal(f.errOut)
	}
	out := f.out.String()
	for _, want := range []string{
		"       ↳ Gemini Models\n          Weekly: [█▋░░░░░░░░░░]  13.15% remaining · resets in 2d 19h 6m (Fri 16 Oct 14:06 +0700)",
		"          5-Hour: [███████████░]  91.19% remaining · refresh due (Tue 13 Oct 18:13 +0700)",
		"       ↳ Claude and GPT models\n          Weekly: [░░░░░░░░░░░░]   0.00% remaining · resets in 23h 52m (Wed 14 Oct 18:52 +0700)",
		"          5-Hour: [████████████] 100.00% remaining · resets in 4h 44m (Tue 13 Oct 23:44 +0700)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("list missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Limit Remaining:") || strings.Contains(out, "\x1b") {
		t.Errorf("plain list retained verbose labels or ANSI escapes:\n%s", out)
	}
	zeta, alpha := strings.Index(out, "[1] [ZE] zeta"), strings.Index(out, "[2] [AL] alpha")
	if zeta < 0 || alpha <= zeta || !strings.Contains(out, "<alpha@example.com> (Active)") {
		t.Errorf("list changed saved slots or active marker:\n%s", out)
	}
}

func TestCLIAddFromStdinVerifiesAndSavesTheAccount(t *testing.T) {
	f := newCLIFixture(t)
	f.userInfo = "delta@example.com"
	token := tokenBlob(t, "delta@example.com", true, "refresh", time.Now().Add(time.Hour))
	if code := f.run(token+"\n", "add", "--token", "-"); code != 0 || !strings.Contains(f.out.String(), "Successfully saved account") {
		t.Fatalf("add from stdin: code %d, out %s, err %s", code, f.out, f.errOut)
	}
	if saved := f.savedEmails(t); len(saved) != 1 || saved[0] != "delta@example.com" {
		t.Fatalf("saved accounts %v", saved)
	}
	f.userInfo = "someone-else@example.com"
	if code := f.run(token+"\n", "add", "--token", "-"); code != 1 || !strings.Contains(f.errOut.String(), "does not match") {
		t.Fatalf("mismatched identity accepted: code %d, err %s", code, f.errOut)
	}
	if code := f.run("\n", "add", "--token", "-"); code != 1 || !strings.Contains(f.errOut.String(), "Empty token") {
		t.Fatalf("empty token accepted: code %d", code)
	}
}

// next must move away from the active account whenever another account is
// eligible, whatever the policy; balanced then prefers the most quota.
func TestCLINextNeverRotatesToTheActiveAccount(t *testing.T) {
	quotas := map[string]float64{"alpha@example.com": 0.3, "beta@example.com": 0.9, "gamma@example.com": 0.5, "delta@example.com": 0.7}
	for policy, want := range map[string]string{"sticky": "gamma@example.com", "round-robin": "gamma@example.com", "balanced": "delta@example.com"} {
		f := newCLIFixture(t, "alpha@example.com", "beta@example.com", "gamma@example.com", "delta@example.com")
		accounts, err := f.a.store.Load(true)
		if err != nil {
			t.Fatal(err)
		}
		for email, remaining := range quotas {
			for key, value := range quotaAccount(email, remaining, remaining, time.Now().Add(time.Hour)) {
				accounts.ByEmail[email][key] = value
			}
		}
		if err := f.a.store.Save(accounts); err != nil {
			t.Fatal(err)
		}
		settings := defaultSettings()
		settings.Policy.Name = policy
		if err := f.a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		// Refresh fails offline, so the fresh snapshots above decide eligibility.
		f.a.http.cloudAPI = "http://127.0.0.1:1/"
		f.a.quota = NewQuotaService(f.a.http, f.a.store)
		f.a.quota.SetVault(f.a.vault)
		if code := f.run("", "switch", "beta@example.com"); code != 0 {
			t.Fatalf("%s: switch: %s", policy, f.errOut)
		}
		f.userInfo = "beta@example.com"
		if code := f.run("", "next"); code != 0 || !strings.Contains(f.out.String(), "auto-rotated to "+want) {
			t.Fatalf("%s: next from the fullest active account: code=%d\n%s%s", policy, code, f.out, f.errOut)
		}
	}
}

func TestCLINextKeepsTheOnlyEligibleAccount(t *testing.T) {
	f := newCLIFixture(t, "alpha@example.com", "beta@example.com")
	accounts, err := f.a.store.Load(true)
	if err != nil {
		t.Fatal(err)
	}
	for email, remaining := range map[string]float64{"alpha@example.com": 0.8, "beta@example.com": 0} {
		for key, value := range quotaAccount(email, remaining, remaining, time.Now().Add(time.Hour)) {
			accounts.ByEmail[email][key] = value
		}
	}
	if err := f.a.store.Save(accounts); err != nil {
		t.Fatal(err)
	}
	settings := defaultSettings()
	settings.Policy.Name = "balanced"
	if err := f.a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	f.a.http.cloudAPI = "http://127.0.0.1:1/"
	f.a.quota = NewQuotaService(f.a.http, f.a.store)
	f.a.quota.SetVault(f.a.vault)
	if code := f.run("", "switch", "alpha@example.com"); code != 0 {
		t.Fatal(f.errOut)
	}
	f.userInfo = "alpha@example.com"
	if code := f.run("", "next"); code != 0 || !strings.Contains(f.out.String(), "auto-rotated to alpha@example.com") {
		t.Fatalf("only eligible account: code=%d\n%s%s", code, f.out, f.errOut)
	}
}

func TestCLIDonateAndSponsorLinksAndTUIHelp(t *testing.T) {
	f := newCLIFixture(t)
	var opened []string
	f.a.openURL = func(_ context.Context, rawURL string) error {
		opened = append(opened, rawURL)
		return nil
	}

	for _, cmd := range []string{"donate", "sponsor"} {
		if code := f.run("", cmd); code != 0 {
			t.Fatalf("%s failed: code=%d err=%s", cmd, code, f.errOut.String())
		}
		out := f.out.String()
		if !strings.Contains(out, "https://github.com/sponsors/aklkbqx") || strings.Contains(out, "ko-fi.com") {
			t.Fatalf("%s output unexpected:\n%s", cmd, out)
		}
	}

	if code := f.run("", "donate", "--json"); code != 0 {
		t.Fatalf("donate --json failed: code=%d err=%s", code, f.errOut.String())
	}
	var env struct {
		OK      bool           `json:"ok"`
		Command string         `json:"command"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(f.out.Bytes(), &env); err != nil {
		t.Fatalf("donate --json invalid json: %v\n%s", err, f.out.String())
	}
	if !env.OK || env.Command != "donate" || env.Data["github_sponsors"] != "https://github.com/sponsors/aklkbqx" || env.Data["url"] != "https://github.com/sponsors/aklkbqx" {
		t.Fatalf("unexpected donate --json payload: %#v", env)
	}

	if code := f.run("", "donate", "--open"); code != 0 {
		t.Fatalf("donate --open failed: code=%d err=%s", code, f.errOut.String())
	}
	if len(opened) != 1 || opened[0] != "https://github.com/sponsors/aklkbqx" {
		t.Fatalf("expected default --open to open GitHub Sponsors, got %v", opened)
	}

	if code := f.run("", "donate", "unknown"); code != 1 {
		t.Fatalf("expected unknown channel to return exit code 1, got %d", code)
	}

	helpJoined := strings.Join(f.a.tuiHelpLines(80), "\n")
	if !strings.Contains(helpJoined, "github.com/sponsors/aklkbqx") || strings.Contains(helpJoined, "ko-fi.com") {
		t.Fatalf("expected tuiHelpLines to include GitHub Sponsors only, got:\n%s", helpJoined)
	}

	state := &tuiState{accounts: NewAccounts(), settings: defaultSettings()}
	actions := tuiActions(state)
	foundDonate := false
	for _, act := range actions {
		if act.ID == "donate" && act.Enabled {
			foundDonate = true
			break
		}
	}
	if !foundDonate {
		t.Fatalf("expected enabled 'donate' action in tuiActions")
	}
	f.a.tuiOpenDonate(context.Background(), state)
	if len(opened) != 2 || opened[1] != "https://github.com/sponsors/aklkbqx" {
		t.Fatalf("expected tuiOpenDonate to open GitHub Sponsors, got %v", opened)
	}
}

func TestSignalContextForExtendedCommandExcludesInterruptForRun(t *testing.T) {
	if !extendedCommandExcludesInterrupt([]string{"run", "-c"}) {
		t.Fatal("run command must exclude os.Interrupt from Application.Run signal.NotifyContext")
	}
	if !extendedCommandExcludesInterrupt([]string{"--json", "run"}) {
		t.Fatal("--json run command must exclude os.Interrupt")
	}
	if extendedCommandExcludesInterrupt([]string{"doctor"}) {
		t.Fatal("non-run extended command should still receive os.Interrupt cancellation")
	}
}

func TestCLISwitchJSONDoesNotOpenTUIOnTTYAndBooleanEqualsParse(t *testing.T) {
	f := newCLIFixture(t, "alpha@example.com")
	f.a.stdinTTY = true
	f.a.stdoutTTY = true
	if code := f.run("", "switch", "--json"); code != 1 {
		t.Fatalf("switch --json on TTY expected exit 1, got %d (out=%q err=%q)", code, f.out.String(), f.errOut.String())
	}
	var errPayload map[string]any
	if err := json.Unmarshal(f.out.Bytes(), &errPayload); err != nil {
		t.Fatalf("switch --json did not emit JSON: %v (out=%q)", err, f.out.String())
	}

	f.a.stdinTTY = false
	f.a.stdoutTTY = false
	if code := f.run("", "list", "--json=false"); code != 0 || strings.HasPrefix(strings.TrimSpace(f.out.String()), "{") {
		t.Fatalf("list --json=false failed or emitted JSON: code=%d out=%q err=%q", code, f.out.String(), f.errOut.String())
	}
	if code := f.run("", "switch", "1", "--force=false"); code != 0 {
		t.Fatalf("switch 1 --force=false failed: code=%d err=%q", code, f.errOut.String())
	}
	if code := f.run(`{"email":"alpha@example.com"}`, "statusline", "render", "--legacy"); code != 0 {
		t.Fatalf("statusline render --legacy failed: code=%d err=%q", code, f.errOut.String())
	}
	if code := f.run(`{"email":"alpha@example.com"}`, "statusline", "render", "--plain"); code != 0 {
		t.Fatalf("statusline render --plain failed: code=%d err=%q", code, f.errOut.String())
	}
	if code := f.run("", "limit", "set", "1", "1h", "--group", "gpt"); code != 0 || !strings.Contains(f.out.String(), "GPT") || strings.Contains(f.out.String(), "Gpt") {
		t.Fatalf("limit set --group gpt expected 'GPT', got code=%d out=%q err=%q", code, f.out.String(), f.errOut.String())
	}
	if code := f.run("", "forecast"); code != 0 || !strings.Contains(f.out.String(), "unknown") || strings.Contains(f.out.String(), "0.0%") {
		t.Fatalf("forecast with unknown quota expected 'unknown', got code=%d out=%q", code, f.out.String())
	}
}

func TestParseExtendedRunHandlesBooleanEqualsFlags(t *testing.T) {
	cmd, opts, _, err := parseExtended([]string{"run", "--auto-swap=true", "--json=false", "-c"})
	if err != nil {
		t.Fatalf("parseExtended failed: %v", err)
	}
	if cmd != "run" || !opts.AutoSwap || opts.JSON {
		t.Fatalf("unexpected cmd/opts: cmd=%q AutoSwap=%v JSON=%v", cmd, opts.AutoSwap, opts.JSON)
	}
	if len(opts.RunArgs) != 1 || opts.RunArgs[0] != "-c" {
		t.Fatalf("RunArgs = %v, want [-c]", opts.RunArgs)
	}

	cmd2, opts2, _, err := parseExtended([]string{"--json=false", "run", "--auto-swap=false", "--force=true", "--", "--help"})
	if err != nil {
		t.Fatalf("parseExtended reordered failed: %v", err)
	}
	if cmd2 != "run" || opts2.AutoSwap || opts2.JSON || !opts2.Force {
		t.Fatalf("unexpected reordered opts: %+v", opts2)
	}
	if len(opts2.RunArgs) != 1 || opts2.RunArgs[0] != "--help" {
		t.Fatalf("reordered RunArgs = %v, want [--help]", opts2.RunArgs)
	}

	if _, _, _, err := parseExtended([]string{"run", "--auto-swap=bogus"}); err == nil {
		t.Fatal("expected error for invalid boolean value on --auto-swap=bogus")
	}
}

func TestParseCLIHandlesShortBooleanEqualsFlags(t *testing.T) {
	res, err := parseCLI([]string{"-h=true"})
	if err != nil {
		t.Fatalf("parseCLI -h=true failed: %v", err)
	}
	if !res.help {
		t.Fatal("expected help=true for -h=true")
	}

	resV, err := parseCLI([]string{"-v=true"})
	if err != nil {
		t.Fatalf("parseCLI -v=true failed: %v", err)
	}
	if !resV.version {
		t.Fatal("expected version=true for -v=true")
	}

	resOff, err := parseCLI([]string{"-h=false", "-v=false"})
	if err != nil {
		t.Fatalf("parseCLI -h=false -v=false failed: %v", err)
	}
	if resOff.help || resOff.version {
		t.Fatalf("expected help=false and version=false, got help=%v version=%v", resOff.help, resOff.version)
	}

	if _, err := parseCLI([]string{"-h=bogus"}); err == nil {
		t.Fatal("expected error for invalid boolean value on -h=bogus")
	}
}
