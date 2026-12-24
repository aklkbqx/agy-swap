package app

// childTerminalResetSequence turns off the terminal modes a child may leave on:
// mouse reporting, bracketed paste, disabled autowrap and a hidden cursor.
//
// leaveAlt also leaves the alternate screen. Terminals restore the saved cursor
// position on that request even when the normal screen is already showing, which
// puts the next shell prompt on top of the child's last output. Ask for it only
// when the child is on the alternate screen, or may be.
func childTerminalResetSequence(leaveAlt bool) string {
	seq := "\x1b[?1006l\x1b[?1003l\x1b[?1002l\x1b[?1000l\x1b[?2004l"
	if leaveAlt {
		seq += "\x1b[?1049l"
	}
	return seq + "\x1b[?7h\x1b[?25h"
}

// shouldLeaveAltScreen reports whether the ended child needs help leaving the
// alternate screen. Without a bridge its screen is unknown: a clean exit means
// it restored the terminal itself, a crash or kill means it may not have.
func (o runChildOutcome) shouldLeaveAltScreen() bool {
	if o.ScreenKnown {
		return o.AltScreen
	}
	return o.WaitErr != nil
}

// restoreTerminalAfterChild returns the terminal to normal use after a child
// ended. The alternate screen is left at most once, because Out and Err are
// usually the same terminal and a second request would move the cursor again.
func (a *Application) restoreTerminalAfterChild(child runChildOutcome) {
	leaveAlt := child.shouldLeaveAltScreen()
	ensureCookedTerminal(a.In, a.Err)
	if resetChildTerminalModes(a.Err, leaveAlt) {
		leaveAlt = false
	}
	if a.Out != nil && a.Out != a.Err {
		ensureCookedTerminal(nil, a.Out)
		resetChildTerminalModes(a.Out, leaveAlt)
	}
}
