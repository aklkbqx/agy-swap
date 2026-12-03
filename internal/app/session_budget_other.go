//go:build !darwin

package app

func probeHostMemory() HostMemorySnapshot {
	return HostMemorySnapshot{Supported: false}
}

func probeLocalSessionBudget(maxSessions int, maxCompMB int64) LocalSessionBudget {
	return LocalSessionBudget{
		MaxLocalSessions: maxSessions,
		MaxCompressorMB:  maxCompMB,
		Supported:        false,
	}
}
