package app

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type LimitRecord struct {
	Model      string `json:"model"`
	Family     string `json:"family"`
	ResetAt    string `json:"reset_at"`
	ObservedAt string `json:"observed_at"`
	Source     string `json:"source"`
	SourceFile string `json:"source_file,omitempty"`
}

func (l LimitRecord) Map() map[string]any {
	result := map[string]any{"model": l.Model, "family": l.Family, "reset_at": l.ResetAt, "observed_at": l.ObservedAt, "source": l.Source}
	if l.SourceFile != "" {
		result["source_file"] = l.SourceFile
	}
	return result
}

type EvidenceRecord struct {
	State      string       `json:"state"`
	ObservedAt string       `json:"observed_at"`
	Model      string       `json:"model"`
	Family     string       `json:"family"`
	Key        string       `json:"key"`
	Limit      *LimitRecord `json:"limit,omitempty"`
}

const logCacheVersion = 2

type logFileCache struct {
	MtimeNS         int64                                `json:"mtime_ns"`
	Size            int64                                `json:"size"`
	ScannedOffset   int64                                `json:"scanned_offset,omitempty"`
	CurrentEmail    string                               `json:"current_email,omitempty"`
	CurrentModel    *modelContext                        `json:"current_model,omitempty"`
	PendingResolved string                               `json:"pending_resolved,omitempty"`
	Labels          map[string]modelContext              `json:"labels,omitempty"`
	Pending         map[string]pendingRequest            `json:"pending,omitempty"`
	Evidence        map[string]map[string]EvidenceRecord `json:"evidence"`
}

type persistentLogCache struct {
	Version int                     `json:"version"`
	Files   map[string]logFileCache `json:"files"`
}

const logDiscoverCacheTTL = 5 * time.Second

type LogScanner struct {
	paths            Paths
	mu               sync.Mutex
	scanMu           sync.Mutex
	memCache         persistentLogCache
	memCacheMtime    int64
	discoverPaths    []string
	discoverCachedAt time.Time
}

func NewLogScanner(paths Paths) *LogScanner { return &LogScanner{paths: paths} }

type logCandidate struct {
	path string
	info os.FileInfo
}

func isExpiredDeadCLISwapLog(path string, info os.FileInfo, now time.Time) bool {
	if info == nil {
		return false
	}
	name := filepath.Base(path)
	if !strings.HasPrefix(name, "cli-swap-") || !strings.HasSuffix(name, ".log") {
		return false
	}
	if now.Sub(info.ModTime()) <= 2*time.Hour {
		return false
	}
	if m := cliSwapLogAttemptRE.FindStringSubmatch(name); len(m) == 3 {
		if pid, err := strconv.Atoi(m[1]); err == nil && pid > 0 && isProcessAlive(pid) {
			return false
		}
	}
	return true
}

func (s *LogScanner) discover() []logCandidate {
	now := time.Now()
	cutoff := now.Add(-maxLimitDuration)

	s.mu.Lock()
	cachedPaths := append([]string(nil), s.discoverPaths...)
	cachedAt := s.discoverCachedAt
	s.mu.Unlock()
	if len(cachedPaths) > 0 && now.Sub(cachedAt) < logDiscoverCacheTTL {
		result := make([]logCandidate, 0, len(cachedPaths))
		for _, p := range cachedPaths {
			info, err := os.Stat(p)
			if err != nil || info.IsDir() || info.ModTime().Before(cutoff) || isExpiredDeadCLISwapLog(p, info, now) {
				continue
			}
			result = append(result, logCandidate{p, info})
		}
		sort.Slice(result, func(i, j int) bool { return result[i].info.ModTime().After(result[j].info.ModTime()) })
		return result
	}

	roots := []string{
		filepath.Join(s.paths.Home, "Library", "Logs", "Google Antigravity"),
		filepath.Join(s.paths.Home, "Library", "Logs", "Antigravity"),
		filepath.Join(s.paths.Home, ".config", "antigravity", "logs"),
		filepath.Join(s.paths.Home, ".config", "Antigravity IDE", "logs"),
		filepath.Join(s.paths.Home, ".gemini", "antigravity-cli", "logs"),
		filepath.Join(s.paths.Home, ".gemini", "antigravity-cli", "log"),
		filepath.Join(s.paths.Home, "Library", "Application Support", "Antigravity IDE", "logs"),
	}
	if runtime.GOOS == "windows" {
		if appdata := os.Getenv("LOCALAPPDATA"); appdata != "" {
			roots = append(roots,
				filepath.Join(appdata, "Google", "Antigravity", "logs"),
				filepath.Join(appdata, "Antigravity", "logs"),
				filepath.Join(appdata, "Antigravity IDE", "logs"),
			)
		}
		if roaming := os.Getenv("APPDATA"); roaming != "" {
			roots = append(roots, filepath.Join(roaming, "Antigravity IDE", "logs"))
		}
	}
	now = time.Now()
	cutoff = now.Add(-maxLimitDuration)
	seen := make(map[string]struct{})
	var result []logCandidate
	add := func(path string, info os.FileInfo) {
		if info.ModTime().Before(cutoff) {
			return
		}
		clean := filepath.Clean(path)
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		result = append(result, logCandidate{clean, info})
	}
	cli := filepath.Join(s.paths.Home, ".gemini", "antigravity-cli", "cli.log")
	if info, err := os.Stat(cli); err == nil && !info.IsDir() {
		add(cli, info)
	}
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if !entry.IsDir() && strings.EqualFold(filepath.Ext(path), ".log") {
				if info, infoErr := entry.Info(); infoErr == nil && !isExpiredDeadCLISwapLog(path, info, now) {
					add(path, info)
				}
			}
			return nil
		})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].info.ModTime().After(result[j].info.ModTime()) })
	paths := make([]string, len(result))
	for i, c := range result {
		paths[i] = c.path
	}
	s.mu.Lock()
	s.discoverPaths = paths
	s.discoverCachedAt = now
	s.mu.Unlock()
	return result
}

func (s *LogScanner) selected() []logCandidate {
	candidates := s.discover()
	cutoff := time.Now().Add(-maxLimitDuration)
	selected := make([]logCandidate, 0)
	var total int64
	for _, candidate := range candidates {
		if candidate.info.ModTime().Before(cutoff) {
			continue
		}
		bytes := min(candidate.info.Size(), int64(logScanBytes))
		if len(selected) > 0 && total+bytes > logTotalBytes {
			break
		}
		selected = append(selected, candidate)
		total += bytes
	}
	return selected
}

func clonePersistentLogCache(c persistentLogCache) persistentLogCache {
	files := make(map[string]logFileCache, len(c.Files))
	for k, v := range c.Files {
		files[k] = v
	}
	return persistentLogCache{Version: c.Version, Files: files}
}

func (s *LogScanner) loadCache() persistentLogCache {
	s.mu.Lock()
	defer s.mu.Unlock()
	stat, statErr := os.Stat(s.paths.LogCache)
	if statErr == nil && s.memCache.Version == logCacheVersion && s.memCache.Files != nil && s.memCacheMtime == stat.ModTime().UnixNano() {
		return clonePersistentLogCache(s.memCache)
	}
	result := persistentLogCache{Version: logCacheVersion, Files: make(map[string]logFileCache)}
	data, err := os.ReadFile(s.paths.LogCache)
	if err != nil {
		return result
	}
	if json.Unmarshal(data, &result) != nil || result.Version != logCacheVersion || result.Files == nil {
		return persistentLogCache{Version: logCacheVersion, Files: make(map[string]logFileCache)}
	}
	if statErr == nil {
		s.memCache = clonePersistentLogCache(result)
		s.memCacheMtime = stat.ModTime().UnixNano()
	}
	return result
}

func (s *LogScanner) storeCache(next persistentLogCache) {
	if atomicWriteJSON(s.paths.LogCache, next) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if stat, err := os.Stat(s.paths.LogCache); err == nil {
		s.memCache = clonePersistentLogCache(next)
		s.memCacheMtime = stat.ModTime().UnixNano()
	}
}

func cloneEvidenceMap(src map[string]map[string]EvidenceRecord) map[string]map[string]EvidenceRecord {
	if len(src) == 0 {
		return make(map[string]map[string]EvidenceRecord)
	}
	out := make(map[string]map[string]EvidenceRecord, len(src))
	for email, events := range src {
		out[email] = maps.Clone(events)
	}
	return out
}

func (s *LogScanner) Scan() (map[string]map[string]LimitRecord, map[string]map[string]EvidenceRecord, error) {
	selected := s.selected()
	if len(selected) == 0 {
		return map[string]map[string]LimitRecord{}, map[string]map[string]EvidenceRecord{}, nil
	}
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	if strings.TrimSpace(s.paths.LogCache) != "" {
		if ensurePrivateDir(filepath.Dir(s.paths.LogCache)) == nil {
			if lock, err := acquireFileLock(s.paths.LogCache + ".lock"); err == nil {
				defer func() { _ = lock.Close() }()
			}
		}
	}
	cache := s.loadCache()
	next := persistentLogCache{Version: logCacheVersion, Files: make(map[string]logFileCache, len(selected))}
	liveEvidence := make([]map[string]map[string]EvidenceRecord, 0, len(selected))
	changed := false
	for _, candidate := range selected {
		cached, ok := cache.Files[candidate.path]
		if ok && cached.MtimeNS == candidate.info.ModTime().UnixNano() && cached.Size == candidate.info.Size() && cached.ScannedOffset == candidate.info.Size() {
			next.Files[candidate.path] = cached
			liveEvidence = append(liveEvidence, cached.Evidence)
			continue
		}
		var prevPtr *logFileCache
		if ok {
			prevPtr = &cached
		}
		entry, evidence, err := scanLogFileIncremental(candidate.path, candidate.info, prevPtr)
		if err != nil {
			if ok {
				next.Files[candidate.path] = cached
				liveEvidence = append(liveEvidence, cached.Evidence)
			}
			continue
		}
		next.Files[candidate.path] = entry
		liveEvidence = append(liveEvidence, evidence)
		if !ok || !reflect.DeepEqual(entry, cached) {
			changed = true
		}
	}
	if len(cache.Files) != len(next.Files) {
		changed = true
	}
	if changed {
		s.storeCache(next)
	}
	merged := make(map[string]map[string]EvidenceRecord)
	for _, evidenceByFile := range liveEvidence {
		for email, events := range evidenceByFile {
			target := merged[email]
			if target == nil {
				target = make(map[string]EvidenceRecord)
				merged[email] = target
			}
			for identity, event := range events {
				existing, ok := target[identity]
				newTime, _ := parseUTC(event.ObservedAt)
				oldTime, _ := parseUTC(existing.ObservedAt)
				if !ok || newTime.After(oldTime) {
					target[identity] = event
				}
			}
		}
	}
	limits := make(map[string]map[string]LimitRecord)
	for email, events := range merged {
		for _, event := range events {
			if event.State == "limited" && event.Limit != nil {
				if limits[email] == nil {
					limits[email] = make(map[string]LimitRecord)
				}
				limits[email][event.Key] = *event.Limit
			}
		}
	}
	return limits, merged, nil
}

type modelContext struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Family string `json:"family"`
}
type pendingRequest struct {
	Email    string       `json:"email"`
	Model    modelContext `json:"model"`
	SentAt   time.Time    `json:"sent_at"`
	Response bool         `json:"response,omitempty"`
	Failed   bool         `json:"failed,omitempty"`
}

var (
	emailLogPattern      = regexp.MustCompile(`(?i)applyAuthResult:\s*email=([^\s,]+)`)
	errorLogPattern      = regexp.MustCompile(`(?i)(?:RESOURCE_EXHAUSTED|ResourceExhausted|HTTP\s+429|code\s+429).*?(?:resets?\s+(?:in|after)|try\s+again\s+in|retry\s+after)\s+((?:\d+\s*[dhms]\s*)+)`)
	resetsInPattern      = regexp.MustCompile(`(?i)(?:resets?\s+(?:in|after)|try\s+again\s+in|retry\s+after)\s+((?:\d+\s*[dhms]\s*)+)`)
	sendLogPattern       = regexp.MustCompile(`(?i)Sending user message to conversation\s+([0-9a-f-]+)`)
	completeLogPattern   = regexp.MustCompile(`(?i)Stream completed for\s+([0-9a-f-]+)`)
	streamExitLogPattern = regexp.MustCompile(`(?i)Stream goroutine exited for\s+([0-9a-f-]+)`)
	resolvedPattern      = regexp.MustCompile(`(?i)\bresolving model\s+(.+?)\s*$`)
	labelPattern         = regexp.MustCompile(`(?i)\blabel\s*=\s*["']([^"']+)`)
	ideTimePattern       = regexp.MustCompile(`(\d{4})-(\d{2})-(\d{2})\s+(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?`)
	glogLineTimePattern  = regexp.MustCompile(`^\s*[IWEF](\d{2})(\d{2})\s+(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?`)
	glogTimePattern      = regexp.MustCompile(`\b[IWEF](\d{2})(\d{2})\s+(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?`)
)

func quotaKey(label string) string {
	lower := strings.ToLower(label)
	var b strings.Builder
	dash := false
	for _, r := range lower {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			dash = false
		} else if b.Len() > 0 && !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.Trim(b.String(), "-")
}
func modelIdentity(label string) string { return strings.TrimSuffix(quotaKey(label), "-thinking") }
func modelFamily(label string) string {
	lower := strings.ToLower(label)
	if wordPresent(lower, "argon") {
		return "argon"
	}
	for _, word := range []string{"gemini", "flash", "neon", "hydrogen", "carbon"} {
		if wordPresent(lower, word) {
			return "gemini"
		}
	}
	for _, word := range []string{"claude", "anthropic", "opus", "sonnet", "haiku"} {
		if wordPresent(lower, word) {
			return "claude"
		}
	}
	for _, word := range []string{"gpt", "openai"} {
		if wordPresent(lower, word) {
			return "gpt"
		}
	}
	return ""
}

var wordRegexCache sync.Map

func wordPresent(value, word string) bool {
	if cached, ok := wordRegexCache.Load(word); ok {
		return cached.(*regexp.Regexp).MatchString(value)
	}
	re := regexp.MustCompile(`\b` + regexp.QuoteMeta(word) + `\b`)
	wordRegexCache.Store(word, re)
	return re.MatchString(value)
}
func detectModel(pattern *regexp.Regexp, line string) (modelContext, bool) {
	match := pattern.FindStringSubmatch(line)
	if match == nil {
		return modelContext{}, false
	}
	label := cleanText(match[1])
	family := modelFamily(label)
	if family == "" {
		return modelContext{}, false
	}
	return modelContext{quotaKey(label), label, family}, true
}

func containsASCIIFold(value, lowerNeedle string) bool {
	if len(lowerNeedle) == 0 || len(value) < len(lowerNeedle) {
		return len(lowerNeedle) == 0
	}
	first := lowerNeedle[0]
	for start := 0; start <= len(value)-len(lowerNeedle); start++ {
		candidate := value[start]
		if candidate >= 'A' && candidate <= 'Z' {
			candidate += 'a' - 'A'
		}
		if candidate != first {
			continue
		}
		matched := true
		for offset := 1; offset < len(lowerNeedle); offset++ {
			candidate = value[start+offset]
			if candidate >= 'A' && candidate <= 'Z' {
				candidate += 'a' - 'A'
			}
			if candidate != lowerNeedle[offset] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// inferExhaustedModelFromLine derives quota family/model context directly from
// modern agy 429 error wording when model labels are absent or shared (e.g.
// Orchestrator (Neon) hitting Third-party quota reached).
func inferExhaustedModelFromLine(line string, fallback modelContext) modelContext {
	if containsASCIIFold(line, "third-party quota") || containsASCIIFold(line, "3p quota") {
		if fallback.Family == "claude" || fallback.Family == "gpt" {
			return fallback
		}
		return modelContext{Key: "third-party", Label: "Claude/GPT (Third-Party)", Family: "claude"}
	}
	if fallback.Family != "" {
		return fallback
	}
	if containsASCIIFold(line, "individual quota") || containsASCIIFold(line, "resource_exhausted") || containsASCIIFold(line, "resourceexhausted") || containsASCIIFold(line, "quota reached") || containsASCIIFold(line, "http 429") || containsASCIIFold(line, "code 429") {
		label := fallback.Label
		if strings.TrimSpace(label) == "" {
			label = "Gemini"
		}
		return modelContext{Key: "gemini", Label: label, Family: "gemini"}
	}
	return fallback
}

func bytesContainsASCIIFold(value []byte, lowerNeedle string) bool {
	n := len(lowerNeedle)
	if n == 0 || len(value) < n {
		return n == 0
	}
	first := lowerNeedle[0]
	upper := first
	if first >= 'a' && first <= 'z' {
		upper = first - ('a' - 'A')
	}
	limit := len(value) - n
	for start := 0; start <= limit; start++ {
		c := value[start]
		if c != first && c != upper {
			continue
		}
		matched := true
		for offset := 1; offset < n; offset++ {
			b := value[start+offset]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if b != lowerNeedle[offset] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func readLogLineRaw(reader *bufio.Reader) (line []byte, endsWithNL bool, err error) {
	chunk, readErr := reader.ReadSlice('\n')
	if !errors.Is(readErr, bufio.ErrBufferFull) {
		return chunk, len(chunk) > 0 && chunk[len(chunk)-1] == '\n', readErr
	}
	buf := append([]byte(nil), chunk...)
	for errors.Is(readErr, bufio.ErrBufferFull) {
		chunk, readErr = reader.ReadSlice('\n')
		buf = append(buf, chunk...)
	}
	return buf, len(buf) > 0 && buf[len(buf)-1] == '\n', readErr
}

func snapshotLogCacheEntry(info os.FileInfo, scannedOffset int64, currentEmail string, current modelContext, pendingResolved string, labels map[string]modelContext, pending map[string]*pendingRequest, evidence map[string]map[string]EvidenceRecord) logFileCache {
	var curPtr *modelContext
	if current.Key != "" || current.Label != "" || current.Family != "" {
		c := current
		curPtr = &c
	}
	var pendingCopy map[string]pendingRequest
	if len(pending) > 0 {
		pendingCopy = make(map[string]pendingRequest, len(pending))
		for id, req := range pending {
			if req != nil {
				pendingCopy[id] = *req
			}
		}
	}
	return logFileCache{
		MtimeNS:         info.ModTime().UnixNano(),
		Size:            info.Size(),
		ScannedOffset:   scannedOffset,
		CurrentEmail:    currentEmail,
		CurrentModel:    curPtr,
		PendingResolved: pendingResolved,
		Labels:          maps.Clone(labels),
		Pending:         pendingCopy,
		Evidence:        cloneEvidenceMap(evidence),
	}
}

func scanLogFile(path string, info os.FileInfo) (map[string]map[string]EvidenceRecord, error) {
	_, evidence, err := scanLogFileIncremental(path, info, nil)
	return evidence, err
}

func scanLogFileIncremental(path string, info os.FileInfo, prev *logFileCache) (logFileCache, map[string]map[string]EvidenceRecord, error) {
	file, err := os.Open(path)
	if err != nil {
		return logFileCache{}, nil, err
	}
	defer func() { _ = file.Close() }()

	size := info.Size()
	incremental := prev != nil && prev.ScannedOffset > 0 && size >= prev.ScannedOffset && size-prev.ScannedOffset <= logScanBytes

	var (
		startOffset     int64
		currentEmail    string
		current         modelContext
		pendingResolved string
		evidence        map[string]map[string]EvidenceRecord
		labels          map[string]modelContext
		pending         map[string]*pendingRequest
	)
	if incremental {
		startOffset = prev.ScannedOffset
		currentEmail = prev.CurrentEmail
		if prev.CurrentModel != nil {
			current = *prev.CurrentModel
		}
		pendingResolved = prev.PendingResolved
		evidence = cloneEvidenceMap(prev.Evidence)
		if len(prev.Labels) > 0 {
			labels = maps.Clone(prev.Labels)
		} else {
			labels = make(map[string]modelContext)
		}
		pending = make(map[string]*pendingRequest, len(prev.Pending))
		for id, req := range prev.Pending {
			reqCopy := req
			pending[id] = &reqCopy
		}
	} else {
		startOffset = max(int64(0), size-logScanBytes)
		if startOffset > 0 {
			hdr := make([]byte, 32*1024)
			if n, _ := file.Read(hdr); n > 0 && bytesContainsASCIIFold(hdr[:n], "applyauthresult:") {
				for _, hline := range strings.Split(string(hdr[:n]), "\n") {
					if containsASCIIFold(hline, "applyauthresult:") {
						if match := emailLogPattern.FindStringSubmatch(hline); match != nil {
							currentEmail = normalizeEmail(match[1])
						}
					}
				}
			}
		}
		evidence = make(map[string]map[string]EvidenceRecord)
		labels = make(map[string]modelContext)
		pending = make(map[string]*pendingRequest)
	}

	if _, err := file.Seek(startOffset, io.SeekStart); err != nil {
		return logFileCache{}, nil, err
	}
	reader := bufio.NewReaderSize(io.LimitReader(file, size-startOffset), 128*1024)
	if !incremental && startOffset > 0 {
		partial, _, _ := readLogLineRaw(reader)
		startOffset += int64(len(partial))
	}

	record := func(email string, model modelContext, state string, observed time.Time, limit *LimitRecord) {
		identity := modelIdentity(model.Label)
		if evidence[email] == nil {
			evidence[email] = make(map[string]EvidenceRecord)
		}
		existing, ok := evidence[email][identity]
		old, _ := parseUTC(existing.ObservedAt)
		if ok && observed.Before(old) {
			return
		}
		evidence[email][identity] = EvidenceRecord{State: state, ObservedAt: isoTime(observed), Model: model.Label, Family: model.Family, Key: model.Key, Limit: limit}
	}

	pos := startOffset
	scannedOffset := startOffset
	var persisted *logFileCache

	for {
		rawLine, endsWithNL, readErr := readLogLineRaw(reader)
		if len(rawLine) > 0 {
			if !endsWithNL && persisted == nil {
				// Save checkpoint state up to the last complete newline so an
				// incomplete trailing line flushed mid-write is re-parsed next scan.
				snap := snapshotLogCacheEntry(info, scannedOffset, currentEmail, current, pendingResolved, labels, pending, evidence)
				persisted = &snap
			}
			hasEmail := bytesContainsASCIIFold(rawLine, "applyauthresult:")
			hasResolved := bytesContainsASCIIFold(rawLine, "resolving model")
			hasLabel := bytes.IndexByte(rawLine, '=') >= 0 && bytesContainsASCIIFold(rawLine, "label")
			hasSend := bytesContainsASCIIFold(rawLine, "sending user message to conversation")
			hasResponse := bytes.Contains(rawLine, []byte("streamGenerateContent")) && bytes.Contains(rawLine, []byte("ResponseID:"))
			hasResetHint := bytesContainsASCIIFold(rawLine, "reset") || bytesContainsASCIIFold(rawLine, "retry after") || bytesContainsASCIIFold(rawLine, "try again in")
			hasError := hasResetHint && (bytesContainsASCIIFold(rawLine, "resource_exhausted") || bytesContainsASCIIFold(rawLine, "resourceexhausted") || bytesContainsASCIIFold(rawLine, "http 429") || bytesContainsASCIIFold(rawLine, "code 429") || bytesContainsASCIIFold(rawLine, "quota") || bytesContainsASCIIFold(rawLine, "usage limit reached"))
			hasComplete := bytesContainsASCIIFold(rawLine, "stream completed for")
			hasExit := bytesContainsASCIIFold(rawLine, "stream goroutine exited for")
			if hasEmail || hasResolved || hasLabel || hasSend || hasResponse || hasError || hasComplete || hasExit {
				line := string(rawLine)
				if hasEmail {
					if match := emailLogPattern.FindStringSubmatch(line); match != nil {
						nextEmail := normalizeEmail(match[1])
						if nextEmail != currentEmail {
							for id, req := range pending {
								if req == nil || !strings.EqualFold(req.Email, nextEmail) {
									delete(pending, id)
								}
							}
						}
						currentEmail = nextEmail
						current = modelContext{}
						pendingResolved = ""
					}
				}
				if hasResolved {
					if resolved, ok := detectModel(resolvedPattern, line); ok {
						pendingResolved = resolved.Key
						if known, found := labels[resolved.Key]; found {
							current = known
						} else {
							current = resolved
						}
					}
				}
				if hasLabel {
					if labeled, ok := detectModel(labelPattern, line); ok {
						key := labeled.Key
						if pendingResolved != "" && current.Family == labeled.Family {
							key = pendingResolved
						}
						labeled.Key = key
						current = labeled
						labels[key] = labeled
						pendingResolved = ""
					}
				}
				if hasSend && currentEmail != "" && current.Family != "" {
					if match := sendLogPattern.FindStringSubmatch(line); match != nil {
						if sent, ok := parseLogTimestamp(line, info.ModTime()); ok {
							pending[match[1]] = &pendingRequest{Email: currentEmail, Model: current, SentAt: sent}
						}
					}
				}
				var latest *pendingRequest
				if len(pending) > 0 && (hasResponse || hasError) {
					latest = latestPending(pending, currentEmail)
				}
				if latest != nil && hasResponse {
					latest.Response = true
				}
				if hasError && isLogScannerErrorLine(line) {
					match := errorLogPattern.FindStringSubmatch(line)
					if match == nil {
						match = resetsInPattern.FindStringSubmatch(line)
					}
					if match != nil {
						if latest != nil {
							latest.Failed = true
						}
						email, model := currentEmail, current
						if latest != nil {
							email, model = latest.Email, latest.Model
						}
						model = inferExhaustedModelFromLine(line, model)
						duration, okDuration := parseDuration(match[1])
						observed, okTime := parseLogTimestamp(line, info.ModTime())
						if email != "" && model.Family != "" && okDuration && duration > longQuotaResetThreshold && okTime && !containsASCIIFold(line, "model_capacity_exhausted") {
							reset := observed.Add(duration)
							now := time.Now()
							if reset.After(now) && reset.Sub(now) <= maxLimitDuration {
								limit := &LimitRecord{Model: model.Label, Family: model.Family, ResetAt: isoTime(reset), ObservedAt: isoTime(observed), Source: "log", SourceFile: filepath.Base(path)}
								record(email, model, "limited", observed, limit)
							}
						}
					}
				}
				if hasComplete {
					if match := completeLogPattern.FindStringSubmatch(line); match != nil {
						request := pending[match[1]]
						delete(pending, match[1])
						completed, ok := parseLogTimestamp(line, info.ModTime())
						if request != nil && request.Response && !request.Failed && ok {
							record(request.Email, request.Model, "available", completed, nil)
						}
					}
				}
				if hasExit {
					if match := streamExitLogPattern.FindStringSubmatch(line); match != nil {
						request := pending[match[1]]
						delete(pending, match[1])
						if request != nil && request.Response && !request.Failed {
							// agy 1.5.26 may emit "Stream goroutine exited" just before
							// "Stream completed"; record available evidence before clearing pending.
							if completed, ok := parseLogTimestamp(line, info.ModTime()); ok {
								record(request.Email, request.Model, "available", completed, nil)
							}
						}
					}
				}
			}
			pos += int64(len(rawLine))
			if endsWithNL {
				scannedOffset = pos
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			if persisted != nil {
				return *persisted, evidence, readErr
			}
			return snapshotLogCacheEntry(info, scannedOffset, currentEmail, current, pendingResolved, labels, pending, evidence), evidence, readErr
		}
	}
	if persisted != nil {
		return *persisted, evidence, nil
	}
	entry := snapshotLogCacheEntry(info, scannedOffset, currentEmail, current, pendingResolved, labels, pending, evidence)
	return entry, entry.Evidence, nil
}

func latestPending(pending map[string]*pendingRequest, email string) *pendingRequest {
	var latest *pendingRequest
	for _, request := range pending {
		if request == nil {
			continue
		}
		if email != "" && !strings.EqualFold(request.Email, email) {
			continue
		}
		if latest == nil || request.SentAt.After(latest.SentAt) {
			latest = request
		}
	}
	return latest
}

func parseFracNsec(frac string) int {
	if frac == "" {
		return 0
	}
	if len(frac) > 9 {
		frac = frac[:9]
	}
	for len(frac) < 9 {
		frac += "0"
	}
	v, _ := strconv.Atoi(frac)
	return v
}

func parseGlogMatchTimestamp(match []string, reference time.Time) (time.Time, bool) {
	if len(match) < 6 {
		return time.Time{}, false
	}
	var month, day, hour, minute, second int
	_, err := fmt.Sscanf(strings.Join(match[1:6], " "), "%d %d %d %d %d", &month, &day, &hour, &minute, &second)
	if err != nil {
		return time.Time{}, false
	}
	nsec := 0
	if len(match) > 6 {
		nsec = parseFracNsec(match[6])
	}
	ref := reference.In(time.Local)
	var candidates []time.Time
	for _, year := range []int{ref.Year() - 1, ref.Year(), ref.Year() + 1} {
		candidate := time.Date(year, time.Month(month), day, hour, minute, second, nsec, time.Local)
		if int(candidate.Month()) == month && candidate.Day() == day {
			candidates = append(candidates, candidate)
		}
	}
	if len(candidates) == 0 {
		return time.Time{}, false
	}
	sort.Slice(candidates, func(i, j int) bool { return absDuration(candidates[i].Sub(ref)) < absDuration(candidates[j].Sub(ref)) })
	return candidates[0].UTC(), true
}

func parseLogTimestamp(line string, reference time.Time) (time.Time, bool) {
	if match := glogLineTimePattern.FindStringSubmatch(line); match != nil {
		if ts, ok := parseGlogMatchTimestamp(match, reference); ok {
			return ts, true
		}
	}
	if match := ideTimePattern.FindStringSubmatch(line); match != nil {
		value := fmt.Sprintf("%s-%s-%s %s:%s:%s", match[1], match[2], match[3], match[4], match[5], match[6])
		if parsed, err := time.ParseInLocation("2006-01-02 15:04:05", value, time.Local); err == nil {
			if len(match) > 7 && match[7] != "" {
				parsed = parsed.Add(time.Duration(parseFracNsec(match[7])))
			}
			return parsed.UTC(), true
		}
	}
	return parseGlogMatchTimestamp(glogTimePattern.FindStringSubmatch(line), reference)
}
func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}
