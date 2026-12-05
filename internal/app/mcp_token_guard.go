package app

import (
	"bytes"
	"crypto/sha256"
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
	defaultMCPMissingRestatDur = 150 * time.Millisecond
)

var (
	mcpGuardMissingRestatDelay = defaultMCPMissingRestatDur
	mcpGuardBeforeDebounceHook func()
)

// MCPGuardAction describes the action taken by SnapshotOrRestoreMCPOAuthTokens.
type MCPGuardAction string

const (
	MCPGuardNoop         MCPGuardAction = "noop"
	MCPGuardSnapshotted  MCPGuardAction = "snapshotted"
	MCPGuardUnchanged    MCPGuardAction = "unchanged"
	MCPGuardRestored     MCPGuardAction = "restored"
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
	mcpFileValid     mcpFileKind = "valid"
	mcpFileMissing   mcpFileKind = "missing"
	mcpFileEmpty     mcpFileKind = "empty"
	mcpFileCorrupt   mcpFileKind = "corrupt"
	mcpFileSymlink   mcpFileKind = "symlink"
	mcpFileOversized mcpFileKind = "oversized"
	mcpFileInvalid   mcpFileKind = "invalid"
	mcpFileError     mcpFileKind = "unreadable"
)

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
	if isValidNonEmptyJSONObject(raw) {
		return raw, mcpFileValid, len(raw), nil
	}
	return raw, mcpFileCorrupt, len(raw), nil
}

func snapshotValidMCPLiveToBackup(liveRaw []byte, backupPath string) (MCPGuardResult, error) {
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
	if bakKind == mcpFileValid {
		bakMeta, bakOK := inspectBlindMCPEntries(bakRaw)
		if bytes.Equal(liveRaw, bakRaw) {
			return MCPGuardResult{
				Action:        MCPGuardUnchanged,
				LiveBytes:     len(liveRaw),
				BackupBytes:   bakBytes,
				LiveEntries:   liveMeta.count,
				BackupEntries: bakMeta.count,
			}, nil
		}
		if liveOK && bakOK {
			if missing := countMissingBackupEntries(liveMeta, bakMeta); missing > 0 {
				reason := "live_key_set_shrunk"
				if liveMeta.count < bakMeta.count {
					reason = "live_key_count_drop"
				}
				return MCPGuardResult{
					Action:        MCPGuardSkipped,
					LiveBytes:     len(liveRaw),
					BackupBytes:   bakBytes,
					LiveEntries:   liveMeta.count,
					BackupEntries: bakMeta.count,
					Reason:        reason,
				}, nil
			}
		}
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
	return MCPGuardResult{
		Action:        MCPGuardSnapshotted,
		LiveBytes:     len(liveRaw),
		BackupBytes:   len(liveRaw),
		LiveEntries:   liveMeta.count,
		BackupEntries: liveMeta.count,
	}, nil
}

func restoreMCPLiveFromBackup(livePath, backupPath string, liveKind mcpFileKind, liveBytes int) (MCPGuardResult, error) {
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
// against 0-byte/truncated/{} corruption without parsing or logging token contents.
//
// RTR Safety Invariant: a structurally valid non-empty live file is NEVER
// overwritten by an older backup; instead the LKG backup advances to it.
// Restoration happens ONLY when the live file is empty/corrupt/truncated/{}, or
// transiently missing when allowMissingRestore is true (after a 150ms re-stat).
func SnapshotOrRestoreMCPOAuthTokens(paths Paths, allowMissingRestore bool) (MCPGuardResult, error) {
	livePath := paths.MCPOAuthTokensPath()
	backupPath := paths.MCPOAuthTokensBackupPath()
	lockPath := paths.MCPOAuthGuardLockPath()
	if livePath == "" || backupPath == "" || lockPath == "" {
		return MCPGuardResult{Action: MCPGuardSkipped, Reason: "paths_unconfigured"}, nil
	}

	// Fast-path: when neither live nor LKG backup exists, skip lock creation.
	_, liveStatErr := os.Lstat(livePath)
	_, bakStatErr := os.Lstat(backupPath)
	if errors.Is(liveStatErr, os.ErrNotExist) && errors.Is(bakStatErr, os.ErrNotExist) {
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
		return snapshotValidMCPLiveToBackup(liveRaw, backupPath)
	case mcpFileMissing:
		if !allowMissingRestore {
			return MCPGuardResult{Action: MCPGuardNoop, Reason: "live_missing"}, nil
		}
		return debounceAndResolveMCPFile(livePath, backupPath)
	case mcpFileEmpty, mcpFileCorrupt:
		// Debounce and re-read before restoring so a concurrent non-atomic
		// O_TRUNC -> write by agy during RTR refresh is never overwritten with
		// an older invalidated LKG backup.
		return debounceAndResolveMCPFile(livePath, backupPath)
	default:
		return MCPGuardResult{Action: MCPGuardNoop}, nil
	}
}

func debounceAndResolveMCPFile(livePath, backupPath string) (MCPGuardResult, error) {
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
		return snapshotValidMCPLiveToBackup(liveRaw2, backupPath)
	default:
		return restoreMCPLiveFromBackup(livePath, backupPath, liveKind2, liveBytes2)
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
			report.Status, report.Message = classifyValidLiveVsBackupHealth(liveBytes, bakBytes, liveMeta, bakMeta, liveOK, bakOK)
		case mcpFileMissing:
			report.Status = "ok"
			report.Message = fmt.Sprintf("valid (%d entries, %d bytes; LKG backup pending first swap/boot)", liveMeta.count, liveBytes)
		default:
			report.Status = "warning"
			report.Message = fmt.Sprintf("live valid (%d entries, %d bytes), LKG backup is %s (%d bytes)", liveMeta.count, liveBytes, bakKind, bakBytes)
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
