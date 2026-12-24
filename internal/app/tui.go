package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/termsig"
	"golang.org/x/term"
)

type tuiKeyEvent struct{ key string }
type tuiEOFEvent struct{}
type tuiAccountsEvent struct {
	accounts    *Accounts
	vaultCache  map[string]bool
	quotaErrors map[string]string
	revision    uint64
}
type tuiActiveEvent struct {
	token string
	email string
}
type tuiResizeEvent struct{ width, height int }
type tuiJobEvent struct {
	id            uint64
	kind          string
	message       string
	err           error
	doctorChecks  []doctorCheck
	doctorHealthy bool
}
type tuiCredentialEvent struct{ token string }
type tuiVaultCacheEvent struct{ cache map[string]bool }
type tuiActivityPollEvent struct {
	busy            bool
	activeAt        time.Time
	now             time.Time
	passiveAccounts *Accounts
	passiveVault    map[string]bool
	passiveLimitHit bool
}
type tuiLocalHubEvent struct {
	email   string
	account Account
}
type tuiSwitchEvent struct {
	email      string
	message    string
	kind       string
	fresh      *Accounts
	vaultCache map[string]bool
	current    string
}

type tuiUpdateEvent struct {
	latest string
}

type tuiJobResult struct {
	message       string
	err           error
	doctorChecks  []doctorCheck
	doctorHealthy bool
}

type tuiEvent interface{ tuiEvent() }

func (tuiKeyEvent) tuiEvent()          {}
func (tuiEOFEvent) tuiEvent()          {}
func (tuiAccountsEvent) tuiEvent()     {}
func (tuiActiveEvent) tuiEvent()       {}
func (tuiResizeEvent) tuiEvent()       {}
func (tuiJobEvent) tuiEvent()          {}
func (tuiCredentialEvent) tuiEvent()   {}
func (tuiVaultCacheEvent) tuiEvent()   {}
func (tuiActivityPollEvent) tuiEvent() {}
func (tuiLocalHubEvent) tuiEvent()     {}
func (tuiSwitchEvent) tuiEvent()       {}
func (tuiUpdateEvent) tuiEvent()       {}

func (a *Application) cmdInteractive(rootCtx context.Context) int {
	tuiCtx := rootCtx
	ctx := tuiCtx
	inFile, inOK := a.In.(*os.File)
	outFile, outOK := a.Out.(*os.File)
	if !inOK || !outOK || !term.IsTerminal(int(inFile.Fd())) || !term.IsTerminal(int(outFile.Fd())) {
		return a.cmdList(ctx, cliArgs{})
	}
	if a.http != nil {
		defer a.http.CloseIdleConnections()
	}
	sigintGuard := make(chan os.Signal, 1)
	signal.Notify(sigintGuard, os.Interrupt)
	defer signal.Stop(sigintGuard)
	accounts, err := a.store.Load(false)
	if err != nil {
		return a.storeError(err)
	}
	var current string
	if a.credentials != nil && a.credentials.useFileSessionStore() {
		current = a.credentials.Current(ctx)
	}
	origTerm := captureTerminalState(inFile, outFile)
	if _, err := term.MakeRaw(int(inFile.Fd())); err != nil {
		return a.storeError(err)
	}
	enableTUIRawOutput(outFile)
	raw := true
	caps := detectTUITerminalCaps()
	// The mouse reports buttons, drags and, when hover is enabled, every move (1003).
	mouseOn, mouseOff := "", ""
	if caps.mouse {
		if caps.mouseHover {
			mouseOn, mouseOff = "\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1006h", "\x1b[?1006l\x1b[?1003l\x1b[?1002l\x1b[?1000l"
		} else {
			mouseOn, mouseOff = "\x1b[?1000h\x1b[?1002h\x1b[?1006h", "\x1b[?1006l\x1b[?1002l\x1b[?1000l"
		}
	}
	enterScreen := func() { fmt.Fprint(a.Out, "\x1b[?1049h\x1b[?25l"+mouseOn+"\x1b[H") }
	if mouseOn != "" && caps.pointerShapes {
		mouseOff = "\x1b]22;default\x1b\\" + mouseOff // give the pointer back as it was
	}
	leaveScreen := func() { fmt.Fprint(a.Out, mouseOff+"\x1b[?1049l\x1b[?25h") }
	enterScreen()
	// From here to the end every frame goes through frames, so the loop never
	// waits for the terminal. It is closed before the screen is handed back.
	var frames *tuiFrameWriter
	defer func() {
		frames.close()
		leaveScreen()
		if raw {
			origTerm.Restore(false)
		}
	}()

	state := newTUIState(accounts, current)
	if state.active == "" && current != "" && a.credentials != nil {
		if candidate := a.credentials.StoredActiveEmail(); candidate != "" && accounts != nil {
			for _, email := range accounts.Order {
				if strings.EqualFold(email, candidate) {
					state.active = email
					state.selectedEmail = email
					state.initialFocusPending = false
					state.clampSelection()
					break
				}
			}
		}
	}
	state.motionEnabled = caps.motion
	state.ambientDisabled = !caps.ambient
	frames = newTUIFrameWriterWithMinInterval(a.Out, true, caps.frameInterval)
	state.frames = frames
	if state.motionEnabled {
		state.startedAt = time.Now() // the screen wipes in once
	}
	state.vault = a.vault
	state.vaultCache = make(map[string]bool)
	if a.vault != nil {
		state.vaultCacheWarming = true
	}
	if a.store != nil {
		state.circuitOpen = a.loadAutoSwapState().CircuitOpen
		state.circuitOpenCheckedAt = time.Now()
	}
	var initialSplitOffset, initialStackOffset int
	if initialSettings, err := a.loadSettings(); err == nil {
		state.settings = initialSettings
		state.settingsLoaded = true
		state.splitOffset = initialSettings.UI.SplitOffset
		initialSplitOffset = initialSettings.UI.SplitOffset
		state.stackOffset = initialSettings.UI.StackOffset
		initialStackOffset = initialSettings.UI.StackOffset
		state.lang = normalizeTUILanguage(initialSettings.UI.Language)
		state.langIndex = tuiLangIndexFor(state.lang)
		if _, hasEnv := os.LookupEnv("AGY_SWAP_REDUCED_MOTION"); !hasEnv {
			switch initialSettings.UI.Motion {
			case "off":
				state.motionEnabled = false
			case "subtle":
				if !isHerdrTerminal() {
					state.motionEnabled = true
				}
			}
		}
	}
	defer func() {
		if (state.splitOffset != initialSplitOffset || state.stackOffset != initialStackOffset) && a.store != nil {
			if s, err := a.loadSettings(); err == nil {
				s.UI.SplitOffset = state.splitOffset
				s.UI.StackOffset = state.stackOffset
				_ = a.store.SaveSettings(s)
			}
		}
	}()
	events := make(chan tuiEvent, 256)
	done := make(chan struct{})
	workerCtx, cancelWorkers := context.WithCancel(tuiCtx)
	var refreshCoord *tuiRefreshCoordinator
	var stopRecreatedTUI func()
	var prevActiveHint func() string
	hasPrevActiveHint := false
	if a.quota != nil {
		prevActiveHint = a.quota.activeHint
		hasPrevActiveHint = true
	}
	defer func() {
		cancelWorkers()
		if refreshCoord != nil {
			refreshCoord.wait()
		}
		if hasPrevActiveHint && a.quota != nil {
			a.quota.activeHint = prevActiveHint
		}
		if stopRecreatedTUI != nil {
			stopRecreatedTUI()
		}
	}()
	var inputPaused atomic.Bool
	var inputBusy atomic.Bool
	inputExited := make(chan struct{})
	var closeDone sync.Once
	finish := func() {
		inputPaused.Store(true)
		closeDone.Do(func() { close(done) })
		cancelWorkers()
	}
	defer func() {
		finish()
		<-inputExited
	}()

	go func() {
		defer close(inputExited)
		for {
			if inputPaused.Load() {
				select {
				case <-done:
					return
				case <-time.After(20 * time.Millisecond):
				}
				continue
			}
			// readTerminalKey polls the terminal fd, so this worker remains
			// cancellable even when the terminal is idle.
			inputBusy.Store(true)
			key, readErr := readTerminalKeyPausedErr(inFile, &inputPaused)
			inputBusy.Store(false)
			if errors.Is(readErr, io.EOF) {
				select {
				case events <- tuiEOFEvent{}:
				case <-done:
				}
				return
			}
			if key == "" {
				select {
				case <-done:
					return
				default:
				}
				continue
			}
			select {
			case events <- tuiKeyEvent{key: key}:
			case <-done:
				return
			}
		}
	}()

	var activeHintAtom atomic.Value
	activeHintAtom.Store(state.active)
	var resolvedToken, resolvedEmail string
	startActiveResolve := func() {
		local := localActiveEmail(state.accounts, current)
		if local != "" || current == "" {
			state.active = local
			activeHintAtom.Store(state.active)
			state.resolvingToken = ""
			resolvedToken, resolvedEmail = current, local
			return
		}
		if current == resolvedToken && resolvedEmail != "" && state.accounts != nil {
			if _, ok := state.accounts.Get(resolvedEmail); ok {
				state.active = resolvedEmail
				activeHintAtom.Store(state.active)
				state.resolvingToken = ""
				return
			}
		}
		if state.resolvingToken == current {
			return
		}
		token := current
		snapshot := copyAccounts(state.accounts)
		state.resolvingToken = token
		go func() {
			email := a.activeHint(snapshot, token)
			if email == "" {
				resolveCtx, cancel := context.WithTimeout(workerCtx, 5*time.Second)
				email = a.activeEmail(resolveCtx, snapshot, token)
				cancel()
			}
			select {
			case events <- tuiActiveEvent{token: token, email: email}:
			case <-workerCtx.Done():
			}
		}()
	}
	accountsWatch := newAccountsFileWatch(a.store, a.paths.Accounts)
	accountsWatch.Changed()
	var credWatch *MultiFileWatch
	if a.credentials != nil && a.credentials.useFileSessionStore() {
		credWatch = NewMultiFileWatch(a.credentials.oauthTokenPaths()...)
		credWatch.Changed()
	}
	refreshCoord = newTUIRefreshCoordinator(
		workerCtx,
		a,
		state,
		events,
		func() { a.renderTUI(state, outFile) },
		func() { accountsWatch.Changed() },
	)
	startRefreshFor := refreshCoord.startFor
	startRefresh := refreshCoord.start
	invalidateRefresh := refreshCoord.invalidate

	var frameTimer *time.Timer
	var frameC <-chan time.Time
	armFrame := func() {
		now := time.Now()
		moving := state.moving(now)
		if !state.animation.active && !state.toastActive(now) && !moving && !state.ambient && !state.frameOwed {
			frameC = nil
			if frameTimer != nil {
				frameTimer.Stop()
			}
			return
		}
		interval := 50 * time.Millisecond
		switch {
		case moving || state.frameOwed:
			interval = tuiFrameInterval
		case state.ambient && !state.animation.active && !state.toastActive(now):
			interval = tuiAmbientFrame // only the dot breathes
		}
		if frameTimer == nil {
			frameTimer = time.NewTimer(interval)
		} else {
			if !frameTimer.Stop() {
				select {
				case <-frameTimer.C:
				default:
				}
			}
			frameTimer.Reset(interval)
		}
		frameC = frameTimer.C
	}

	resizeCh, stopResize := watchTerminalResize()
	defer stopResize()
	resizeTicker := time.NewTicker(time.Second)
	defer resizeTicker.Stop()
	var credentialC <-chan time.Time
	if credWatch != nil {
		credentialTicker := time.NewTicker(1500 * time.Millisecond)
		defer credentialTicker.Stop()
		credentialC = credentialTicker.C
	}
	// Every second the sync timer reads the accounts that are due (see
	// quotaDueAt), repaints when the minute turns so countdowns move, and
	// notices Antigravity's activity and other agy-swap processes.
	syncTicker := time.NewTicker(time.Second)
	defer syncTicker.Stop()
	activity := newTUIActivity(nil)
	if a.store != nil {
		activity = newTUIActivity(a.store.scanner)
	}
	pollMode := state.settings.Quota.PollMode
	if pollMode == "" {
		pollMode = "smart"
	}
	if state.settings.Quota.ActiveMinGapSeconds >= 10 {
		activity.minGap = time.Duration(state.settings.Quota.ActiveMinGapSeconds) * time.Second
	}
	if a.quota != nil {
		a.applyQuotaSettings(state.settings)
		a.quota.activeHint = func() string {
			v, _ := activeHintAtom.Load().(string)
			return v
		}
	}
	tried := map[string]time.Time{}
	var activityPolled time.Time
	lastMinute := time.Now().Minute()
	defer func() {
		if frameTimer != nil {
			frameTimer.Stop()
		}
	}()
	a.renderTUI(state, outFile)
	var draggingSplit bool
	// draggingThumb names the scroll view whose thumb is being dragged, and
	// thumbGrab and thumbTop where the thumb was caught and where its view starts.
	var draggingThumb string
	var thumbGrab, thumbTop int
	var lastClickTime time.Time
	var lastClickCol, lastClickRow int
	startActiveResolve()
	scheduleVaultWarm := func(targetAccounts *Accounts) {
		if a.vault == nil || targetAccounts == nil {
			return
		}
		snapshot := copyAccounts(targetAccounts)
		go func() {
			cache := a.warmVaultCache(workerCtx, snapshot)
			select {
			case events <- tuiVaultCacheEvent{cache: cache}:
			case <-workerCtx.Done():
			}
		}()
	}
	var credentialPolling bool
	scheduleCredentialPoll := func() {
		if a.credentials == nil || credentialPolling {
			return
		}
		credentialPolling = true
		go func() {
			tok := a.credentials.Current(workerCtx)
			select {
			case events <- tuiCredentialEvent{token: tok}:
			case <-workerCtx.Done():
			}
		}()
	}
	if a.credentials != nil && !a.credentials.useFileSessionStore() {
		scheduleCredentialPoll()
	}
	scheduleVaultWarm(accounts)
	startRefreshFor(state.startupRefreshEmails(time.Now().UTC(), pollMode), false, true, false)
	var pointerShapeFn func(string)
	if caps.pointerShapes {
		pointerShapeFn = func(shape string) { frames.send("\x1b]22;" + shape + "\x1b\\") }
	}
	if !a.shouldSkipUpdateCheck() {
		go func() {
			if latest := a.checkForUpdate(workerCtx); latest != "" {
				select {
				case events <- tuiUpdateEvent{latest: latest}:
				case <-workerCtx.Done():
				}
			}
		}()
	}
	armFrame()
	demoNotice := func() {
		state.message, state.messageType = errDemoUnavailable.Error(), "info"
	}

	var switching bool
	var activityPolling bool
	var localHubPolling bool
	var lastLocalHubAt time.Time
	var terminatedBySignal bool
	scheduleLocalHubRefresh := func(activeEmail string) {
		if a.demo || a.quota == nil || strings.TrimSpace(a.quota.localHubHome) == "" || activeEmail == "" || state.accounts == nil || localHubPolling {
			return
		}
		localHubPolling = true
		snapAccounts := copyAccounts(state.accounts)
		lastLocalHubAt = time.Now()
		go func() {
			hubCtx, cancel := context.WithTimeout(workerCtx, 2*time.Second)
			updated, ok := a.quota.RefreshActiveFromLocalHub(hubCtx, snapAccounts, activeEmail)
			cancel()
			ev := tuiLocalHubEvent{}
			if ok && updated != nil {
				ev = tuiLocalHubEvent{email: activeEmail, account: updated}
			}
			select {
			case events <- ev:
			case <-workerCtx.Done():
			}
		}()
	}

	suspendWithPause := func(action func() int, pauseAfter bool) int {
		if a.demo {
			demoNotice()
			return 1
		}
		invalidateRefresh()
		inputPaused.Store(true)
		waitUntilInputIdle(&inputBusy, tuiInputPollTimeout+150*time.Millisecond)
		resetPlatformInputState()
		a.resetTerminalLineReader()
		var keepPaused bool
		defer func() {
			if !keepPaused {
				inputPaused.Store(false)
			}
		}()
		frames.flush() // the terminal has everything before another program takes it
		leaveScreen()
		origTerm.Restore(false)
		raw = false
		// Distinguish os.Interrupt (cancel only the suspended action and return
		// to the TUI) from termination signals or parent cancellation (exit cleanly).
		sigCh := make(chan os.Signal, 2)
		signal.Notify(sigCh, termsig.Terminate(os.Interrupt)...)
		suspendCtx, cancelSuspend := context.WithCancel(context.WithoutCancel(tuiCtx))
		var gotSigint, gotSigterm atomic.Bool
		stopWatch := make(chan struct{})
		watchDone := make(chan struct{})
		go func() {
			defer close(watchDone)
			recordSig := func(sig os.Signal) {
				if sig == os.Interrupt {
					gotSigint.Store(true)
				} else {
					gotSigterm.Store(true)
				}
			}
			select {
			case sig := <-sigCh:
				recordSig(sig)
				cancelSuspend()
			case <-tuiCtx.Done():
				// If a caller bound rootCtx to os.Interrupt as well as SIGTERM,
				// give sigCh a brief window to deliver the concrete signal.
				select {
				case sig := <-sigCh:
					recordSig(sig)
				case <-time.After(15 * time.Millisecond):
				}
				cancelSuspend()
			case <-stopWatch:
			}
		}()
		ctx = suspendCtx
		code := action()
		interrupted := suspendCtx.Err() != nil
		if pauseAfter && !interrupted && !gotSigterm.Load() && tuiCtx.Err() == nil {
			fmt.Fprintf(a.Out, "\n%sPress Enter to return to agy-swap...%s", a.p.Gray, a.p.Reset)
			_, _ = a.readLine(suspendCtx, "")
		}
		close(stopWatch)
		<-watchDone
		signal.Stop(sigCh)
		cancelSuspend()
		if gotSigterm.Load() || (tuiCtx.Err() != nil && !gotSigint.Load()) {
			keepPaused = true
			terminatedBySignal = true
			ctx = tuiCtx
			finish()
			return code
		}
		if tuiCtx.Err() != nil && gotSigint.Load() {
			// Caller's rootCtx cancelled on os.Interrupt too; recover with a
			// termination-only context and clear in-flight worker flags tied to
			// the cancelled workerCtx so polling/switching never stall.
			if stopRecreatedTUI != nil {
				stopRecreatedTUI()
			}
			tuiCtx, stopRecreatedTUI = signal.NotifyContext(context.WithoutCancel(tuiCtx), termsig.Terminate()...)
			workerCtx, cancelWorkers = context.WithCancel(tuiCtx)
			refreshCoord.setWorkerContext(workerCtx)
			credentialPolling = false
			activityPolling = false
			localHubPolling = false
			switching = false
			state.job = nil
			state.resolvingToken = ""
		}
		ctx = tuiCtx
		switch {
		case code == 0:
			state.message, state.messageType = "Completed", "success"
		case interrupted:
			state.message, state.messageType = "Cancelled", "info"
		default:
			state.message, state.messageType = "Action failed", "error"
		}
		if _, stateErr := term.MakeRaw(int(inFile.Fd())); stateErr == nil {
			raw = true
		}
		enableTUIRawOutput(outFile)
		enterScreen()
		state.repaintWhole() // the screen was left, so the next frame is painted whole
		fresh, loadErr := a.store.Load(false)
		if loadErr == nil {
			state.setAccounts(fresh)
			if a.vault != nil {
				state.vaultCacheWarming = true
				scheduleVaultWarm(fresh)
			}
		}
		if a.credentials != nil && a.credentials.useFileSessionStore() {
			current = a.credentials.Current(ctx)
			if credWatch != nil {
				credWatch.Changed()
			}
			state.current = current
			resolvedToken, resolvedEmail = "", ""
			state.active = localActiveEmail(state.accounts, current)
			activeHintAtom.Store(state.active)
			startActiveResolve()
		} else {
			scheduleCredentialPoll()
		}
		a.renderTUI(state, outFile)
		return code
	}
	suspend := func(action func() int) int { return suspendWithPause(action, false) }
	suspendPause := func(action func() int) int { return suspendWithPause(action, true) }

	var jobID uint64
	startJob := func(kind, label string, work func(context.Context) tuiJobResult) {
		jobID++
		id := jobID
		state.job = &tuiJobState{ID: id, Kind: kind, Label: label, Started: time.Now()}
		state.message = ""
		state.beginAnimation("job", 0)
		a.renderTUI(state, outFile)
		go func() {
			result := work(workerCtx)
			select {
			case events <- tuiJobEvent{id: id, kind: kind, message: result.message, err: result.err, doctorChecks: result.doctorChecks, doctorHealthy: result.doctorHealthy}:
			case <-workerCtx.Done():
			}
		}()
	}

	// performSwitch switches in place: the dashboard stays on screen, with a
	// status line while the session is written, and a toast with the result.
	performSwitch := func() {
		email, account, ok := state.selectedAccount()
		if !ok || switching {
			return
		}
		switching = true
		invalidateRefresh()
		accountSnap := copyAccount(account)
		state.message, state.messageType = "Switching to "+email+"…", "info"
		a.renderTUI(state, outFile)
		go func() {
			message, kind := a.tuiSwitchAccount(workerCtx, email, accountSnap)
			fresh, loadErr := a.store.Load(false)
			var vaultCache map[string]bool
			if loadErr != nil {
				fresh = nil
			} else if fresh != nil {
				vaultCache = a.warmVaultCache(workerCtx, fresh)
			}
			cur := a.credentials.Current(workerCtx)
			select {
			case events <- tuiSwitchEvent{email: email, message: message, kind: kind, fresh: fresh, vaultCache: vaultCache, current: cur}:
			case <-workerCtx.Done():
			}
		}()
	}

	confirmSwitch := func() {
		state.beginSwitchConfirm()
		a.renderTUI(state, outFile)
	}

	ctrl := &tuiController{
		app:               a,
		state:             state,
		outFile:           outFile,
		ctx:               func() context.Context { return ctx },
		current:           func() string { return current },
		demoNotice:        demoNotice,
		suspend:           suspend,
		suspendPause:      suspendPause,
		startJob:          startJob,
		startRefresh:      startRefresh,
		startSmartRefresh: refreshCoord.startSmart,
		invalidateRefresh: invalidateRefresh,
		accountsChanged:   func() { accountsWatch.Changed() },
		performSwitch:     performSwitch,
		confirmSwitch:     confirmSwitch,
		finish:            finish,
	}

	var stagedEvent tuiEvent
	eventsBurst := 0
	for {
		if terminatedBySignal || tuiCtx.Err() != nil {
			finish()
			return 0
		}
		// A render can start motion (a new target, a dialog, a toast); keep
		// frames coming until it settles.
		if frameC == nil && (state.moving(time.Now()) || state.ambient || state.frameOwed) {
			armFrame()
		}
		var event tuiEvent
		if stagedEvent != nil {
			event = stagedEvent
			stagedEvent = nil
			eventsBurst++
		} else if eventsBurst < 8 {
			select {
			case ev := <-events:
				event = ev
				eventsBurst++
			default:
			}
		}
		if event == nil {
			eventsBurst = 0
			select {
			case <-tuiCtx.Done():
				finish()
				return 0
			case <-resizeCh:
				width, height, sizeErr := termSize(outFile)
				if sizeErr == nil && (width != state.width || height != state.height) {
					a.renderTUI(state, outFile)
				}
				continue
			case <-resizeTicker.C:
				width, height, sizeErr := termSize(outFile)
				if sizeErr == nil && (width != state.width || height != state.height) {
					a.renderTUI(state, outFile)
				}
				continue
			case <-credentialC:
				if credentialPolling || switching {
					continue
				}
				if credWatch != nil && !credWatch.Changed() {
					continue
				}
				scheduleCredentialPoll()
				continue
			case now := <-syncTicker.C:
				needsRender := false
				if now.Minute() != lastMinute {
					lastMinute = now.Minute()
					needsRender = true
				}
				if a.store != nil {
					state.circuitOpenCheckedAt = now
					if circuitOpen := a.loadAutoSwapState().CircuitOpen; circuitOpen != state.circuitOpen {
						state.circuitOpen = circuitOpen
						needsRender = true
					}
				}
				if needsRender {
					a.renderTUI(state, outFile)
				}
				if refreshCoord.busy() || switching || a.demo || a.quota == nil {
					continue
				}
				if accountsWatch.Changed() {
					startRefreshFor([]string{}, false, true, false) // another process changed accounts or quota-cache
					continue
				}
				if !activityPolling && now.Sub(activityPolled) >= tuiActivityPoll {
					activityPolling = true
					activityPolled = now
					a.startTUIActivityPoll(workerCtx, activity, state.active, now, events)
				}
				if due := state.dueEmailsForMode(now, tried, a.quota.BackoffUntil, false, pollMode); len(due) > 0 {
					for _, email := range due {
						tried[email] = now
					}
					startRefreshFor(due, false, true, false)
				}
				continue
			case <-frameC:
				now := time.Now()
				state.expireToast(now)
				state.advanceAnimation(now)
				if state.frameTick() {
					a.renderTUI(state, outFile)
				}
				armFrame()
				continue
			case ev := <-events:
				event = ev
			}
		}
		switch value := event.(type) {
		case tuiEOFEvent:
			finish()
			return 0
		case tuiCredentialEvent:
			credentialPolling = false
			if value.token != current {
				current = value.token
				state.current = current
				resolvedToken, resolvedEmail = "", ""
				state.active = localActiveEmail(state.accounts, current)
				activeHintAtom.Store(state.active)
				startActiveResolve()
				a.renderTUI(state, outFile)
			}
		case tuiVaultCacheEvent:
			state.vaultCacheWarming = false
			if state.vaultCache == nil {
				state.vaultCache = value.cache
			} else {
				for k, v := range value.cache {
					state.vaultCache[k] = v
				}
			}
			state.clampSelection()
			a.renderTUI(state, outFile)
		case tuiActivityPollEvent:
			activityPolling = false
			if value.passiveLimitHit && value.passiveAccounts != nil {
				accountsWatch.Changed()
				state.setAccountsWithVaultCache(value.passiveAccounts, value.passiveVault)
				activity.markRead(value.now)
				a.renderTUI(state, outFile)
				armFrame()
				if !refreshCoord.busy() && !switching && !a.demo && a.quota != nil {
					if due := state.passiveLimitRefreshEmails(value.now, tried, a.quota.BackoffUntil, tuiPassiveLimitRefreshGap); len(due) > 0 {
						for _, email := range due {
							tried[email] = value.now
						}
						startRefreshFor(due, false, true, false)
					}
				}
				continue
			}
			if !value.activeAt.IsZero() && value.activeAt.After(lastLocalHubAt) && !localHubPolling && !refreshCoord.busy() && !switching && !a.demo && a.quota != nil && strings.TrimSpace(a.quota.localHubHome) != "" && state.active != "" && value.now.Sub(lastLocalHubAt) >= tuiLocalHubRefreshGap {
				scheduleLocalHubRefresh(state.active)
			}
			if refreshCoord.busy() || switching || a.demo || a.quota == nil || !value.busy {
				continue
			}
			if due := state.dueEmailsForMode(value.now, tried, a.quota.BackoffUntil, true, pollMode); len(due) > 0 {
				for _, email := range due {
					tried[email] = value.now
				}
				activity.markRead(value.now)
				startRefreshFor(due, false, true, false)
			}
		case tuiLocalHubEvent:
			localHubPolling = false
			if applyLocalHubEvent(state.accounts, value.email, value.account) {
				accountsWatch.Changed()
				activity.markRead(time.Now())
				a.renderTUI(state, outFile)
				armFrame()
			}
		case tuiUpdateEvent:
			if value.latest != "" && state.availableUpdate != value.latest {
				state.availableUpdate = value.latest
				a.renderTUI(state, outFile)
			}
		case tuiSwitchEvent:
			switching = false
			accountsWatch.Changed()
			if credWatch != nil {
				credWatch.Changed()
			}
			if value.fresh != nil {
				state.setAccountsWithVaultCache(value.fresh, value.vaultCache)
			}
			current = value.current
			state.current = current
			if value.kind == "error" {
				resolvedToken, resolvedEmail = "", ""
				state.active = localActiveEmail(state.accounts, current)
			} else {
				resolvedToken, resolvedEmail = current, value.email
				state.active = value.email
			}
			activeHintAtom.Store(state.active)
			startActiveResolve()
			state.message, state.messageType = "", "info"
			state.showToast(value.message, value.kind)
			a.renderTUI(state, outFile)
			armFrame()
			if value.kind != "error" && value.email != "" && !a.demo && a.quota != nil && !refreshCoord.busy() {
				if acc, ok := state.accounts.Get(value.email); ok && accountNeedsPostSwitchVerify(acc, time.Now().UTC()) {
					startRefreshFor([]string{value.email}, false, true, false)
				}
			}
		case tuiAccountProgressEvent:
			if !refreshCoord.applyProgress(value) {
				continue
			}
			a.renderTUI(state, outFile)
			armFrame()
		case tuiAccountsEvent:
			if !refreshCoord.applyDone(value) {
				// A slower refresh must never overwrite a newer frame.
				continue
			}
			startActiveResolve()
			a.renderTUI(state, outFile)
			armFrame()
		case tuiActiveEvent:
			if value.token == current {
				resolvedToken, resolvedEmail = value.token, value.email
				state.active, state.resolvingToken = value.email, ""
				activeHintAtom.Store(state.active)
				state.focusActiveInitial(value.email)
				a.renderTUI(state, outFile)
				if (pollMode == "safe" || pollMode == "smart") && value.email != "" && !a.demo && a.quota != nil && !refreshCoord.busy() && !switching && state.startupRefreshNeededForMode(value.email, time.Now().UTC(), pollMode, candidateStaleWindow(state.settings)) {
					startRefreshFor([]string{value.email}, false, true, false)
				}
			}
		case tuiResizeEvent:
			state.width, state.height = maxInt(28, value.width), maxInt(12, value.height)
			a.renderTUI(state, outFile)
		case tuiJobEvent:
			if state.job == nil || state.job.ID != value.id {
				continue
			}
			state.job.Done = true
			state.job.Message = value.message
			state.job.Error = ""
			if value.err != nil {
				state.job.Error = value.err.Error()
				state.message, state.messageType = value.err.Error(), "error"
				state.beginAnimation("error", 360*time.Millisecond)
			} else {
				state.message, state.messageType = value.message, "success"
				state.beginAnimation("success", 360*time.Millisecond)
			}
			if value.kind == "doctor" {
				state.doctorChecks, state.doctorHealthy = value.doctorChecks, value.doctorHealthy
			}
			if value.kind == "backup-import" && value.err == nil {
				accountsWatch.Changed()
				if credWatch != nil {
					credWatch.Changed()
				}
				fresh, loadErr := a.store.Load(false)
				if loadErr == nil {
					state.setAccounts(fresh)
					if a.vault != nil {
						state.vaultCacheWarming = true
						scheduleVaultWarm(fresh)
					}
				}
				if a.credentials != nil && a.credentials.useFileSessionStore() {
					current = a.credentials.Current(ctx)
					state.current = current
					resolvedToken, resolvedEmail = "", ""
					startActiveResolve()
				} else {
					scheduleCredentialPoll()
				}
			}
			a.renderTUI(state, outFile)
			armFrame()
		case tuiKeyEvent:
			value, stagedEvent = coalescePointerKeyEvent(value, events)
			key := strings.ToLower(value.key)
			if steps, wheelCol, wheelRow, nextAfterWheel := coalesceWheelKeyEvent(value, events); steps != 0 || strings.HasPrefix(key, "wheel-") {
				if stagedEvent == nil {
					stagedEvent = nextAfterWheel
				}
				if steps != 0 {
					// The wheel scrolls the view under the pointer only while browsing;
					// under a modal (palette/dialog/form) never scroll the hidden dashboard.
					line, x := state.pointerAt(wheelCol, wheelRow)
					scrolled := false
					if state.mode == tuiBrowse {
						if hit, ok := state.hitAt(line, x, hitScroll, hitScrollbar); ok && wheelRow > 0 {
							scrolled = state.scrollBy(hit.key, 3*steps)
						}
					}
					if !scrolled {
						stepDir := 1
						count := steps
						if steps < 0 {
							stepDir = -1
							count = -steps
						}
						for range count {
							switch {
							case state.mode == tuiPalette:
								state.movePalette(stepDir)
							case state.mode == tuiLangPicker:
								state.moveLang(stepDir)
							case state.mode == tuiForm:
								state.moveForm(stepDir)
							case state.mode != tuiBrowse:
							case state.view == tuiViewProfiles:
								state.moveProfile(stepDir)
							case state.view == tuiViewHistory:
								state.moveHistory(stepDir)
							case state.view == tuiViewSettings:
								state.moveSettings(stepDir)
							case state.view == tuiViewDoctor:
								state.moveDoctor(stepDir)
							case state.view == tuiViewBackup:
								state.moveBackup(stepDir)
							default:
								state.move(stepDir)
							}
						}
					}
					a.renderTUI(state, outFile)
					armFrame()
				}
				continue
			}
			if strings.HasPrefix(key, "mouse:") {
				if a.tuiPointer(state, key, &tuiPointerState{
					dragging: &draggingSplit, thumb: &draggingThumb, grab: &thumbGrab, thumbTop: &thumbTop,
					lastTime: &lastClickTime, lastCol: &lastClickCol, lastRow: &lastClickRow,
					press: func(k string) {
						select {
						case events <- tuiKeyEvent{key: k}:
						default:
						}
					},
					confirmSwitch: confirmSwitch,
					shape:         pointerShapeFn,
				}) {
					a.renderTUI(state, outFile)
					armFrame()
				}
				continue
			}
			if ctrl.handleKeyEvent(value.key, key, armFrame) {
				return 0
			}
		}
	}
}

func coalesceWheelKeyEvent(first tuiKeyEvent, events <-chan tuiEvent) (dir, col, row int, staged tuiEvent) {
	dir, col, row = wheelEvent(strings.ToLower(first.key))
	if dir == 0 {
		return 0, 0, 0, nil
	}
	for {
		select {
		case next := <-events:
			if nextKey, ok := next.(tuiKeyEvent); ok {
				nextDir, nextCol, nextRow := wheelEvent(strings.ToLower(nextKey.key))
				if nextDir != 0 && nextCol == col && nextRow == row {
					dir += nextDir
					continue
				}
			}
			return dir, col, row, next
		default:
			return dir, col, row, nil
		}
	}
}

func coalescePointerKeyEvent(first tuiKeyEvent, events <-chan tuiEvent) (tuiKeyEvent, tuiEvent) {
	lower := strings.ToLower(first.key)
	var prefix string
	switch {
	case strings.HasPrefix(lower, "mouse:move:"):
		prefix = "mouse:move:"
	case strings.HasPrefix(lower, "mouse:drag:"):
		prefix = "mouse:drag:"
	default:
		return first, nil
	}
	latest := first
	for {
		select {
		case next := <-events:
			if nextKey, ok := next.(tuiKeyEvent); ok && strings.HasPrefix(strings.ToLower(nextKey.key), prefix) {
				latest = nextKey
				continue
			}
			return latest, next
		default:
			return latest, nil
		}
	}
}

func (a *Application) activeHint(accounts *Accounts, current string) string {
	if accounts == nil {
		return ""
	}
	local := localActiveEmail(accounts, current)
	if local != "" || current == "" || a.credentials == nil {
		return local
	}
	if matched := matchAccountByToken(context.Background(), accounts, a.vault, current); matched != "" {
		return matched
	}
	candidate := a.credentials.StoredActiveEmail()
	for _, email := range accounts.Order {
		if strings.EqualFold(email, candidate) {
			return email
		}
	}
	return ""
}
