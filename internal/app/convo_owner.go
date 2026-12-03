package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// maxConversationOwners bounds coordinator/top-level records in the owners file.
// Subagent/worker records are bounded separately so swarm/subagent churn can
// never evict coordinator ownership.
const (
	maxConversationOwners         = 500
	maxSubagentConversationOwners = 500
	maxSubagentOwnerScanParents   = 32
	maxSubagentMetaFileBytes      = 64 * 1024
)

// conversationOwnerRecord is the account that first ran a conversation. It
// holds only the id and email (plus optional subagent role), never credentials.
type conversationOwnerRecord struct {
	Email     string    `json:"email"`
	FirstSeen time.Time `json:"first_seen"`
	Subagent  bool      `json:"subagent,omitempty"`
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
	return a.recordConversationOwnerInternal(convID, email, false, true, now)
}

// recordConversationOwnerWithRole records convID ownership with an explicit
// subagent role flag so subagent/worker conversations never evict coordinator
// ownership entries.
func (a *Application) recordConversationOwnerWithRole(convID, email string, subagent bool, now time.Time) string {
	return a.recordConversationOwnerInternal(convID, email, subagent, false, now)
}

func (a *Application) recordConversationOwnerInternal(convID, email string, subagent, detectSubagent bool, now time.Time) string {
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
	if detectSubagent && !subagent {
		subagent = isKnownSubagentConversation(a.paths.Home, file.Owners, convID)
	}
	file.Owners[convID] = conversationOwnerRecord{Email: email, FirstSeen: now.UTC(), Subagent: subagent}
	pruneConversationOwnersByRole(file.Owners, maxConversationOwners, maxSubagentConversationOwners)
	if path != "" && ensurePrivateDir(filepath.Dir(path)) == nil {
		if raw, err := json.MarshalIndent(file, "", "  "); err == nil {
			_ = atomicWrite(path, append(raw, '\n'), 0o600)
		}
	}
	return email
}

func isSafeConversationIDSegment(convID string) bool {
	convID = strings.TrimSpace(convID)
	if convID == "" || convID == "." || convID == ".." {
		return false
	}
	if strings.ContainsAny(convID, `/\`) || strings.Contains(convID, "..") {
		return false
	}
	return filepath.Base(convID) == convID
}

// isKnownSubagentConversation checks whether convID appears inside a recent
// coordinator's .system_generated/subagents/*.json or swarm/members.json
// metadata (across CLI and IDE surfaces) without following symlinks or
// scanning the entire filesystem.
func isKnownSubagentConversation(home string, owners map[string]conversationOwnerRecord, convID string) bool {
	home = strings.TrimSpace(home)
	if home == "" || !isSafeConversationIDSegment(convID) || len(owners) == 0 {
		return false
	}
	if hasSwarmOrSubagents(home, convID) {
		return false
	}
	parents := make([]string, 0, len(owners))
	for id, rec := range owners {
		if rec.Subagent || id == convID || !isSafeConversationIDSegment(id) {
			continue
		}
		parents = append(parents, id)
	}
	sort.Slice(parents, func(i, j int) bool {
		ti, tj := owners[parents[i]].FirstSeen, owners[parents[j]].FirstSeen
		if ti.Equal(tj) {
			return parents[i] > parents[j]
		}
		return ti.After(tj)
	})
	if len(parents) > maxSubagentOwnerScanParents {
		parents = parents[:maxSubagentOwnerScanParents]
	}
	quotedConvID := `"` + convID + `"`
	for _, parentID := range parents {
		for _, surface := range []string{"antigravity-cli", "antigravity"} {
			sysDir := filepath.Join(home, ".gemini", surface, "brain", parentID, ".system_generated")
			subDir := filepath.Join(sysDir, "subagents")
			if info, err := os.Lstat(filepath.Join(subDir, convID+".json")); err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() {
				return true
			}
			if entries, err := os.ReadDir(subDir); err == nil {
				for _, entry := range entries {
					if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
						continue
					}
					raw, readErr := readBoundedRegularFile(filepath.Join(subDir, entry.Name()), maxSubagentMetaFileBytes)
					if readErr == nil && strings.Contains(string(raw), quotedConvID) {
						return true
					}
				}
			}
			membersPath := filepath.Join(sysDir, "swarm", "members.json")
			if raw, readErr := readBoundedRegularFile(membersPath, maxSwarmMetaBytes); readErr == nil && strings.Contains(string(raw), quotedConvID) {
				return true
			}
		}
	}
	return false
}

// pruneConversationOwners bounds owners to limit entries, always evicting
// subagent entries (oldest first) before evicting any coordinator/top-level
// ownership record.
func pruneConversationOwners(owners map[string]conversationOwnerRecord, limit int) {
	if len(owners) <= limit {
		return
	}
	ids := make([]string, 0, len(owners))
	for id := range owners {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		ri, rj := owners[ids[i]], owners[ids[j]]
		if ri.Subagent != rj.Subagent {
			return ri.Subagent // evict subagents first
		}
		if ri.FirstSeen.Equal(rj.FirstSeen) {
			return ids[i] < ids[j]
		}
		return ri.FirstSeen.Before(rj.FirstSeen)
	})
	for _, id := range ids[:len(ids)-limit] {
		delete(owners, id)
	}
}

// pruneConversationOwnersByRole enforces independent retention caps for
// coordinator and subagent records so subagent churn never evicts coordinator
// ownership even when coordinatorCount == coordLimit.
func pruneConversationOwnersByRole(owners map[string]conversationOwnerRecord, coordLimit, subagentLimit int) {
	var coords, subagents []string
	for id, rec := range owners {
		if rec.Subagent {
			subagents = append(subagents, id)
		} else {
			coords = append(coords, id)
		}
	}
	evictOldest := func(ids []string, capLimit int) {
		if len(ids) <= capLimit {
			return
		}
		sort.Slice(ids, func(i, j int) bool {
			ti, tj := owners[ids[i]].FirstSeen, owners[ids[j]].FirstSeen
			if ti.Equal(tj) {
				return ids[i] < ids[j]
			}
			return ti.Before(tj)
		})
		for _, id := range ids[:len(ids)-capLimit] {
			delete(owners, id)
		}
	}
	evictOldest(subagents, subagentLimit)
	evictOldest(coords, coordLimit)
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

// isConfirmedPaidAccount reports whether account is positively confirmed to be
// on a paid subscription tier. Fails closed (false) on nil, tierClassUnknown,
// free tier, and unpaid Pro/Ultra accounts.
func isConfirmedPaidAccount(account Account) bool {
	if account == nil {
		return false
	}
	info := resolveAccountTier(account)
	return info.Paid && info.Class != tierClassUnknown && info.Class != tierClassFree
}

// isAccountConfirmedPaid looks up email in the store and reports whether it is
// a confirmed paid account (fail-closed: missing or unreadable returns false).
func (a *Application) isAccountConfirmedPaid(email string) bool {
	if a == nil || a.store == nil || strings.TrimSpace(email) == "" {
		return false
	}
	accounts, err := a.store.Load(false)
	if err != nil || accounts == nil {
		return false
	}
	acc, ok := accounts.Get(email)
	if !ok || acc == nil {
		return false
	}
	return isConfirmedPaidAccount(acc)
}

// hasSwarmOrSubagents reports whether convID has any swarm state under
// <home>/.gemini/antigravity-cli/brain/<convID>/.system_generated/swarm
// (existing and non-empty) or any subagent descriptor JSON under
// .system_generated/subagents/*.json (also checking the IDE brain dir).
func hasSwarmOrSubagents(home, convID string) bool {
	home = strings.TrimSpace(home)
	convID = strings.TrimSpace(convID)
	if home == "" || !isSafeConversationIDSegment(convID) {
		return false
	}
	for _, surface := range []string{"antigravity-cli", "antigravity"} {
		sysDir := filepath.Join(home, ".gemini", surface, "brain", convID, ".system_generated")
		if entries, err := os.ReadDir(filepath.Join(sysDir, "swarm")); err == nil {
			for _, entry := range entries {
				if !strings.EqualFold(entry.Name(), ".DS_Store") {
					return true
				}
			}
		}
		if entries, err := os.ReadDir(filepath.Join(sysDir, "subagents")); err == nil {
			for _, entry := range entries {
				if !entry.IsDir() && strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
					return true
				}
			}
		}
	}
	return false
}

// relaunchHandoffPolicy carries all fail-closed inputs required to decide
// whether a relaunched session may use --resume or must force clean-summary.
type relaunchHandoffPolicy struct {
	Mode              string
	OwnerEmail        string
	TargetEmail       string
	AllowCrossAccount bool
	SourceAccount     Account
	TargetAccount     Account
	Home              string
	ConvID            string
}

// resolveRelaunchHandoffModeForSession enforces fail-closed account safety:
//   - Same-account (non-empty owner == target): always returns "resume",
//     preserving same-account recovery/post-reset swarm revive.
//   - Cross-account: returns "resume" ONLY when Mode == "resume",
//     AllowCrossAccount is true, BOTH SourceAccount and TargetAccount satisfy
//     isConfirmedPaidAccount, AND !hasSwarmOrSubagents(Home, ConvID).
//     Otherwise forces "clean-summary".
func resolveRelaunchHandoffModeForSession(p relaunchHandoffPolicy) string {
	owner, target := strings.TrimSpace(p.OwnerEmail), strings.TrimSpace(p.TargetEmail)
	if owner != "" && target != "" && strings.EqualFold(owner, target) {
		return "resume"
	}
	if p.Mode != "resume" || !p.AllowCrossAccount {
		return "clean-summary"
	}
	if !isConfirmedPaidAccount(p.SourceAccount) || !isConfirmedPaidAccount(p.TargetAccount) {
		return "clean-summary"
	}
	if hasSwarmOrSubagents(p.Home, p.ConvID) {
		return "clean-summary"
	}
	return "resume"
}

// resolveSessionRelaunchHandoffMode resolves source and target accounts from
// accounts (or a.store when nil) and applies resolveRelaunchHandoffModeForSession.
func (a *Application) resolveSessionRelaunchHandoffMode(
	accounts *Accounts,
	mode, ownerEmail, targetEmail, convID string,
	allowCrossAccount bool,
) string {
	owner, target := strings.TrimSpace(ownerEmail), strings.TrimSpace(targetEmail)
	if owner != "" && target != "" && strings.EqualFold(owner, target) {
		return "resume"
	}
	if accounts == nil && a != nil && a.store != nil {
		loaded, err := a.store.Load(false)
		if err == nil {
			accounts = loaded
		}
	}
	var srcAcc, dstAcc Account
	if accounts != nil {
		if owner != "" {
			srcAcc, _ = accounts.Get(owner)
		}
		if target != "" {
			dstAcc, _ = accounts.Get(target)
		}
	}
	home := ""
	if a != nil {
		home = a.paths.Home
	}
	return resolveRelaunchHandoffModeForSession(relaunchHandoffPolicy{
		Mode:              mode,
		OwnerEmail:        owner,
		TargetEmail:       target,
		AllowCrossAccount: allowCrossAccount,
		SourceAccount:     srcAcc,
		TargetAccount:     dstAcc,
		Home:              home,
		ConvID:            convID,
	})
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
