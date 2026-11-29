package app

import (
	"strings"
	"testing"
)

func TestTUII18nSettingsDefaultsAndConfigSetters(t *testing.T) {
	defaults := defaultSettings()
	if defaults.UI.Language != "en" {
		t.Fatalf("defaultSettings().UI.Language = %q, want en", defaults.UI.Language)
	}
	if defaults.UI.Motion != "" {
		t.Fatalf("defaultSettings().UI.Motion = %q, want empty", defaults.UI.Motion)
	}

	for _, code := range []string{"en", "th", "ja", "ko", "zh", "TH", " Ja "} {
		s := defaultSettings()
		s.UI.Language = code
		norm, err := normalizeSettings(s)
		if err != nil {
			t.Fatalf("normalizeSettings(%q) err = %v", code, err)
		}
		if norm.UI.Language != normalizeTUILanguage(code) {
			t.Fatalf("normalizeSettings(%q).UI.Language = %q, want %q", code, norm.UI.Language, normalizeTUILanguage(code))
		}
	}

	invalid := defaultSettings()
	invalid.UI.Language = "xx"
	norm, err := normalizeSettings(invalid)
	if err != nil {
		t.Fatalf("normalizeSettings invalid language err = %v", err)
	}
	if norm.UI.Language != "en" {
		t.Fatalf("invalid UI.Language normalized to %q, want en", norm.UI.Language)
	}

	s := defaultSettings()
	if err := setConfigValue(&s, "ui.language", "th"); err != nil || s.UI.Language != "th" {
		t.Fatalf("setConfigValue ui.language=th failed: err=%v val=%q", err, s.UI.Language)
	}
	if err := setConfigValue(&s, "ui.language", "xx"); err == nil {
		t.Fatal("expected setConfigValue ui.language=xx to fail")
	}
	if err := setConfigValue(&s, "ui.motion", "off"); err != nil || s.UI.Motion != "off" {
		t.Fatalf("setConfigValue ui.motion=off failed: err=%v val=%q", err, s.UI.Motion)
	}
	if err := setConfigValue(&s, "ui.motion", "subtle"); err != nil || s.UI.Motion != "subtle" {
		t.Fatalf("setConfigValue ui.motion=subtle failed: err=%v val=%q", err, s.UI.Motion)
	}
	if err := setConfigValue(&s, "ui.motion", "turbo"); err == nil {
		t.Fatal("expected setConfigValue ui.motion=turbo to fail")
	}
}

func TestTUII18nAllFiveLocalesCoverEveryKey(t *testing.T) {
	if len(tuiLangOrder) != 5 {
		t.Fatalf("tuiLangOrder len = %d, want 5", len(tuiLangOrder))
	}
	wantCodes := []string{"en", "th", "ja", "ko", "zh"}
	for i, want := range wantCodes {
		if tuiLangOrder[i].Code != want {
			t.Fatalf("tuiLangOrder[%d].Code = %q, want %q", i, tuiLangOrder[i].Code, want)
		}
	}

	keys := tuiI18nAllKeys()
	if len(keys) < 40 {
		t.Fatalf("expected rich i18n catalog, got %d keys", len(keys))
	}
	for _, lang := range wantCodes {
		dict := tuiCatalog[lang]
		for _, key := range keys {
			val, exists := dict[key]
			if !exists || strings.TrimSpace(val) == "" {
				t.Fatalf("locale %q missing translation for %q (exists=%v val=%q)", lang, key, exists, val)
			}
			if tuiT(lang, key) != val {
				t.Fatalf("tuiT(%q, %q) = %q, want %q", lang, key, tuiT(lang, key), val)
			}
			if lang != "en" && val == tuiT("en", key) && tuiKeyExpectsLocalizedDiff(key) {
				t.Fatalf("locale %q fell back to English for %q: %q", lang, key, val)
			}
		}
	}
}

func TestTUII18nThaiCombiningMarksAndCJKPreserveWidthInSpanAndTruncate(t *testing.T) {
	p := makePalette(true)
	samples := []string{
		"บัญชีพร้อมใช้งาน",
		"ตู้นิรภัย Keychain",
		"日本語アカウント",
		"한국어 계정 상태",
		"简体中文账户状态",
	}
	for _, sample := range samples {
		w := visibleWidth(sample)
		if w <= 0 {
			t.Fatalf("visibleWidth(%q) = %d", sample, w)
		}
		for _, target := range []int{3, 5, 8, w, w + 4} {
			fitted := fitVisible(sample, target, p)
			if got := visibleWidth(fitted); got != target {
				t.Fatalf("fitVisible(%q, %d) width = %d (%q)", sample, target, got, fitted)
			}
			trunc := truncateVisible(sample, target, p)
			if got := visibleWidth(trunc); got > target {
				t.Fatalf("truncateVisible(%q, %d) overflowed width %d (%q)", sample, target, got, trunc)
			}
		}
	}

	// Splitting right after "บ" (width 1) must NOT orphan combining mark "ั" onto [1, 2).
	word := "บัญชี"
	left := visibleSpan(word, 0, 1)
	right := visibleSpan(word, 1, 2)
	if left != "บั" {
		t.Fatalf("visibleSpan(%q, 0, 1) = %q, want \"บั\"", word, left)
	}
	if right != "ญ" {
		t.Fatalf("visibleSpan(%q, 1, 2) = %q, want \"ญ\" (combining mark leaked!)", word, right)
	}

	// Overlaying over a Thai cluster keeps total visible width exact.
	base := "  บัญชี  โปรไฟล์  "
	over := overlayVisible(base, "X", 4, p)
	if visibleWidth(over) != visibleWidth(base) {
		t.Fatalf("overlayVisible width = %d, want %d (%q)", visibleWidth(over), visibleWidth(base), over)
	}
}
