package app

import (
	"runtime"
	"time"
)

func (c *tuiController) applyConfirmedDialog(kind, subject string) bool {
	a := c.app
	state := c.state
	switch kind {
	case "profile-remove":
		c.removeProfileFromDialog(subject)
	case "history-clear":
		if err := a.clearHistory(); err != nil {
			state.message, state.messageType = err.Error(), "error"
		} else {
			state.history = nil
			state.historyIndex = 0
			state.message, state.messageType = "History cleared", "success"
		}
	case "settings-reset":
		if saveErr := a.store.SaveSettings(defaultSettings()); saveErr != nil {
			state.message, state.messageType = saveErr.Error(), "error"
		} else {
			state.splitOffset, state.stackOffset = 0, 0
			state.message, state.messageType = "Settings reset", "success"
			a.beginTUIView(state, tuiViewSettings)
		}
	case "update":
		if runtime.GOOS == "windows" {
			if code := c.suspend(func() int { return a.cmdUpdate(c.ctx(), cliArgs{}) }); code == 0 {
				state.quitRequested = true
				c.finish()
				return true
			}
			return false
		}
		c.runSuspendedOutput(func() int { return a.cmdUpdate(c.ctx(), cliArgs{}) })
	case "logout":
		c.runSuspendedOutput(func() int { return a.cmdLogout(c.ctx()) })
	case "switch":
		c.performSwitch()
	case "delete":
		c.performDelete(subject)
	}
	return false
}

func (c *tuiController) removeProfileFromDialog(name string) {
	if name == "" {
		return
	}
	a := c.app
	state := c.state
	settings, loadErr := a.loadSettings()
	if loadErr != nil {
		state.message, state.messageType = loadErr.Error(), "error"
		return
	}
	delete(settings.Profiles, name)
	pruned := settings.Bindings[:0]
	for _, binding := range settings.Bindings {
		if binding.Profile != name {
			pruned = append(pruned, binding)
		}
	}
	settings.Bindings = pruned
	if saveErr := a.store.SaveSettings(settings); saveErr != nil {
		state.message, state.messageType = saveErr.Error(), "error"
		return
	}
	state.message, state.messageType = "Removed profile "+name, "success"
	a.beginTUIView(state, tuiViewProfiles)
}

func (c *tuiController) handleDialogKey(key string) bool {
	state := c.state
	subject := ""
	if state.dialog != nil {
		subject = state.dialog.Subject
	}
	kind, action, done := state.dialogKey(key)
	switch {
	case !done || kind == "help":
		return false
	case action != "confirm":
		state.message, state.messageType = "Canceled", "info"
		return false
	default:
		return c.applyConfirmedDialog(kind, subject)
	}
}

func (c *tuiController) handlePaletteKey(key string) bool {
	state := c.state
	switch key {
	case "esc", "ctrl-c":
		state.mode = tuiBrowse
	case "up", "k", "shift-tab":
		state.movePalette(-1)
	case "down", "j", "tab":
		state.movePalette(1)
	case "page-up":
		state.movePalette(-5)
	case "page-down":
		state.movePalette(5)
	case "backspace":
		if len(state.paletteQuery) > 0 {
			state.paletteQuery = removeLastRune(state.paletteQuery)
			state.paletteIndex = 0
		}
	case "enter":
		if action, ok := state.selectedPaletteAction(); ok {
			state.mode = tuiBrowse
			c.runAction(action.ID)
			if state.quitRequested {
				return true
			}
		}
	default:
		if printableKey(key) {
			state.paletteQuery += key
			state.paletteIndex = 0
		}
	}
	return false
}

func (c *tuiController) handleLangPickerKey(key string) {
	state := c.state
	switch key {
	case "esc", "ctrl-c":
		state.cancelLangPicker()
	case "up", "k", "shift-tab":
		state.moveLang(-1)
	case "down", "j", "tab":
		state.moveLang(1)
	case "enter":
		c.commitTUILanguage()
	default:
		if len(key) == 1 && key[0] >= '1' && key[0] <= '5' {
			state.selectLangAt(int(key[0] - '1'))
		}
	}
}

func (c *tuiController) handleFormKey(rawKey string) {
	state := c.state
	submit, cancel := state.formKey(rawKey)
	if cancel {
		previous := tuiViewDashboard
		if state.form != nil {
			previous = state.form.PreviousView
		}
		state.form, state.mode = nil, tuiBrowse
		state.message, state.messageType = "Edit canceled", "info"
		state.view = previous
		return
	}
	if submit {
		c.submitForm()
	}
}

func (c *tuiController) cycleView(delta int) {
	order := []tuiView{
		tuiViewDashboard,
		tuiViewProfiles,
		tuiViewHistory,
		tuiViewSettings,
		tuiViewDoctor,
		tuiViewBackup,
	}
	cur := 0
	for i, v := range order {
		if v == c.state.view {
			cur = i
			break
		}
	}
	next := order[cycleIndex(cur, delta, len(order))]
	c.setView(next)
	if next == tuiViewDoctor {
		c.startDoctor(false)
	}
}

func (c *tuiController) moveBrowseSelection(delta int) {
	state := c.state
	switch state.view {
	case tuiViewProfiles:
		state.moveProfile(delta)
	case tuiViewHistory:
		state.moveHistory(delta)
	case tuiViewSettings:
		state.moveSettings(delta)
	case tuiViewDoctor:
		state.moveDoctor(delta)
	case tuiViewBackup:
		state.moveBackup(delta)
	case tuiViewDashboard:
		state.move(delta)
	}
}

func (c *tuiController) handleBrowseNavKey(key string) bool {
	switch key {
	case "up", "k":
		c.moveBrowseSelection(-1)
	case "down", "j":
		c.moveBrowseSelection(1)
	case "page-up":
		c.browsePage(-1)
	case "page-down":
		c.browsePage(1)
	case "home":
		c.browseBoundary(false)
	case "end":
		c.browseBoundary(true)
	default:
		return false
	}
	return true
}

func (c *tuiController) browsePage(dir int) {
	state := c.state
	switch state.view {
	case tuiViewProfiles:
		state.moveProfile(5 * dir)
	case tuiViewHistory:
		state.moveHistory(5 * dir)
	case tuiViewSettings:
		state.moveSettings(dir)
	case tuiViewDoctor:
		state.moveDoctor(dir)
	case tuiViewBackup:
		state.moveBackup(dir)
	default:
		state.move(dir * maxInt(1, len(state.visibleEmails())/2))
	}
}

func (c *tuiController) browseBoundary(last bool) {
	state := c.state
	switch state.view {
	case tuiViewProfiles:
		state.profileIndex = pick2(last, maxInt(0, len(state.profileNames)-1), 0)
	case tuiViewHistory:
		state.historyIndex = pick2(last, maxInt(0, len(state.history)-1), 0)
	case tuiViewSettings:
		state.settingsIndex = pick2(last, 4, 0)
	case tuiViewDoctor:
		state.doctorIndex = pick2(last, maxInt(0, state.doctorActionCount()-1), 0)
	case tuiViewBackup:
		state.backupIndex = pick2(last, 3, 0)
	default:
		state.moveToBoundary(last)
	}
}

func (c *tuiController) handleBrowseModeOrViewSwitchKey(key string) (handled, quit bool) {
	state := c.state
	switch key {
	case "q", "ctrl-c", "ctrl-d":
		c.finish()
		return true, true
	case "esc":
		if state.view == tuiViewDashboard {
			c.finish()
			return true, true
		}
		c.setView(tuiViewDashboard)
	case "tab", "right":
		c.cycleView(1)
	case "shift-tab", "left":
		c.cycleView(-1)
	case "ctrl-k", ":":
		state.beginPalette()
	case "?":
		c.openHelp()
	case "/":
		state.beginSearch()
	case "p":
		c.setView(tuiViewProfiles)
	case "g":
		c.setView(tuiViewDashboard)
	case "h":
		c.setView(tuiViewHistory)
	case "s":
		c.setView(tuiViewSettings)
	case "o":
		c.setView(tuiViewDoctor)
		c.startDoctor(false)
	case "b":
		if state.view != tuiViewBackup {
			c.setView(tuiViewBackup)
		} else {
			c.setView(tuiViewDashboard)
		}
	default:
		return false, false
	}
	return true, false
}

func (c *tuiController) handleBrowseAccountAndViewKey(key string) bool {
	state := c.state
	a := c.app
	switch key {
	case "r":
		switch state.view {
		case tuiViewDoctor:
			c.startDoctor(false)
		case tuiViewDashboard:
			if c.startSmartRefresh != nil {
				c.startSmartRefresh()
			} else if c.startRefresh != nil {
				c.startRefresh(false, false)
			}
		}
	case "a":
		c.openFormOrRun(state.view == tuiViewSettings, "alias", false, c.runAddAccount)
	case "d", "delete", "backspace":
		c.handleBrowseDeleteKey()
	case "t":
		if state.view == tuiViewSettings {
			c.beginDemoGuardedForm("target")
		} else {
			c.toggleTier()
		}
	case "n":
		if state.view == tuiViewDashboard {
			c.runSuspendedOutput(func() int { return a.cmdNext(c.ctx(), cliArgs{}) })
		}
	case "l":
		if state.view == tuiViewDashboard {
			c.openConfirm("logout", "")
		}
	case "enter":
		c.handleBrowseEnterKey()
	default:
		return false
	}
	return true
}

func (c *tuiController) handleBrowseDeleteKey() {
	state := c.state
	if state.view == tuiViewProfiles && len(state.profileNames) > 0 {
		c.openConfirm("profile-remove", c.selectedProfile())
	} else if state.view == tuiViewDashboard && state.mode == tuiBrowse {
		if email, account, ok := state.selectedAccount(); ok {
			state.openDialog(confirmDialog("delete", email, tuiText(firstString(account["name"], email))))
		}
	}
}

func (c *tuiController) handleBrowseEnterKey() {
	state := c.state
	switch state.view {
	case tuiViewDashboard:
		c.confirmSwitch()
	case tuiViewProfiles:
		if len(state.profileNames) > 0 {
			c.app.beginTUIForm(state, "profile-edit")
		} else if state.accounts != nil && state.accounts.Len() > 0 {
			c.app.beginTUIForm(state, "profile-create")
		}
	case tuiViewHistory:
		if len(state.history) > 0 {
			c.beginDemoGuardedForm("history-export")
		}
	case tuiViewSettings:
		switch state.settingsIndex {
		case 1:
			state.beginLangPicker()
		case 2:
			c.app.beginTUIForm(state, "settings")
			if state.form != nil && len(state.form.Fields) > 4 {
				state.form.Index = 4
			}
		case 3:
			c.app.beginTUIForm(state, "settings")
			if state.form != nil && len(state.form.Fields) > 10 {
				state.form.Index = 10
			}
		case 4:
			c.beginDemoGuardedForm("alias")
		default:
			c.app.beginTUIForm(state, "settings")
		}
	case tuiViewDoctor:
		switch state.doctorIndex {
		case 1:
			c.toggleTUIMotion()
		case 2:
			state.beginLangPicker()
		case 3:
			if c.app.demo {
				c.demoNotice()
			} else {
				c.app.tuiVerifySelected(c.ctx(), state)
			}
		default:
			c.startDoctor(false)
		}
	case tuiViewBackup:
		kinds := []string{"backup-export", "backup-export-encrypted", "backup-import", "backup-verify"}
		idx := maxInt(0, minInt(len(kinds)-1, state.backupIndex))
		c.beginDemoGuardedForm(kinds[idx])
	}
}

func (c *tuiController) openFormOrRun(useForm bool, kind string, demoGuard bool, fallback func()) {
	if !useForm {
		fallback()
		return
	}
	if demoGuard {
		c.beginDemoGuardedForm(kind)
		return
	}
	c.app.beginTUIForm(c.state, kind)
}

func (c *tuiController) beginDemoGuardedForm(kind string) {
	if c.app.demo {
		c.demoNotice()
		return
	}
	c.app.beginTUIForm(c.state, kind)
}

func (c *tuiController) handleBrowseEditAndLayoutKey(key string) {
	state := c.state
	a := c.app
	switch key {
	case "f":
		if state.view == tuiViewSettings {
			c.beginDemoGuardedForm("binding")
		}
	case "w":
		if state.view == tuiViewDashboard || state.view == tuiViewDoctor {
			if a.demo {
				c.demoNotice()
			} else {
				a.tuiVerifySelected(c.ctx(), state)
			}
		}
	case "v":
		if state.view == tuiViewBackup {
			c.beginDemoGuardedForm("backup-verify")
		}
	case "x":
		if state.view == tuiViewBackup {
			c.beginDemoGuardedForm("backup-export")
		} else if state.view == tuiViewHistory && len(state.history) > 0 {
			c.beginDemoGuardedForm("history-export")
		}
	case "i":
		if state.view == tuiViewBackup {
			c.beginDemoGuardedForm("backup-import")
		}
	case "e":
		c.handleBrowseEditKey()
	case "c":
		if state.view == tuiViewProfiles {
			a.beginTUIForm(state, "profile-create")
		} else if state.view == tuiViewHistory && len(state.history) > 0 {
			c.openConfirm("history-clear", "")
		}
	case "m":
		c.runSuspendedOutput(func() int { return a.cmdAccount(c.ctx(), extendedOptions{Force: true}, []string{"migrate"}) })
	case "u":
		if a.demo {
			c.demoNotice()
		} else {
			c.openConfirm("update", "")
		}
	default:
		c.handleBrowseSplitOrJumpKey(key)
	}
}

func (c *tuiController) handleBrowseEditKey() {
	state := c.state
	switch state.view {
	case tuiViewBackup:
		c.beginDemoGuardedForm("backup-export-encrypted")
	case tuiViewSettings:
		c.app.beginTUIForm(state, "settings")
	case tuiViewProfiles:
		if len(state.profileNames) > 0 {
			c.app.beginTUIForm(state, "profile-edit")
		}
	case tuiViewDashboard:
		c.app.beginTUIForm(state, "tags")
	}
}

func (c *tuiController) handleBrowseSplitOrJumpKey(key string) {
	state := c.state
	switch key {
	case "]", ">", "+", "alt-right", "alt-f":
		state.adjustSplit(2)
		state.message, state.messageType = state.splitMessage(), "info"
	case "}", "ctrl-right":
		state.adjustSplit(6)
		state.message, state.messageType = state.splitMessage(), "info"
	case "[", "<", "-", "alt-left", "alt-b":
		state.adjustSplit(-2)
		state.message, state.messageType = state.splitMessage(), "info"
	case "{", "ctrl-left":
		state.adjustSplit(-6)
		state.message, state.messageType = state.splitMessage(), "info"
	case "=":
		state.resetSplit()
		state.message, state.messageType = "Split reset to default", "info"
	default:
		if state.view == tuiViewDashboard && len(key) == 1 && key[0] >= '1' && key[0] <= '9' {
			index := int(key[0] - '1')
			emails := state.visibleEmails()
			if index < len(emails) {
				state.selectedEmail = emails[index]
				state.markSelectionTouched()
				state.beginAnimation("focus", 140*time.Millisecond)
			}
		}
	}
}

func (c *tuiController) handleKeyEvent(rawKey, key string, armFrame func()) bool {
	state := c.state
	a := c.app
	outFile := c.outFile
	state.keyFlash, state.keyFlashAt = key, time.Now()
	switch state.mode {
	case tuiSearch:
		c.searchKey(rawKey)
		a.renderTUI(state, outFile)
		return false
	case tuiDialogOpen:
		if c.handleDialogKey(key) {
			return true
		}
		a.renderTUI(state, outFile)
		armFrame()
		return false
	case tuiPalette:
		if c.handlePaletteKey(key) {
			return true
		}
		a.renderTUI(state, outFile)
		return false
	case tuiLangPicker:
		c.handleLangPickerKey(key)
		a.renderTUI(state, outFile)
		armFrame()
		return false
	case tuiForm:
		c.handleFormKey(rawKey)
		a.renderTUI(state, outFile)
		armFrame()
		return false
	}
	// Uppercase 'L', 'M', and 'R' trigger Display Language, Motion, and Force
	// Refresh controls without colliding with lowercase 'l', 'm', or 'r'.
	switch rawKey {
	case "L":
		state.keyFlash = "L"
		state.beginLangPicker()
		a.renderTUI(state, outFile)
		armFrame()
		return false
	case "M":
		state.keyFlash = "M"
		c.toggleTUIMotion()
		a.renderTUI(state, outFile)
		armFrame()
		return false
	case "R":
		if state.view == tuiViewDashboard {
			state.keyFlash = "R"
			if c.startRefresh != nil {
				c.startRefresh(true, false)
			}
			a.renderTUI(state, outFile)
			armFrame()
		}
		return false
	}
	if handled, quit := c.handleBrowseModeOrViewSwitchKey(key); handled {
		if quit {
			return true
		}
	} else if !c.handleBrowseNavKey(key) && !c.handleBrowseAccountAndViewKey(key) {
		c.handleBrowseEditAndLayoutKey(key)
	}
	a.renderTUI(state, outFile)
	armFrame()
	return state.quitRequested
}
