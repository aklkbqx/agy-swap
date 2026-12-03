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

func TestSwarmWorkerQuotaTrackerDeadlockUnblocksAndResetsOnProgress(t *testing.T) {
	base := time.Date(2026, 12, 3, 13, 15, 0, 0, time.UTC)

	t.Run("two distinct workers pausing within window disarms suppression", func(t *testing.T) {
		tracker := newSwarmWorkerQuotaTracker()
		p1 := "I1203 13:15:01.000000 1001 quota_pause.go:49] native swarm: worker-a ran out of quota; it sits out until the swarm moves past #5"
		e1 := "E1203 13:15:01.002000 1001 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached.: RESOURCE_EXHAUSTED"
		p2 := "I1203 13:15:03.000000 1002 quota_pause.go:49] native swarm: worker-b ran out of quota; it sits out until the swarm moves past #5"
		e2 := "E1203 13:15:03.002000 1002 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached.: RESOURCE_EXHAUSTED"

		tracker.observe(p1, base)
		if !tracker.suppresses(e1, agyErrClassQuota, base.Add(2*time.Millisecond)) {
			t.Fatal("first single worker pause should stay suppressed")
		}
		tracker.observe(p2, base.Add(2*time.Second))
		if tracker.suppresses(e2, agyErrClassQuota, base.Add(2*time.Second+2*time.Millisecond)) {
			t.Fatal("second distinct worker pausing within window must disarm suppression to break swarm deadlock")
		}
		if tracker.suppresses(e1, agyErrClassQuota, base.Add(2*time.Second+3*time.Millisecond)) {
			t.Fatal("prior paused worker gid must also be cleared once deadlock is detected")
		}
		if tracker.PausedWorkers() != 2 {
			t.Fatalf("PausedWorkers() = %d, want 2", tracker.PausedWorkers())
		}
	})

	t.Run("monitor pausing while another worker is paused disarms suppression", func(t *testing.T) {
		tracker := newSwarmWorkerQuotaTracker()
		p1 := "I1203 13:15:01.000000 2001 quota_pause.go:49] native swarm: investigator-swap ran out of quota; it sits out until the swarm moves past #5"
		pMon := "I1203 13:15:20.000000 2002 quota_pause.go:49] native swarm: monitor ran out of quota; it sits out until the swarm moves past #5"
		eMon := "E1203 13:15:20.003000 2002 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Third-party quota reached.: RESOURCE_EXHAUSTED"

		tracker.observe(p1, base)
		tracker.observe(pMon, base.Add(19*time.Second))
		if tracker.suppresses(eMon, agyErrClassQuota, base.Add(19*time.Second+3*time.Millisecond)) {
			t.Fatal("monitor hitting quota while a worker is already paused must not be suppressed")
		}
	})

	t.Run("repeated pause from same worker without coordinator progress disarms suppression", func(t *testing.T) {
		tracker := newSwarmWorkerQuotaTracker()
		p1 := "I1203 13:15:01.000000 3001 quota_pause.go:49] native swarm: worker-a ran out of quota; it sits out until the swarm moves past #5"
		e1 := "E1203 13:15:01.002000 3001 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached.: RESOURCE_EXHAUSTED"
		p2 := "I1203 13:15:25.000000 3002 quota_pause.go:49] native swarm: worker-a ran out of quota; it sits out until the swarm moves past #6"
		e2 := "E1203 13:15:25.002000 3002 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached.: RESOURCE_EXHAUSTED"

		tracker.observe(p1, base)
		if !tracker.suppresses(e1, agyErrClassQuota, base.Add(2*time.Millisecond)) {
			t.Fatal("first pause should be suppressed")
		}
		tracker.observe(p2, base.Add(24*time.Second))
		if tracker.suppresses(e2, agyErrClassQuota, base.Add(24*time.Second+2*time.Millisecond)) {
			t.Fatal("repeated worker pause without coordinator progress must disarm suppression")
		}
	})

	t.Run("coordinator progress and sliding window expiry re-arm single-worker suppression", func(t *testing.T) {
		tracker := newSwarmWorkerQuotaTracker()
		p1 := "I1203 13:15:01.000000 4001 quota_pause.go:49] native swarm: worker-a ran out of quota; it sits out until the swarm moves past #5"
		p2 := "I1203 13:15:02.000000 4002 quota_pause.go:49] native swarm: worker-b ran out of quota; it sits out until the swarm moves past #5"
		p3 := "I1203 13:15:10.000000 4003 quota_pause.go:49] native swarm: worker-c ran out of quota; it sits out until the swarm moves past #7"
		e3 := "E1203 13:15:10.002000 4003 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached.: RESOURCE_EXHAUSTED"

		tracker.observe(p1, base)
		tracker.observe(p2, base.Add(time.Second))
		tracker.noteCoordinatorProgress()
		tracker.observe(p3, base.Add(9*time.Second))
		if !tracker.suppresses(e3, agyErrClassQuota, base.Add(9*time.Second+2*time.Millisecond)) {
			t.Fatal("single worker pause after coordinator progress should be suppressed again")
		}

		// After deadlock window expires, a fresh single pause is also suppressed.
		later := base.Add(swarmDeadlockWindow + 30*time.Second)
		p4 := "I1203 13:18:00.000000 4004 quota_pause.go:49] native swarm: worker-d ran out of quota; it sits out until the swarm moves past #8"
		e4 := "E1203 13:18:00.002000 4004 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached.: RESOURCE_EXHAUSTED"
		tracker.observe(p4, later)
		if !tracker.suppresses(e4, agyErrClassQuota, later.Add(2*time.Millisecond)) {
			t.Fatal("single worker pause after sliding window expiry should be suppressed")
		}
	})
}

func TestSwarmWorkerQuotaTrackerFamilyAwareRules(t *testing.T) {
	base := time.Date(2026, 12, 3, 19, 10, 0, 0, time.UTC)
	geminiCoordLabel := `I1203 19:10:00.000000 1000 model_config_manager.go:375] Propagating selected model override to backend: label="Gemini 4 Neon (XHigh)"`
	claudeCoordLabel := `I1203 19:10:00.000000 1000 model_config_manager.go:375] Propagating selected model override to backend: label="Claude Opus 4.6"`

	t.Run("individual quota matching coordinator active family is never suppressed", func(t *testing.T) {
		tracker := newSwarmWorkerQuotaTracker()
		tracker.observe(geminiCoordLabel, base)

		p1 := "I1203 19:10:05.000000 5001 quota_pause.go:49] native swarm: worker-a ran out of quota; it sits out until the swarm moves past #12"
		e1 := "E1203 19:10:05.004000 5001 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 1h33m45s.: RESOURCE_EXHAUSTED"
		tracker.observe(p1, base.Add(5*time.Second))
		if tracker.suppresses(e1, agyErrClassQuota, base.Add(5*time.Second+4*time.Millisecond)) {
			t.Fatal("account-wide Individual quota reached matching coordinator Gemini family must not be suppressed")
		}
	})

	t.Run("individual quota from gemini worker stays suppressed when coordinator is claude", func(t *testing.T) {
		tracker := newSwarmWorkerQuotaTracker()
		tracker.observe(claudeCoordLabel, base)

		p1 := "I1203 19:10:05.000000 5002 quota_pause.go:49] native swarm: worker-gemini ran out of quota; it sits out until the swarm moves past #12"
		e1 := "E1203 19:10:05.004000 5002 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached.: RESOURCE_EXHAUSTED"
		tracker.observe(p1, base.Add(5*time.Second))
		if !tracker.suppresses(e1, agyErrClassQuota, base.Add(5*time.Second+4*time.Millisecond)) {
			t.Fatal("single gemini worker individual quota pause should stay suppressed while coordinator runs on claude")
		}
	})

	t.Run("cross-family monitor third-party 429s never disarm suppression or kill healthy gemini coordinator", func(t *testing.T) {
		tracker := newSwarmWorkerQuotaTracker()
		tracker.observe(geminiCoordLabel, base)

		// Another worker pauses once on third-party quota.
		pW := "I1203 19:10:02.000000 6001 quota_pause.go:49] native swarm: reviewer ran out of quota; it sits out until the swarm moves past #10"
		eW := "E1203 19:10:02.003000 6001 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Third-party quota reached.: RESOURCE_EXHAUSTED"
		tracker.observe(pW, base.Add(2*time.Second))
		if !tracker.suppresses(eW, agyErrClassQuota, base.Add(2*time.Second+3*time.Millisecond)) {
			t.Fatal("single cross-family worker pause should stay suppressed")
		}

		// Monitor repeatedly hits third-party quota while coordinator is healthy on Gemini.
		for i := range 3 {
			at := base.Add(time.Duration(10+i*15) * time.Second)
			gid := "601" + string(rune('0'+i))
			pMon := "I1203 19:10:10.000000 " + gid + " quota_pause.go:49] native swarm: monitor ran out of quota; it sits out until the swarm moves past #10"
			eMon := "E1203 19:10:10.003000 " + gid + " errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Third-party quota reached.: RESOURCE_EXHAUSTED"
			tracker.observe(pMon, at)
			if !tracker.suppresses(eMon, agyErrClassQuota, at.Add(3*time.Millisecond)) {
				t.Fatalf("cross-family monitor 3P hit #%d must remain suppressed and never kill healthy Gemini coordinator", i+1)
			}
		}

		// Prior single worker pause must also still NOT look deadlocked because monitor was cross-family.
		if tracker.deadlocked {
			t.Fatal("cross-family monitor 3P pauses must not leave tracker in deadlocked state")
		}
	})

	t.Run("same-family monitor pause with another paused worker still disarms suppression", func(t *testing.T) {
		tracker := newSwarmWorkerQuotaTracker()
		tracker.observe(claudeCoordLabel, base)

		p1 := "I1203 19:10:01.000000 7001 quota_pause.go:49] native swarm: worker-a ran out of quota; it sits out until the swarm moves past #5"
		pMon := "I1203 19:10:15.000000 7002 quota_pause.go:49] native swarm: monitor ran out of quota; it sits out until the swarm moves past #5"
		eMon := "E1203 19:10:15.003000 7002 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Third-party quota reached.: RESOURCE_EXHAUSTED"

		tracker.observe(p1, base.Add(time.Second))
		tracker.observe(pMon, base.Add(15*time.Second))
		if tracker.suppresses(eMon, agyErrClassQuota, base.Add(15*time.Second+3*time.Millisecond)) {
			t.Fatal("same-family monitor 3P pause alongside another paused worker must still disarm suppression")
		}
	})

	t.Run("Clear resets coordinator family and worker family state", func(t *testing.T) {
		tracker := newSwarmWorkerQuotaTracker()
		tracker.observe(geminiCoordLabel, base)
		tracker.Clear()

		p1 := "I1203 19:10:05.000000 8001 quota_pause.go:49] native swarm: worker-a ran out of quota; it sits out until the swarm moves past #12"
		e1 := "E1203 19:10:05.004000 8001 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached.: RESOURCE_EXHAUSTED"
		tracker.observe(p1, base.Add(5*time.Second))
		if !tracker.suppresses(e1, agyErrClassQuota, base.Add(5*time.Second+4*time.Millisecond)) {
			t.Fatal("after Clear, coordinator family should be reset to unknown")
		}
	})
}
