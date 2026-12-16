package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// AccountVault stores long-lived account tokens outside accounts.json. The
// file keeps only metadata and a stable reference, so backups and diagnostics
// do not accidentally expose bearer credentials.
type AccountVault interface {
	Get(context.Context, string) (string, bool)
	Set(context.Context, string, string) bool
	Delete(context.Context, string) bool
}

// BatchAccountVault is an optional capability for vaults that persist multiple
// secrets under one file lock and a single atomic write.
type BatchAccountVault interface {
	SetMany(ctx context.Context, entries map[string]string) map[string]bool
}

// PresenceAccountVault is an optional capability for vaults that check token
// presence without decrypting values or hitting OS fallbacks unnecessarily.
type PresenceAccountVault interface {
	Has(ctx context.Context, ref string) bool
}

func vaultHas(ctx context.Context, v AccountVault, ref string) bool {
	ref = strings.TrimSpace(ref)
	if v == nil || ref == "" {
		return false
	}
	if p, ok := v.(PresenceAccountVault); ok {
		return p.Has(ctx, ref)
	}
	val, ok := v.Get(ctx, ref)
	return ok && val != ""
}

func vaultSetMany(ctx context.Context, v AccountVault, entries map[string]string) map[string]bool {
	if len(entries) == 0 {
		return map[string]bool{}
	}
	if v == nil {
		results := make(map[string]bool, len(entries))
		for k := range entries {
			results[k] = false
		}
		return results
	}
	if b, ok := v.(BatchAccountVault); ok {
		return b.SetMany(ctx, entries)
	}
	results := make(map[string]bool, len(entries))
	for ref, token := range entries {
		results[ref] = v.Set(ctx, ref, token)
	}
	return results
}

type osAccountVault struct{}

func (osAccountVault) Get(ctx context.Context, ref string) (string, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", false
	}
	value := platformVaultGet(ctx, ref)
	return value, value != ""
}

func (osAccountVault) Set(ctx context.Context, ref, token string) bool {
	return strings.TrimSpace(ref) != "" && token != "" && platformVaultSet(ctx, ref, token)
}

func (osAccountVault) Delete(ctx context.Context, ref string) bool {
	if strings.TrimSpace(ref) == "" {
		return true
	}
	return platformVaultDelete(ctx, ref)
}

type fileAccountVault struct {
	path           string
	mu             sync.Mutex
	cached         map[string]string
	cachedPlain    map[string]string
	cachedFileInfo os.FileInfo
	protect        func(string) string
	unprotect      func(string) (string, bool)
}

func NewFileAccountVault(path string) AccountVault {
	return &fileAccountVault{path: path}
}

func (v *fileAccountVault) lockPath() string {
	return v.path + ".lock"
}

func (v *fileAccountVault) protectValue(plain string) string {
	if v.protect != nil {
		return v.protect(plain)
	}
	return protectVaultValue(plain)
}

func (v *fileAccountVault) unprotectValue(stored string) (string, bool) {
	if v.unprotect != nil {
		return v.unprotect(stored)
	}
	return unprotectVaultValue(stored)
}

func (v *fileAccountVault) updateCacheWithPlain(m map[string]string, knownPlain map[string]string) {
	info, err := os.Stat(v.path)
	if err != nil {
		v.cached = nil
		v.cachedPlain = nil
		v.cachedFileInfo = nil
		return
	}
	clone := make(map[string]string, len(m))
	nextPlain := make(map[string]string, len(m))
	for k, rawVal := range m {
		clone[k] = rawVal
		if plain, ok := knownPlain[k]; ok && plain != "" {
			nextPlain[k] = plain
		} else if oldRaw, existed := v.cached[k]; existed && oldRaw == rawVal {
			if oldPlain, ok := v.cachedPlain[k]; ok && oldPlain != "" {
				nextPlain[k] = oldPlain
			}
		}
	}
	v.cached = clone
	v.cachedPlain = nextPlain
	v.cachedFileInfo = info
}

func (v *fileAccountVault) cacheMatchesLocked(info os.FileInfo) bool {
	return v.cached != nil &&
		v.cachedFileInfo != nil &&
		os.SameFile(info, v.cachedFileInfo) &&
		info.ModTime().Equal(v.cachedFileInfo.ModTime()) &&
		info.Size() == v.cachedFileInfo.Size()
}

func (v *fileAccountVault) checkVaultFileLocked() error {
	info, err := os.Lstat(v.path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("refusing symlinked or non-regular vault file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		if chErr := os.Chmod(v.path, 0o600); chErr != nil {
			return fmt.Errorf("vault file has unsafe permissions (%04o): %w", info.Mode().Perm(), chErr)
		}
	}
	return nil
}

func (v *fileAccountVault) ensureLoadedLocked() bool {
	info, statErr := os.Lstat(v.path)
	if errors.Is(statErr, os.ErrNotExist) {
		v.cached = nil
		v.cachedPlain = nil
		v.cachedFileInfo = nil
		return false
	}
	if statErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		v.cached = nil
		v.cachedPlain = nil
		v.cachedFileInfo = nil
		return false
	}
	if v.cacheMatchesLocked(info) {
		return true
	}
	lock, err := v.fileLock(false)
	if err != nil {
		return false
	}
	defer func() { _ = lock.Close() }()
	m, err := v.readMap()
	if err != nil {
		return false
	}
	v.updateCacheWithPlain(m, nil)
	return v.cached != nil
}

// fileLock serializes readers and writers across processes. create is set for
// mutations so the config directory exists; lookups leave a missing directory
// untouched and report the entry as absent.
func (v *fileAccountVault) fileLock(create bool) (*fileLock, error) {
	dir := filepath.Dir(v.path)
	if create {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		_ = os.Chmod(dir, 0o700)
	} else if _, err := os.Stat(dir); err != nil {
		return nil, err
	}
	return acquireFileLock(v.lockPath())
}

// readMap distinguishes a missing vault from a vault that cannot be trusted.
// A missing or empty file is an empty map. Corrupt JSON and permission errors
// fail closed so a later write cannot replace every saved token.
func (v *fileAccountVault) readMap() (map[string]string, error) {
	if err := v.checkVaultFileLocked(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	data, err := os.ReadFile(v.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]string{}, nil
	}
	var decoded map[string]string
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, err
	}
	if decoded == nil {
		return map[string]string{}, nil
	}
	return decoded, nil
}

func (v *fileAccountVault) writeMapWithPlain(m map[string]string, knownPlain map[string]string) error {
	if err := v.checkVaultFileLocked(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if m == nil {
		m = map[string]string{}
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := atomicWrite(v.path, data, 0o600); err != nil {
		return err
	}
	v.updateCacheWithPlain(m, knownPlain)
	return nil
}

func (v *fileAccountVault) Has(_ context.Context, ref string) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.ensureLoadedLocked() {
		return false
	}
	val, ok := v.cached[ref]
	return ok && val != ""
}

func (v *fileAccountVault) Get(_ context.Context, ref string) (string, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.ensureLoadedLocked() {
		return "", false
	}
	val, ok := v.cached[ref]
	if !ok || val == "" {
		return "", false
	}
	if plain, cached := v.cachedPlain[ref]; cached && plain != "" {
		return plain, true
	}
	plain, ok := v.unprotectValue(val)
	if ok && plain != "" {
		if v.cachedPlain == nil {
			v.cachedPlain = make(map[string]string)
		}
		v.cachedPlain[ref] = plain
		return plain, true
	}
	return "", false
}

func (v *fileAccountVault) Set(_ context.Context, ref, token string) bool {
	ref = strings.TrimSpace(ref)
	token = strings.TrimSpace(token)
	if ref == "" || token == "" {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	lock, err := v.fileLock(true)
	if err != nil {
		return false
	}
	defer func() { _ = lock.Close() }()
	m, err := v.readMap()
	if err != nil {
		return false
	}
	protected := v.protectValue(token)
	if protected == "" {
		return false
	}
	m[ref] = protected
	return v.writeMapWithPlain(m, map[string]string{ref: token}) == nil
}

func (v *fileAccountVault) SetMany(_ context.Context, entries map[string]string) map[string]bool {
	results := make(map[string]bool, len(entries))
	if len(entries) == 0 {
		return results
	}
	valid := make(map[string]string, len(entries))
	origKeys := make([]string, 0, len(entries))
	for origRef, rawToken := range entries {
		ref := strings.TrimSpace(origRef)
		token := strings.TrimSpace(rawToken)
		if ref == "" || token == "" {
			results[origRef] = false
			continue
		}
		valid[ref] = token
		origKeys = append(origKeys, origRef)
	}
	if len(valid) == 0 {
		return results
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	lock, err := v.fileLock(true)
	if err != nil {
		return results
	}
	defer func() { _ = lock.Close() }()
	m, err := v.readMap()
	if err != nil {
		return results
	}
	succeeded := make(map[string]string, len(valid))
	protectedOK := make([]string, 0, len(origKeys))
	for idx, origRef := range origKeys {
		ref := strings.TrimSpace(origRef)
		token := valid[ref]
		prot := v.protectValue(token)
		if prot == "" {
			results[origRef] = false
			continue
		}
		m[ref] = prot
		succeeded[ref] = token
		protectedOK = append(protectedOK, origKeys[idx])
	}
	if len(succeeded) == 0 {
		return results
	}
	if v.writeMapWithPlain(m, succeeded) != nil {
		return results
	}
	for _, origRef := range protectedOK {
		results[origRef] = true
	}
	return results
}

func (v *fileAccountVault) Delete(_ context.Context, ref string) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return true
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	lock, err := v.fileLock(true)
	if err != nil {
		return false
	}
	defer func() { _ = lock.Close() }()
	m, err := v.readMap()
	if err != nil {
		return false
	}
	if _, ok := m[ref]; !ok {
		return true
	}
	delete(m, ref)
	return v.writeMapWithPlain(m, nil) == nil
}

type hybridVault struct {
	mu              sync.Mutex
	primary         AccountVault
	fallback        AccountVault
	fallbackChecked map[string]bool
	refMu           map[string]*sync.Mutex
}

func (h *hybridVault) lockRef(ref string) func() {
	h.mu.Lock()
	if h.refMu == nil {
		h.refMu = make(map[string]*sync.Mutex)
	}
	m, ok := h.refMu[ref]
	if !ok {
		m = &sync.Mutex{}
		h.refMu[ref] = m
	}
	h.mu.Unlock()
	m.Lock()
	return m.Unlock
}

func (h *hybridVault) Has(ctx context.Context, ref string) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return false
	}
	if vaultHas(ctx, h.primary, ref) {
		return true
	}
	if h.fallback != nil {
		unlock := h.lockRef(ref)
		defer unlock()
		if vaultHas(ctx, h.primary, ref) {
			return true
		}
		h.mu.Lock()
		alreadyChecked := h.fallbackChecked[ref]
		h.mu.Unlock()
		if alreadyChecked {
			return false
		}
		if vaultHas(ctx, h.fallback, ref) {
			return true
		}
		h.mu.Lock()
		if h.fallbackChecked == nil {
			h.fallbackChecked = make(map[string]bool)
		}
		h.fallbackChecked[ref] = true
		h.mu.Unlock()
	}
	return false
}

func (h *hybridVault) Get(ctx context.Context, ref string) (string, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", false
	}
	if val, ok := h.primary.Get(ctx, ref); ok && val != "" {
		return val, true
	}
	if h.fallback != nil {
		unlock := h.lockRef(ref)
		defer unlock()
		if val, ok := h.primary.Get(ctx, ref); ok && val != "" {
			return val, true
		}
		h.mu.Lock()
		alreadyChecked := h.fallbackChecked[ref]
		h.mu.Unlock()
		if alreadyChecked {
			return "", false
		}
		if val, ok := h.fallback.Get(ctx, ref); ok && val != "" {
			if h.primary.Set(ctx, ref, val) {
				_ = h.fallback.Delete(ctx, ref)
			}
			return val, true
		}
		h.mu.Lock()
		if h.fallbackChecked == nil {
			h.fallbackChecked = make(map[string]bool)
		}
		h.fallbackChecked[ref] = true
		h.mu.Unlock()
	}
	return "", false
}

func (h *hybridVault) Set(ctx context.Context, ref, token string) bool {
	ref = strings.TrimSpace(ref)
	h.mu.Lock()
	delete(h.fallbackChecked, ref)
	h.mu.Unlock()
	return h.primary.Set(ctx, ref, token)
}

func (h *hybridVault) SetMany(ctx context.Context, entries map[string]string) map[string]bool {
	if len(entries) == 0 {
		return map[string]bool{}
	}
	h.mu.Lock()
	for ref := range entries {
		delete(h.fallbackChecked, strings.TrimSpace(ref))
	}
	h.mu.Unlock()
	return vaultSetMany(ctx, h.primary, entries)
}

func (h *hybridVault) Delete(ctx context.Context, ref string) bool {
	ref = strings.TrimSpace(ref)
	h.mu.Lock()
	delete(h.fallbackChecked, ref)
	h.mu.Unlock()
	pOk := h.primary.Delete(ctx, ref)
	fOk := true
	if h.fallback != nil {
		fOk = h.fallback.Delete(ctx, ref)
	}
	return pOk && fOk
}

func NewAccountVault(paths ...Paths) AccountVault {
	var p Paths
	if len(paths) > 0 {
		p = paths[0]
	} else {
		p, _ = defaultPaths()
	}
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("AGY_SWAP_VAULT")))
	if mode == "keychain" || mode == "os" {
		return osAccountVault{}
	}
	configDir := p.ConfigDir
	if configDir == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			configDir = filepath.Join(home, ".gemini", "agy-swap")
		}
	}
	vaultPath := filepath.Join(configDir, "vault.json")
	fileVault := NewFileAccountVault(vaultPath)
	if mode == "file" {
		return fileVault
	}
	return &hybridVault{primary: fileVault, fallback: osAccountVault{}}
}

// describeVault names where saved account tokens live, for doctor and docs.
func describeVault(v AccountVault) string {
	switch vault := v.(type) {
	case *hybridVault:
		if file, ok := vault.primary.(*fileAccountVault); ok {
			return file.path + " (0600, not encrypted); OS credential store read only for older tokens"
		}
	case *fileAccountVault:
		return vault.path + " (0600, not encrypted)"
	case osAccountVault:
		return "OS credential store (AGY_SWAP_VAULT=keychain)"
	}
	return "custom vault"
}

func accountSecretRef(email string) string {
	email = normalizeEmail(email)
	if email == "" {
		return ""
	}
	return "account:" + email
}

func hashToken(token string) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func rememberTokenExpiry(account Account, token string) {
	if refresh := tokenRefreshToken(token); refresh != "" {
		account["refresh_hash"] = hashToken(refresh)
	} else {
		delete(account, "refresh_hash")
	}
	if access := tokenAccessToken(token); access != "" {
		account["access_hash"] = hashToken(access)
	} else {
		delete(account, "access_hash")
	}
	inner := tokenObject(decodeToken(token))
	if inner == nil {
		delete(account, "access_expires_at")
		return
	}
	expiry, ok := tokenExpiry(inner)
	if !ok {
		delete(account, "access_expires_at")
		return
	}
	account["access_expires_at"] = isoTime(expiry)
}

var errVaultEntryUnavailable = errors.New("secret vault entry is unavailable")

func accountToken(ctx context.Context, account Account, vault AccountVault) (string, error) {
	if ref := getString(account, "secret_ref"); ref != "" {
		if vault == nil {
			return "", fmt.Errorf("account secret vault is unavailable")
		}
		if token, ok := vault.Get(ctx, ref); ok && token != "" {
			return token, nil
		}
		// If ref has legacy nonce suffix (e.g. account:email:nonce), try deterministic ref as well
		email := getString(account, "email")
		if detRef := accountSecretRef(email); detRef != "" && detRef != ref {
			if token, ok := vault.Get(ctx, detRef); ok && token != "" {
				return token, nil
			}
		}
		return "", fmt.Errorf("%w: %q", errVaultEntryUnavailable, ref)
	}
	if token := getString(account, "token_data"); token != "" {
		return token, nil
	}
	return "", fmt.Errorf("account has no saved token")
}

func (a *Application) accountToken(ctx context.Context, account Account) (string, error) {
	return accountToken(ctx, account, a.vault)
}

// saveAccountSecret writes token into the deterministic vault entry and updates
// account metadata. The returned reference is the previous vault entry, which
// the caller must delete only after accounts.json has been saved. A false
// result means the token stayed in token_data and nothing should be deleted.
func (a *Application) saveAccountSecret(ctx context.Context, account Account, token string) (string, bool) {
	var vault AccountVault
	if a != nil {
		vault = a.vault
	}
	return saveAccountSecretWithVault(ctx, vault, account, token)
}

func saveAccountSecretWithVault(ctx context.Context, vault AccountVault, account Account, token string) (string, bool) {
	email := getString(account, "email")
	token = strings.TrimSpace(token)
	refreshHash := hashToken(tokenRefreshToken(token))
	if email == "" || vault == nil || token == "" {
		if token != "" {
			account["token_data"] = token
			account["token_hash"] = hashToken(token)
			if refreshHash != "" {
				account["refresh_hash"] = refreshHash
			}
			rememberTokenExpiry(account, token)
		}
		delete(account, "secret_ref")
		return "", false
	}
	oldRef := getString(account, "secret_ref")
	ref := accountSecretRef(email)
	if !vault.Set(ctx, ref, token) {
		// Fail closed when a vault is configured: never overwrite secret_ref
		// with plaintext token_data.
		return "", false
	}
	account["secret_ref"] = ref
	account["token_hash"] = hashToken(token)
	if refreshHash != "" {
		account["refresh_hash"] = refreshHash
	}
	rememberTokenExpiry(account, token)
	delete(account, "token_data")
	if oldRef != "" && oldRef != ref {
		return oldRef, true
	}
	return "", true
}

func (a *Application) deleteReplacedSecrets(ctx context.Context, refs []string) {
	if a == nil {
		return
	}
	deleteReplacedSecretsWithVault(ctx, a.vault, refs)
}

func deleteReplacedSecretsWithVault(ctx context.Context, vault AccountVault, refs []string) {
	if vault == nil {
		return
	}
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		_ = vault.Delete(ctx, ref)
	}
}

func captureSecretFields(account Account) map[string]any {
	saved := make(map[string]any, 6)
	for _, key := range []string{"secret_ref", "token_hash", "refresh_hash", "access_hash", "token_data", "access_expires_at"} {
		if value, ok := account[key]; ok {
			saved[key] = value
		}
	}
	return saved
}

func restoreSecretFields(account Account, saved map[string]any) {
	for _, key := range []string{"secret_ref", "token_hash", "refresh_hash", "access_hash", "token_data", "access_expires_at"} {
		if value, ok := saved[key]; ok {
			account[key] = value
			continue
		}
		delete(account, key)
	}
}

func (a *Application) migrateVaultAccounts(ctx context.Context, accounts *Accounts) bool {
	if accounts == nil || accounts.Len() == 0 || a.vault == nil {
		return false
	}
	changed := false
	var replaced []string
	previous := make(map[string]map[string]any, accounts.Len())
	for _, email := range accounts.Order {
		acc := accounts.ByEmail[email]
		detRef := accountSecretRef(email)
		oldRef := getString(acc, "secret_ref")
		tokenHash := getString(acc, "token_hash")

		if oldRef != "" && (oldRef != detRef || tokenHash == "") {
			token, err := a.accountToken(ctx, acc)
			if err != nil || token == "" {
				continue
			}
			// Keep the live reference until the new copy and accounts.json both succeed.
			if !a.vault.Set(ctx, detRef, token) {
				continue
			}
			previous[email] = captureSecretFields(acc)
			acc["secret_ref"] = detRef
			acc["token_hash"] = hashToken(token)
			rememberTokenExpiry(acc, token)
			delete(acc, "token_data")
			changed = true
			if oldRef != detRef {
				replaced = append(replaced, oldRef)
			}
			continue
		}
		if oldRef == "" {
			token := getString(acc, "token_data")
			if token == "" {
				continue
			}
			previous[email] = captureSecretFields(acc)
			old, ok := a.saveAccountSecret(ctx, acc, token)
			if !ok {
				restoreSecretFields(acc, previous[email])
				delete(previous, email)
				continue
			}
			changed = true
			if old != "" {
				replaced = append(replaced, old)
			}
		}
	}
	if !changed {
		return false
	}
	if a.store == nil {
		for email, saved := range previous {
			restoreSecretFields(accounts.ByEmail[email], saved)
		}
		return false
	}
	if err := a.store.Save(accounts); err != nil {
		for email, saved := range previous {
			restoreSecretFields(accounts.ByEmail[email], saved)
		}
		return false
	}
	a.deleteReplacedSecrets(ctx, replaced)
	return true
}
