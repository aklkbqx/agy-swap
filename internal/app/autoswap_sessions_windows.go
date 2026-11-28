//go:build windows

package app

func discoverSupervisedSessions(_ string) ([]SupervisedSession, error) {
	return []SupervisedSession{}, nil
}
