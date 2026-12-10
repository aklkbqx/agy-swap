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

type storyFrameSet struct {
	Version     string                         `json:"version"`
	Frames      map[string]map[string][]string `json:"frames"`
	Transitions map[string]map[string][]string `json:"transitions,omitempty"`
}

func TestSiteStoryFramesTerminalEnvironment(t *testing.T) {
	siteDir := filepath.Join("..", "..", "site")
	if _, err := os.Stat(filepath.Join(siteDir, "package.json")); os.IsNotExist(err) {
		t.Skip("site repository is not checked out")
	}
	if os.Getenv("AGY_SWAP_UPDATE_STORY_FRAMES") == "1" {
		t.Run("regenerate", TestSiteStoryFrames)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for name, vars := range map[string][]string{
		"truecolor": {"TERM=xterm-256color", "COLORTERM=truecolor"},
		"direct":    {"TERM=xterm-direct"},
		"256color":  {"TERM=xterm-256color"},
		"no-color":  {"TERM=xterm-256color", "COLORTERM=24bit", "NO_COLOR=1"},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(binary, "-test.run=^TestSiteStoryFrames$", "-test.count=1")
			for _, entry := range os.Environ() {
				key, _, _ := strings.Cut(entry, "=")
				switch key {
				case "TERM", "COLORTERM", "NO_COLOR", "AGY_SWAP_UPDATE_STORY_FRAMES",
					"TERM_PROGRAM", "WT_SESSION", "KONSOLE_VERSION", "VTE_VERSION",
					"HC_TERMINAL_ID", "HC_TERMINAL_SOCKET", "AGY_SWAP_TRUECOLOR":
					continue
				}
				cmd.Env = append(cmd.Env, entry)
			}
			cmd.Env = append(cmd.Env, vars...)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("fixture changed under %s: %v\n%s", name, err, output)
			}
		})
	}
}

var storyFrameLayouts = map[string]struct{ width, height int }{
	"desktop": {120, 34},
	"tablet":  {80, 24},
	"stage":   {80, 38},
	"mobile":  {48, 24},
	"narrow":  {40, 24},
}

var storySwitchToastByLang = map[string]string{
	"en": "Switched to beta@example.invalid",
	"th": "สลับเป็น beta@example.invalid",
	"ja": "切替完了: beta@example.invalid",
	"zh": "已切换至 beta@example.invalid",
	"ko": "전환 완료: beta@example.invalid",
}

func applyStorySceneState(state *tuiState, scene, lang string) {
	state.lang = lang
	state.langIndex = tuiLangIndexFor(lang)
	switch scene {
	case "hero":
		state.selectedEmail = "alpha@example.invalid"
	case "accounts":
		state.selectedEmail = "beta@example.invalid"
	case "quota":
		state.selectedEmail = "gamma@example.invalid"
	case "switch":
		state.selectedEmail = "beta@example.invalid"
		state.active = "beta@example.invalid"
		toast := storySwitchToastByLang[lang]
		if toast == "" {
			toast = storySwitchToastByLang["en"]
		}
		state.showToast(toast, "success")
		state.toastUntil = time.Time{}
	}
}

func buildStorySceneTransitions(
	application *Application,
	accounts *Accounts,
	clock time.Time,
	scene, lang string,
	width, height int,
	settled []string,
) []string {
	transitionOffsets := []time.Duration{
		16 * time.Millisecond,
		48 * time.Millisecond,
		90 * time.Millisecond,
		140 * time.Millisecond,
		195 * time.Millisecond,
	}
	animState := newTUIState(accounts, application.credentials.Current(context.Background()))
	animState.motionEnabled = true
	animState.startedAt = time.Time{}
	animState.lang = lang
	animState.langIndex = tuiLangIndexFor(lang)
	switch scene {
	case "hero":
		animState.selectedEmail = "beta@example.invalid"
	case "accounts":
		animState.selectedEmail = "alpha@example.invalid"
	case "quota":
		animState.selectedEmail = "beta@example.invalid"
	case "switch":
		animState.selectedEmail = "gamma@example.invalid"
	}
	application.renderClock = func() time.Time { return clock }
	_ = application.tuiLines(animState, width-2, height)

	applyStorySceneState(animState, scene, lang)
	if scene == "switch" {
		animState.toastShownAt = clock
	}
	application.renderClock = func() time.Time { return clock }
	prev := application.tuiLines(animState, width-2, height)
	patches := make([]string, 0, len(transitionOffsets)+1)
	patches = append(patches, tuiPaintDiff(settled, prev, width))
	for _, d := range transitionOffsets[:len(transitionOffsets)-1] {
		application.renderClock = func() time.Time { return clock.Add(d) }
		stepLines := application.tuiLines(animState, width-2, height)
		patches = append(patches, tuiPaintDiff(prev, stepLines, width))
		prev = stepLines
	}
	return append(patches, tuiPaintDiff(prev, settled, width))
}

func buildStoryFramesJSON(t *testing.T, application *Application, accounts *Accounts, clock time.Time, version, lang string) []byte {
	t.Helper()
	frames := storyFrameSet{
		Version:     version,
		Frames:      map[string]map[string][]string{},
		Transitions: map[string]map[string][]string{},
	}
	for _, scene := range []string{"hero", "accounts", "quota", "switch"} {
		frames.Frames[scene] = map[string][]string{}
		frames.Transitions[scene] = map[string][]string{}
		for layout, size := range storyFrameLayouts {
			application.renderClock = func() time.Time { return clock }
			state := newTUIState(accounts, application.credentials.Current(context.Background()))
			state.motionEnabled = false
			applyStorySceneState(state, scene, lang)
			lines := application.tuiLines(state, size.width-2, size.height)
			if len(lines) != size.height {
				t.Fatalf("%s/%s %s: got %d rows, want %d", lang, scene, layout, len(lines), size.height)
			}
			for _, line := range lines {
				if got := visibleWidth(line); got != size.width {
					t.Fatalf("%s/%s %s: got %d columns, want %d", lang, scene, layout, got, size.width)
				}
			}
			frames.Frames[scene][layout] = lines
			frames.Transitions[scene][layout] = buildStorySceneTransitions(application, accounts, clock, scene, lang, size.width, size.height, lines)
		}
	}
	data, err := json.MarshalIndent(frames, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	if bytes.Contains(data, []byte("demo-only")) || strings.Contains(string(data), "go-keyring-base64") {
		t.Fatal("story frames contain a demo credential")
	}
	return data
}

func storyFixturePath(siteDir, lang string) string {
	if lang == "en" {
		return filepath.Join(siteDir, "src", "generated", "tui-story-frames.json")
	}
	return filepath.Join(siteDir, "src", "generated", "tui-story-frames-"+lang+".json")
}

// The website's still frames are produced by the same renderer as the live TUI.
// Run AGY_SWAP_UPDATE_STORY_FRAMES=1 go test ./internal/app -run TestSiteStoryFrames
// after changing the TUI renderer or demo data.
func TestSiteStoryFrames(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "truecolor")
	siteDir := filepath.Join("..", "..", "site")
	packageData, err := os.ReadFile(filepath.Join(siteDir, "package.json"))
	if err != nil {
		if os.IsNotExist(err) {
			t.Skip("site repository is not checked out")
		}
		t.Fatal(err)
	}
	var manifest struct {
		Version string `json:"version"`
	}
	if decodeErr := json.Unmarshal(packageData, &manifest); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if manifest.Version == "" {
		t.Fatal("site package version is empty")
	}
	clock := time.Date(2026, time.September, 29, 12, 0, 0, 0, time.UTC)
	application, err := NewDemo(manifest.Version, &bytes.Buffer{}, &bytes.Buffer{}, &bytes.Buffer{}, DemoOptions{Home: t.TempDir(), Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	application.color = true
	application.p = makePalette(true)
	accounts, err := application.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	update := os.Getenv("AGY_SWAP_UPDATE_STORY_FRAMES") == "1"
	for _, langInfo := range tuiLangOrder {
		data := buildStoryFramesJSON(t, application, accounts, clock, manifest.Version, langInfo.Code)
		fixturePath := storyFixturePath(siteDir, langInfo.Code)
		if update {
			if mkdirErr := os.MkdirAll(filepath.Dir(fixturePath), 0o755); mkdirErr != nil {
				t.Fatal(mkdirErr)
			}
			if writeErr := os.WriteFile(fixturePath, data, 0o644); writeErr != nil {
				t.Fatal(writeErr)
			}
			continue
		}
		committed, readErr := os.ReadFile(fixturePath)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if !bytes.Equal(data, committed) {
			t.Fatalf("site TUI frames (%s) differ from the Go renderer; regenerate with AGY_SWAP_UPDATE_STORY_FRAMES=1 go test ./internal/app -run TestSiteStoryFrames", langInfo.Code)
		}
	}
}
