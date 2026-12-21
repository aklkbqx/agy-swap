package main

import (
	"reflect"
	"testing"
)

func TestResolveAppArgsMultiCall(t *testing.T) {
	cases := []struct {
		name string
		argv []string
		want []string
	}{
		{
			name: "agys preserves switch flags",
			argv: []string{"/usr/local/bin/agys", "work", "--dry-run"},
			want: []string{"switch", "work", "--dry-run"},
		},
		{
			name: "agys.exe switch help",
			argv: []string{`C:\bin\agys.exe`, "--help"},
			want: []string{"switch", "--help"},
		},
		{
			name: "agy-swap normal args",
			argv: []string{"/usr/local/bin/agy-swap", "status", "--json"},
			want: []string{"status", "--json"},
		},
		{
			name: "agy-statusline switch maps to statusline switch",
			argv: []string{"/Users/test/.local/bin/agy-statusline", "switch"},
			want: []string{"statusline", "switch"},
		},
		{
			name: "agy-statusline.exe maps to statusline",
			argv: []string{`C:\bin\agy-statusline.exe`, "render", "--json"},
			want: []string{"statusline", "render", "--json"},
		},
		{
			name: "empty argv",
			argv: nil,
			want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveAppArgs(tc.argv)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("resolveAppArgs(%v) = %v, want %v", tc.argv, got, tc.want)
			}
		})
	}
}

func TestHasAnyFlag(t *testing.T) {
	if !hasAnyFlag([]string{"render", "--json"}, "--json", "--legacy") {
		t.Fatal("expected exact --json match")
	}
	if !hasAnyFlag([]string{"render", "--legacy=true"}, "--json", "--legacy") {
		t.Fatal("expected --legacy= prefix match")
	}
	if hasAnyFlag([]string{"render", "--width=120"}, "--json", "--legacy", "--plain") {
		t.Fatal("unexpected flag match")
	}
}

func TestFastPathBypassForStatuslineSwitch(t *testing.T) {
	// statusline switch (both via agy-swap and agy-statusline symlink) must fall through to app.Run.
	if _, handled := tryHUDFastPath([]string{"agy-swap", "statusline", "switch", "--list"}); handled {
		t.Fatal("agy-swap statusline switch must not be captured by tryHUDFastPath")
	}
	if _, handled := tryHUDFastPath([]string{"/usr/local/bin/agy-statusline", "switch", "--list"}); handled {
		t.Fatal("agy-statusline switch must not be captured by tryHUDFastPath")
	}
	// help and _refresh-git should be handled via fast path without app.New.
	if code, handled := tryHUDFastPath([]string{"agy-swap", "statusline", "_refresh-git"}); !handled || code != 0 {
		t.Fatalf("expected _refresh-git fast path to return (0, true), got (%d, %v)", code, handled)
	}
}

func TestFastPathHandlesColabFallbackHelpAndVersionConsistently(t *testing.T) {
	// --colab must bypass tryHUDFastPath so app.Run handles GPU statusline rendering.
	for _, argv := range [][]string{
		{"agy-swap", "statusline", "render", "--colab"},
		{"/usr/local/bin/agy-statusline", "render", "--colab"},
		{"/usr/local/bin/agy-statusline", "render", "--json"},
		{"/usr/local/bin/agy-statusline", "render", "--legacy"},
		{"/usr/local/bin/agy-statusline", "render", "--plain"},
	} {
		if code, handled := tryHUDFastPathWithPipe(argv, true); handled {
			t.Fatalf("%v must bypass tryHUDFastPath (got code=%d handled=true)", argv, code)
		}
	}

	// Unpiped `agy-swap statusline render` without flags must bypass fast-path stdin read so TTY renders active account immediately.
	if _, handled := tryHUDFastPathWithPipe([]string{"agy-swap", "statusline", "render"}, false); handled {
		t.Fatal("unpiped statusline render without flags must not block on stdin fast path")
	}

	// Piped `agy-swap statusline render` with no flags uses fast path.
	if code, handled := tryHUDFastPathWithPipe([]string{"agy-swap", "statusline", "render"}, true); !handled || code != 0 {
		t.Fatalf("piped statusline render should run fast path cleanly: code=%d handled=%v", code, handled)
	}

	// `render --help` must never block reading stdin; `version` works for both binaries.
	for _, argv := range [][]string{
		{"agy-swap", "statusline", "render", "--help"},
		{"agy-statusline", "render", "-h"},
		{"agy-swap", "statusline", "version"},
	} {
		if code, handled := tryHUDFastPathWithPipe(argv, false); !handled || code != 0 {
			t.Fatalf("%v expected (0, true), got (%d, %v)", argv, code, handled)
		}
	}

	// Unknown flags on `statusline render` must fail instead of hanging on stdin.
	if code, handled := tryHUDFastPathWithPipe([]string{"agy-swap", "statusline", "render", "--bogus-flag"}, false); !handled || code != 2 {
		t.Fatalf("unknown flag on statusline render expected (2, true), got (%d, %v)", code, handled)
	}
}
