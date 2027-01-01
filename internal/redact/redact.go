package redact

import (
	"encoding/base64"
	"regexp"
	"strings"
)

// Pattern defines one high-confidence secret redaction rule.
type Pattern struct {
	Name        string
	RE          *regexp.Regexp
	Replacement string
}

var (
	// Patterns is the canonical ordered secret-scrubbing suite shared by
	// internal/app and internal/daemon handoff paths.
	Patterns = []Pattern{
		{
			Name:        "pem_private_key",
			RE:          regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----.*?-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`),
			Replacement: "[redacted-private-key]",
		},
		{
			Name:        "pem_private_key_truncated",
			RE:          regexp.MustCompile(`(?m)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----(?:\r?\n(?:[ \t]*\r?\n)*(?:[ \t]*(?:(?:Proc-Type|DEK-Info|Version|Comment):[^\r\n]*|[A-Za-z0-9+/=]{8,}|[A-Za-z0-9+/]{1,7}={1,2}|=[A-Za-z0-9+/]{4})[ \t]*\r?$))*`),
			Replacement: "[redacted-private-key]",
		},
		{
			// A capture can hold only the tail of a key: hide key headers, base64/CRC lines before a lone END line.
			Name:        "pem_private_key_lone_end",
			RE:          regexp.MustCompile(`(?m)(?:^[ \t]*(?:(?:Proc-Type|DEK-Info|Version|Comment):[^\r\n]*|[A-Za-z0-9+/=]{8,}|[A-Za-z0-9+/]{1,7}={1,2}|=[A-Za-z0-9+/]{4})?[ \t]*\r?\n)*[ \t]*-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`),
			Replacement: "[redacted-private-key]",
		},
		{
			Name:        "google_oauth_access_token",
			RE:          regexp.MustCompile(`\bya29\.[A-Za-z0-9._\-]{12,}`),
			Replacement: "[redacted-secret]",
		},
		{
			Name:        "google_oauth_refresh_token",
			RE:          regexp.MustCompile(`((?:^|[\s"'` + "`" + `/:=(\[,{]))(1//[A-Za-z0-9._\-]{12,})`),
			Replacement: "${1}[redacted-secret]",
		},
		{
			Name:        "google_api_key",
			RE:          regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{20,}\b`),
			Replacement: "[redacted-secret]",
		},
		{
			Name:        "jwt",
			RE:          regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\b`),
			Replacement: "[redacted-secret]",
		},
		{
			Name:        "github_token",
			RE:          regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,})\b`),
			Replacement: "[redacted-secret]",
		},
		{
			Name:        "gitlab_pat",
			RE:          regexp.MustCompile(`\bglpat-[A-Za-z0-9_\-]{16,}\b`),
			Replacement: "[redacted-secret]",
		},
		{
			Name:        "slack_token",
			RE:          regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z\-]{10,}\b`),
			Replacement: "[redacted-secret]",
		},
		{
			Name:        "stripe_key",
			RE:          regexp.MustCompile(`\b(?:sk|rk)_live_[0-9A-Za-z]{16,}\b`),
			Replacement: "[redacted-secret]",
		},
		{
			Name:        "anthropic_key",
			RE:          regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_\-]{16,}\b`),
			Replacement: "[redacted-secret]",
		},
		{
			Name:        "npm_token",
			RE:          regexp.MustCompile(`\bnpm_[A-Za-z0-9]{16,}\b`),
			Replacement: "[redacted-secret]",
		},
		{
			Name:        "pypi_token",
			RE:          regexp.MustCompile(`\bpypi-[A-Za-z0-9_\-]{24,}\b`),
			Replacement: "[redacted-secret]",
		},
		{
			Name:        "sendgrid_key",
			RE:          regexp.MustCompile(`\bSG\.[A-Za-z0-9_\-]{16,}\.[A-Za-z0-9_\-]{16,}\b`),
			Replacement: "[redacted-secret]",
		},
		{
			Name:        "huggingface_token",
			RE:          regexp.MustCompile(`\bhf_[A-Za-z0-9]{20,}\b`),
			Replacement: "[redacted-secret]",
		},
		{
			Name:        "sk_secret_key",
			RE:          regexp.MustCompile(`((?:^|[\s"'` + "`" + `/:=(\[,{]))(sk-(?:ant-|proj-)?[A-Za-z0-9_\-]{16,})\b`),
			Replacement: "${1}[redacted-secret]",
		},
		{
			Name:        "aws_access_key",
			RE:          regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`),
			Replacement: "[redacted-secret]",
		},
		{
			Name:        "auth_header",
			RE:          regexp.MustCompile(`(?i)((?:authorization|proxy-authorization|auth)\s*[:=]\s*["']?(?:Bearer|Basic)\s+)([A-Za-z0-9._\-+/=]{8,})`),
			Replacement: "${1}[redacted-secret]",
		},
		{
			Name:        "credentialed_uri",
			RE:          regexp.MustCompile(`(?i)\b((?:postgres(?:ql)?|mysql|mariadb|mongodb(?:\+srv)?|redis|rediss|amqp|amqps|mssql|sqlserver|http|https|ftp|ftps|sftp|ldap|ldaps|clickhouse|nats|kafka)://)([^\s/@"'` + "`" + `<>:]*):([^\s/@"'` + "`" + `<>]+)@`),
			Replacement: "${1}[redacted-creds]@",
		},
		{
			Name:        "signed_url_query_param",
			RE:          regexp.MustCompile(`(?i)([?&](?:token|sig|signature|access_token|refresh_token|id_token|api_key|apikey|client_secret|X-Goog-Signature|X-Goog-Credential|X-Amz-Signature|X-Amz-Security-Token)=)([^&\s"'` + "`" + `<>()\]\}\[]+)`),
			Replacement: "${1}[redacted-secret]",
		},
		{
			Name:        "signed_header_kv",
			RE:          regexp.MustCompile(`(?i)(\b(?:X-Goog-Signature|X-Goog-Credential|X-Amz-Signature|X-Amz-Security-Token)=)([^&\s"'` + "`" + `<>()\]\}\[]+)`),
			Replacement: "${1}[redacted-secret]",
		},
		{
			Name:        "go_keyring_base64",
			RE:          regexp.MustCompile(`go-keyring-base64:[A-Za-z0-9+/=_\-]{8,}`),
			Replacement: "[redacted-secret]",
		},
	}

	BareBearerRE    = regexp.MustCompile(`(\bBearer\s+)([A-Za-z0-9._\-+/=]{12,})`)
	BareBasicRE     = regexp.MustCompile(`(\bBasic\s+)([A-Za-z0-9+/=]{12,})`)
	CanaryPEMRE     = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`)
	CanaryYa29RE    = regexp.MustCompile(`\bya29\.[^\s"'` + "`" + `<>()\[\]]+`)
	CanaryRefreshRE = regexp.MustCompile(`((?:^|[\s"'` + "`" + `/:=(\[,{]))(1//[^\s"'` + "`" + `<>()\[\]]+)`)
	ANSICSIRE       = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	ANSIOSCRE       = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	BidiRE          = regexp.MustCompile("[\u200e\u200f\u202a-\u202e\u2066-\u2069\u061c]")
	ZeroWidthRE     = regexp.MustCompile("[\u200b\u200c\u200d\ufeff]")
	EmailRE         = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
)

// StripControlSequences removes ANSI CSI/OSC sequences, bidi overrides,
// zero-width formatting characters, CR, and ASCII/C1 controls except tab/newline.
func StripControlSequences(s string) string {
	if s == "" {
		return ""
	}
	out := ANSIOSCRE.ReplaceAllString(s, "")
	out = ANSICSIRE.ReplaceAllString(out, "")
	out = BidiRE.ReplaceAllString(out, "")
	out = ZeroWidthRE.ReplaceAllString(out, "")
	out = strings.ReplaceAll(out, "\r\n", "\n")
	out = strings.ReplaceAll(out, "\r", "\n")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return -1
		}
		return r
	}, out)
}

// ScrubSecrets redacts high-confidence secrets and returns the matched rule tags.
// Control/ANSI/zero-width sequences are stripped before matching so split tokens
// cannot bypass detection. When no secret matches, text is returned unchanged.
func ScrubSecrets(text string) (string, []string) {
	if text == "" {
		return "", nil
	}
	out := StripControlSequences(text)
	var matched []string
	for _, rule := range Patterns {
		if rule.RE.MatchString(out) {
			matched = append(matched, rule.Name)
			out = rule.RE.ReplaceAllString(out, rule.Replacement)
		}
	}
	if BareBearerRE.MatchString(out) {
		bearerHit := false
		out = BareBearerRE.ReplaceAllStringFunc(out, func(match string) string {
			sub := BareBearerRE.FindStringSubmatch(match)
			if len(sub) != 3 || !LooksLikeOpaqueSecretToken(sub[2]) {
				return match
			}
			bearerHit = true
			return sub[1] + "[redacted-secret]"
		})
		if bearerHit {
			matched = append(matched, "bearer_token")
		}
	}
	if BareBasicRE.MatchString(out) {
		basicHit := false
		out = BareBasicRE.ReplaceAllStringFunc(out, func(match string) string {
			sub := BareBasicRE.FindStringSubmatch(match)
			if len(sub) != 3 || !LooksLikeBasicAuthBase64(sub[2]) {
				return match
			}
			basicHit = true
			return sub[1] + "[redacted-secret]"
		})
		if basicHit {
			matched = append(matched, "basic_auth")
		}
	}
	if len(matched) == 0 {
		return text, nil
	}
	return out, matched
}

// ScrubText scrubs all high-confidence secrets and replaces emails with [redacted-email],
// stripping control/ANSI/zero-width sequences before matching so split values cannot bypass
// detection. When no secret or email matches, text is returned unchanged.
func ScrubText(text string) string {
	if text == "" {
		return ""
	}
	stripped := StripControlSequences(text)
	out, matched := ScrubSecrets(stripped)
	if EmailRE.MatchString(out) {
		return EmailRE.ReplaceAllString(out, "[redacted-email]")
	}
	if len(matched) > 0 {
		return out
	}
	return text
}

// LooksLikeOpaqueSecretToken rejects plain dictionary-like words while matching
// mixed-case or digit/symbol-bearing opaque tokens of length >= 12.
func LooksLikeOpaqueSecretToken(tok string) bool {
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

// LooksLikeBasicAuthBase64 reports whether tok decodes as printable ASCII user:pass.
func LooksLikeBasicAuthBase64(tok string) bool {
	if len(tok) < 12 || !LooksLikeOpaqueSecretToken(tok) {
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
