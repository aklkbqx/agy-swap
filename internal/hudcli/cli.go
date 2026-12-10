package hudcli

import (
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hud"
)

// Hooks injects optional app-level capabilities (like native click-handler
// registration) without coupling hudcli directly to internal/app.
type Hooks struct {
	InstallClickHandler   func() (string, error)
	UninstallClickHandler func() (string, error)
	ClickHandlerStatus    func() (installed bool, detail string)
}

// Run executes the requested subcommand, launches TUI Studio on a TTY, or prints a demo fallback.
func Run(
	args []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	version string,
	buildID string,
	getenv func(string) string,
) int {
	return RunWithHooks(args, stdin, stdout, stderr, version, buildID, getenv, Hooks{})
}

// RunWithHooks executes the requested subcommand with optional native hooks.
func RunWithHooks(
	args []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	version string,
	buildID string,
	getenv func(string) string,
	hooks Hooks,
) int {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	if len(args) == 0 {
		if inF, outF, ok := interactiveTTYFiles(stdin, stdout); ok {
			return runStudioSessionWithHooks(false, "", inF, outF, stderr, version, buildID, getenv, hooks)
		}
		return RunInteractiveNoArgs(stdout, version, buildID, getenv)
	}

	switch args[0] {
	case "render":
		out := hud.RenderReader(stdin, time.Now().UTC(), getenv)
		if out != "" {
			fmt.Fprintln(stdout, out)
		}
		return 0
	case "_refresh-git":
		if len(args) >= 3 {
			hud.RefreshGitCacheLocked(args[1], args[2], time.Now().UTC())
		}
		return 0
	case "ui", "studio":
		return cmdStudioWithHooks(args[1:], stdin, stdout, stderr, version, buildID, getenv, hooks)
	case "config":
		return cmdConfigWithHooks(args[1:], stdin, stdout, stderr, version, buildID, getenv, hooks)
	case "install":
		return cmdInstallWithHooks(args[1:], stdout, stderr, getenv, hooks)
	case "uninstall":
		return cmdUninstallWithHooks(args[1:], stdout, stderr, getenv, hooks)
	case "doctor":
		return cmdDoctorWithHooks(args[1:], stdout, stderr, version, buildID, getenv, hooks)
	case "demo":
		return cmdDemo(args[1:], stdout, stderr, getenv)
	case "layout":
		return cmdLayout(args[1:], stdout, stderr, getenv)
	case "layouts":
		return cmdLayouts(args[1:], stdout, stderr, getenv)
	case "theme":
		return cmdTheme(args[1:], stdout, stderr, getenv)
	case "themes":
		return cmdThemes(args[1:], stdout, stderr, getenv)
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "agy-statusline v%s (%s)\n", version, buildID)
		return 0
	case "help", "--help", "-h":
		printHelp(stdout, version)
		return 0
	default:
		fmt.Fprintf(stderr, "agy-statusline: unknown command %q\n\n", args[0])
		printHelp(stderr, version)
		return 2
	}
}

// RunInteractiveNoArgs prints a live preview and onboarding hint when invoked without a TTY.
func RunInteractiveNoArgs(stdout io.Writer, version, buildID string, getenv func(string) string) int {
	fmt.Fprintf(stdout, "agy-statusline v%s (%s)\n\n", version, buildID)
	width := resolveDemoWidth(0, getenv)
	cfg := hud.LoadUserConfig(getenv)
	fmt.Fprintln(stdout, hud.RenderDemoWithConfig(width, "idle", cfg, time.Now().UTC(), getenv))
	fmt.Fprintln(stdout, "\nRun 'agy-statusline' in a terminal to open TUI Studio, 'agy-statusline install' to enable in Antigravity CLI, or 'agy-statusline --help' for options.")
	return 0
}

func cmdInstallWithHooks(args []string, stdout, stderr io.Writer, getenv func(string) string, hooks Hooks) int {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	replace := fs.Bool("replace", false, "Replace agy's built-in status line instead of stacking below it")
	rawCommand := fs.Bool("raw-command", false, "Write bare binary path instead of fail-open shell guard")
	noClickHandler := fs.Bool("no-click-handler", false, "Skip registering the agy-swap:// OS click handler")
	settingsFlag := fs.String("settings", "", "Override path to Antigravity CLI settings.json")
	binFlag := fs.String("bin", "", "Override executable path recorded in settings.json")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	settingsPath := strings.TrimSpace(*settingsFlag)
	if settingsPath == "" {
		settingsPath = DefaultSettingsPath(getenv)
	}

	binPath := strings.TrimSpace(*binFlag)
	if binPath == "" {
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintf(stderr, "agy-statusline install: cannot locate binary: %v\n", err)
			return 1
		}
		binPath = exe
	}

	stackWithDefault := !*replace
	if err := InstallSettingsWithOptions(settingsPath, binPath, stackWithDefault, *rawCommand, runtime.GOOS); err != nil {
		fmt.Fprintf(stderr, "agy-statusline install: %v\n", err)
		return 1
	}

	rep := InspectSettings(settingsPath)
	guardLabel := "fail-open (exit 0 fallback)"
	if !rep.FailOpenGuard {
		guardLabel = "raw"
	}

	mode := "stacked below built-in statusLine"
	if *replace {
		mode = "replacing built-in statusLine"
	}
	fmt.Fprintf(stdout, "✓ Updated %s\n", settingsPath)
	fmt.Fprintf(stdout, "  binary  : %s\n", binPath)
	fmt.Fprintf(stdout, "  guard   : %s\n", guardLabel)
	fmt.Fprintf(stdout, "  command : %s\n", rep.StatusLine.Command)
	if rep.CompatShimPath != "" {
		target := rep.CompatShimTarget
		if target == "" {
			target = "(present)"
		}
		fmt.Fprintf(stdout, "  compat  : %s -> %s\n", rep.CompatShimPath, target)
	}
	cfg := hud.LoadUserConfig(getenv)
	fmt.Fprintf(stdout, "  mode    : %s (stack_with_default=%v)\n", mode, stackWithDefault)
	if !*noClickHandler && hooks.InstallClickHandler != nil {
		if detail, hErr := hooks.InstallClickHandler(); hErr != nil {
			fmt.Fprintf(stdout, "  click   : handler skipped (%v)\n", hErr)
		} else if detail != "" {
			fmt.Fprintf(stdout, "  click   : %s\n", detail)
		}
	}
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, hud.RenderDemoWithConfig(resolveDemoWidth(120, getenv), "idle", cfg, time.Now().UTC(), getenv))
	fmt.Fprintln(stdout, "\nIf an older open 'agy' window previously disabled its statusline, run '/statusline on' there (or restart agy).")
	return 0
}

func cmdUninstallWithHooks(args []string, stdout, stderr io.Writer, getenv func(string) string, hooks Hooks) int {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	settingsFlag := fs.String("settings", "", "Override path to Antigravity CLI settings.json")
	keepClickHandler := fs.Bool("keep-click-handler", false, "Keep the native agy-swap:// OS click handler installed")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	settingsPath := strings.TrimSpace(*settingsFlag)
	if settingsPath == "" {
		settingsPath = DefaultSettingsPath(getenv)
	}

	changed, err := UninstallSettings(settingsPath)
	if err != nil {
		fmt.Fprintf(stderr, "agy-statusline uninstall: %v\n", err)
		return 1
	}
	if !changed {
		fmt.Fprintf(stdout, "Nothing to change in %s.\n", settingsPath)
	} else {
		fmt.Fprintf(stdout, "✓ Reverted statusLine in %s\n", settingsPath)
	}
	if !*keepClickHandler && hooks.UninstallClickHandler != nil {
		if msg, hErr := hooks.UninstallClickHandler(); hErr != nil {
			fmt.Fprintf(stdout, "  click   : handler cleanup skipped (%v)\n", hErr)
		} else if msg != "" {
			fmt.Fprintf(stdout, "  click   : %s\n", msg)
		}
	}
	return 0
}

func cmdDemo(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	fs.SetOutput(stderr)
	width := fs.Int("width", 0, "Target terminal width (default: COLUMNS or 142)")
	state := fs.String("state", "idle", "Agent state preview: idle | thinking | confirm")
	themeFlag := fs.String("theme", "", "Theme name (see 'agy-statusline themes')")
	layoutFlag := fs.String("layout", "", "Layout archetype (see 'agy-statusline layouts')")
	singleLine := fs.Bool("single-line", false, "Render compact 1-line mode")
	all := fs.Bool("all", false, "Render 3-tier responsive showcase (142, 96, 52 cols)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cfg := hud.LoadUserConfig(getenv)
	if strings.TrimSpace(*themeFlag) != "" {
		cfg.Theme = hud.ResolveThemeName(*themeFlag, getenv)
	}
	if strings.TrimSpace(*layoutFlag) != "" {
		id, ok := hud.IsValidLayoutID(*layoutFlag)
		if !ok {
			fmt.Fprintf(stderr, "agy-statusline demo: unknown layout %q (available: %s)\n",
				*layoutFlag, strings.Join(hud.BuiltinLayoutNames(), ", "))
			return 2
		}
		cfg.Layout = id
		if id != hud.LayoutCustom {
			cfg.CustomRows = nil
			cfg.SegmentStyle = hud.SegInherit
			cfg.Alignment = hud.AlignInherit
			cfg.Density = hud.DensityInherit
			cfg.Divider = hud.DividerInherit
			cfg.MeterFormat = hud.MeterInherit
		}
	}
	if *singleLine {
		cfg.SingleLine = true
	}
	now := time.Now().UTC()

	if *all {
		for _, w := range []int{142, 96, 52} {
			fmt.Fprintf(stdout, "[%d cols · %s]\n", w, *state)
			fmt.Fprintln(stdout, hud.RenderDemoWithConfig(w, *state, cfg, now, getenv))
			fmt.Fprintln(stdout)
		}
		return 0
	}

	w := resolveDemoWidth(*width, getenv)
	fmt.Fprintln(stdout, hud.RenderDemoWithConfig(w, *state, cfg, now, getenv))
	return 0
}

func resolveDemoWidth(requested int, getenv func(string) string) int {
	if requested > 0 {
		return requested
	}
	if getenv != nil {
		if c := strings.TrimSpace(getenv("COLUMNS")); c != "" {
			if n, err := strconv.Atoi(c); err == nil && n > 0 {
				return n
			}
		}
	}
	return 142
}

func isColorEnabled(getenv func(string) string) bool {
	return getenv("NO_COLOR") == "" && !strings.EqualFold(getenv("TERM"), "dumb")
}

func cmdTheme(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("theme", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listFlag := fs.Bool("list", false, "List all built-in themes")
	shortList := fs.Bool("l", false, "List all built-in themes")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *listFlag || *shortList {
		return cmdThemes(nil, stdout, stderr, getenv)
	}

	rem := fs.Args()
	if len(rem) > 1 {
		fmt.Fprintln(stderr, "agy-statusline theme: expected at most 1 argument (<name|auto>)")
		return 2
	}

	colorEnabled := isColorEnabled(getenv)
	if len(rem) == 0 {
		active, source := hud.ResolveTheme("", getenv)
		fmt.Fprintf(stdout, "Active theme: %s (source=%s)\n\n", active, source)
		fmt.Fprintf(stdout, "  %s\n\n", hud.SamplePreviewWithDesc(active, colorEnabled))
		if envTheme := strings.TrimSpace(getenv("AGY_STATUSLINE_THEME")); envTheme != "" {
			fmt.Fprintf(stdout, "Note: AGY_STATUSLINE_THEME=%q is set in your environment.\n", envTheme)
		}
		fmt.Fprintln(stdout, "Switch with 'agy-statusline theme <name>', revert with 'agy-statusline theme auto', or list all with 'agy-statusline themes'.")
		return 0
	}

	target := strings.TrimSpace(rem[0])
	switch strings.ToLower(target) {
	case "auto", "reset", "clear":
		cfgPath, removed, err := hud.ClearThemePreference(getenv)
		if err != nil {
			fmt.Fprintf(stderr, "agy-statusline theme: %v\n", err)
			return 1
		}
		active, source := hud.ResolveTheme("", getenv)
		if removed {
			fmt.Fprintf(stdout, "✓ Cleared saved theme override (%s)\n", cfgPath)
		} else {
			fmt.Fprintln(stdout, "No saved theme override to clear (already following auto resolution).")
		}
		fmt.Fprintf(stdout, "  active theme : %s (source=%s)\n\n", active, source)
		fmt.Fprintf(stdout, "  %s\n", hud.SamplePreviewWithDesc(active, colorEnabled))
		return 0
	}

	canonical, ok := hud.IsValidThemeName(target)
	if !ok {
		fmt.Fprintf(stderr, "agy-statusline theme: unknown theme %q\n\nAvailable themes:\n  %s\n",
			target, strings.Join(hud.BuiltinThemeNames(), ", "))
		return 2
	}
	cfgPath, _, err := hud.SaveThemePreference(canonical, getenv)
	if err != nil {
		fmt.Fprintf(stderr, "agy-statusline theme: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "✓ Theme set to %q (saved in %s)\n", canonical, cfgPath)
	if envTheme := strings.TrimSpace(getenv("AGY_STATUSLINE_THEME")); envTheme != "" {
		fmt.Fprintf(stdout, "  note: AGY_STATUSLINE_THEME=%q is currently set in your shell and overrides saved config.\n", envTheme)
	}
	fmt.Fprintln(stdout)
	previewCfg := hud.LoadUserConfig(getenv)
	previewCfg.Theme = canonical
	fmt.Fprintf(stdout, "  %s\n\n", hud.SamplePreviewWithDesc(canonical, colorEnabled))
	fmt.Fprintln(stdout, hud.RenderDemoWithConfig(resolveDemoWidth(120, getenv), "idle", previewCfg, time.Now().UTC(), getenv))
	return 0
}

func cmdThemes(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("themes", flag.ContinueOnError)
	fs.SetOutput(stderr)
	catFlag := fs.String("category", "all", "Filter themes by category: all | dark | light | special")
	fullFlag := fs.Bool("full", false, "Render full 2-row demo preview per theme")
	widthFlag := fs.Int("width", 0, "Width used with --full previews (default: COLUMNS or 120)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cat := strings.ToLower(strings.TrimSpace(*catFlag))
	switch cat {
	case "", "all", "dark", "light", "special":
	default:
		fmt.Fprintf(stderr, "agy-statusline themes: unknown category %q (expected all, dark, light, or special)\n", cat)
		return 2
	}

	colorEnabled := isColorEnabled(getenv)
	active, source := hud.ResolveTheme("", getenv)
	allThemes := hud.BuiltinThemes()
	w := resolveDemoWidth(*widthFlag, getenv)
	if *widthFlag <= 0 && strings.TrimSpace(getenv("COLUMNS")) == "" {
		w = 120
	}
	now := time.Now().UTC()

	fmt.Fprintf(stdout, "Available themes (active: %s via %s):\n", active, source)
	sections := []struct {
		cat   hud.ThemeCategory
		title string
	}{
		{hud.ThemeCategoryDark, "Dark"},
		{hud.ThemeCategoryLight, "Light"},
		{hud.ThemeCategorySpecial, "Accessibility & Native"},
	}
	for _, sec := range sections {
		if cat != "" && cat != "all" && string(sec.cat) != cat {
			continue
		}
		fmt.Fprintf(stdout, "\n%s:\n", sec.title)
		for _, info := range allThemes {
			if info.Category != sec.cat {
				continue
			}
			mark := " "
			if info.Name == active {
				mark = "*"
			}
			if *fullFlag {
				fmt.Fprintf(stdout, " %s %s — %s\n%s\n\n", mark, info.Name, info.Description, hud.RenderDemo(w, "idle", info.Name, false, now, getenv))
			} else {
				fmt.Fprintf(stdout, " %s %s\n", mark, hud.SamplePreviewWithDesc(info.Name, colorEnabled))
			}
		}
	}
	fmt.Fprintln(stdout, "\nSwitch themes with 'agy-statusline theme <name>', revert with 'agy-statusline theme auto', or set AGY_STATUSLINE_THEME.")
	return 0
}

func printHelp(w io.Writer, version string) {
	fmt.Fprintf(w, `agy-statusline v%s — Responsive 2-row statusline HUD for Google Antigravity CLI (agy)

Usage:
  agy-statusline                  Open TUI Studio on a TTY, or render piped JSON from stdin
  agy-statusline ui [--no-mouse]  Launch interactive TUI Studio (alias: studio)
  agy-statusline config [cmd]     Open TUI Studio or run config [show|path|reset]
  agy-statusline render           Explicitly read StatusLineData JSON from stdin
  agy-statusline install          Register statusLine in ~/.gemini/antigravity-cli/settings.json
  agy-statusline uninstall        Revert statusLine to empty default in settings.json
  agy-statusline doctor           Inspect installation, settings.json, git, and agy-swap integration
  agy-statusline demo [flags]     Preview the HUD with synthetic data (--width, --state, --theme, --layout, --all)
  agy-statusline layout [name]    Show or switch persistent HUD layout archetype (cockpit, powerline, pills, ...)
  agy-statusline layouts [flags]  Preview all 8 built-in layouts (--compact, --width)
  agy-statusline theme [name|auto] Show or switch persistent color theme (--list to browse)
  agy-statusline themes [flags]   Preview all 21 built-in palettes (--category, --full, --width)
  agy-statusline version          Print version information

Studio / Install flags:
  --no-mouse                      Disable SGR mouse tracking in TUI Studio
  --replace                       Replace agy's built-in bar (stack_with_default=false)
  --raw-command                   Write bare binary path instead of fail-open shell guard
  --settings <path>               Custom settings.json path
  --bin <path>                    Custom executable path to record
`, version)
}
