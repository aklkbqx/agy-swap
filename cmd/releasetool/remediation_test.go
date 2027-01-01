package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReplacePackageLockVersionPastLine20(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "package-lock.json")
	var lines []string
	lines = append(lines, `{`)
	lines = append(lines, `  "name": "site",`)
	lines = append(lines, `  "version": "1.0.0",`)
	lines = append(lines, `  "lockfileVersion": 3,`)
	lines = append(lines, `  "packages": {`)
	lines = append(lines, `    "": {`)
	lines = append(lines, `      "name": "site",`)
	for i := 0; i < 18; i++ {
		lines = append(lines, `      "extra": true,`)
	}
	lines = append(lines, `      "version": "1.0.0"`)
	lines = append(lines, `    },`)
	lines = append(lines, `    "node_modules/other": {`)
	lines = append(lines, `      "version": "1.0.0"`)
	lines = append(lines, `    }`)
	lines = append(lines, `  }`)
	lines = append(lines, `}`)
	if err := os.WriteFile(lockPath, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := replacePackageLockVersion(lockPath, "1.0.0", "1.0.1"); err != nil {
		t.Fatalf("replacePackageLockVersion failed: %v", err)
	}
	updated, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(updated)
	if strings.Count(text, `"version": "1.0.1"`) != 2 {
		t.Fatalf("expected 2 replaced versions (root + packages[\"\"]), got:\n%s", text)
	}
	if !strings.Contains(text, `"node_modules/other": {`+"\n"+`      "version": "1.0.0"`) {
		t.Fatalf("expected node_modules/other version to remain 1.0.0:\n%s", text)
	}
}

func TestUpdateChangelogFallbackLeadingNewline(t *testing.T) {
	dir := t.TempDir()
	chPath := filepath.Join(dir, "CHANGELOG.md")
	initial := "# Changelog\n\nAll notable changes.\n\n## 0.9.0\n\n- Initial\n"
	if err := os.WriteFile(chPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := updateChangelog(chPath, "1.0.0", "1.0.1"); err != nil {
		t.Fatalf("updateChangelog failed: %v", err)
	}
	got, err := os.ReadFile(chPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "# Changelog\n\nAll notable changes.\n\n## 1.0.1\n\n## 0.9.0\n\n- Initial\n"
	if string(got) != want {
		t.Fatalf("changelog =\n%q\nwant\n%q", string(got), want)
	}
}

func TestVerifyLiveBypassesEdgeCacheOnRootVersionAndInstall(t *testing.T) {
	site, server := newFakeSite(t)
	site.edgeCached = map[string]bool{
		"version.json": true,
		"index.html":   true,
		"install.html": true,
	}
	site.overrides["version.json"] = `{"version":"1.9.9"}`
	freshHandler := server.Config.Handler
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery == "v=v2.0.0" {
			delete(site.overrides, "version.json")
			delete(site.overrides, "index.html")
			delete(site.overrides, "install.html")
			freshHandler.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/" {
			w.Header().Set("CF-Cache-Status", "HIT")
			_, _ = w.Write([]byte(`<html>"softwareVersion": "v1.9.9"</html>`))
			return
		}
		if r.URL.Path == "/install" {
			w.Header().Set("CF-Cache-Status", "HIT")
			_, _ = w.Write([]byte(`<html>page cached before /install became a redirect</html>`))
			return
		}
		freshHandler.ServeHTTP(w, r)
	})

	if err := verifyLive("2.0.0", site.dist, server.URL, server.Client()); err != nil {
		t.Fatalf("expected cache-busting query to bypass stale CF-Cache-Status HIT on /, /version.json, /install: %v", err)
	}
}
