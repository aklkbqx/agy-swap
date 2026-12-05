package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestConversationOwnersFirstOwnerWins(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)

	if got := a.recordConversationOwner("conv-1", "A@Example.invalid", now); got != "a@example.invalid" {
		t.Fatalf("first record must own the conversation, got %q", got)
	}
	if got := a.recordConversationOwner("conv-1", "b@example.invalid", now.Add(time.Minute)); got != "a@example.invalid" {
		t.Fatalf("a later account must not take over ownership, got %q", got)
	}
	if got := a.conversationOwner("conv-1"); got != "a@example.invalid" {
		t.Fatalf("owner lookup = %q", got)
	}
	if got := a.conversationOwner("conv-unknown"); got != "" {
		t.Fatalf("unknown conversation must have no owner, got %q", got)
	}
	if got := a.recordConversationOwner("", "a@example.invalid", now); got != "" {
		t.Fatalf("empty conversation id must not be recorded, got %q", got)
	}
	if got := a.recordConversationOwner("conv-2", "", now); got != "" {
		t.Fatalf("empty email must not be recorded, got %q", got)
	}
}

func TestConversationOwnersFileIsPrivateAndHoldsNoTokens(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	a.recordConversationOwner("conv-1", "a@example.invalid", time.Now())
	path := conversationOwnersPath(a.paths.ConfigDir)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("owners file mode = %v, want 0600", info.Mode().Perm())
	}
	raw, _ := os.ReadFile(path)
	for _, banned := range []string{"token", "refresh", "access"} {
		if strings.Contains(strings.ToLower(string(raw)), banned) {
			t.Fatalf("owners file must hold only ids and emails, found %q in %s", banned, raw)
		}
	}
	// A fresh Application over the same paths sees the record.
	b := &Application{paths: a.paths}
	if got := b.conversationOwner("conv-1"); got != "a@example.invalid" {
		t.Fatalf("owner must persist across runs, got %q", got)
	}
}

func TestConversationOwnersCorruptFileStartsFresh(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	path := conversationOwnersPath(a.paths.ConfigDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := a.conversationOwner("conv-1"); got != "" {
		t.Fatalf("corrupt file must read as empty, got %q", got)
	}
	if got := a.recordConversationOwner("conv-1", "a@example.invalid", time.Now()); got != "a@example.invalid" {
		t.Fatalf("record over a corrupt file = %q", got)
	}
}

func TestConversationOwnersPrunesOldestBeyondCap(t *testing.T) {
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	owners := map[string]conversationOwnerRecord{}
	for i := 0; i < maxConversationOwners+5; i++ {
		owners[fmt.Sprintf("conv-%04d", i)] = conversationOwnerRecord{Email: "a@example.invalid", FirstSeen: base.Add(time.Duration(i) * time.Minute)}
	}
	pruneConversationOwners(owners, maxConversationOwners)
	if len(owners) != maxConversationOwners {
		t.Fatalf("len = %d, want %d", len(owners), maxConversationOwners)
	}
	for i := 0; i < 5; i++ {
		if _, ok := owners[fmt.Sprintf("conv-%04d", i)]; ok {
			t.Fatalf("oldest entry conv-%04d must be pruned", i)
		}
	}
	if _, ok := owners[fmt.Sprintf("conv-%04d", maxConversationOwners+4)]; !ok {
		t.Fatal("newest entry must survive pruning")
	}
}

func TestRelaunchHandoffModeOnlyResumesOnOwningAccount(t *testing.T) {
	cases := []struct {
		name, mode, owner, target string
		allowCross                bool
		want                      string
	}{
		{"clean summary cross account stays", "clean-summary", "a@x", "b@x", false, "clean-summary"},
		{"clean summary same account resumes", "clean-summary", "a@x", "a@x", false, "resume"},
		{"clean summary same account any case resumes", "clean-summary", "A@x", "a@X", false, "resume"},
		{"same account resumes", "resume", "a@x", "a@x", false, "resume"},
		{"same account any case", "resume", "A@x", "a@X", false, "resume"},
		{"other account falls back", "resume", "a@x", "b@x", false, "clean-summary"},
		{"unknown owner falls back", "resume", "", "b@x", false, "clean-summary"},
		{"unknown target falls back", "resume", "a@x", "", false, "clean-summary"},
		{"opt-in allows cross account", "resume", "a@x", "b@x", true, "resume"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := relaunchHandoffMode(tc.mode, tc.owner, tc.target, tc.allowCross); got != tc.want {
				t.Fatalf("relaunchHandoffMode(%q,%q,%q,%v) = %q, want %q", tc.mode, tc.owner, tc.target, tc.allowCross, got, tc.want)
			}
		})
	}
}

func TestRelaunchHandoffModeTierAwareAndSameAccountAlwaysResumes(t *testing.T) {
	cases := []struct {
		name, mode, owner, target string
		allowCross, targetFree    bool
		want                      string
	}{
		{"same account clean-summary paid resumes", "clean-summary", "a@x", "a@x", false, false, "resume"},
		{"same account clean-summary free resumes", "clean-summary", "a@x", "a@x", false, true, "resume"},
		{"same account resume free resumes", "resume", "A@x", "a@X", false, true, "resume"},
		{"cross account resume paid opt-in resumes", "resume", "a@x", "b@x", true, false, "resume"},
		{"cross account resume free opt-in falls back", "resume", "a@x", "b@x", true, true, "clean-summary"},
		{"cross account resume paid without opt-in falls back", "resume", "a@x", "b@x", false, false, "clean-summary"},
		{"cross account clean-summary paid opt-in stays clean", "clean-summary", "a@x", "b@x", true, false, "clean-summary"},
		{"unknown owner resume free opt-in falls back", "resume", "", "b@x", true, true, "clean-summary"},
		{"unknown owner resume paid opt-in resumes", "resume", "", "b@x", true, false, "resume"},
		{"unknown target falls back", "resume", "a@x", "", true, true, "clean-summary"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveRelaunchHandoffMode(tc.mode, tc.owner, tc.target, tc.allowCross, tc.targetFree); got != tc.want {
				t.Fatalf("resolveRelaunchHandoffMode(%q,%q,%q,allowCross=%v,free=%v) = %q, want %q",
					tc.mode, tc.owner, tc.target, tc.allowCross, tc.targetFree, got, tc.want)
			}
		})
	}

	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	accs := NewAccounts()
	accs.Set("pro@example.invalid", seedFamilyQuotaAccount("pro@example.invalid", "g1-pro-tier", "Google AI Pro", 90, 90, now))
	accs.Set("free@example.invalid", seedFamilyQuotaAccount("free@example.invalid", "free-tier", "Free", 90, 90, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	if a.isAccountFreeTier("pro@example.invalid") {
		t.Fatal("pro account must not be detected as free tier")
	}
	if !a.isAccountFreeTier("free@example.invalid") {
		t.Fatal("free account must be detected as free tier")
	}
	if a.isAccountFreeTier("missing@example.invalid") {
		t.Fatal("missing account must default to false")
	}
}

func TestConversationOwnerConcurrentWritesPreserveAllRecords(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)

	const workers = 16
	var wg sync.WaitGroup
	wg.Add(workers)
	sharedResults := make([]string, workers)
	for i := 0; i < workers; i++ {
		i := i
		go func() {
			defer wg.Done()
			convID := fmt.Sprintf("conv-concurrent-%02d", i)
			email := fmt.Sprintf("acct-%02d@example.invalid", i)
			if got := a.recordConversationOwner(convID, email, now.Add(time.Duration(i)*time.Second)); got != email {
				t.Errorf("recordConversationOwner(%q) = %q, want %q", convID, got, email)
			}
			sharedResults[i] = a.recordConversationOwner("conv-shared", email, now)
		}()
	}
	wg.Wait()

	for i := 0; i < workers; i++ {
		convID := fmt.Sprintf("conv-concurrent-%02d", i)
		want := fmt.Sprintf("acct-%02d@example.invalid", i)
		if got := a.conversationOwner(convID); got != want {
			t.Fatalf("owner(%q) = %q, want %q (concurrent write lost)", convID, got, want)
		}
	}
	sharedOwner := a.conversationOwner("conv-shared")
	if sharedOwner == "" {
		t.Fatal("conv-shared must have an owner")
	}
	for i, got := range sharedResults {
		if got != sharedOwner {
			t.Fatalf("worker %d saw shared owner %q, persisted owner is %q", i, got, sharedOwner)
		}
	}
	if _, err := os.Stat(conversationOwnersLockPath(a.paths.ConfigDir)); err != nil {
		t.Fatalf("expected lock file to be created: %v", err)
	}
}

const modelUnavailableLine = `E1130 13:13:33.581824 1 errorreport.go:282] failed to construct executor: unknown model key MODEL_PLACEHOLDER_M535: model not found`

func resumeMode(allowCross bool) func(*AppSettings) {
	return func(s *AppSettings) {
		s.AutoSwap.HandoffMode = "resume"
		s.AutoSwap.AllowCrossAccountResume = allowCross
	}
}

func TestRunRecoveryResumeNeverCarriesConversationToAnotherAccount(t *testing.T) {
	code, launches, errOut := recoveryRunHarnessWith(t, modelUnavailableLine, "a", resumeMode(false), "--resume", "conv-owned-by-a")
	if code != 0 {
		t.Fatalf("switch to b must recover, code=%d err=%q", code, errOut)
	}
	if len(launches) != 2 || !strings.HasPrefix(launches[0], "a ") || !strings.HasPrefix(launches[1], "b ") {
		t.Fatalf("want a then b, got %q", launches)
	}
	if strings.Contains(launches[1], "conv-owned-by-a") || strings.Contains(launches[1], "--resume") {
		t.Fatalf("b must not resume a's conversation, got %q", launches[1])
	}
	if strings.Contains(errOut, "reuses conversation trajectory across accounts") {
		t.Fatalf("no cross-account warning when nothing crosses accounts: %q", errOut)
	}
}

func TestRunRecoveryResumeKeepsConversationOnSameAccount(t *testing.T) {
	reset := isoTime(time.Now().UTC().Add(4 * time.Hour))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			_, _ = w.Write([]byte(`{"cloudaicompanionProject":"p","paidTier":{"id":"g1-ultra-tier"}}`))
		case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
			_, _ = w.Write([]byte(`{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.9,"resetTime":"` + reset + `"}]}]}`))
		case strings.HasSuffix(r.URL.Path, "fetchAvailableModels"):
			_, _ = w.Write([]byte(`{"models":{"gemini-4-neon":{}}}`))
		case strings.HasSuffix(r.URL.Path, "oauth"):
			_, _ = w.Write([]byte(`{"access_token":"tok-refreshed","expires_in":3600}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	marker := filepath.Join(t.TempDir(), "failed-once")
	line := `E1130 13:13:33.581824 1 errorreport.go:282] agent executor error: transport error (Unauthenticated, HTTP 401): Request had invalid authentication credentials.`
	guarded := `'; [ -e ` + shellQuoteDouble(marker) + ` ] && { echo CONTINUED; exit 0; }; touch ` + shellQuoteDouble(marker) + `; echo '` + line
	code, launches, errOut := recoveryRunHarnessSeeded(t, guarded, "ab", func(a *Application) {
		a.http.cloudAPI = srv.URL + "/"
		a.http.oauthURL = srv.URL + "/oauth"
	}, resumeMode(false), "--resume", "conv-owned-by-a")
	if code != 0 {
		t.Fatalf("refresh must recover, code=%d err=%q", code, errOut)
	}
	if len(launches) != 2 || !strings.HasPrefix(launches[1], "a ") {
		t.Fatalf("want two launches on a, got %q", launches)
	}
	if !strings.Contains(launches[1], "--resume conv-owned-by-a") {
		t.Fatalf("same account must resume its own conversation, got %q", launches[1])
	}
}

func TestRunRecoveryResumeCrossAccountNeedsOptIn(t *testing.T) {
	code, launches, errOut := recoveryRunHarnessWith(t, modelUnavailableLine, "a", resumeMode(true), "--resume", "conv-owned-by-a")
	if code != 0 {
		t.Fatalf("switch to b must recover, code=%d err=%q", code, errOut)
	}
	if len(launches) != 2 || !strings.Contains(launches[1], "--resume conv-owned-by-a") {
		t.Fatalf("opt-in must allow cross-account resume, got %q", launches)
	}
	if !strings.Contains(errOut, "reuses conversation trajectory across accounts") {
		t.Fatalf("cross-account resume must warn: %q", errOut)
	}
}

func TestResumeHandoffWarningOnlyWhenCrossAccountAllowed(t *testing.T) {
	if got := resumeHandoffWarning(AutoSwapConfig{HandoffMode: "clean-summary", AllowCrossAccountResume: true}); got != "" {
		t.Fatalf("clean-summary needs no warning, got %q", got)
	}
	if got := resumeHandoffWarning(AutoSwapConfig{HandoffMode: "resume"}); got != "" {
		t.Fatalf("resume kept on the owning account needs no warning, got %q", got)
	}
	got := resumeHandoffWarning(AutoSwapConfig{HandoffMode: "resume", AllowCrossAccountResume: true})
	if !strings.Contains(got, "across accounts") || !strings.Contains(got, "allow_cross_account_resume") {
		t.Fatalf("cross-account resume must warn and name the setting, got %q", got)
	}
}

func TestSetConfigAllowCrossAccountResume(t *testing.T) {
	var s AppSettings
	if err := setConfigValue(&s, "auto_swap.allow_cross_account_resume", "true"); err != nil {
		t.Fatal(err)
	}
	if !s.AutoSwap.AllowCrossAccountResume {
		t.Fatal("setting must turn on")
	}
	if err := setConfigValue(&s, "auto_swap.allow_cross_account_resume", "false"); err != nil {
		t.Fatal(err)
	}
	if s.AutoSwap.AllowCrossAccountResume {
		t.Fatal("setting must turn off")
	}
	if err := setConfigValue(&s, "auto_swap.allow_cross_account_resume", "maybe"); err == nil {
		t.Fatal("non-bool value must be rejected")
	}
}

// seedCheckpointTranscript writes a transcript for convID whose latest
// CHECKPOINT carries marker, as agy leaves it after a /compact.
func seedCheckpointTranscript(convID, marker string) func(home string) {
	return func(home string) {
		logsDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "logs")
		if err := os.MkdirAll(logsDir, 0o700); err != nil {
			panic(err)
		}
		lines := []string{
			`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"content":"Finish the settings work"}`,
			`{"type":"CHECKPOINT","step_index":2,"content":"# Summary\n` + marker + ` done; next is the reactive path."}`,
			`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":3,"content":"Carry on with the reactive path"}`,
		}
		if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			panic(err)
		}
	}
}

func TestRunRecoveryCleanSummaryHandsCheckpointToNextAccount(t *testing.T) {
	const marker = "SETTINGS_CHECKPOINT_MARKER"
	var home string
	seed := seedCheckpointTranscript("conv-owned-by-a", marker)
	code, launches, errOut := recoveryRunHarnessSeeded(t, modelUnavailableLine, "a", func(a *Application) { home = a.paths.Home; seed(home) }, nil, "--resume", "conv-owned-by-a")
	if code != 0 {
		t.Fatalf("switch to b must recover, code=%d err=%q", code, errOut)
	}
	if len(launches) != 2 || !strings.HasPrefix(launches[1], "b ") {
		t.Fatalf("want a then b, got %q", launches)
	}
	relaunch := launches[1]
	if strings.Contains(relaunch, "--resume") || strings.Contains(relaunch, "conv-owned-by-a") || strings.Contains(relaunch, "/compact") {
		t.Fatalf("b must start a new conversation from the brief, got %q", relaunch)
	}
	idx := strings.Index(relaunch, "Read ")
	if idx < 0 {
		t.Fatalf("relaunch must point b at the handoff brief, got %q", relaunch)
	}
	briefPath := strings.Fields(relaunch[idx+len("Read "):])[0]
	if !strings.HasPrefix(briefPath, home) {
		t.Fatalf("brief %q must live under the test home %q", briefPath, home)
	}
	brief, err := os.ReadFile(briefPath)
	if err != nil {
		t.Fatalf("read brief: %v", err)
	}
	if !strings.Contains(string(brief), "Checkpoint Digest") || !strings.Contains(string(brief), marker) {
		t.Fatalf("brief must carry a's checkpoint digest, got:\n%s", brief)
	}
}

func TestIsKnownSubagentConversationDetectsSwarmIDEAndRejectsSymlinks(t *testing.T) {
	home := t.TempDir()
	coordID := "11111111-aaaa-bbbb-cccc-000000000001"
	swarmWorkerID := "22222222-aaaa-bbbb-cccc-000000000002"
	ideSubagentID := "33333333-aaaa-bbbb-cccc-000000000003"
	symlinkedID := "44444444-aaaa-bbbb-cccc-000000000004"

	cliSwarmDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", coordID, ".system_generated", "swarm")
	ideSubDir := filepath.Join(home, ".gemini", "antigravity", "brain", coordID, ".system_generated", "subagents")
	cliSubDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", coordID, ".system_generated", "subagents")
	for _, d := range []string{cliSwarmDir, ideSubDir, cliSubDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cliSwarmDir, "members.json"), []byte(`{"members":[{"name":"worker-1","conversation_id":"`+swarmWorkerID+`"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ideSubDir, "helper.json"), []byte(`{"conversationId":"`+ideSubagentID+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	owners := map[string]conversationOwnerRecord{
		coordID: {Email: "a@example.invalid", FirstSeen: time.Now().UTC()},
	}
	if !isKnownSubagentConversation(home, owners, swarmWorkerID) {
		t.Fatal("expected swarm worker in swarm/members.json to be recognized as subagent")
	}
	if !isKnownSubagentConversation(home, owners, ideSubagentID) {
		t.Fatal("expected IDE subagent under .gemini/antigravity/brain to be recognized as subagent")
	}

	if runtime.GOOS != "windows" {
		outside := filepath.Join(t.TempDir(), "outside.json")
		if err := os.WriteFile(outside, []byte(`{"conversationId":"`+symlinkedID+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(cliSubDir, symlinkedID+".json")); err != nil {
			t.Fatal(err)
		}
		if isKnownSubagentConversation(home, owners, symlinkedID) {
			t.Fatal("symlinked subagent JSON must not be followed")
		}
	}
}
