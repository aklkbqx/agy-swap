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
	if b.AgySessions < 0 || b.ClaudeSessions < 0 || b.CompressorMB < 0 || b.SwapUsedMB < 0 || b.TotalMemMB <= 0 {
		t.Fatalf("unexpected metrics: %+v", b)
	}
	if b.VMPressureLevel < 0 {
		t.Fatalf("unexpected negative vm pressure level: %+v", b)
	}
	if elapsed > 300*time.Millisecond {
		t.Fatalf("probe took too long: %s", elapsed)
	}
	t.Logf("live darwin budget probe: %+v in %s", b, elapsed)
}

func TestProbeHostMemoryDarwinTelemetry(t *testing.T) {
	mem := probeHostMemory()
	if !mem.Supported {
		t.Fatalf("expected Supported=true on darwin")
	}
	if mem.TotalMemMB <= 0 {
		t.Fatalf("expected positive TotalMemMB on darwin, got %+v", mem)
	}
	if mem.CompressorBytes < 0 || mem.SwapUsedBytes < 0 || mem.VMPressureLevel < 1 {
		t.Fatalf("unexpected darwin host memory snapshot: %+v", mem)
	}
}
