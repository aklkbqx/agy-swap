package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// maxConversationOwners bounds the owners file; the oldest records go first.
const maxConversationOwners = 500

// conversationOwnerRecord is the account that first ran a conversation. It
// holds only the id and email, never credentials.
type conversationOwnerRecord struct {
	Email     string    `json:"email"`
	FirstSeen time.Time `json:"first_seen"`
}

type conversationOwnersFile struct {
	Version int                                `json:"version"`
	Owners  map[string]conversationOwnerRecord `json:"owners"`
}

func conversationOwnersPath(configDir string) string {
	if strings.TrimSpace(configDir) == "" {
		return ""
	}
	return filepath.Join(configDir, "conversation-owners-v1.json")
}

func conversationOwnersLockPath(configDir string) string {
	path := conversationOwnersPath(configDir)
	if path == "" {
		return ""
	}
	return path + ".lock"
}

func (a *Application) loadConversationOwners() conversationOwnersFile {
	file := conversationOwnersFile{Version: 1, Owners: map[string]conversationOwnerRecord{}}
	path := conversationOwnersPath(a.paths.ConfigDir)
	if path == "" {
		return file
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return file
	}
	var parsed conversationOwnersFile
	if json.Unmarshal(raw, &parsed) != nil || parsed.Owners == nil {
		return file
	}
	parsed.Version = 1
	return parsed
}

// conversationOwner returns the account that owns convID, or "" when unknown.
func (a *Application) conversationOwner(convID string) string {
	convID = strings.TrimSpace(convID)
	if convID == "" {
		return ""
	}
	return a.loadConversationOwners().Owners[convID].Email
}

// recordConversationOwner marks email as the owner of convID unless another
// account already owns it, and returns the owner. The first account to run a
// conversation keeps it: a later account never takes it over.
func (a *Application) recordConversationOwner(convID, email string, now time.Time) string {
	convID = strings.TrimSpace(convID)
	email = strings.ToLower(strings.TrimSpace(email))
	if convID == "" {
		return ""
	}
	path := conversationOwnersPath(a.paths.ConfigDir)
	if lockPath := conversationOwnersLockPath(a.paths.ConfigDir); lockPath != "" {
		if ensurePrivateDir(filepath.Dir(lockPath)) == nil {
			if lock, err := acquireFileLock(lockPath); err == nil {
				defer func() { _ = lock.Close() }()
			}
		}
	}
	file := a.loadConversationOwners()
	if existing := file.Owners[convID].Email; existing != "" {
		return existing
	}
	if email == "" {
		return ""
	}
	file.Owners[convID] = conversationOwnerRecord{Email: email, FirstSeen: now.UTC()}
	pruneConversationOwners(file.Owners, maxConversationOwners)
	if path != "" && ensurePrivateDir(filepath.Dir(path)) == nil {
		if raw, err := json.MarshalIndent(file, "", "  "); err == nil {
			_ = atomicWrite(path, append(raw, '\n'), 0o600)
		}
	}
	return email
}

func pruneConversationOwners(owners map[string]conversationOwnerRecord, limit int) {
	if len(owners) <= limit {
		return
	}
	ids := make([]string, 0, len(owners))
	for id := range owners {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		ti, tj := owners[ids[i]].FirstSeen, owners[ids[j]].FirstSeen
		if ti.Equal(tj) {
			return ids[i] < ids[j]
		}
		return ti.Before(tj)
	})
	for _, id := range ids[:len(ids)-limit] {
		delete(owners, id)
	}
}

// relaunchHandoffMode picks how the next launch continues the conversation.
// Same-account recovery always resumes the owning conversation regardless of
// mode; cross-account resume requires handoff_mode=resume and explicit opt-in.
func relaunchHandoffMode(mode, owner, target string, allowCrossAccount bool) string {
	return resolveRelaunchHandoffMode(mode, owner, target, allowCrossAccount, false)
}

// resolveRelaunchHandoffMode picks the relaunch handoff mode with tier safety:
//   - Same-account (owner == target, non-empty): always returns "resume" even
//     when mode is "clean-summary", so retries/refreshes preserve session cache.
//   - Cross-account: returns "resume" only when mode == "resume",
//     allowCrossAccount is true, and targetIsFreeTier is false; Free-tier
//     targets always fall back to "clean-summary".
func resolveRelaunchHandoffMode(mode, owner, target string, allowCrossAccount, targetIsFreeTier bool) string {
	owner, target = strings.TrimSpace(owner), strings.TrimSpace(target)
	if owner != "" && target != "" && strings.EqualFold(owner, target) {
		return "resume"
	}
	if mode == "resume" && allowCrossAccount && !targetIsFreeTier {
		return "resume"
	}
	return "clean-summary"
}

// isAccountFreeTier reports whether the stored account for email resolves to
// the Free tier, returning false when unknown or missing.
func (a *Application) isAccountFreeTier(email string) bool {
	if a == nil || a.store == nil || strings.TrimSpace(email) == "" {
		return false
	}
	accounts, err := a.store.Load(false)
	if err != nil || accounts == nil {
		return false
	}
	acc, ok := accounts.Get(email)
	if !ok {
		return false
	}
	return accountIsFreeTier(acc)
}

// resumeHandoffWarning returns the warning for a resume setup that can move a
// conversation to another account, or "" when resume stays on the owner.
func resumeHandoffWarning(cfg AutoSwapConfig) string {
	if cfg.HandoffMode != "resume" || !cfg.AllowCrossAccountResume {
		return ""
	}
	return "auto_swap.handoff_mode=resume with allow_cross_account_resume=true reuses conversation trajectory across accounts; prefer clean-summary"
}
