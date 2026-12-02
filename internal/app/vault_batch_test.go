package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type spyFallbackVault struct {
	data    map[string]string
	gets    atomic.Int32
	sets    atomic.Int32
	deletes atomic.Int32
}

func newSpyFallbackVault() *spyFallbackVault {
	return &spyFallbackVault{data: make(map[string]string)}
}

func (s *spyFallbackVault) Get(_ context.Context, ref string) (string, bool) {
	s.gets.Add(1)
	v, ok := s.data[ref]
	return v, ok
}

func (s *spyFallbackVault) Set(_ context.Context, ref, token string) bool {
	s.sets.Add(1)
	s.data[ref] = token
	return true
}

func (s *spyFallbackVault) Delete(_ context.Context, ref string) bool {
	s.deletes.Add(1)
	delete(s.data, ref)
	return true
}

func TestFileVaultSetManyBatchesAndFailsClosedOnCorruptJSON(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.json")
	v := NewFileAccountVault(path)

	if !v.Set(ctx, "account:existing@example.com", "orig-token") {
		t.Fatal("initial Set failed")
	}

	batch := map[string]string{
		"account:a@example.com":     "tok-a",
		"account:b@example.com":     "tok-b",
		"account:c@example.com":     "tok-c",
		"account:empty@example.com": "",
		"   ":                       "ignored",
	}
	res := vaultSetMany(ctx, v, batch)
	if !res["account:a@example.com"] || !res["account:b@example.com"] || !res["account:c@example.com"] {
		t.Fatalf("expected valid batch entries to succeed, got %#v", res)
	}
	if res["account:empty@example.com"] || res["   "] {
		t.Fatalf("expected empty token/ref entries to return false, got %#v", res)
	}

	// Reload in fresh vault instance to confirm single persisted file has all 4 keys.
	fresh := NewFileAccountVault(path)
	for ref, want := range map[string]string{
		"account:existing@example.com": "orig-token",
		"account:a@example.com":        "tok-a",
		"account:b@example.com":        "tok-b",
		"account:c@example.com":        "tok-c",
	} {
		got, ok := fresh.Get(ctx, ref)
		if !ok || got != want {
			t.Fatalf("ref %s: got %q ok=%v, want %q", ref, got, ok, want)
		}
	}

	// Corrupt vault.json must fail closed on SetMany.
	if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	failRes := vaultSetMany(ctx, v, map[string]string{"account:d@example.com": "tok-d"})
	if failRes["account:d@example.com"] {
		t.Fatal("SetMany must fail closed on corrupt vault.json")
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "{corrupt" {
		t.Fatalf("corrupt vault.json was overwritten: %q err=%v", string(raw), err)
	}
}

func TestFileVaultHasAndPlaintextDecryptCache(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.json")

	var decryptCalls atomic.Int32
	v := &fileAccountVault{
		path: path,
		protect: func(plain string) string {
			return "enc:" + plain
		},
		unprotect: func(stored string) (string, bool) {
			decryptCalls.Add(1)
			if !strings.HasPrefix(stored, "enc:") {
				return stored, stored != ""
			}
			return strings.TrimPrefix(stored, "enc:"), true
		},
	}

	// Seed via raw disk write so initial cache is cold.
	rawMap := map[string]string{
		"account:one@example.com": "enc:secret-1",
		"account:two@example.com": "enc:secret-2",
	}
	rawBytes, _ := json.Marshal(rawMap)
	if err := os.WriteFile(path, rawBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// Has() must check presence with ZERO decrypt calls.
	if !vaultHas(ctx, v, "account:one@example.com") {
		t.Fatal("expected Has true for account:one")
	}
	if vaultHas(ctx, v, "account:missing@example.com") {
		t.Fatal("expected Has false for missing account")
	}
	if got := decryptCalls.Load(); got != 0 {
		t.Fatalf("Has triggered %d decrypt calls, want 0", got)
	}

	// First Get decrypts once; repeated Gets hit plaintext cache with 0 extra decrypts.
	for i := 0; i < 5; i++ {
		got, ok := v.Get(ctx, "account:one@example.com")
		if !ok || got != "secret-1" {
			t.Fatalf("Get attempt %d = %q ok=%v, want secret-1", i, got, ok)
		}
	}
	if got := decryptCalls.Load(); got != 1 {
		t.Fatalf("expected 1 decrypt across 5 Gets of unchanged file, got %d", got)
	}

	// SetMany populates plaintext cache so immediate Get triggers 0 decrypts.
	res := v.SetMany(ctx, map[string]string{"account:three@example.com": "secret-3"})
	if !res["account:three@example.com"] {
		t.Fatal("SetMany failed")
	}
	if got, ok := v.Get(ctx, "account:three@example.com"); !ok || got != "secret-3" {
		t.Fatalf("Get after SetMany = %q ok=%v", got, ok)
	}
	if got := decryptCalls.Load(); got != 1 {
		t.Fatalf("expected 0 extra decrypts after SetMany, got total %d", got)
	}

	// External modification of vault.json invalidates plaintext cache and re-decrypts new value.
	rawMap["account:one@example.com"] = "enc:secret-1-rotated"
	rawBytes2, _ := json.Marshal(rawMap)
	if err := atomicWrite(path, rawBytes2, 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok := v.Get(ctx, "account:one@example.com")
	if !ok || got != "secret-1-rotated" {
		t.Fatalf("Get after external rotation = %q ok=%v, want secret-1-rotated", got, ok)
	}
	if got := decryptCalls.Load(); got != 2 {
		t.Fatalf("expected decrypt count 2 after external change, got %d", got)
	}
}

func TestHybridVaultSetSkipsFallbackDeleteAndLazyMigrationCleansFallback(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	primary := NewFileAccountVault(filepath.Join(dir, "vault.json"))
	fallback := newSpyFallbackVault()
	h := &hybridVault{primary: primary, fallback: fallback}

	// Routine Set and SetMany must NEVER call fallback.Delete (0 Keychain IPCs).
	if !h.Set(ctx, "account:a@example.com", "tok-a") {
		t.Fatal("h.Set failed")
	}
	res := vaultSetMany(ctx, h, map[string]string{
		"account:b@example.com": "tok-b",
		"account:c@example.com": "tok-c",
	})
	if !res["account:b@example.com"] || !res["account:c@example.com"] {
		t.Fatalf("h.SetMany failed: %#v", res)
	}
	if got := fallback.deletes.Load(); got != 0 {
		t.Fatalf("routine hybridVault.Set/SetMany called fallback.Delete %d times, want 0", got)
	}
	if got := fallback.gets.Load(); got != 0 {
		t.Fatalf("routine Set/SetMany touched fallback.Get %d times, want 0", got)
	}

	// Has() on primary entries must not touch OS fallback at all.
	if !vaultHas(ctx, h, "account:a@example.com") || !vaultHas(ctx, h, "account:b@example.com") {
		t.Fatal("vaultHas failed for primary entries")
	}
	if got := fallback.gets.Load(); got != 0 {
		t.Fatalf("vaultHas on primary entries queried fallback %d times, want 0", got)
	}

	// Legacy entry in fallback: Get lazily promotes to primary AND deletes from fallback.
	fallback.data["account:legacy@example.com"] = "legacy-tok"
	val, ok := h.Get(ctx, "account:legacy@example.com")
	if !ok || val != "legacy-tok" {
		t.Fatalf("lazy fallback Get failed: %q ok=%v", val, ok)
	}
	if got := fallback.deletes.Load(); got != 1 {
		t.Fatalf("expected 1 fallback.Delete during lazy migration, got %d", got)
	}
	if _, stillInFallback := fallback.data["account:legacy@example.com"]; stillInFallback {
		t.Fatal("legacy entry still present in fallback after lazy migration")
	}

	// Explicit Delete must clean both primary and fallback.
	fallback.data["account:a@example.com"] = "stale-copy"
	if !h.Delete(ctx, "account:a@example.com") {
		t.Fatal("h.Delete failed")
	}
	if got := fallback.deletes.Load(); got != 2 {
		t.Fatalf("expected explicit Delete to call fallback.Delete, total deletes=%d", got)
	}
	if vaultHas(ctx, h, "account:a@example.com") {
		t.Fatal("deleted entry still reported present")
	}
}

func TestVaultHelpersFallbackForBasicAccountVault(t *testing.T) {
	ctx := context.Background()
	basic := newMemoryVault()

	res := vaultSetMany(ctx, basic, map[string]string{
		"account:x@example.com": "tok-x",
		"account:y@example.com": "tok-y",
	})
	if !res["account:x@example.com"] || !res["account:y@example.com"] {
		t.Fatalf("vaultSetMany fallback failed: %#v", res)
	}
	if !vaultHas(ctx, basic, "account:x@example.com") {
		t.Fatal("vaultHas fallback returned false for existing key")
	}
	if vaultHas(ctx, basic, "account:missing@example.com") {
		t.Fatal("vaultHas fallback returned true for missing key")
	}
	if vaultHas(ctx, nil, "account:x@example.com") {
		t.Fatal("vaultHas(nil) must return false")
	}
}
