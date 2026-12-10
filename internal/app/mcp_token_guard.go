package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const (
	maxMCPOAuthTokenBytes      = 1024 * 1024 // 1 MiB hard cap
	maxMCPGuardStateBytes      = 4096
	defaultMCPMissingRestatDur = 300 * time.Millisecond
)

var (
	mcpGuardMissingRestatDelay = defaultMCPMissingRestatDur
	mcpGuardBeforeDebounceHook func()
	mcpGuardNowFunc            = time.Now
)

// MCPGuardAction describes the action taken by SnapshotOrRestoreMCPOAuthTokens.
type MCPGuardAction string

const (
	MCPGuardNoop         MCPGuardAction = "noop"
	MCPGuardSnapshotted  MCPGuardAction = "snapshotted"
	MCPGuardUnchanged    MCPGuardAction = "unchanged"
	MCPGuardRestored     MCPGuardAction = "restored"
	MCPGuardPrunedStale  MCPGuardAction = "pruned_stale_backup"
	MCPGuardCorruptNoLKG MCPGuardAction = "corrupt_no_backup"
	MCPGuardSkipped      MCPGuardAction = "skipped"
)

// MCPGuardResult summarizes a blind MCP OAuth guard run with byte and entry
// counts only (never token contents or JSON keys).
type MCPGuardResult struct {
	Action        MCPGuardAction `json:"action"`
	LiveBytes     int            `json:"live_bytes"`
	BackupBytes   int            `json:"backup_bytes"`
	LiveEntries   int            `json:"live_entries,omitempty"`
	BackupEntries int            `json:"backup_entries,omitempty"`
	Reason        string         `json:"reason,omitempty"`
}

// MCPOAuthHealthReport is a strictly read-only integrity assessment for doctor.
type MCPOAuthHealthReport struct {
	Status        string `json:"status"` // ok, warning, error
	Message       string `json:"message"`
	LiveState     string `json:"live_state"`
	LiveBytes     int    `json:"live_bytes"`
	LiveEntries   int    `json:"live_entries,omitempty"`
	BackupState   string `json:"backup_state"`
	BackupBytes   int    `json:"backup_bytes"`
	BackupEntries int    `json:"backup_entries,omitempty"`
}

type mcpFileKind string

const (
	mcpFileValid       mcpFileKind = "valid"
	mcpFileMissing     mcpFileKind = "missing"
	mcpFileEmpty       mcpFileKind = "empty"
	mcpFileEmptyObject mcpFileKind = "empty_object"
	mcpFileCorrupt     mcpFileKind = "corrupt"
	mcpFileSymlink     mcpFileKind = "symlink"
	mcpFileOversized   mcpFileKind = "oversized"
	mcpFileInvalid     mcpFileKind = "invalid"
	mcpFileError       mcpFileKind = "unreadable"
)

type mcpGuardState struct {
	LastRestoredSHA256 string `json:"last_restored_sha256,omitempty"`
	LastRestoredAt     string `json:"last_restored_at,omitempty"`
	LastEntryDropAt    string `json:"last_entry_drop_at,omitempty"`
	LastEntryDropPrev  int    `json:"last_entry_drop_prev,omitempty"`
	LastEntryDropCur   int    `json:"last_entry_drop_cur,omitempty"`
}

func removeRegularFileIfExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false
	}
	return os.Remove(path) == nil
}

// removeCheckedRegularBackup safely removes a regular non-symlink backup file.
// Returns (false, "", nil) if already absent, or a skip reason and error if
// removal failed or the path was non-regular/symlinked.
func removeCheckedRegularBackup(backupPath string) (bool, string, error) {
	info, statErr := os.Lstat(backupPath)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return false, "", nil
		}
		return false, "backup_stat_error", statErr
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, "backup_" + string(mcpFileSymlink), errors.New("refusing symlinked MCP OAuth backup file")
	}
	if !info.Mode().IsRegular() {
		return false, "backup_" + string(mcpFileInvalid), errors.New("refusing non-regular MCP OAuth backup file")
	}
	if err := os.Remove(backupPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, "backup_remove_error", err
	}
	return true, "", nil
}

func readMCPGuardState(path string) mcpGuardState {
	if path == "" {
		return mcpGuardState{}
	}
	lstatInfo, err := os.Lstat(path)
	if err != nil || lstatInfo.Mode()&os.ModeSymlink != 0 || !lstatInfo.Mode().IsRegular() || lstatInfo.Size() > maxMCPGuardStateBytes {
		return mcpGuardState{}
	}
	f, err := os.Open(path)
	if err != nil {
		return mcpGuardState{}
	}
	defer func() { _ = f.Close() }()
	fstatInfo, err := f.Stat()
	if err != nil || !fstatInfo.Mode().IsRegular() || !os.SameFile(lstatInfo, fstatInfo) {
		return mcpGuardState{}
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxMCPGuardStateBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maxMCPGuardStateBytes {
		return mcpGuardState{}
	}
	var st mcpGuardState
	if json.Unmarshal(raw, &st) != nil {
		return mcpGuardState{}
	}
	return st
}

func writeMCPGuardState(path string, st mcpGuardState) {
	if path == "" {
		return
	}
	if st == (mcpGuardState{}) {
		removeRegularFileIfExists(path)
		return
	}
	if err := ensurePrivateDir(filepath.Dir(path)); err != nil {
		return
	}
	data, err := json.Marshal(st)
	if err != nil {
		return
	}
	_ = atomicWrite(path, append(data, '\n'), 0o600)
}

func isEmptyJSONObject(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return false
	}
	return len(bytes.TrimSpace(trimmed[1:len(trimmed)-1])) == 0
}

// isValidNonEmptyJSONObject performs blind structural validation of a JSON
// object without unmarshaling or logging any contents.
func isValidNonEmptyJSONObject(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 3 {
		return false
	}
	if trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return false
	}
	inner := bytes.TrimSpace(trimmed[1 : len(trimmed)-1])
	if len(inner) == 0 {
		return false
	}
	return json.Valid(trimmed)
}

type blindMCPEntries struct {
	count   int
	digests map[[32]byte]struct{}
}

type blindJSONSkipper struct{}

func (*blindJSONSkipper) UnmarshalJSON(_ []byte) error {
	return nil
}

// inspectBlindMCPEntries counts distinct top-level JSON object keys and hashes
// them via SHA-256 without storing key names or decoding nested token values.
func inspectBlindMCPEntries(raw []byte) (blindMCPEntries, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 3 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return blindMCPEntries{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return blindMCPEntries{}, false
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return blindMCPEntries{}, false
	}
	digests := make(map[[32]byte]struct{})
	for dec.More() {
		keyTok, keyErr := dec.Token()
		if keyErr != nil {
			return blindMCPEntries{}, false
		}
		keyStr, keyOK := keyTok.(string)
		if !keyOK {
			return blindMCPEntries{}, false
		}
		var skip blindJSONSkipper
		if valErr := dec.Decode(&skip); valErr != nil {
			return blindMCPEntries{}, false
		}
		digests[sha256.Sum256([]byte(keyStr))] = struct{}{}
	}
	endTok, endErr := dec.Token()
	if endErr != nil {
		return blindMCPEntries{}, false
	}
	endDelim, endOK := endTok.(json.Delim)
	if !endOK || endDelim != '}' || len(digests) == 0 {
		return blindMCPEntries{}, false
	}
	if _, eofErr := dec.Token(); !errors.Is(eofErr, io.EOF) {
		return blindMCPEntries{}, false
	}
	return blindMCPEntries{
		count:   len(digests),
		digests: digests,
	}, true
}

func countMissingBackupEntries(live, bak blindMCPEntries) int {
	if len(bak.digests) == 0 {
		return 0
	}
	missing := 0
	for digest := range bak.digests {
		if _, ok := live.digests[digest]; !ok {
			missing++
		}
	}
	return missing
}

func classifyValidLiveVsBackupHealth(liveBytes, bakBytes int, liveMeta, bakMeta blindMCPEntries, liveOK, bakOK bool) (string, string) {
	if !liveOK || !bakOK {
		return "ok", fmt.Sprintf("valid (%d entries, %d bytes; LKG backup %d entries, %d bytes)", liveMeta.count, liveBytes, bakMeta.count, bakBytes)
	}
	missing := countMissingBackupEntries(liveMeta, bakMeta)
	if missing == 0 {
		return "ok", fmt.Sprintf("valid (%d entries, %d bytes; LKG backup %d entries, %d bytes)", liveMeta.count, liveBytes, bakMeta.count, bakBytes)
	}
	if liveMeta.count < bakMeta.count {
		return "warning", fmt.Sprintf("live valid (%d entries, %d bytes) has fewer entries than LKG backup (%d entries, %d bytes); preserved backup", liveMeta.count, liveBytes, bakMeta.count, bakBytes)
	}
	return "warning", fmt.Sprintf("live valid (%d entries, %d bytes) is missing %d entry(s) from LKG backup (%d entries, %d bytes); preserved backup", liveMeta.count, liveBytes, missing, bakMeta.count, bakBytes)
}

// readBlindRegularFile inspects and reads a regular, non-symlink file capped at
// 1 MiB. Callers must immediately `defer clear(raw)` on the returned buffer.
func readBlindRegularFile(path string) ([]byte, mcpFileKind, int, error) {
	lstatInfo, lstatErr := os.Lstat(path)
	if lstatErr != nil {
		if errors.Is(lstatErr, os.ErrNotExist) {
			return nil, mcpFileMissing, 0, nil
		}
		return nil, mcpFileError, 0, lstatErr
	}
	if lstatInfo.Mode()&os.ModeSymlink != 0 {
		return nil, mcpFileSymlink, 0, errors.New("refusing symlinked MCP OAuth token file")
	}
	if !lstatInfo.Mode().IsRegular() {
		return nil, mcpFileInvalid, 0, errors.New("refusing non-regular MCP OAuth token file")
	}
	if lstatInfo.Size() > maxMCPOAuthTokenBytes {
		return nil, mcpFileOversized, int(lstatInfo.Size()), fmt.Errorf("MCP OAuth token file exceeds %d bytes (%d bytes)", maxMCPOAuthTokenBytes, lstatInfo.Size())
	}

	f, openErr := os.Open(path)
	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) {
			return nil, mcpFileMissing, 0, nil
		}
		return nil, mcpFileError, 0, openErr
	}
	defer func() { _ = f.Close() }()

	fstatInfo, fstatErr := f.Stat()
	if fstatErr != nil {
		return nil, mcpFileError, 0, fstatErr
	}
	if !fstatInfo.Mode().IsRegular() || !os.SameFile(lstatInfo, fstatInfo) {
		return nil, mcpFileSymlink, 0, errors.New("refusing changed or symlinked MCP OAuth token file")
	}

	raw, readErr := io.ReadAll(io.LimitReader(f, maxMCPOAuthTokenBytes+1))
	if readErr != nil {
		clear(raw)
		return nil, mcpFileError, 0, readErr
	}
	if int64(len(raw)) > maxMCPOAuthTokenBytes {
		sz := len(raw)
		clear(raw)
		return nil, mcpFileOversized, sz, fmt.Errorf("MCP OAuth token file exceeds %d bytes (%d bytes)", maxMCPOAuthTokenBytes, sz)
	}
	if len(raw) == 0 {
		return raw, mcpFileEmpty, 0, nil
	}
	if isEmptyJSONObject(raw) {
		return raw, mcpFileEmptyObject, len(raw), nil
	}
	if isValidNonEmptyJSONObject(raw) {
		return raw, mcpFileValid, len(raw), nil
	}
	return raw, mcpFileCorrupt, len(raw), nil
}

func snapshotValidMCPLiveToBackup(liveRaw []byte, backupPath, statePath string) (MCPGuardResult, error) {
	liveMeta, liveOK := inspectBlindMCPEntries(liveRaw)

	bakRaw, bakKind, bakBytes, bakErr := readBlindRegularFile(backupPath)
	defer clear(bakRaw)

	if bakKind == mcpFileSymlink || bakKind == mcpFileInvalid {
		return MCPGuardResult{
			Action:      MCPGuardSkipped,
			LiveBytes:   len(liveRaw),
			LiveEntries: liveMeta.count,
			Reason:      "backup_" + string(bakKind),
		}, bakErr
	}
	var bakMeta blindMCPEntries
	var bakOK bool
	if bakKind == mcpFileValid {
		if bytes.Equal(liveRaw, bakRaw) {
			bakMeta, _ = inspectBlindMCPEntries(bakRaw)
			return MCPGuardResult{
				Action:        MCPGuardUnchanged,
				LiveBytes:     len(liveRaw),
				BackupBytes:   bakBytes,
				LiveEntries:   liveMeta.count,
				BackupEntries: bakMeta.count,
			}, nil
		}
		bakMeta, bakOK = inspectBlindMCPEntries(bakRaw)
	}

	st := readMCPGuardState(statePath)
	// Any new distinct valid snapshot clears the 1-shot restore breaker.
	st.LastRestoredSHA256 = ""
	st.LastRestoredAt = ""

	reason := ""
	if bakKind == mcpFileValid && liveOK && bakOK && countMissingBackupEntries(liveMeta, bakMeta) > 0 {
		if liveMeta.count < bakMeta.count {
			prev := bakMeta.count
			if st.LastEntryDropAt != "" && st.LastEntryDropPrev > prev {
				prev = st.LastEntryDropPrev
			}
			st.LastEntryDropAt = mcpGuardNowFunc().UTC().Format(time.RFC3339)
			st.LastEntryDropPrev = prev
			st.LastEntryDropCur = liveMeta.count
			reason = "entry_count_drop_advanced"
		} else {
			reason = "key_set_changed_advanced"
			if st.LastEntryDropAt != "" {
				if liveMeta.count >= st.LastEntryDropPrev {
					st.LastEntryDropAt = ""
					st.LastEntryDropPrev = 0
					st.LastEntryDropCur = 0
				} else {
					st.LastEntryDropCur = liveMeta.count
				}
			}
		}
	} else if st.LastEntryDropAt != "" && liveOK && liveMeta.count >= st.LastEntryDropPrev {
		st.LastEntryDropAt = ""
		st.LastEntryDropPrev = 0
		st.LastEntryDropCur = 0
	}

	if err := ensurePrivateDir(filepath.Dir(backupPath)); err != nil {
		return MCPGuardResult{
			Action:      MCPGuardSkipped,
			LiveBytes:   len(liveRaw),
			LiveEntries: liveMeta.count,
			Reason:      "backup_dir_error",
		}, err
	}
	if err := atomicWrite(backupPath, liveRaw, 0o600); err != nil {
		return MCPGuardResult{
			Action:      MCPGuardSkipped,
			LiveBytes:   len(liveRaw),
			LiveEntries: liveMeta.count,
			Reason:      "backup_write_error",
		}, err
	}
	writeMCPGuardState(statePath, st)
	return MCPGuardResult{
		Action:        MCPGuardSnapshotted,
		LiveBytes:     len(liveRaw),
		BackupBytes:   len(liveRaw),
		LiveEntries:   liveMeta.count,
		BackupEntries: liveMeta.count,
		Reason:        reason,
	}, nil
}

func restoreMCPLiveFromBackup(livePath, backupPath, statePath string, liveKind mcpFileKind, liveBytes int) (MCPGuardResult, error) {
	bakRaw, bakKind, bakBytes, bakErr := readBlindRegularFile(backupPath)
	defer clear(bakRaw)

	if bakKind != mcpFileValid {
		return MCPGuardResult{
			Action:      MCPGuardCorruptNoLKG,
			LiveBytes:   liveBytes,
			BackupBytes: bakBytes,
			Reason:      "backup_" + string(bakKind),
		}, bakErr
	}
	bakMeta, _ := inspectBlindMCPEntries(bakRaw)
	sum := sha256.Sum256(bakRaw)
	bakHash := hex.EncodeToString(sum[:])

	st := readMCPGuardState(statePath)
	if st.LastRestoredSHA256 != "" && st.LastRestoredSHA256 == bakHash {
		// Same LKG backup already failed/crashed again without any valid rotation in
		// between: trip 1-shot breaker and prune stale backup so we never loop.
		if _, skipReason, rmErr := removeCheckedRegularBackup(backupPath); rmErr != nil {
			return MCPGuardResult{
				Action:        MCPGuardSkipped,
				LiveBytes:     liveBytes,
				BackupBytes:   bakBytes,
				BackupEntries: bakMeta.count,
				Reason:        skipReason,
			}, rmErr
		}
		st.LastRestoredSHA256 = ""
		st.LastRestoredAt = ""
		writeMCPGuardState(statePath, st)
		return MCPGuardResult{
			Action:        MCPGuardPrunedStale,
			LiveBytes:     liveBytes,
			BackupBytes:   bakBytes,
			BackupEntries: bakMeta.count,
			Reason:        "restore_breaker_tripped",
		}, nil
	}

	// Re-verify live path is not a symlink before atomic replacement.
	if info, lstatErr := os.Lstat(livePath); lstatErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return MCPGuardResult{
				Action:        MCPGuardSkipped,
				LiveBytes:     liveBytes,
				BackupBytes:   bakBytes,
				BackupEntries: bakMeta.count,
				Reason:        string(mcpFileSymlink),
			}, errors.New("refusing symlinked MCP OAuth token file")
		}
		if !info.Mode().IsRegular() {
			return MCPGuardResult{
				Action:        MCPGuardSkipped,
				LiveBytes:     liveBytes,
				BackupBytes:   bakBytes,
				BackupEntries: bakMeta.count,
				Reason:        string(mcpFileInvalid),
			}, errors.New("refusing non-regular MCP OAuth token file")
		}
	}

	if err := ensurePrivateDir(filepath.Dir(livePath)); err != nil {
		return MCPGuardResult{
			Action:        MCPGuardSkipped,
			LiveBytes:     liveBytes,
			BackupBytes:   bakBytes,
			BackupEntries: bakMeta.count,
			Reason:        "live_dir_error",
		}, err
	}
	if err := atomicWrite(livePath, bakRaw, 0o600); err != nil {
		return MCPGuardResult{
			Action:        MCPGuardSkipped,
			LiveBytes:     liveBytes,
			BackupBytes:   bakBytes,
			BackupEntries: bakMeta.count,
			Reason:        "restore_write_error",
		}, err
	}
	st.LastRestoredSHA256 = bakHash
	st.LastRestoredAt = mcpGuardNowFunc().UTC().Format(time.RFC3339)
	writeMCPGuardState(statePath, st)
	return MCPGuardResult{
		Action:        MCPGuardRestored,
		LiveBytes:     bakBytes,
		BackupBytes:   bakBytes,
		LiveEntries:   bakMeta.count,
		BackupEntries: bakMeta.count,
		Reason:        string(liveKind),
	}, nil
}

// SnapshotOrRestoreMCPOAuthTokens blindly guards ~/.gemini/antigravity-cli/mcp_oauth_tokens.json
// against 0-byte/truncated crash corruption without parsing or logging token contents.
//
// RTR Safety Invariant: a structurally valid non-empty live file is NEVER
// overwritten by an older backup; instead the LKG backup advances to it even on
// partial entry drops. Valid empty objects ({}) are treated as intentional
// revocations/clears by agy: they are NEVER overwritten and prune stale LKG backups.
// Crash restoration (0-byte / malformed JSON / transient missing) is gated by a
// 1-shot per-backup SHA-256 circuit breaker.
func SnapshotOrRestoreMCPOAuthTokens(paths Paths, allowMissingRestore bool) (MCPGuardResult, error) {
	livePath := paths.MCPOAuthTokensPath()
	backupPath := paths.MCPOAuthTokensBackupPath()
	lockPath := paths.MCPOAuthGuardLockPath()
	statePath := paths.MCPOAuthGuardStatePath()
	if livePath == "" || backupPath == "" || lockPath == "" {
		return MCPGuardResult{Action: MCPGuardSkipped, Reason: "paths_unconfigured"}, nil
	}
	if statePath == "" {
		statePath = filepath.Join(filepath.Dir(backupPath), "mcp-oauth-guard-state.json")
	}

	// Fast-path: when neither live, LKG backup, nor guard state exists, skip lock creation.
	_, liveStatErr := os.Lstat(livePath)
	_, bakStatErr := os.Lstat(backupPath)
	stateMissing := true
	if statePath != "" {
		_, stateStatErr := os.Lstat(statePath)
		stateMissing = errors.Is(stateStatErr, os.ErrNotExist)
	}
	if errors.Is(liveStatErr, os.ErrNotExist) && errors.Is(bakStatErr, os.ErrNotExist) && stateMissing {
		return MCPGuardResult{Action: MCPGuardNoop, Reason: "no_mcp_tokens"}, nil
	}

	if err := ensurePrivateDir(filepath.Dir(lockPath)); err != nil {
		return MCPGuardResult{Action: MCPGuardSkipped, Reason: "lock_dir_error"}, err
	}
	lock, lockErr := acquireFileLock(lockPath)
	if lockErr != nil {
		return MCPGuardResult{Action: MCPGuardSkipped, Reason: "lock_error"}, lockErr
	}
	defer func() { _ = lock.Close() }()

	liveRaw, liveKind, liveBytes, liveErr := readBlindRegularFile(livePath)
	defer clear(liveRaw)

	switch liveKind {
	case mcpFileSymlink, mcpFileOversized, mcpFileInvalid, mcpFileError:
		return MCPGuardResult{
			Action:    MCPGuardSkipped,
			LiveBytes: liveBytes,
			Reason:    string(liveKind),
		}, liveErr
	case mcpFileValid:
		return snapshotValidMCPLiveToBackup(liveRaw, backupPath, statePath)
	case mcpFileEmptyObject:
		_, lockedBakStatErr := os.Lstat(backupPath)
		lockedStateMissing := true
		if statePath != "" {
			_, lockedStateStatErr := os.Lstat(statePath)
			lockedStateMissing = errors.Is(lockedStateStatErr, os.ErrNotExist)
		}
		if errors.Is(lockedBakStatErr, os.ErrNotExist) && lockedStateMissing {
			return MCPGuardResult{Action: MCPGuardNoop, LiveBytes: liveBytes, Reason: "live_empty_object"}, nil
		}
		return debounceAndResolveMCPFile(livePath, backupPath, statePath)
	case mcpFileMissing:
		if !allowMissingRestore {
			return MCPGuardResult{Action: MCPGuardNoop, Reason: "live_missing"}, nil
		}
		return debounceAndResolveMCPFile(livePath, backupPath, statePath)
	case mcpFileEmpty, mcpFileCorrupt:
		// Debounce and re-read before restoring so a concurrent non-atomic
		// O_TRUNC -> write by agy during RTR refresh is never overwritten with
		// an older invalidated LKG backup.
		return debounceAndResolveMCPFile(livePath, backupPath, statePath)
	default:
		return MCPGuardResult{Action: MCPGuardNoop}, nil
	}
}

func resolveEmptyObjectAndPrune(backupPath, statePath string, liveBytes int) (MCPGuardResult, error) {
	removed, skipReason, rmErr := removeCheckedRegularBackup(backupPath)
	if rmErr != nil {
		return MCPGuardResult{
			Action:    MCPGuardSkipped,
			LiveBytes: liveBytes,
			Reason:    skipReason,
		}, rmErr
	}
	writeMCPGuardState(statePath, mcpGuardState{})
	if !removed {
		return MCPGuardResult{
			Action:    MCPGuardNoop,
			LiveBytes: liveBytes,
			Reason:    "live_empty_object",
		}, nil
	}
	return MCPGuardResult{
		Action:    MCPGuardPrunedStale,
		LiveBytes: liveBytes,
		Reason:    "live_empty_object",
	}, nil
}

func debounceAndResolveMCPFile(livePath, backupPath, statePath string) (MCPGuardResult, error) {
	if mcpGuardBeforeDebounceHook != nil {
		mcpGuardBeforeDebounceHook()
	}
	if mcpGuardMissingRestatDelay > 0 {
		time.Sleep(mcpGuardMissingRestatDelay)
	}
	liveRaw2, liveKind2, liveBytes2, liveErr2 := readBlindRegularFile(livePath)
	defer clear(liveRaw2)

	switch liveKind2 {
	case mcpFileSymlink, mcpFileOversized, mcpFileInvalid, mcpFileError:
		return MCPGuardResult{
			Action:    MCPGuardSkipped,
			LiveBytes: liveBytes2,
			Reason:    string(liveKind2),
		}, liveErr2
	case mcpFileValid:
		return snapshotValidMCPLiveToBackup(liveRaw2, backupPath, statePath)
	case mcpFileEmptyObject:
		return resolveEmptyObjectAndPrune(backupPath, statePath, liveBytes2)
	default:
		return restoreMCPLiveFromBackup(livePath, backupPath, statePath, liveKind2, liveBytes2)
	}
}

// CheckMCPOAuthTokensHealth performs a strictly read-only blind integrity check
// of live mcp_oauth_tokens.json and its LKG backup for `agy-swap doctor`.
func CheckMCPOAuthTokensHealth(paths Paths) MCPOAuthHealthReport {
	livePath := paths.MCPOAuthTokensPath()
	backupPath := paths.MCPOAuthTokensBackupPath()
	if livePath == "" {
		return MCPOAuthHealthReport{
			Status:      "ok",
			Message:     "not configured",
			LiveState:   string(mcpFileMissing),
			BackupState: string(mcpFileMissing),
		}
	}

	liveRaw, liveKind, liveBytes, _ := readBlindRegularFile(livePath)
	defer clear(liveRaw)
	var liveMeta blindMCPEntries
	var liveOK bool
	if liveKind == mcpFileValid {
		liveMeta, liveOK = inspectBlindMCPEntries(liveRaw)
	}

	bakKind := mcpFileMissing
	var bakBytes int
	var bakMeta blindMCPEntries
	var bakOK bool
	if backupPath != "" {
		bakRaw, k, b, _ := readBlindRegularFile(backupPath)
		defer clear(bakRaw)
		bakKind = k
		bakBytes = b
		if bakKind == mcpFileValid {
			bakMeta, bakOK = inspectBlindMCPEntries(bakRaw)
		}
	}

	report := MCPOAuthHealthReport{
		LiveState:     string(liveKind),
		LiveBytes:     liveBytes,
		LiveEntries:   liveMeta.count,
		BackupState:   string(bakKind),
		BackupBytes:   bakBytes,
		BackupEntries: bakMeta.count,
	}

	switch liveKind {
	case mcpFileMissing:
		if bakKind == mcpFileValid {
			report.Status = "warning"
			report.Message = fmt.Sprintf("mcp_oauth_tokens.json missing (LKG backup has %d entries, %d bytes)", bakMeta.count, bakBytes)
		} else {
			report.Status = "ok"
			report.Message = "not configured (no mcp_oauth_tokens.json)"
		}
	case mcpFileValid:
		switch bakKind {
		case mcpFileValid:
			st := readMCPGuardState(paths.MCPOAuthGuardStatePath())
			if st.LastEntryDropAt != "" && liveOK && st.LastEntryDropCur == liveMeta.count && st.LastEntryDropPrev > liveMeta.count {
				report.Status = "warning"
				report.Message = fmt.Sprintf("valid (%d entries, %d bytes; entries dropped %d -> %d at %s; LKG backup advanced for RTR safety)", liveMeta.count, liveBytes, st.LastEntryDropPrev, st.LastEntryDropCur, st.LastEntryDropAt)
			} else {
				report.Status, report.Message = classifyValidLiveVsBackupHealth(liveBytes, bakBytes, liveMeta, bakMeta, liveOK, bakOK)
			}
		case mcpFileMissing:
			report.Status = "ok"
			report.Message = fmt.Sprintf("valid (%d entries, %d bytes; LKG backup pending first swap/boot)", liveMeta.count, liveBytes)
		default:
			report.Status = "warning"
			report.Message = fmt.Sprintf("live valid (%d entries, %d bytes), LKG backup is %s (%d bytes)", liveMeta.count, liveBytes, bakKind, bakBytes)
		}
	case mcpFileEmptyObject:
		if bakKind == mcpFileValid {
			report.Status = "warning"
			report.Message = fmt.Sprintf("mcp_oauth_tokens.json is empty ({}); cleared by agy (stale LKG backup with %d entries, %d bytes not auto-restored)", bakMeta.count, bakBytes)
		} else {
			report.Status = "ok"
			report.Message = "empty ({}); no active MCP OAuth tokens"
		}
	case mcpFileEmpty, mcpFileCorrupt:
		if bakKind == mcpFileValid {
			report.Status = "warning"
			report.Message = fmt.Sprintf("mcp_oauth_tokens.json is %s (%d bytes); valid LKG backup available (%d entries, %d bytes)", liveKind, liveBytes, bakMeta.count, bakBytes)
		} else {
			report.Status = "error"
			report.Message = fmt.Sprintf("mcp_oauth_tokens.json is %s (%d bytes) with no valid LKG backup", liveKind, liveBytes)
		}
	default:
		report.Status = "error"
		report.Message = fmt.Sprintf("mcp_oauth_tokens.json rejected (%s, %d bytes)", liveKind, liveBytes)
	}
	return report
}
