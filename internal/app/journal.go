package app

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	journalSchema          = 1
	defaultJournalFileName = "supervisor.jsonl"
	journalLockFileName    = ".journal.lock"
	maxJournalFileBytes    = 4 * 1024 * 1024
	maxJournalBackups      = 2
	maxJournalDataKeys     = 24
	maxJournalDataValueLen = 256
	defaultLogsLimit       = 50
)

type journalEvent struct {
	Schema     int            `json:"schema"`
	At         string         `json:"at"`
	PID        int            `json:"pid"`
	Attempt    int            `json:"attempt,omitempty"`
	Stage      string         `json:"stage"`
	Event      string         `json:"event"`
	Account    string         `json:"account,omitempty"`
	Target     string         `json:"target,omitempty"`
	Outcome    string         `json:"outcome,omitempty"`
	DurationMs int64          `json:"duration_ms,omitempty"`
	Data       map[string]any `json:"data,omitempty"`
}

type journalFilter struct {
	PID     int
	Stage   string
	Account string
	Limit   int
}

var journalSecretRE = regexp.MustCompile(`(?i)(?:Bearer\s+[A-Za-z0-9._~+/=-]{6,}|ya29\.[A-Za-z0-9._~+/=-]{4,}|1//[A-Za-z0-9._~+/=-]{4,}|sk-[A-Za-z0-9_-]{8,}|AIza[A-Za-z0-9_-]{8,})`)

func supervisorTraceDisabled() bool {
	return strings.TrimSpace(os.Getenv("AGY_SWAP_TRACE")) == "0"
}

func isJournalBannedKey(key string) bool {
	if isSensitiveEnduranceKey(key) {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(key))
	for _, banned := range []string{"prompt", "user_input", "raw_line", "message", "body"} {
		if lower == banned || strings.Contains(lower, "user_input") || strings.Contains(lower, "prompt") {
			return true
		}
	}
	return false
}

func scrubJournalString(raw string) string {
	cleaned := cleanText(raw)
	if cleaned == "" {
		return ""
	}
	scrubbed := journalSecretRE.ReplaceAllString(cleaned, "[redacted]")
	if len(scrubbed) > maxJournalDataValueLen {
		scrubbed = scrubbed[:maxJournalDataValueLen]
	}
	return scrubbed
}

func sanitizeJournalData(data map[string]any) map[string]any {
	if len(data) == 0 {
		return nil
	}
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]any, min(len(keys), maxJournalDataKeys))
	for _, rawKey := range keys {
		if len(out) >= maxJournalDataKeys {
			break
		}
		key := cleanText(rawKey)
		if key == "" || isJournalBannedKey(key) {
			continue
		}
		switch v := data[rawKey].(type) {
		case string:
			if scrubbed := scrubJournalString(v); scrubbed != "" {
				out[key] = scrubbed
			}
		case bool, int, int32, int64, uint, uint32, uint64, float32, float64:
			out[key] = v
		case map[string]string:
			if len(v) == 0 {
				continue
			}
			subKeys := make([]string, 0, len(v))
			for sk := range v {
				subKeys = append(subKeys, sk)
			}
			sort.Strings(subKeys)
			sub := make(map[string]string, min(len(subKeys), maxJournalDataKeys))
			for _, sk := range subKeys {
				if len(sub) >= maxJournalDataKeys {
					break
				}
				ck := scrubJournalString(sk)
				cv := scrubJournalString(v[sk])
				if ck != "" && !isJournalBannedKey(ck) && cv != "" {
					sub[ck] = cv
				}
			}
			if len(sub) > 0 {
				out[key] = sub
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// AppendSupervisorJournal appends a sanitized diagnostic event to
// paths.JournalDirPath()/supervisor.jsonl with bounded size rotation.
func AppendSupervisorJournal(paths Paths, ev journalEvent) error {
	return appendSupervisorJournalWithLimit(paths, ev, maxJournalFileBytes)
}

func appendSupervisorJournalWithLimit(paths Paths, ev journalEvent, maxBytes int64) error {
	if supervisorTraceDisabled() {
		return nil
	}
	dir := paths.JournalDirPath()
	if dir == "" {
		return nil
	}
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	lock, err := acquireFileLock(filepath.Join(dir, journalLockFileName))
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

	if ev.Schema == 0 {
		ev.Schema = journalSchema
	}
	if strings.TrimSpace(ev.At) == "" {
		ev.At = isoTime(autoSwapNow().UTC())
	}
	if ev.PID <= 0 {
		ev.PID = os.Getpid()
	}
	ev.Stage = scrubJournalString(strings.ToLower(strings.TrimSpace(ev.Stage)))
	ev.Event = scrubJournalString(strings.ToLower(strings.TrimSpace(ev.Event)))
	ev.Account = normalizeEmail(ev.Account)
	ev.Target = scrubJournalString(ev.Target)
	ev.Outcome = scrubJournalString(ev.Outcome)
	ev.Data = sanitizeJournalData(ev.Data)
	if ev.Stage == "" || ev.Event == "" {
		return nil
	}
	encoded, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')

	activePath := filepath.Join(dir, defaultJournalFileName)
	if maxBytes > 0 {
		if info, statErr := os.Stat(activePath); statErr == nil && info.Size()+int64(len(encoded)) > maxBytes {
			rotateSupervisorJournalUnlocked(activePath, maxJournalBackups)
		}
	}
	file, err := os.OpenFile(activePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(encoded)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func rotateSupervisorJournalUnlocked(activePath string, maxBackups int) {
	if maxBackups <= 0 {
		_ = os.Remove(activePath)
		return
	}
	oldest := fmt.Sprintf("%s.%d", activePath, maxBackups)
	_ = os.Remove(oldest)
	for i := maxBackups - 1; i >= 1; i-- {
		src := fmt.Sprintf("%s.%d", activePath, i)
		dst := fmt.Sprintf("%s.%d", activePath, i+1)
		_ = os.Rename(src, dst)
	}
	_ = os.Rename(activePath, activePath+".1")
}

func (a *Application) traceJournal(stage, event, account, target, outcome string, attempt int, durationMs int64, data map[string]any) {
	if a == nil {
		return
	}
	_ = AppendSupervisorJournal(a.paths, journalEvent{
		Schema:     journalSchema,
		At:         isoTime(autoSwapNow().UTC()),
		PID:        os.Getpid(),
		Attempt:    attempt,
		Stage:      stage,
		Event:      event,
		Account:    account,
		Target:     target,
		Outcome:    outcome,
		DurationMs: durationMs,
		Data:       data,
	})
}

// readSupervisorJournal reads rotated and active supervisor journal files in
// chronological order and returns up to filter.Limit matching tail events.
func readSupervisorJournal(paths Paths, filter journalFilter) ([]journalEvent, error) {
	dir := paths.JournalDirPath()
	if dir == "" {
		return nil, nil
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = defaultLogsLimit
	}
	stageFilter := strings.ToLower(strings.TrimSpace(filter.Stage))
	accountFilter := normalizeEmail(filter.Account)

	activePath := filepath.Join(dir, defaultJournalFileName)
	candidates := make([]string, 0, maxJournalBackups+1)
	for i := maxJournalBackups; i >= 1; i-- {
		candidates = append(candidates, fmt.Sprintf("%s.%d", activePath, i))
	}
	candidates = append(candidates, activePath)

	matched := make([]journalEvent, 0, min(limit, 64))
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
			var ev journalEvent
			if json.Unmarshal([]byte(line), &ev) != nil {
				continue
			}
			if filter.PID > 0 && ev.PID != filter.PID {
				continue
			}
			if stageFilter != "" && !strings.EqualFold(ev.Stage, stageFilter) {
				continue
			}
			if accountFilter != "" && !strings.EqualFold(ev.Account, accountFilter) && !strings.EqualFold(ev.Target, accountFilter) {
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

func (a *Application) cmdLogs(opts extendedOptions, positional []string) int {
	filter := journalFilter{
		PID:     opts.PID,
		Stage:   opts.Stage,
		Account: opts.Account,
		Limit:   defaultLogsLimit,
	}
	if opts.LimitSet {
		filter.Limit = opts.Limit
	}
	if len(positional) > 1 {
		return a.extendedError("logs", opts, errors.New("usage: logs [--limit N] [--pid N] [--stage STAGE] [--account EMAIL] [--json]"))
	}
	if len(positional) == 1 {
		n, err := strconv.Atoi(positional[0])
		if err != nil || n < 1 || n > 10000 {
			return a.extendedError("logs", opts, fmt.Errorf("invalid log line count %q", positional[0]))
		}
		filter.Limit = n
	}

	events, err := readSupervisorJournal(a.paths, filter)
	if err != nil {
		return a.extendedError("logs", opts, err)
	}
	if opts.JSON {
		return a.extendedResult("logs", opts, map[string]any{
			"path":   filepath.Join(a.paths.JournalDirPath(), defaultJournalFileName),
			"count":  len(events),
			"events": events,
		}, nil)
	}
	if len(events) == 0 {
		fmt.Fprintln(a.Out, "No supervisor journal events recorded yet.")
		return 0
	}
	for _, ev := range events {
		at := ev.At
		if parsed, parseErr := parseUTC(ev.At); parseErr == nil {
			at = parsed.Local().Format("2006-01-02 15:04:05")
		}
		route := ev.Account
		if ev.Target != "" {
			if route != "" {
				route += " -> " + ev.Target
			} else {
				route = ev.Target
			}
		}
		var extras []string
		if ev.Outcome != "" {
			extras = append(extras, "outcome="+ev.Outcome)
		}
		if ev.DurationMs > 0 {
			extras = append(extras, fmt.Sprintf("%dms", ev.DurationMs))
		}
		if len(ev.Data) > 0 {
			if b, mErr := json.Marshal(ev.Data); mErr == nil {
				extras = append(extras, string(b))
			}
		}
		suffix := ""
		if len(extras) > 0 {
			suffix = "  " + strings.Join(extras, "  ")
		}
		if route != "" {
			route = "  " + route
		}
		fmt.Fprintf(a.Out, "%s  pid=%d  %s/%s%s%s\n", at, ev.PID, ev.Stage, ev.Event, route, suffix)
	}
	return 0
}
