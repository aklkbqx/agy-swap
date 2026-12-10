package app

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf16"
)

// CRED_MAX_CREDENTIAL_BLOB_SIZE, in bytes (wincred.h).
const windowsCredentialBlobLimit = 2560

func isAntigravityWindowsCredentialUser(user string) bool {
	switch user {
	case "antigravity", "antigravity-cli", "jetski":
		return true
	default:
		return false
	}
}

// isAntigravityWindowsCredentialTarget reports whether a Windows Credential
// Manager entry could hold an active Antigravity/Gemini CLI OAuth session,
// explicitly excluding agy-swap's own vault entries and unrelated OS credentials.
func isAntigravityWindowsCredentialTarget(targetName, userName string) bool {
	target := strings.ToLower(strings.TrimSpace(targetName))
	user := strings.ToLower(strings.TrimSpace(userName))
	if target == "" && user == "" {
		return false
	}
	if strings.Contains(target, "agy-swap") || strings.Contains(user, "agy-swap") {
		return false
	}
	for _, excludedPrefix := range []string{"git:", "vscode:", "gh:", "npm:", "docker:"} {
		if strings.HasPrefix(target, excludedPrefix) {
			return false
		}
	}
	if strings.Contains(target, "antigravity") || strings.Contains(target, "jetski") || isAntigravityWindowsCredentialUser(user) {
		return true
	}
	return strings.Contains(target, "gemini-cli") ||
		strings.HasPrefix(target, "gemini:") ||
		strings.HasPrefix(target, "gemini/")
}

// windowsCredentialTargetPriority ranks candidate Windows Credential Manager
// targets when CredEnumerateW discovers multiple valid Antigravity sessions.
func windowsCredentialTargetPriority(targetName, userName string) int {
	target := strings.ToLower(strings.TrimSpace(targetName))
	user := strings.ToLower(strings.TrimSpace(userName))
	if !isAntigravityWindowsCredentialTarget(target, user) {
		return 0
	}
	if target == "gemini:antigravity" || target == "gemini/antigravity" {
		return 3
	}
	if strings.Contains(target, "antigravity") || strings.Contains(target, "jetski") || isAntigravityWindowsCredentialUser(user) {
		return 2
	}
	return 1
}

// decodeWindowsCredentialBlob normalizes raw bytes read from Windows Credential
// Manager into a trimmed UTF-8 string. It handles plain UTF-8, UTF-8 with BOM or
// trailing NUL bytes, and UTF-16LE blobs (with or without BOM) written by Win32,
// PowerShell, Electron keytar, or keyring libraries.
func decodeWindowsCredentialBlob(blob []byte) string {
	if len(blob) == 0 {
		return ""
	}
	if len(blob) >= 2 && blob[0] == 0xFF && blob[1] == 0xFE {
		return decodeUTF16LEBytes(blob[2:])
	}
	if looksLikeUTF16LE(blob) {
		return decodeUTF16LEBytes(blob)
	}
	trimmed := bytes.TrimPrefix(blob, []byte{0xEF, 0xBB, 0xBF})
	trimmed = bytes.TrimRight(trimmed, "\x00")
	return strings.TrimSpace(string(trimmed))
}

func looksLikeUTF16LE(blob []byte) bool {
	if len(blob) < 4 || len(blob)%2 != 0 {
		return false
	}
	pairs := len(blob) / 2
	if pairs > 64 {
		pairs = 64
	}
	zeroHigh := 0
	printableLow := 0
	for i := 0; i < pairs; i++ {
		lo := blob[i*2]
		hi := blob[i*2+1]
		if hi == 0 {
			zeroHigh++
			if lo >= 0x20 && lo <= 0x7E || lo == '\t' || lo == '\r' || lo == '\n' {
				printableLow++
			}
		}
	}
	return zeroHigh >= pairs*3/4 && printableLow >= pairs*3/4
}

func decodeUTF16LEBytes(blob []byte) string {
	n := len(blob) / 2
	if n == 0 {
		return ""
	}
	u16 := make([]uint16, n)
	for i := 0; i < n; i++ {
		u16[i] = binary.LittleEndian.Uint16(blob[i*2 : i*2+2])
	}
	for len(u16) > 0 && u16[len(u16)-1] == 0 {
		u16 = u16[:len(u16)-1]
	}
	s := string(utf16.Decode(u16))
	s = strings.TrimPrefix(s, "\uFEFF")
	return strings.TrimSpace(s)
}

var errWindowsCredentialTooLarge = errors.New("Windows credential exceeds the Credential Manager size limit") //nolint:staticcheck // "Windows" is a proper noun

// Windows consumes compact JSON rather than the saved vault's base64 wrapper.
// Refresh prefers a nested ID token; promote it before removing its duplicate.
// All other provider fields are retained, and oversized data fails before writes.
func windowsSessionCredential(value string) (string, error) {
	raw := []byte(value)
	if strings.HasPrefix(value, "go-keyring-base64:") {
		var err error
		raw, err = base64.StdEncoding.DecodeString(strings.TrimPrefix(value, "go-keyring-base64:"))
		if err != nil {
			return "", errors.New("invalid session credential encoding")
		}
	}
	var decoded map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&decoded) != nil || decoded == nil {
		return "", errors.New("invalid session credential JSON")
	}
	var trailing any
	if decoder.Decode(&trailing) != io.EOF {
		return "", errors.New("trailing session credential data")
	}
	if nested := tokenObject(decoded); nested != nil {
		if id := getString(nested, "id_token"); id != "" {
			decoded["id_token"] = id
			delete(nested, "id_token")
		}
	}
	data, err := json.Marshal(decoded)
	if err != nil {
		return "", errors.New("could not encode session credential")
	}
	if len(data) > windowsCredentialBlobLimit {
		return "", errWindowsCredentialTooLarge
	}
	return string(data), nil
}
