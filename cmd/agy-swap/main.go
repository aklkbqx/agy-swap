package main

import (
	"context"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/app"
	"github.com/aklkbqx/agy-swap/v3/internal/hud"
	"github.com/aklkbqx/agy-swap/v3/internal/hudcli"
)

var version = "3.1.0"
var buildID = "dev"

func main() {
	if code, handled := tryHUDFastPath(os.Args); handled {
		os.Exit(code)
	}

	application, err := app.New(version, os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		_, _ = os.Stderr.WriteString("agy-swap: " + err.Error() + "\n")
		os.Exit(1)
	}
	application.BuildID = buildID

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	code := application.Run(ctx, resolveAppArgs(os.Args))
	cancel()
	os.Exit(code)
}

func resolveAppArgs(argv []string) []string {
	if len(argv) == 0 {
		return nil
	}
	base := binaryBaseName(argv[0])
	if base == "agy-statusline" || base == "agy-statusline.exe" {
		return append([]string{"statusline"}, argv[1:]...)
	}
	return argv[1:]
}

func binaryBaseName(arg0 string) string {
	s := strings.TrimSpace(arg0)
	if idx := strings.LastIndexAny(s, `/\`); idx >= 0 {
		s = s[idx+1:]
	}
	return strings.ToLower(s)
}

func hudHooks() hudcli.Hooks {
	return hudcli.Hooks{
		InstallClickHandler: func() (string, error) {
			info, err := app.InstallClickHandlerForBinary("")
			if err != nil {
				return "", err
			}
			if info.Path != "" {
				return info.Method + " (" + info.Path + ")", nil
			}
			return info.Method, nil
		},
		UninstallClickHandler: func() (string, error) {
			return "removed agy-swap:// handler", app.UninstallClickHandler()
		},
		ClickHandlerStatus: func() (bool, string) {
			info := app.InspectClickHandler()
			detail := info.Method
			if info.Path != "" {
				detail += " · " + info.Path
			}
			return info.Installed, detail
		},
	}
}

// tryHUDFastPath serves statusline render, _refresh-git, and Studio/HUD commands
// without initializing the vault, HTTP stack, or keychain unless needed.
func tryHUDFastPath(argv []string) (int, bool) {
	if len(argv) == 0 {
		return 0, false
	}
	base := binaryBaseName(argv[0])
	if base == "agy-statusline" || base == "agy-statusline.exe" {
		args := argv[1:]
		if len(args) == 0 && stdinIsPiped() {
			return renderStatuslineFast(), true
		}
		if len(args) >= 1 && (args[0] == "render" || args[0] == "_refresh-git") && !hasAnyFlag(args[1:], "--json", "--legacy", "--plain") {
			if args[0] == "render" {
				return renderStatuslineFast(), true
			}
			return refreshGitFast(args[1:]), true
		}
		if len(args) >= 1 && args[0] == "switch" {
			return 0, false
		}
		return hudcli.RunWithHooks(args, os.Stdin, os.Stdout, os.Stderr, version, buildID, os.Getenv, hudHooks()), true
	}

	if len(argv) >= 2 && argv[1] == "statusline" {
		subArgs := argv[2:]
		if hasAnyFlag(subArgs, "--json", "--legacy", "--plain") {
			return 0, false
		}
		if len(subArgs) == 0 {
			if stdinIsPiped() {
				return renderStatuslineFast(), true
			}
			return hudcli.RunWithHooks(nil, os.Stdin, os.Stdout, os.Stderr, version, buildID, os.Getenv, hudHooks()), true
		}
		switch subArgs[0] {
		case "render":
			return renderStatuslineFast(), true
		case "_refresh-git":
			return refreshGitFast(subArgs[1:]), true
		case "ui", "studio", "config", "install", "uninstall", "doctor", "demo", "layout", "layouts", "theme", "themes", "help", "--help", "-h":
			return hudcli.RunWithHooks(subArgs, os.Stdin, os.Stdout, os.Stderr, version, buildID, os.Getenv, hudHooks()), true
		default:
			return 0, false
		}
	}
	return 0, false
}

func stdinIsPiped() bool {
	info, err := os.Stdin.Stat()
	return err == nil && (info.Mode()&os.ModeCharDevice) == 0
}

func hasAnyFlag(args []string, targets ...string) bool {
	for _, a := range args {
		for _, t := range targets {
			if a == t || strings.HasPrefix(a, t+"=") {
				return true
			}
		}
	}
	return false
}

func renderStatuslineFast() int {
	runtime.GOMAXPROCS(1)
	debug.SetGCPercent(-1)
	if out := hud.RenderReader(os.Stdin, time.Now().UTC(), os.Getenv); out != "" {
		_, _ = os.Stdout.WriteString(out + "\n")
	}
	return 0
}

func refreshGitFast(args []string) int {
	runtime.GOMAXPROCS(1)
	debug.SetGCPercent(-1)
	if len(args) >= 2 {
		hud.RefreshGitCacheLocked(args[0], args[1], time.Now().UTC())
	}
	return 0
}
