package app

import (
	"fmt"
	"strconv"
	"strings"
)

var cliBoolFlags = map[string]bool{
	"-h": true, "--help": true,
	"-v": true, "--version": true,
	"--verbose": true, "--refresh": true, "--force": true, "--json": true,
	"--restart-ide": true, "--no-restart-ide": true,
	"--dry-run": true, "--all": true, "--all-idle": true, "--disk-only": true, "--no-reload": true,
	"--add": true, "--list": true, "--next": true, "--auto-rotate": true,
	"--switch": true, "--status": true, "--logout": true,
	"--once": true, "--apply": true, "--merge": true, "--open": true,
	"--include-secrets": true, "--passphrase-stdin": true,
	"--auto-swap": true, "--clear": true, "--live": true,
	"--colab": true, "--legacy": true, "--plain": true,
	"--no-color": true, "--events-only": true,
}

func parseCLIInlineBool(raw string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	default:
		return false, false
	}
}

func expandFlagEquals(argv []string) []string {
	out := make([]string, 0, len(argv))
	for i, arg := range argv {
		if arg == "--" {
			out = append(out, argv[i:]...)
			break
		}
		if strings.HasPrefix(arg, "--") {
			if name, val, ok := strings.Cut(arg, "="); ok && name != "--" {
				if cliBoolFlags[name] {
					out = append(out, arg)
					continue
				}
				out = append(out, name, val)
				continue
			}
		}
		out = append(out, arg)
	}
	return out
}

func applyCLISwitchBoolFlag(name string, val bool, result *cliArgs) {
	switch name {
	case "--no-reload":
		result.noReload = val
		if val {
			result.noRestartIDE = true
		}
	case "--dry-run":
		result.dryRun = val
	case "--all":
		result.allTabs = val
	case "--all-idle":
		result.allIdle = val
	case "--disk-only":
		result.diskOnly = val
	}
}

func validateCLIArgs(result cliArgs) error {
	if result.command == "limit" {
		if result.limitClear && result.account == "" {
			return fmt.Errorf("limit clear requires ACCOUNT")
		}
		if !result.limitClear && (result.account == "" || result.duration == "") {
			return fmt.Errorf("limit set requires ACCOUNT and DURATION")
		}
	}
	isSwitchCmd := result.command == "switch" || result.legacySwitch || result.stringSwitch != ""
	hasSwitchFlag := result.dryRun || result.allTabs || result.allIdle || result.diskOnly || result.noReload || result.pid > 0
	if hasSwitchFlag && !isSwitchCmd {
		return fmt.Errorf("switch flags (--dry-run, --all, --all-idle, --disk-only, --pid, --no-reload) require the switch command")
	}
	if hasSwitchFlag && !result.help && result.account == "" && result.stringSwitch == "" {
		return fmt.Errorf("switch flags require an account")
	}
	if hasSwitchFlag && (result.legacyAdd || result.token != "" || result.legacyList || result.legacyLogout || result.legacyNext) {
		return fmt.Errorf("cannot combine switch flags with another command")
	}
	scopeCount := 0
	if result.allTabs {
		scopeCount++
	}
	if result.allIdle {
		scopeCount++
	}
	if result.diskOnly {
		scopeCount++
	}
	if result.pid > 0 {
		scopeCount++
	}
	if scopeCount > 1 {
		return fmt.Errorf("--all, --all-idle, --disk-only, and --pid are mutually exclusive")
	}
	return nil
}

func parseCLI(argv []string) (cliArgs, error) {
	argv = expandFlagEquals(argv)
	var result cliArgs
	result.group = "claude"
	if len(argv) == 0 {
		return result, nil
	}
	known := map[string]bool{"add": true, "list": true, "limits": true, "logout": true, "next": true, "switch": true, "sw": true, "remove": true, "status": true, "update": true, "version": true, "limit": true, "verify": true}
	i := 0
	if known[argv[0]] {
		result.command = argv[0]
		if result.command == "sw" {
			result.command = "switch"
		}
		i = 1
		if result.command == "limit" {
			if i >= len(argv) || (argv[i] != "set" && argv[i] != "clear") {
				return result, fmt.Errorf("limit requires the 'set' or 'clear' subcommand")
			}
			if argv[i] == "clear" {
				result.limitClear = true
				result.duration = "0s"
			}
			i++
		}
	}
	for i < len(argv) {
		arg := argv[i]
		name, raw, hasValue := strings.Cut(arg, "=")
		switch {
		case cliBoolFlags[name]:
			val := true
			if hasValue {
				var valid bool
				val, valid = parseCLIInlineBool(raw)
				if !valid {
					return result, fmt.Errorf("invalid boolean value %q for %s", raw, name)
				}
			}
			if err := result.applyBoolFlag(name, val); err != nil {
				return result, err
			}
		case strings.HasPrefix(arg, "-"):
			if err := result.applyValueFlag(arg, argv[i+1:]); err != nil {
				return result, err
			}
			i++
		default:
			if err := result.applyPositional(arg); err != nil {
				return result, err
			}
		}
		i++
	}
	return result, validateCLIArgs(result)
}

func (result *cliArgs) applyBoolFlag(name string, val bool) error {
	switch name {
	case "-h", "--help":
		result.help = val
	case "-v", "--version":
		result.version = val
	case "--verbose":
		result.verbose = val
	case "--refresh":
		result.refresh = val
	case "--force":
		result.force = val
	case "--json":
		result.jsonOut = val
	case "--restart-ide":
		result.restartIDE = val
	case "--no-restart-ide":
		result.noRestartIDE = val
	case "--no-reload", "--dry-run", "--all", "--all-idle", "--disk-only":
		applyCLISwitchBoolFlag(name, val, result)
	case "--add":
		result.legacyAdd = val
	case "--list":
		result.legacyList = val
	case "--next", "--auto-rotate":
		result.legacyNext = val
	case "--switch":
		result.legacySwitch = val
	case "--status":
		result.legacyStatus = val
	case "--logout":
		result.legacyLogout = val
	default:
		return fmt.Errorf("unrecognized argument: %s", name)
	}
	return nil
}

func (result *cliArgs) applyValueFlag(arg string, rest []string) error {
	switch arg {
	case "--pid", "--token", "--family", "--group", "--switch-to", "--remove":
	default:
		return fmt.Errorf("unrecognized argument: %s", arg)
	}
	if len(rest) == 0 {
		return fmt.Errorf("argument %s requires a value", arg)
	}
	value := rest[0]
	switch arg {
	case "--pid":
		parsedPID, convErr := strconv.Atoi(strings.TrimSpace(value))
		if convErr != nil || parsedPID <= 0 {
			return fmt.Errorf("invalid --pid value %q", value)
		}
		result.pid = parsedPID
	case "--token":
		if value != "-" {
			return fmt.Errorf("invalid choice for --token: %q (choose from '-')", value)
		}
		result.token = value
	case "--family":
		if !isQuotaFamily(value) {
			return fmt.Errorf("invalid family %q", value)
		}
		result.family = value
	case "--group":
		if !isQuotaFamily(value) {
			return fmt.Errorf("invalid group %q", value)
		}
		result.group = value
		result.groupSet = true
	case "--switch-to":
		result.stringSwitch = value
	case "--remove":
		result.legacyRemove = value
	}
	return nil
}

func (result *cliArgs) applyPositional(arg string) error {
	switch result.command {
	case "update":
		if arg != "check" || result.updateCheck {
			return fmt.Errorf("unexpected argument: %s", arg)
		}
		result.updateCheck = true
	case "switch", "remove", "verify":
		if result.account != "" {
			return fmt.Errorf("too many arguments")
		}
		result.account = arg
	case "limit":
		switch {
		case result.account == "":
			result.account = arg
		case !result.limitClear && result.duration == "":
			result.duration = arg
		default:
			return fmt.Errorf("too many arguments")
		}
	default:
		return fmt.Errorf("unexpected argument: %s", arg)
	}
	return nil
}
