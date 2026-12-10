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
