package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A model the account cannot use is listed with a "-disabled" suffix; the
// catalog records it under its base id so a request for that model can skip
// the account.
func TestModelCatalogFromModelsSplitsAvailableAndDisabled(t *testing.T) {
	list := map[string]any{"models": map[string]any{
		"gemini-4-neon-disabled":   map[string]any{"displayName": "Gemini 4 Neon"},
		"gemini-4-argon-disabled":  map[string]any{},
		"gemini-4-hydrogen-high":   map[string]any{"quotaInfo": map[string]any{"remainingFraction": 0.5}},
		"claude-sonnet-4-6":        map[string]any{},
		"Not A Model Id!":          map[string]any{},
		"gemini-4-carbon":          map[string]any{},
		"gemini-4-carbon-disabled": map[string]any{}, // listed both ways: usable wins
	}}
	observed := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	catalog := modelCatalogFromModels(list, observed)
	if catalog == nil {
		t.Fatal("catalog is nil")
	}
	wantAvailable := []any{"claude-sonnet-4-6", "gemini-4-carbon", "gemini-4-hydrogen-high"}
	wantDisabled := []any{"gemini-4-argon", "gemini-4-neon"}
	if got := getSlice(catalog["available"]); !reflect.DeepEqual(got, wantAvailable) {
		t.Fatalf("available = %#v, want %#v", got, wantAvailable)
	}
	if got := getSlice(catalog["disabled"]); !reflect.DeepEqual(got, wantDisabled) {
		t.Fatalf("disabled = %#v, want %#v", got, wantDisabled)
	}
	if got := getString(catalog, "observed_at"); got != "2026-11-30T12:00:00Z" {
		t.Fatalf("observed_at = %q", got)
	}
	raw, _ := json.Marshal(catalog)
	if strings.Contains(string(raw), "displayName") || strings.Contains(string(raw), "quotaInfo") {
		t.Fatalf("catalog keeps more than model ids: %s", raw)
	}
}

func TestModelCatalogFromModelsIsNilWithoutModels(t *testing.T) {
	now := time.Now()
	if modelCatalogFromModels(nil, now) != nil || modelCatalogFromModels(map[string]any{}, now) != nil {
		t.Fatal("an empty model list must not make a catalog")
	}
	if modelCatalogFromModels(map[string]any{"models": map[string]any{"BAD ID": nil}}, now) != nil {
		t.Fatal("a list with no valid ids must not make a catalog")
	}
}

func TestNormalizeQuotaSnapshotKeepsAValidModelCatalog(t *testing.T) {
	snapshot := map[string]any{
		"observed_at": "2030-01-01T00:00:00Z",
		"tier":        map[string]any{"id": "t", "name": "T"},
		"groups": []any{map[string]any{"id": "gemini", "name": "Gemini", "buckets": []any{
			map[string]any{"id": "gemini-weekly", "name": "Weekly", "window": "weekly", "remaining_fraction": 0.5, "reset_at": "2030-01-02T00:00:00Z"},
		}}},
		"models": map[string]any{
			"observed_at": "2030-01-01T00:00:00Z",
			"available":   []any{"gemini-4-hydrogen-high", "bad id", "claude-sonnet-4-6"},
			"disabled":    []any{"gemini-4-neon"},
		},
	}
	norm, err := normalizeQuotaSnapshot(snapshot, "user@example.com")
	if err != nil {
		t.Fatal(err)
	}
	models := getMap(norm["models"])
	if got := getSlice(models["available"]); !reflect.DeepEqual(got, []any{"claude-sonnet-4-6", "gemini-4-hydrogen-high"}) {
		t.Fatalf("available = %#v", got)
	}
	if got := getSlice(models["disabled"]); !reflect.DeepEqual(got, []any{"gemini-4-neon"}) {
		t.Fatalf("disabled = %#v", got)
	}

	// A broken catalog is dropped; the quota itself is still good.
	snapshot["models"] = map[string]any{"observed_at": "yesterday", "available": []any{"gemini-x"}}
	norm, err = normalizeQuotaSnapshot(snapshot, "user@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := norm["models"]; ok {
		t.Fatalf("broken catalog kept: %#v", norm["models"])
	}
}

const geminiSummary = `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.4,"resetTime":"2030-01-01T00:00:00Z"}]}]}`

const catalogModels = `{"models":{"gemini-4-neon-disabled":{},"gemini-4-hydrogen-high":{},"claude-sonnet-4-6":{}}}`

func fetchQuotaFor(t *testing.T, server *httptest.Server, account Account) map[string]any {
	t.Helper()
	httpService := NewHTTPService(io.Discard)
	httpService.oauthURL = server.URL + "/oauth"
	httpService.cloudAPI = server.URL + "/"
	snapshot, err := NewQuotaService(httpService, nil).Fetch(context.Background(), account)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func catalogAccount(t *testing.T, snapshot map[string]any) Account {
	t.Helper()
	account := Account{"email": "user@example.com", "token_data": tokenBlob(t, "user@example.com", true, "r", time.Now().Add(time.Hour))}
	if snapshot != nil {
		account["quota_snapshot"] = snapshot
	}
	return account
}

func TestQuotaFetchStoresTheModelCatalogWhenNoneIsKnown(t *testing.T) {
	var modelCalls atomic.Int32
	server := geminiQuotaServer(t, geminiSummary, catalogModels, &modelCalls)
	snapshot := fetchQuotaFor(t, server, catalogAccount(t, nil))
	if modelCalls.Load() != 1 {
		t.Fatalf("model list requested %d times, want 1", modelCalls.Load())
	}
	models := getMap(snapshot["models"])
	if got := getSlice(models["disabled"]); !reflect.DeepEqual(got, []any{"gemini-4-neon"}) {
		t.Fatalf("disabled = %#v (snapshot %#v)", got, snapshot)
	}
	if got := getSlice(models["available"]); !reflect.DeepEqual(got, []any{"claude-sonnet-4-6", "gemini-4-hydrogen-high"}) {
		t.Fatalf("available = %#v", got)
	}
}

func TestQuotaFetchReusesAFreshModelCatalog(t *testing.T) {
	var modelCalls atomic.Int32
	server := geminiQuotaServer(t, geminiSummary, catalogModels, &modelCalls)
	previous := map[string]any{"models": map[string]any{
		"observed_at": isoTime(time.Now().Add(-time.Hour)),
		"available":   []any{"gemini-4-hydrogen-high"},
		"disabled":    []any{"gemini-4-argon"},
	}}
	snapshot := fetchQuotaFor(t, server, catalogAccount(t, previous))
	if modelCalls.Load() != 0 {
		t.Fatalf("model list requested %d times, want 0 while the catalog is fresh", modelCalls.Load())
	}
	if got := getSlice(getMap(snapshot["models"])["disabled"]); !reflect.DeepEqual(got, []any{"gemini-4-argon"}) {
		t.Fatalf("fresh catalog not carried over: %#v", snapshot["models"])
	}
}

func TestQuotaFetchRefreshesAStaleModelCatalog(t *testing.T) {
	var modelCalls atomic.Int32
	server := geminiQuotaServer(t, geminiSummary, catalogModels, &modelCalls)
	previous := map[string]any{"models": map[string]any{
		"observed_at": isoTime(time.Now().Add(-modelCatalogTTL - time.Minute)),
		"available":   []any{"gemini-4-neon"},
	}}
	snapshot := fetchQuotaFor(t, server, catalogAccount(t, previous))
	if modelCalls.Load() != 1 {
		t.Fatalf("model list requested %d times, want 1", modelCalls.Load())
	}
	if got := getSlice(getMap(snapshot["models"])["disabled"]); !reflect.DeepEqual(got, []any{"gemini-4-neon"}) {
		t.Fatalf("stale catalog not replaced: %#v", snapshot["models"])
	}
}

func TestQuotaFetchKeepsTheOldCatalogWhenTheModelListFails(t *testing.T) {
	var modelCalls atomic.Int32
	server := geminiQuotaServer(t, geminiSummary, "", &modelCalls)
	old := isoTime(time.Now().Add(-modelCatalogTTL - time.Minute))
	previous := map[string]any{"models": map[string]any{"observed_at": old, "available": []any{"gemini-4-hydrogen-high"}}}
	snapshot := fetchQuotaFor(t, server, catalogAccount(t, previous))
	if modelCalls.Load() != 1 {
		t.Fatalf("model list requested %d times, want 1", modelCalls.Load())
	}
	if got := getString(getMap(snapshot["models"]), "observed_at"); got != old {
		t.Fatalf("old catalog lost after a failed model list: %#v", snapshot["models"])
	}
}

// The local hub fast path has no model list; its snapshot carries the stored
// catalog forward so a hub refresh does not erase it.
func TestModelCatalogFreshAndCarriedIntoHubSnapshots(t *testing.T) {
	fresh := catalogAccount(t, map[string]any{"models": map[string]any{"observed_at": isoTime(time.Now()), "disabled": []any{"gemini-4-neon"}}})
	stale := catalogAccount(t, map[string]any{"models": map[string]any{"observed_at": isoTime(time.Now().Add(-modelCatalogTTL - time.Minute)), "disabled": []any{"gemini-4-neon"}}})
	if !modelCatalogFresh(fresh, time.Now()) {
		t.Fatal("fresh catalog reported stale")
	}
	if modelCatalogFresh(stale, time.Now()) || modelCatalogFresh(catalogAccount(t, nil), time.Now()) {
		t.Fatal("stale or missing catalog reported fresh")
	}
	snap := withStoredModelCatalog(map[string]any{"observed_at": isoTime(time.Now())}, fresh)
	if got := getSlice(getMap(snap["models"])["disabled"]); !reflect.DeepEqual(got, []any{"gemini-4-neon"}) {
		t.Fatalf("hub snapshot lost the catalog: %#v", snap)
	}
	if snap := withStoredModelCatalog(map[string]any{}, catalogAccount(t, nil)); snap["models"] != nil {
		t.Fatalf("catalog invented for an account without one: %#v", snap)
	}
}
