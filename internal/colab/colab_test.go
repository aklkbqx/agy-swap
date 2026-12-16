package colab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestDefaultAndResolveConfigAndWatchPaths(t *testing.T) {
	t.Setenv("AGY_SWAP_COLAB_FALLBACK_PROXY", "")
	t.Setenv("AGY_SWAP_COLAB_DIR", "")
	t.Setenv("AGY_SWAP_COLAB_ACCOUNTS_DIR", "")
	t.Setenv("AGY_SWAP_COLAB_HISTORY_DIR", "")
	t.Setenv("AGY_SWAP_COLAB_LEDGER_PATH", "")
	t.Setenv("AGY_SWAP_COLAB_CACHE_PATH", "")
	t.Setenv("AGY_SWAP_COLAB_BIN", "")
	t.Setenv("AGY_SWAP_COLAB_SLOT_BIN", "")

	def := DefaultConfig()
	if def.FallbackProxy != "" {
		t.Fatalf("expected empty default FallbackProxy, got %q", def.FallbackProxy)
	}
	if def.ColabBin != "colab" || def.ColabSlotBin != "colab-slot" {
		t.Fatalf("unexpected default bins: %q / %q", def.ColabBin, def.ColabSlotBin)
	}
	if def.LiveTimeout != DefaultLiveTimeout || def.StaleAfter != DefaultStaleAfter {
		t.Fatalf("unexpected default durations: %v / %v", def.LiveTimeout, def.StaleAfter)
	}

	tmp := t.TempDir()
	colabDir := filepath.Join(tmp, "colab-cli")
	accountsDir := filepath.Join(tmp, "accounts")
	slot2Dir := filepath.Join(accountsDir, "slot2")
	hiddenDir := filepath.Join(accountsDir, ".hidden")
	histDir := filepath.Join(colabDir, "history")
	ledgerPath := filepath.Join(tmp, "ledger.json")

	for _, dir := range []string{colabDir, slot2Dir, hiddenDir, histDir} {
		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			t.Fatalf("mkdir %s: %v", dir, mkErr)
		}
	}
	if writeErr := os.WriteFile(ledgerPath, []byte(`{"sessions":[]}`), 0o600); writeErr != nil {
		t.Fatalf("write ledger: %v", writeErr)
	}

	t.Setenv("AGY_SWAP_COLAB_DIR", colabDir)
	t.Setenv("AGY_SWAP_COLAB_ACCOUNTS_DIR", accountsDir)
	t.Setenv("AGY_SWAP_COLAB_LEDGER_PATH", ledgerPath)
	t.Setenv("AGY_SWAP_COLAB_FALLBACK_PROXY", "http://127.0.0.1:8888")

	resolved := ResolveConfig(Config{})
	if resolved.HistoryDir != histDir {
		t.Fatalf("expected derived HistoryDir %q, got %q", histDir, resolved.HistoryDir)
	}
	if resolved.FallbackProxy != "http://127.0.0.1:8888" {
		t.Fatalf("expected env FallbackProxy, got %q", resolved.FallbackProxy)
	}

	paths := WatchPaths(resolved)
	for _, expected := range []string{colabDir, accountsDir, slot2Dir, histDir, ledgerPath} {
		if !slices.Contains(paths, expected) {
			t.Fatalf("WatchPaths missing %q in %v", expected, paths)
		}
	}
	if slices.Contains(paths, hiddenDir) {
		t.Fatalf("WatchPaths should skip hidden dir %q", hiddenDir)
	}
}

func TestDiscoverLocalNaturalSortPermissionsAndSecretScrub(t *testing.T) {
	tmp := t.TempDir()
	colabDir := filepath.Join(tmp, "colab-cli")
	accountsDir := filepath.Join(tmp, "colab-cli-accounts")
	histDir := filepath.Join(colabDir, "history")
	cachePath := filepath.Join(tmp, "cache", "meta_cache.json")
	ledgerPath := filepath.Join(tmp, "ledger.json")

	mustMkdir(t, colabDir, 0o755)
	mustMkdir(t, histDir, 0o700)
	mustMkdir(t, accountsDir, 0o700)

	// Isolated slots out of order + hidden dir.
	mustMkdir(t, filepath.Join(accountsDir, ".git"), 0o700)
	slot10Dir := filepath.Join(accountsDir, "slot10")
	slot2Dir := filepath.Join(accountsDir, "slot2")
	slot3Dir := filepath.Join(accountsDir, "slot3")
	slot4Dir := filepath.Join(accountsDir, "slot4")
	mustMkdir(t, slot10Dir, 0o700)
	mustMkdir(t, slot2Dir, 0o700)
	mustMkdir(t, slot3Dir, 0o755) // Intentional bad permission on Unix.
	mustMkdir(t, slot4Dir, 0o700)

	// Unreadable 0000 adc.json in slot2 proves os.Stat-only (never opened/read) and zero secret leak.
	slot2ADC := filepath.Join(slot2Dir, "adc.json")
	mustWriteFile(t, slot2ADC, `{"client_secret":"ya29.supersecret_adc_token","refresh_token":"1//secret_rt"}`, 0o000)
	t.Cleanup(func() { _ = os.Chmod(slot2ADC, 0o600) })

	// slot10 ready with 0600 adc.json.
	mustWriteFile(t, filepath.Join(slot10Dir, "adc.json"), `{"type":"authorized_user"}`, 0o600)

	// slot3 pending auth.
	mustWriteFile(t, filepath.Join(slot3Dir, ".oauth_pending.json"), `{"state":"pending"}`, 0o600)

	// Fake JWT token in sessions.json must be strictly scrubbed/ignored.
	fakeJWT := "eyJhbGciOiJSUzI1NiJ9.supersecret_jwt_payload.sig"
	sessionsJSON := fmt.Sprintf(`{
		"proj-test-l4-1a2b": {
			"name": "proj-test-l4-1a2b",
			"endpoint": "gpu-l4-s-abc123",
			"accelerator": "L4",
			"variant": "GPU",
			"machine_shape": "STANDARD",
			"token": %q,
			"token_expires_at": "2026-12-08T10:00:00Z",
			"url": "https://8080-gpu-l4-s-abc123.asia-southeast1.prod.r.colab.dev/?authuser=0",
			"last_execution": ["train.py", null, "2026-12-08 15:55:00"],
			"running": null
		}
	}`, fakeJWT)
	mustWriteFile(t, filepath.Join(slot2Dir, "sessions.json"), sessionsJSON, 0o600)

	// Verify saveMetaCache scrubs forbidden secrets.
	if saveErr := saveMetaCache(cachePath, metaCache{
		SchemaVersion: SchemaVersion,
		Slots: map[string]cachedSlotMeta{
			"slot10": {Email: "ten@example.com"},
		},
	}); saveErr != nil {
		t.Fatalf("saveMetaCache failed: %v", saveErr)
	}
	rawScrubbed := ScrubSecrets(map[string]any{
		"email":         "a@example.com",
		"token":         fakeJWT,
		"refresh_token": "1//secret_rt",
		"nested": map[string]any{
			"authorization": "Bearer xyz",
			"safe":          "ok",
		},
	})
	scrubBytes, scrubErr := json.Marshal(rawScrubbed)
	if scrubErr != nil {
		t.Fatalf("marshal scrubbed: %v", scrubErr)
	}
	for _, forbidden := range []string{fakeJWT, "1//secret_rt", "Bearer xyz", "refresh_token", "authorization"} {
		if strings.Contains(string(scrubBytes), forbidden) {
			t.Fatalf("ScrubSecrets leaked %q in %s", forbidden, string(scrubBytes))
		}
	}

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	cfg := Config{
		DefaultColabDir: colabDir,
		AccountsDir:     accountsDir,
		HistoryDir:      histDir,
		LedgerPath:      ledgerPath,
		MetaCachePath:   cachePath,
		Clock:           func() time.Time { return now },
	}
	snap := DiscoverLocal(cfg, nil)

	gotSlots := make([]string, 0, len(snap.Slots))
	for _, s := range snap.Slots {
		gotSlots = append(gotSlots, s.Slot)
	}
	wantSlots := []string{"default", "slot2", "slot3", "slot4", "slot10"}
	if !slices.Equal(gotSlots, wantSlots) {
		t.Fatalf("natural slot order mismatch: got %v, want %v", gotSlots, wantSlots)
	}

	if snap.Slots[0].AuthType != "oauth2_keyring" || snap.Slots[0].AuthStatus != "ready" {
		t.Fatalf("unexpected default slot auth: %+v", snap.Slots[0])
	}
	if snap.Slots[1].AuthStatus != "ready" {
		t.Fatalf("slot2 with 0000 adc.json must be ready via os.Stat, got %q", snap.Slots[1].AuthStatus)
	}
	if snap.Slots[2].AuthStatus != "pending_auth" {
		t.Fatalf("slot3 should be pending_auth, got %q", snap.Slots[2].AuthStatus)
	}
	if snap.Slots[3].AuthStatus != "unconfigured" {
		t.Fatalf("slot4 should be unconfigured, got %q", snap.Slots[3].AuthStatus)
	}

	if runtime.GOOS != "windows" {
		// slot2 has 0000 adc.json (!= 0600) and slot3 has 0755 dir (!= 0700).
		if len(snap.Slots[1].PermissionWarnings) == 0 {
			t.Fatalf("expected permission warning on slot2 0000 adc.json")
		}
		if len(snap.Slots[2].PermissionWarnings) == 0 {
			t.Fatalf("expected permission warning on slot3 0755 dir")
		}
	}

	if len(snap.Slots[1].GPUs) != 1 || snap.Slots[1].GPUs[0].Region != "asia-southeast1" {
		t.Fatalf("unexpected slot2 GPU projection: %+v", snap.Slots[1].GPUs)
	}

	snapJSON, marshalErr := json.Marshal(snap)
	if marshalErr != nil {
		t.Fatalf("marshal snapshot: %v", marshalErr)
	}
	for _, leak := range []string{fakeJWT, "supersecret_jwt_payload", "ya29.supersecret_adc_token", "colab.dev"} {
		if strings.Contains(string(snapJSON), leak) {
			t.Fatalf("Snapshot JSON leaked secret/URL %q", leak)
		}
	}
}

func TestDiscoverLocalCacheReadmeAccountsAndLedger(t *testing.T) {
	tmp := t.TempDir()
	colabDir := filepath.Join(tmp, "colab-cli")
	accountsDir := filepath.Join(tmp, "accounts")
	slot2Dir := filepath.Join(accountsDir, "slot2")
	slot3Dir := filepath.Join(accountsDir, "slot3")
	cachePath := filepath.Join(tmp, "meta_cache.json")
	ledgerPath := filepath.Join(tmp, "ledger.json")

	mustMkdir(t, colabDir, 0o700)
	mustMkdir(t, slot2Dir, 0o700)
	mustMkdir(t, slot3Dir, 0o700)

	slot2ADC := filepath.Join(slot2Dir, "adc.json")
	slot3ADC := filepath.Join(slot3Dir, "adc.json")
	mustWriteFile(t, slot2ADC, `{"ok":1}`, 0o600)
	mustWriteFile(t, slot3ADC, `{"ok":2}`, 0o600)

	adc2Info, statErr := os.Stat(slot2ADC)
	if statErr != nil {
		t.Fatalf("stat adc2: %v", statErr)
	}
	fp2 := fmt.Sprintf("%d:%d", adc2Info.ModTime().UnixNano(), adc2Info.Size())

	// README fallback emails.
	readme := `| Slot | Mode | Auth | Email | Dir |
|---|---|---|---|---|
| ` + "`default`" + ` | colab | OAuth2 | Primary@Example.com | ~/.config/colab-cli/ |
| ` + "`slot2`" + ` | colab-slot | ADC | readme2@example.com | ~/.config/colab-cli-accounts/slot2/ |
| ` + "`slot3`" + ` | colab-slot | ADC | three@example.com | ~/.config/colab-cli-accounts/slot3/ |
`
	mustWriteFile(t, filepath.Join(accountsDir, "README.md"), readme, 0o600)

	// Cache matches slot2 fingerprint, mismatches slot3 fingerprint.
	cachedUnits := 125.5
	if saveErr := saveMetaCache(cachePath, metaCache{
		SchemaVersion: SchemaVersion,
		Slots: map[string]cachedSlotMeta{
			"slot2": {
				Email:       "cached2@example.com",
				Fingerprint: fp2,
				Usage:       &UsageInfo{BalanceUnits: &cachedUnits},
			},
			"slot3": {
				Email:       "stale-cached3@example.com",
				Fingerprint: "1:99999",
			},
		},
	}); saveErr != nil {
		t.Fatalf("saveMetaCache: %v", saveErr)
	}

	mustWriteFile(t, filepath.Join(slot2Dir, "sessions.json"), `{
		"proj-registered-a100-1111": {
			"name": "proj-registered-a100-1111",
			"endpoint": "gpu-a100-s-1111",
			"accelerator": "A100",
			"variant": "GPU",
			"token_expires_at": "2026-12-08T09:00:00Z"
		},
		"proj-unregistered-t4-2222": {
			"name": "proj-unregistered-t4-2222",
			"endpoint": "gpu-t4-s-2222",
			"accelerator": "T4",
			"variant": "GPU",
			"token_expires_at": "2026-12-08T15:00:00Z"
		}
	}`, 0o600)

	mustWriteFile(t, ledgerPath, `{
		"schema_version": "ai_shared.colab_gpu_ledger/1.0",
		"sessions": [
			{
				"session_name": "proj-registered-a100-1111",
				"endpoint_id": "gpu-a100-s-1111",
				"gpu_type": "A100",
				"account_slot": "slot2",
				"owner_agent": "antigravity",
				"owner_conversation_id": "conv-1",
				"project": "proj",
				"purpose": "training run",
				"status": "active",
				"created_at_utc": "2026-12-08T08:00:00Z",
				"do_not_touch_by_others": true
			},
			{
				"session_name": "proj-ghost-l4-3333",
				"endpoint_id": "gpu-l4-s-3333",
				"gpu_type": "L4",
				"account_slot": "slot3",
				"project": "proj",
				"purpose": "ghost check",
				"status": "active"
			}
		]
	}`, 0o600)

	accounts := []AccountRef{
		{Email: "primary@example.com", Active: true, Tier: "Google AI Pro", Index: 0},
		{Email: "cached2@example.com", Active: false, Tier: "Google AI Ultra", Index: 1},
		{Email: "unbound@example.com", Active: false, Tier: "Free", Index: 2},
	}

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	cfg := Config{
		DefaultColabDir: colabDir,
		AccountsDir:     accountsDir,
		LedgerPath:      ledgerPath,
		MetaCachePath:   cachePath,
		Clock:           func() time.Time { return now },
	}
	snap := DiscoverLocal(cfg, accounts)

	if snap.Slots[0].Email != "Primary@Example.com" || snap.Slots[0].EmailSource != "readme" || snap.Slots[0].Account == nil || !snap.Slots[0].Account.Active {
		t.Fatalf("unexpected default slot join: %+v", snap.Slots[0])
	}
	if snap.Slots[1].Email != "cached2@example.com" || snap.Slots[1].EmailSource != "cache" || snap.Slots[1].Usage.Source != "cache" {
		t.Fatalf("slot2 should use valid cache over readme: %+v", snap.Slots[1])
	}
	if snap.Slots[2].Email != "three@example.com" || snap.Slots[2].EmailSource != "readme" {
		t.Fatalf("slot3 fingerprint mismatch should fall back to readme, got %q (%q)", snap.Slots[2].Email, snap.Slots[2].EmailSource)
	}
	if len(snap.Unbound) != 1 || snap.Unbound[0].Email != "unbound@example.com" {
		t.Fatalf("expected 1 unbound account, got %+v", snap.Unbound)
	}

	// Verify ledger enrichment and ghost ledger_only entry.
	var regGPU *GPURental
	for i := range snap.Slots[1].GPUs {
		if snap.Slots[1].GPUs[i].SessionName == "proj-registered-a100-1111" {
			regGPU = &snap.Slots[1].GPUs[i]
		}
	}
	if regGPU == nil || regGPU.Project != "proj" || regGPU.SharingPolicy != "locked" {
		t.Fatalf("expected ledger enrichment on slot2 GPU, got %+v", regGPU)
	}
	if len(snap.Slots[2].GPUs) != 1 || snap.Slots[2].GPUs[0].Source != "ledger_only" {
		t.Fatalf("expected ledger_only ghost on slot3, got %+v", snap.Slots[2].GPUs)
	}

	codes := map[string]bool{}
	for _, a := range snap.Alerts {
		codes[a.Code] = true
	}
	for _, wantCode := range []string{"token_expired", "unregistered_gpu", "ledger_drift"} {
		if !codes[wantCode] {
			t.Fatalf("expected alert code %q in %+v", wantCode, snap.Alerts)
		}
	}
	// ledger_only must NOT be counted as active GPU.
	if snap.Summary.TotalRentedGPUs != 2 {
		t.Fatalf("expected 2 active rented GPUs (excluding ledger_only), got %d", snap.Summary.TotalRentedGPUs)
	}
}

func TestParseNvidiaSMISampleAllFormats(t *testing.T) {
	cases := []struct {
		name      string
		text      string
		queryCode string
		wantModel string
		wantUtil  float64
		wantUsed  float64
		wantTotal float64
		wantTemp  float64
		wantPower float64
	}{
		{
			name:      "header_csv_with_memory_free",
			text:      "name, utilization.gpu [%], memory.used [MiB], memory.free [MiB], temperature.gpu, power.draw [W]\nNVIDIA L4, 35 %, 4096 MiB, 18938 MiB, 52, 64.5 W",
			wantModel: "NVIDIA L4",
			wantUtil:  35,
			wantUsed:  4096,
			wantTotal: 23034,
			wantTemp:  52,
			wantPower: 64.5,
		},
		{
			name:      "json_wrapped_unitless",
			text:      `{"gpu": "NVIDIA A100-SXM4-40GB, 15, 1024, 40960"}`,
			wantModel: "NVIDIA A100-SXM4-40GB",
			wantUtil:  15,
			wantUsed:  1024,
			wantTotal: 40960,
		},
		{
			name:      "bracket_format",
			text:      "gpu=[42 %, 8192 MiB, 40960 MiB]",
			wantUtil:  42,
			wantUsed:  8192,
			wantTotal: 40960,
		},
		{
			name:      "prefixed_csv_rtx6000",
			text:      "gpu=NVIDIA RTX PRO 6000 Max-Q Workstation Edition, 0 %, 603 MiB, 97887 MiB, 37",
			wantModel: "NVIDIA RTX PRO 6000 Max-Q Workstation Edition",
			wantUtil:  0,
			wantUsed:  603,
			wantTotal: 97887,
			wantTemp:  37,
		},
		{
			name:      "prefixed_csv_memory_free_heuristic",
			text:      "GPU: NVIDIA A100-SXM4-40GB, 534 MiB, 39908 MiB, 0 %",
			wantModel: "NVIDIA A100-SXM4-40GB",
			wantUtil:  0,
			wantUsed:  534,
			wantTotal: 40442,
		},
		{
			name:      "unitless_noheader_nounits",
			text:      "NVIDIA A100-SXM4-40GB, 42, 18432, 40960, 62",
			wantModel: "NVIDIA A100-SXM4-40GB",
			wantUtil:  42,
			wantUsed:  18432,
			wantTotal: 40960,
			wantTemp:  62,
		},
		{
			name:      "kv_format",
			text:      "util=77% mem=603/97887MiB temp=37C",
			wantUtil:  77,
			wantUsed:  603,
			wantTotal: 97887,
			wantTemp:  37,
		},
		{
			name: "ascii_box_table",
			text: `+-----------------------------------------------------------------------------------------+
| NVIDIA-SMI 550.54.15              Driver Version: 550.54.15      CUDA Version: 12.4     |
|-------------------------------+----------------------+----------------------+
| GPU  Name                 Persistence-M | Bus-Id          Disp.A | Volatile Uncorr. ECC |
| Fan  Temp   Perf          Pwr:Usage/Cap |           Memory-Usage | GPU-Util  Compute M. |
|=========================================+======================+======================|
|   0  NVIDIA A100-SXM4-40GB          Off |   00000000:00:04.0 Off |                    0 |
| N/A   58C    P0            180W /  400W |  18432MiB / 40960MiB |     68%      Default |
+-----------------------------------------+----------------------+----------------------+`,
			wantModel: "NVIDIA A100-SXM4-40GB",
			wantUtil:  68,
			wantUsed:  18432,
			wantTotal: 40960,
			wantTemp:  58,
			wantPower: 180,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseNvidiaSMISample(tc.text, tc.queryCode)
			if len(got) == 0 {
				t.Fatalf("ParseNvidiaSMISample returned nil/empty")
			}
			if tc.wantModel != "" && got["gpu_model"] != tc.wantModel {
				t.Fatalf("gpu_model: got %v, want %q", got["gpu_model"], tc.wantModel)
			}
			if got["gpu_util_pct"] != tc.wantUtil {
				t.Fatalf("gpu_util_pct: got %v, want %v", got["gpu_util_pct"], tc.wantUtil)
			}
			if got["vram_used_mib"] != tc.wantUsed {
				t.Fatalf("vram_used_mib: got %v, want %v", got["vram_used_mib"], tc.wantUsed)
			}
			if got["vram_total_mib"] != tc.wantTotal {
				t.Fatalf("vram_total_mib: got %v, want %v", got["vram_total_mib"], tc.wantTotal)
			}
			if tc.wantTemp > 0 && got["temp_c"] != tc.wantTemp {
				t.Fatalf("temp_c: got %v, want %v", got["temp_c"], tc.wantTemp)
			}
			if tc.wantPower > 0 && got["power_w"] != tc.wantPower {
				t.Fatalf("power_w: got %v, want %v", got["power_w"], tc.wantPower)
			}
		})
	}
}

func TestCollectGPULoadProgressiveTailAndLocalExecTime(t *testing.T) {
	tmp := t.TempDir()
	histDir := filepath.Join(tmp, "history")
	mustMkdir(t, histDir, 0o700)

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sampleTS := now.Add(-2 * time.Minute).Format(time.RFC3339)

	// Record 1: nvidia-smi output before >300 KiB trailing upload record.
	rec1 := map[string]any{
		"event_type": "execution",
		"timestamp":  sampleTS,
		"code":       "nvidia-smi --query-gpu=name,utilization.gpu,memory.used,memory.total --format=csv,noheader",
		"outputs": []map[string]any{
			{"output_type": "stream", "name": "stdout", "text": "NVIDIA L4, 0 %, 4200 MiB, 23034 MiB"},
		},
	}
	rec1Bytes, rec1Err := json.Marshal(rec1)
	if rec1Err != nil {
		t.Fatalf("marshal rec1: %v", rec1Err)
	}

	// Record 2: >320 KiB trailing record with huge code/base64 payload and host path in local.
	hugePayload := strings.Repeat("A", 320*1024)
	rec2 := map[string]any{
		"event_type": "execution",
		"timestamp":  now.Add(-1 * time.Minute).Format(time.RFC3339),
		"op":         "upload",
		"local":      "/home/alice/secret_workspace/model.bin",
		"remote":     "/content/model.bin",
		"code":       "data = '" + hugePayload + "'",
	}
	rec2Bytes, rec2Err := json.Marshal(rec2)
	if rec2Err != nil {
		t.Fatalf("marshal rec2: %v", rec2Err)
	}

	histPath := filepath.Join(histDir, "sess-tail-l4-1234.jsonl")
	mustWriteFile(t, histPath, string(rec1Bytes)+"\n"+string(rec2Bytes)+"\n", 0o600)

	rental := GPURental{
		Slot:        "slot2",
		SessionName: "sess-tail-l4-1234",
		GPUType:     "L4",
	}
	load := CollectGPULoad(rental, histDir, now, 15*time.Minute)
	if load.TelemetrySource != "history" {
		t.Fatalf("expected telemetry_source=history, got %q", load.TelemetrySource)
	}
	if load.Status != "warm" {
		t.Fatalf("expected status=warm (VRAM 4200 MiB, util 0%%), got %q", load.Status)
	}
	if load.VRAMUsedMiB == nil || *load.VRAMUsedMiB != 4200 {
		t.Fatalf("expected VRAMUsedMiB=4200 from progressive 1MiB window, got %v", load.VRAMUsedMiB)
	}
	if strings.Contains(load.LastActivity, "/home/alice") {
		t.Fatalf("LastActivity leaked raw host path: %q", load.LastActivity)
	}

	// Verify naive local LastExecAt uses time.Local and triggers stale when older than staleAfter.
	localNow := time.Now().In(time.Local)
	naiveOld := localNow.Add(-30 * time.Minute).Format("2006-01-02 15:04:05")
	staleRental := GPURental{
		Slot:           "slot2",
		SessionName:    "no-history-session",
		GPUType:        "T4",
		LastExecTarget: "/home/alice/train.py",
		LastExecAt:     naiveOld,
	}
	staleLoad := CollectGPULoad(staleRental, histDir, localNow.UTC(), 15*time.Minute)
	if !staleLoad.Stale || staleLoad.Status != "stale" {
		t.Fatalf("expected stale=true, status=stale for 30m old naive local LastExecAt, got stale=%t status=%q", staleLoad.Stale, staleLoad.Status)
	}
	if strings.Contains(staleLoad.LastActivity, "/home/alice") {
		t.Fatalf("LastActivity leaked host path: %q", staleLoad.LastActivity)
	}

	// Keepalive log overrides older history when newer.
	kaPath := filepath.Join(tmp, "keepalive.log")
	kaTS := now.Add(-30 * time.Second).Format(time.RFC3339)
	mustWriteFile(t, kaPath, kaTS+" util=85% mem=18000/23034MiB temp=66C\n", 0o600)
	rental.KeepaliveLog = kaPath
	kaLoad := CollectGPULoad(rental, histDir, now, 15*time.Minute)
	if kaLoad.TelemetrySource != "keepalive_log" || kaLoad.Status != "busy" {
		t.Fatalf("expected keepalive_log busy override, got source=%q status=%q", kaLoad.TelemetrySource, kaLoad.Status)
	}
}

func TestRunColabCommandAllowlistEphemeralConfigAndProxyRetry(t *testing.T) {
	tmp := t.TempDir()
	slotDir := filepath.Join(tmp, "accounts", "slot2")
	mustMkdir(t, slotDir, 0o700)
	realSessPath := filepath.Join(slotDir, "sessions.json")
	realSessBody := `{"keep-me":{"name":"keep-me","endpoint":"gpu-l4-s-keep"}}`
	mustWriteFile(t, realSessPath, realSessBody, 0o600)
	mustWriteFile(t, filepath.Join(slotDir, "adc.json"), `{}`, 0o600)

	slot := SlotInfo{
		Slot:         "slot2",
		AuthType:     "adc",
		AuthStatus:   "ready",
		ConfigDir:    slotDir,
		SessionsFile: realSessPath,
	}

	called := false
	blockedRunner := func(_ context.Context, _ string, _ []string, _ []string) (string, string, int, error) {
		called = true
		return "", "", 0, nil
	}
	for _, badCmd := range []string{"exec", "stop", "restart-kernel", "new", "rm", "upload", "status"} {
		_, _, _, cmdErr := RunColabCommand(context.Background(), Config{}, slot, badCmd, blockedRunner)
		if cmdErr == nil {
			t.Fatalf("expected error for disallowed subcommand %q", badCmd)
		}
		if called {
			t.Fatalf("runner must not be called for disallowed subcommand %q", badCmd)
		}
	}

	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9000")
	t.Setenv("ALL_PROXY", "socks5h://127.0.0.1:1080")

	var attempts int
	var seenEnvs [][]string
	var seenArgs [][]string

	runner := func(_ context.Context, _ string, args []string, env []string) (string, string, int, error) {
		attempts++
		seenArgs = append(seenArgs, slices.Clone(args))
		seenEnvs = append(seenEnvs, slices.Clone(env))
		if attempts == 1 {
			return "", "ProxyError: 403 Forbidden tunnel", 1, errors.New("exit status 1")
		}
		return "[?] gpu-l4-s-keep | Hardware: L4 | Shape: STANDARD | Variant: GPU\n", "", 0, nil
	}

	cfg := Config{FallbackProxy: "http://127.0.0.1:8888"}
	out, _, code, runErr := RunColabCommand(context.Background(), cfg, slot, "sessions", runner)
	if runErr != nil || code != 0 {
		t.Fatalf("expected retry success, got code=%d err=%v", code, runErr)
	}
	if attempts != 2 {
		t.Fatalf("expected 2 attempts (primary + fallback retry), got %d", attempts)
	}
	if !strings.Contains(out, "gpu-l4-s-keep") {
		t.Fatalf("unexpected output: %q", out)
	}

	// Verify ephemeral --config was passed and NOT realSessPath.
	cfgIdx := slices.Index(seenArgs[0], "--config")
	if cfgIdx < 0 || cfgIdx+1 >= len(seenArgs[0]) {
		t.Fatalf("expected --config flag in args: %v", seenArgs[0])
	}
	passedCfg := seenArgs[0][cfgIdx+1]
	if passedCfg == realSessPath || !strings.Contains(passedCfg, "agy-swap-colab-probe-") {
		t.Fatalf("expected ephemeral config path, got %q", passedCfg)
	}
	if !slices.Contains(seenArgs[0], "--auth=adc") {
		t.Fatalf("expected --auth=adc in args: %v", seenArgs[0])
	}

	// Primary env must strip socks ALL_PROXY and inject GOOGLE_APPLICATION_CREDENTIALS.
	for _, kv := range seenEnvs[0] {
		if strings.HasPrefix(kv, "ALL_PROXY=") {
			t.Fatalf("expected socks ALL_PROXY stripped in primary env, got %q", kv)
		}
	}
	if !slices.Contains(seenEnvs[0], "GOOGLE_APPLICATION_CREDENTIALS="+filepath.Join(slotDir, "adc.json")) {
		t.Fatalf("expected GOOGLE_APPLICATION_CREDENTIALS in env")
	}
	if !slices.Contains(seenEnvs[1], "HTTPS_PROXY=http://127.0.0.1:8888") {
		t.Fatalf("expected FallbackProxy in retry env")
	}

	// Real sessions.json must remain untouched.
	afterBody, readErr := os.ReadFile(realSessPath)
	if readErr != nil || string(afterBody) != realSessBody {
		t.Fatalf("real sessions.json mutated! got %q, err=%v", string(afterBody), readErr)
	}
}

func TestRunColabCommandFallbackAfterPrimaryTimeout(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9000")
	slot := SlotInfo{Slot: "slot2", AuthType: "adc", ConfigDir: t.TempDir()}

	var attempts int
	runner := func(attemptCtx context.Context, _ string, _ []string, _ []string) (string, string, int, error) {
		attempts++
		if attempts == 1 {
			<-attemptCtx.Done()
			return "", "", -1, fmt.Errorf("%w (signal: killed)", attemptCtx.Err())
		}
		if attemptCtx.Err() != nil {
			t.Fatalf("fallback attempt received already-expired context: %v", attemptCtx.Err())
		}
		return "Email: recovered@example.com\n", "", 0, nil
	}

	cfg := Config{
		FallbackProxy: "http://127.0.0.1:8888",
		LiveTimeout:   30 * time.Millisecond,
	}
	out, _, code, runErr := RunColabCommand(context.Background(), cfg, slot, "whoami", runner)
	if runErr != nil || code != 0 {
		t.Fatalf("expected fallback after primary timeout to succeed, got code=%d err=%v", code, runErr)
	}
	if attempts != 2 {
		t.Fatalf("expected 2 attempts, got %d", attempts)
	}
	if email, ok := ParseWhoamiOutput(out); !ok || email != "recovered@example.com" {
		t.Fatalf("unexpected whoami output: %q", out)
	}
}

func TestProbeLiveConcurrentRaceForeignAndSummary(t *testing.T) {
	tmp := t.TempDir()
	accountsDir := filepath.Join(tmp, "accounts")
	cachePath := filepath.Join(tmp, "cache", "meta_cache.json")
	mustMkdir(t, accountsDir, 0o700)

	for i := 2; i <= 7; i++ {
		sdir := filepath.Join(accountsDir, fmt.Sprintf("slot%d", i))
		mustMkdir(t, sdir, 0o700)
		mustWriteFile(t, filepath.Join(sdir, "adc.json"), `{}`, 0o600)
	}
	mustWriteFile(t, filepath.Join(accountsDir, "slot2", "sessions.json"), `{
		"my-l4-1": {
			"name": "my-l4-1",
			"endpoint": "gpu-l4-s-slot2",
			"accelerator": "L4",
			"variant": "GPU"
		}
	}`, 0o600)

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	cfg := Config{
		DefaultColabDir: filepath.Join(tmp, "nonexistent-default"),
		AccountsDir:     accountsDir,
		HistoryDir:      filepath.Join(tmp, "history"),
		LedgerPath:      filepath.Join(tmp, "nonexistent-ledger.json"),
		MetaCachePath:   cachePath,
		Clock:           func() time.Time { return now },
	}

	var mu sync.Mutex
	var inFlight int32
	var maxInFlight int32

	runner := func(_ context.Context, _ string, args []string, env []string) (string, string, int, error) {
		cur := atomic.AddInt32(&inFlight, 1)
		mu.Lock()
		if cur > maxInFlight {
			maxInFlight = cur
		}
		mu.Unlock()
		time.Sleep(15 * time.Millisecond)
		defer atomic.AddInt32(&inFlight, -1)

		sub := args[len(args)-1]
		creds := ""
		for _, kv := range env {
			if strings.HasPrefix(kv, "GOOGLE_APPLICATION_CREDENTIALS=") {
				creds = kv
				break
			}
		}
		isSlot2 := strings.Contains(creds, string(filepath.Separator)+"slot2"+string(filepath.Separator))
		isSlot3 := strings.Contains(creds, string(filepath.Separator)+"slot3"+string(filepath.Separator))

		banner := "[colab] A new version of google-colab-cli is available! Run pip install -U google-colab-cli.\n"
		switch sub {
		case "whoami":
			if isSlot2 || isSlot3 {
				// Share same email between slot2 and slot3 to test compute unit deduplication.
				return banner + "Auth provider: adc\nEmail:         shared@example.com\n", "", 0, nil
			}
			return banner + "Auth provider: adc\nEmail:         other@example.com\n", "", 0, nil
		case "usage":
			if isSlot2 || isSlot3 {
				return banner + "Current balance: 1,000.50 compute units\nUsage rate: 2.33/hr\nActive assignments: 1\n", "", 0, nil
			}
			return banner + "Current balance: 500.25 compute units\nUsage rate: 0.00/hr\nActive assignments: 0\n", "", 0, nil
		case "sessions":
			if isSlot2 {
				return banner + "[?] gpu-l4-s-slot2 | Hardware: L4 | Shape: STANDARD | Variant: GPU\n" +
					"[?] gpu-a100-s-foreign | Hardware: A100 | Shape: STANDARD | Variant: GPU\n", "", 0, nil
			}
			return banner + "[colab] No active sessions found on server.\n", "", 0, nil
		default:
			return "", "unexpected", 1, errors.New("unexpected")
		}
	}

	accounts := []AccountRef{
		{Email: "shared@example.com", Active: true, Tier: "Google AI Pro", Index: 0},
	}
	snap := BuildSnapshot(context.Background(), cfg, accounts, true, runner)

	if !snap.LiveProbed {
		t.Fatalf("expected LiveProbed=true")
	}
	if maxInFlight > maxLiveProbeWorkers {
		t.Fatalf("concurrency exceeded max workers %d: got %d", maxLiveProbeWorkers, maxInFlight)
	}
	if snap.Summary.ForeignGPUs != 1 {
		t.Fatalf("expected 1 foreign GPU, got %d", snap.Summary.ForeignGPUs)
	}
	if snap.Summary.TotalRentedGPUs != 2 {
		t.Fatalf("expected 2 total GPUs (slot2 local+cloud + foreign), got %d", snap.Summary.TotalRentedGPUs)
	}
	// shared@example.com (1000.50) counted once + other@example.com (500.25) counted once = 1500.75.
	if snap.Summary.TotalComputeUnits == nil || *snap.Summary.TotalComputeUnits != 1500.75 {
		t.Fatalf("expected deduplicated TotalComputeUnits=1500.75, got %v", snap.Summary.TotalComputeUnits)
	}
	if snap.Slots[0].Email != "shared@example.com" || snap.Slots[0].EmailSource != "live" {
		t.Fatalf("expected live email on slot2, got %+v", snap.Slots[0])
	}

	// Verify persisted meta_cache.json works on subsequent offline DiscoverLocal.
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(cachePath)
		if statErr != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("expected meta_cache.json 0600, err=%v mode=%v", statErr, info)
		}
	}
	offline := DiscoverLocal(cfg, accounts)
	if offline.Slots[0].Email != "shared@example.com" || offline.Slots[0].EmailSource != "cache" {
		t.Fatalf("expected cached email on offline DiscoverLocal, got %+v", offline.Slots[0])
	}
}

func TestProbeLiveCacheRotationScrubAndVanishedLocalSession(t *testing.T) {
	tmp := t.TempDir()
	accountsDir := filepath.Join(tmp, "accounts")
	slotDir := filepath.Join(accountsDir, "slot2")
	cachePath := filepath.Join(tmp, "cache", "meta_cache.json")
	mustMkdir(t, slotDir, 0o700)
	mustMkdir(t, filepath.Dir(cachePath), 0o700)
	mustWriteFile(t, filepath.Join(slotDir, "adc.json"), `{"client_id":"rotated-cred-v2"}`, 0o600)
	mustWriteFile(t, filepath.Join(slotDir, "sessions.json"), `{
		"vanished-a100": {
			"name": "vanished-a100",
			"endpoint": "gpu-a100-s-gone",
			"accelerator": "A100",
			"variant": "GPU"
		}
	}`, 0o600)
	// Seed cache with previous account's fingerprint + usage balance.
	mustWriteFile(t, cachePath, `{
		"slots": {
			"slot2": {
				"email": "old-account@example.com",
				"fingerprint": "stale-fingerprint",
				"usage": {"balance_units": 999.99, "usage_rate_per_hr": 12.0, "source": "live"}
			}
		}
	}`, 0o600)

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	cfg := Config{
		DefaultColabDir: filepath.Join(tmp, "missing-default"),
		AccountsDir:     accountsDir,
		HistoryDir:      filepath.Join(tmp, "history"),
		LedgerPath:      filepath.Join(tmp, "missing-ledger.json"),
		MetaCachePath:   cachePath,
		Clock:           func() time.Time { return now },
	}
	snap := DiscoverLocal(cfg, nil)
	runner := func(_ context.Context, _ string, args []string, _ []string) (string, string, int, error) {
		sub := args[len(args)-1]
		switch sub {
		case "whoami":
			return "Email: new-account@example.com\n", "", 0, nil
		case "usage":
			return "", "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.secretpayload.sig failed at /home/alice/colab.py", 1, errors.New("exit status 1")
		case "sessions":
			return "[?] gpu-l4-s-new | Hardware: L4 | Shape: STANDARD | Variant: GPU\n", "", 0, nil
		default:
			return "", "", 1, errors.New("unexpected")
		}
	}

	probed := ProbeLive(context.Background(), snap, cfg, runner)
	if len(probed.Slots) != 1 {
		t.Fatalf("expected 1 slot, got %d", len(probed.Slots))
	}
	gotSlot := probed.Slots[0]
	if strings.Contains(gotSlot.ProbeError, "secretpayload") || strings.Contains(gotSlot.ProbeError, "/home/alice") {
		t.Fatalf("ProbeError leaked secret or home path: %q", gotSlot.ProbeError)
	}
	var sawStaleAlert bool
	for _, al := range probed.Alerts {
		if al.Code == "stale_local_session" && al.SessionName == "vanished-a100" {
			sawStaleAlert = true
		}
		if strings.Contains(al.Message, "secretpayload") || strings.Contains(al.Message, "/home/alice") {
			t.Fatalf("alert leaked secret or home path: %+v", al)
		}
	}
	if !sawStaleAlert {
		t.Fatalf("expected stale_local_session alert for vanished local session, alerts=%+v", probed.Alerts)
	}

	// Re-discover offline: new account must NOT inherit old account's 999.99 CU balance!
	offline := DiscoverLocal(cfg, nil)
	if offline.Slots[0].Email != "new-account@example.com" {
		t.Fatalf("expected rotated cached email, got %+v", offline.Slots[0])
	}
	if offline.Slots[0].Usage.BalanceUnits != nil {
		t.Fatalf("stale balance from previous account poisoned rotated credential cache: %+v", offline.Slots[0].Usage)
	}

	// Also verify meta_cache.json with `"slots": null` never panics on ProbeLive.
	mustWriteFile(t, cachePath, `{"slots": null}`, 0o600)
	_ = ProbeLive(context.Background(), DiscoverLocal(cfg, nil), cfg, runner)
}

func TestProbeLivePreservesCachedUsageOnTransientFailureAndUTF8ScrubSort(t *testing.T) {
	tmp := t.TempDir()
	accountsDir := filepath.Join(tmp, "accounts")
	slotDir := filepath.Join(accountsDir, "slot3")
	cachePath := filepath.Join(tmp, "cache", "meta_cache.json")
	mustMkdir(t, slotDir, 0o700)
	mustMkdir(t, filepath.Dir(cachePath), 0o700)
	mustWriteFile(t, filepath.Join(slotDir, "adc.json"), `{"client_id":"slot3-cred"}`, 0o600)

	// 1. Legacy cross-tool cache without `"fingerprint"` key + transient `usage` failure.
	mustWriteFile(t, cachePath, `{
		"slots": {
			"slot3": {
				"email": "slot3@example.com",
				"usage": {"balance_units": 425.1, "usage_rate_per_hr": 2.7, "source": "live"}
			}
		}
	}`, 0o600)

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	cfg := Config{
		DefaultColabDir: filepath.Join(tmp, "missing-default"),
		AccountsDir:     accountsDir,
		HistoryDir:      filepath.Join(tmp, "history"),
		LedgerPath:      filepath.Join(tmp, "missing-ledger.json"),
		MetaCachePath:   cachePath,
		Clock:           func() time.Time { return now },
	}
	longUTF8Err := "proxy socks5h://alice:s3cr3t@127.0.0.1:1080 refresh=1//0eAbCdEf_secret99 " + strings.Repeat("中", 130)
	runner := func(_ context.Context, _ string, args []string, _ []string) (string, string, int, error) {
		sub := args[len(args)-1]
		switch sub {
		case "whoami":
			return "Email: slot3@example.com\n", "", 0, nil
		case "usage":
			return "", longUTF8Err, 1, errors.New("exit status 1")
		case "sessions":
			return "[colab] No active sessions found on server.\n", "", 0, nil
		default:
			return "", "", 1, errors.New("unexpected")
		}
	}

	probed := ProbeLive(context.Background(), DiscoverLocal(cfg, nil), cfg, runner)
	if len(probed.Slots) != 1 {
		t.Fatalf("expected 1 slot, got %d", len(probed.Slots))
	}
	gotSlot := probed.Slots[0]
	if gotSlot.Usage.BalanceUnits == nil || *gotSlot.Usage.BalanceUnits != 425.1 {
		t.Fatalf("expected legacy cached CU balance 425.1 preserved on transient usage failure, got %+v", gotSlot.Usage)
	}
	if !utf8.ValidString(gotSlot.ProbeError) {
		t.Fatalf("ProbeError is invalid UTF-8 after truncation: %q", gotSlot.ProbeError)
	}
	if strings.Contains(gotSlot.ProbeError, "s3cr3t") || strings.Contains(gotSlot.ProbeError, "1//0eAbCdEf") {
		t.Fatalf("ProbeError leaked proxy credentials or refresh token: %q", gotSlot.ProbeError)
	}
	if !strings.Contains(gotSlot.ProbeError, "...") {
		t.Fatalf("expected truncated ProbeError suffix '...', got %q", gotSlot.ProbeError)
	}

	// Subsequent offline DiscoverLocal also retains 425.1 CU now that fingerprint was migrated.
	offline := DiscoverLocal(cfg, nil)
	if offline.Slots[0].Usage.BalanceUnits == nil || *offline.Slots[0].Usage.BalanceUnits != 425.1 {
		t.Fatalf("expected migrated cache CU balance 425.1 on offline DiscoverLocal, got %+v", offline.Slots[0].Usage)
	}

	// 2. Old fingerprint differs from current adc.json, but whoami confirms SAME email -> preserve CU!
	mustWriteFile(t, cachePath, `{
		"slots": {
			"slot3": {
				"email": "slot3@example.com",
				"fingerprint": "older-fingerprint-same-account",
				"usage": {"balance_units": 880.2, "usage_rate_per_hr": 9.7, "source": "live"}
			}
		}
	}`, 0o600)
	probedSame := ProbeLive(context.Background(), DiscoverLocal(cfg, nil), cfg, runner)
	if probedSame.Slots[0].Usage.BalanceUnits == nil || *probedSame.Slots[0].Usage.BalanceUnits != 880.2 {
		t.Fatalf("expected same-email CU balance 880.2 preserved when fingerprint changed, got %+v", probedSame.Slots[0].Usage)
	}

	// 3. rebindAccountsOnSnapshot sorts Unbound deterministically by (Index, Email).
	for iter := 0; iter < 20; iter++ {
		s := Snapshot{
			Slots: []SlotInfo{{Slot: "slot3", Email: "slot3@example.com"}},
			Unbound: []AccountRef{
				{Email: "z@example.com", Index: 2},
				{Email: "b@example.com", Index: 1},
				{Email: "a@example.com", Index: 1},
				{Email: "slot3@example.com", Index: 0},
			},
		}
		rebindAccountsOnSnapshot(&s)
		if len(s.Unbound) != 3 {
			t.Fatalf("expected 3 unbound accounts, got %+v", s.Unbound)
		}
		if s.Unbound[0].Email != "a@example.com" || s.Unbound[1].Email != "b@example.com" || s.Unbound[2].Email != "z@example.com" {
			t.Fatalf("iter %d: non-deterministic Unbound order: %+v", iter, s.Unbound)
		}
	}
}

func TestRunDoctorNoDoubleCountAndProxyValidation(t *testing.T) {
	tmp := t.TempDir()
	accountsDir := filepath.Join(tmp, "accounts")
	slot2Dir := filepath.Join(accountsDir, "slot2")
	mustMkdir(t, slot2Dir, 0o755)
	mustWriteFile(t, filepath.Join(slot2Dir, "adc.json"), `{}`, 0o644)

	cfg := Config{
		DefaultColabDir: filepath.Join(tmp, "missing-default"),
		AccountsDir:     accountsDir,
		MetaCachePath:   filepath.Join(tmp, "cache.json"),
		LedgerPath:      filepath.Join(tmp, "ledger.json"),
	}
	snap := DiscoverLocal(cfg, nil)
	report := RunDoctor(snap, cfg)

	if !report.Healthy {
		t.Fatalf("expected healthy=true when only warnings exist, got errors=%d", report.Errors)
	}
	if runtime.GOOS != "windows" {
		// slot2 has 2 permission warnings (dir 0755 + adc.json 0644); ensure NOT double-counted from Alerts!
		if report.Warnings != 2 {
			t.Fatalf("expected exactly 2 permission warnings (no double-count), got %d (checks=%+v)", report.Warnings, report.Checks)
		}
	}

	badProxyCfg := cfg
	badProxyCfg.FallbackProxy = "not-a-valid-proxy"
	badReport := RunDoctor(snap, badProxyCfg)
	if badReport.Healthy || badReport.Errors != 1 {
		t.Fatalf("expected invalid fallback proxy to produce 1 error, got healthy=%t errors=%d", badReport.Healthy, badReport.Errors)
	}
}

func TestLedgerDeduplicationAcrossSessionsAndInstances(t *testing.T) {
	tmp := t.TempDir()
	colabDir := filepath.Join(tmp, "colab-cli")
	accountsDir := filepath.Join(tmp, "accounts")
	slot2Dir := filepath.Join(accountsDir, "slot2")
	ledgerPath := filepath.Join(tmp, "ledger.json")

	mustMkdir(t, colabDir, 0o700)
	mustMkdir(t, slot2Dir, 0o700)
	mustWriteFile(t, filepath.Join(slot2Dir, "adc.json"), `{"ok":1}`, 0o600)

	// No local active GPUs in sessions.json.
	mustWriteFile(t, filepath.Join(colabDir, "sessions.json"), `{}`, 0o600)
	mustWriteFile(t, filepath.Join(slot2Dir, "sessions.json"), `{}`, 0o600)

	mustWriteFile(t, ledgerPath, `{
		"schema_version": "ai_shared.colab_gpu_ledger/1.0",
		"sessions": [
			{
				"session_name": "released-by-ep",
				"endpoint_id": "m-s-ep1111",
				"gpu_type": "A100",
				"account_slot": "default",
				"status": "stopped",
				"stopped_at_utc": "2026-12-08T02:24:37Z",
				"created_at_utc": "2026-12-08T00:48:10Z"
			},
			{
				"session_name": "released-no-ts",
				"endpoint_id": "m-s-ep2222",
				"gpu_type": "L4",
				"account_slot": "slot2",
				"status": "released"
			},
			{
				"session_name": "cross-linked-session",
				"endpoint_id": "m-s-ep3333",
				"gpu_type": "T4",
				"account_slot": "default",
				"status": "terminated",
				"updated_at_utc": "2026-12-08T03:00:00Z"
			},
			{
				"session_name": "reused-name-session",
				"endpoint_id": "m-s-old-ep",
				"gpu_type": "T4",
				"account_slot": "default",
				"status": "stopped",
				"stopped_at_utc": "2026-12-08T01:00:00Z"
			},
			{
				"session_name": "genuinely-active-ghost",
				"endpoint_id": "m-s-ghost999",
				"gpu_type": "A100",
				"account_slot": "slot2",
				"project": "orcasim",
				"status": "active",
				"created_at_utc": "2026-12-08T04:00:00Z"
			}
		],
		"instances": [
			{
				"session_name": "released-by-ep",
				"endpoint_id": "m-s-ep1111",
				"gpu_type": "A100",
				"account_slot": "default",
				"status": "active",
				"created_at_utc": "2026-12-08T00:48:10Z"
			},
			{
				"session_name": "released-no-ts",
				"endpoint_id": "m-s-ep2222",
				"gpu_type": "L4",
				"account_slot": "slot2",
				"status": "active",
				"created_at_utc": "2026-12-08T01:15:00Z"
			},
			{
				"session_name": "cross-linked-session",
				"gpu_type": "T4",
				"account_slot": "default",
				"status": "active",
				"created_at_utc": "2026-12-08T02:00:00Z"
			},
			{
				"session_name": "reused-name-session",
				"endpoint_id": "m-s-new-ep",
				"gpu_type": "L4",
				"account_slot": "default",
				"status": "active",
				"created_at_utc": "2026-12-08T05:00:00Z"
			}
		]
	}`, 0o600)

	now := time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)
	cfg := Config{
		DefaultColabDir: colabDir,
		AccountsDir:     accountsDir,
		LedgerPath:      ledgerPath,
		MetaCachePath:   filepath.Join(tmp, "cache.json"),
		Clock:           func() time.Time { return now },
	}

	snap := DiscoverLocal(cfg, nil)

	var driftSessions []string
	for _, a := range snap.Alerts {
		if a.Code == "ledger_drift" {
			driftSessions = append(driftSessions, a.SessionName)
		}
	}
	if len(driftSessions) != 2 {
		t.Fatalf("expected exactly 2 real ledger_drift alerts (genuinely-active-ghost + distinct endpoint reused-name-session), got %v (all alerts: %+v)", driftSessions, snap.Alerts)
	}
	wantDrift := map[string]bool{
		"genuinely-active-ghost": true,
		"reused-name-session":    true,
	}
	for _, sn := range driftSessions {
		if !wantDrift[sn] {
			t.Fatalf("unexpected false-positive ledger_drift for %q (got %v)", sn, driftSessions)
		}
	}
}

func TestLedgerStoppedSessionsOnlyZeroAlerts(t *testing.T) {
	tmp := t.TempDir()
	colabDir := filepath.Join(tmp, "colab-cli")
	accountsDir := filepath.Join(tmp, "accounts")
	ledgerPath := filepath.Join(tmp, "ledger.json")

	mustMkdir(t, colabDir, 0o700)
	mustMkdir(t, accountsDir, 0o700)
	mustWriteFile(t, filepath.Join(colabDir, "sessions.json"), `{}`, 0o600)

	mustWriteFile(t, ledgerPath, `{
		"sessions": [
			{
				"session_name": "old-t4",
				"endpoint_id": "m-s-old-t4",
				"gpu_type": "T4",
				"account_slot": "default",
				"status": "stopped",
				"stopped_at_utc": "2026-12-06T11:06:50Z",
				"created_at_utc": "2026-12-06T09:53:59Z"
			}
		],
		"instances": [
			{
				"session_name": "old-t4",
				"endpoint_id": "m-s-old-t4",
				"gpu_type": "T4",
				"account_slot": "default",
				"status": "active",
				"created_at_utc": "2026-12-06T09:53:59Z"
			}
		]
	}`, 0o600)

	cfg := Config{
		DefaultColabDir: colabDir,
		AccountsDir:     accountsDir,
		LedgerPath:      ledgerPath,
		MetaCachePath:   filepath.Join(tmp, "cache.json"),
		Clock:           func() time.Time { return time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC) },
	}
	snap := DiscoverLocal(cfg, nil)
	if len(snap.Alerts) != 0 {
		t.Fatalf("expected 0 alerts when stopped session suppresses stale active instance, got %+v", snap.Alerts)
	}
	if len(snap.Slots[0].GPUs) != 0 {
		t.Fatalf("expected 0 ghost GPUs, got %+v", snap.Slots[0].GPUs)
	}
}

func TestColabHardeningTraversalProxyUTF8AndLedgerEndpoint(t *testing.T) {
	tmp := t.TempDir()
	histDir := filepath.Join(tmp, "history")
	mustMkdir(t, histDir, 0o700)

	outsidePath := filepath.Join(tmp, "outside.jsonl")
	mustWriteFile(t, outsidePath, `{"event_type":"exec","timestamp":"2026-12-08T12:00:00Z","op":"secret-op","outputs":[{"text":"| 0 NVIDIA A100-SXM4-40GB On | 0000:00:04.0 Off |\n| 40% 42C P0 80W / 400W | 5000MiB / 40960MiB | 40% Default |\n"}]}`+"\n", 0o600)

	now := time.Date(2026, 12, 8, 12, 1, 0, 0, time.UTC)
	load := CollectGPULoad(GPURental{SessionName: "../outside"}, histDir, now, 15*time.Minute)
	if load.TelemetrySource != "none" || load.LastActivity != "" {
		t.Fatalf("path traversal SessionName must be ignored, got %+v", load)
	}

	colabDir := filepath.Join(tmp, "colab-cli")
	accountsDir := filepath.Join(tmp, "accounts")
	mustMkdir(t, colabDir, 0o700)
	mustMkdir(t, accountsDir, 0o700)

	for _, badProxy := range []string{
		"http://alice:super-secret-pass@127.0.0.1:8080",
		"http://alice:super-secret-pass@127.0.0.1:badport",
		"ftp://alice:super-secret-pass@127.0.0.1:8080",
	} {
		credProxyReport := RunDoctor(Snapshot{}, Config{
			DefaultColabDir: colabDir,
			AccountsDir:     accountsDir,
			MetaCachePath:   filepath.Join(tmp, "cache.json"),
			FallbackProxy:   badProxy,
		})
		if credProxyReport.Healthy || credProxyReport.Errors == 0 {
			t.Fatalf("expected invalid fallback proxy %q to fail doctor validation, got %+v", badProxy, credProxyReport)
		}
		for _, chk := range credProxyReport.Checks {
			if strings.Contains(chk.Message, "super-secret-pass") || strings.Contains(chk.Message, "alice:super-secret-pass") {
				t.Fatalf("doctor check leaked fallback proxy credentials for %q: %+v", badProxy, chk)
			}
		}
	}

	thaiLong := strings.Repeat("ทดสอบภาษาไทย", 12) + " ya29.c.very_secret_oauth_token https://bob:pw@proxy.local:8080"
	cleanAct := sanitizeActivityText(thaiLong)
	if !utf8.ValidString(cleanAct) {
		t.Fatalf("sanitizeActivityText produced invalid UTF-8: %q", cleanAct)
	}
	if strings.Contains(cleanAct, "very_secret") || strings.Contains(cleanAct, "bob:pw") {
		t.Fatalf("sanitizeActivityText failed to scrub secret: %q", cleanAct)
	}

	entries := []ledgerEntry{
		{SessionName: "train", EndpointID: "m-s-old-ep", AccountSlot: "default", Status: "stopped"},
		{SessionName: "train", EndpointID: "m-s-new-ep", AccountSlot: "default", Status: "active"},
	}
	idx := findMatchingLedgerIndex(&GPURental{SessionName: "train", EndpointID: "m-s-distinct-ep"}, "default", entries)
	if idx != -1 {
		t.Fatalf("findMatchingLedgerIndex must not match mismatched non-empty EndpointID via SessionName, got %d", idx)
	}
	idxNew := findMatchingLedgerIndex(&GPURental{SessionName: "train", EndpointID: "m-s-new-ep"}, "default", entries)
	if idxNew != 1 {
		t.Fatalf("findMatchingLedgerIndex want exact EndpointID match 1, got %d", idxNew)
	}
}

func mustMkdir(t *testing.T, dir string, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(dir, perm); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(dir, perm); err != nil {
			t.Fatalf("chmod %s: %v", dir, err)
		}
	}
}

func mustWriteFile(t *testing.T, path string, content string, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, perm); err != nil {
			t.Fatalf("chmod %s: %v", path, err)
		}
	}
}

func TestScrubSecretsRedactsExpandedInlineCredentialsAndSnapshot(t *testing.T) {
	raw := "Cookie: SID=abc123; SAPISID=xyz789 __Secure-1PSID=sec1 X-Colab-Runtime-Proxy-Token: ptok-999 " +
		"Authorization: Basic dXNlcjpwYXNzMTIz key=AIzaSyDummyGoogleApiKey123456789 " +
		"GOCSPX-DummyOAuthSecret9876 https://example.com/run?access_token=ya29.tokval&key=AIzaAnotherKey01234567890&token=t123"
	scrubbedStr, _ := ScrubSecrets(raw).(string)
	for _, secret := range []string{"abc123", "xyz789", "sec1", "ptok-999", "dXNlcjpwYXNzMTIz", "AIzaSyDummyGoogleApiKey123456789", "GOCSPX-DummyOAuthSecret9876", "ya29.tokval", "AIzaAnotherKey01234567890", "t123"} {
		if strings.Contains(scrubbedStr, secret) {
			t.Fatalf("ScrubSecrets leaked %q in %q", secret, scrubbedStr)
		}
	}

	snap := Snapshot{
		Slots: []SlotInfo{{
			Slot:       "default",
			ProbeError: "failed Cookie: SID=secretSID1 AIzaSyDummyGoogleApiKey123456789",
			GPUs: []GPURental{{
				LastExecTarget: "https://colab.dev/?token=secretQueryTok",
				Load:           GPULoadInfo{LastActivity: "curl -H 'Authorization: Basic dXNlcjpwYXNzMTIz'"},
			}},
		}},
		Alerts: []AlertItem{{Code: "probe_error", Message: "GOCSPX-DummyOAuthSecret9876"}},
	}
	cleanSnap := snap.Scrubbed()
	data, _ := json.Marshal(cleanSnap)
	for _, secret := range []string{"secretSID1", "AIzaSyDummyGoogleApiKey123456789", "secretQueryTok", "dXNlcjpwYXNzMTIz", "GOCSPX-DummyOAuthSecret9876"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("Snapshot.Scrubbed leaked %q in %s", secret, string(data))
		}
	}
}

func TestParseNvidiaSMITableAllowsNA(t *testing.T) {
	raw := `|   0  NVIDIA L4       On  | 00000000:00:04.0 Off |                    0 |
| N/A   N/A    P0     N/A /   N/A |    1024MiB / 23034MiB |     N/A      Default |`
	got := parseNvidiaSMITable(raw)
	if got == nil {
		t.Fatal("expected parseNvidiaSMITable with N/A columns to extract VRAM metrics")
	}
	if got["vram_used_mib"] != 1024.0 || got["vram_total_mib"] != 23034.0 {
		t.Fatalf("unexpected parsed VRAM: %+v", got)
	}
}

func TestParseKVSamplePerOperandUnits(t *testing.T) {
	s1 := parseKVSample("gpu util=18% mem=512MiB/16GiB temp=42C power=25W")
	if s1["vram_used_mib"] != 512.0 || s1["vram_total_mib"] != 16384.0 {
		t.Fatalf("mixed MiB/GiB misparsed: %+v", s1)
	}
	s2 := parseKVSample("mem=1.5/16GiB")
	if s2["vram_used_mib"] != 1536.0 || s2["vram_total_mib"] != 16384.0 {
		t.Fatalf("shared trailing GiB misparsed: %+v", s2)
	}
}

func TestParseHeaderAwareCSVUsesLatestValidRow(t *testing.T) {
	csvText := "utilization.gpu [%], memory.used [MiB], memory.total [MiB]\n10 %, 100 MiB, 16000 MiB\n85 %, 4096 MiB, 16000 MiB\n"
	got := parseHeaderAwareCSV(csvText)
	if got["gpu_util_pct"] != 85.0 || got["vram_used_mib"] != 4096.0 {
		t.Fatalf("expected latest CSV row metrics, got %+v", got)
	}
}

func TestParseBracketOrCSVTokensFirstPctWins(t *testing.T) {
	got := parseBracketOrCSVTokens("72%, 45%, 65C, 1200MiB, 16000MiB", "")
	if got["gpu_util_pct"] != 72.0 {
		t.Fatalf("expected first percentage token 72%% to win for gpu_util_pct, got %+v", got)
	}
}

func TestParseSessionsOutputIdleAndMergeReconcilesLedgerOnly(t *testing.T) {
	out := "[sess-1] ep-1 | Hardware: T4 | Shape: n1-standard-4 | Status: IDLE\n"
	rentals, ok := ParseSessionsOutput(out)
	if !ok || len(rentals) != 1 {
		t.Fatalf("ParseSessionsOutput failed: ok=%v rentals=%+v", ok, rentals)
	}
	if rentals[0].Running != "" || rentals[0].Load.Status != "idle" {
		t.Fatalf("expected idle status and empty Running, got Running=%q Load=%+v", rentals[0].Running, rentals[0].Load)
	}

	slot := &SlotInfo{
		Slot: "default",
		GPUs: []GPURental{
			{Slot: "default", EndpointID: "ep-1", SessionName: "ep-1", Source: "local", Running: "running", LedgerStatus: "active"},
			{Slot: "default", EndpointID: "ep-2", SessionName: "ep-2", Source: "ledger_only", LedgerStatus: "active", Project: "proj-x"},
		},
	}
	cloud := []GPURental{
		{Slot: "default", EndpointID: "ep-1", GPUType: "T4", Source: "cloud", Running: "", Load: GPULoadInfo{Status: "idle"}},
		{Slot: "default", EndpointID: "ep-2", GPUType: "L4", Source: "cloud", Running: "BUSY"},
	}
	merged, _ := mergeLiveSessions(slot, cloud, ResolveConfig(Config{}), time.Now())
	if len(merged) != 2 {
		t.Fatalf("expected 2 reconciled rentals (no duplicate ledger_only), got %d: %+v", len(merged), merged)
	}
	if merged[0].Running != "" {
		t.Fatalf("expected idle cloud session to clear stale localMatch.Running, got %q", merged[0].Running)
	}
	if merged[1].Source != "both" || merged[1].Project != "proj-x" {
		t.Fatalf("expected ledgerOnly ep-2 reconciled into live entry: %+v", merged[1])
	}
}

func TestColabSlotEmailRotationClearsCachedUsage(t *testing.T) {
	tmp := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	cachePath := filepath.Join(tmp, "meta-cache.json")
	if err := os.WriteFile(cachePath, []byte(`{
		"slots": {
			"default": {
				"email": "old@example.com",
				"fingerprint": "",
				"usage": {"balance_units": 99.5, "source": "live"}
			}
		}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := func(_ context.Context, _ string, args []string, _ []string) (string, string, int, error) {
		if len(args) > 0 && args[len(args)-1] == "whoami" {
			return "Auth provider: adc\nEmail:         new@example.com\n", "", 0, nil
		}
		return "", "usage failed", 1, nil
	}
	snap := Snapshot{
		Slots: []SlotInfo{{Slot: "default", AuthStatus: "ready", AuthType: "oauth"}},
	}
	out := ProbeLive(context.Background(), snap, Config{
		MetaCachePath: cachePath,
		Clock:         func() time.Time { return now },
	}, runner)
	if out.Slots[0].Email != "new@example.com" {
		t.Fatalf("Email = %q, want new@example.com", out.Slots[0].Email)
	}
	if out.Slots[0].Usage.BalanceUnits != nil {
		t.Fatalf("expected rotated account email to clear cached BalanceUnits from old account, got %v", *out.Slots[0].Usage.BalanceUnits)
	}
}
