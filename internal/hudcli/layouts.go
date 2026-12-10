package hudcli

import (
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hud"
)

func cmdLayout(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("layout", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listFlag := fs.Bool("list", false, "Preview all built-in layouts")
	shortList := fs.Bool("l", false, "Preview all built-in layouts")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *listFlag || *shortList {
		return cmdLayouts(nil, stdout, stderr, getenv)
	}

	rem := fs.Args()
	if len(rem) > 1 {
		fmt.Fprintln(stderr, "agy-statusline layout: expected at most 1 argument (<name|reset>)")
		return 2
	}

	cfg := hud.LoadUserConfig(getenv)
	now := time.Now().UTC()
	w := resolveDemoWidth(120, getenv)

	if len(rem) == 0 {
		bp := hud.ResolveLayoutBlueprint(cfg)
		fmt.Fprintf(stdout, "Active layout: %s (alignment=%s chrome=%s divider=%s meter=%s)\n\n",
			bp.ID, bp.Alignment, bp.SegmentStyle, bp.Divider, bp.MeterFormat)
		fmt.Fprintln(stdout, hud.RenderDemoWithConfig(w, "idle", cfg, now, getenv))
		fmt.Fprintln(stdout, "\nSwitch with 'agy-statusline layout <name>', browse all with 'agy-statusline layouts', or customize rows in 'agy-statusline'.")
		return 0
	}

	target := strings.TrimSpace(rem[0])
	switch strings.ToLower(target) {
	case "reset", "clear", "auto", "default":
		cfg.Layout = ""
		cfg.CustomRows = nil
		cfg.SegmentStyle = hud.SegInherit
		cfg.Alignment = hud.AlignInherit
		cfg.Density = hud.DensityInherit
		cfg.Divider = hud.DividerInherit
		cfg.MeterFormat = hud.MeterInherit
		cfgPath, err := hud.SaveUserConfig(cfg, getenv)
		if err != nil {
			fmt.Fprintf(stderr, "agy-statusline layout: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "✓ Reset layout to default \"cockpit\" (saved in %s)\n\n", cfgPath)
		fmt.Fprintln(stdout, hud.RenderDemoWithConfig(w, "idle", cfg, now, getenv))
		return 0
	}

	id, ok := hud.IsValidLayoutID(target)
	if !ok || id == hud.LayoutCustom {
		fmt.Fprintf(stderr, "agy-statusline layout: unknown layout %q\n\nAvailable layouts:\n  %s\n",
			target, strings.Join(hud.BuiltinLayoutNames(), ", "))
		return 2
	}

	cfg.Layout = id
	cfg.CustomRows = nil
	cfg.SegmentStyle = hud.SegInherit
	cfg.Alignment = hud.AlignInherit
	cfg.Density = hud.DensityInherit
	cfg.Divider = hud.DividerInherit
	cfg.MeterFormat = hud.MeterInherit

	cfgPath, err := hud.SaveUserConfig(cfg, getenv)
	if err != nil {
		fmt.Fprintf(stderr, "agy-statusline layout: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "✓ Layout set to %q (saved in %s)\n\n", id, cfgPath)
	fmt.Fprintln(stdout, hud.RenderDemoWithConfig(w, "idle", cfg, now, getenv))
	return 0
}

func cmdLayouts(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("layouts", flag.ContinueOnError)
	fs.SetOutput(stderr)
	compact := fs.Bool("compact", false, "List layout names and descriptions without rendering previews")
	widthFlag := fs.Int("width", 0, "Preview width (default: COLUMNS or 120)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cfg := hud.LoadUserConfig(getenv)
	active := cfg.EffectiveLayoutID()
	w := resolveDemoWidth(*widthFlag, getenv)
	if *widthFlag <= 0 && strings.TrimSpace(getenv("COLUMNS")) == "" {
		w = 120
	}
	now := time.Now().UTC()

	fmt.Fprintf(stdout, "Available layouts (active: %s):\n\n", active)
	for _, info := range hud.BuiltinLayouts() {
		mark := " "
		if info.ID == active {
			mark = "*"
		}
		fmt.Fprintf(stdout, " %s %-10s [%-14s]  %s\n", mark, info.ID, info.Badge, info.Description)
		if !*compact {
			fmt.Fprintln(stdout, hud.RenderLayoutPreview(info.ID, w, cfg, now, getenv))
			fmt.Fprintln(stdout)
		}
	}
	fmt.Fprintln(stdout, "Switch with 'agy-statusline layout <name>' or build custom rows interactively with 'agy-statusline'.")
	return 0
}
