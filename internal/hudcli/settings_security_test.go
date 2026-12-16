package hudcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildStatusLineCommandHardeningAndCellarNormalization(t *testing.T) {
	for _, bad := range []string{
		"C:\\bin\\evil& calc.exe",
		"C:\\bin\\evil%TEMP%.exe",
		"C:\\bin\\evil|whoami.exe",
	} {
		if got := BuildStatusLineCommand(bad, "windows"); got != "" {
			t.Fatalf("expected dangerous Windows path %q to return empty command, got %q", bad, got)
		}
	}
	winGood := BuildStatusLineCommand(`C:\Program Files\agy-swap\agy-swap.exe`, "windows")
	if !strings.Contains(winGood, `"C:\Program Files\agy-swap\agy-swap.exe"`) || strings.Contains(winGood, `\\`) {
		t.Fatalf("expected clean literal Windows path quoting without backslash doubling, got %q", winGood)
	}

	root := t.TempDir()
	cellarBin := filepath.Join(root, "Cellar", "agy-swap", "3.1.1", "bin", "agy-swap")
	brewBin := filepath.Join(root, "bin", "agy-swap")
	if err := os.MkdirAll(filepath.Dir(cellarBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(brewBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cellarBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(brewBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if cmd := BuildStatusLineCommand(cellarBin, "darwin"); !strings.Contains(cmd, brewBin) || strings.Contains(cmd, "/Cellar/") {
		t.Fatalf("expected Cellar path normalized to stable bin %q, got %q", brewBin, cmd)
	}
}
