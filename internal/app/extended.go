package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type extendedOptions struct {
	Model           string
	Help            bool
	JSON            bool
	Force           bool
	Refresh         bool
	Once            bool
	Apply           bool
	Merge           bool
	Open            bool
	IncludeSecrets  bool
	PassphraseStdin bool
	Passphrase      string
	Output          string
	Dir             string
	Account         string
	Target          string
	Profile         string
	Policy          string
	Reserves        []string
	ReservesSet     bool
	Family          string
	Tag             string
	Mode            string
	Handoff         string
	AutoSwap        bool
	Live            bool
	Colab           bool
	Legacy          bool
	Plain           bool
	IntervalSet     bool
	NoColor         bool
	Verbose         bool
	EventsOnly      bool
	Slot            string
	Width           int
	RunArgs         []string
	Interval        time.Duration
	Limit           int
	LimitSet        bool
	Threshold       int
	PID             int
	Stage           string
	List            bool
	Clear           bool
}

func extendedCommandName(argv []string) string {
	argv = expandFlagEquals(argv)
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--" {
			return ""
		}
		if strings.HasPrefix(arg, "-") {
			if extendedOptionTakesValue(arg) {
				i++
			}
			continue
		}
		return arg
	}
	return ""
}

func extendedCommandExcludesInterrupt(argv []string) bool {
	return extendedCommandName(argv) == "run"
}

func isExtendedCommand(argv []string) bool {
	switch extendedCommandName(argv) {
	case "doctor", "config", "quota", "alias", "tag", "profile", "bind", "unbind", "recommend", "statusline", "watch", "history", "logs", "stats", "forecast", "backup", "metrics", "completion", "account", "target", "run", "sessions", "auto-swap", "click-handler", "click-debug", "_open-url", "install-agy", "install", "agy", "colab", "donate", "sponsor":
		return true
	default:
		return false
	}
}

func isRunOwnFlag(arg string) bool {
	name, _, hasEq := strings.Cut(arg, "=")
	switch name {
	case "-h", "--help", "--json", "--force", "--auto-swap":
		return true
	case "--account", "--target", "--profile", "--family", "--handoff", "--":
		return !hasEq
	default:
		return false
	}
}

func applyExtendedBoolFlag(arg string, opts *extendedOptions) bool {
	targets := map[string]*bool{
		"-h":                 &opts.Help,
		"--help":             &opts.Help,
		"--json":             &opts.JSON,
		"--force":            &opts.Force,
		"--refresh":          &opts.Refresh,
		"--once":             &opts.Once,
		"--apply":            &opts.Apply,
		"--merge":            &opts.Merge,
		"--open":             &opts.Open,
		"--include-secrets":  &opts.IncludeSecrets,
		"--passphrase-stdin": &opts.PassphraseStdin,
		"--auto-swap":        &opts.AutoSwap,
		"--list":             &opts.List,
		"--clear":            &opts.Clear,
		"--live":             &opts.Live,
		"--colab":            &opts.Colab,
		"--legacy":           &opts.Legacy,
		"--plain":            &opts.Plain,
		"--no-color":         &opts.NoColor,
		"-v":                 &opts.Verbose,
		"--verbose":          &opts.Verbose,
		"--events-only":      &opts.EventsOnly,
	}
	name, rawVal, hasEq := strings.Cut(arg, "=")
	if ptr, ok := targets[name]; ok {
		if !hasEq {
			*ptr = true
			return true
		}
		if b, parsed := parseCLIInlineBool(rawVal); parsed {
			*ptr = b
			return true
		}
		return false
	}
	return false
}

func applyExtendedValidatedFlag(arg string, value string, opts *extendedOptions) error {
	switch arg {
	case "--family":
		if value != "" && !isQuotaFamily(value) {
			return fmt.Errorf("invalid family %q", value)
		}
		opts.Family = value
	case "--handoff":
		mode := strings.ToLower(strings.TrimSpace(value))
		if mode != "clean-summary" && mode != "resume" {
			return fmt.Errorf("invalid --handoff %q (use clean-summary or resume)", value)
		}
		opts.Handoff = mode
	case "--reserve":
		opts.ReservesSet = true
		if value != "" {
			opts.Reserves = strings.Split(value, ",")
		}
	case "--interval":
		interval, parseErr := time.ParseDuration(value)
		if parseErr != nil || interval < time.Second || interval > 24*time.Hour {
			return errors.New("interval must be between 1s and 24h")
		}
		opts.Interval = interval
		opts.IntervalSet = true
	case "--width":
		width, parseErr := strconv.Atoi(value)
		if parseErr != nil || width < 20 || width > 500 {
			return errors.New("width must be between 20 and 500")
		}
		opts.Width = width
	case "--limit":
		limit, parseErr := strconv.Atoi(value)
		if parseErr != nil || limit < 1 || limit > 10000 {
			return errors.New("limit must be between 1 and 10000")
		}
		opts.Limit = limit
		opts.LimitSet = true
	case "--threshold":
		threshold, parseErr := strconv.Atoi(value)
		if parseErr != nil || threshold < 0 || threshold > 100 {
			return errors.New("threshold must be between 0 and 100")
		}
		opts.Threshold = threshold
	case "--pid":
		pid, parseErr := strconv.Atoi(value)
		if parseErr != nil || pid < 1 {
			return errors.New("pid must be a positive integer")
		}
		opts.PID = pid
	}
	return nil
}

func applyExtendedValueFlag(arg string, take func() (string, error), opts *extendedOptions) (bool, error) {
	strFlags := map[string]struct {
		dst   *string
		clean bool
	}{
		"--passphrase": {&opts.Passphrase, false},
		"--output":     {&opts.Output, false},
		"--dir":        {&opts.Dir, false},
		"-d":           {&opts.Dir, false},
		"--account":    {&opts.Account, false},
		"--target":     {&opts.Target, true},
		"--profile":    {&opts.Profile, false},
		"--tag":        {&opts.Tag, true},
		"--mode":       {&opts.Mode, false},
		"--policy":     {&opts.Policy, false},
		"--stage":      {&opts.Stage, true},
		"--slot":       {&opts.Slot, true},
	}
	if spec, ok := strFlags[arg]; ok {
		value, err := take()
		if err != nil {
			return true, err
		}
		if spec.clean {
			value = cleanText(value)
		}
		*spec.dst = value
		return true, nil
	}
	if !oneOf(arg, "--family", "--handoff", "--reserve", "--interval", "--limit", "--threshold", "--pid", "--width") {
		return false, nil
	}
	value, err := take()
	if err != nil {
		return true, err
	}
	return true, applyExtendedValidatedFlag(arg, value, opts)
}

func parseExtended(argv []string) (string, extendedOptions, []string, error) {
	argv = expandFlagEquals(argv)
	if len(argv) == 0 {
		return "", extendedOptions{}, nil, errors.New("missing command")
	}
	argv = normalizeExtendedArgv(argv)
	command := argv[0]
	opts := extendedOptions{Interval: 60 * time.Second, Limit: 20, Threshold: -1}
	var positional []string
	for i := 1; i < len(argv); i++ {
		arg := argv[i]
		if command == "run" && strings.HasPrefix(arg, "-") && !isRunOwnFlag(arg) {
			opts.RunArgs = append([]string(nil), argv[i:]...)
			break
		}
		if arg == "--" {
			opts.RunArgs = append([]string(nil), argv[i+1:]...)
			break
		}
		if command == "auto-swap" && arg == "--model" {
			if i+1 >= len(argv) {
				return "", opts, nil, errors.New("--model requires a value")
			}
			i++
			opts.Model = cleanText(argv[i])
			continue
		}
		if applyExtendedBoolFlag(arg, &opts) {
			continue
		}
		take := func() (string, error) {
			if i+1 >= len(argv) {
				return "", fmt.Errorf("%s requires a value", arg)
			}
			i++
			return argv[i], nil
		}
		handled, err := applyExtendedValueFlag(arg, take, &opts)
		if err != nil {
			return "", opts, nil, err
		}
		if handled {
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return "", opts, nil, fmt.Errorf("unknown option %s", arg)
		}
		positional = append(positional, arg)
	}
	return command, opts, positional, nil
}

func normalizeExtendedArgv(argv []string) []string {
	commandIndex := 0
	for commandIndex < len(argv) {
		arg := argv[commandIndex]
		if !strings.HasPrefix(arg, "-") {
			break
		}
		if extendedOptionTakesValue(arg) {
			commandIndex += 2
		} else {
			commandIndex++
		}
	}
	if commandIndex <= 0 || commandIndex >= len(argv) {
		return argv
	}
	result := make([]string, 0, len(argv))
	result = append(result, argv[commandIndex])
	result = append(result, argv[:commandIndex]...)
	result = append(result, argv[commandIndex+1:]...)
	return result
}

func extendedOptionTakesValue(arg string) bool {
	switch arg {
	case "--passphrase", "--output", "--dir", "-d", "--account", "--target", "--profile", "--family", "--tag", "--mode", "--handoff", "--interval", "--limit", "--threshold", "--policy", "--reserve", "--pid", "--stage", "--slot", "--width":
		return true
	default:
		return false
	}
}

type extendedEnvelope struct {
	Schema   int      `json:"schema_version"`
	Command  string   `json:"command"`
	OK       bool     `json:"ok"`
	Data     any      `json:"data,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Error    string   `json:"error,omitempty"`
}

func (a *Application) extendedResult(command string, opts extendedOptions, data any, warnings []string) int {
	if opts.JSON {
		return a.writeJSON(extendedEnvelope{Schema: stateSchema, Command: command, OK: true, Data: data, Warnings: warnings})
	}
	return 0
}

func (a *Application) extendedError(command string, opts extendedOptions, err error) int {
	if opts.JSON {
		a.writeJSON(extendedEnvelope{Schema: stateSchema, Command: command, Error: err.Error()})
		return 1
	}
	fmt.Fprintf(a.Err, "agy-swap: %s: %v\n", command, err)
	return 1
}

func (a *Application) writeJSON(value any) int {
	encoder := json.NewEncoder(a.Out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		fmt.Fprintf(a.Err, "agy-swap: cannot write JSON: %v\n", err)
		return 1
	}
	return 0
}

func (a *Application) runExtended(ctx context.Context, argv []string) int {
	command, opts, positional, err := parseExtended(argv)
	if err != nil {
		return a.extendedError(firstString(command, "command"), opts, err)
	}
	if opts.Help {
		if command == "colab" {
			a.printColabUsage(a.Out)
			return 0
		}
		a.printUsage(a.Out)
		return 0
	}
	if command == "config" && len(positional) > 0 && positional[0] == "check" {
		if err := inspectionArgs(argv, positional); err != nil {
			return a.extendedError("config check", opts, err)
		}
		return a.cmdConfigCheck(opts)
	}
	if command == "quota" {
		if len(positional) != 1 || positional[0] != "explain" {
			return a.extendedError("quota", opts, errors.New("usage: quota explain [--account ACCOUNT] [--family FAMILY]"))
		}
		if err := inspectionArgs(argv, positional, "--account", "--family"); err != nil {
			return a.extendedError("quota explain", opts, err)
		}
		return a.cmdQuotaExplain(opts)
	}
	if command == "auto-swap" && len(positional) > 0 && strings.EqualFold(positional[0], "simulate") {
		if err := inspectionArgs(argv, positional, "--profile", "--family", "--model"); err != nil {
			return a.extendedError("auto-swap simulate", opts, err)
		}
		return a.cmdSwapSimulation(opts)
	}
	if opts.Model != "" {
		return a.extendedError(command, opts, errors.New("--model requires auto-swap simulate"))
	}
	a.syncQuotaSettings()
	switch command {
	case "completion", "doctor", "donate", "sponsor", "history", "logs", "stats", "config", "alias", "tag", "profile", "bind", "unbind", "target", "sessions", "click-debug", "colab":
	default:
		a.reconcileActiveSession(ctx)
	}
	var code int
	switch command {
	case "doctor":
		code = a.cmdDoctor(ctx, opts)
	case "config":
		code = a.cmdConfig(opts, positional)
	case "alias":
		code = a.cmdAlias(opts, positional)
	case "tag":
		code = a.cmdTag(opts, positional)
	case "profile":
		code = a.cmdProfile(opts, positional)
	case "bind":
		code = a.cmdBind(opts, positional)
	case "unbind":
		code = a.cmdUnbind(opts, positional)
	case "recommend":
		code = a.cmdRecommend(ctx, opts, positional)
	case "statusline":
		code = a.cmdStatusline(ctx, opts, positional)
	case "watch":
		code = a.cmdWatch(ctx, opts, positional)
	case "history":
		code = a.cmdHistory(opts, positional)
	case "logs":
		code = a.cmdLogs(opts, positional)
	case "stats":
		code = a.cmdHistoryStats(opts)
	case "forecast":
		code = a.cmdForecast(ctx, opts, positional)
	case "backup":
		code = a.cmdBackup(ctx, opts, positional)
	case "metrics":
		code = a.cmdMetrics(ctx, opts, positional)
	case "completion":
		code = a.cmdCompletion(opts, positional)
	case "account":
		code = a.cmdAccount(ctx, opts, positional)
	case "target":
		code = a.cmdTarget(opts, positional)
	case "run":
		code = a.cmdRunNow(ctx, opts, positional)
	case "sessions":
		code = a.cmdSessions(opts)
	case "auto-swap":
		code = a.cmdAutoSwap(ctx, opts, positional)
	case "click-handler":
		code = a.cmdClickHandler(opts, positional)
	case "click-debug":
		code = a.cmdClickDebug(opts, positional)
	case "_open-url":
		code = a.cmdOpenURL(ctx, opts, positional)
	case "install-agy", "install", "agy":
		code = a.cmdInstallAgy(ctx, opts, positional)
	case "colab":
		code = a.cmdColab(ctx, opts, positional)
	case "donate", "sponsor":
		code = a.cmdDonate(ctx, opts, positional)
	default:
		return a.extendedError(command, opts, fmt.Errorf("unknown command %q", command))
	}
	return code
}

func accountSummary(account Account, active bool) map[string]any {
	info := resolveAccountTier(account)
	usableModels := accountAvailableModels(account, 0)
	disabledModels := accountDisabledModels(account)
	modelSummary := accountPositiveModelSummary(account)
	result := map[string]any{
		"email":           getString(account, "email"),
		"name":            getString(account, "name"),
		"active":          active,
		"protected":       accountIsProtected(account),
		"secret_ref":      getString(account, "secret_ref"),
		"has_token":       getString(account, "token_data") != "" || getString(account, "secret_ref") != "",
		"tier_id":         info.ID,
		"tier_name":       info.Name,
		"paid":            info.Paid,
		"trial":           info.Trial,
		"usable_models":   usableModels,
		"disabled_models": disabledModels,
	}
	if modelSummary != "" {
		result["model_summary"] = modelSummary
	}
	if usablePct, known := bestUsableSharedPoolRemainingPctAt(account, time.Now().UTC()); known {
		result["usable_remaining_pct"] = usablePct
	} else {
		result["usable_remaining_pct"] = nil
	}
	if info.Source != "" {
		result["tier_source"] = info.Source
	}
	if info.Unified {
		result["unified"] = true
	}
	if info.UnifiedFallback {
		result["tier_unverified"] = true
	}
	if info.Override != "" {
		result["paid_override"] = info.Override
	}
	if snapshot := getMap(account["quota_snapshot"]); snapshot != nil {
		result["quota"] = snapshot
	}
	if limits := getMap(account["quota_limits"]); len(limits) > 0 {
		result["cooldowns"] = limits
	}
	if ineligible, ok := accountEligibility(account); ok {
		state := "verify_required"
		if ineligible.Suspended {
			state = "suspended"
		}
		result["eligibility"] = map[string]any{
			"state":   state,
			"reason":  ineligible.Reason,
			"message": ineligible.Message,
			"has_url": ineligible.URL != "",
		}
	}
	return result
}

func (a *Application) allAccountSummaries(ctx context.Context, accounts *Accounts) []map[string]any {
	active := a.activeEmail(ctx, accounts, a.credentials.Current(ctx))
	emails := orderedAccountEmails(accounts)
	result := make([]map[string]any, 0, len(emails))
	for _, email := range emails {
		result = append(result, accountSummary(accounts.ByEmail[email], strings.EqualFold(active, email)))
	}
	return result
}

func (a *Application) loadSettings() (AppSettings, error) {
	if a == nil || a.store == nil {
		return defaultSettings(), nil
	}
	return a.store.LoadSettings()
}

func resolveConfiguredTarget(target string, accounts *Accounts, settings AppSettings) (string, error) {
	target = strings.TrimSpace(target)
	seen := map[string]bool{}
	for i := 0; i < 8; i++ {
		if next, ok := settings.Aliases[target]; ok {
			if seen[target] {
				return "", errors.New("alias cycle detected")
			}
			seen[target] = true
			target = next
			continue
		}
		if profile, ok := settings.Profiles[target]; ok {
			target = profile.Account
			continue
		}
		break
	}
	return resolveTarget(target, accounts)
}

func validateAliasName(name string) error {
	if name == "" || strings.ContainsAny(name, " /\\\t\n") || len(name) > 64 {
		return errors.New("alias name must be 1-64 characters without spaces or slashes")
	}
	return nil
}

func (a *Application) cmdAccountPaidOverride(accounts *Accounts, opts extendedOptions, sub string, positional []string) int {
	if len(positional) < 2 {
		return a.extendedError("account "+sub, opts, fmt.Errorf("usage: account %s ACCOUNT", sub))
	}
	email, resolveErr := resolveConfiguredTarget(positional[1], accounts, mustSettings(a.store))
	if resolveErr != nil || email == "" {
		if resolveErr == nil {
			resolveErr = errors.New("account not found")
		}
		return a.extendedError("account "+sub, opts, resolveErr)
	}
	acc := accounts.ByEmail[email]
	current := resolveAccountTier(acc)
	if sub == "paid" && (current.Class == tierClassFree || current.Class == tierClassUnknown) {
		return a.extendedError("account "+sub, opts, fmt.Errorf("cannot mark %s as paid (%s tier)", email, firstString(current.Name, "unknown")))
	}
	if sub == "auto-paid" {
		delete(acc, "paid_override")
	} else {
		acc["paid_override"] = sub
	}
	if err := a.store.Save(accounts); err != nil {
		return a.extendedError("account "+sub, opts, err)
	}
	updated := resolveAccountTier(acc)
	data := map[string]any{"email": email, "paid": updated.Paid, "paid_override": updated.Override}
	if opts.JSON {
		return a.extendedResult("account "+sub, opts, data, nil)
	}
	if sub == "auto-paid" {
		mode := "non-paid"
		if updated.Paid {
			mode = "paid"
		}
		fmt.Fprintf(a.Out, "Reset paid status for %s to auto (%s).\n", email, mode)
		return 0
	}
	fmt.Fprintf(a.Out, "Marked %s as %s.\n", email, sub)
	return 0
}

func (a *Application) cmdAccountMigrate(ctx context.Context, accounts *Accounts, opts extendedOptions) int {
	if !opts.Force {
		return a.extendedError("account migrate", opts, errors.New("migration changes token storage; rerun with --force"))
	}
	migrated, skipped, remaining := 0, 0, 0
	var replaced []string
	for _, email := range accounts.Order {
		account := accounts.ByEmail[email]
		token := getString(account, "token_data")
		if token == "" {
			skipped++
			continue
		}
		old, ok := a.saveAccountSecret(ctx, account, token)
		if !ok {
			skipped++
			remaining++
			continue
		}
		migrated++
		if old != "" {
			replaced = append(replaced, old)
		}
	}
	if err := a.store.Save(accounts); err != nil {
		return a.extendedError("account migrate", opts, err)
	}
	a.deleteReplacedSecrets(ctx, replaced)
	data := map[string]any{"migrated": migrated, "skipped": skipped, "remaining_plaintext": remaining}
	if opts.JSON {
		return a.extendedResult("account migrate", opts, data, nil)
	}
	fmt.Fprintf(a.Out, "Migrated %d account(s); %d remain in legacy storage.\n", migrated, remaining)
	return 0
}

func (a *Application) cmdAccount(ctx context.Context, opts extendedOptions, positional []string) int {
	sub := "list"
	if len(positional) > 0 {
		sub = positional[0]
	}
	accounts, err := a.store.Load(true)
	if err != nil {
		return a.extendedError("account "+sub, opts, err)
	}
	switch sub {
	case "list":
		data := a.allAccountSummaries(ctx, accounts)
		if opts.JSON {
			return a.extendedResult("account list", opts, data, nil)
		}
		for i, item := range data {
			fmt.Fprintf(a.Out, "%d  %s  %s\n", i+1, item["email"], item["name"])
		}
		return 0
	case "show":
		if len(positional) < 2 {
			return a.extendedError("account show", opts, errors.New("usage: account show ACCOUNT"))
		}
		email, resolveErr := resolveConfiguredTarget(positional[1], accounts, mustSettings(a.store))
		if resolveErr != nil || email == "" {
			if resolveErr == nil {
				resolveErr = errors.New("account not found")
			}
			return a.extendedError("account show", opts, resolveErr)
		}
		data := accountSummary(accounts.ByEmail[email], strings.EqualFold(email, a.activeEmail(ctx, accounts, a.credentials.Current(ctx))))
		if opts.JSON {
			return a.extendedResult("account show", opts, data, nil)
		}
		b, _ := json.MarshalIndent(data, "", "  ")
		fmt.Fprintln(a.Out, string(b))
		return 0
	case "protect", "unprotect":
		if len(positional) < 2 {
			return a.extendedError("account "+sub, opts, fmt.Errorf("usage: account %s ACCOUNT", sub))
		}
		email, resolveErr := resolveConfiguredTarget(positional[1], accounts, mustSettings(a.store))
		if resolveErr != nil || email == "" {
			if resolveErr == nil {
				resolveErr = errors.New("account not found")
			}
			return a.extendedError("account "+sub, opts, resolveErr)
		}
		protect := sub == "protect"
		acc := accounts.ByEmail[email]
		if protect {
			acc["protected"] = true
		} else {
			delete(acc, "protected")
		}
		if err := a.store.Save(accounts); err != nil {
			return a.extendedError("account "+sub, opts, err)
		}
		if !protect {
			touchPoolWake(a.paths, "account_unprotected")
		}
		data := map[string]any{"email": email, "protected": protect}
		if opts.JSON {
			return a.extendedResult("account "+sub, opts, data, nil)
		}
		if protect {
			fmt.Fprintf(a.Out, "Protected %s from automatic rotation.\n", email)
		} else {
			fmt.Fprintf(a.Out, "Removed protection from %s.\n", email)
		}
		return 0
	case "paid", "unpaid", "auto-paid":
		return a.cmdAccountPaidOverride(accounts, opts, sub, positional)
	case "migrate":
		return a.cmdAccountMigrate(ctx, accounts, opts)
	default:
		return a.extendedError("account", opts, errors.New("usage: account <list|show|protect|unprotect|paid|unpaid|auto-paid|migrate>"))
	}
}

func mustSettings(store *Store) AppSettings { settings, _ := store.LoadSettings(); return settings }
