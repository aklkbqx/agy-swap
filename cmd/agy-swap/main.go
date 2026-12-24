package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/app"
	"github.com/aklkbqx/agy-swap/v3/internal/hud"
	"github.com/aklkbqx/agy-swap/v3/internal/hudcli"
	"github.com/aklkbqx/agy-swap/v3/internal/termsig"
)

var version = "3.2.1"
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

	ctx, cancel := signal.NotifyContext(context.Background(), termsig.Terminate()...)
	code := application.Run(ctx, resolveAppArgs(os.Args))
	cancel()
	os.Exit(code)
}

func resolveAppArgs(argv []string) []string {
	if len(argv) == 0 {
		return nil
	}
	base := binaryBaseName(argv[0])
	switch base {
	case "agys", "agys.exe":
		return append([]string{"switch"}, argv[1:]...)
	case "agy-statusline", "agy-statusline.exe":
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
	return tryHUDFastPathIO(argv, stdinIsPiped(), os.Stdin, os.Stdout, os.Stderr)
}

func tryHUDFastPathWithPipe(argv []string, piped bool) (int, bool) {
	return tryHUDFastPathIO(argv, piped, strings.NewReader(""), io.Discard, io.Discard)
}

func firstUnknownRenderFlag(args []string) string {
	for _, a := range args {
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "-") {
			return a
		}
	}
	return ""
}

func dispatchHUDRenderFast(rest []string, piped bool, stdin io.Reader, stdout, stderr io.Writer) (int, bool) {
	if hasAnyFlag(rest, "--json", "--legacy", "--plain", "--colab") {
		return 0, false
	}
	if hasAnyFlag(rest, "-h", "--help") {
		return hudcli.RunWithHooks([]string{"help"}, stdin, stdout, stderr, version, buildID, os.Getenv, hudHooks()), true
	}
	if bad := firstUnknownRenderFlag(rest); bad != "" {
		fmt.Fprintf(stderr, "agy-statusline render: unknown option %s\n", bad)
		return 2, true
	}
	if !piped {
		// Avoid blocking forever reading stdin on an interactive TTY; let app.Run render active account state.
		return 0, false
	}
	return renderStatuslineFastIO(stdin, stdout), true
}

func tryHUDFastPathIO(argv []string, piped bool, stdin io.Reader, stdout, stderr io.Writer) (int, bool) {
	if len(argv) == 0 {
		return 0, false
	}
	base := binaryBaseName(argv[0])
	switch base {
	case "agys", "agys.exe":
		return 0, false
	case "agy-statusline", "agy-statusline.exe":
		args := argv[1:]
		if len(args) == 0 && piped {
			return renderStatuslineFastIO(stdin, stdout), true
		}
		if len(args) >= 1 && args[0] == "render" {
			return dispatchHUDRenderFast(args[1:], piped, stdin, stdout, stderr)
		}
		if len(args) >= 1 && args[0] == "_refresh-git" && !hasAnyFlag(args[1:], "--json", "--legacy", "--plain") {
			return refreshGitFast(args[1:]), true
		}
		if len(args) >= 1 && args[0] == "switch" {
			return 0, false
		}
		return hudcli.RunWithHooks(args, stdin, stdout, stderr, version, buildID, os.Getenv, hudHooks()), true
	}

	if len(argv) >= 2 && argv[1] == "statusline" {
		subArgs := argv[2:]
		if hasAnyFlag(subArgs, "--json", "--legacy", "--plain", "--colab") {
			return 0, false
		}
		if len(subArgs) == 0 {
			if piped {
				return renderStatuslineFastIO(stdin, stdout), true
			}
			return hudcli.RunWithHooks(nil, stdin, stdout, stderr, version, buildID, os.Getenv, hudHooks()), true
		}
		switch subArgs[0] {
		case "render":
			return dispatchHUDRenderFast(subArgs[1:], piped, stdin, stdout, stderr)
		case "_refresh-git":
			return refreshGitFast(subArgs[1:]), true
		case "ui", "studio", "config", "install", "uninstall", "doctor", "demo", "layout", "layouts", "theme", "themes", "version", "--version", "-v", "help", "--help", "-h":
			return hudcli.RunWithHooks(subArgs, stdin, stdout, stderr, version, buildID, os.Getenv, hudHooks()), true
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

func renderStatuslineFastIO(stdin io.Reader, stdout io.Writer) int {
	runtime.GOMAXPROCS(1)
	debug.SetGCPercent(-1)
	if out := hud.RenderReader(stdin, time.Now().UTC(), os.Getenv); out != "" {
		_, _ = io.WriteString(stdout, out+"\n")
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
