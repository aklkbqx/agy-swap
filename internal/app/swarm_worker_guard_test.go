package app

import (
	"testing"
	"time"
)

func TestSwarmWorkerQuotaTrackerSuppressesOnlyPausedWorkers(t *testing.T) {
	base := time.Date(2026, 12, 2, 0, 0, 40, 0, time.UTC)

	cases := []struct {
		name      string
		pauseLine string
		errLine   string
		class     agyErrorClass
		elapsed   time.Duration
		want      bool
	}{
		{
			name:      "monitor third-party quota on same gid is suppressed",
			pauseLine: "I1202 00:00:40.133082   98321 quota_pause.go:49] native swarm: monitor ran out of quota; it sits out until the swarm moves past #22",
			errLine:   "E1202 00:00:40.137929   98321 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Third-party quota reached.: RESOURCE_EXHAUSTED",
			class:     agyErrClassQuota,
			elapsed:   5 * time.Millisecond,
			want:      true,
		},
		{
			name:      "second errorreport line on same paused worker gid is suppressed",
			pauseLine: "I1202 00:01:47.690545   65144 quota_pause.go:49] native swarm: roadmap-architect ran out of quota; it sits out until the swarm moves past #11",
			errLine:   "E1202 00:01:47.703784   65144 errorreport.go:282] generating and executing: transport error (ResourceExhausted, HTTP 429): Third-party quota reached.: RESOURCE_EXHAUSTED",
			class:     agyErrClassQuota,
			elapsed:   13 * time.Millisecond,
			want:      true,
		},
		{
			name:      "worker rate limit on same gid is suppressed",
			pauseLine: "I1201 23:11:48.662160    7162 quota_pause.go:49] native swarm: go-core ran out of quota; it sits out until the swarm moves past #56",
			errLine:   "E1201 23:11:48.681699    7162 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): You have exhausted your capacity on this model.: RESOURCE_EXHAUSTED",
			class:     agyErrClassRateLimit,
			elapsed:   20 * time.Millisecond,
			want:      true,
		},
		{
			name:      "coordinator quota exhaustion is session-wide and must not be suppressed",
			pauseLine: "I1130 23:53:39.869418   23385 quota_pause.go:49] native swarm: coordinator ran out of quota; it sits out until the swarm moves past #10",
			errLine:   "E1130 23:53:39.875000   23385 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached.: RESOURCE_EXHAUSTED",
			class:     agyErrClassQuota,
			elapsed:   5 * time.Millisecond,
			want:      false,
		},
		{
			name:      "different gid is not suppressed",
			pauseLine: "I1202 00:00:40.133082   98321 quota_pause.go:49] native swarm: monitor ran out of quota; it sits out until the swarm moves past #22",
			errLine:   "E1202 00:00:40.137929   99999 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached.: RESOURCE_EXHAUSTED",
			class:     agyErrClassQuota,
			elapsed:   5 * time.Millisecond,
			want:      false,
		},
		{
			name:      "non-quota error on paused gid is not suppressed",
			pauseLine: "I1202 00:00:40.133082   98321 quota_pause.go:49] native swarm: monitor ran out of quota; it sits out until the swarm moves past #22",
			errLine:   "E1202 00:00:40.137929   98321 errorreport.go:282] agent executor error: transport error (Unauthenticated, HTTP 401): token expired",
			class:     agyErrClassAuth,
			elapsed:   5 * time.Millisecond,
			want:      false,
		},
		{
			name:      "model unavailable on paused gid is not suppressed",
			pauseLine: "I1202 00:00:40.133082   98321 quota_pause.go:49] native swarm: monitor ran out of quota; it sits out until the swarm moves past #22",
			errLine:   "E1202 00:00:40.137929   98321 errorreport.go:282] failed to construct executor: unknown model key MODEL_PLACEHOLDER_M535: model not found",
			class:     agyErrClassModelUnavailable,
			elapsed:   5 * time.Millisecond,
			want:      false,
		},
		{
			name:      "expired pause TTL is no longer suppressed",
			pauseLine: "I1202 00:00:40.133082   98321 quota_pause.go:49] native swarm: monitor ran out of quota; it sits out until the swarm moves past #22",
			errLine:   "E1202 00:00:52.137929   98321 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Third-party quota reached.: RESOURCE_EXHAUSTED",
			class:     agyErrClassQuota,
			elapsed:   11 * time.Second,
			want:      false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tracker := newSwarmWorkerQuotaTracker()
			tracker.observe(tc.pauseLine, base)
			got := tracker.suppresses(tc.errLine, tc.class, base.Add(tc.elapsed))
			if got != tc.want {
				t.Fatalf("suppresses = %v, want %v", got, tc.want)
			}
		})
	}
}
