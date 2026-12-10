package hudcli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hud"
	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
	"github.com/aklkbqx/agy-swap/v3/internal/hudstudio"
)

func interactiveTTYFiles(stdin io.Reader, stdout io.Writer) (*os.File, *os.File, bool) {
	inF, okIn := stdin.(*os.File)
	outF, okOut := stdout.(*os.File)
	if !okIn || !okOut || inF == nil || outF == nil {
		return nil, nil, false
	}
	if !hudstudio.IsTTY(inF.Fd()) || !hudstudio.IsTTY(outF.Fd()) {
		return nil, nil, false
	}
	return inF, outF, true
}

func cmdStudioWithHooks(args []string, stdin io.Reader, stdout, stderr io.Writer, version, buildID string, getenv func(string) string, hooks Hooks) int {
	fs := flag.NewFlagSet("ui", flag.ContinueOnError)
	fs.SetOutput(stderr)
	noMouse := fs.Bool("no-mouse", false, "Disable SGR mouse tracking inside TUI Studio")
	settingsFlag := fs.String("settings", "", "Override path to Antigravity CLI settings.json")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "agy-statusline ui: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	inF, outF, ok := interactiveTTYFiles(stdin, stdout)
	if !ok {
		fmt.Fprintln(stderr, "agy-statusline ui: interactive terminal (TTY) required (use 'agy-statusline demo' or 'agy-statusline config show' in non-interactive shells)")
		return 2
	}
	return runStudioSessionWithHooks(*noMouse, strings.TrimSpace(*settingsFlag), inF, outF, stderr, version, buildID, getenv, hooks)
}

func runStudioSessionWithHooks(
	noMouse bool,
	settingsOverride string,
	inF *os.File,
	outF *os.File,
	stderr io.Writer,
	version string,
	buildID string,
	getenv func(string) string,
	hooks Hooks,
) int {
	settingsPath := settingsOverride
	if settingsPath == "" {
		settingsPath = DefaultSettingsPath(getenv)
	}
	cwd, _ := os.Getwd()

	opts := hudstudio.Options{
		Version: version,
		BuildID: buildID,
		In:      inF,
		Out:     outF,
		InFD:    inF.Fd(),
		OutFD:   outF.Fd(),
		CWD:     cwd,
		Getenv:  getenv,
		Now:     func() time.Time { return time.Now().UTC() },
		NoMouse: noMouse,
		InspectSettings: func() hudstudio.SettingsStatus {
			return toStudioSettingsStatus(InspectSettings(settingsPath))
		},
		InstallSettings: func(stackWithDefault bool) (hudstudio.SettingsStatus, error) {
			exe, err := os.Executable()
			if err != nil {
				return toStudioSettingsStatus(InspectSettings(settingsPath)), err
			}
			if err := InstallSettingsWithOptions(settingsPath, exe, stackWithDefault, false, runtime.GOOS); err != nil {
				return toStudioSettingsStatus(InspectSettings(settingsPath)), err
			}
			return toStudioSettingsStatus(InspectSettings(settingsPath)), nil
		},
		Uninstall: func() (hudstudio.SettingsStatus, error) {
			if _, err := UninstallSettings(settingsPath); err != nil {
				return toStudioSettingsStatus(InspectSettings(settingsPath)), err
			}
			return toStudioSettingsStatus(InspectSettings(settingsPath)), nil
		},
		RunDoctor: func() hudstudio.DoctorReport {
			return collectDiagnostics(settingsPath, getenv, true).toStudioDoctorReport(getenv)
		},
		InstallClickHandler:   hooks.InstallClickHandler,
		UninstallClickHandler: hooks.UninstallClickHandler,
		ClickHandlerStatus:    hooks.ClickHandlerStatus,
	}

	if err := hudstudio.Run(opts); err != nil {
		fmt.Fprintf(stderr, "agy-statusline ui: %v\n", err)
		return 1
	}
	return 0
}

func toStudioSettingsStatus(rep SettingsReport) hudstudio.SettingsStatus {
	installed := rep.Valid &&
		rep.StatusLine.Type == "command" &&
		strings.TrimSpace(rep.StatusLine.Command) != "" &&
		(rep.StatusLine.Enabled == nil || *rep.StatusLine.Enabled)
	return hudstudio.SettingsStatus{
		Path:             rep.Path,
		Exists:           rep.Exists,
		Valid:            rep.Valid,
		Installed:        installed,
		StackWithDefault: rep.StatusLine.StackWithDefault,
		FailOpenGuard:    rep.FailOpenGuard,
		ColorScheme:      rep.ColorScheme,
		Command:          rep.StatusLine.Command,
	}
}

func cmdConfigWithHooks(args []string, stdin io.Reader, stdout, stderr io.Writer, version, buildID string, getenv func(string) string, hooks Hooks) int {
	if len(args) == 0 {
		if inF, outF, ok := interactiveTTYFiles(stdin, stdout); ok {
			return runStudioSessionWithHooks(false, "", inF, outF, stderr, version, buildID, getenv, hooks)
		}
		return cmdConfigShow(stdout, stderr, getenv)
	}

	switch args[0] {
	case "show", "print", "view":
		if len(args) > 1 {
			fmt.Fprintln(stderr, "agy-statusline config show: unexpected extra arguments")
			return 2
		}
		return cmdConfigShow(stdout, stderr, getenv)
	case "path":
		if len(args) > 1 {
			fmt.Fprintln(stderr, "agy-statusline config path: unexpected extra arguments")
			return 2
		}
		cfgPath := hud.ResolveConfigPath(getenv)
		if cfgPath == "" {
			fmt.Fprintln(stderr, "agy-statusline config path: cannot resolve config directory")
			return 1
		}
		fmt.Fprintln(stdout, cfgPath)
		return 0
	case "reset", "clear":
		if len(args) > 1 {
			fmt.Fprintln(stderr, "agy-statusline config reset: unexpected extra arguments")
			return 2
		}
		cfgPath, removed, err := hud.ResetUserConfig(getenv)
		if err != nil {
			fmt.Fprintf(stderr, "agy-statusline config reset: %v\n", err)
			return 1
		}
		if removed {
			fmt.Fprintf(stdout, "✓ Reset customization config (%s)\n", cfgPath)
		} else {
			fmt.Fprintf(stdout, "Already using default configuration (%s does not exist).\n", cfgPath)
		}
		return 0
	case "help", "--help", "-h":
		printConfigHelp(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "agy-statusline config: unknown subcommand %q\n\n", args[0])
		printConfigHelp(stderr)
		return 2
	}
}

func cmdConfigShow(stdout, stderr io.Writer, getenv func(string) string) int {
	cfgPath := hud.ResolveConfigPath(getenv)
	cfg := hud.LoadUserConfig(getenv)
	state := "defaults"
	if cfgPath != "" {
		if _, err := os.Stat(cfgPath); err == nil {
			state = "saved"
		}
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "agy-statusline config show: %v\n", err)
		return 1
	}
	if cfgPath == "" {
		cfgPath = "(unresolved)"
	}
	fmt.Fprintf(stdout, "Config file: %s (%s)\n%s\n", cfgPath, state, raw)
	return 0
}

func printConfigHelp(w io.Writer) {
	fmt.Fprintln(w, `Usage:
  agy-statusline config          Launch TUI Studio (or show config when non-TTY)
  agy-statusline config show     Print effective persistent configuration JSON
  agy-statusline config path     Print resolved config.json path
  agy-statusline config reset    Remove saved config.json and revert to defaults`)
}

type doctorSnapshot struct {
	exePath       string
	stateDir      string
	orphanTemps   int
	settings      SettingsReport
	agyPath       string
	gitPath       string
	swapDir       string
	swapInfo      hud.AgySwapInfo
	resolvedTheme string
	themeSource   string
	termVal       string
	colorTerm     string
	noColor       string
}

func collectDiagnostics(settingsPath string, getenv func(string) string, readOnly bool) doctorSnapshot {
	exePath := "unknown"
	if exe, err := os.Executable(); err == nil {
		exePath = exe
	}
	gitPath, _ := exec.LookPath("git")
	now := time.Now().UTC()
	var swapInfo hud.AgySwapInfo
	if readOnly {
		swapInfo = hud.LoadAgySwapInfoReadOnly("gemini", now, getenv)
	} else {
		swapInfo = hud.LoadAgySwapInfo(nil, "gemini", nil, now, getenv)
	}
	resolvedTheme, themeSource := hud.ResolveTheme("", getenv)
	stateDir := hud.ResolveStateDir(getenv)
	return doctorSnapshot{
		exePath:       exePath,
		stateDir:      stateDir,
		orphanTemps:   hud.CountOrphanedTemps(stateDir),
		settings:      InspectSettings(settingsPath),
		agyPath:       findAgyBinary(getenv),
		gitPath:       gitPath,
		swapDir:       hud.ResolveAgySwapDir(getenv),
		swapInfo:      swapInfo,
		resolvedTheme: resolvedTheme,
		themeSource:   themeSource,
		termVal:       getenv("TERM"),
		colorTerm:     getenv("COLORTERM"),
		noColor:       getenv("NO_COLOR"),
	}
}

func (d doctorSnapshot) toStudioDoctorReport(getenv func(string) string) hudstudio.DoctorReport {
	oldest := ""
	if d.swapInfo.OldestFleetAgeSec > 0 {
		oldest = formatDoctorAge(d.swapInfo.OldestFleetAgeSec)
	}
	return hudstudio.DoctorReport{
		BinaryPath:        d.exePath,
		ConfigPath:        hud.ResolveConfigPath(getenv),
		StateDir:          d.stateDir,
		OrphanedTemps:     d.orphanTemps,
		AgyCLIPath:        d.agyPath,
		GitPath:           d.gitPath,
		ThemeName:         d.resolvedTheme,
		ThemeSource:       d.themeSource,
		ColorTerm:         d.colorTerm,
		Term:              d.termVal,
		AgySwapConfigured: d.swapInfo.TotalAccounts > 0,
		AgySwapAccounts:   d.swapInfo.TotalAccounts,
		AgySwapReady:      d.swapInfo.ReadyReserves,
		AgySwapStale:      d.swapInfo.StaleFleetCount,
		AgySwapOldestAge:  oldest,
		AgySwapDir:        d.swapDir,
	}
}

func cmdDoctorWithHooks(args []string, stdout, stderr io.Writer, version, buildID string, getenv func(string) string, hooks Hooks) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	settingsFlag := fs.String("settings", "", "Override path to Antigravity CLI settings.json")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	settingsPath := strings.TrimSpace(*settingsFlag)
	if settingsPath == "" {
		settingsPath = DefaultSettingsPath(getenv)
	}

	d := collectDiagnostics(settingsPath, getenv, false)
	fmt.Fprintf(stdout, "agy-statusline doctor (v%s, %s)\n", version, buildID)
	printDoctorCore(stdout, d, getenv)
	printDoctorSettings(stdout, d.settings)
	printDoctorAgyAndSwap(stdout, d)
	printDoctorClickHealth(stdout, d, hooks)

	if d.settings.Exists && !d.settings.Valid {
		return 1
	}
	return 0
}

func printDoctorCore(stdout io.Writer, d doctorSnapshot, getenv func(string) string) {
	fmt.Fprintf(stdout, "  binary      : %s\n", d.exePath)
	if d.exePath != "" && d.exePath != "unknown" {
		symlinkPath := filepath.Join(filepath.Dir(d.exePath), "agy-statusline"+filepath.Ext(d.exePath))
		if info, err := os.Lstat(symlinkPath); err == nil {
			kind := "file"
			if info.Mode()&os.ModeSymlink != 0 {
				if target, rlErr := os.Readlink(symlinkPath); rlErr == nil {
					kind = "symlink -> " + target
				}
			}
			fmt.Fprintf(stdout, "  symlink     : %s (%s)\n", symlinkPath, kind)
		}
	}
	if cfgPath := hud.ResolveConfigPath(getenv); cfgPath != "" {
		cfgState := "defaults"
		if _, err := os.Stat(cfgPath); err == nil {
			cfgState = "saved"
		}
		fmt.Fprintf(stdout, "  config      : %s (%s)\n", cfgPath, cfgState)
	}
	if d.orphanTemps > 0 {
		fmt.Fprintf(stdout, "  state dir   : %s (%d orphaned temp files; auto-swept on next write)\n", d.stateDir, d.orphanTemps)
	} else {
		fmt.Fprintf(stdout, "  state dir   : %s (clean)\n", d.stateDir)
	}
}

func printDoctorSettings(stdout io.Writer, rep SettingsReport) {
	switch {
	case !rep.Exists:
		fmt.Fprintf(stdout, "  settings    : missing (%s)\n", rep.Path)
	case !rep.Valid:
		fmt.Fprintf(stdout, "  settings    : INVALID JSON (%s)\n", rep.Path)
	default:
		enabled := rep.StatusLine.Enabled == nil || *rep.StatusLine.Enabled
		guardLabel := "raw"
		if rep.FailOpenGuard {
			guardLabel = "fail-open (exit 0 fallback)"
		}
		fmt.Fprintf(stdout, "  settings    : valid (%s)\n", rep.Path)
		fmt.Fprintf(stdout, "  statusLine  : type=%q enabled=%v stack_with_default=%v guard=%s command=%q\n",
			rep.StatusLine.Type, enabled, rep.StatusLine.StackWithDefault, guardLabel, rep.StatusLine.Command)
	}
	if rep.CompatShimPath != "" {
		target := rep.CompatShimTarget
		if target == "" {
			target = "(regular file)"
		}
		fmt.Fprintf(stdout, "  compat shim : %s -> %s\n", rep.CompatShimPath, target)
	}
}

func printDoctorAgyAndSwap(stdout io.Writer, d doctorSnapshot) {
	if d.agyPath != "" {
		fmt.Fprintf(stdout, "  agy CLI     : %s\n", d.agyPath)
	} else {
		fmt.Fprintln(stdout, "  agy CLI     : not found on PATH or ~/.local/libexec/agy")
	}
	if d.gitPath != "" {
		fmt.Fprintf(stdout, "  git         : %s\n", d.gitPath)
	} else {
		fmt.Fprintln(stdout, "  git         : not found")
	}
	if d.swapInfo.TotalAccounts > 0 {
		freshNote := "fresh"
		if d.swapInfo.StaleFleetCount > 0 {
			freshNote = fmt.Sprintf("%d stale, oldest %s — run 'agy-swap limits' or 'agy-swap watch' to refresh",
				d.swapInfo.StaleFleetCount, formatDoctorAge(d.swapInfo.OldestFleetAgeSec))
		}
		fmt.Fprintf(stdout, "  agy-swap    : detected (%d accounts, %d ready for Gemini, %s; 0 secrets read) [%s]\n",
			d.swapInfo.TotalAccounts, d.swapInfo.ReadyReserves, freshNote, d.swapDir)
	} else {
		fmt.Fprintf(stdout, "  agy-swap    : not configured (%s)\n", d.swapDir)
	}
	fmt.Fprintf(stdout, "  theme       : %s (source=%s colorScheme=%q COLORTERM=%q TERM=%q NO_COLOR=%q)\n",
		d.resolvedTheme, d.themeSource, d.settings.ColorScheme, d.colorTerm, d.termVal, d.noColor)
}

func printDoctorClickHealth(stdout io.Writer, d doctorSnapshot, hooks Hooks) {
	secPath := hudipc.ClickSecretPath(d.swapDir)
	if secPath == "" {
		fmt.Fprintln(stdout, "  click key   : unresolved swap directory")
	} else if info, err := os.Stat(secPath); err != nil {
		fmt.Fprintf(stdout, "  click key   : not yet created (%s; auto-created 0600 on first live render)\n", secPath)
	} else {
		perm := info.Mode().Perm()
		if perm&0o077 != 0 {
			fmt.Fprintf(stdout, "  click key   : INSECURE permissions %#o on %s (expected 0600)\n", perm, secPath)
		} else {
			fmt.Fprintf(stdout, "  click key   : ok (%#o, %s)\n", perm, secPath)
		}
	}

	if hooks.ClickHandlerStatus != nil {
		installed, detail := hooks.ClickHandlerStatus()
		statusLabel := "not registered"
		if installed {
			statusLabel = "registered"
		}
		if detail != "" {
			fmt.Fprintf(stdout, "  click URL   : %s (%s)\n", statusLabel, detail)
		} else {
			fmt.Fprintf(stdout, "  click URL   : %s\n", statusLabel)
		}
	}
}

func formatDoctorAge(seconds int64) string {
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	mins := seconds / 60
	if mins < 60 {
		return fmt.Sprintf("%dm", mins)
	}
	hours := mins / 60
	if hours < 24 {
		return fmt.Sprintf("%dh%02dm", hours, mins%60)
	}
	return fmt.Sprintf("%dd%dh", hours/24, hours%24)
}

func findAgyBinary(getenv func(string) string) string {
	if p, err := exec.LookPath("agy"); err == nil {
		return p
	}
	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home != "" {
		for _, cand := range []string{
			filepath.Join(home, ".local", "bin", "agy"),
			filepath.Join(home, ".local", "libexec", "agy"),
		} {
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				return cand
			}
		}
	}
	return ""
}
