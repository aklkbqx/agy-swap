package app

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"
)

// tuiStaleQuotaAge is how old quota numbers get before the detail says so:
// five missed background refreshes.
const tuiStaleQuotaAge = 5 * tuiAutoRefresh

// refreshNotice is what a finished refresh tells the user. A quiet refresh
// says nothing unless something failed.
func refreshNotice(quiet bool, errs map[string]string) (message, kind string, animate bool) {
	if len(errs) > 0 {
		return fmt.Sprintf("Usage refresh completed with %d warning(s)", len(errs)), "warning", !quiet
	}
	if quiet {
		return "", "", false
	}
	return "Usage refreshed", "success", true
}

type tuiMode uint8

const (
	tuiBrowse tuiMode = iota
	tuiSearch
	tuiPalette
	tuiForm
	tuiDialogOpen // a question or the help screen, see tuiDialog
	tuiLangPicker // [L] display language modal
)

type tuiView uint8

const (
	tuiViewDashboard tuiView = iota
	tuiViewProfiles
	tuiViewHistory
	tuiViewSettings
	tuiViewDoctor
	tuiViewBackup
)

type tuiFormField struct {
	Key     string
	Label   string
	Value   string
	Help    string
	Secret  bool
	Options []string
}

type tuiFormState struct {
	Kind         string
	Title        string
	Description  string
	Fields       []tuiFormField
	Index        int
	PreviousView tuiView
	OriginalKey  string
}

type tuiJobState struct {
	ID      uint64
	Kind    string
	Label   string
	Started time.Time
	Message string
	Error   string
	Done    bool
}

type tuiAnimation struct {
	kind   string
	start  time.Time
	until  time.Time
	phase  int
	active bool
}

const tuiToastDuration = 3 * time.Second

type tuiState struct {
	accounts        *Accounts
	current         string
	active          string
	selectedEmail   string
	selectedBefore  string
	search          string
	searchPrevious  string
	mode            tuiMode
	view            tuiView
	dialog          *tuiDialog
	paletteQuery    string
	paletteIndex    int
	form            *tuiFormState
	message         string
	messageType     string
	toast           string
	toastType       string
	toastUntil      time.Time
	quotaErrors     map[string]string
	refreshing      bool
	refreshDone     int
	refreshTotal    int
	resolvingToken  string
	availableUpdate string
	width           int
	height          int
	lang            string
	langIndex       int
	langBefore      string
	motionEnabled   bool
	// Motion: tweens by key, and when each one-off effect began.
	tweens          map[string]*tuiTween
	startedAt       time.Time
	viewChangedAt   time.Time
	modalOpenedAt   time.Time
	toastShownAt    time.Time
	activeChangedAt time.Time
	prevActive      string
	keyFlash        string
	keyFlashAt      time.Time
	statusSeen      map[string]tuiAccountStatus
	statusChangedAt map[string]time.Time
	dragging        bool
	// refreshStartedAt is when a refresh the user asked for began; ambient
	// says the active dot breathes, which keeps slow frames coming.
	refreshStartedAt    time.Time
	ambient             bool
	ambientDisabled     bool
	initialFocusPending bool
	// The last painted frame, so a redraw rewrites only changed rows.
	lastFrame      []string
	lastFrameWidth int
	// frames sends frames to the terminal for the interactive screen. Without
	// it (a test, a single paint) renderTUI writes the frame itself.
	frames *tuiFrameWriter
	// frameOwed says a timer frame was skipped because the terminal was still
	// taking the last one; frames keep coming until one is drawn.
	frameOwed      bool
	animation      tuiAnimation
	job            *tuiJobState
	settings       AppSettings
	settingsLoaded bool
	splitOffset    int
	// stackOffset moves the rule between list and detail on a stacked
	// dashboard, in rows from where it would sit; stackRule and stackRuleBase
	// are the body rows of the rule as drawn and with no offset, -1 for none.
	stackOffset int
	// scrolls are the scroll views by key ("list", "detail") and bandEmail
	// the account the selection band last covered. hits are the pointer
	// targets of the last frame, hover the one under the pointer and shape
	// the pointer shape last asked of the terminal.
	scrolls              map[string]*tuiScroll
	bandEmail            string
	hits                 []tuiHit
	paletteRows          []int
	hover                tuiHit
	shape                string
	stackRule            int
	stackRuleBase        int
	listHits             []string // email per list row of the last wide dashboard, "" for dividers and markers
	listFirstRow         int      // body index of the first list row
	bodyTop              int      // line index of the first body line in the last frame
	bodySplit            int      // column of the list/detail divider in the last dashboard body, 0 when single-column
	profileNames         []string
	profileIndex         int
	history              []historyEvent
	historyIndex         int
	settingsIndex        int
	doctorIndex          int
	backupIndex          int
	doctorChecks         []doctorCheck
	doctorHealthy        bool
	backupPath           string
	quitRequested        bool
	vault                AccountVault
	vaultCache           map[string]bool
	vaultCacheWarming    bool
	circuitOpen          bool
	circuitOpenCheckedAt time.Time
	preWarmTried         map[string]time.Time
	frameViews           map[string]tuiAccountView
}

func newTUIState(accounts *Accounts, current string) *tuiState {
	state := &tuiState{
		accounts:      accounts,
		current:       current,
		lang:          "en",
		quotaErrors:   map[string]string{},
		messageType:   "info",
		motionEnabled: tuiMotionEnabled(),
		stackRule:     -1,
		stackRuleBase: -1,
	}
	state.active = localActiveEmail(accounts, current)
	if state.active != "" && accounts != nil {
		for _, email := range accounts.Order {
			if strings.EqualFold(email, state.active) {
				state.selectedEmail = email
				break
			}
		}
	}
	if state.selectedEmail == "" && current != "" {
		state.initialFocusPending = true
	}
	state.clampSelection()
	return state
}

// markSelectionTouched records explicit user navigation so late async active
// resolution never overrides the row the user already chose.
func (s *tuiState) markSelectionTouched() {
	s.initialFocusPending = false
}

// focusActiveInitial moves initial focus onto email when the active account
// resolved asynchronously before the user moved away.
func (s *tuiState) focusActiveInitial(email string) bool {
	if !s.initialFocusPending || email == "" || s.accounts == nil {
		return false
	}
	if s.mode != tuiBrowse || s.view != tuiViewDashboard || s.search != "" {
		s.initialFocusPending = false
		return false
	}
	for _, visible := range s.visibleEmails() {
		if strings.EqualFold(visible, email) {
			s.selectedEmail = visible
			s.initialFocusPending = false
			s.bandEmail = visible
			delete(s.tweens, "selection")
			return true
		}
	}
	s.initialFocusPending = false
	return false
}

func (s *tuiState) accountNeedsAttention(email string) (bool, string) {
	if s.accounts != nil && isAccountReauthRequired(s.accounts.ByEmail[email]) {
		return true, "token requires sign-in"
	}
	if s.accounts != nil && s.vault != nil {
		if account, ok := s.accounts.ByEmail[email]; ok {
			ref := getString(account, "secret_ref")
			tokenData := getString(account, "token_data")
			if ref != "" && tokenData == "" {
				if s.vaultCache == nil {
					s.vaultCache = make(map[string]bool)
				}
				present, cached := s.vaultCache[ref]
				if !cached {
					if s.vaultCacheWarming {
						present = true
					} else {
						present = vaultHas(context.Background(), s.vault, ref)
						s.vaultCache[ref] = present
					}
				}
				if !present {
					return true, "secret vault entry is unavailable"
				}
			}
			if ref == "" && tokenData == "" {
				return true, "account has no saved token"
			}
		}
	}
	if s.quotaErrors != nil {
		if errStr, ok := s.quotaErrors[email]; ok && errStr != "" {
			return true, errStr
		}
	}
	if s.accounts != nil {
		if ineligible, ok := accountEligibility(s.accounts.ByEmail[email]); ok {
			return true, ineligible.Error()
		}
	}
	return false, ""
}

func (s *tuiState) matchesSearch(email string, account Account, query string) bool {
	if query == "" {
		return true
	}
	if strings.Contains(strings.ToLower(email), query) || strings.Contains(strings.ToLower(getString(account, "name")), query) {
		return true
	}
	for _, tag := range s.settings.Tags[email] {
		if strings.Contains(strings.ToLower(tag), query) {
			return true
		}
	}
	for alias, target := range s.settings.Aliases {
		if strings.EqualFold(target, email) && strings.Contains(strings.ToLower(alias), query) {
			return true
		}
	}
	return false
}

func (s *tuiState) partitionedEmails() (ready, attention []string) {
	if s.accounts == nil {
		return nil, nil
	}
	query := strings.ToLower(strings.TrimSpace(s.search))
	for _, email := range orderedAccountEmails(s.accounts) {
		if query != "" {
			account := s.accounts.ByEmail[email]
			if !s.matchesSearch(email, account, query) {
				continue
			}
		}
		if needs, _ := s.accountNeedsAttention(email); needs {
			attention = append(attention, email)
		} else {
			ready = append(ready, email)
		}
	}
	return ready, attention
}

func (s *tuiState) visibleEmails() []string {
	ready, attention := s.partitionedEmails()
	if len(attention) == 0 {
		return ready
	}
	if len(ready) == 0 {
		return attention
	}
	result := make([]string, 0, len(ready)+len(attention))
	result = append(result, ready...)
	result = append(result, attention...)
	return result
}

func (s *tuiState) selectedAccount() (string, Account, bool) {
	emails := s.visibleEmails()
	if len(emails) == 0 {
		return "", nil, false
	}
	if s.selectedEmail != "" {
		for _, email := range emails {
			if strings.EqualFold(email, s.selectedEmail) {
				return email, s.accounts.ByEmail[email], true
			}
		}
	}
	s.selectedEmail = emails[0]
	return emails[0], s.accounts.ByEmail[emails[0]], true
}

func (s *tuiState) clampSelection() {
	if s.accounts == nil {
		s.selectedEmail = ""
		return
	}
	emails := s.visibleEmails()
	if len(emails) == 0 {
		s.selectedEmail = ""
		return
	}
	for _, email := range emails {
		if strings.EqualFold(email, s.selectedEmail) {
			s.selectedEmail = email
			return
		}
	}
	s.selectedEmail = emails[0]
}

func (s *tuiState) setAccounts(accounts *Accounts) {
	s.setAccountsWithVaultCache(accounts, nil)
}

func (s *tuiState) setAccountsKeepingVaultCache(accounts *Accounts) {
	var preserved map[string]bool
	if len(s.vaultCache) > 0 && accounts != nil {
		preserved = make(map[string]bool, len(s.vaultCache))
		for _, email := range accounts.Order {
			if ref := getString(accounts.ByEmail[email], "secret_ref"); ref != "" {
				if present, ok := s.vaultCache[ref]; ok {
					preserved[ref] = present
				}
			}
		}
	}
	s.setAccountsWithVaultCache(accounts, preserved)
}

func (s *tuiState) setAccountsWithVaultCache(accounts *Accounts, vaultCache map[string]bool) {
	if accounts != nil {
		s.accounts = accounts
	}
	if accounts != nil || vaultCache != nil {
		s.vaultCache = vaultCache
	}
	s.clampSelection()
	if local := localActiveEmail(s.accounts, s.current); local != "" {
		s.active = local
	}
}

func (a *Application) warmVaultCache(ctx context.Context, accounts *Accounts) map[string]bool {
	return a.warmVaultCacheWithSeed(ctx, accounts, nil)
}

func (a *Application) warmVaultCacheWithSeed(ctx context.Context, accounts *Accounts, seed map[string]bool) map[string]bool {
	cache := make(map[string]bool, len(seed))
	for k, v := range seed {
		cache[k] = v
	}
	if a == nil || a.vault == nil || accounts == nil {
		return cache
	}
	for _, email := range accounts.Order {
		account := accounts.ByEmail[email]
		ref := getString(account, "secret_ref")
		tokenData := getString(account, "token_data")
		if ref != "" && tokenData == "" {
			if _, seen := cache[ref]; !seen {
				cache[ref] = vaultHas(ctx, a.vault, ref)
			}
		}
	}
	return cache
}

func (s *tuiState) showToast(message, kind string) {
	message = strings.TrimSpace(message)
	if message == "" {
		s.clearToast()
		return
	}
	if kind != "success" && kind != "error" && kind != "info" {
		kind = "info"
	}
	s.toast = message
	s.toastType = kind
	s.toastShownAt = time.Now()
	s.toastUntil = s.toastShownAt.Add(tuiToastDuration)
	// A toast replaces the generic action result in the status row. Keeping
	// both visible makes a successful switch look like two separate results.
	s.message = ""
	s.messageType = "info"
}

func (s *tuiState) clearToast() {
	s.toast = ""
	s.toastType = ""
	s.toastUntil = time.Time{}
}

func (s *tuiState) toastActive(now time.Time) bool {
	return s.toast != "" && (s.toastUntil.IsZero() || now.Before(s.toastUntil))
}

func (s *tuiState) expireToast(now time.Time) bool {
	if s.toast == "" || s.toastUntil.IsZero() || now.Before(s.toastUntil) {
		return false
	}
	s.clearToast()
	return true
}

func (s *tuiState) move(delta int) {
	emails := s.visibleEmails()
	if len(emails) == 0 {
		return
	}
	index := 0
	for i, email := range emails {
		if strings.EqualFold(email, s.selectedEmail) {
			index = i
			break
		}
	}
	index = (index + delta) % len(emails)
	if index < 0 {
		index += len(emails)
	}
	s.selectedEmail = emails[index]
	s.markSelectionTouched()
	s.beginAnimation("focus", 140*time.Millisecond)
}

func (s *tuiState) moveToBoundary(last bool) {
	emails := s.visibleEmails()
	if len(emails) == 0 {
		return
	}
	if last {
		s.selectedEmail = emails[len(emails)-1]
	} else {
		s.selectedEmail = emails[0]
	}
	s.markSelectionTouched()
	s.beginAnimation("focus", 140*time.Millisecond)
}

func (s *tuiState) beginSearch() {
	s.markSelectionTouched()
	s.searchPrevious = s.search
	s.selectedBefore = s.selectedEmail
	s.mode = tuiSearch
}

func (s *tuiState) cancelSearch() {
	s.search = s.searchPrevious
	if s.selectedBefore != "" {
		s.selectedEmail = s.selectedBefore
	}
	s.selectedBefore = ""
	s.mode = tuiBrowse
	s.clampSelection()
}

func (s *tuiState) beginLangPicker() {
	if s == nil {
		return
	}
	s.langBefore = normalizeTUILanguage(s.lang)
	s.lang = s.langBefore
	s.langIndex = tuiLangIndexFor(s.lang)
	s.mode = tuiLangPicker
	s.modalOpenedAt = time.Now()
}

func (s *tuiState) moveLang(delta int) {
	if s == nil || len(tuiLangOrder) == 0 {
		return
	}
	s.langIndex = (s.langIndex + delta) % len(tuiLangOrder)
	if s.langIndex < 0 {
		s.langIndex += len(tuiLangOrder)
	}
	s.lang = tuiLangOrder[s.langIndex].Code
}

func (s *tuiState) selectLangAt(idx int) {
	if s == nil || idx < 0 || idx >= len(tuiLangOrder) {
		return
	}
	s.langIndex = idx
	s.lang = tuiLangOrder[idx].Code
}

func (s *tuiState) cancelLangPicker() {
	if s == nil {
		return
	}
	if s.langBefore != "" {
		s.lang = normalizeTUILanguage(s.langBefore)
	}
	s.langIndex = tuiLangIndexFor(s.lang)
	s.mode = tuiBrowse
}

func (s *tuiState) langPickerRows() []int {
	// Lines 0..1 are title & blank air; rows 2..6 are the 5 locales.
	rows := []int{-1, -1}
	for i := range tuiLangOrder {
		rows = append(rows, i)
	}
	return rows
}

func (s *tuiState) beginAnimation(kind string, duration time.Duration) {
	if !s.motionEnabled {
		s.animation = tuiAnimation{}
		return
	}
	now := time.Now()
	s.animation = tuiAnimation{kind: kind, start: now, active: true}
	if duration > 0 {
		s.animation.until = now.Add(duration)
	}
}

func tuiMotionEnabled() bool {
	reduced := strings.ToLower(strings.TrimSpace(os.Getenv("AGY_SWAP_REDUCED_MOTION")))
	return reduced != "1" && reduced != "true" && reduced != "yes" && reduced != "on"
}

func (s *tuiState) advanceAnimation(now time.Time) bool {
	if !s.animation.active {
		return false
	}
	s.animation.phase++
	if !s.animation.until.IsZero() && !now.Before(s.animation.until) {
		s.animation.active = false
		return false
	}
	return true
}

func (s *tuiState) animationPhase() int {
	return s.animation.phase % 4
}

func cycleIndex(index, delta, total int) int {
	if total <= 0 {
		return 0
	}
	next := (index + delta) % total
	if next < 0 {
		next += total
	}
	return next
}

func (s *tuiState) moveProfile(delta int) {
	if len(s.profileNames) == 0 {
		return
	}
	s.profileIndex = cycleIndex(s.profileIndex, delta, len(s.profileNames))
	s.beginAnimation("focus", 140*time.Millisecond)
}

func (s *tuiState) moveHistory(delta int) {
	if len(s.history) == 0 {
		return
	}
	s.historyIndex = cycleIndex(s.historyIndex, delta, len(s.history))
	s.beginAnimation("focus", 140*time.Millisecond)
}

func (s *tuiState) moveSettings(delta int) {
	s.settingsIndex = cycleIndex(s.settingsIndex, delta, 5)
	s.beginAnimation("focus", 140*time.Millisecond)
}

func (s *tuiState) doctorActionCount() int {
	if s != nil && s.accounts != nil {
		for _, em := range s.accounts.Order {
			if _, ok := accountEligibility(s.accounts.ByEmail[em]); ok {
				return 4
			}
		}
	}
	return 3
}

func (s *tuiState) moveDoctor(delta int) {
	s.doctorIndex = cycleIndex(s.doctorIndex, delta, s.doctorActionCount())
	s.beginAnimation("focus", 140*time.Millisecond)
}

func (s *tuiState) moveBackup(delta int) {
	s.backupIndex = cycleIndex(s.backupIndex, delta, 4)
	s.beginAnimation("focus", 140*time.Millisecond)
}

func (s *tuiState) moveForm(delta int) {
	if s.form == nil || len(s.form.Fields) == 0 {
		return
	}
	s.form.Index = cycleIndex(s.form.Index, delta, len(s.form.Fields))
}

// adjustSplit widens (delta > 0) or narrows the list. On a stacked dashboard
// it grows or shrinks the list by half as many rows, a row being about two
// columns tall.
func (s *tuiState) adjustSplit(delta int) {
	if s.stacked() {
		s.stackOffset += delta / 2
		return
	}
	s.setSplit(s.splitOffset + delta)
}

// stacked says the last dashboard drawn placed sections vertically with a resizable rule.
func (s *tuiState) stacked() bool {
	return s != nil && s.view == tuiViewDashboard && s.stackRule > 0
}

// dragStackRule moves the stacked rule to a terminal row; the next frame
// clamps it to the rows the list and detail allow.
func (s *tuiState) dragStackRule(row int) {
	if s.stackRuleBase > 0 {
		s.stackOffset = row - 1 - s.bodyTop - s.stackRuleBase
	}
}

// splitMessage reports the divider or rule position after a change.
func (s *tuiState) splitMessage() string {
	if s.stacked() {
		return fmt.Sprintf("List height: %+d rows (drag or [/], = resets)", s.stackOffset)
	}
	return fmt.Sprintf("Split offset: %+d (drag or [/], = resets)", s.splitOffset)
}

// setSplit stores an offset from the default list width. On a known wide
// screen it stops at the narrowest and widest list the layout allows, so a
// keypress after hitting a limit always moves the divider.
func (s *tuiState) setSplit(offset int) {
	lo, hi := -40, 40
	if base, minLeft, maxLeft, _, ok := s.wideSplitBounds(); ok {
		lo, hi = minLeft-base, maxLeft-base
	}
	s.splitOffset = maxInt(lo, minInt(hi, offset))
}

func (s *tuiState) resetSplit() {
	if s.stacked() {
		s.stackOffset = 0
		return
	}
	s.splitOffset = 0
}

func (s *tuiState) wideSplitBounds() (baseLeft, minLeft, maxLeft, dividerCol int, ok bool) {
	if s == nil {
		return 0, 0, 0, 0, false
	}
	frameWidth, _ := tuiFrameBox(s.width)
	g := newTUIGeometry(frameWidth-2-tuiRails, s.height)
	if tuiLayoutPlanFor(g.frameWidth+tuiRails, g.frameHeight).arrangement != arrWide {
		return 0, 0, 0, 0, false
	}
	baseLeft, minLeft, maxLeft, leftWidth := tuiWideSplit(g.frameWidth, s.splitOffset)
	// Mouse columns start at 1: two edge columns, the list, two of air, then the divider.
	return baseLeft, minLeft, maxLeft, leftWidth + 5, true
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
