package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTranscriptFixture(t *testing.T, home, convID, name string, lines []string) {
	t.Helper()
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadTranscriptCheckpointsParsesRealShape(t *testing.T) {
	home, convID := t.TempDir(), "conv-1"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":0,"created_at":"2026-11-30T10:00:00Z","content":"hi"}`,
		`{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","step_index":4,"created_at":"2026-11-30T10:05:07Z","content":"# Resuming from a compaction"}`,
		`not json`,
		`{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","step_index":9,"created_at":"2026-11-30T10:20:00Z","content":"second"}`,
	})
	cps, err := readTranscriptCheckpoints(home, convID)
	if err != nil {
		t.Fatal(err)
	}
	if len(cps) != 2 {
		t.Fatalf("got %d checkpoints, want 2", len(cps))
	}
	want := time.Date(2026, 11, 30, 10, 5, 7, 0, time.UTC)
	if cps[0].StepIndex != 4 || !cps[0].CreatedAt.Equal(want) || cps[0].Status != "DONE" {
		t.Fatalf("first checkpoint = %+v", cps[0])
	}
}

func TestReadTranscriptCheckpointsFallsBackToCompactTranscript(t *testing.T) {
	home, convID := t.TempDir(), "conv-2"
	writeTranscriptFixture(t, home, convID, "transcript.jsonl", []string{
		`{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","step_index":3,"created_at":"2026-11-30T10:00:00Z"}`,
	})
	cps, err := readTranscriptCheckpoints(home, convID)
	if err != nil || len(cps) != 1 {
		t.Fatalf("cps=%v err=%v", cps, err)
	}
	if _, err := readTranscriptCheckpoints(home, "missing"); err == nil {
		t.Fatal("missing transcript must report an error")
	}
}

// "Compact done" means a CHECKPOINT that did not exist when /compact was
// sent. Stream completion alone, or an old checkpoint, does not count.
func TestNewCheckpointSince(t *testing.T) {
	sent := time.Date(2026, 11, 30, 10, 10, 0, 700e6, time.UTC)
	old := transcriptCheckpoint{StepIndex: 4, CreatedAt: time.Date(2026, 11, 30, 10, 5, 0, 0, time.UTC), Status: "DONE"}
	sameSecond := transcriptCheckpoint{StepIndex: 8, CreatedAt: time.Date(2026, 11, 30, 10, 10, 0, 0, time.UTC), Status: "DONE"}
	later := transcriptCheckpoint{StepIndex: 9, CreatedAt: time.Date(2026, 11, 30, 10, 11, 0, 0, time.UTC), Status: "DONE"}
	running := transcriptCheckpoint{StepIndex: 9, CreatedAt: later.CreatedAt, Status: "RUNNING"}

	cases := []struct {
		name     string
		cps      []transcriptCheckpoint
		baseline int
		want     bool
	}{
		{"nothing new", []transcriptCheckpoint{old}, 1, false},
		{"old checkpoint, empty baseline", []transcriptCheckpoint{old}, 0, false},
		{"new checkpoint", []transcriptCheckpoint{old, later}, 1, true},
		{"created_at truncated to the send second", []transcriptCheckpoint{old, sameSecond}, 1, true},
		{"new but not done", []transcriptCheckpoint{old, running}, 1, false},
		{"baseline already includes it", []transcriptCheckpoint{old, later}, 2, false},
	}
	for _, tc := range cases {
		got, ok := newCheckpointSince(tc.cps, tc.baseline, sent)
		if ok != tc.want {
			t.Fatalf("%s: ok=%v want %v", tc.name, ok, tc.want)
		}
		if ok && got.StepIndex != tc.cps[len(tc.cps)-1].StepIndex {
			t.Fatalf("%s: returned %+v", tc.name, got)
		}
	}
}

// Steps and plans written before a compaction describe the old context. The
// checkpoint summary replaces them, so the brief must not carry them forward
// as live work. Steps written after the checkpoint still count.
func TestCleanHandoffBriefDropsStepsAndPlanFromBeforeCheckpoint(t *testing.T) {
	home, convID := t.TempDir(), "conv-steps"
	stale := `{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"in_progress","title":"Stale pre-compact step"}]}},{"name":"exit_plan_mode","args":{"plan":"Stale pre-compact plan"}}]}`
	checkpoint := `{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","content":"# Resuming from a compaction\n\n## Next Steps\n- Continue the parser."}`
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{stale, checkpoint})

	got, err := buildCleanHandoffBrief(home, convID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.StepCount != 0 || got.ActiveStepCount != 0 {
		t.Fatalf("pre-checkpoint steps leaked: steps=%d active=%d", got.StepCount, got.ActiveStepCount)
	}
	for _, stale := range []string{"Stale pre-compact step", "Stale pre-compact plan"} {
		if strings.Contains(got.Markdown, stale) {
			t.Fatalf("brief still carries %q:\n%s", stale, got.Markdown)
		}
	}

	fresh := `{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"in_progress","title":"Fresh step"}]}}]}`
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{stale, checkpoint, fresh})
	got, err = buildCleanHandoffBrief(home, convID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.StepCount != 1 || !strings.Contains(got.Markdown, "Fresh step") {
		t.Fatalf("post-checkpoint steps dropped: steps=%d\n%s", got.StepCount, got.Markdown)
	}
}

func TestTranscriptTokenReaderIncrementalAndTruncationAndRotation(t *testing.T) {
	home, convID := t.TempDir(), "conv-inc-tokens"
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	fullPath := filepath.Join(dir, "transcript_full.jsonl")
	turn1 := `{"type":"PLANNER_RESPONSE","status":"DONE","step_index":1,"input_tokens":40000,"cache_read_tokens":15000,"output_tokens":500}` + "\n"
	if err := os.WriteFile(fullPath, []byte(turn1), 0o600); err != nil {
		t.Fatal(err)
	}

	reader := newTranscriptTokenReader()

	// 1. Initial read scans from byte 0.
	got, ok := reader.Read(home, convID)
	if !ok || got != 55500 {
		t.Fatalf("initial Read = (%d, %v), want (55500, true)", got, ok)
	}
	if reader.lastReadBytes != int64(len(turn1)) {
		t.Fatalf("initial lastReadBytes = %d, want %d", reader.lastReadBytes, len(turn1))
	}

	// 2. Unchanged file returns cached token count with 0 bytes read.
	got, ok = reader.Read(home, convID)
	if !ok || got != 55500 {
		t.Fatalf("unchanged Read = (%d, %v), want (55500, true)", got, ok)
	}
	if reader.lastReadBytes != 0 {
		t.Fatalf("unchanged file read %d bytes, want 0", reader.lastReadBytes)
	}

	// 3. Appending a new turn reads ONLY the newly appended bytes.
	turn2 := `{"type":"PLANNER_RESPONSE","status":"DONE","step_index":2,"input_tokens":60000,"cache_read_tokens":20000,"output_tokens":400}` + "\n"
	f, err := os.OpenFile(fullPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, writeErr := f.WriteString(turn2); writeErr != nil {
		_ = f.Close()
		t.Fatal(writeErr)
	}
	_ = f.Close()

	got, ok = reader.Read(home, convID)
	if !ok || got != 80400 {
		t.Fatalf("incremental Read = (%d, %v), want (80400, true)", got, ok)
	}
	if reader.lastReadBytes != int64(len(turn2)) {
		t.Fatalf("incremental lastReadBytes = %d, want %d (only appended delta)", reader.lastReadBytes, len(turn2))
	}

	// 4. Partial trailing JSON line (mid-write without newline) preserves latest
	// complete token count and does not advance offset past the partial line.
	partA := `{"type":"PLANNER_RESPONSE","status":"DONE","step_index":3,"input_tokens":90000,`
	partB := `"cache_read_tokens":10000,"output_tokens":100}` + "\n"
	f, err = os.OpenFile(fullPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(partA)
	_ = f.Close()

	got, ok = reader.Read(home, convID)
	if !ok || got != 80400 {
		t.Fatalf("partial-line Read = (%d, %v), want (80400, true)", got, ok)
	}

	f, err = os.OpenFile(fullPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(partB)
	_ = f.Close()

	got, ok = reader.Read(home, convID)
	if !ok || got != 100100 {
		t.Fatalf("completed-partial Read = (%d, %v), want (100100, true)", got, ok)
	}

	// 5. Truncation to a smaller file resets offset to byte 0 and reflects new count.
	smaller := `{"type":"PLANNER_RESPONSE","input_tokens":12000,"cache_read_tokens":3000,"output_tokens":100}` + "\n"
	if err := os.WriteFile(fullPath, []byte(smaller), 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok = reader.Read(home, convID)
	if !ok || got != 15100 {
		t.Fatalf("truncated Read = (%d, %v), want (15100, true)", got, ok)
	}

	// 6. Rotation (atomic rename with a larger file on a new inode) resets
	// cleanly instead of seeking into the middle of the new file.
	rotated := `{"type":"PLANNER_RESPONSE","input_tokens":21000,"cache_read_tokens":4000,"output_tokens":200}` + "\n" +
		`{"type":"USER_INPUT","content":"` + strings.Repeat("x", 300) + `"}` + "\n"
	tmpRotated := fullPath + ".rot"
	if err := os.WriteFile(tmpRotated, []byte(rotated), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpRotated, fullPath); err != nil {
		t.Fatal(err)
	}
	got, ok = reader.Read(home, convID)
	if !ok || got != 25200 {
		t.Fatalf("rotated Read = (%d, %v), want (25200, true)", got, ok)
	}

	// 7. Switching from transcript.jsonl to transcript_full.jsonl resets offset cleanly.
	conv2 := "conv-switch-path"
	writeTranscriptFixture(t, home, conv2, "transcript.jsonl", []string{
		`{"type":"PLANNER_RESPONSE","input_tokens":30000,"cache_read_tokens":5000,"output_tokens":100}`,
	})
	got, ok = reader.Read(home, conv2)
	if !ok || got != 35100 {
		t.Fatalf("compact-path Read = (%d, %v), want (35100, true)", got, ok)
	}
	writeTranscriptFixture(t, home, conv2, "transcript_full.jsonl", []string{
		`{"type":"PLANNER_RESPONSE","input_tokens":70000,"cache_read_tokens":1000,"output_tokens":200}`,
	})
	got, ok = reader.Read(home, conv2)
	if !ok || got != 71200 {
		t.Fatalf("full-path switch Read = (%d, %v), want (71200, true)", got, ok)
	}
}

func TestTranscriptTokenReaderResetsOnDoneCheckpoint(t *testing.T) {
	home, convID := t.TempDir(), "conv-cp-reset"
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	fullPath := filepath.Join(dir, "transcript_full.jsonl")
	preTurn := `{"type":"PLANNER_RESPONSE","status":"DONE","step_index":10,"input_tokens":140000,"cache_read_tokens":30000,"output_tokens":500}` + "\n"
	if err := os.WriteFile(fullPath, []byte(preTurn), 0o600); err != nil {
		t.Fatal(err)
	}

	reader := newTranscriptTokenReader()
	if got, ok := reader.Read(home, convID); !ok || got != 170500 {
		t.Fatalf("pre-compact Read = (%d, %v), want (170500, true)", got, ok)
	}

	// RUNNING checkpoint must NOT clear tokens yet.
	runningCP := `{"type":"CHECKPOINT","source":"SYSTEM","status":"RUNNING","step_index":11,"created_at":"2026-12-03T10:00:00Z","content":""}` + "\n"
	f, err := os.OpenFile(fullPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(runningCP)
	_ = f.Close()
	if got, ok := reader.Read(home, convID); !ok || got != 170500 {
		t.Fatalf("running checkpoint Read = (%d, %v), want (170500, true)", got, ok)
	}

	// DONE checkpoint resets stale pre-compact context size to (0, false).
	doneCP := `{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","step_index":11,"created_at":"2026-12-03T10:01:00Z","content":"# Resuming"}` + "\n"
	f, err = os.OpenFile(fullPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(doneCP)
	_ = f.Close()
	if got, ok := reader.Read(home, convID); ok || got != 0 {
		t.Fatalf("post-DONE-checkpoint incremental Read = (%d, %v), want (0, false)", got, ok)
	}

	// Fresh cold reader on the same file also reports (0, false).
	if got, ok := readTranscriptContextTokens(home, convID); ok || got != 0 {
		t.Fatalf("cold post-DONE-checkpoint Read = (%d, %v), want (0, false)", got, ok)
	}

	// Subsequent post-compact turn reports the new small context size.
	postTurn := `{"type":"PLANNER_RESPONSE","status":"DONE","step_index":12,"input_tokens":8000,"cache_read_tokens":2000,"output_tokens":300}` + "\n"
	f, err = os.OpenFile(fullPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(postTurn)
	_ = f.Close()
	if got, ok := reader.Read(home, convID); !ok || got != 10300 {
		t.Fatalf("post-compact turn Read = (%d, %v), want (10300, true)", got, ok)
	}

	// DONE checkpoint without explicit step_index also resets tokens.
	convNoStep := "conv-cp-nostep"
	writeTranscriptFixture(t, home, convNoStep, "transcript_full.jsonl", []string{
		`{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":160000,"cache_read_tokens":10000,"output_tokens":500}`,
		`{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","content":"# Compacted"}`,
	})
	if got, ok := readTranscriptContextTokens(home, convNoStep); ok || got != 0 {
		t.Fatalf("post-DONE-checkpoint (no step_index) Read = (%d, %v), want (0, false)", got, ok)
	}
}
