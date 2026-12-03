package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// unwrapManagedAgyBinary resolves an agy-swap session-guard shell wrapper back
// to the underlying real `agy` executable so supervised runs execute `agy`
// directly without wrapper re-entry or silent `--dangerously-skip-permissions`.
func unwrapManagedAgyBinary(home, candidate string) string {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return ""
	}
	header, err := readHeaderBytes(candidate, 8192)
	if err != nil || len(header) == 0 {
		return candidate
	}
	text := string(header)
	if !strings.HasPrefix(text, "#!") || !strings.Contains(text, "Managed by agy-swap session guard") {
		return candidate
	}
	realPath := extractWrapperRealCommand(text)
	if realPath == "" && strings.TrimSpace(home) != "" {
		realPath = filepath.Join(home, ".local", "libexec", "agy")
	}
	if realPath != "" {
		if info, statErr := os.Stat(realPath); statErr == nil && !info.IsDir() {
			return realPath
		}
	}
	return candidate
}

// buildSupervisedAgyEnv constructs a clean child environment for direct `agy`
// execution: forces file token storage via the official agy 1.5.18 variable,
// marks the process as supervised to prevent wrapper re-entry, disables nested
// wrapper sync, and removes inherited WSL_INTEROP on macOS.
func buildSupervisedAgyEnv(base []string, goos string) []string {
	env := append([]string(nil), base...)
	if goos == "darwin" {
		env = withoutEnvKey(env, "WSL_INTEROP")
	}
	env = withoutEnvKey(env, "AGY_SWAP_SKIP_SYNC")
	env = withoutEnvKey(env, "AGY_SWAP_SUPERVISED")
	env = withoutEnvKey(env, "AGY_CLI_FORCE_FILE_TOKEN_STORAGE")
	env = append(env, "AGY_SWAP_SKIP_SYNC=1", "AGY_SWAP_SUPERVISED=1", "AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1")
	return env
}

// extractInitialPromptFromArgs returns the original -i / --prompt-interactive
// or -p / --prompt / --print prompt passed to `agy`, if any. Used as a
// fallback when a swapped transcript contains zero user turns.
func extractInitialPromptFromArgs(origArgs []string) string {
	prompt := ""
	for i := 0; i < len(origArgs); i++ {
		arg := origArgs[i]
		switch {
		case arg == "-i" || arg == "--prompt-interactive":
			if i+1 < len(origArgs) {
				i++
				if v := strings.TrimSpace(origArgs[i]); v != "" {
					prompt = v
				}
			}
		case arg == "-p" || arg == "--prompt" || arg == "--print":
			if i+1 < len(origArgs) && !strings.HasPrefix(origArgs[i+1], "-") {
				i++
				if v := strings.TrimSpace(origArgs[i]); v != "" {
					prompt = v
				}
			}
		case strings.HasPrefix(arg, "-i="):
			if v := strings.TrimSpace(strings.TrimPrefix(arg, "-i=")); v != "" {
				prompt = v
			}
		case strings.HasPrefix(arg, "--prompt-interactive="):
			if v := strings.TrimSpace(strings.TrimPrefix(arg, "--prompt-interactive=")); v != "" {
				prompt = v
			}
		case strings.HasPrefix(arg, "-p="):
			if v := strings.TrimSpace(strings.TrimPrefix(arg, "-p=")); v != "" {
				prompt = v
			}
		case strings.HasPrefix(arg, "--prompt="):
			if v := strings.TrimSpace(strings.TrimPrefix(arg, "--prompt=")); v != "" {
				prompt = v
			}
		case strings.HasPrefix(arg, "--print="):
			if v := strings.TrimSpace(strings.TrimPrefix(arg, "--print=")); v != "" {
				prompt = v
			}
		}
	}
	return prompt
}

func buildHandoffRelaunchArgsWithOptions(origArgs []string, handoffMode, handoffFile, convID, customPrompt string, stripModelFlag bool) []string {
	var preserved []string
	hadNonInteractivePrompt := false
	for i := 0; i < len(origArgs); i++ {
		arg := origArgs[i]
		switch {
		case stripModelFlag && (arg == "-m" || arg == "--model"):
			if i+1 < len(origArgs) {
				i++
			}
		case stripModelFlag && (strings.HasPrefix(arg, "--model=") || strings.HasPrefix(arg, "-m=")):
		case arg == "-p" || arg == "--prompt" || arg == "--print":
			hadNonInteractivePrompt = true
			if i+1 < len(origArgs) && !strings.HasPrefix(origArgs[i+1], "-") {
				i++
			}
		case strings.HasPrefix(arg, "--prompt=") || strings.HasPrefix(arg, "--print=") || strings.HasPrefix(arg, "-p="):
			hadNonInteractivePrompt = true
		case arg == "-c" || arg == "--continue":
			// Strip continue-last-conversation flag so clean-summary does not
			// accidentally resume the previous account's trajectory.
		case arg == "-i" || arg == "--prompt-interactive" || arg == "--conversation":
			if i+1 < len(origArgs) {
				i++
			}
		case arg == "--resume" || arg == "-r":
			if i+1 < len(origArgs) && !strings.HasPrefix(origArgs[i+1], "-") {
				i++
			}
		case strings.HasPrefix(arg, "--prompt-interactive=") || strings.HasPrefix(arg, "-i=") ||
			strings.HasPrefix(arg, "--resume=") || strings.HasPrefix(arg, "--conversation=") || strings.HasPrefix(arg, "-r="):
		default:
			preserved = append(preserved, arg)
		}
	}

	if handoffMode == "resume" && strings.TrimSpace(convID) != "" {
		preserved = append(preserved, "--resume", convID)
		if strings.TrimSpace(customPrompt) != "" {
			if hadNonInteractivePrompt {
				return append(preserved, "-p", customPrompt)
			}
			return append(preserved, "-i", customPrompt)
		}
		return preserved
	}
	if strings.TrimSpace(handoffFile) != "" {
		prompt := customPrompt
		if prompt == "" {
			prompt = fmt.Sprintf("Read %s and continue.", handoffFile)
		}
		if hadNonInteractivePrompt {
			return append(preserved, "-p", prompt)
		}
		return append(preserved, "-i", prompt)
	}
	return preserved
}

func buildHandoffRelaunchArgsWithPrompt(origArgs []string, handoffMode, handoffFile, convID, customPrompt string) []string {
	return buildHandoffRelaunchArgsWithOptions(origArgs, handoffMode, handoffFile, convID, customPrompt, false)
}

// buildHandoffRelaunchArgs builds the argument vector for relaunching `agy`
// after an account swap while preserving user model/output flags and never
// silently injecting `--dangerously-skip-permissions`.
func buildHandoffRelaunchArgs(origArgs []string, handoffMode, handoffFile, convID string) []string {
	return buildHandoffRelaunchArgsWithPrompt(origArgs, handoffMode, handoffFile, convID, "")
}

// buildHandoffRelaunchArgsForState builds the relaunch arguments with an explicit
// continuation or readiness directive based on whether activeWork was interrupted.
// lead says why the previous session ended; empty means a quota swap.
func buildHandoffRelaunchArgsForState(origArgs []string, handoffMode, handoffFile, convID string, activeWork bool, lead string) []string {
	return buildHandoffRelaunchArgsForRecovery(origArgs, handoffMode, handoffFile, convID, activeWork, lead, false)
}

func buildRecoveryRelaunchPrompt(handoffMode, handoffFile, convID string, activeWork bool, lead string, stripModelFlag bool) string {
	if strings.TrimSpace(lead) == "" {
		if stripModelFlag {
			lead = "Session swapped to a user-approved fallback account (previous model unavailable on this account)."
		} else {
			lead = "Session auto-swapped due to quota."
		}
	}
	if handoffMode == "resume" && strings.TrimSpace(convID) != "" {
		if activeWork {
			return fmt.Sprintf("%s Continue the in-progress task from where it stopped; verify current workspace state if needed and do not redo completed steps.", lead)
		}
		return ""
	}
	if strings.TrimSpace(handoffFile) != "" {
		if activeWork {
			return fmt.Sprintf("%s Read %s immediately and continue the in-progress task; verify any truncated details from the referenced context file line ranges or workspace files instead of guessing, and do not redo completed steps.", lead, handoffFile)
		}
		return fmt.Sprintf("%s Read %s to load context (verify any truncated details from the referenced context file line ranges or workspace files instead of guessing); if a user request is unanswered, answer it, otherwise confirm readiness in one line and wait.", lead, handoffFile)
	}
	return ""
}

// buildHandoffRelaunchArgsForRecovery is buildHandoffRelaunchArgsForState with
// optional stripping of explicit model flags when relaunching onto a user-approved
// fallback account that lacks the previous model.
func buildHandoffRelaunchArgsForRecovery(origArgs []string, handoffMode, handoffFile, convID string, activeWork bool, lead string, stripModelFlag bool) []string {
	prompt := buildRecoveryRelaunchPrompt(handoffMode, handoffFile, convID, activeWork, lead, stripModelFlag)
	return buildHandoffRelaunchArgsWithOptions(origArgs, handoffMode, handoffFile, convID, prompt, stripModelFlag)
}

// buildHandoffRelaunchArgsForHints extends buildHandoffRelaunchArgsWithOptions
// with sticky Plan Mode (--mode plan), an optional leading slashPrefix (only
// for clean-summary active continuations, never on --resume or idle prompts),
// and a user-language directive ("Respond in <UserLanguage>.").
func buildHandoffRelaunchArgsForHints(
	origArgs []string,
	handoffMode, handoffFile, convID, customPrompt string,
	stripModelFlag bool,
	modeState handoffModeState,
	slashPrefix string,
) []string {
	effectiveArgs := origArgs
	if modeState.PlanModeActive {
		effectiveArgs = withModeFlag(effectiveArgs, "plan")
	}

	prompt := strings.TrimSpace(customPrompt)
	isCleanSummary := handoffMode != "resume" && strings.TrimSpace(handoffFile) != ""
	if isCleanSummary {
		if prompt == "" {
			prompt = fmt.Sprintf("Read %s and continue.", handoffFile)
		}
		if prefix := strings.TrimSpace(slashPrefix); prefix != "" && !strings.Contains(lowerASCII(prompt), "confirm readiness in one line and wait") {
			lowerPrompt := lowerASCII(prompt)
			lowerPrefix := lowerASCII(prefix)
			if lowerPrompt != lowerPrefix && !strings.HasPrefix(lowerPrompt, lowerPrefix+" ") {
				prompt = prefix + " " + prompt
			}
		}
	}

	if lang := strings.TrimRight(strings.TrimSpace(modeState.UserLanguage), "."); lang != "" && prompt != "" {
		if !strings.Contains(prompt, lang) {
			prompt = strings.TrimRight(prompt, " ") + " Respond in " + lang + "."
		}
	}

	return buildHandoffRelaunchArgsWithOptions(effectiveArgs, handoffMode, handoffFile, convID, prompt, stripModelFlag)
}

// buildHandoffRelaunchArgsForRecoveryWithHints builds relaunch arguments using
// mode/language hints and optional same-account resume revival directives.
func buildHandoffRelaunchArgsForRecoveryWithHints(
	origArgs []string,
	handoffMode, handoffFile, convID string,
	activeWork bool,
	lead string,
	stripModelFlag bool,
	modeState handoffModeState,
	slashPrefix string,
	reviveHints sessionResumeReviveHints,
) []string {
	var prompt string
	if handoffMode == "resume" && strings.TrimSpace(convID) != "" && reviveHints.hasActivity() {
		prompt = buildSameAccountResumeRevivePrompt(reviveHints, modeState.UserLanguage)
	} else {
		prompt = buildRecoveryRelaunchPrompt(handoffMode, handoffFile, convID, activeWork, lead, stripModelFlag)
	}
	effectivePrefix := ""
	if activeWork {
		effectivePrefix = slashPrefix
	}
	return buildHandoffRelaunchArgsForHints(origArgs, handoffMode, handoffFile, convID, prompt, stripModelFlag, modeState, effectivePrefix)
}
