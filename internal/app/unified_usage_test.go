package app

import (
	"context"
	"testing"
	"time"
)

func TestUnifiedAccountShowsTheLimitsAgyReports(t *testing.T) {
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	out := []byte(`{"command":{"data":{"groups":[{"buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.48,"reset_time":"2027-01-01T20:53:37Z"},{"id":"3p-5h","remaining_fraction":1}]}]}}}`)
	flat := func() map[string]any {
		return map[string]any{"groups": []any{map[string]any{"id": "gemini", "buckets": []any{map[string]any{"window": "plan", "remaining_fraction": 1.0}}}}}
	}
	answer := agyUsageGroups(out, now)
	q := &QuotaService{agyUsage: func(context.Context, string, string) []any { return answer }}
	account := Account{"email": "a@example.test", "token_data": `{"unified":true,"auth_method":"unified","token":{"access_token":"x"}}`}
	real, err := q.withRealLimits(context.Background(), account, "a@example.test", flat())
	if err != nil {
		t.Fatal(err)
	}
	bucket := getMap(getSlice(getMap(getSlice(real["groups"])[0])["buckets"])[0])
	if left, _ := getFloat(bucket["remaining_fraction"]); left != 0.48 || getString(bucket, "window") != "weekly" {
		t.Fatalf("limits of agy: %v", bucket)
	}
	answer = nil
	if got, err := q.withRealLimits(context.Background(), account, "a@example.test", flat()); err == nil {
		t.Fatalf("a flat 100 percent passed as real: %v", got)
	}
	account["quota_snapshot"] = real
	if got, err := q.withRealLimits(context.Background(), account, "a@example.test", flat()); err != nil || !hasLimitWindow(got) {
		t.Fatalf("the last real limits are lost: %v %v", got, err)
	}
}
