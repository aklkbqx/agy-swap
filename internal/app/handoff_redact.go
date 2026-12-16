package app

import (
	"encoding/base64"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
)

type redactionLiteralRule struct {
	needle          string
	replacement     string
	caseInsensitive bool
}

// Merge returns a new HandoffRedactionSet combining both sets with duplicates removed.
func (s HandoffRedactionSet) Merge(other HandoffRedactionSet) HandoffRedactionSet {
	return HandoffRedactionSet{
		UUIDs:    mergeUniqueStrings(s.UUIDs, other.UUIDs, true),
		Emails:   mergeUniqueStrings(s.Emails, other.Emails, true),
		Literals: mergeUniqueStrings(s.Literals, other.Literals, false),
	}
}

func mergeUniqueStrings(a, b []string, foldASCII bool) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	add := func(items []string) {
		for _, raw := range items {
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				continue
			}
			key := trimmed
			if foldASCII {
				key = lowerASCII(trimmed)
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, trimmed)
		}
	}
	add(a)
	add(b)
	return out
}

func redactHandoffText(text, convID string) string {
	return redactHandoffTextWithEmails(text, convID, nil)
}

func redactHandoffTextWithEmails(text, convID string, redactEmails []string) string {
	var uuids []string
	if strings.TrimSpace(convID) != "" {
		uuids = []string{convID}
	}
	return RedactHandoffTextWithSet(text, HandoffRedactionSet{
		UUIDs:  uuids,
		Emails: redactEmails,
	})
}

// RedactHandoffTextWithSet scrubs all dynamic HandoffRedactionSet identifiers
// (sorted longest-first) BEFORE applying structural path/URI/JSON-key, secret,
// and smart email redaction passes.
func RedactHandoffTextWithSet(text string, set HandoffRedactionSet) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	return redactHandoffTextPreservingLayout(text, set)
}

func redactHandoffTextPreservingLayout(text string, set HandoffRedactionSet) string {
	if text == "" {
		return ""
	}
	// 1. Exact literal scrub sorted longest-first BEFORE structural regex passes.
	text = scrubExactRedactionSetLiterals(text, set)

	// 2. Strip unstaged Antigravity session/worktree/log/daemon/cache paths and file:// URIs.
	text = stripUnstagedSessionPaths(text)

	// 3. Structural URI, UUID, JSON metadata key, and cryptographic signature scrubbers.
	text = handoffInternalURIRE.ReplaceAllString(text, "[redacted-uri]")
	text = handoffBrainUUIDRE.ReplaceAllString(text, "${1}[redacted-session]")
	text = handoffWorktreeUUIDRE.ReplaceAllString(text, "${1}[redacted-session]")
	text = handoffConvJSONUUIDRE.ReplaceAllString(text, "${1}[redacted-session]${3}")
	text = handoffThoughtSigRE.ReplaceAllString(text, "${1}[redacted-signature]${3}")
	text = handoffCryptoSigRE.ReplaceAllString(text, "${1}[redacted-signature]${3}")

	// 4. Secret scrubbing suite (OAuth tokens, API keys, JWTs, auth headers, PEM, URIs, keyring).
	text, _ = ScrubHandoffSecrets(text)

	// 5. Smart email redaction (explicit set + consumer/non-allowlisted domains).
	explicitSet := buildExplicitEmailSet(set.Emails)
	text = handoffEmailRE.ReplaceAllStringFunc(text, func(match string) string {
		return redactHandoffEmail(match, explicitSet)
	})
	return text
}

func buildRedactionLiteralRules(set HandoffRedactionSet) []redactionLiteralRule {
	if len(set.UUIDs) == 0 && len(set.Emails) == 0 && len(set.Literals) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(set.UUIDs)+len(set.Emails)*2+len(set.Literals))
	rules := make([]redactionLiteralRule, 0, len(set.UUIDs)+len(set.Emails)*2+len(set.Literals))

	addRule := func(needle, replacement string, fold bool) {
		needle = strings.TrimSpace(needle)
		if needle == "" {
			return
		}
		key := "exact:" + needle
		if fold {
			key = "fold:" + lowerASCII(needle)
		}
		if seen[key] {
			return
		}
		seen[key] = true
		rules = append(rules, redactionLiteralRule{
			needle:          needle,
			replacement:     replacement,
			caseInsensitive: fold,
		})
	}

	for _, id := range set.UUIDs {
		addRule(id, "[redacted-session]", true)
	}
	for _, email := range set.Emails {
		trimmed := strings.TrimSpace(email)
		if trimmed == "" {
			continue
		}
		addRule(trimmed, "[redacted-email]", true)
		if strings.Contains(trimmed, "@") {
			addRule(strings.ReplaceAll(trimmed, "@", "%40"), "[redacted-email]", true)
		}
	}
	for _, lit := range set.Literals {
		trimmed := strings.TrimSpace(lit)
		if len(trimmed) < minRedactionLiteralLen {
			continue
		}
		addRule(trimmed, "[redacted-id]", false)
	}

	sort.Slice(rules, func(i, j int) bool {
		if len(rules[i].needle) != len(rules[j].needle) {
			return len(rules[i].needle) > len(rules[j].needle)
		}
		return rules[i].needle < rules[j].needle
	})
	return rules
}

func scrubExactRedactionSetLiterals(text string, set HandoffRedactionSet) string {
	rules := buildRedactionLiteralRules(set)
	if len(rules) == 0 || text == "" {
		return text
	}
	for _, r := range rules {
		if r.caseInsensitive {
			text, _ = replaceAllASCIIFold(text, r.needle, r.replacement)
			continue
		}
		if strings.Contains(text, r.needle) {
			text = strings.ReplaceAll(text, r.needle, r.replacement)
		}
	}
	return text
}

// sanitizeMarkdownFenceBody prevents embedded text from breaking out of
// Markdown code fences or injecting ANSI/Bidi terminal control sequences.
func sanitizeMarkdownFenceBody(s string) string {
	if s == "" {
		return ""
	}
	out := handoffANSIOSCRE.ReplaceAllString(s, "")
	out = handoffANSICSIRE.ReplaceAllString(out, "")
	out = handoffBidiRE.ReplaceAllString(out, "")
	out = strings.ReplaceAll(out, "\r\n", "\n")
	out = strings.ReplaceAll(out, "\r", "\n")
	var b strings.Builder
	b.Grow(len(out))
	for _, r := range out {
		if r < 0x20 && r != '\n' && r != '\t' {
			continue
		}
		if r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.ReplaceAll(b.String(), "```", "'''")
	return handoffTildeFenceLineRE.ReplaceAllString(cleaned, "${1}~-~")
}

func sanitizeMarkdownInline(s string) string {
	if s == "" {
		return ""
	}
	out := sanitizeMarkdownFenceBody(s)
	out = strings.NewReplacer("\n", " ", "\t", " ", "`", "'").Replace(out)
	return strings.TrimSpace(out)
}

// ScrubHandoffSecrets redacts high-confidence secrets (tokens, Bearer/Basic auth
// URL query params, and go-keyring-base64 blobs) and reports whether any
// high-confidence secret was detected.
func ScrubHandoffSecrets(text string) (scrubbed string, hitHighConfidence bool) {
	out, matched := scrubHandoffSecretsDetailed(text)
	return out, len(matched) > 0
}

func scrubHandoffSecretsDetailed(text string) (string, []string) {
	if text == "" {
		return "", nil
	}
	out := text
	var matched []string
	for _, rule := range handoffSecretRE {
		if rule.re.MatchString(out) {
			matched = append(matched, rule.name)
			out = rule.re.ReplaceAllString(out, rule.replacement)
		}
	}
	if handoffSecretBareBearerRE.MatchString(out) {
		bearerHit := false
		out = handoffSecretBareBearerRE.ReplaceAllStringFunc(out, func(match string) string {
			sub := handoffSecretBareBearerRE.FindStringSubmatch(match)
			if len(sub) != 3 || !looksLikeOpaqueSecretToken(sub[2]) {
				return match
			}
			bearerHit = true
			return sub[1] + "[redacted-secret]"
		})
		if bearerHit {
			matched = append(matched, "bearer_token")
		}
	}
	if handoffSecretBareBasicRE.MatchString(out) {
		basicHit := false
		out = handoffSecretBareBasicRE.ReplaceAllStringFunc(out, func(match string) string {
			sub := handoffSecretBareBasicRE.FindStringSubmatch(match)
			if len(sub) != 3 || !looksLikeBasicAuthBase64(sub[2]) {
				return match
			}
			basicHit = true
			return sub[1] + "[redacted-secret]"
		})
		if basicHit {
			matched = append(matched, "basic_auth")
		}
	}
	return out, matched
}

func looksLikeOpaqueSecretToken(tok string) bool {
	if len(tok) < 12 {
		return false
	}
	hasUpper := false
	hasLower := false
	hasDigitOrSymbol := false
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		switch {
		case c >= 'A' && c <= 'Z':
			hasUpper = true
		case c >= 'a' && c <= 'z':
			hasLower = true
		default:
			hasDigitOrSymbol = true
		}
	}
	return hasDigitOrSymbol || (hasUpper && hasLower)
}

func looksLikeBasicAuthBase64(tok string) bool {
	if len(tok) < 12 || !looksLikeOpaqueSecretToken(tok) {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(tok)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(tok)
		if err != nil {
			return false
		}
	}
	colonIdx := -1
	for i, b := range decoded {
		if b < 0x20 || b > 0x7E {
			return false
		}
		if b == ':' && colonIdx < 0 {
			colonIdx = i
		}
	}
	return colonIdx >= 0 && colonIdx+1 < len(decoded)
}

// CanaryScanRendered performs a final fail-closed scan over rendered handoff
// text, verifying zero surviving RedactionSet literals/UUIDs/emails, session
// paths, internal URIs, PEM keys, Google OAuth tokens, or high-confidence
// secrets. Any residual leak is scrubbed fail-closed and reported as a safe
// category tag (never exposing raw secret values in leaks).
func CanaryScanRendered(text string, set HandoffRedactionSet) (clean string, leaks []string) {
	if text == "" {
		return "", nil
	}
	out := text
	seenLeaks := map[string]bool{}
	addLeak := func(tag string) {
		if !seenLeaks[tag] {
			seenLeaks[tag] = true
			leaks = append(leaks, tag)
		}
	}

	// 1. Verify zero surviving RedactionSet UUIDs, Literals, and explicit Emails (longest-first).
	for _, r := range buildRedactionLiteralRules(set) {
		var hit bool
		if r.caseInsensitive {
			out, hit = replaceAllASCIIFold(out, r.needle, r.replacement)
		} else if strings.Contains(out, r.needle) {
			out = strings.ReplaceAll(out, r.needle, r.replacement)
			hit = true
		}
		if hit {
			switch r.replacement {
			case "[redacted-session]":
				addLeak("redaction_set_uuid")
			case "[redacted-email]":
				addLeak("redaction_set_email")
			default:
				addLeak("redaction_set_literal")
			}
		}
	}

	// 2. Verify zero surviving Antigravity session/worktree/log/daemon/cache paths.
	if hasAnyUnstagedSessionPath(out) || handoffBrainUUIDRE.MatchString(out) || handoffWorktreeUUIDRE.MatchString(out) {
		addLeak("session_path")
		out = stripUnstagedSessionPaths(out)
		out = handoffBrainUUIDRE.ReplaceAllString(out, "${1}[redacted-session]")
		out = handoffWorktreeUUIDRE.ReplaceAllString(out, "${1}[redacted-session]")
	}

	// 3. Verify zero surviving conversation:// or sidecar:// URIs.
	if handoffInternalURIRE.MatchString(out) {
		addLeak("internal_uri")
		out = handoffInternalURIRE.ReplaceAllString(out, "[redacted-uri]")
	}

	// 4. Verify zero surviving high-confidence secrets.
	if scrubbed, matchedSecrets := scrubHandoffSecretsDetailed(out); len(matchedSecrets) > 0 {
		for _, tag := range matchedSecrets {
			addLeak(tag)
		}
		out = scrubbed
	}

	// 5. Fail-closed catch-all for short/truncated PEM, ya29., and 1// markers.
	if handoffCanaryPEMRE.MatchString(out) {
		addLeak("pem_private_key")
		out = handoffCanaryPEMRE.ReplaceAllString(out, "[redacted-private-key]")
	}
	if handoffCanaryYa29RE.MatchString(out) {
		addLeak("google_oauth_access_token")
		out = handoffCanaryYa29RE.ReplaceAllString(out, "[redacted-secret]")
	}
	if handoffCanaryRefreshRE.MatchString(out) {
		addLeak("google_oauth_refresh_token")
		out = handoffCanaryRefreshRE.ReplaceAllString(out, "${1}[redacted-secret]")
	}

	// 5b. Verify zero surviving JSON conversation/trajectory UUIDs or cryptographic signatures.
	if handoffConvJSONUUIDRE.MatchString(out) {
		addLeak("redaction_set_uuid")
		out = handoffConvJSONUUIDRE.ReplaceAllString(out, "${1}[redacted-session]${3}")
	}
	if handoffThoughtSigRE.MatchString(out) || handoffCryptoSigRE.MatchString(out) {
		addLeak("cryptographic_signature")
		out = handoffThoughtSigRE.ReplaceAllString(out, "${1}[redacted-signature]${3}")
		out = handoffCryptoSigRE.ReplaceAllString(out, "${1}[redacted-signature]${3}")
	}

	// 6. Verify zero surviving consumer or non-allowlisted emails.
	explicitSet := buildExplicitEmailSet(set.Emails)
	if handoffEmailRE.MatchString(out) {
		out = handoffEmailRE.ReplaceAllStringFunc(out, func(match string) string {
			redacted := redactHandoffEmail(match, explicitSet)
			if redacted != match {
				addLeak("email")
			}
			return redacted
		})
	}

	return out, leaks
}

func lowerASCII(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			if b.Len() == 0 {
				b.Grow(len(s))
				b.WriteString(s[:i])
			}
			b.WriteByte(c + ('a' - 'A'))
		} else if b.Len() > 0 {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return s
	}
	return b.String()
}

func replaceAllASCIIFold(s, needle, replacement string) (string, bool) {
	lowerNeedle := lowerASCII(needle)
	if lowerNeedle == "" || len(s) < len(lowerNeedle) {
		return s, false
	}
	lowerS := lowerASCII(s)
	idx := strings.Index(lowerS, lowerNeedle)
	if idx < 0 {
		return s, false
	}
	var b strings.Builder
	b.Grow(len(s))
	pos := 0
	for {
		b.WriteString(s[pos : pos+idx])
		b.WriteString(replacement)
		pos += idx + len(lowerNeedle)
		next := strings.Index(lowerS[pos:], lowerNeedle)
		if next < 0 {
			break
		}
		idx = next
	}
	b.WriteString(s[pos:])
	return b.String(), true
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

func isEncodedSessionFileURI(uri string) bool {
	unescaped, err := url.PathUnescape(uri)
	if err != nil {
		return false
	}
	return handoffUnstagedBrainPathRE.MatchString(unescaped) || handoffConvDBPathRE.MatchString(unescaped)
}

func hasAnyUnstagedSessionPath(text string) bool {
	if handoffUnstagedBrainPathRE.MatchString(text) || handoffConvDBPathRE.MatchString(text) {
		return true
	}
	if handoffFileURIRE.MatchString(text) {
		for _, uri := range handoffFileURIRE.FindAllString(text, -1) {
			if isEncodedSessionFileURI(uri) {
				return true
			}
		}
	}
	return false
}

// stripUnstagedSessionPaths removes any remaining unstaged brain, worktree,
// conversation DB, log, daemon, or cache path references (including URL-encoded
// file:// URIs) AFTER staged paths have been remapped to handoffs/media/.
func stripUnstagedSessionPaths(text string) string {
	if text == "" {
		return ""
	}
	if !hasAnyUnstagedSessionPath(text) {
		return text
	}
	lines := strings.Split(text, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if !hasAnyUnstagedSessionPath(line) {
			kept = append(kept, line)
			continue
		}
		if isPrimarySessionPathBullet(line) {
			continue
		}
		cleaned := handoffUnstagedBrainPathRE.ReplaceAllString(line, "[omitted-session-path]")
		cleaned = handoffConvDBPathRE.ReplaceAllString(cleaned, "[omitted-session-path]")
		if handoffFileURIRE.MatchString(cleaned) {
			cleaned = handoffFileURIRE.ReplaceAllStringFunc(cleaned, func(uri string) string {
				if isEncodedSessionFileURI(uri) {
					return "[omitted-session-path]"
				}
				return uri
			})
		}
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
			if loc := handoffFileURIRE.FindStringIndex(rest); loc != nil && loc[0] == 0 {
				if isEncodedSessionFileURI(rest[:loc[1]]) {
					return true
				}
			}
		}
	}
	return false
}

func rewriteAndRedactHandoffText(text string, replacements map[string]string, convID string, redactEmails []string) string {
	var uuids []string
	if strings.TrimSpace(convID) != "" {
		uuids = []string{convID}
	}
	return RewriteAndRedactHandoffTextWithSet(text, replacements, HandoffRedactionSet{
		UUIDs:  uuids,
		Emails: redactEmails,
	})
}

// RewriteAndRedactHandoffTextWithSet remaps staged asset paths longest-first,
// strips unstaged session paths, and applies the unified HandoffRedactionSet
// and secret scrubbing pipeline.
func RewriteAndRedactHandoffTextWithSet(text string, replacements map[string]string, set HandoffRedactionSet) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	text = applyPathReplacements(text, replacements)
	text = stripUnstagedSessionPaths(text)
	return RedactHandoffTextWithSet(text, set)
}

func rewriteAndRedactHandoffTextPreservingLayout(text string, replacements map[string]string, set HandoffRedactionSet) string {
	if text == "" {
		return ""
	}
	text = applyPathReplacements(text, replacements)
	text = stripUnstagedSessionPaths(text)
	return redactHandoffTextPreservingLayout(text, set)
}

func isScratchArtifactPath(p string) bool {
	slash := strings.ToLower(filepath.ToSlash(p))
	return (strings.Contains(slash, "/.gemini/antigravity-cli/brain/") ||
		strings.Contains(slash, "/.gemini/antigravity/brain/")) &&
		strings.Contains(slash, "/scratch/")
}

func isBrainSessionPath(p string) bool {
	slash := strings.ToLower(filepath.ToSlash(p))
	for _, root := range []string{"/.gemini/antigravity-cli/", "/.gemini/antigravity/"} {
		for _, sub := range []string{"brain/", "conversations/", "log/", "daemon/", "cache/"} {
			if strings.Contains(slash, root+sub) {
				return true
			}
		}
	}
	return false
}
