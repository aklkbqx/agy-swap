package app

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hudcli"
)

type tuiController struct {
	app               *Application
	state             *tuiState
	outFile           *os.File
	ctx               func() context.Context
	current           func() string
	demoNotice        func()
	suspend           func(action func() int) int
	suspendPause      func(action func() int) int
	startJob          func(kind, label string, work func(context.Context) tuiJobResult)
	startRefresh      func(force, quiet bool)
	startSmartRefresh func()
	invalidateRefresh func()
	accountsChanged   func()
	performSwitch     func()
	confirmSwitch     func()
	finish            func()
}

func (c *tuiController) runSuspendedOutput(action func() int) int {
	if c.suspendPause != nil {
		return c.suspendPause(action)
	}
	if c.suspend != nil {
		return c.suspend(action)
	}
	return action()
}

func detectCompletionShell() string {
	if runtime.GOOS == "windows" {
		return "powershell"
	}
	switch strings.ToLower(filepath.Base(strings.TrimSpace(os.Getenv("SHELL")))) {
	case "zsh":
		return "zsh"
	case "fish":
		return "fish"
	case "pwsh", "powershell":
		return "powershell"
	default:
		return "bash"
	}
}

func (c *tuiController) setView(view tuiView) {
	c.app.beginTUIView(c.state, view)
	c.state.message = ""
	if view == tuiViewDashboard {
		c.state.messageType = "info"
	}
	c.app.renderTUI(c.state, c.outFile)
}

func (c *tuiController) openConfirm(kind, subject string) {
	c.state.openDialog(confirmDialog(kind, subject, subject))
	c.app.renderTUI(c.state, c.outFile)
}

func (c *tuiController) openHelp() {
	frameWidth, _ := tuiFrameBox(c.state.width)
	c.state.openHelp(c.app.tuiHelpLines(frameWidth - 2))
}

func (c *tuiController) selectedProfile() string {
	if c.state.profileIndex >= 0 && c.state.profileIndex < len(c.state.profileNames) {
		return c.state.profileNames[c.state.profileIndex]
	}
	return ""
}

func (c *tuiController) startDoctor(refresh bool) {
	if c.app.demo {
		c.demoNotice()
		return
	}
	c.startJob("doctor", "Running health check", func(jobCtx context.Context) tuiJobResult {
		checks, healthy := c.app.tuiDoctorSnapshot(jobCtx, refresh)
		return tuiJobResult{message: "Health check complete", doctorChecks: checks, doctorHealthy: healthy}
	})
}

func (c *tuiController) startBackupExport(path, passphrase string, includeSecrets bool) {
	if c.app.demo {
		c.demoNotice()
		return
	}
	target := firstString(strings.TrimSpace(path), "agy-swap-backup.json")
	c.state.backupPath = target
	c.startJob("backup-export", "Writing backup", func(jobCtx context.Context) tuiJobResult {
		message, err := c.app.tuiExportBackup(jobCtx, target, passphrase, includeSecrets)
		return tuiJobResult{message: message, err: err}
	})
}

func (c *tuiController) startBackupImport(path, passphrase string, merge bool) {
	if c.app.demo {
		c.demoNotice()
		return
	}
	target := strings.TrimSpace(path)
	c.state.backupPath = target
	c.invalidateRefresh()
	c.startJob("backup-import", "Importing backup", func(jobCtx context.Context) tuiJobResult {
		message, err := c.app.tuiImportBackup(jobCtx, target, passphrase, merge)
		return tuiJobResult{message: message, err: err}
	})
}

func (c *tuiController) startBackupVerify(path, passphrase string) {
	if c.app.demo {
		c.demoNotice()
		return
	}
	target := strings.TrimSpace(path)
	c.state.backupPath = target
	c.startJob("backup-verify", "Verifying backup", func(context.Context) tuiJobResult {
		message, err := c.app.tuiVerifyBackup(target, passphrase)
		return tuiJobResult{message: message, err: err}
	})
}

func (c *tuiController) performDelete(email string) {
	c.invalidateRefresh()
	fresh, loadErr := c.app.store.Load(false)
	if loadErr != nil {
		c.state.message, c.state.messageType = loadErr.Error(), "error"
		return
	}
	ref := getString(fresh.ByEmail[email], "secret_ref")
	fresh.Delete(email)
	if saveErr := c.app.store.Save(fresh); saveErr != nil {
		c.state.message, c.state.messageType = saveErr.Error(), "error"
		return
	}
	if c.accountsChanged != nil {
		c.accountsChanged()
	}
	if ref != "" && c.app.vault != nil {
		_ = c.app.vault.Delete(c.ctx(), ref)
	}
	delete(c.state.vaultCache, ref)
	c.state.setAccountsKeepingVaultCache(fresh)
	c.state.active = c.app.activeHint(c.state.accounts, c.current())
	c.state.message, c.state.messageType = "Removed account "+email, "success"
	c.state.beginAnimation("success", 360*time.Millisecond)
}

func (c *tuiController) toggleTier() {
	email, _, ok := c.state.selectedAccount()
	if !ok {
		return
	}
	c.invalidateRefresh()
	fresh, loadErr := c.app.store.Load(false)
	if loadErr != nil {
		c.state.message, c.state.messageType = loadErr.Error(), "error"
		return
	}
	account := fresh.ByEmail[email]
	if account == nil {
		c.state.message, c.state.messageType = "Account changed outside TUI; refresh and try again", "error"
		return
	}
	var msg string
	if getMap(account["quota_snapshot"]) != nil {
		nextOverride, statusMsg, changed := cyclePaidOverride(account)
		if !changed {
			c.state.message, c.state.messageType = statusMsg, "info"
			return
		}
		if nextOverride == "" {
			delete(account, "paid_override")
		} else {
			account["paid_override"] = nextOverride
		}
		msg = statusMsg
	} else {
		plan := "Pro"
		if getString(account, "tier_source") == "manual" && getString(account, "plan") == "Pro" {
			plan = "Free"
		} else if getString(account, "tier_source") == "manual" && getString(account, "plan") == "Free" {
			plan = ""
		}
		if plan == "" {
			delete(account, "plan")
			delete(account, "tier")
			delete(account, "tier_source")
			delete(account, "is_pro")
		} else {
			account["plan"], account["tier"], account["tier_source"], account["is_pro"] = plan, plan, "manual", plan == "Pro"
		}
		msg = "Set tier for " + email + " to " + firstString(plan, "Unknown")
	}
	if saveErr := c.app.store.Save(fresh); saveErr != nil {
		c.state.message, c.state.messageType = saveErr.Error(), "error"
		return
	}
	if c.accountsChanged != nil {
		c.accountsChanged()
	}
	c.state.setAccountsKeepingVaultCache(fresh)
	c.state.message, c.state.messageType = msg, "success"
	c.state.beginAnimation("success", 360*time.Millisecond)
}

func (c *tuiController) searchKey(key string) {
	switch key {
	case "esc":
		c.state.cancelSearch()
	case "enter":
		c.state.mode = tuiBrowse
		c.state.selectedBefore = ""
		c.state.clampSelection()
		if c.state.search != "" && len(c.state.visibleEmails()) == 0 {
			c.state.message, c.state.messageType = "No matching accounts", "info"
		}
	case "backspace":
		if len(c.state.search) > 0 {
			c.state.search = removeLastRune(c.state.search)
			c.state.clampSelection()
		}
	case "ctrl-u":
		c.state.search = ""
		c.state.clampSelection()
	case "ctrl-w":
		c.state.search = strings.TrimRight(c.state.search, " \t")
		if index := strings.LastIndexAny(c.state.search, " \t"); index >= 0 {
			c.state.search = c.state.search[:index]
		} else {
			c.state.search = ""
		}
		c.state.clampSelection()
	default:
		if printableKey(key) {
			c.state.search += strings.ToLower(key)
			c.state.clampSelection()
		}
	}
}

func tuiStatuslineHooks() hudcli.Hooks {
	return hudcli.Hooks{
		InstallClickHandler: func() (string, error) {
			info, err := InstallClickHandlerForBinary("")
			if err != nil {
				return "", err
			}
			if info.Path != "" {
				return info.Method + " (" + info.Path + ")", nil
			}
			return info.Method, nil
		},
		UninstallClickHandler: func() (string, error) {
			return "removed agy-swap:// handler", UninstallClickHandler()
		},
		ClickHandlerStatus: func() (bool, string) {
			info := InspectClickHandler()
			detail := info.Method
			if info.Path != "" {
				detail += " · " + info.Path
			}
			return info.Installed, detail
		},
	}
}

func (c *tuiController) runAddAccount() {
	c.app.inTUISuspend = true
	code := c.suspend(func() int { return c.app.addLoginFlow(c.ctx()) })
	c.app.inTUISuspend = false
	if code == 0 {
		c.startRefresh(true, true)
	}
}

func (c *tuiController) submitForm() {
	if c.state.form == nil {
		c.state.mode = tuiBrowse
		return
	}
	form := c.state.form
	kind := form.Kind
	if err := c.app.allowDemoAction(kind); err != nil {
		c.state.form = nil
		c.state.mode = tuiBrowse
		c.demoNotice()
		return
	}
	if kind == "backup-export" {
		c.state.form = nil
		c.state.mode = tuiBrowse
		c.startBackupExport(formField(form, "path"), formField(form, "passphrase"), formBool(form, "encrypted"))
		return
	}
	if kind == "backup-import" {
		c.state.form = nil
		c.state.mode = tuiBrowse
		c.startBackupImport(formField(form, "path"), formField(form, "passphrase"), formBool(form, "merge"))
		return
	}
	if kind == "backup-verify" {
		c.state.form = nil
		c.state.mode = tuiBrowse
		c.startBackupVerify(formField(form, "path"), formField(form, "passphrase"))
		return
	}
	if kind == "history-export" {
		path := strings.TrimSpace(formField(form, "path"))
		c.state.form = nil
		c.state.mode = tuiBrowse
		c.runSuspendedOutput(func() int { return c.app.cmdHistory(extendedOptions{Output: path}, []string{"export", path}) })
		return
	}
	message, err := c.app.applyTUIForm(c.ctx(), c.state)
	previousView := form.PreviousView
	c.state.form = nil
	c.state.mode = tuiBrowse
	if err != nil {
		c.state.message, c.state.messageType = err.Error(), "error"
	} else {
		c.state.message, c.state.messageType = message, "success"
		c.state.beginAnimation("success", 360*time.Millisecond)
	}
	c.app.beginTUIView(c.state, previousView)
	if err != nil {
		c.state.message, c.state.messageType = err.Error(), "error"
	} else {
		c.state.message, c.state.messageType = message, "success"
	}
}

func (c *tuiController) toggleTUIMotion() {
	state := c.state
	a := c.app
	state.motionEnabled = !state.motionEnabled
	mode := "off"
	key := "motion_off"
	if state.motionEnabled {
		mode = "subtle"
		key = "motion_subtle"
	}
	state.settings.UI.Motion = mode
	if !a.demo && a.store != nil {
		if settings, err := a.loadSettings(); err == nil {
			settings.UI.Motion = mode
			_ = a.store.SaveSettings(settings)
		}
	}
	state.message, state.messageType = tuiT(tuiStateLang(state), key), "info"
}

func (c *tuiController) commitTUILanguage() {
	state := c.state
	a := c.app
	if len(tuiLangOrder) == 0 {
		state.mode = tuiBrowse
		return
	}
	idx := maxInt(0, minInt(len(tuiLangOrder)-1, state.langIndex))
	chosen := tuiLangOrder[idx]
	state.lang = chosen.Code
	state.langBefore = chosen.Code
	state.mode = tuiBrowse
	state.settings.UI.Language = chosen.Code
	if !a.demo && a.store != nil {
		if settings, err := a.loadSettings(); err == nil {
			settings.UI.Language = chosen.Code
			_ = a.store.SaveSettings(settings)
		}
	}
	state.message, state.messageType = tuiT(chosen.Code, "lang_modal_title")+": "+chosen.Native, "success"
}

func (c *tuiController) runAction(id string) {
	if c.app.demo {
		switch id {
		case "dashboard", "quota", "profiles", "history", "settings", "language", "toggle-motion", "help", "quit", "switch-account", "refresh", "force-refresh", "edit-tags", "toggle-tier", "profile-create", "profile-edit", "profile-remove", "history-clear", "settings-edit", "settings-reset", "alias-create", "split-widen", "split-narrow", "split-reset":
		default:
			c.demoNotice()
			return
		}
	}
	switch id {
	case "dashboard":
		c.setView(tuiViewDashboard)
	case "profiles":
		c.setView(tuiViewProfiles)
	case "history":
		c.setView(tuiViewHistory)
	case "settings":
		c.setView(tuiViewSettings)
	case "doctor":
		c.setView(tuiViewDoctor)
		c.startDoctor(false)
	case "backup":
		c.setView(tuiViewBackup)
	case "language":
		c.state.beginLangPicker()
	case "toggle-motion":
		c.toggleTUIMotion()
	case "recommend":
		c.runSuspendedOutput(func() int { return c.app.cmdRecommend(c.ctx(), extendedOptions{}, nil) })
	case "forecast":
		c.runSuspendedOutput(func() int { return c.app.cmdForecast(c.ctx(), extendedOptions{}, nil) })
	case "watch-once":
		c.runSuspendedOutput(func() int {
			return c.app.cmdWatch(c.ctx(), extendedOptions{Once: true, Threshold: -1, Interval: time.Minute}, nil)
		})
	case "metrics":
		c.runSuspendedOutput(func() int { return c.app.cmdMetrics(c.ctx(), extendedOptions{}, []string{"render"}) })
	case "run-now":
		c.suspend(func() int { return c.app.cmdRunNow(c.ctx(), extendedOptions{}, []string{"now"}) })
	case "statusline-install":
		c.runSuspendedOutput(func() int {
			return hudcli.RunWithHooks([]string{"install"}, c.app.In, c.app.Out, c.app.Err, c.app.Version, c.app.BuildID, os.Getenv, tuiStatuslineHooks())
		})
	case "statusline-studio":
		c.suspend(func() int {
			return hudcli.RunWithHooks([]string{"ui"}, c.app.In, c.app.Out, c.app.Err, c.app.Version, c.app.BuildID, os.Getenv, tuiStatuslineHooks())
		})
	case "completion":
		c.runSuspendedOutput(func() int { return c.app.cmdCompletion(extendedOptions{}, []string{detectCompletionShell()}) })
	case "update-check":
		c.runSuspendedOutput(func() int { return c.app.cmdUpdate(c.ctx(), cliArgs{updateCheck: true}) })
	case "update":
		c.openConfirm("update", "")
	case "install-agy":
		c.runSuspendedOutput(func() int { return c.app.cmdInstallAgy(c.ctx(), extendedOptions{}, nil) })
	case "donate":
		c.app.tuiOpenDonate(c.ctx(), c.state)
	case "add-account":
		c.setView(tuiViewDashboard)
		c.runAddAccount()
	case "verify":
		c.app.tuiVerifySelected(c.ctx(), c.state)
	case "switch-account":
		c.confirmSwitch()
	case "next-account":
		c.runSuspendedOutput(func() int { return c.app.cmdNext(c.ctx(), cliArgs{}) })
	case "refresh":
		if c.startSmartRefresh != nil {
			c.startSmartRefresh()
		} else if c.startRefresh != nil {
			c.startRefresh(false, false)
		}
	case "force-refresh":
		if c.startRefresh != nil {
			c.startRefresh(true, false)
		}
	case "edit-tags":
		c.app.beginTUIForm(c.state, "tags")
	case "toggle-tier":
		c.toggleTier()
	case "migrate-vault":
		c.runSuspendedOutput(func() int { return c.app.cmdAccount(c.ctx(), extendedOptions{Force: true}, []string{"migrate"}) })
	case "profile-create":
		c.app.beginTUIForm(c.state, "profile-create")
	case "profile-edit":
		if len(c.state.profileNames) > 0 {
			c.app.beginTUIForm(c.state, "profile-edit")
		}
	case "profile-remove":
		if len(c.state.profileNames) > 0 {
			c.openConfirm("profile-remove", c.selectedProfile())
		}
	case "history-clear":
		if len(c.state.history) > 0 {
			c.openConfirm("history-clear", "")
		}
	case "history-export":
		if len(c.state.history) > 0 {
			c.app.beginTUIForm(c.state, "history-export")
		}
	case "settings-edit":
		c.app.beginTUIForm(c.state, "settings")
	case "settings-reset":
		c.openConfirm("settings-reset", "")
	case "alias-create":
		c.app.beginTUIForm(c.state, "alias")
	case "binding-create":
		c.app.beginTUIForm(c.state, "binding")
	case "target-create":
		c.app.beginTUIForm(c.state, "target")
	case "backup-export":
		c.app.beginTUIForm(c.state, "backup-export")
	case "backup-export-encrypted":
		c.app.beginTUIForm(c.state, "backup-export-encrypted")
	case "backup-import":
		c.app.beginTUIForm(c.state, "backup-import")
	case "backup-verify":
		c.app.beginTUIForm(c.state, "backup-verify")
	case "split-widen":
		c.state.adjustSplit(4)
		c.state.message, c.state.messageType = c.state.splitMessage(), "info"
	case "split-narrow":
		c.state.adjustSplit(-4)
		c.state.message, c.state.messageType = c.state.splitMessage(), "info"
	case "split-reset":
		c.state.resetSplit()
		c.state.message, c.state.messageType = "Split reset to default", "info"
	case "help":
		c.openHelp()
	case "quit":
		c.state.quitRequested = true
		c.finish()
	}
}
