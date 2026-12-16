package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/colab"
)

type colabTestEnv struct {
	root        string
	colabDir    string
	accountsDir string
	historyDir  string
	ledgerPath  string
	cachePath   string
}

type colabFailVault struct {
	t *testing.T
}

func (v colabFailVault) Get(_ context.Context, ref string) (string, bool) {
	v.t.Fatalf("colab must never read vault secret %q", ref)
	return "", false
}
func (v colabFailVault) Set(_ context.Context, ref, _ string) bool {
	v.t.Fatalf("colab must never write vault secret %q", ref)
	return false
}
func (v colabFailVault) Delete(_ context.Context, ref string) bool {
	v.t.Fatalf("colab must never delete vault secret %q", ref)
	return false
}

func setupIsolatedColabEnv(t *testing.T) colabTestEnv {
	t.Helper()
	root := t.TempDir()
	env := colabTestEnv{
		root:        root,
		colabDir:    filepath.Join(root, "colab-cli"),
		accountsDir: filepath.Join(root, "colab-cli-accounts"),
		historyDir:  filepath.Join(root, "colab-cli", "history"),
		ledgerPath:  filepath.Join(root, "colab_gpu_ledger.json"),
		cachePath:   filepath.Join(root, "cache", "meta_cache.json"),
	}
	if err := os.MkdirAll(env.historyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(env.accountsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGY_SWAP_COLAB_DIR", env.colabDir)
	t.Setenv("AGY_SWAP_COLAB_ACCOUNTS_DIR", env.accountsDir)
	t.Setenv("AGY_SWAP_COLAB_HISTORY_DIR", env.historyDir)
	t.Setenv("AGY_SWAP_COLAB_LEDGER_PATH", env.ledgerPath)
	t.Setenv("AGY_SWAP_COLAB_CACHE_PATH", env.cachePath)
	t.Setenv("AGY_SWAP_COLAB_FALLBACK_PROXY", "")
	return env
}

func seedColabFixtureSlots(t *testing.T, env colabTestEnv) {
	t.Helper()
	slot2Dir := filepath.Join(env.accountsDir, "slot2")
	if err := os.MkdirAll(slot2Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(slot2Dir, "adc.json"), []byte(`{"client_secret":"top-secret-adc"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	readme := strings.Join([]string{
		"| Slot | Mode | Auth | Email | Dir |",
		"|---|---|---|---|---|",
		"| `default` | colab | OAuth2 | alpha@example.com | " + env.colabDir + " |",
		"| `slot2` | colab-slot | ADC | beta@example.com | " + slot2Dir + " |",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(env.accountsDir, "README.md"), []byte(readme), 0o600); err != nil {
		t.Fatal(err)
	}

	defSessions := `{
		"train-a100": {
			"name": "train-a100",
			"endpoint": "gpu-a100-s-1111",
			"accelerator": "A100",
			"variant": "GPU",
			"machine_shape": "HIGHMEM",
			"token": "eyJhbGciOiJSUzI1NiJ9.secret_default_jwt.sig",
			"token_expires_at": "2026-12-08T18:00:00Z",
			"url": "https://8080-gpu-a100-s-1111.us-central1.prod.r.colab.dev/?authuser=0"
		}
	}`
	if err := os.WriteFile(filepath.Join(env.colabDir, "sessions.json"), []byte(defSessions), 0o600); err != nil {
		t.Fatal(err)
	}

	slot2Sessions := `{
		"eval-l4": {
			"name": "eval-l4",
			"endpoint": "gpu-l4-s-2222",
			"accelerator": "L4",
			"variant": "GPU",
			"machine_shape": "STANDARD",
			"token": "eyJhbGciOiJSUzI1NiJ9.secret_slot2_jwt.sig",
			"token_expires_at": "2026-12-08T18:00:00Z",
			"url": "https://8080-gpu-l4-s-2222.asia-southeast1.prod.r.colab.dev/?authuser=0",
			"last_execution": ["nvidia-smi --query-gpu=utilization.gpu,memory.used,memory.total --format=csv,noheader", null, "2026-12-08 11:58:00"]
		}
	}`
	if err := os.WriteFile(filepath.Join(slot2Dir, "sessions.json"), []byte(slot2Sessions), 0o600); err != nil {
		t.Fatal(err)
	}

	histLine := `{"ts":"2026-12-08T11:58:00Z","endpoint":"gpu-l4-s-2222","code":"nvidia-smi --query-gpu=utilization.gpu,memory.used,memory.total --format=csv,noheader","outputs":[{"text":"64 %, 10240 MiB, 23034 MiB"}]}` + "\n"
	if err := os.WriteFile(filepath.Join(env.historyDir, "eval-l4.jsonl"), []byte(histLine), 0o600); err != nil {
		t.Fatal(err)
	}

	ledger := `{
		"instances": [
			{
				"session_name": "train-a100",
				"endpoint_id": "gpu-a100-s-1111",
				"gpu_type": "A100",
				"account_slot": "default",
				"project": "pretrain",
				"purpose": "training",
				"owner_agent": "train-worker",
				"status": "active",
				"sharing_policy": "locked"
			},
			{
				"session_name": "eval-l4",
				"endpoint_id": "gpu-l4-s-2222",
				"gpu_type": "L4",
				"account_slot": "slot2",
				"project": "vision-eval",
				"purpose": "benchmark",
				"owner_agent": "eval-worker",
				"status": "active",
				"sharing_policy": "shared"
			}
		]
	}`
	if err := os.WriteFile(env.ledgerPath, []byte(ledger), 0o600); err != nil {
		t.Fatal(err)
	}
}

func seedColabAccountsAndActive(t *testing.T, f *cliFixture, activeEmail string) {
	t.Helper()
	accounts, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	nowISO := isoTime(time.Now().UTC())
	if acc, ok := accounts.Get("beta@example.com"); ok {
		acc["secret_ref"] = "secret-ref-beta"
		acc["quota_snapshot"] = map[string]any{
			"observed_at": nowISO,
			"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro"},
			"groups": []any{
				poolGroup("gemini", "Gemini models", poolBucket("weekly", 0.8, 10*time.Hour)),
			},
		}
	}
	if acc, ok := accounts.Get("gamma@example.com"); ok {
		acc["quota_snapshot"] = map[string]any{
			"observed_at": nowISO,
			"tier":        map[string]any{"id": "free-tier", "name": "Free"},
			"groups": []any{
				poolGroup("gemini", "Gemini models", poolBucket("weekly", 0.5, 10*time.Hour)),
			},
		}
	}
	if err := f.a.store.Save(accounts); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(f.paths.GoogleAccounts), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := atomicWriteJSON(f.paths.GoogleAccounts, map[string]any{"active": activeEmail, "old": []any{}}); err != nil {
		t.Fatal(err)
	}
}

func TestColabStatusTextJSONSlotFilterAndLiveProbe(t *testing.T) {
	env := setupIsolatedColabEnv(t)
	seedColabFixtureSlots(t, env)

	f := newCLIFixture(t, "alpha@example.com", "beta@example.com", "gamma@example.com")
	f.a.vault = colabFailVault{t: t}
	f.a.renderClock = func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }
	seedColabAccountsAndActive(t, f, "beta@example.com")

	// 1. Default `agy-swap colab` text output (non-verbose hides ↳ details).
	if code := f.run("", "colab", "--width", "96"); code != 0 {
		t.Fatalf("colab failed: code=%d err=%s", code, f.errOut.String())
	}
	out := f.out.String()
	for _, want := range []string{"COLAB FLEET", "default", "slot2", "A100", "L4", "UNBOUND", "gamma@example.com", "locked"} {
		if !strings.Contains(out, want) {
			t.Fatalf("colab output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "↳") {
		t.Fatalf("default colab output unexpectedly included verbose ↳ sub-line:\n%s", out)
	}
	for _, leak := range []string{"secret_default_jwt", "secret_slot2_jwt", "top-secret-adc"} {
		if strings.Contains(out, leak) {
			t.Fatalf("colab output leaked secret %q", leak)
		}
	}

	// 1b. `agy-swap colab --verbose` and `-v` include ↳ sub-lines.
	for _, flag := range []string{"--verbose", "-v"} {
		if code := f.run("", "colab", flag, "--width", "104"); code != 0 {
			t.Fatalf("colab %s failed: code=%d err=%s", flag, code, f.errOut.String())
		}
		vOut := f.out.String()
		for _, want := range []string{"↳", "pretrain/locked", "vision-eval", "training", "benchmark"} {
			if !strings.Contains(vOut, want) {
				t.Fatalf("colab %s output missing %q:\n%s", flag, want, vOut)
			}
		}
	}

	// 2. `agy-swap colab --json` envelope.
	if code := f.run("", "colab", "--json"); code != 0 {
		t.Fatalf("colab --json failed: code=%d err=%s", code, f.errOut.String())
	}
	var envResp struct {
		Schema  int            `json:"schema_version"`
		Command string         `json:"command"`
		OK      bool           `json:"ok"`
		Data    colab.Snapshot `json:"data"`
	}
	if err := json.Unmarshal(f.out.Bytes(), &envResp); err != nil {
		t.Fatalf("unmarshal colab --json: %v\n%s", err, f.out.String())
	}
	if !envResp.OK || envResp.Command != "colab status" || envResp.Schema != stateSchema {
		t.Fatalf("unexpected envelope: %+v", envResp)
	}
	if envResp.Data.Summary.TotalSlots != 2 || envResp.Data.Summary.TotalRentedGPUs != 2 {
		t.Fatalf("unexpected summary: %+v", envResp.Data.Summary)
	}
	if len(envResp.Data.Unbound) != 1 || envResp.Data.Unbound[0].Email != "gamma@example.com" {
		t.Fatalf("unexpected unbound accounts: %+v", envResp.Data.Unbound)
	}
	slot2 := envResp.Data.Slots[1]
	if slot2.Account == nil || slot2.Account.Email != "beta@example.com" || !slot2.Account.Active || slot2.Account.Index != 1 || slot2.Account.Tier != "Google AI Pro" {
		t.Fatalf("unexpected slot2 joined account ref: %+v", slot2.Account)
	}

	// 3. `agy-swap colab status --slot slot2 --json` filter.
	if code := f.run("", "colab", "status", "--slot", "slot2", "--json"); code != 0 {
		t.Fatalf("colab status --slot slot2 --json failed: code=%d err=%s", code, f.errOut.String())
	}
	var slotEnv struct {
		OK   bool           `json:"ok"`
		Data colab.Snapshot `json:"data"`
	}
	if err := json.Unmarshal(f.out.Bytes(), &slotEnv); err != nil {
		t.Fatalf("unmarshal slot filter json: %v", err)
	}
	if !slotEnv.OK || len(slotEnv.Data.Slots) != 1 || slotEnv.Data.Slots[0].Slot != "slot2" {
		t.Fatalf("slot filter mismatch: %+v", slotEnv.Data.Slots)
	}

	// 4. `agy-swap colab --live --json` via deterministic test runner hook.
	var seenSubs []string
	f.a.colabRunner = func(_ context.Context, _ string, args []string, _ []string) (string, string, int, error) {
		sub := ""
		for _, arg := range args {
			if arg == "whoami" || arg == "usage" || arg == "sessions" {
				sub = arg
				break
			}
		}
		seenSubs = append(seenSubs, sub)
		switch sub {
		case "whoami":
			return "Email: beta@example.com\n", "", 0, nil
		case "usage":
			return "Current balance: 120.5 compute units\nUsage rate: 4.5/hr\n", "", 0, nil
		case "sessions":
			return "[eval-l4] gpu-l4-s-2222 | Hardware: L4 | Shape: STANDARD | Variant: GPU\n", "", 0, nil
		default:
			return "", "unexpected subcommand", 1, fmt.Errorf("unexpected args %v", args)
		}
	}
	if code := f.run("", "colab", "--slot", "slot2", "--live", "--json"); code != 0 {
		t.Fatalf("colab --live --json failed: code=%d err=%s", code, f.errOut.String())
	}
	var liveEnv struct {
		OK   bool           `json:"ok"`
		Data colab.Snapshot `json:"data"`
	}
	if err := json.Unmarshal(f.out.Bytes(), &liveEnv); err != nil {
		t.Fatalf("unmarshal live json: %v", err)
	}
	if !liveEnv.Data.LiveProbed || len(seenSubs) == 0 {
		t.Fatalf("expected LiveProbed=true and runner invocations, got live=%v subs=%v", liveEnv.Data.LiveProbed, seenSubs)
	}
	if len(liveEnv.Data.Slots) != 1 {
		t.Fatalf("expected 1 filtered slot, got %d", len(liveEnv.Data.Slots))
	}
	liveSlot := liveEnv.Data.Slots[0]
	if liveSlot.EmailSource != "live" || liveSlot.Email != "beta@example.com" {
		t.Fatalf("expected live email beta@example.com, got email=%q source=%q", liveSlot.Email, liveSlot.EmailSource)
	}
	if liveSlot.Usage.BalanceUnits == nil || *liveSlot.Usage.BalanceUnits != 120.5 {
		t.Fatalf("expected BalanceUnits=120.5, got %+v", liveSlot.Usage)
	}
	if liveSlot.Usage.UsageRatePerHr == nil || *liveSlot.Usage.UsageRatePerHr != 4.5 {
		t.Fatalf("expected UsageRatePerHr=4.5, got %+v", liveSlot.Usage)
	}
	if len(liveSlot.GPUs) != 1 || liveSlot.GPUs[0].Source != "both" {
		t.Fatalf("expected 1 merged GPU with Source=both, got %+v", liveSlot.GPUs)
	}
}

func TestColabWatchOnceDoctorAndHelp(t *testing.T) {
	env := setupIsolatedColabEnv(t)
	seedColabFixtureSlots(t, env)

	f := newCLIFixture(t, "alpha@example.com", "beta@example.com")
	f.a.vault = colabFailVault{t: t}
	f.a.renderClock = func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }

	// Help output prints colab-specific usage.
	for _, helpArgs := range [][]string{{"colab", "--help"}, {"colab", "-h"}, {"colab", "help"}} {
		if code := f.run("", helpArgs...); code != 0 {
			t.Fatalf("%v failed: code=%d err=%s", helpArgs, code, f.errOut.String())
		}
		if !strings.Contains(f.out.String(), "usage: agy-swap colab") {
			t.Fatalf("%v did not print colab usage:\n%s", helpArgs, f.out.String())
		}
	}

	// `colab watch --once --json` emits valid NDJSON snapshot record.
	if code := f.run("", "colab", "watch", "--once", "--json"); code != 0 {
		t.Fatalf("colab watch --once --json failed: code=%d err=%s", code, f.errOut.String())
	}
	var watchRec struct {
		Type     string          `json:"type"`
		Snapshot *colab.Snapshot `json:"snapshot"`
	}
	if err := json.Unmarshal(f.out.Bytes(), &watchRec); err != nil {
		t.Fatalf("unmarshal watch --once --json: %v\n%s", err, f.out.String())
	}
	if watchRec.Type != "snapshot" || watchRec.Snapshot == nil || watchRec.Snapshot.Summary.TotalSlots != 2 {
		t.Fatalf("unexpected watch record: %+v", watchRec)
	}

	// `colab watch --once` text output.
	if code := f.run("", "colab", "watch", "--once"); code != 0 {
		t.Fatalf("colab watch --once failed: code=%d err=%s", code, f.errOut.String())
	}
	if !strings.Contains(f.out.String(), "COLAB FLEET") || !strings.Contains(f.out.String(), "train-a100") {
		t.Fatalf("watch --once missing fleet/GPU rows:\n%s", f.out.String())
	}
	if code := f.run("", "colab", "watch", "--once", "-v"); code != 0 {
		t.Fatalf("colab watch --once -v failed: code=%d err=%s", code, f.errOut.String())
	}
	if !strings.Contains(f.out.String(), "↳") {
		t.Fatalf("watch --once -v missing verbose sub-line:\n%s", f.out.String())
	}

	// `colab doctor` healthy text and JSON.
	if code := f.run("", "colab", "doctor"); code != 0 {
		t.Fatalf("colab doctor failed: code=%d err=%s out=%s", code, f.errOut.String(), f.out.String())
	}
	if !strings.Contains(f.out.String(), "COLAB DOCTOR") || !strings.Contains(f.out.String(), "Health: OK") {
		t.Fatalf("unexpected colab doctor output:\n%s", f.out.String())
	}

	if code := f.run("", "colab", "doctor", "--json"); code != 0 {
		t.Fatalf("colab doctor --json failed: code=%d err=%s", code, f.errOut.String())
	}
	var docEnv struct {
		Command string             `json:"command"`
		OK      bool               `json:"ok"`
		Data    colab.DoctorReport `json:"data"`
	}
	if err := json.Unmarshal(f.out.Bytes(), &docEnv); err != nil {
		t.Fatalf("unmarshal colab doctor --json: %v", err)
	}
	if !docEnv.OK || docEnv.Command != "colab doctor" || !docEnv.Data.Healthy {
		t.Fatalf("unexpected colab doctor json: %+v", docEnv)
	}

	// Invalid fallback proxy triggers unhealthy exit code 1 and OK:false in JSON.
	t.Setenv("AGY_SWAP_COLAB_FALLBACK_PROXY", "ftp://bad-proxy")
	if code := f.run("", "colab", "doctor", "--json"); code != 1 {
		t.Fatalf("expected exit 1 on invalid proxy in colab doctor, got %d", code)
	}
	var badDoc struct {
		OK   bool               `json:"ok"`
		Data colab.DoctorReport `json:"data"`
	}
	if err := json.Unmarshal(f.out.Bytes(), &badDoc); err != nil {
		t.Fatalf("unmarshal unhealthy doctor json: %v", err)
	}
	if badDoc.OK || badDoc.Data.Healthy || badDoc.Data.Errors == 0 {
		t.Fatalf("expected unhealthy report, got %+v", badDoc)
	}
}

func TestStatuslineColabBadgeAndDefaultUnchanged(t *testing.T) {
	env := setupIsolatedColabEnv(t)
	seedColabFixtureSlots(t, env)

	f := newCLIFixture(t, "alpha@example.com")
	f.a.vault = colabFailVault{t: t}
	f.a.colabRunner = func(_ context.Context, _ string, _ []string, _ []string) (string, string, int, error) {
		t.Fatal("statusline render --colab must never invoke live runner")
		return "", "", 1, nil
	}

	payload := `{"email":"alpha@example.com","remaining_percent":82}`
	if code := f.run(payload, "statusline", "render"); code != 0 {
		t.Fatalf("statusline render failed: code=%d err=%s", code, f.errOut.String())
	}
	defaultLine := strings.TrimSpace(f.out.String())
	wantDefault := "agy-swap · alpha@example.com · quota 82%"
	if defaultLine != wantDefault {
		t.Fatalf("default statusline changed: got %q, want %q", defaultLine, wantDefault)
	}

	if code := f.run(payload, "statusline", "render", "--colab"); code != 0 {
		t.Fatalf("statusline render --colab failed: code=%d err=%s", code, f.errOut.String())
	}
	colabLine := strings.TrimSpace(f.out.String())
	if !strings.HasPrefix(colabLine, wantDefault+" · GPUs 2 (") {
		t.Fatalf("statusline --colab = %q, want prefix %q", colabLine, wantDefault+" · GPUs 2 (")
	}
	if !strings.Contains(colabLine, "default:A100") || !strings.Contains(colabLine, "slot2:L4") {
		t.Fatalf("statusline --colab missing GPU details: %q", colabLine)
	}
}

func TestColabConfigKeysCompletionAndNonRegression(t *testing.T) {
	env := setupIsolatedColabEnv(t)

	f := newCLIFixture(t, "alpha@example.com")

	// Default config show must omit colab overrides when zero-valued.
	if code := f.run("", "config", "show"); code != 0 {
		t.Fatalf("config show failed: %s", f.errOut.String())
	}
	if strings.Contains(f.out.String(), `"colab"`) {
		t.Fatalf("zero-valued colab config polluted default config show:\n%s", f.out.String())
	}

	customAccounts := filepath.Join(env.root, "custom-accounts")
	customLedger := filepath.Join(env.root, "custom-ledger.json")
	for _, args := range [][]string{
		{"config", "set", "colab.accounts_dir", customAccounts},
		{"config", "set", "colab.ledger_path", customLedger},
		{"config", "set", "colab.fallback_proxy", "http://127.0.0.1:8080"},
		{"config", "set", "colab.live_timeout_seconds", "20"},
		{"config", "set", "colab.stale_after_seconds", "600"},
	} {
		if code := f.run("", args...); code != 0 {
			t.Fatalf("%v failed: code=%d err=%s", args, code, f.errOut.String())
		}
	}

	settings, err := f.a.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if settings.Colab.AccountsDir != customAccounts ||
		settings.Colab.LedgerPath != customLedger ||
		settings.Colab.FallbackProxy != "http://127.0.0.1:8080" ||
		settings.Colab.LiveTimeoutSeconds != 20 ||
		settings.Colab.StaleAfterSeconds != 600 {
		t.Fatalf("unexpected persisted colab settings: %+v", settings.Colab)
	}

	cfg := colabConfigFromSettings(settings, extendedOptions{Slot: "slot1"})
	if cfg.AccountsDir != customAccounts || cfg.LedgerPath != customLedger || cfg.FallbackProxy != "http://127.0.0.1:8080" ||
		cfg.LiveTimeout != 20*time.Second || cfg.StaleAfter != 600*time.Second || cfg.SlotFilter != "slot1" {
		t.Fatalf("colabConfigFromSettings mismatch: %+v", cfg)
	}

	// Clearing proxy with empty string must succeed.
	if code := f.run("", "config", "set", "colab.fallback_proxy", ""); code != 0 {
		t.Fatalf("clearing colab.fallback_proxy failed: %s", f.errOut.String())
	}

	// Invalid proxies and paths must be rejected.
	for _, bad := range [][]string{
		{"config", "set", "colab.fallback_proxy", "ftp://127.0.0.1:8080"},
		{"config", "set", "colab.fallback_proxy", "http://:8080"},
		{"config", "set", "colab.fallback_proxy", "http://127.0.0.1:"},
		{"config", "set", "colab.fallback_proxy", "http://user:pass@127.0.0.1:8080"},
		{"config", "set", "colab.fallback_proxy", "http://127.0.0.1:8080/path"},
		{"config", "set", "colab.fallback_proxy", "http://127.0.0.1:99999"},
		{"config", "set", "colab.fallback_proxy", "http://127.0.0.1:8080\n"},
		{"config", "set", "colab.fallback_proxy", "not-a-proxy"},
		{"config", "set", "colab.accounts_dir", "/tmp/bad\nline"},
		{"config", "set", "colab.accounts_dir", "/tmp/bad\tpath"},
		{"config", "set", "colab.ledger_path", "/tmp/bad\rpath"},
		{"config", "set", "colab.live_timeout_seconds", "1"},
		{"config", "set", "colab.stale_after_seconds", "10"},
	} {
		if code := f.run("", bad...); code == 0 {
			t.Fatalf("%v unexpectedly succeeded", bad)
		}
	}

	// Account filter must narrow both bound slots and unbound accounts.
	snap := colab.Snapshot{
		Slots: []colab.SlotInfo{
			{Slot: "default", Email: "alpha@example.com", AuthStatus: "ready"},
			{Slot: "slot2", Email: "beta@example.com", AuthStatus: "ready"},
		},
		Unbound: []colab.AccountRef{
			{Email: "alpha@example.com"},
			{Email: "gamma@example.com"},
		},
	}
	filtered := filterColabSnapshotByEmail(snap, "alpha@example.com")
	if len(filtered.Slots) != 1 || filtered.Slots[0].Slot != "default" {
		t.Fatalf("expected only alpha slot, got %+v", filtered.Slots)
	}
	if len(filtered.Unbound) != 1 || filtered.Unbound[0].Email != "alpha@example.com" {
		t.Fatalf("expected only alpha unbound account, got %+v", filtered.Unbound)
	}

	// Conflicting --slot and positional slot must return an error.
	if code := f.run("", "colab", "status", "--slot", "default", "slot2"); code == 0 {
		t.Fatalf("expected error on conflicting --slot and positional slot")
	}

	// Completion bash and powershell include colab.
	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		if code := f.run("", "completion", shell); code != 0 {
			t.Fatalf("completion %s failed: %s", shell, f.errOut.String())
		}
		if !strings.Contains(f.out.String(), "colab") {
			t.Fatalf("completion %s missing colab: %s", shell, f.out.String())
		}
	}
}

func TestColabWidthColumnsFallbackAndOverride(t *testing.T) {
	env := setupIsolatedColabEnv(t)
	seedColabFixtureSlots(t, env)

	f := newCLIFixture(t, "alpha@example.com")
	f.a.vault = colabFailVault{t: t}
	f.a.renderClock = func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }

	t.Setenv("COLUMNS", "145")
	if code := f.run("", "colab", "--no-color"); code != 0 {
		t.Fatalf("colab with COLUMNS=145 failed: code=%d err=%s", code, f.errOut.String())
	}
	if !strings.Contains(f.out.String(), strings.Repeat("─", 145)) {
		t.Fatalf("expected 145-col hairline from COLUMNS fallback:\n%s", f.out.String())
	}

	// Explicit --width overrides COLUMNS.
	if code := f.run("", "colab", "--no-color", "--width", "96"); code != 0 {
		t.Fatalf("colab with --width 96 failed: code=%d err=%s", code, f.errOut.String())
	}
	if !strings.Contains(f.out.String(), strings.Repeat("─", 96)) {
		t.Fatalf("expected 96-col hairline when --width overrides COLUMNS:\n%s", f.out.String())
	}

	// Invalid COLUMNS falls back to defaultRenderWidth (104).
	t.Setenv("COLUMNS", "not-a-number")
	if code := f.run("", "colab", "--no-color"); code != 0 {
		t.Fatalf("colab with invalid COLUMNS failed: code=%d err=%s", code, f.errOut.String())
	}
	if !strings.Contains(f.out.String(), strings.Repeat("─", 104)) {
		t.Fatalf("expected default 104-col hairline on invalid COLUMNS:\n%s", f.out.String())
	}
}

func TestColabJSONOutputsScrubInlineSecrets(t *testing.T) {
	t.Setenv("AGY_SWAP_COLAB_FALLBACK_PROXY", "")
	env := setupIsolatedColabEnv(t)
	seedColabFixtureSlots(t, env)

	f := newCLIFixture(t, "alpha@example.com")
	f.a.vault = colabFailVault{t: t}
	t.Setenv("AGY_SWAP_COLAB_FALLBACK_PROXY", "https://alice:topsecretpw@127.0.0.1:8888/badpath")

	if code := f.run("", "colab", "doctor", "--json"); code == 0 {
		t.Fatalf("expected invalid fallback proxy doctor --json to return non-zero")
	}
	out := f.out.String()
	if strings.Contains(out, "topsecretpw") {
		t.Fatalf("colab doctor --json leaked proxy password:\n%s", out)
	}
}

func TestColabWatchEventsOnlySkipsAltScreen(t *testing.T) {
	env := setupIsolatedColabEnv(t)
	seedColabFixtureSlots(t, env)
	f := newCLIFixture(t, "alpha@example.com")
	f.a.vault = colabFailVault{t: t}
	f.a.stdoutTTY = true
	f.a.renderClock = func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	code := f.a.cmdColabWatch(ctx, extendedOptions{EventsOnly: true, IntervalSet: true, Interval: time.Millisecond}, nil)
	if code != 0 {
		t.Fatalf("cmdColabWatch --events returned %d, err=%s", code, f.errOut.String())
	}
	if strings.Contains(f.out.String(), "\x1b[?1049h") || strings.Contains(f.out.String(), "\x1b[2J") {
		t.Fatalf("colab watch --events unexpectedly emitted alt-screen clear sequences:\n%q", f.out.String())
	}
}
