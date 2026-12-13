package app

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type runtimeFrameSet struct {
	Version string                           `json:"version"`
	Width   int                              `json:"width"`
	Locales map[string]map[string][][]string `json:"locales"`
}

func splitReceiptLines(s string) []string {
	trimmed := strings.TrimRight(s, "\n")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

func buildRuntimeFramesJSON(t *testing.T, application *Application, accounts *Accounts, clock time.Time, version string) []byte {
	t.Helper()
	const cardWidth = 72
	p := makePalette(true)

	fix := newDemoRuntimeFixtures(clock)

	boundAccount := accounts.ByEmail["beta@example.invalid"]
	_ = application

	out := runtimeFrameSet{
		Version: version,
		Width:   cardWidth,
		Locales: make(map[string]map[string][][]string, len(tuiLangOrder)),
	}

	for _, langInfo := range tuiLangOrder {
		lang := langInfo.Code
		scenes := map[string][][]string{
			"sameAccount": {
				renderSameAccountModelCard(fix.sameSummary, 60*time.Second, 2, p, cardWidth, lang, false),
				renderSameAccountModelCard(fix.sameSummary, 59*time.Second, 1, p, cardWidth, lang, false),
				renderSameAccountModelCard(fix.sameSummary, 58*time.Second, 0, p, cardWidth, lang, false),
			},
			"switched": {
				renderAutoSwapStartCard("proactive_low_quota", "claude", p, cardWidth, lang, false),
				append(
					append(
						splitReceiptLines(renderAutoSwapSwitchedReceipt("model_switched", "beta@example.invalid", "Ultra", 93, true, 1200*time.Millisecond, fix.resumeBrief, "resume", p, cardWidth, false)),
						"",
					),
					splitReceiptLines(renderAutoSwapSwitchedReceipt("switched", "alpha@example.invalid", "Pro", 86, true, 1600*time.Millisecond, fix.cleanBrief, "clean+checkpoint", p, cardWidth, false))...,
				),
			},
			"wait": {
				renderAutoSwapWaitCard(p, lang, 14*time.Minute+58*time.Second, 20*time.Minute, "all_exhausted_wait", fix.waitMeta, cardWidth, false),
				renderAutoSwapWaitCard(p, lang, 14*time.Minute+57*time.Second, 20*time.Minute, "all_exhausted_wait", fix.waitMeta, cardWidth, false),
				renderAutoSwapWaitCard(p, lang, 14*time.Minute+56*time.Second, 20*time.Minute, "all_exhausted_wait", fix.waitMeta, cardWidth, false),
			},
			"mismatch": {
				renderModelMismatchCard(fix.mismatchSummary, 58*time.Second, true, 0, p, cardWidth, lang, false),
				renderModelMismatchCard(fix.mismatchSummary, 57*time.Second, true, 1, p, cardWidth, lang, false),
			},
			"safety": {
				renderBoundProfilePrompt(p, "work", "beta@example.invalid", boundAccount, 0, cardWidth, lang, false, clock),
				renderBoundProfilePrompt(p, "work", "beta@example.invalid", boundAccount, 1, cardWidth, lang, false, clock),
				splitReceiptLines(renderAutoSwapSkippedReceipt(p, lang, "circuit_open", "VERIFY required on gamma@example.invalid", cardWidth, false)),
			},
		}
		out.Locales[lang] = scenes
	}

	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	if bytes.Contains(data, []byte("demo-only")) || strings.Contains(string(data), "go-keyring-base64") {
		t.Fatal("runtime frames contain a demo credential")
	}
	return data
}

func TestSiteRuntimeFrames(t *testing.T) {
	if os.Getenv("AGY_SWAP_RUNTIME_FRAMES_UTC") != "1" && os.Getenv("TZ") != "UTC" {
		binary, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(binary, "-test.run=^TestSiteRuntimeFrames$", "-test.count=1")
		for _, entry := range os.Environ() {
			if key, _, _ := strings.Cut(entry, "="); key == "TZ" || key == "AGY_SWAP_RUNTIME_FRAMES_UTC" {
				continue
			}
			cmd.Env = append(cmd.Env, entry)
		}
		cmd.Env = append(cmd.Env, "TZ=UTC", "AGY_SWAP_RUNTIME_FRAMES_UTC=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("runtime frames check in UTC failed: %v\n%s", err, output)
		}
		return
	}

	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "truecolor")

	siteDir := filepath.Join("..", "..", "site")
	sitePresent := true
	version := "dev"
	packageData, err := os.ReadFile(filepath.Join(siteDir, "package.json"))
	if err != nil {
		if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		sitePresent = false
	} else {
		var manifest struct {
			Version string `json:"version"`
		}
		if decodeErr := json.Unmarshal(packageData, &manifest); decodeErr != nil {
			t.Fatal(decodeErr)
		}
		if manifest.Version == "" {
			t.Fatal("site package version is empty")
		}
		version = manifest.Version
	}

	clock := time.Date(2026, time.December, 10, 15, 0, 0, 0, time.UTC)
	application, err := NewDemo(version, &bytes.Buffer{}, &bytes.Buffer{}, &bytes.Buffer{}, DemoOptions{Home: t.TempDir(), Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	application.color = true
	application.p = makePalette(true)
	accounts, err := application.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}

	data := buildRuntimeFramesJSON(t, application, accounts, clock, version)
	if !sitePresent {
		var parsed runtimeFrameSet
		if decodeErr := json.Unmarshal(data, &parsed); decodeErr != nil {
			t.Fatal(decodeErr)
		}
		if len(parsed.Locales) != len(tuiLangOrder) {
			t.Fatalf("locale count = %d, want %d", len(parsed.Locales), len(tuiLangOrder))
		}
		for _, langInfo := range tuiLangOrder {
			if len(parsed.Locales[langInfo.Code]) != 5 {
				t.Fatalf("locale %s scenes = %d, want 5", langInfo.Code, len(parsed.Locales[langInfo.Code]))
			}
		}
		return
	}
	fixturePath := filepath.Join(siteDir, "src", "generated", "tui-runtime-frames.json")
	if os.Getenv("AGY_SWAP_UPDATE_RUNTIME_FRAMES") == "1" {
		if mkdirErr := os.MkdirAll(filepath.Dir(fixturePath), 0o755); mkdirErr != nil {
			t.Fatal(mkdirErr)
		}
		if writeErr := os.WriteFile(fixturePath, data, 0o644); writeErr != nil {
			t.Fatal(writeErr)
		}
		return
	}
	committed, readErr := os.ReadFile(fixturePath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(data, committed) {
		t.Fatalf("site runtime TUI frames differ from the Go renderer; regenerate with AGY_SWAP_UPDATE_RUNTIME_FRAMES=1 go test ./internal/app -run TestSiteRuntimeFrames")
	}
}

func TestRunDemoRuntimeNonTTY(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	clock := time.Date(2026, time.December, 10, 15, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	var errOut bytes.Buffer
	application, err := NewDemo("3.1.0", &bytes.Buffer{}, &out, &errOut, DemoOptions{Home: t.TempDir(), Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	application.color = false
	application.p = makePalette(false)
	code := application.RunDemoRuntime(context.Background(), nil)
	if code != 0 {
		t.Fatalf("RunDemoRuntime returned %d, want 0", code)
	}
	rendered := out.String()
	for _, needle := range []string{"alpha@example.invalid", "beta@example.invalid", "gemini-4-pro", "gemini-4-flash"} {
		if !strings.Contains(rendered, needle) {
			t.Fatalf("RunDemoRuntime output missing %q:\n%s", needle, rendered)
		}
	}
	if strings.Contains(rendered, "demo-only") || strings.Contains(rendered, "go-keyring-base64") {
		t.Fatal("RunDemoRuntime leaked demo credentials")
	}
}
