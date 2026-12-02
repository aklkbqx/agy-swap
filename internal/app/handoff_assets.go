package app

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func stageHandoffAssetsWithOptions(
	home, convID, cwd string,
	turns []handoffTurn,
	referencedTexts []string,
	redactEmails []string,
) (map[string]string, []string, []string, []string) {
	replacements := map[string]string{}
	if strings.TrimSpace(home) == "" || strings.TrimSpace(convID) == "" {
		return replacements, nil, nil, nil
	}
	uploadCandidates := collectUploadCandidates(turns)
	artifactCandidates := collectArtifactCandidates(home, convID, referencedTexts)
	if len(uploadCandidates) == 0 && len(artifactCandidates) == 0 {
		return replacements, nil, nil, nil
	}

	stagingID := fmt.Sprintf("%s-%d", handoffSlug(cwd), time.Now().UTC().UnixNano())
	stagingDir := filepath.Join(home, ".gemini", "agy-swap", "handoffs", handoffMediaDirName, stagingID)
	if err := ensurePrivateDir(stagingDir); err != nil {
		return replacements, nil, nil, nil
	}

	usedNames := map[string]int{}
	// Pre-assign destination paths so text artifacts can remap cross-references
	// to other staged artifacts/uploads before stripping unstaged brain paths.
	uploadDsts := make([]string, len(uploadCandidates))
	for i, src := range uploadCandidates {
		dst := uniqueStagedAssetPath(stagingDir, filepath.Base(src), usedNames)
		uploadDsts[i] = dst
		replacements[src] = dst
	}
	artifactDsts := make([]string, len(artifactCandidates))
	for i, src := range artifactCandidates {
		dst := uniqueStagedAssetPath(stagingDir, filepath.Base(src), usedNames)
		artifactDsts[i] = dst
		replacements[src] = dst
	}

	stagedMedia, allStaged := writeStagedAssets(uploadCandidates, uploadDsts, replacements, "", nil)
	stagedArtifacts, extraStaged := writeStagedAssets(artifactCandidates, artifactDsts, replacements, convID, redactEmails)
	allStaged = append(allStaged, extraStaged...)
	return replacements, stagedMedia, stagedArtifacts, allStaged
}

func collectUploadCandidates(turns []handoffTurn) []string {
	var uploadCandidates []string
	seenUpload := map[string]bool{}
	userCount := 0
	for i := len(turns) - 1; i >= 0 && userCount < maxHandoffUploadTurns; i-- {
		if turns[i].role != "user" {
			continue
		}
		userCount++
		for _, p := range turns[i].uploads {
			if seenUpload[p] {
				continue
			}
			info, err := os.Stat(p)
			if err != nil || info.IsDir() || info.Size() > maxStagedMediaBytes {
				continue
			}
			seenUpload[p] = true
			uploadCandidates = append(uploadCandidates, p)
			if len(uploadCandidates) >= maxHandoffStagedUploads {
				return uploadCandidates
			}
		}
	}
	return uploadCandidates
}

func collectArtifactCandidates(home, convID string, referencedTexts []string) []string {
	brainDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID)
	var artifactCandidates []string
	seen := map[string]bool{}
	addCandidate := func(cand string) {
		cand = filepath.Clean(cand)
		if seen[cand] || len(artifactCandidates) >= maxHandoffStagedArtifacts {
			return
		}
		info, err := os.Stat(cand)
		if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > maxStagedArtifactBytes {
			return
		}
		seen[cand] = true
		artifactCandidates = append(artifactCandidates, cand)
	}

	// Stage well-known brain artifacts first, then ALL other top-level regular
	// non-hidden files in brain/<convID>/.
	for _, name := range []string{"implementation_plan.md", "task.md", "walkthrough.md"} {
		addCandidate(filepath.Join(brainDir, name))
	}
	if entries, err := os.ReadDir(brainDir); err == nil {
		var extra []string
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".metadata.json") || strings.Contains(name, ".resolved") {
				continue
			}
			extra = append(extra, filepath.Join(brainDir, name))
		}
		sort.Strings(extra)
		for _, p := range extra {
			addCandidate(p)
		}
	}

	// Stage referenced scratch/ files mentioned in turns, plan, or checkpoint.
	for _, p := range collectReferencedScratchCandidates(brainDir, referencedTexts) {
		addCandidate(p)
	}
	return artifactCandidates
}

func collectReferencedScratchCandidates(brainDir string, referencedTexts []string) []string {
	if len(referencedTexts) == 0 {
		return nil
	}
	scratchRoot := filepath.Clean(filepath.Join(brainDir, "scratch"))
	seen := map[string]bool{}
	var out []string
	for _, text := range referencedTexts {
		for _, match := range handoffScratchPathRE.FindAllString(text, -1) {
			cleaned := filepath.Clean(strings.TrimRight(strings.TrimSpace(match), ".,;:)]}`\"'"))
			rel, err := filepath.Rel(scratchRoot, cleaned)
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			if !seen[cleaned] {
				seen[cleaned] = true
				out = append(out, cleaned)
			}
		}
	}
	sort.Strings(out)
	return out
}

func writeStagedAssets(
	candidates []string,
	dsts []string,
	replacements map[string]string,
	redactConvID string,
	redactEmails []string,
) ([]string, []string) {
	var staged, all []string
	for i, src := range candidates {
		data, err := os.ReadFile(src)
		if err != nil {
			delete(replacements, src)
			continue
		}
		if redactConvID != "" && !isLikelyBinaryData(data) {
			data = []byte(rewriteAndRedactHandoffText(string(data), replacements, redactConvID, redactEmails))
		}
		dst := dsts[i]
		if atomicWrite(dst, data, 0o600) == nil {
			staged = append(staged, dst)
			all = append(all, dst)
		} else {
			delete(replacements, src)
		}
	}
	return staged, all
}

func isLikelyBinaryData(data []byte) bool {
	sample := data
	if len(sample) > 512 {
		sample = sample[:512]
	}
	return bytes.IndexByte(sample, 0) >= 0
}

func uniqueStagedAssetPath(stagingDir, base string, usedNames map[string]int) string {
	if base == "" {
		base = "asset"
	}
	count := usedNames[base]
	usedNames[base] = count + 1
	if count == 0 {
		return filepath.Join(stagingDir, base)
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	return filepath.Join(stagingDir, fmt.Sprintf("%s-%d%s", stem, count, ext))
}

func applyPathReplacements(text string, replacements map[string]string) string {
	for orig, dst := range replacements {
		if orig != "" && dst != "" {
			text = strings.ReplaceAll(text, orig, dst)
		}
	}
	return text
}

func handoffSlug(cwd string) string {
	base := strings.ToLower(strings.TrimSpace(filepath.Base(filepath.Clean(cwd))))
	slug := strings.Trim(handoffSlugRE.ReplaceAllString(base, "-"), "-")
	if slug == "" {
		return "workspace"
	}
	if len(slug) > 32 {
		slug = strings.TrimRight(slug[:32], "-")
	}
	return slug
}

// writeHandoffBrief persists a clean handoff brief to
// ~/.gemini/agy-swap/handoffs/handoff-<slug>-<ts>.md with mode 0600 and prunes
// stale handoff files and old staged media directories.
func writeHandoffBrief(home, cwd, content string) (string, error) {
	briefPath, _, err := writeHandoffBriefWithContext(home, cwd, content, "")
	return briefPath, err
}

// writeHandoffBriefWithContext writes the Tier-2 redacted context bundle
// (~/.gemini/agy-swap/handoffs/handoff-<slug>-<ts>-context.md, mode 0600) when
// contextMD is non-empty, injects a line-range Context Bundle TOC into briefMD,
// writes handoff-<slug>-<ts>.md (mode 0600), and prunes paired handoffs.
func writeHandoffBriefWithContext(home, cwd, briefMD, contextMD string) (briefPath, contextPath string, err error) {
	home = strings.TrimSpace(home)
	if home == "" {
		return "", "", fmt.Errorf("home directory is empty")
	}
	dir := filepath.Join(home, ".gemini", "agy-swap", "handoffs")
	if err := ensurePrivateDir(dir); err != nil {
		return "", "", err
	}
	stem := fmt.Sprintf("handoff-%s-%d", handoffSlug(cwd), time.Now().UTC().UnixNano())
	finalBrief := briefMD
	if strings.TrimSpace(contextMD) != "" {
		contextPath = filepath.Join(dir, stem+"-context.md")
		if err := atomicWrite(contextPath, []byte(contextMD), 0o600); err != nil {
			return "", "", err
		}
		if toc := buildContextBundleTOC(contextPath, contextMD); toc != "" {
			finalBrief = injectContextBundleTOC(finalBrief, toc)
		}
	}
	briefPath = filepath.Join(dir, stem+".md")
	if err := atomicWrite(briefPath, []byte(finalBrief), 0o600); err != nil {
		return "", "", err
	}
	pruneOldHandoffs(dir, maxRetainedHandoffs)
	return briefPath, contextPath, nil
}

func pruneOldHandoffs(dir string, keep int) {
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > keep {
		type pair struct {
			stem    string
			paths   []string
			modTime time.Time
		}
		byStem := map[string]*pair{}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasPrefix(name, "handoff-") || !strings.HasSuffix(name, ".md") {
				continue
			}
			info, infoErr := e.Info()
			if infoErr != nil {
				continue
			}
			stem := strings.TrimSuffix(name, ".md")
			stem = strings.TrimSuffix(stem, "-context")
			p := byStem[stem]
			if p == nil {
				p = &pair{stem: stem}
				byStem[stem] = p
			}
			p.paths = append(p.paths, filepath.Join(dir, name))
			if info.ModTime().After(p.modTime) {
				p.modTime = info.ModTime()
			}
		}
		if len(byStem) > keep {
			groups := make([]*pair, 0, len(byStem))
			for _, g := range byStem {
				groups = append(groups, g)
			}
			sort.Slice(groups, func(i, j int) bool {
				if groups[i].modTime.Equal(groups[j].modTime) {
					return groups[i].stem > groups[j].stem
				}
				return groups[i].modTime.After(groups[j].modTime)
			})
			for _, old := range groups[keep:] {
				for _, fp := range old.paths {
					_ = os.Remove(fp) // best-effort pruning of stale handoff files
				}
			}
		}
	}

	mediaDir := filepath.Join(dir, handoffMediaDirName)
	if mediaEntries, err := os.ReadDir(mediaDir); err == nil && len(mediaEntries) > keep {
		type dirItem struct {
			path    string
			modTime time.Time
		}
		var dirs []dirItem
		for _, e := range mediaEntries {
			if !e.IsDir() {
				continue
			}
			if info, infoErr := e.Info(); infoErr == nil {
				dirs = append(dirs, dirItem{path: filepath.Join(mediaDir, e.Name()), modTime: info.ModTime()})
			}
		}
		if len(dirs) > keep {
			sort.Slice(dirs, func(i, j int) bool { return dirs[i].modTime.After(dirs[j].modTime) })
			for _, old := range dirs[keep:] {
				_ = os.RemoveAll(old.path)
			}
		}
	}
}
