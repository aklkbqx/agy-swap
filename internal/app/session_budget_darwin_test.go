//go:build darwin

package app

import (
	"testing"
	"time"
)

func TestProbeLocalSessionBudgetDarwinFast(t *testing.T) {
	start := time.Now()
	b := probeLocalSessionBudget(defaultMaxLocalSessions, defaultMaxCompressorMB)
	elapsed := time.Since(start)
	if !b.Supported {
		t.Fatalf("expected Supported=true on darwin")
	}
	if b.AgySessions < 0 || b.ClaudeSessions < 0 || b.CompressorMB < 0 || b.SwapUsedMB < 0 {
		t.Fatalf("unexpected negative metrics: %+v", b)
	}
	if elapsed > 300*time.Millisecond {
		t.Fatalf("probe took too long: %s", elapsed)
	}
	t.Logf("live darwin budget probe: %+v in %s", b, elapsed)
}
