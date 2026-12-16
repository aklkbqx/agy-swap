package hud

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	gitActiveTTL     = 1 * time.Second
	gitDirtyTTL      = 1500 * time.Millisecond
	gitIdleCleanTTL  = 8 * time.Second
	coldGitBudget    = 120 * time.Millisecond
	gitTimeout       = 1500 * time.Millisecond
	revTimeout       = 500 * time.Millisecond
	gitLockStaleAge  = 5 * time.Second
	maxGitCacheFiles = 48
)

// gitAsyncRefresher is invoked on stale/cold git cache misses; overridden in unit tests.
var gitAsyncRefresher = defaultAsyncGitRefresh

func loadGitStatus(data *StatusLineData, stateDir string, now time.Time, getenv func(string) string) GitDetail {
	return loadGitStatusWithProfile(data, stateDir, now, getenv, GitRefreshAdaptive)
}

func loadGitStatusWithProfile(data *StatusLineData, stateDir string, now time.Time, getenv func(string) string, profile GitRefreshProfile) GitDetail {
	var detail GitDetail
	if data.VCS != nil {
		detail.Branch = strings.TrimSpace(data.VCS.Branch)
		detail.Dirty = data.VCS.Dirty
	}

	dir := resolveGitWorkspaceDir(data, getenv)
	if dir == "" {
		return detail
	}

	repoRoot, gitDir, commonDir, isWorktree, isRepo := resolveGitDir(dir)
	if !isRepo {
		return detail
	}

	cleanDir := filepath.Clean(dir)
	headBranch, refRelPath := readHeadInfo(gitDir)
	fp := gitFingerprint(repoRoot, cleanDir, gitDir, commonDir, refRelPath)

	cacheDir := filepath.Join(stateDir, "git")
	cachePath := filepath.Join(cacheDir, shortHash(cleanDir)+".json")

	syncMode := envBoolOverride(getenv, "AGY_STATUSLINE_SYNC_GIT", normalizeGitRefresh(profile) == GitRefreshSync)
	cached, hasCached := readGitCache(cachePath)
	if hasCached {
		probedAt := time.Unix(0, cached.ProbedAt)
		ttl := effectiveGitTTLWithProfile(data, cached.Detail, getenv, profile)
		ttlFresh := cached.ProbedAt > 0 && now.Sub(probedAt) >= 0 && now.Sub(probedAt) < ttl
		fpFresh := cached.Fingerprint != "" && cached.Fingerprint == fp
		vcsDirtyChanged := data.VCS != nil && data.VCS.Dirty != cached.Detail.Dirty
		dirtyTurnedOn := data.VCS != nil && data.VCS.Dirty && !cached.Detail.Dirty
		if ttlFresh && fpFresh && !vcsDirtyChanged {
			return cached.Detail
		}
		if !syncMode {
			// Stale-while-revalidate: never block the render hot path on git status.
			res := cached.Detail
			res.IsWorktree = isWorktree
			if !fpFresh && headBranch != "" {
				// Reflect branch switches immediately on frame 0 via .git/HEAD.
				res.Branch = headBranch
			}
			if dirtyTurnedOn {
				res.Dirty = true
			}
			gitAsyncRefresher(stateDir, cleanDir)
			return res
		}
	}

	budget := coldGitBudget
	if syncMode {
		budget = gitTimeout
	}
	probed, ok := probeGitPorcelainInternal(cleanDir, budget, isWorktree)
	if ok {
		writeJSONAtomic(cacheDir, cachePath, gitCacheEntry{
			Detail:      probed,
			Fingerprint: fp,
			ProbedAt:    now.UnixNano(),
		})
		if !hasCached {
			pruneGitCacheFiles(cacheDir, maxGitCacheFiles)
		}
		return probed
	}

	// Cold probe exceeded the fast budget (e.g. huge monorepo): return instant HEAD info
	// and let the detached background helper populate the cache for the next render.
	if headBranch != "" {
		detail.Branch = headBranch
	}
	detail.IsWorktree = isWorktree
	if !syncMode {
		gitAsyncRefresher(stateDir, cleanDir)
	}
	return detail
}

func effectiveGitTTLWithProfile(data *StatusLineData, detail GitDetail, getenv func(string) string, profile GitRefreshProfile) time.Duration {
	if getenv != nil {
		if raw := strings.TrimSpace(getenv("AGY_STATUSLINE_GIT_TTL_MS")); raw != "" {
			if ms, err := strconv.Atoi(raw); err == nil && ms >= 250 {
				return time.Duration(ms) * time.Millisecond
			}
		}
	}
	var activeTTL, dirtyTTL, cleanTTL time.Duration
	switch normalizeGitRefresh(profile) {
	case GitRefreshFast:
		activeTTL, dirtyTTL, cleanTTL = 500*time.Millisecond, 1*time.Second, 4*time.Second
	case GitRefreshBattery:
		activeTTL, dirtyTTL, cleanTTL = 3*time.Second, 5*time.Second, 15*time.Second
	default:
		activeTTL, dirtyTTL, cleanTTL = gitActiveTTL, gitDirtyTTL, gitIdleCleanTTL
	}
	if data != nil && isWorkingState(data.AgentState) {
		return activeTTL
	}
	if detail.Dirty {
		return dirtyTTL
	}
	return cleanTTL
}

func resolveGitWorkspaceDir(data *StatusLineData, getenv func(string) string) string {
	dir := ""
	if data.Workspace != nil {
		dir = strings.TrimSpace(data.Workspace.CurrentDir)
	}
	if dir == "" {
		dir = strings.TrimSpace(data.CWD)
	}
	if dir == "" {
		return ""
	}
	home := ""
	if getenv != nil {
		home = strings.TrimSpace(getenv("HOME"))
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home != "" && filepath.Clean(dir) == filepath.Clean(home) {
		if _, err := os.Stat(filepath.Join(home, ".git")); err != nil {
			return ""
		}
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return ""
	}
	return dir
}

// RefreshGitCacheLocked probes dir with the full git timeout and writes the git cache
// atomically, deduplicated via a per-repo lock file.
func RefreshGitCacheLocked(stateDir, dir string, now time.Time) bool {
	stateDir = strings.TrimSpace(stateDir)
	dir = strings.TrimSpace(dir)
	if stateDir == "" || dir == "" {
		return false
	}
	cleanDir := filepath.Clean(dir)
	cacheDir := filepath.Join(stateDir, "git")
	key := shortHash(cleanDir)
	lockPath := filepath.Join(cacheDir, key+".lock")

	release, ok := tryAcquireLock(lockPath, gitLockStaleAge)
	if !ok {
		return false
	}
	defer release()

	repoRoot, gitDir, commonDir, isWorktree, isRepo := resolveGitDir(cleanDir)
	if !isRepo {
		return false
	}
	// Capture fingerprint BEFORE probing so concurrent git mutations during the probe
	// still invalidate on the next render.
	_, refRelPath := readHeadInfo(gitDir)
	fp := gitFingerprint(repoRoot, cleanDir, gitDir, commonDir, refRelPath)

	probed, ok := probeGitPorcelainInternal(cleanDir, gitTimeout, isWorktree)
	if !ok {
		return false
	}
	cachePath := filepath.Join(cacheDir, key+".json")
	writeJSONAtomic(cacheDir, cachePath, gitCacheEntry{
		Detail:      probed,
		Fingerprint: fp,
		ProbedAt:    now.UnixNano(),
	})
	return true
}

func defaultAsyncGitRefresh(stateDir, dir string) {
	if stateDir == "" || dir == "" {
		return
	}
	lockPath := filepath.Join(stateDir, "git", shortHash(filepath.Clean(dir))+".lock")
	if isLockHeld(lockPath, gitLockStaleAge) {
		return
	}
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		return
	}
	base := strings.ToLower(filepath.Base(exe))
	if strings.HasSuffix(base, ".test") || strings.HasSuffix(base, ".test.exe") {
		return
	}
	var cmd *exec.Cmd
	if strings.Contains(base, "agy-swap") {
		cmd = exec.Command(exe, "statusline", "_refresh-git", stateDir, dir)
	} else {
		cmd = exec.Command(exe, "_refresh-git", stateDir, dir)
	}
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	detachCmd(cmd)
	_ = cmd.Start()
}

func readGitCache(cachePath string) (gitCacheEntry, bool) {
	raw, err := os.ReadFile(cachePath)
	if err != nil {
		return gitCacheEntry{}, false
	}
	var entry gitCacheEntry
	if err := json.Unmarshal(raw, &entry); err == nil && entry.Detail.Probed {
		if entry.ProbedAt <= 0 {
			if st, statErr := os.Stat(cachePath); statErr == nil {
				entry.ProbedAt = st.ModTime().UnixNano()
			}
		}
		return entry, true
	}
	// Legacy format fallback: raw GitDetail JSON without wrapper.
	var legacy GitDetail
	if err := json.Unmarshal(raw, &legacy); err == nil && legacy.Probed {
		var modNano int64
		if st, statErr := os.Stat(cachePath); statErr == nil {
			modNano = st.ModTime().UnixNano()
		}
		return gitCacheEntry{
			Detail:   legacy,
			ProbedAt: modNano,
		}, true
	}
	return gitCacheEntry{}, false
}

// ProbeGitPorcelain queries git status using porcelain v2 with optional locks disabled.
func ProbeGitPorcelain(dir string) (GitDetail, bool) {
	return probeGitPorcelainInternal(dir, gitTimeout, detectLinkedWorktree(dir))
}

func probeGitPorcelainInternal(dir string, timeout time.Duration, isWorktree bool) (GitDetail, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "git", "-c", "core.fsmonitor=false", "-c", "gc.auto=0", "-C", dir, "--no-optional-locks", "status", "--porcelain=v2", "--branch")
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return GitDetail{}, false
	}

	detail := GitDetail{
		Probed:     true,
		IsWorktree: isWorktree,
	}
	var branchOID string
	for _, line := range strings.Split(string(out), "\n") {
		switch {
		case strings.HasPrefix(line, "# branch.oid "):
			branchOID = strings.TrimSpace(strings.TrimPrefix(line, "# branch.oid "))
		case strings.HasPrefix(line, "# branch.head "):
			detail.Branch = strings.TrimSpace(strings.TrimPrefix(line, "# branch.head "))
		case strings.HasPrefix(line, "# branch.ab "):
			ab := strings.TrimPrefix(line, "# branch.ab ")
			for _, field := range strings.Fields(ab) {
				if strings.HasPrefix(field, "+") {
					detail.Ahead, _ = strconv.Atoi(field[1:])
				} else if strings.HasPrefix(field, "-") {
					detail.Behind, _ = strconv.Atoi(field[1:])
				}
			}
		case strings.HasPrefix(line, "1 ") || strings.HasPrefix(line, "2 "):
			if len(line) >= 4 {
				if line[2] != '.' {
					detail.Staged++
				}
				if line[3] != '.' {
					detail.Modified++
				}
			}
		case strings.HasPrefix(line, "u "):
			detail.Conflicts++
		case strings.HasPrefix(line, "? "):
			detail.Untracked++
		}
	}

	if detail.Branch == "(detached)" {
		if len(branchOID) >= 7 && branchOID != "(initial)" {
			detail.Branch = "@" + branchOID[:7]
		} else {
			rctx, rcancel := context.WithTimeout(context.Background(), revTimeout)
			defer rcancel()
			rcmd := exec.CommandContext(rctx, "git", "-c", "core.fsmonitor=false", "-c", "gc.auto=0", "-C", dir, "--no-optional-locks", "rev-parse", "--short", "HEAD")
			rcmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
			if sha, err := rcmd.Output(); err == nil {
				s := strings.TrimSpace(string(sha))
				if s != "" {
					detail.Branch = "@" + s
				}
			}
		}
	}

	detail.Dirty = detail.Staged+detail.Modified+detail.Untracked+detail.Conflicts > 0
	return detail, true
}

func resolveGitDir(dir string) (repoRoot, gitDir, commonDir string, isWorktree, ok bool) {
	cur := filepath.Clean(dir)
	for {
		dotGit := filepath.Join(cur, ".git")
		if st, err := os.Lstat(dotGit); err == nil {
			if st.IsDir() {
				return cur, dotGit, dotGit, false, true
			}
			if st.Mode().IsRegular() {
				raw, err := readSmallFile(dotGit, 512)
				if err != nil {
					return "", "", "", false, false
				}
				line := strings.TrimSpace(raw)
				if !strings.HasPrefix(strings.ToLower(line), "gitdir:") {
					return "", "", "", false, false
				}
				target := strings.TrimSpace(line[len("gitdir:"):])
				if target == "" {
					return "", "", "", false, false
				}
				if !filepath.IsAbs(target) {
					target = filepath.Clean(filepath.Join(cur, target))
				}
				common := target
				if cRaw, cErr := readSmallFile(filepath.Join(target, "commondir"), 512); cErr == nil {
					cRel := strings.TrimSpace(cRaw)
					if cRel != "" {
						if filepath.IsAbs(cRel) {
							common = filepath.Clean(cRel)
						} else {
							common = filepath.Clean(filepath.Join(target, cRel))
						}
					}
				}
				return cur, target, common, true, true
			}
			return "", "", "", false, false
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", "", "", false, false
		}
		cur = parent
	}
}

func readHeadInfo(gitDir string) (branch, refRelPath string) {
	raw, err := readSmallFile(filepath.Join(gitDir, "HEAD"), 512)
	if err != nil {
		return "", ""
	}
	head := strings.TrimSpace(raw)
	if head == "" {
		return "", ""
	}
	if strings.HasPrefix(head, "ref:") {
		refRelPath = strings.TrimSpace(strings.TrimPrefix(head, "ref:"))
		switch {
		case strings.HasPrefix(refRelPath, "refs/heads/"):
			return strings.TrimPrefix(refRelPath, "refs/heads/"), refRelPath
		case strings.HasPrefix(refRelPath, "refs/tags/"):
			return strings.TrimPrefix(refRelPath, "refs/tags/"), refRelPath
		default:
			return refRelPath, refRelPath
		}
	}
	if len(head) >= 7 {
		return "@" + head[:7], ""
	}
	return "@" + head, ""
}

func gitFingerprint(repoRoot, cleanDir, gitDir, commonDir, refRelPath string) string {
	var pathBuf [9]string
	n := 0
	pathBuf[n] = filepath.Join(gitDir, "HEAD")
	n++
	pathBuf[n] = filepath.Join(gitDir, "index")
	n++
	pathBuf[n] = filepath.Join(commonDir, "packed-refs")
	n++
	pathBuf[n] = filepath.Join(commonDir, "FETCH_HEAD")
	n++
	pathBuf[n] = filepath.Join(gitDir, "MERGE_HEAD")
	n++
	pathBuf[n] = filepath.Join(gitDir, "REBASE_HEAD")
	n++
	if refRelPath != "" {
		pathBuf[n] = filepath.Join(commonDir, filepath.FromSlash(refRelPath))
		n++
	}
	if repoRoot != "" {
		pathBuf[n] = repoRoot
		n++
	}
	if cleanDir != "" && cleanDir != repoRoot {
		pathBuf[n] = cleanDir
		n++
	}

	var buf [384]byte
	b := buf[:0]
	for i := 0; i < n; i++ {
		if i > 0 {
			b = append(b, '|')
		}
		if st, err := os.Stat(pathBuf[i]); err == nil {
			b = strconv.AppendInt(b, st.ModTime().UnixNano(), 10)
			b = append(b, ':')
			b = strconv.AppendInt(b, st.Size(), 10)
		} else {
			b = append(b, '-')
		}
	}
	return string(b)
}

func pruneGitCacheFiles(cacheDir string, maxFiles int) {
	entries, err := os.ReadDir(cacheDir)
	if err != nil || len(entries) <= maxFiles {
		return
	}
	type fileAge struct {
		name string
		mod  time.Time
	}
	files := make([]fileAge, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		files = append(files, fileAge{name: entry.Name(), mod: info.ModTime()})
	}
	if len(files) <= maxFiles {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for i := 0; i < len(files)-maxFiles; i++ {
		name := files[i].name
		_ = os.Remove(filepath.Join(cacheDir, name)) // best-effort eviction of oldest git cache entry
		lockPath := filepath.Join(cacheDir, strings.TrimSuffix(name, ".json")+".lock")
		if !isLockHeld(lockPath, gitLockStaleAge) {
			_ = os.Remove(lockPath) // best-effort cleanup of unheld lock file
		}
	}
}

func readSmallFile(path string, maxBytes int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, maxBytes)
	n, err := f.Read(buf)
	if n == 0 && err != nil {
		return "", err
	}
	return string(buf[:n]), nil
}

func detectLinkedWorktree(dir string) bool {
	_, _, _, isWorktree, ok := resolveGitDir(dir)
	return ok && isWorktree
}
