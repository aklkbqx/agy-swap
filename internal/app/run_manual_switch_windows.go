//go:build windows

package app

import "os"

func newManualSwitchSignalChannel() (<-chan os.Signal, func()) {
	return nil, func() {}
}

func signalSupervisorManualSwitch(int) error { return nil }
