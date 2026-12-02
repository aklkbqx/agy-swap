package app

import (
	"path/filepath"
	"strings"
)

func redactHandoffTextWithEmails(text, convID string, redactEmails []string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	text = stripUnstagedSessionPaths(text)
	if convID != "" {
		text = strings.ReplaceAll(text, convID, "[redacted-session]")
	}
	text = handoffBrainUUIDRE.ReplaceAllString(text, "${1}[redacted-session]")
	text = handoffConvJSONUUIDRE.ReplaceAllString(text, "${1}[redacted-session]${3}")
	text = handoffThoughtSigRE.ReplaceAllString(text, "${1}[redacted-signature]${3}")
	explicitSet := buildExplicitEmailSet(redactEmails)
	text = handoffEmailRE.ReplaceAllStringFunc(text, func(match string) string {
		return redactHandoffEmail(match, explicitSet)
	})
	return text
}

func buildExplicitEmailSet(emails []string) map[string]bool {
	if len(emails) == 0 {
		return nil
	}
	set := make(map[string]bool, len(emails))
	for _, e := range emails {
		if norm := strings.ToLower(strings.TrimSpace(e)); norm != "" {
			set[norm] = true
		}
	}
	return set
}

func redactHandoffEmail(email string, explicitSet map[string]bool) string {
	lower := strings.ToLower(strings.TrimSpace(email))
	if explicitSet[lower] {
		return "[redacted-email]"
	}
	at := strings.LastIndexByte(lower, '@')
	if at < 0 || at+1 >= len(lower) {
		return "[redacted-email]"
	}
	domain := lower[at+1:]
	switch domain {
	case "gmail.com", "googlemail.com", "google.com":
		return "[redacted-email]"
	case "example.com", "example.org", "example.net", "localhost", "test.local", "users.noreply.github.com":
		return email
	}
	if strings.HasSuffix(domain, ".localhost") || strings.HasSuffix(domain, ".test") {
		return email
	}
	return "[redacted-email]"
}

// stripUnstagedSessionPaths removes any remaining unstaged brain or conversation
// DB path references AFTER staged paths have been remapped to handoffs/media/.
func stripUnstagedSessionPaths(text string) string {
	if text == "" {
		return ""
	}
	if !handoffUnstagedBrainPathRE.MatchString(text) && !handoffConvDBPathRE.MatchString(text) {
		return text
	}
	lines := strings.Split(text, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		hasBrain := handoffUnstagedBrainPathRE.MatchString(line)
		hasDB := handoffConvDBPathRE.MatchString(line)
		if !hasBrain && !hasDB {
			kept = append(kept, line)
			continue
		}
		if isPrimarySessionPathBullet(line) {
			continue
		}
		cleaned := handoffUnstagedBrainPathRE.ReplaceAllString(line, "[omitted-session-path]")
		cleaned = handoffConvDBPathRE.ReplaceAllString(cleaned, "[omitted-session-path]")
		kept = append(kept, cleaned)
	}
	return strings.Join(kept, "\n")
}

func isPrimarySessionPathBullet(line string) bool {
	trim := strings.TrimSpace(line)
	for _, prefix := range []string{"- ", "* "} {
		if strings.HasPrefix(trim, prefix) {
			rest := strings.TrimLeft(strings.TrimSpace(trim[len(prefix):]), "`\"'(")
			if loc := handoffUnstagedBrainPathRE.FindStringIndex(rest); loc != nil && loc[0] == 0 {
				return true
			}
			if loc := handoffConvDBPathRE.FindStringIndex(rest); loc != nil && loc[0] == 0 {
				return true
			}
		}
	}
	return false
}

func rewriteAndRedactHandoffText(text string, replacements map[string]string, convID string, redactEmails []string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	text = applyPathReplacements(text, replacements)
	text = stripUnstagedSessionPaths(text)
	return redactHandoffTextWithEmails(text, convID, redactEmails)
}

func isScratchArtifactPath(p string) bool {
	slash := filepath.ToSlash(p)
	return strings.Contains(slash, "/.gemini/antigravity-cli/brain/") && strings.Contains(slash, "/scratch/")
}

func isBrainSessionPath(p string) bool {
	slash := filepath.ToSlash(p)
	return strings.Contains(slash, "/.gemini/antigravity-cli/brain/") ||
		strings.Contains(slash, "/.gemini/antigravity-cli/conversations/")
}
