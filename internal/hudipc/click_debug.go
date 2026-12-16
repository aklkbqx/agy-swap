package hudipc

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	clickDebugSchema      = 1
	clickDebugFileName    = "click-debug.jsonl"
	maxClickDebugBytes    = 2 * 1024 * 1024
	maxClickDebugBackups  = 1
	maxClickDebugDataKeys = 32
	maxClickDebugStrLen   = 256
	defaultClickDebugTail = 50
)

var (
	clickDebugMu        sync.Mutex
	clickDebugSecretRE  = regexp.MustCompile(`(?i)(?:Bearer\s+[A-Za-z0-9._~+/=-]{6,}|ya29\.[A-Za-z0-9._~+/=-]{4,}|1//[A-Za-z0-9._~+/=-]{4,}|sk-[A-Za-z0-9_-]{8,}|AIza[A-Za-z0-9_-]{8,})`)
	clickDebugSigParam  = regexp.MustCompile(`(?i)([?&](?:n|sig)=)([^&#\s]+)`)
	clickDebugAllowKeys = map[string]bool{
		"row_signature":  true,
		"row_signatures": true,
	}
	clickDebugBannedFragments = []string{
		"secret",
		"token",
		"signature",
		"password",
		"passwd",
		"authorization",
		"cookie",
		"prompt",
		"user_input",
	}
)

// ClickDebugEvent represents a sanitized diagnostic trace event for the click-to-switch pipeline.
type ClickDebugEvent struct {
	Schema    int            `json:"schema"`
	At        string         `json:"at"`
	PID       int            `json:"pid"`
	SupPID    int            `json:"sup_pid,omitempty"`
	Component string         `json:"component"`
	Event     string         `json:"event"`
	Outcome   string         `json:"outcome,omitempty"`
	Reason    string         `json:"reason,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
}

// ClickDebugFilter selects tail events from the click debug journal.
type ClickDebugFilter struct {
	PID       int
	Component string
	Limit     int
}

// ClickDebugLogPath returns the active click-debug JSONL file path under swapDir/journals.
func ClickDebugLogPath(swapDir string) string {
	dir := strings.TrimSpace(swapDir)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "journals", clickDebugFileName)
}

// ClickDebugEnabled reports whether click-debug JSONL emission is active.
// Defaults to OFF unless explicitly enabled via AGY_SWAP_CLICK_DEBUG.
func ClickDebugEnabled(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	if strings.TrimSpace(getenv("AGY_SWAP_TRACE")) == "0" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(getenv("AGY_SWAP_CLICK_DEBUG"))) {
	case "1", "true", "yes", "on", "verbose", "2":
		return true
	default:
		return false
	}
}

// ClickDebugVerbose reports whether verbose HUD render diagnostics are requested.
func ClickDebugVerbose(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(getenv("AGY_SWAP_CLICK_DEBUG"))) {
	case "verbose", "2":
		return true
	default:
		return false
	}
}

// SanitizeClickDebugString strips control characters, scrubs bearer/API tokens and click HMAC signatures,
// and truncates cleanly to maxLen bytes without breaking UTF-8 boundaries.
func SanitizeClickDebugString(raw string, maxLen int) string {
	if maxLen <= 0 {
		maxLen = maxClickDebugStrLen
	}
	var b strings.Builder
	b.Grow(min(len(raw), maxLen))
	lastSpace := false
	for i := 0; i < len(raw); {
		r, size := utf8.DecodeRuneInString(raw[i:])
		i += size
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if r == '\r' || r == '\n' || r == '\t' {
			if b.Len() > 0 && !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		lastSpace = r == ' '
	}
	cleaned := strings.TrimSpace(b.String())
	if cleaned == "" {
		return ""
	}
	cleaned = clickDebugSecretRE.ReplaceAllString(cleaned, "[redacted]")
	cleaned = redactSignatureParam(cleaned)
	return truncateUTF8(cleaned, maxLen)
}

func redactSignatureParam(s string) string {
	return clickDebugSigParam.ReplaceAllStringFunc(s, func(m string) string {
		parts := clickDebugSigParam.FindStringSubmatch(m)
		if len(parts) < 3 {
			return m
		}
		if strings.HasPrefix(parts[2], "[redacted:") {
			return m
		}
		return fmt.Sprintf("%s[redacted:%d]", parts[1], len(parts[2]))
	})
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut])
}

// RedactClickURL scrubs any HMAC n= signature from an agy-swap:// click URL while preserving diagnostic fields.
func RedactClickURL(raw string) string {
	cleaned := SanitizeClickDebugString(raw, maxClickDebugStrLen*2)
	if cleaned == "" {
		return ""
	}
	if u, err := url.Parse(cleaned); err == nil && u.RawQuery != "" {
		sig := u.Query().Get("n")
		if sig != "" {
			cleaned = redactSignatureParam(cleaned)
			return truncateUTF8(cleaned, maxClickDebugStrLen)
		}
	}
	return truncateUTF8(redactSignatureParam(cleaned), maxClickDebugStrLen)
}

// FormatEscapePreview renders raw terminal input bytes safely for debugging (e.g., ESC[<0;12;35M).
func FormatEscapePreview(raw []byte, maxLen int) string {
	if len(raw) == 0 {
		return ""
	}
	if maxLen <= 0 {
		maxLen = maxClickDebugStrLen
	}
	var b strings.Builder
	b.Grow(min(len(raw)*2, maxLen))
	for _, c := range raw {
		if b.Len() >= maxLen {
			break
		}
		switch {
		case c == 0x1b:
			b.WriteString("ESC")
		case c == '\r':
			b.WriteString(`\r`)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\t':
			b.WriteString(`\t`)
		case c >= 0x20 && c < 0x7f:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, `\x%02x`, c)
		}
	}
	return truncateUTF8(b.String(), maxLen)
}

func isClickDebugBannedKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return true
	}
	if clickDebugAllowKeys[lower] {
		return false
	}
	if lower == "sig" || strings.HasSuffix(lower, "_sig") || strings.HasPrefix(lower, "sig_") {
		return true
	}
	for _, frag := range clickDebugBannedFragments {
		if strings.Contains(lower, frag) {
			return true
		}
	}
	return false
}

func sanitizeClickDebugValue(v any, depth int) (any, bool) {
	if depth > 3 || v == nil {
		return nil, false
	}
	switch x := v.(type) {
	case string:
		s := SanitizeClickDebugString(x, maxClickDebugStrLen)
		if s == "" {
			return nil, false
		}
		return s, true
	case bool, int, int32, int64, uint, uint32, uint64, float32, float64:
		return x, true
	case map[string]string:
		return sanitizeStringMap(x), len(x) > 0
	case map[int]string:
		return sanitizeIntStringMap(x), len(x) > 0
	case map[int]int:
		return sanitizeIntIntMap(x), len(x) > 0
	case map[string]any:
		m := sanitizeClickDebugMap(x, depth+1)
		return m, len(m) > 0
	case []string:
		if len(x) == 0 {
			return nil, false
		}
		out := make([]string, 0, min(len(x), maxClickDebugDataKeys))
		for _, item := range x {
			if len(out) >= maxClickDebugDataKeys {
				break
			}
			if s := SanitizeClickDebugString(item, maxClickDebugStrLen); s != "" {
				out = append(out, s)
			}
		}
		return out, len(out) > 0
	case []map[string]any:
		if len(x) == 0 {
			return nil, false
		}
		out := make([]map[string]any, 0, min(len(x), 16))
		for _, item := range x {
			if len(out) >= 16 {
				break
			}
			if m := sanitizeClickDebugMap(item, depth+1); len(m) > 0 {
				out = append(out, m)
			}
		}
		return out, len(out) > 0
	default:
		return nil, false
	}
}

func sanitizeStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]string, min(len(keys), maxClickDebugDataKeys))
	for _, k := range keys {
		if len(out) >= maxClickDebugDataKeys {
			break
		}
		ck := SanitizeClickDebugString(k, 64)
		if ck == "" || isClickDebugBannedKey(ck) {
			continue
		}
		if cv := SanitizeClickDebugString(in[k], maxClickDebugStrLen); cv != "" {
			out[ck] = cv
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeIntStringMap(in map[int]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	keys := make([]int, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	out := make(map[string]string, min(len(keys), maxClickDebugDataKeys))
	for _, k := range keys {
		if len(out) >= maxClickDebugDataKeys {
			break
		}
		if cv := SanitizeClickDebugString(in[k], maxClickDebugStrLen); cv != "" {
			out[strconv.Itoa(k)] = cv
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeIntIntMap(in map[int]int) map[string]int {
	if len(in) == 0 {
		return nil
	}
	keys := make([]int, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	out := make(map[string]int, min(len(keys), maxClickDebugDataKeys))
	for _, k := range keys {
		if len(out) >= maxClickDebugDataKeys {
			break
		}
		out[strconv.Itoa(k)] = in[k]
	}
	return out
}

func sanitizeClickDebugMap(data map[string]any, depth int) map[string]any {
	if len(data) == 0 {
		return nil
	}
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]any, min(len(keys), maxClickDebugDataKeys))
	for _, rawKey := range keys {
		if len(out) >= maxClickDebugDataKeys {
			break
		}
		key := SanitizeClickDebugString(rawKey, 64)
		if key == "" || isClickDebugBannedKey(key) {
			continue
		}
		if val, ok := sanitizeClickDebugValue(data[rawKey], depth); ok {
			out[key] = val
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// AppendClickDebugEvent appends a sanitized ClickDebugEvent to swapDir/journals/click-debug.jsonl.
// It is best-effort and never returns an error to avoid disrupting click handling or rendering.
func AppendClickDebugEvent(swapDir string, ev ClickDebugEvent) {
	AppendClickDebugEventWithGetenv(swapDir, ev, os.Getenv)
}

// AppendClickDebugEventWithGetenv appends a sanitized ClickDebugEvent honoring the supplied getenv lookup.
func AppendClickDebugEventWithGetenv(swapDir string, ev ClickDebugEvent, getenv func(string) string) {
	_ = appendClickDebugEventWithLimit(swapDir, ev, getenv, maxClickDebugBytes)
}

func appendClickDebugEventWithLimit(swapDir string, ev ClickDebugEvent, getenv func(string) string, maxBytes int64) error {
	if !ClickDebugEnabled(getenv) {
		return nil
	}
	activePath := ClickDebugLogPath(swapDir)
	if activePath == "" {
		return nil
	}
	if ev.Schema == 0 {
		ev.Schema = clickDebugSchema
	}
	if strings.TrimSpace(ev.At) == "" {
		ev.At = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if ev.PID <= 0 {
		ev.PID = os.Getpid()
	}
	ev.Component = SanitizeClickDebugString(strings.ToLower(strings.TrimSpace(ev.Component)), 32)
	ev.Event = SanitizeClickDebugString(strings.ToLower(strings.TrimSpace(ev.Event)), 64)
	ev.Outcome = SanitizeClickDebugString(strings.ToLower(strings.TrimSpace(ev.Outcome)), 64)
	ev.Reason = SanitizeClickDebugString(ev.Reason, maxClickDebugStrLen)
	ev.Data = sanitizeClickDebugMap(ev.Data, 0)
	if ev.Component == "" || ev.Event == "" {
		return nil
	}

	encoded, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')

	clickDebugMu.Lock()
	defer clickDebugMu.Unlock()

	if mkErr := os.MkdirAll(filepath.Dir(activePath), 0o700); mkErr != nil {
		return mkErr
	}
	if maxBytes > 0 {
		if info, statErr := os.Stat(activePath); statErr == nil && info.Size()+int64(len(encoded)) > maxBytes {
			rotateClickDebugUnlocked(activePath, maxClickDebugBackups)
		}
	}
	f, err := os.OpenFile(activePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(encoded)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func rotateClickDebugUnlocked(activePath string, maxBackups int) {
	if maxBackups <= 0 {
		_ = os.Remove(activePath) // best-effort log rotation
		return
	}
	oldest := fmt.Sprintf("%s.%d", activePath, maxBackups)
	_ = os.Remove(oldest) // best-effort log rotation
	for i := maxBackups - 1; i >= 1; i-- {
		src := fmt.Sprintf("%s.%d", activePath, i)
		dst := fmt.Sprintf("%s.%d", activePath, i+1)
		_ = os.Rename(src, dst) // best-effort log rotation
	}
	_ = os.Rename(activePath, activePath+".1") // best-effort log rotation
}

// ReadClickDebugEvents returns chronological tail events from rotated and active click-debug logs.
func ReadClickDebugEvents(swapDir string, filter ClickDebugFilter) ([]ClickDebugEvent, error) {
	activePath := ClickDebugLogPath(swapDir)
	if activePath == "" {
		return nil, nil
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = defaultClickDebugTail
	}
	compFilter := strings.ToLower(strings.TrimSpace(filter.Component))

	candidates := make([]string, 0, maxClickDebugBackups+1)
	for i := maxClickDebugBackups; i >= 1; i-- {
		candidates = append(candidates, fmt.Sprintf("%s.%d", activePath, i))
	}
	candidates = append(candidates, activePath)

	matched := make([]ClickDebugEvent, 0, min(limit, 64))
	for _, path := range candidates {
		f, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 16*1024), 512*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var ev ClickDebugEvent
			if json.Unmarshal([]byte(line), &ev) != nil {
				continue
			}
			if filter.PID > 0 && ev.PID != filter.PID && ev.SupPID != filter.PID {
				continue
			}
			if compFilter != "" && !strings.EqualFold(ev.Component, compFilter) {
				continue
			}
			matched = append(matched, ev)
		}
		_ = f.Close()
	}
	if len(matched) > limit {
		matched = matched[len(matched)-limit:]
	}
	return matched, nil
}

// ClearClickDebugLog deletes the active and rotated click-debug JSONL files if present.
func ClearClickDebugLog(swapDir string) error {
	activePath := ClickDebugLogPath(swapDir)
	if activePath == "" {
		return nil
	}
	clickDebugMu.Lock()
	defer clickDebugMu.Unlock()

	var firstErr error
	paths := make([]string, 0, maxClickDebugBackups+1)
	paths = append(paths, activePath)
	for i := 1; i <= maxClickDebugBackups; i++ {
		paths = append(paths, fmt.Sprintf("%s.%d", activePath, i))
	}
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
