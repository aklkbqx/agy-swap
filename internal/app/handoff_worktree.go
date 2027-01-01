package app

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/redact"
)

const (
	maxRescuedWorktrees       = 12
	maxWorktreeFileBytes      = 256 * 1024
	maxWorktreeDiffPreview    = 6 * 1024
	maxWorktreeTier2Total     = 24 * 1024
	worktreeGitCommandTimeout = 2 * time.Second
)

// RescuedWorktree summarizes one isolated worktree inspected strictly read-only
// and (when safe surviving diffs exist) staged as a 0600 unified .patch file.
type RescuedWorktree struct {
	Alias            string
	Branch           string
	CommitsAhead     []string
	CommitSHAs       []string
	PatchPath        string
	DiffPreview      string
	OmittedNotes     []string
	Dirty            bool
	ChangedFileCount int
}

type worktreeCandidate struct {
	Path  string
	Alias string
}

type worktreeFileDiff struct {
	RelPath string
	Content string
}

func decodeWorkspaceURI(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.HasPrefix(lowerASCII(raw), "file://") {
		return filepath.Clean(raw)
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "file") {
		return ""
	}
	p, err := url.PathUnescape(u.Path)
	if err != nil {
		p = u.Path
	}
	if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	if strings.TrimSpace(p) == "" {
		return ""
	}
	return filepath.Clean(filepath.FromSlash(p))
}

func canonicalExistingDir(dir string) (string, bool) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return "", false
	}
	clean := filepath.Clean(dir)
	info, err := os.Lstat(clean)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", false
	}
	return filepath.Clean(resolved), true
}

func isGitWorktreeDir(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

func resolveGitCommonDir(gitBin, dir string) string {
	if gitBin == "" || strings.TrimSpace(dir) == "" {
		return ""
	}
	out, err := runGitReadOnly(gitBin, dir, "rev-parse", "--git-common-dir")
	if err != nil {
		return ""
	}
	common := strings.TrimSpace(out)
	if common == "" {
		return ""
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	if resolved, evalErr := filepath.EvalSymlinks(common); evalErr == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(common)
}

func resolveTrustedWorktreeRoots(home, convID string) []string {
	if strings.TrimSpace(home) == "" || !isSafeConversationIDSegment(convID) {
		return nil
	}
	var roots []string
	for _, productDir := range []string{"antigravity-cli", "antigravity"} {
		wtRoot := filepath.Clean(filepath.Join(home, ".gemini", productDir, "worktrees", convID))
		if info, err := os.Lstat(wtRoot); err == nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir() {
			if resolved, rErr := filepath.EvalSymlinks(wtRoot); rErr == nil {
				roots = append(roots, filepath.Clean(resolved))
			}
		}
	}
	return roots
}

func isAllowedWorktreeCandidate(trustedRoots []string, gitBin, mainResolved, mainCommonDir, resolved string) bool {
	for _, root := range trustedRoots {
		if isPathWithinRoot(root, resolved) && filepath.Clean(resolved) != root {
			return true
		}
	}
	if mainResolved != "" && isPathWithinRoot(mainResolved, resolved) {
		return true
	}
	if mainCommonDir != "" && gitBin != "" {
		if candCommon := resolveGitCommonDir(gitBin, resolved); candCommon != "" && candCommon == mainCommonDir {
			return true
		}
	}
	return false
}

func discoverIsolatedWorkspaces(
	home, convID, cwd string,
	members []SwarmMemberRecord,
	subagents []SubagentRecord,
	set *HandoffRedactionSet,
) []worktreeCandidate {
	mainResolved := ""
	if strings.TrimSpace(cwd) != "" {
		if r, err := filepath.EvalSymlinks(filepath.Clean(cwd)); err == nil {
			mainResolved = filepath.Clean(r)
		} else {
			mainResolved = filepath.Clean(cwd)
		}
	}
	gitBin, _ := exec.LookPath("git")
	trustedRoots := resolveTrustedWorktreeRoots(home, convID)
	mainCommonDir := resolveGitCommonDir(gitBin, mainResolved)

	seen := map[string]bool{}
	if mainResolved != "" {
		seen[mainResolved] = true
	}
	var out []worktreeCandidate

	addCandidate := func(rawPath, alias string) {
		if len(out) >= maxRescuedWorktrees {
			return
		}
		decoded := decodeWorkspaceURI(rawPath)
		if decoded == "" {
			return
		}
		collectUUIDsIntoSet(rawPath, set)
		collectUUIDsIntoSet(decoded, set)
		resolved, ok := canonicalExistingDir(decoded)
		if !ok || seen[resolved] || !isGitWorktreeDir(resolved) {
			return
		}
		if !isAllowedWorktreeCandidate(trustedRoots, gitBin, mainResolved, mainCommonDir, resolved) {
			return
		}
		seen[resolved] = true
		collectUUIDsIntoSet(resolved, set)
		if strings.TrimSpace(alias) == "" {
			alias = filepath.Base(resolved)
		}
		out = append(out, worktreeCandidate{
			Path:  resolved,
			Alias: alias,
		})
	}

	// 1. Workspaces referenced in swarm/members.json (including enriched URIs).
	for _, m := range members {
		if m.Workspace != "" {
			addCandidate(m.Workspace, m.Name)
		}
		for _, uri := range m.WorkspaceURIs {
			addCandidate(uri, m.Name)
		}
	}

	// 2. Workspaces referenced in subagents/*.json.
	for _, sub := range subagents {
		alias := firstNonEmptyText(sub.Role, sub.TypeName, sub.Name)
		for _, uri := range sub.WorkspaceURIs {
			addCandidate(uri, alias)
		}
	}

	// 3. Worktrees under <home>/.gemini/antigravity-cli/worktrees/<convID>/*.
	if strings.TrimSpace(home) != "" && isSafeConversationIDSegment(convID) {
		wtRoot := filepath.Join(home, ".gemini", "antigravity-cli", "worktrees", convID)
		if entries, err := os.ReadDir(wtRoot); err == nil {
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				if e.IsDir() {
					names = append(names, e.Name())
				}
			}
			sort.Strings(names)
			for _, name := range names {
				if len(out) >= maxRescuedWorktrees {
					break
				}
				cand := filepath.Join(wtRoot, name)
				if isGitWorktreeDir(cand) {
					addCandidate(cand, name)
					continue
				}
				// Support nested <convID>/<slot>/<repo> worktree layout.
				if subEntries, subErr := os.ReadDir(cand); subErr == nil {
					subNames := make([]string, 0, len(subEntries))
					for _, se := range subEntries {
						if se.IsDir() {
							subNames = append(subNames, se.Name())
						}
					}
					sort.Strings(subNames)
					for _, subName := range subNames {
						if len(out) >= maxRescuedWorktrees {
							break
						}
						subCand := filepath.Join(cand, subName)
						if isGitWorktreeDir(subCand) {
							addCandidate(subCand, name+"-"+subName)
						}
					}
				}
			}
		}
	}

	return out
}

func runGitReadOnly(gitBin, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), worktreeGitCommandTimeout)
	defer cancel()
	return runGitBounded(ctx, gitBin, dir, maxGitCommandOutputBytes, args...)
}

func detectDirtyWorktreeBranches(
	home, convID, cwd string,
	members []SwarmMemberRecord,
	subagents []SubagentRecord,
) []string {
	candidates := discoverIsolatedWorkspaces(home, convID, cwd, members, subagents, nil)
	if len(candidates) == 0 {
		return nil
	}
	gitBin, err := exec.LookPath("git")
	if err != nil || gitBin == "" {
		return nil
	}
	mainHead := ""
	if strings.TrimSpace(cwd) != "" {
		if out, headErr := runGitReadOnly(gitBin, cwd, "rev-parse", "HEAD"); headErr == nil {
			mainHead = strings.TrimSpace(out)
		}
	}

	seen := map[string]bool{}
	var branches []string
	for _, cand := range candidates {
		branch := readWorktreeBranch(gitBin, cand.Path)
		dirty := false
		if st, stErr := runGitReadOnly(gitBin, cand.Path, "status", "--porcelain"); stErr == nil && strings.TrimSpace(st) != "" {
			dirty = true
		}
		if !dirty && mainHead != "" {
			if logOut, logErr := runGitReadOnly(gitBin, cand.Path, "log", "--oneline", mainHead+"..HEAD"); logErr == nil && strings.TrimSpace(logOut) != "" {
				dirty = true
			}
		}
		if dirty && branch != "" && !seen[branch] {
			seen[branch] = true
			branches = append(branches, branch)
		}
	}
	return branches
}

func readWorktreeBranch(gitBin, wtDir string) string {
	out, err := runGitReadOnly(gitBin, wtDir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return ""
	}
	branch := strings.TrimSpace(out)
	if branch == "HEAD" {
		if sha, shaErr := runGitReadOnly(gitBin, wtDir, "rev-parse", "--short", "HEAD"); shaErr == nil {
			return "detached@" + strings.TrimSpace(sha)
		}
	}
	return branch
}

func rescueWorktreeCandidates(
	home, cwd, stagingDir string,
	candidates []worktreeCandidate,
	set HandoffRedactionSet,
) ([]RescuedWorktree, []string) {
	if len(candidates) == 0 {
		return nil, nil
	}
	gitBin, err := exec.LookPath("git")
	if err != nil || gitBin == "" {
		return nil, nil
	}

	mainHead := ""
	if strings.TrimSpace(cwd) != "" {
		if out, headErr := runGitReadOnly(gitBin, cwd, "rev-parse", "HEAD"); headErr == nil {
			mainHead = strings.TrimSpace(out)
		}
	}

	usedAliases := map[string]int{}
	var rescued []RescuedWorktree
	var stagedPatches []string
	resolvedStagingDir := strings.TrimSpace(stagingDir)

	type worktreeResult struct {
		wt        RescuedWorktree
		patchBody string
	}
	results := make([]worktreeResult, len(candidates))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, cand := range candidates {
		wg.Add(1)
		go func(idx int, c worktreeCandidate) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			wt, patchBody := inspectSingleWorktree(gitBin, c, mainHead, set, idx+1)
			results[idx] = worktreeResult{wt: wt, patchBody: patchBody}
		}(i, cand)
	}
	wg.Wait()

	for _, res := range results {
		wt, patchBody := res.wt, res.patchBody
		if !wt.Dirty && len(wt.OmittedNotes) == 0 && len(wt.CommitsAhead) == 0 {
			continue
		}
		if patchBody != "" {
			if resolvedStagingDir == "" {
				dir, dirErr := EnsureHandoffStagingDir(home, cwd)
				if dirErr == nil {
					resolvedStagingDir = dir
				}
			}
			if resolvedStagingDir != "" {
				uniqueAlias := nextUniqueWorktreeAlias(wt.Alias, usedAliases)
				patchPath, stageErr := StageRedactedPatchFile(resolvedStagingDir, uniqueAlias, patchBody, set)
				if stageErr == nil {
					wt.PatchPath = patchPath
					stagedPatches = append(stagedPatches, patchPath)
				}
			}
		}
		rescued = append(rescued, wt)
	}
	return rescued, stagedPatches
}

func chunkGitPathArgs(paths []string, maxCount, maxBytes int) [][]string {
	if len(paths) == 0 {
		return nil
	}
	var chunks [][]string
	var cur []string
	curBytes := 0
	for _, p := range paths {
		pBytes := len(p) + 1
		if len(cur) > 0 && (len(cur) >= maxCount || curBytes+pBytes > maxBytes) {
			chunks = append(chunks, cur)
			cur = nil
			curBytes = 0
		}
		cur = append(cur, p)
		curBytes += pBytes
	}
	if len(cur) > 0 {
		chunks = append(chunks, cur)
	}
	return chunks
}

func safeWorktreeAlias(raw string, idx int, set HandoffRedactionSet) string {
	s := handoffUUIDRE.ReplaceAllString(strings.TrimSpace(raw), "")
	s = RedactHandoffTextWithSet(s, set)
	if strings.Contains(s, "[redacted-") {
		s = ""
	}
	s = sanitizePatchAlias(s)
	if s == "" || s == "worker" {
		return fmt.Sprintf("worktree-%d", idx)
	}
	return s
}

func nextUniqueWorktreeAlias(base string, used map[string]int) string {
	n := used[base]
	used[base] = n + 1
	if n == 0 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, n+1)
}

func inspectSingleWorktree(
	gitBin string,
	cand worktreeCandidate,
	mainHead string,
	set HandoffRedactionSet,
	idx int,
) (RescuedWorktree, string) {
	wt := RescuedWorktree{
		Alias:  safeWorktreeAlias(cand.Alias, idx, set),
		Branch: readWorktreeBranch(gitBin, cand.Path),
	}

	wtHead := ""
	if out, err := runGitReadOnly(gitBin, cand.Path, "rev-parse", "HEAD"); err == nil {
		wtHead = strings.TrimSpace(out)
	}

	if mainHead != "" && wtHead != "" && wtHead != mainHead {
		if logOut, err := runGitReadOnly(gitBin, cand.Path, "log", "--no-ext-diff", "--no-textconv", "--oneline", "-n", "30", mainHead+"..HEAD"); err == nil {
			for _, line := range strings.Split(strings.TrimSpace(logOut), "\n") {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				wt.CommitsAhead = append(wt.CommitsAhead, line)
				if fields := strings.Fields(line); len(fields) > 0 {
					wt.CommitSHAs = append(wt.CommitSHAs, fields[0])
				}
			}
		}
	}

	// Determine unified base reference covering both committed branch edits and
	// staged+unstaged working-tree edits so the resulting patch applies cleanly.
	// Keep baseRef="HEAD" when merge-base fails (orphan/shallow/cross-repo
	// worktree) so uncommitted tracked diffs are never silently dropped.
	baseRef := "HEAD"
	if mainHead != "" {
		if mb, err := runGitReadOnly(gitBin, cand.Path, "merge-base", mainHead, "HEAD"); err == nil && strings.TrimSpace(mb) != "" {
			baseRef = strings.TrimSpace(mb)
		}
	}

	var safeTracked []string
	seenRel := map[string]bool{}
	if nameOut, err := runGitReadOnly(gitBin, cand.Path, "diff", "--name-only", "-z", baseRef); err == nil && nameOut != "" {
		for _, rel := range splitNulPaths(nameOut) {
			if seenRel[rel] {
				continue
			}
			seenRel[rel] = true
			if omitReason, ok := checkWorktreeTrackedPath(cand.Path, rel); !ok {
				wt.OmittedNotes = append(wt.OmittedNotes, formatOmittedFileNote(rel, omitReason))
				continue
			}
			safeTracked = append(safeTracked, rel)
		}
	}

	var survivingHunks []string
	for _, chunk := range chunkGitPathArgs(safeTracked, 100, 32*1024) {
		diffArgs := make([]string, 0, len(chunk)+6)
		diffArgs = append(diffArgs, "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", baseRef, "--")
		diffArgs = append(diffArgs, chunk...)
		if diffOut, err := runGitReadOnly(gitBin, cand.Path, diffArgs...); err == nil && diffOut != "" {
			for _, fileDiff := range splitUnifiedDiffByFile(diffOut) {
				rel := fileDiff.RelPath
				if isDeniedWorktreePath(rel) {
					wt.OmittedNotes = append(wt.OmittedNotes, formatOmittedFileNote(rel, "matches sensitive file denylist"))
					continue
				}
				if isBinaryOrEscapingDiffHunk(fileDiff.Content) {
					wt.OmittedNotes = append(wt.OmittedNotes, formatOmittedFileNote(rel, "binary or unsafe symlink diff"))
					continue
				}
				if hunkContainsHighConfidenceSecret(fileDiff.Content) {
					wt.OmittedNotes = append(wt.OmittedNotes, formatOmittedFileNote(rel, "detected sensitive credential pattern"))
					continue
				}
				survivingHunks = append(survivingHunks, ensureTrailingNewline(fileDiff.Content))
				wt.ChangedFileCount++
			}
		}
	}

	// Inspect untracked files read-only and format clean unified new-file hunks.
	if untrackedOut, err := runGitReadOnly(gitBin, cand.Path, "ls-files", "--others", "--exclude-standard", "-z"); err == nil && untrackedOut != "" {
		for _, rel := range splitNulPaths(untrackedOut) {
			if seenRel[rel] {
				continue
			}
			seenRel[rel] = true
			fullPath, omitReason, ok := validateWorktreeFilePath(cand.Path, rel, true)
			if !ok {
				wt.OmittedNotes = append(wt.OmittedNotes, formatOmittedFileNote(rel, omitReason))
				continue
			}
			if isDeniedWorktreePath(rel) {
				wt.OmittedNotes = append(wt.OmittedNotes, formatOmittedFileNote(rel, "matches sensitive file denylist"))
				continue
			}
			info, statErr := os.Lstat(fullPath)
			if statErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				wt.OmittedNotes = append(wt.OmittedNotes, formatOmittedFileNote(rel, "unreadable or unsafe file"))
				continue
			}
			if info.Size() > maxWorktreeFileBytes {
				wt.OmittedNotes = append(wt.OmittedNotes, formatOmittedFileNote(rel, "file exceeds 256 KB limit"))
				continue
			}
			data, readErr := readBoundedRegularFile(fullPath, maxWorktreeFileBytes)
			if readErr != nil {
				wt.OmittedNotes = append(wt.OmittedNotes, formatOmittedFileNote(rel, "unreadable file"))
				continue
			}
			if int64(len(data)) > maxWorktreeFileBytes {
				wt.OmittedNotes = append(wt.OmittedNotes, formatOmittedFileNote(rel, "file exceeds 256 KB limit"))
				continue
			}
			if isLikelyBinaryData(data) {
				wt.OmittedNotes = append(wt.OmittedNotes, formatOmittedFileNote(rel, "binary file"))
				continue
			}
			hunk := formatUntrackedFileDiff(rel, data)
			if hunkContainsHighConfidenceSecret(hunk) {
				wt.OmittedNotes = append(wt.OmittedNotes, formatOmittedFileNote(rel, "detected sensitive credential pattern"))
				continue
			}
			survivingHunks = append(survivingHunks, ensureTrailingNewline(hunk))
			wt.ChangedFileCount++
		}
	}

	wt.Dirty = len(survivingHunks) > 0 || len(wt.OmittedNotes) > 0 || len(wt.CommitsAhead) > 0
	if len(survivingHunks) == 0 {
		return wt, ""
	}

	var patchSB strings.Builder
	// Place omitted-file notices strictly BEFORE the first "diff --git " header
	// so `git apply --check` treats them as harmless preamble while preserving
	// auditability in the staged patch.
	for _, note := range wt.OmittedNotes {
		patchSB.WriteString(note + "\n")
	}
	if len(wt.OmittedNotes) > 0 {
		patchSB.WriteString("\n")
	}
	for _, hunk := range survivingHunks {
		patchSB.WriteString(hunk)
	}
	rawPatch := patchSB.String()
	redactedPreview := redactHandoffTextPreservingLayout(rawPatch, set)
	if len(redactedPreview) > maxWorktreeDiffPreview {
		redactedPreview = truncateUTF8(redactedPreview, maxWorktreeDiffPreview-18) + "\n[...truncated]\n"
	}
	wt.DiffPreview, _ = CanaryScanRendered(redactedPreview, set)
	return wt, rawPatch
}

func checkWorktreeTrackedPath(resolvedRoot, relPath string) (string, bool) {
	if isDeniedWorktreePath(relPath) {
		return "matches sensitive file denylist", false
	}
	fullPath, omitReason, ok := validateWorktreeFilePath(resolvedRoot, relPath, false)
	if !ok {
		return omitReason, false
	}
	info, err := os.Lstat(fullPath)
	if err != nil {
		if os.IsNotExist(err) {
			// Deleted tracked file: parent directory already validated within root.
			return "", true
		}
		return "unreadable file", false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "symlink omitted for safety", false
	}
	if !info.Mode().IsRegular() {
		return "directory or non-regular entry", false
	}
	if info.Size() > maxWorktreeFileBytes {
		return "file exceeds 256 KB limit", false
	}
	if info.Size() > 0 {
		buf, readErr := readBoundedRegularFile(fullPath, maxWorktreeFileBytes)
		if readErr != nil {
			return "unreadable file", false
		}
		if len(buf) > 0 && isLikelyBinaryData(buf) {
			return "binary file", false
		}
	}
	return "", true
}

// validateWorktreeFilePath enforces repo-relative paths, rejects symlinks
// fail-closed before resolution, verifies EvalSymlinks containment inside
// resolvedRoot, and checks the sensitive-file denylist against both raw and
// resolved relative paths.
func validateWorktreeFilePath(resolvedRoot, relPath string, requireExist bool) (string, string, bool) {
	relPath = strings.TrimSpace(relPath)
	if relPath == "" {
		return "", "empty path", false
	}
	slash := filepath.ToSlash(relPath)
	if filepath.IsAbs(relPath) || strings.HasPrefix(slash, "/") || strings.HasPrefix(slash, "-") {
		return "", "non-repo-relative path", false
	}
	cleanedRel := filepath.Clean(filepath.FromSlash(slash))
	if cleanedRel == "." || cleanedRel == ".." || strings.HasPrefix(cleanedRel, ".."+string(filepath.Separator)) {
		return "", "path traversal outside worktree root", false
	}
	if isDeniedWorktreePath(cleanedRel) {
		return "", "matches sensitive file denylist", false
	}

	root, err := filepath.EvalSymlinks(resolvedRoot)
	if err != nil {
		return "", "worktree root unreadable", false
	}
	root = filepath.Clean(root)
	fullPath := filepath.Join(root, cleanedRel)

	// Verify path stays lexically inside root.
	if relCheck, relErr := filepath.Rel(root, fullPath); relErr != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", "path escapes worktree root", false
	}

	linfo, lerr := os.Lstat(fullPath)
	if lerr != nil {
		if !requireExist && os.IsNotExist(lerr) {
			// Deleted file: verify its nearest existing ancestor does not escape root.
			parent := filepath.Dir(fullPath)
			for parent != root {
				if pInfo, pErr := os.Lstat(parent); pErr == nil {
					if pInfo.Mode()&os.ModeSymlink != 0 {
						return "", "symlink parent omitted for safety", false
					}
					resolvedParent, evalErr := filepath.EvalSymlinks(parent)
					if evalErr != nil || !isPathWithinRoot(root, resolvedParent) {
						return "", "path escapes worktree root", false
					}
					break
				}
				next := filepath.Dir(parent)
				if next == parent {
					return "", "path escapes worktree root", false
				}
				parent = next
			}
			return fullPath, "", true
		}
		return "", "path missing or unreadable", false
	}

	if linfo.Mode()&os.ModeSymlink != 0 {
		return "", "symlink omitted for safety", false
	}

	resolvedFile, evalErr := filepath.EvalSymlinks(fullPath)
	if evalErr != nil {
		return "", "path target escapes or is unreadable", false
	}
	if !isPathWithinRoot(root, resolvedFile) {
		return "", "path escapes worktree root", false
	}
	if resolvedRel, relErr := filepath.Rel(root, resolvedFile); relErr != nil || isDeniedWorktreePath(resolvedRel) {
		return "", "matches sensitive file denylist", false
	}
	return resolvedFile, "", true
}

func isPathWithinRoot(resolvedRoot, candidate string) bool {
	rel, err := filepath.Rel(filepath.Clean(resolvedRoot), filepath.Clean(candidate))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isDeniedWorktreePath(relPath string) bool {
	slash := filepath.ToSlash(strings.TrimSpace(relPath))
	if slash == "" {
		return true
	}
	base := lowerASCII(filepath.Base(slash))
	if base == "" || base == "." || base == ".." {
		return true
	}

	// .env* except .env.example, .env.sample, .env.template
	if base == ".env" || base == ".envrc" || strings.HasPrefix(base, ".env.") {
		switch base {
		case ".env.example", ".env.sample", ".env.template":
			return false
		default:
			return true
		}
	}

	slashLower := lowerASCII(slash)
	for _, dirSeg := range []string{".ssh/", ".gnupg/", ".aws/", ".kube/", ".docker/", ".config/gcloud/"} {
		if strings.Contains("/"+slashLower, "/"+dirSeg) {
			return true
		}
	}

	switch base {
	case "accounts.json",
		"vault.json",
		"mcp_oauth_tokens.json",
		"mcp-oauth-tokens.lkg.bak",
		"mcp-oauth-guard-state.json",
		"oauth_creds.json",
		"google_accounts.json",
		"kubeconfig",
		"docker-config.json",
		"auth.json",
		"token.json",
		"tokens.json",
		"application_default_credentials.json",
		".htpasswd",
		".netrc",
		".npmrc",
		".pypirc":
		return true
	}

	for _, ext := range []string{".pem", ".key", ".p12", ".pfx", ".p8", ".der", ".jks", ".keystore", ".kdbx"} {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	if strings.Contains(base, ".tfstate") {
		return true
	}
	for _, sub := range []string{"id_rsa", "id_ed25519", "id_dsa", "id_ecdsa", "secret", "credential", "service-account", "service_account"} {
		if strings.Contains(base, sub) {
			return true
		}
	}
	return false
}

func hunkContainsHighConfidenceSecret(hunk string) bool {
	if _, hit := ScrubHandoffSecrets(hunk); hit {
		return true
	}
	return redact.CanaryPEMRE.MatchString(hunk) ||
		redact.CanaryYa29RE.MatchString(hunk) ||
		redact.CanaryRefreshRE.MatchString(hunk)
}

func isBinaryOrEscapingDiffHunk(hunk string) bool {
	if strings.Contains(hunk, "\nGIT binary patch\n") || strings.Contains(hunk, "\nBinary files ") {
		return true
	}
	for _, line := range strings.Split(hunk, "\n") {
		if strings.HasPrefix(line, "@@ ") {
			break
		}
		switch line {
		case "new file mode 120000", "deleted file mode 120000", "old file mode 120000", "old mode 120000", "new mode 120000":
			return true
		}
		if strings.HasPrefix(line, "index ") && strings.HasSuffix(line, " 120000") {
			return true
		}
	}
	return false
}

func splitUnifiedDiffByFile(diffText string) []worktreeFileDiff {
	if diffText == "" {
		return nil
	}
	lines := strings.SplitAfter(diffText, "\n")
	var out []worktreeFileDiff
	var cur strings.Builder
	curRel := ""
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, worktreeFileDiff{
				RelPath: curRel,
				Content: cur.String(),
			})
			cur.Reset()
			curRel = ""
		}
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "diff --git ") {
			flush()
			curRel = parseDiffGitRelPath(line)
		}
		if curRel != "" || cur.Len() > 0 {
			cur.WriteString(line)
		}
	}
	flush()
	return out
}

func parseDiffGitRelPath(headerLine string) string {
	rest := strings.TrimSpace(strings.TrimPrefix(headerLine, "diff --git "))
	if rest == "" {
		return ""
	}
	// Handle quoted git paths: diff --git "a/foo bar" "b/foo bar"
	if strings.HasPrefix(rest, `"`) {
		if idx := strings.LastIndex(rest, ` "b/`); idx >= 0 {
			raw := rest[idx+1:]
			if unq, err := strconv.Unquote(raw); err == nil {
				return strings.TrimPrefix(unq, "b/")
			}
		}
	}
	if idx := strings.Index(rest, " b/"); idx >= 0 {
		return strings.TrimSpace(rest[idx+len(" b/"):])
	}
	fields := strings.Fields(rest)
	if len(fields) >= 2 {
		return strings.TrimPrefix(fields[1], "b/")
	}
	return ""
}

func formatUntrackedFileDiff(relPath string, data []byte) string {
	slash := filepath.ToSlash(relPath)
	var sb strings.Builder
	fmt.Fprintf(&sb, "diff --git a/%s b/%s\n", slash, slash)
	sb.WriteString("new file mode 100644\n")
	sb.WriteString("--- /dev/null\n")
	fmt.Fprintf(&sb, "+++ b/%s\n", slash)
	if len(data) == 0 {
		return sb.String()
	}
	content := string(data)
	hasTrailingNewline := strings.HasSuffix(content, "\n")
	trimmed := strings.TrimSuffix(content, "\n")
	lines := strings.Split(trimmed, "\n")
	fmt.Fprintf(&sb, "@@ -0,0 +1,%d @@\n", len(lines))
	for _, line := range lines {
		sb.WriteString("+" + line + "\n")
	}
	if !hasTrailingNewline {
		sb.WriteString("\\ No newline at end of file\n")
	}
	return sb.String()
}

func splitNulPaths(raw string) []string {
	parts := strings.Split(raw, "\x00")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, filepath.ToSlash(trimmed))
		}
	}
	return out
}

func formatOmittedFileNote(relPath, reason string) string {
	cleanRel := filepath.ToSlash(strings.TrimSpace(relPath))
	if cleanRel == "" {
		cleanRel = "unknown"
	}
	return fmt.Sprintf("[omitted file %s: %s]", cleanRel, reason)
}

func ensureTrailingNewline(s string) string {
	if s == "" || strings.HasSuffix(s, "\n") {
		return s
	}
	return s + "\n"
}

func renderWorktreesTier1(rescued []RescuedWorktree, set HandoffRedactionSet) string {
	if len(rescued) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n## Rescued Orphaned Worktrees (Read-Only Staged Patches)\n")
	for _, wt := range rescued {
		branch := RedactHandoffTextWithSet(wt.Branch, set)
		if branch == "" {
			branch = "unknown"
		}
		fmt.Fprintf(&sb, "- **`%s`** (branch: `%s`, changed files: %d, commits ahead: %d)\n",
			wt.Alias, branch, wt.ChangedFileCount, len(wt.CommitsAhead))
		if len(wt.CommitsAhead) > 0 {
			limit := min(len(wt.CommitsAhead), 5)
			for _, commitLine := range wt.CommitsAhead[:limit] {
				line := RedactHandoffTextWithSet(commitLine, set)
				sb.WriteString("  - Commit: `" + truncateRunes(singleLineSummary(line), 140) + "`\n")
			}
			if len(wt.CommitSHAs) > 0 {
				sb.WriteString("  - Cherry-pick: `git cherry-pick " + wt.CommitSHAs[0] + "`\n")
			}
		}
		if wt.PatchPath != "" {
			fmt.Fprintf(&sb, "  - Staged patch (`0600`): `%s`\n", wt.PatchPath)
			fmt.Fprintf(&sb, "  - Verify/apply: `git apply --check %s` then `git apply %s`\n", wt.PatchPath, wt.PatchPath)
		}
		for _, note := range wt.OmittedNotes {
			sb.WriteString("  - " + RedactHandoffTextWithSet(note, set) + "\n")
		}
	}
	clean, _ := CanaryScanRendered(sb.String(), set)
	return clean
}

func renderWorktreesTier2(rescued []RescuedWorktree, set HandoffRedactionSet) string {
	var sb strings.Builder
	wrote := false
	used := 0
	for _, wt := range rescued {
		if wt.DiffPreview == "" && len(wt.OmittedNotes) == 0 {
			continue
		}
		if !wrote {
			sb.WriteString("\n## Rescued Worktree Patch Previews\n")
			wrote = true
		}
		branch := RedactHandoffTextWithSet(wt.Branch, set)
		header := fmt.Sprintf("\n### `%s` (`%s`)\n", wt.Alias, branch)
		var sec strings.Builder
		sec.WriteString(header)
		if wt.PatchPath != "" {
			fmt.Fprintf(&sec, "- Patch file: `%s`\n", wt.PatchPath)
		}
		for _, note := range wt.OmittedNotes {
			sec.WriteString("- " + RedactHandoffTextWithSet(note, set) + "\n")
		}
		if wt.DiffPreview != "" {
			sec.WriteString("```diff\n" + sanitizeMarkdownFenceBody(wt.DiffPreview) + "\n```\n")
		}
		block := sec.String()
		if used+len(block) > maxWorktreeTier2Total {
			avail := maxWorktreeTier2Total - used
			if avail > 96 {
				sb.WriteString(truncateUTF8(block, avail-24) + "\n```\n[...truncated]\n")
			}
			break
		}
		sb.WriteString(block)
		used += len(block)
	}
	if !wrote {
		return ""
	}
	clean, _ := CanaryScanRendered(sb.String(), set)
	return clean
}
