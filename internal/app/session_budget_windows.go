//go:build windows

package app

func discoverLocalSessions(_ string) ([]LocalSessionInfo, error) {
	return []LocalSessionInfo{}, nil
}
