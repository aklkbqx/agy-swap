package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Cloudflare Web Analytics injects this beacon into HTML at the edge.
var edgeAnalyticsBeacon = regexp.MustCompile(`<script[^>]*src="https://static\.cloudflareinsights\.com/beacon\.min\.js[^"]*"[^>]*></script>\s*`)

func liveClient() *http.Client {
	return &http.Client{Timeout: 30 * time.Second}
}

func fetch(client *http.Client, address string) (int, []byte, http.Header, error) {
	resp, err := client.Get(address)
	if err != nil {
		return 0, nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	return resp.StatusCode, body, resp.Header, err
}

// verifyLive checks a deployed Site against the local build of its release
// tag and reports every fault found, not only the first.
func verifyLive(releaseVersion, dist, baseURL string, client *http.Client) error {
	releaseVersion = strings.TrimPrefix(releaseVersion, "v")
	baseURL = strings.TrimRight(baseURL, "/")
	// Never follow redirects: installer endpoints must answer 302 themselves.
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client = &noRedirect
	var faults []string
	fault := func(format string, args ...any) { faults = append(faults, fmt.Sprintf(format, args...)) }
	expect := func(path string, want int) []byte {
		status, body, _, err := fetch(client, baseURL+path)
		if err != nil {
			fault("%s: %v", path, err)
			return nil
		}
		if status != want {
			fault("%s returned %d, want %d", path, status, want)
		}
		return body
	}
	expectFresh := func(path string, want int, valid func([]byte) bool) []byte {
		status, body, header, err := fetch(client, baseURL+path)
		if err == nil && strings.EqualFold(header.Get("CF-Cache-Status"), "HIT") && (status != want || !valid(body)) {
			status, body, _, err = fetch(client, baseURL+path+"?v=v"+releaseVersion)
		}
		if err != nil {
			fault("%s: %v", path, err)
			return nil
		}
		if status != want {
			fault("%s returned %d, want %d", path, status, want)
		}
		return body
	}

	expect("/healthz", http.StatusOK)
	for _, path := range []string{"/install.html", "/robots.txt", "/sitemap.xml", "/llms.txt"} {
		expect(path, http.StatusOK)
	}
	versionMatches := func(ver []byte) bool {
		if len(ver) == 0 {
			return false
		}
		var payload struct {
			Version string `json:"version"`
		}
		return json.Unmarshal(ver, &payload) == nil && strings.TrimPrefix(strings.TrimSpace(payload.Version), "v") == releaseVersion
	}
	if ver := expectFresh("/version.json", http.StatusOK, versionMatches); !versionMatches(ver) {
		fault("/version.json does not report %s", releaseVersion)
	}
	homeHasVersion := func(home []byte) bool {
		return bytes.Contains(home, []byte(`"softwareVersion": "v`+releaseVersion+`"`))
	}
	if home := expectFresh("/", http.StatusOK, homeHasVersion); !homeHasVersion(home) {
		fault("homepage softwareVersion is not v%s", releaseVersion)
	}
	expect("/demo/ws", http.StatusNotFound)

	for _, installer := range []string{"install.sh", "install.ps1"} {
		status, _, header, err := fetch(client, baseURL+"/"+installer)
		if err != nil || status != http.StatusFound || header.Get("Location") == "" {
			fault("/%s: want a 302 to the promoted installer (status %d, err %v)", installer, status, err)
			continue
		}
		status, script, _, err := fetch(client, header.Get("Location"))
		if err != nil || status != http.StatusOK {
			fault("/%s target %s: status %d, err %v", installer, header.Get("Location"), status, err)
			continue
		}
		if !installerHasVersion(string(script), releaseVersion) {
			fault("/%s promotes an installer without version %s", installer, releaseVersion)
		}
	}

	err := filepath.WalkDir(dist, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dist, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "sitemap.xml" || rel == "404.html" || rel == "version.json" { // build date / Docker-injected metadata; checked above/below
			return nil
		}
		local, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		liveURL := baseURL + "/" + rel
		if filepath.Base(rel) == "index.html" {
			liveURL = strings.TrimSuffix(liveURL, "index.html")
		}
		status, live, header, err := fetch(client, liveURL)
		if strings.HasSuffix(rel, ".html") {
			live = edgeAnalyticsBeacon.ReplaceAll(live, nil)
		}
		if err == nil && status == http.StatusOK && !bytes.Equal(local, live) && strings.EqualFold(header.Get("CF-Cache-Status"), "HIT") {
			status, live, _, err = fetch(client, liveURL+"?v=v"+releaseVersion)
			if strings.HasSuffix(rel, ".html") {
				live = edgeAnalyticsBeacon.ReplaceAll(live, nil)
			}
		}
		switch {
		case err != nil:
			fault("%s: %v", rel, err)
		case status != http.StatusOK:
			fault("%s returned %d", rel, status)
		case !bytes.Equal(local, live):
			fault("%s differs from the build (%d live bytes, %d built)", rel, len(live), len(local))
		}
		return nil
	})
	if err != nil {
		return err
	}
	// /install has no file of its own. One 301 to the canonical page keeps a
	// single address in search results, and must stay on this host.
	baseParsed, baseErr := url.Parse(baseURL)
	redirectsToPage := func(status int, header http.Header) bool {
		target, parseErr := url.Parse(header.Get("Location"))
		if status != http.StatusMovedPermanently || parseErr != nil || target.Path != "/install.html" {
			return false
		}
		if target.Host == "" {
			return target.Scheme == ""
		}
		return baseErr == nil && strings.EqualFold(target.Scheme, baseParsed.Scheme) && strings.EqualFold(target.Host, baseParsed.Host)
	}
	status, _, header, err := fetch(client, baseURL+"/install")
	if err == nil && strings.EqualFold(header.Get("CF-Cache-Status"), "HIT") && !redirectsToPage(status, header) {
		status, _, header, err = fetch(client, baseURL+"/install?v=v"+releaseVersion)
	}
	switch {
	case err != nil:
		fault("/install: %v", err)
	case !redirectsToPage(status, header):
		fault("/install returned %d to %q, want 301 to /install.html", status, header.Get("Location"))
	}
	if built, readErr := os.ReadFile(filepath.Join(dist, "404.html")); readErr == nil {
		const missing = "/agy-swap-verify-missing-page"
		const label = "unknown path (404 page)"
		status, live, header, fetchErr := fetch(client, baseURL+missing)
		if fetchErr == nil && strings.EqualFold(header.Get("CF-Cache-Status"), "HIT") && (status != http.StatusNotFound || !bytes.Equal(edgeAnalyticsBeacon.ReplaceAll(live, nil), built)) {
			status, live, _, fetchErr = fetch(client, baseURL+missing+"?v=v"+releaseVersion)
		}
		switch {
		case fetchErr != nil:
			fault("%s: %v", label, fetchErr)
		case status != http.StatusNotFound:
			fault("%s returned %d, want %d", label, status, http.StatusNotFound)
		case !bytes.Equal(edgeAnalyticsBeacon.ReplaceAll(live, nil), built):
			fault("%s differs from the built 404.html", label)
		}
	}
	if len(faults) > 0 {
		return errors.New("live site does not match release v" + releaseVersion + ":\n  " + strings.Join(faults, "\n  "))
	}
	return nil
}
