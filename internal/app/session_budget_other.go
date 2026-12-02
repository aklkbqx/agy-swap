//go:build !darwin

package app

func probeLocalSessionBudget(maxSessions int, maxCompMB int64) LocalSessionBudget {
	return LocalSessionBudget{
		MaxLocalSessions: maxSessions,
		MaxCompressorMB:  maxCompMB,
		Supported:        false,
	}
}
