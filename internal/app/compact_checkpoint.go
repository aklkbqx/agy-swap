package app

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// transcriptCheckpoint is one CHECKPOINT entry agy writes after a compaction.
type transcriptCheckpoint struct {
	StepIndex int       `json:"step_index"`
	CreatedAt time.Time `json:"created_at"`
	Status    string    `json:"status"`
	Content   string    `json:"content"`
}

// conversationTranscriptPath returns transcript_full.jsonl for convID, or
// transcript.jsonl when the full transcript is missing.
func conversationTranscriptPath(home, convID string) string {
	logsDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "logs")
	full := filepath.Join(logsDir, "transcript_full.jsonl")
	if _, err := os.Stat(full); err == nil {
		return full
	}
	return filepath.Join(logsDir, "transcript.jsonl")
}

// readTranscriptCheckpoints lists every CHECKPOINT entry in transcript order.
// Lines that are not JSON, or too long to read, are skipped.
func readTranscriptCheckpoints(home, convID string) ([]transcriptCheckpoint, error) {
	if strings.TrimSpace(home) == "" || strings.TrimSpace(convID) == "" {
		return nil, errors.New("transcript needs a home and conversation id")
	}
	f, err := os.Open(conversationTranscriptPath(home, convID))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var out []transcriptCheckpoint
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, readErr := readTranscriptLine(reader, maxTranscriptLineBytes)
		if strings.Contains(line, "CHECKPOINT") {
			var entry struct {
				Type string `json:"type"`
				transcriptCheckpoint
			}
			if json.Unmarshal([]byte(strings.TrimSpace(line)), &entry) == nil && strings.EqualFold(entry.Type, "CHECKPOINT") {
				entry.Status = strings.ToUpper(strings.TrimSpace(entry.Status))
				out = append(out, entry.transcriptCheckpoint)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return out, nil
			}
			return out, readErr
		}
	}
}

// newCheckpointSince reports the newest finished checkpoint that appeared
// after /compact was sent: the count must exceed baseline (the count read
// just before sending) and created_at, which agy stores to the second, must
// not predate the send time's second.
func newCheckpointSince(cps []transcriptCheckpoint, baseline int, sentAt time.Time) (transcriptCheckpoint, bool) {
	if len(cps) <= baseline || len(cps) == 0 {
		return transcriptCheckpoint{}, false
	}
	last := cps[len(cps)-1]
	if last.Status != "DONE" || last.CreatedAt.Before(sentAt.Truncate(time.Second)) {
		return transcriptCheckpoint{}, false
	}
	return last, true
}

// transcriptTokenReader incrementally tracks a conversation transcript's latest
// context token count from its last complete-line byte offset, avoiding O(N)
// full-file rescans on every poll. Truncation, rotation, and path switches
// cleanly reset to byte 0.
type transcriptTokenReader struct {
	mu             sync.Mutex
	path           string
	lastFP         FileFingerprint
	lastInfo       os.FileInfo
	lastSize       int64
	lastModTime    time.Time
	offset         int64
	completeLatest int
	completeStep   int
	cachedLatest   int
	lastReadBytes  int64
}

func newTranscriptTokenReader() *transcriptTokenReader {
	return &transcriptTokenReader{}
}

func (r *transcriptTokenReader) reset() {
	r.path = ""
	r.lastFP = FileFingerprint{}
	r.lastInfo = nil
	r.lastSize = 0
	r.lastModTime = time.Time{}
	r.offset = 0
	r.completeLatest = 0
	r.completeStep = 0
	r.cachedLatest = 0
	r.lastReadBytes = 0
}

func parseTranscriptUsageTokens(line string) (int, bool) {
	tokens, _, ok := parseTranscriptUsageTokensWithStep(line)
	return tokens, ok
}

func parseTranscriptUsageTokensWithStep(line string) (tokens, stepIndex int, ok bool) {
	if !strings.Contains(line, "input_tokens") {
		return 0, 0, false
	}
	var usage struct {
		StepIndex int `json:"step_index"`
		Input     int `json:"input_tokens"`
		CacheRead int `json:"cache_read_tokens"`
		Output    int `json:"output_tokens"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(line)), &usage) == nil && usage.Input+usage.CacheRead > 0 {
		return usage.Input + usage.CacheRead + usage.Output, usage.StepIndex, true
	}
	return 0, 0, false
}

func parseDoneCheckpointStep(line string) (int, bool) {
	if !strings.Contains(line, "CHECKPOINT") {
		return 0, false
	}
	var entry struct {
		Type      string `json:"type"`
		Status    string `json:"status"`
		StepIndex int    `json:"step_index"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(line)), &entry) == nil &&
		strings.EqualFold(entry.Type, "CHECKPOINT") &&
		strings.EqualFold(strings.TrimSpace(entry.Status), "DONE") {
		return entry.StepIndex, true
	}
	return 0, false
}

func readTranscriptLineWithBytes(r *bufio.Reader, maxLen int) (line string, rawBytes int64, complete bool, err error) {
	var b strings.Builder
	tooLong := false
	for {
		frag, readErr := r.ReadSlice('\n')
		rawBytes += int64(len(frag))
		if len(frag) > 0 && frag[len(frag)-1] == '\n' {
			complete = true
		}
		if !tooLong {
			if b.Len()+len(frag) > maxLen {
				tooLong = true
				b.Reset()
			} else {
				b.Write(frag)
			}
		}
		if errors.Is(readErr, bufio.ErrBufferFull) {
			continue
		}
		if tooLong {
			return "", rawBytes, complete, readErr
		}
		return b.String(), rawBytes, complete, readErr
	}
}

func (r *transcriptTokenReader) Read(home, convID string) (int, bool) {
	if strings.TrimSpace(home) == "" || strings.TrimSpace(convID) == "" {
		return 0, false
	}
	return r.ReadTokens(conversationTranscriptPath(home, convID))
}

func (r *transcriptTokenReader) ReadForConversation(home, convID string) (int, bool) {
	return r.Read(home, convID)
}

func (r *transcriptTokenReader) ReadTokens(path string) (int, bool) {
	path = strings.TrimSpace(path)
	if path == "" {
		return 0, false
	}
	fp := StatFingerprint(path)

	r.mu.Lock()
	defer r.mu.Unlock()

	if !fp.Exists {
		r.reset()
		return 0, false
	}
	if r.path == path && r.lastFP.Exists && fp.Equal(r.lastFP) {
		r.lastReadBytes = 0
		return r.cachedLatest, r.cachedLatest > 0
	}

	f, err := os.Open(path)
	if err != nil {
		r.reset()
		return 0, false
	}
	defer func() { _ = f.Close() }()

	openInfo, statErr := f.Stat()
	if statErr != nil {
		r.reset()
		return 0, false
	}
	openFP := FileFingerprint{
		Exists:  true,
		ModNano: openInfo.ModTime().UnixNano(),
		Size:    openInfo.Size(),
		Ino:     fileInode(openInfo),
	}
	sameOpenFile := r.path == path &&
		((r.lastInfo != nil && os.SameFile(r.lastInfo, openInfo)) ||
			(r.lastFP.Exists && r.lastFP.Ino != 0 && openFP.Ino != 0 && r.lastFP.Ino == openFP.Ino))
	inPlaceSameSize := r.lastFP.Exists && openFP.Size == r.offset && openFP.ModNano != r.lastFP.ModNano

	startOffset, completeLatest, completeStep := int64(0), 0, 0
	if sameOpenFile && openInfo.Size() >= r.offset && !inPlaceSameSize {
		startOffset, completeLatest, completeStep = r.offset, r.completeLatest, r.completeStep
	} else {
		r.offset, r.completeLatest, r.completeStep = 0, 0, 0
	}

	nextOffset, newComplete, newCompleteStep, effectiveLatest, totalRead := scanTranscriptTokensFromWithStep(f, startOffset, completeLatest, completeStep)
	r.path = path
	r.lastFP = openFP
	r.lastInfo = openInfo
	r.lastSize = openInfo.Size()
	r.lastModTime = openInfo.ModTime()
	r.offset = nextOffset
	r.completeLatest = newComplete
	r.completeStep = newCompleteStep
	r.cachedLatest = effectiveLatest
	r.lastReadBytes = totalRead
	return effectiveLatest, effectiveLatest > 0
}

func scanTranscriptTokensFrom(f *os.File, startOffset int64, completeLatest int) (nextOffset int64, newComplete, effectiveLatest int, totalRead int64) {
	nextOffset, newComplete, _, effectiveLatest, totalRead = scanTranscriptTokensFromWithStep(f, startOffset, completeLatest, 0)
	return nextOffset, newComplete, effectiveLatest, totalRead
}

func scanTranscriptTokensFromWithStep(f *os.File, startOffset int64, completeLatest, completeStep int) (nextOffset int64, newComplete, newCompleteStep, effectiveLatest int, totalRead int64) {
	if startOffset > 0 {
		if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
			startOffset, completeLatest, completeStep = 0, 0, 0
			_, _ = f.Seek(0, io.SeekStart)
		}
	}
	nextOffset = startOffset
	newComplete = completeLatest
	newCompleteStep = completeStep
	effectiveLatest = completeLatest
	effectiveStep := completeStep
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, rawBytes, complete, readErr := readTranscriptLineWithBytes(reader, maxTranscriptLineBytes)
		totalRead += rawBytes
		if complete {
			if cpStep, isCP := parseDoneCheckpointStep(line); isCP {
				if cpStep == 0 || newCompleteStep == 0 || cpStep >= newCompleteStep {
					newComplete = 0
					effectiveLatest = 0
					newCompleteStep = cpStep
					effectiveStep = cpStep
				}
			} else if tokens, step, ok := parseTranscriptUsageTokensWithStep(line); ok {
				newComplete = tokens
				effectiveLatest = tokens
				newCompleteStep = step
				effectiveStep = step
			}
			nextOffset += rawBytes
		} else if rawBytes > 0 {
			if cpStep, isCP := parseDoneCheckpointStep(line); isCP {
				if cpStep == 0 || effectiveStep == 0 || cpStep >= effectiveStep {
					effectiveLatest = 0
					effectiveStep = cpStep
				}
			} else if tokens, step, ok := parseTranscriptUsageTokensWithStep(line); ok {
				effectiveLatest = tokens
				effectiveStep = step
			}
		}
		if readErr != nil {
			break
		}
	}
	return nextOffset, newComplete, newCompleteStep, effectiveLatest, totalRead
}

// readTranscriptContextTokens estimates the conversation's current context
// size from the newest model turn: its prompt (fresh plus cached input) and
// the output it added.
func readTranscriptContextTokens(home, convID string) (int, bool) {
	return newTranscriptTokenReader().Read(home, convID)
}
