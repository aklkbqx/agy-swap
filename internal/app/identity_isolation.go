package app

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// randReadFunc allows tests to deterministically simulate CSPRNG failures.
var randReadFunc = rand.Read

// newRandomUUID returns a cryptographically random RFC 4122 v4 UUID string.
// It fails closed with an error if the OS CSPRNG fails rather than emitting a
// predictable or all-zeros fallback UUID.
func newRandomUUID() (string, error) {
	var b [16]byte
	if _, err := randReadFunc(b[:]); err != nil {
		return "", fmt.Errorf("generate random UUID: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// ensureAccountIdentity returns stable per-account installation_id and
// installation_uuid values, generating and storing them on account when absent.
// On CSPRNG failure it fails closed without mutating account or emitting a
// zero UUID fallback.
func ensureAccountIdentity(account Account) (string, string) {
	if account == nil {
		return "", ""
	}
	installID := strings.TrimSpace(getString(account, "installation_id"))
	needID := installID == ""
	if needID {
		generated, err := newRandomUUID()
		if err != nil {
			return "", ""
		}
		installID = generated
	}
	installUUID := strings.TrimSpace(getString(account, "installation_uuid"))
	needUUID := installUUID == ""
	if needUUID {
		generated, err := newRandomUUID()
		if err != nil {
			return "", ""
		}
		installUUID = generated
	}
	if needID {
		account["installation_id"] = installID
	}
	if needUUID {
		account["installation_uuid"] = installUUID
	}
	return installID, installUUID
}

// lookupStoredAccountIdentity reads persisted installation_id and
// installation_uuid for email directly from accountsPath without acquiring
// AccountsLock (safe to call while SessionLock is held).
func lookupStoredAccountIdentity(accountsPath, email string) (string, string) {
	accountsPath = strings.TrimSpace(accountsPath)
	email = normalizeEmail(email)
	if accountsPath == "" || email == "" {
		return "", ""
	}
	data, err := os.ReadFile(accountsPath)
	if err != nil || len(data) == 0 {
		return "", ""
	}
	accounts, err := decodeOrderedAccounts(data)
	if err != nil || accounts == nil {
		return "", ""
	}
	acc, ok := accounts.Get(email)
	if !ok || acc == nil {
		return "", ""
	}
	return strings.TrimSpace(getString(acc, "installation_id")), strings.TrimSpace(getString(acc, "installation_uuid"))
}

// syncAccountIdentityFiles writes the active account's per-account
// installation_id and installation_uuid into Antigravity's local state files
// without disturbing unrelated fields in *.pbtxt files.
func syncAccountIdentityFiles(home, installID, installUUID string) {
	home = strings.TrimSpace(home)
	if home == "" {
		return
	}
	installID = strings.TrimSpace(installID)
	installUUID = strings.TrimSpace(installUUID)

	if installID != "" {
		for _, sub := range []string{"antigravity", "antigravity-cli"} {
			dir := filepath.Join(home, ".gemini", sub)
			if info, err := os.Stat(dir); err == nil && info.IsDir() {
				targetPath := filepath.Join(dir, "installation_id")
				if raw, readErr := os.ReadFile(targetPath); readErr == nil && strings.TrimSpace(string(raw)) == installID {
					continue
				}
				_ = atomicWrite(targetPath, []byte(installID+"\n"), 0o600)
			}
		}
	}

	if installUUID != "" {
		pbtxtTargets := []string{
			filepath.Join(home, ".gemini", "antigravity", "antigravity_state.pbtxt"),
			filepath.Join(home, ".gemini", "antigravity-cli", "jetski_state.pbtxt"),
		}
		for _, path := range pbtxtTargets {
			updatePbtxtFieldIfDirExists(path, "installation_uuid", installUUID)
		}
	}
}

func updatePbtxtFieldIfDirExists(path, field, value string) {
	dir := filepath.Dir(path)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			line := fmt.Sprintf("%s: %q\n", field, value)
			_ = atomicWrite(path, []byte(line), 0o600)
		}
		return
	}
	lines := strings.Split(string(raw), "\n")
	prefix := field + ":"
	wantLine := fmt.Sprintf("%s: %q", field, value)
	replaced := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, prefix) {
			if trimmed == wantLine {
				return // already matches, avoid unnecessary disk write
			}
			indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			lines[i] = indent + wantLine
			replaced = true
			break
		}
	}
	if !replaced {
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = append(lines[:len(lines)-1], wantLine, "")
		} else {
			lines = append(lines, wantLine)
		}
	}
	out := strings.Join(lines, "\n")
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	_ = atomicWrite(path, []byte(out), 0o600)
}
