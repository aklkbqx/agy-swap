package hudipc

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ResolveHUDStateDir resolves the non-secret HUD cache directory (Hit-Map sidecar),
// matching internal/hud.ResolveStateDir without creating a dependency on internal/hud.
func ResolveHUDStateDir(getenv func(string) string) string {
	if getenv != nil {
		if dir := strings.TrimSpace(getenv("AGY_STATUSLINE_STATE_DIR")); dir != "" {
			return dir
		}
	}
	if cacheBase, err := os.UserCacheDir(); err == nil && strings.TrimSpace(cacheBase) != "" {
		return filepath.Join(cacheBase, "agy-statusline")
	}
	return ensurePrivateHUDStateDir(filepath.Join(os.TempDir(), fmt.Sprintf("agy-statusline-%d", os.Getuid())))
}

const (
	// ClickScheme is the custom URI scheme handled by the silent native click handler.
	ClickScheme = "agy-swap"

	// ClickWindowSeconds defines the duration of one HMAC token validity bucket.
	ClickWindowSeconds = 300

	hitMapVersion = 1
)

// ClickAction represents a validated parsed agy-swap:// click URI.
type ClickAction struct {
	Action        string
	AccountKey    string
	SupervisorPID int
	Bucket        int64
	Signature     string
}

// HitTarget describes one clickable region on a rendered HUD line.
type HitTarget struct {
	Kind          string `json:"kind"` // "account" | "swap_ready" | "cancel_pending"
	AccountKey    string `json:"account_key"`
	Alias         string `json:"alias"`
	Status        string `json:"status"` // ready | partial | cooldown | pending
	RowFromBottom int    `json:"row_from_bottom"`
	StartCol      int    `json:"start_col"` // 1-based inclusive
	EndCol        int    `json:"end_col"`   // 1-based inclusive
}

// HitMap records clickable HUD coordinates for one supervised session.
type HitMap struct {
	Version       int            `json:"version"`
	PID           int            `json:"pid"`
	Width         int            `json:"width"`
	TotalRows     int            `json:"total_rows"`
	RowSignature  string         `json:"row_signature"`
	RowSignatures map[int]string `json:"row_signatures,omitempty"` // unclipped plain prefix keyed by row_from_bottom
	RowStartCols  map[int]int    `json:"row_start_cols,omitempty"` // 0-based display col where RowSignatures[rfb] starts
	UpdatedAtMs   int64          `json:"updated_at_unix_ms"`
	Targets       []HitTarget    `json:"targets"`
}

// SwitchRequest is the IPC payload delivered from click triggers to a live supervisor.
type SwitchRequest struct {
	ReloadOverride string `json:"reload_override,omitempty"`
	RequestID      string `json:"request_id"`
	Action         string `json:"action"` // "switch" | "cancel"
	AccountKey     string `json:"account_key,omitempty"`
	TargetEmail    string `json:"target_email,omitempty"`
	Source         string `json:"source,omitempty"` // "osc8" | "pty" | "picker"
	RequestedAt    string `json:"requested_at"`
	Force          bool   `json:"force,omitempty"`
}

// SessionHUDState is the read-only non-secret slice of sessions/<pid>.json rendered by the HUD.
type SessionHUDState struct {
	PID                  int    `json:"pid"`
	Account              string `json:"account,omitempty"`
	State                string `json:"state,omitempty"`
	WaitReason           string `json:"wait_reason,omitempty"`
	BlockedReason        string `json:"blocked_reason,omitempty"`
	SupportsManualSwitch bool   `json:"supports_manual_switch,omitempty"`
	PendingSwitchEmail   string `json:"pending_switch_email,omitempty"`
	PendingSwitchAlias   string `json:"pending_switch_alias,omitempty"`
	PendingSwitchAt      string `json:"pending_switch_at,omitempty"`
	LastSwitchedEmail    string `json:"last_switched_email,omitempty"`
	LastSwitchedAt       string `json:"last_switched_at,omitempty"`
	UpdatedAt            string `json:"updated_at,omitempty"`
}

// LastDiskSwitch records a short-lived marker after an unsupervised click switch on disk.
type LastDiskSwitch struct {
	AccountKey string `json:"account_key,omitempty"`
	Alias      string `json:"alias,omitempty"`
	SwitchedAt string `json:"switched_at"`
}

// AccountKey returns the 12-character non-PII SHA-256 prefix for a normalized email.
func AccountKey(email string) string {
	norm := strings.ToLower(strings.TrimSpace(email))
	if norm == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:6])
}

// ClickSecretPath returns the path to the local 0600 click-signing secret.
func ClickSecretPath(swapDir string) string {
	dir := strings.TrimSpace(swapDir)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, ".click-secret")
}

// LoadClickSecret reads an existing 32-byte hex secret without creating one.
func LoadClickSecret(swapDir string) ([]byte, error) {
	p := ClickSecretPath(swapDir)
	if p == "" {
		return nil, errors.New("swap directory is empty")
	}
	fi, lerr := os.Lstat(p)
	if lerr != nil {
		return nil, lerr
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil, errors.New("refusing symlinked or non-regular click secret")
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	return decodeHexSecret(string(raw))
}

// LoadOrCreateClickSecret returns the 32-byte click-signing secret, creating one atomically if absent.
func LoadOrCreateClickSecret(swapDir string) ([]byte, error) {
	p := ClickSecretPath(swapDir)
	if p == "" {
		return nil, errors.New("swap directory is empty")
	}
	if fi, lerr := os.Lstat(p); lerr == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return nil, errors.New("refusing symlinked or non-regular click secret")
		}
		if raw, err := os.ReadFile(p); err == nil {
			if sec, decErr := decodeHexSecret(string(raw)); decErr == nil {
				return sec, nil
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	var rnd [32]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return nil, err
	}
	encoded := hex.EncodeToString(rnd[:]) + "\n"

	f, err := os.CreateTemp(filepath.Dir(p), ".tmp-click-secret-*")
	if err != nil {
		return nil, err
	}
	tmp := f.Name()
	_ = f.Chmod(0o600)
	if _, writeErr := f.WriteString(encoded); writeErr != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return nil, writeErr
	}
	if closeErr := f.Close(); closeErr != nil {
		_ = os.Remove(tmp)
		return nil, closeErr
	}

	if linkErr := os.Link(tmp, p); linkErr == nil {
		_ = os.Remove(tmp)
		return rnd[:], nil
	}
	if raw, readErr := os.ReadFile(p); readErr == nil {
		if sec, decErr := decodeHexSecret(string(raw)); decErr == nil {
			_ = os.Remove(tmp)
			return sec, nil
		}
	}
	if renameErr := os.Rename(tmp, p); renameErr != nil {
		_ = os.Remove(tmp)
		return nil, renameErr
	}
	return rnd[:], nil
}

func decodeHexSecret(raw string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) != 64 || !isLowerHex(trimmed) {
		return nil, errors.New("invalid click secret format")
	}
	return hex.DecodeString(trimmed)
}

// ClickWindowBucket quantizes now into 5-minute replay windows.
func ClickWindowBucket(now time.Time) int64 {
	return now.Unix() / ClickWindowSeconds
}

// SignClickToken produces a 16-char lowercase hex HMAC-SHA256 signature for one click target.
func SignClickToken(secret []byte, action, accountKey string, supervisorPID int, bucket int64) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = fmt.Fprintf(mac, "v1|%s|%s|%d|%d", action, accountKey, supervisorPID, bucket)
	sum := mac.Sum(nil)
	return hex.EncodeToString(sum[:8])
}

// VerifyClickToken checks signature validity across the active and immediately preceding 5-minute buckets.
func VerifyClickToken(secret []byte, action, accountKey string, supervisorPID int, bucket int64, sig string, now time.Time) bool {
	if len(secret) < 16 {
		return false
	}
	if action != "switch" && action != "cancel" {
		return false
	}
	if len(accountKey) != 12 || !isLowerHex(accountKey) {
		return false
	}
	if supervisorPID < 0 || bucket <= 0 {
		return false
	}
	if len(sig) != 16 || !isLowerHex(sig) {
		return false
	}
	cur := ClickWindowBucket(now)
	if bucket < cur-1 || bucket > cur {
		return false
	}
	expected := SignClickToken(secret, action, accountKey, supervisorPID, bucket)
	return subtle.ConstantTimeCompare([]byte(sig), []byte(expected)) == 1
}

// BuildClickURL constructs a sanitized agy-swap:// hyperlink without raw email or PII.
func BuildClickURL(action, accountKey string, supervisorPID int, bucket int64, sig string) string {
	return ClickScheme + "://" + action +
		"?k=" + accountKey +
		"&p=" + strconv.Itoa(supervisorPID) +
		"&b=" + strconv.FormatInt(bucket, 10) +
		"&n=" + sig
}

// ParseClickURL strictly parses and validates an agy-swap:// URI.
func ParseClickURL(raw string) (ClickAction, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 256 {
		return ClickAction{}, errors.New("click URL empty or exceeds length limit")
	}
	if strings.ContainsAny(trimmed, "@ \t\r\n|;$`<>()'\"\\") || strings.Contains(trimmed, "&&") {
		return ClickAction{}, errors.New("click URL contains forbidden characters")
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < 0x20 || trimmed[i] == 0x7f {
			return ClickAction{}, errors.New("click URL contains control characters")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return ClickAction{}, fmt.Errorf("parse click URL: %w", err)
	}
	if u.Scheme != ClickScheme {
		return ClickAction{}, fmt.Errorf("unexpected scheme %q", u.Scheme)
	}
	if u.Host != "switch" && u.Host != "cancel" {
		return ClickAction{}, fmt.Errorf("unsupported action %q", u.Host)
	}
	if (u.Path != "" && u.Path != "/") || u.User != nil || u.Fragment != "" {
		return ClickAction{}, errors.New("unexpected path, userinfo, or fragment in click URL")
	}
	q := u.Query()
	for param := range q {
		switch param {
		case "k", "p", "b", "n":
		default:
			return ClickAction{}, fmt.Errorf("unexpected query parameter %q", param)
		}
	}
	key := q.Get("k")
	if len(key) != 12 || !isLowerHex(key) {
		return ClickAction{}, errors.New("invalid account key")
	}
	pid, err := strconv.Atoi(q.Get("p"))
	if err != nil || pid < 0 {
		return ClickAction{}, errors.New("invalid supervisor PID")
	}
	bucket, err := strconv.ParseInt(q.Get("b"), 10, 64)
	if err != nil || bucket <= 0 {
		return ClickAction{}, errors.New("invalid replay bucket")
	}
	sig := q.Get("n")
	if len(sig) != 16 || !isLowerHex(sig) {
		return ClickAction{}, errors.New("invalid signature format")
	}
	return ClickAction{
		Action:        u.Host,
		AccountKey:    key,
		SupervisorPID: pid,
		Bucket:        bucket,
		Signature:     sig,
	}, nil
}

// HitMapPath returns the per-supervisor HitMap sidecar file path inside stateDir.
func HitMapPath(stateDir string, pid int) string {
	dir := strings.TrimSpace(stateDir)
	if dir == "" || pid <= 0 {
		return ""
	}
	return filepath.Join(dir, fmt.Sprintf("hitmap-%d.json", pid))
}

// WriteHitMap atomically persists a HitMap with 0600 permissions.
func WriteHitMap(stateDir string, hm HitMap) error {
	path := HitMapPath(stateDir, hm.PID)
	if path == "" {
		return nil
	}
	hm.Version = hitMapVersion
	return writeJSONAtomicFile(path, hm)
}

// ReadHitMap reads a HitMap sidecar file if present and valid.
func ReadHitMap(stateDir string, pid int) (HitMap, bool) {
	path := HitMapPath(stateDir, pid)
	if path == "" {
		return HitMap{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return HitMap{}, false
	}
	var hm HitMap
	if err := json.Unmarshal(raw, &hm); err != nil || hm.PID != pid || hm.Version != hitMapVersion {
		return HitMap{}, false
	}
	return hm, true
}

// SwitchRequestPath returns the per-supervisor switch request path under swapDir/sessions.
func SwitchRequestPath(swapDir string, pid int) string {
	dir := strings.TrimSpace(swapDir)
	if dir == "" || pid <= 0 {
		return ""
	}
	return filepath.Join(dir, "sessions", fmt.Sprintf("%d.switch-req.json", pid))
}

type switchAck struct {
	ID     string `json:"request_id"`
	Status string `json:"status"`
}

func validSwitchAck(status string) bool {
	switch status {
	case "queued", "failed", "applied", "same_account_noop":
		return true
	}
	return false
}

// WriteSwitchAck records only the latest decision for this supervisor.
func WriteSwitchAck(dir string, pid int, id, status string) {
	path := SwitchRequestPath(dir, pid)
	if path != "" && id != "" && validSwitchAck(status) {
		_ = writeJSONAtomicFile(path+".ack", switchAck{id, status})
	}
}

// ReadSwitchAck ignores unrelated, outdated or malformed responses.
func ReadSwitchAck(dir string, pid int, id string) string {
	path := SwitchRequestPath(dir, pid)
	if path == "" || id == "" {
		return ""
	}
	data, err := os.ReadFile(path + ".ack")
	var ack switchAck
	if err != nil || json.Unmarshal(data, &ack) != nil || ack.ID != id || !validSwitchAck(ack.Status) {
		return ""
	}
	return ack.Status
}

// WriteSwitchRequest atomically persists a SwitchRequest for the target supervisor PID.
func WriteSwitchRequest(swapDir string, pid int, req SwitchRequest) error {
	path := SwitchRequestPath(swapDir, pid)
	if path == "" {
		return errors.New("invalid switch request target")
	}
	return writeJSONAtomicFile(path, req)
}

// ReadSwitchRequest loads a pending SwitchRequest for pid if present.
func ReadSwitchRequest(swapDir string, pid int) (SwitchRequest, bool) {
	path := SwitchRequestPath(swapDir, pid)
	if path == "" {
		return SwitchRequest{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return SwitchRequest{}, false
	}
	var req SwitchRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return SwitchRequest{}, false
	}
	return req, true
}

// RemoveSwitchRequest removes the switch request file for pid if present.
func RemoveSwitchRequest(swapDir string, pid int) {
	path := SwitchRequestPath(swapDir, pid)
	if path != "" {
		_ = os.Remove(path)
	}
}

// ReadSessionHUDState reads non-secret session state for pid from swapDir/sessions/<pid>.json.
func ReadSessionHUDState(swapDir string, pid int) (SessionHUDState, bool) {
	dir := strings.TrimSpace(swapDir)
	if dir == "" || pid <= 0 {
		return SessionHUDState{}, false
	}
	raw, err := os.ReadFile(filepath.Join(dir, "sessions", strconv.Itoa(pid)+".json"))
	if err != nil {
		return SessionHUDState{}, false
	}
	var st SessionHUDState
	if err := json.Unmarshal(raw, &st); err != nil || st.PID != pid {
		return SessionHUDState{}, false
	}
	return st, true
}

// LastDiskSwitchPath returns the path to the ephemeral unsupervised switch marker.
func LastDiskSwitchPath(swapDir string) string {
	dir := strings.TrimSpace(swapDir)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "last-disk-switch.json")
}

// WriteLastDiskSwitch records a short-lived marker for unsupervised CLI statuslines.
func WriteLastDiskSwitch(swapDir string, marker LastDiskSwitch) error {
	path := LastDiskSwitchPath(swapDir)
	if path == "" {
		return errors.New("swap directory is empty")
	}
	return writeJSONAtomicFile(path, marker)
}

// ReadLastDiskSwitch returns the unsupervised switch marker if fresh within ttl.
func ReadLastDiskSwitch(swapDir string, now time.Time, ttl time.Duration) (LastDiskSwitch, bool) {
	path := LastDiskSwitchPath(swapDir)
	if path == "" {
		return LastDiskSwitch{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return LastDiskSwitch{}, false
	}
	var m LastDiskSwitch
	if unmarshalErr := json.Unmarshal(raw, &m); unmarshalErr != nil || strings.TrimSpace(m.SwitchedAt) == "" {
		return LastDiskSwitch{}, false
	}
	ts, err := time.Parse(time.RFC3339Nano, m.SwitchedAt)
	if err != nil {
		ts, err = time.Parse(time.RFC3339, m.SwitchedAt)
	}
	if err != nil || now.Sub(ts) > ttl || ts.Sub(now) > time.Minute {
		return LastDiskSwitch{}, false
	}
	return m, true
}

func isLowerHex(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func writeJSONAtomicFile(path string, value any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_ = f.Chmod(0o600)
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
