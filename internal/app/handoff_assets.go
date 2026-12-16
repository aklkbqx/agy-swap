package app

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

type utf16Encoding int

const (
	utf16None utf16Encoding = iota
	utf16LEBOM
	utf16BEBOM
	utf16LENoBOM
	utf16BENoBOM
)

const maxChainMetadataBytes = 1024 * 1024

func handoffBaseDir(home string) string {
	return filepath.Join(strings.TrimSpace(home), ".gemini", "handoffs")
}

func legacyHandoffBaseDir(home string) string {
	return filepath.Join(strings.TrimSpace(home), ".gemini", "agy-swap", "handoffs")
}

// EnsureHandoffStagingDir creates a private 0700 staging directory under
// ~/.gemini/handoffs/media/<slug>-<ts> shared by uploads, artifacts,
// and rescued worktree patches so pruneOldHandoffs manages their lifecycle together.
func EnsureHandoffStagingDir(home, cwd string) (string, error) {
	home = strings.TrimSpace(home)
	if home == "" {
		return "", fmt.Errorf("home directory is empty")
	}
	stagingID := fmt.Sprintf("%s-%d", handoffSlug(cwd), time.Now().UTC().UnixNano())
	stagingDir := filepath.Join(handoffBaseDir(home), handoffMediaDirName, stagingID)
	if err := ensurePrivateDir(stagingDir); err != nil {
		return "", err
	}
	return stagingDir, nil
}

// StageHandoffAssetsWithSet stages user uploads and brain/scratch artifacts
// under a shared private 0700 directory, redacting all non-binary uploads
// (text, JSON, SVG, UTF-16) and artifacts with the full HandoffRedactionSet.
func StageHandoffAssetsWithSet(
	home, convID, cwd string,
	turns []handoffTurn,
	referencedTexts []string,
	set HandoffRedactionSet,
) (replacements map[string]string, stagedMedia, stagedArtifacts, allStaged []string, stagingDir string) {
	replacements = map[string]string{}
	if strings.TrimSpace(home) == "" || strings.TrimSpace(convID) == "" {
		return replacements, nil, nil, nil, ""
	}
	uploadCandidates := collectUploadCandidates(home, convID, turns)
	artifactCandidates := collectArtifactCandidates(home, convID, referencedTexts)
	if len(uploadCandidates) == 0 && len(artifactCandidates) == 0 {
		return replacements, nil, nil, nil, ""
	}

	dir, err := EnsureHandoffStagingDir(home, cwd)
	if err != nil {
		return replacements, nil, nil, nil, ""
	}
	stagingDir = dir

	fullSet := set.Merge(HandoffRedactionSet{UUIDs: []string{convID}})

	usedNames := map[string]int{}
	// Pre-assign destination paths so text uploads and artifacts can remap
	// cross-references to other staged assets before stripping unstaged paths.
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

	stagedMedia, allStaged = writeStagedAssets(uploadCandidates, uploadDsts, replacements, fullSet, maxStagedMediaBytes)
	var extraStaged []string
	stagedArtifacts, extraStaged = writeStagedAssets(artifactCandidates, artifactDsts, replacements, fullSet, maxStagedArtifactBytes)
	allStaged = append(allStaged, extraStaged...)
	return replacements, stagedMedia, stagedArtifacts, allStaged, stagingDir
}

// StageRedactedPatchFile scrubs content through HandoffRedactionSet and the
// fail-closed CanaryScanRendered gate, then writes a 0600 unified patch file at
// <stagingDir>/patches/<safe-alias>.patch so pruneOldHandoffs manages patches
// alongside staged handoff media.
func StageRedactedPatchFile(stagingDir, alias, content string, set HandoffRedactionSet) (string, error) {
	stagingDir = strings.TrimSpace(stagingDir)
	if stagingDir == "" {
		return "", fmt.Errorf("staging directory is empty")
	}
	patchesDir := filepath.Join(filepath.Clean(stagingDir), handoffPatchesDirName)
	if err := ensurePrivateDir(patchesDir); err != nil {
		return "", err
	}
	safeAlias := sanitizePatchAlias(alias)
	patchPath := filepath.Join(patchesDir, safeAlias+".patch")
	if filepath.Dir(patchPath) != patchesDir {
		return "", fmt.Errorf("invalid patch alias %q", alias)
	}

	redacted := redactHandoffTextPreservingLayout(content, set)
	clean, _ := CanaryScanRendered(redacted, set)
	if clean != "" && !strings.HasSuffix(clean, "\n") {
		clean += "\n"
	}
	if err := atomicWrite(patchPath, []byte(clean), 0o600); err != nil {
		return "", err
	}
	return patchPath, nil
}

func sanitizePatchAlias(alias string) string {
	s := strings.ToLower(strings.TrimSpace(alias))
	s = strings.TrimSuffix(s, ".patch")
	s = strings.Trim(handoffSlugRE.ReplaceAllString(s, "-"), "-")
	if s == "" {
		return "worker"
	}
	if len(s) > 64 {
		s = strings.TrimRight(s[:64], "-")
		if s == "" {
			return "worker"
		}
	}
	return s
}

func resolvedUploadRoots(home, convID string) []string {
	if strings.TrimSpace(home) == "" || !isSafeConversationIDSegment(convID) {
		return nil
	}
	var roots []string
	for _, productDir := range []string{"antigravity-cli", "antigravity"} {
		brainBase := filepath.Clean(filepath.Join(home, ".gemini", productDir, "brain"))
		baseInfo, err := os.Lstat(brainBase)
		if err != nil || baseInfo.Mode()&os.ModeSymlink != 0 || !baseInfo.IsDir() {
			continue
		}
		resolvedBase, err := filepath.EvalSymlinks(brainBase)
		if err != nil {
			continue
		}
		convDir := filepath.Clean(filepath.Join(brainBase, convID))
		convInfo, err := os.Lstat(convDir)
		if err != nil || convInfo.Mode()&os.ModeSymlink != 0 || !convInfo.IsDir() {
			continue
		}
		uploadDir := filepath.Clean(filepath.Join(convDir, ".user_uploaded"))
		upInfo, err := os.Lstat(uploadDir)
		if err != nil || upInfo.Mode()&os.ModeSymlink != 0 || !upInfo.IsDir() {
			continue
		}
		resolvedUp, err := filepath.EvalSymlinks(uploadDir)
		if err != nil || !isPathWithinRoot(resolvedBase, resolvedUp) {
			continue
		}
		roots = append(roots, filepath.Clean(resolvedUp))
	}
	return roots
}

func collectUploadCandidates(home, convID string, turns []handoffTurn) []string {
	allowedRoots := resolvedUploadRoots(home, convID)
	if len(allowedRoots) == 0 {
		return nil
	}
	var uploadCandidates []string
	seenUpload := map[string]bool{}
	userCount := 0
	for i := len(turns) - 1; i >= 0 && userCount < maxHandoffUploadTurns; i-- {
		if turns[i].role != "user" {
			continue
		}
		userCount++
		for _, p := range turns[i].uploads {
			cleaned := filepath.Clean(strings.TrimSpace(p))
			if cleaned == "" || seenUpload[cleaned] || isDeniedWorktreePath(filepath.Base(cleaned)) {
				continue
			}
			info, err := os.Lstat(cleaned)
			if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() > maxStagedMediaBytes {
				continue
			}
			resolvedCand, evalErr := filepath.EvalSymlinks(cleaned)
			if evalErr != nil {
				continue
			}
			contained := false
			for _, root := range allowedRoots {
				if isPathWithinRoot(root, resolvedCand) && filepath.Clean(resolvedCand) != root {
					contained = true
					break
				}
			}
			if !contained {
				continue
			}
			seenUpload[cleaned] = true
			uploadCandidates = append(uploadCandidates, cleaned)
			if len(uploadCandidates) >= maxHandoffStagedUploads {
				return uploadCandidates
			}
		}
	}
	return uploadCandidates
}

func collectArtifactCandidates(home, convID string, referencedTexts []string) []string {
	if strings.TrimSpace(home) == "" || !isSafeConversationIDSegment(convID) {
		return nil
	}
	brainBase := filepath.Clean(filepath.Join(home, ".gemini", "antigravity-cli", "brain"))
	baseInfo, baseErr := os.Lstat(brainBase)
	if baseErr != nil || baseInfo.Mode()&os.ModeSymlink != 0 || !baseInfo.IsDir() {
		return nil
	}
	resolvedBrainBase, evalBaseErr := filepath.EvalSymlinks(brainBase)
	if evalBaseErr != nil {
		return nil
	}
	brainDir := filepath.Clean(filepath.Join(brainBase, convID))
	brainInfo, brainErr := os.Lstat(brainDir)
	if brainErr != nil || brainInfo.Mode()&os.ModeSymlink != 0 || !brainInfo.IsDir() {
		return nil
	}
	resolvedBrainDir, evalBrainErr := filepath.EvalSymlinks(brainDir)
	if evalBrainErr != nil || !isPathWithinRoot(resolvedBrainBase, resolvedBrainDir) {
		return nil
	}
	resolvedBrainDir = filepath.Clean(resolvedBrainDir)

	var artifactCandidates []string
	seen := map[string]bool{}
	addCandidate := func(cand string) {
		cand = filepath.Clean(cand)
		if seen[cand] || len(artifactCandidates) >= maxHandoffStagedArtifacts || isDeniedWorktreePath(filepath.Base(cand)) {
			return
		}
		info, err := os.Lstat(cand)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxStagedArtifactBytes {
			return
		}
		resolvedCand, evalErr := filepath.EvalSymlinks(cand)
		if evalErr != nil || !isPathWithinRoot(resolvedBrainDir, resolvedCand) {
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
	for _, p := range collectReferencedScratchCandidates(brainDir, resolvedBrainDir, referencedTexts) {
		addCandidate(p)
	}
	return artifactCandidates
}

func collectReferencedScratchCandidates(brainDir, resolvedBrainDir string, referencedTexts []string) []string {
	if len(referencedTexts) == 0 {
		return nil
	}
	scratchRoot := filepath.Clean(filepath.Join(brainDir, "scratch"))
	scratchInfo, scratchErr := os.Lstat(scratchRoot)
	if scratchErr != nil || scratchInfo.Mode()&os.ModeSymlink != 0 || !scratchInfo.IsDir() {
		return nil
	}
	resolvedScratchRoot, evalErr := filepath.EvalSymlinks(scratchRoot)
	if evalErr != nil || !isPathWithinRoot(resolvedBrainDir, resolvedScratchRoot) {
		return nil
	}
	resolvedScratchRoot = filepath.Clean(resolvedScratchRoot)

	seen := map[string]bool{}
	var out []string
	for _, text := range referencedTexts {
		for _, match := range handoffScratchPathRE.FindAllString(text, -1) {
			cleaned := filepath.Clean(strings.TrimRight(strings.TrimSpace(match), ".,;:)]}`\"'"))
			rel, err := filepath.Rel(scratchRoot, cleaned)
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			info, lerr := os.Lstat(cleaned)
			if lerr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				continue
			}
			resolvedCand, candEvalErr := filepath.EvalSymlinks(cleaned)
			if candEvalErr != nil || !isPathWithinRoot(resolvedScratchRoot, resolvedCand) {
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
	set HandoffRedactionSet,
	maxBytes int64,
) ([]string, []string) {
	var staged, all []string
	for i, src := range candidates {
		data, err := readBoundedRegularFile(src, maxBytes)
		if err != nil {
			delete(replacements, src)
			continue
		}
		if !isLikelyBinaryData(data) {
			text := decodeTextForRedaction(data)
			redacted := rewriteAndRedactHandoffTextPreservingLayout(text, replacements, set)
			clean, _ := CanaryScanRendered(redacted, set)
			data = []byte(clean)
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

func decodeTextForRedaction(data []byte) string {
	enc := detectUTF16Encoding(data)
	if enc == utf16None {
		return string(data)
	}
	return decodeUTF16Text(data, enc)
}

func detectUTF16Encoding(data []byte) utf16Encoding {
	if len(data) < 2 {
		return utf16None
	}
	if data[0] == 0xFF && data[1] == 0xFE {
		// Distinguish UTF-16LE BOM from UTF-32LE BOM (FF FE 00 00).
		if len(data) >= 4 && data[2] == 0x00 && data[3] == 0x00 {
			return utf16None
		}
		body := data[2:]
		if len(body) == 0 || isPrintableUTF16Sample(body, true) {
			return utf16LEBOM
		}
		return utf16None
	}
	if data[0] == 0xFE && data[1] == 0xFF {
		body := data[2:]
		if len(body) == 0 || isPrintableUTF16Sample(body, false) {
			return utf16BEBOM
		}
		return utf16None
	}
	if len(data) < 4 || len(data)%2 != 0 {
		return utf16None
	}
	sample := data
	if len(sample) > 512 {
		sample = sample[:512]
	}
	pairs := len(sample) / 2
	leNullASCII := 0
	beNullASCII := 0
	evenNulls := 0
	oddNulls := 0
	for i := 0; i < pairs; i++ {
		b0, b1 := sample[2*i], sample[2*i+1]
		if b0 == 0 {
			evenNulls++
		}
		if b1 == 0 {
			oddNulls++
		}
		if b1 == 0 && isPrintableASCIITextByte(b0) {
			leNullASCII++
		}
		if b0 == 0 && isPrintableASCIITextByte(b1) {
			beNullASCII++
		}
	}
	if evenNulls == 0 && leNullASCII*100 >= pairs*60 && isPrintableUTF16Sample(sample, true) {
		return utf16LENoBOM
	}
	if oddNulls == 0 && beNullASCII*100 >= pairs*60 && isPrintableUTF16Sample(sample, false) {
		return utf16BENoBOM
	}
	return utf16None
}

func isPrintableASCIITextByte(b byte) bool {
	return (b >= 0x20 && b <= 0x7E) || b == '\t' || b == '\n' || b == '\r'
}

func isPrintableUTF16Sample(body []byte, littleEndian bool) bool {
	sample := body
	if len(sample) > 512 {
		sample = sample[:512]
	}
	n := len(sample) &^ 1
	if n == 0 {
		return false
	}
	units := make([]uint16, n/2)
	for i := range units {
		if littleEndian {
			units[i] = binary.LittleEndian.Uint16(sample[2*i : 2*i+2])
		} else {
			units[i] = binary.BigEndian.Uint16(sample[2*i : 2*i+2])
		}
	}
	runes := utf16.Decode(units)
	if len(runes) == 0 {
		return false
	}
	ctrl := 0
	for _, r := range runes {
		if r == 0 {
			return false
		}
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
			ctrl++
		}
	}
	return ctrl*20 <= len(runes)
}

func decodeUTF16Text(data []byte, enc utf16Encoding) string {
	body := data
	var littleEndian bool
	switch enc {
	case utf16LEBOM:
		body = data[2:]
		littleEndian = true
	case utf16BEBOM:
		body = data[2:]
		littleEndian = false
	case utf16LENoBOM:
		littleEndian = true
	case utf16BENoBOM:
		littleEndian = false
	default:
		return string(data)
	}
	n := len(body) &^ 1
	units := make([]uint16, n/2)
	for i := range units {
		if littleEndian {
			units[i] = binary.LittleEndian.Uint16(body[2*i : 2*i+2])
		} else {
			units[i] = binary.BigEndian.Uint16(body[2*i : 2*i+2])
		}
	}
	return string(utf16.Decode(units))
}

func hasBinaryMagicPrefix(data []byte) bool {
	prefixes := [][]byte{
		{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'},
		{0xFF, 0xD8, 0xFF},
		[]byte("GIF87a"),
		[]byte("GIF89a"),
		[]byte("%PDF-"),
		{'P', 'K', 0x03, 0x04},
		{0x1F, 0x8B},
		{0x7F, 'E', 'L', 'F'},
	}
	for _, p := range prefixes {
		if bytes.HasPrefix(data, p) {
			return true
		}
	}
	return false
}

func isLikelyBinaryData(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	// Detect UTF-16 BOM / BOM-less UTF-16 text cleanly so it is decoded and
	// redacted instead of being misclassified as binary.
	if detectUTF16Encoding(data) != utf16None {
		return false
	}
	if hasBinaryMagicPrefix(data) {
		return true
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return true
	}
	return !utf8.Valid(data)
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
	if text == "" || len(replacements) == 0 {
		return text
	}
	keys := make([]string, 0, len(replacements))
	for orig, dst := range replacements {
		if orig != "" && dst != "" {
			keys = append(keys, orig)
		}
	}
	if len(keys) == 0 {
		return text
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	pairs := make([]string, 0, len(keys)*2)
	for _, orig := range keys {
		pairs = append(pairs, orig, replacements[orig])
	}
	return strings.NewReplacer(pairs...).Replace(text)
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
// applies the fail-closed CanaryScanRendered gate, writes handoff-<slug>-<ts>.md
// (mode 0600), and prunes paired handoffs.
func writeHandoffBriefWithContext(home, cwd, briefMD, contextMD string) (briefPath, contextPath string, err error) {
	return writeHandoffBriefWithContextAndSet(home, cwd, briefMD, contextMD, HandoffRedactionSet{})
}

// writeHandoffBriefWithContextAndSet is writeHandoffBriefWithContext wired with
// the full dynamic HandoffRedactionSet for the fail-closed CanaryScanRendered gate.
func writeHandoffBriefWithContextAndSet(home, cwd, briefMD, contextMD string, set HandoffRedactionSet) (briefPath, contextPath string, err error) {
	return writeHandoffBriefWithContextAndProtectedMedia(home, cwd, briefMD, contextMD, set, nil)
}

// writeHandoffBriefWithContextAndProtectedMedia writes Tier-1 and optional
// Tier-2 handoff files and explicitly protects the freshly written brief pair
// plus any newly staged media/patch directories from write-time pruning before
// the supervisor persists the updated HandoffChain JSON.
func writeHandoffBriefWithContextAndProtectedMedia(
	home, cwd, briefMD, contextMD string,
	set HandoffRedactionSet,
	protectMediaPaths []string,
) (briefPath, contextPath string, err error) {
	home = strings.TrimSpace(home)
	if home == "" {
		return "", "", fmt.Errorf("home directory is empty")
	}
	dir := handoffBaseDir(home)
	if mkdirErr := ensurePrivateDir(dir); mkdirErr != nil {
		return "", "", mkdirErr
	}
	stem := fmt.Sprintf("handoff-%s-%d", handoffSlug(cwd), time.Now().UTC().UnixNano())
	finalBrief, _ := CanaryScanRendered(briefMD, set)
	if strings.TrimSpace(contextMD) != "" {
		cleanContext, _ := CanaryScanRendered(contextMD, set)
		contextPath = filepath.Join(dir, stem+"-context.md")
		if writeErr := atomicWrite(contextPath, []byte(cleanContext), 0o600); writeErr != nil {
			return "", "", writeErr
		}
		if toc := buildContextBundleTOC(contextPath, cleanContext); toc != "" {
			finalBrief = injectContextBundleTOC(finalBrief, toc)
		}
	}
	finalBrief, _ = CanaryScanRendered(finalBrief, set)
	briefPath = filepath.Join(dir, stem+".md")
	if writeErr := atomicWrite(briefPath, []byte(finalBrief), 0o600); writeErr != nil {
		return "", "", writeErr
	}
	protectBriefStems := map[string]bool{stem: true}
	protectMediaNames := map[string]bool{}
	mediaPrefix := filepath.ToSlash(filepath.Clean(filepath.Join(dir, handoffMediaDirName))) + "/"
	for _, p := range protectMediaPaths {
		recordPinnedPathRef(p, mediaPrefix, protectBriefStems, protectMediaNames)
	}
	pruneOldHandoffsProtected(dir, maxRetainedHandoffs, maxHandoffTotalBytes, protectBriefStems, protectMediaNames)
	if legacyDir := legacyHandoffBaseDir(home); legacyDir != dir {
		pruneOldHandoffsProtected(legacyDir, maxRetainedHandoffs, maxHandoffTotalBytes, protectBriefStems, protectMediaNames)
	}
	return briefPath, contextPath, nil
}

type handoffPruneItem struct {
	id      string
	paths   []string
	isDir   bool
	modTime time.Time
	bytes   int64
	pinned  bool
}

func pruneOldHandoffs(dir string, keep int) {
	pruneOldHandoffsProtected(dir, keep, maxHandoffTotalBytes, nil, nil)
}

func pruneOldHandoffsWithLimits(dir string, keep int, maxBytes int64) {
	pruneOldHandoffsProtected(dir, keep, maxBytes, nil, nil)
}

func pruneOldHandoffsProtected(dir string, keep int, maxBytes int64, protectBriefStems, protectMediaNames map[string]bool) {
	if keep < 0 {
		keep = 0
	}
	pinnedStems, pinnedMedia := collectPinnedHandoffRefs(dir)
	for stem, ok := range protectBriefStems {
		if ok && stem != "" {
			pinnedStems[stem] = true
		}
	}
	for name, ok := range protectMediaNames {
		if ok && name != "" {
			pinnedMedia[name] = true
		}
	}

	briefGroups := collectHandoffBriefPairs(dir, pinnedStems)
	survivingBriefs := pruneHandoffItemsByCount(briefGroups, keep)

	mediaDirs := collectHandoffMediaDirs(dir, pinnedMedia)
	survivingMedia := pruneHandoffItemsByCount(mediaDirs, keep)

	if maxBytes <= 0 {
		return
	}

	var totalBytes int64
	for _, b := range survivingBriefs {
		totalBytes += b.bytes
	}
	for _, m := range survivingMedia {
		totalBytes += m.bytes
	}
	if totalBytes <= maxBytes {
		return
	}

	// Never delete the single newest brief pair during byte-cap eviction so a
	// freshly written handoff brief survives even under heavy historical media.
	newestBriefID := ""
	if len(survivingBriefs) > 0 {
		newestBriefID = survivingBriefs[0].id
	}

	evictable := make([]*handoffPruneItem, 0, len(survivingBriefs)+len(survivingMedia))
	for _, b := range survivingBriefs {
		if b.pinned || b.id == newestBriefID {
			continue
		}
		evictable = append(evictable, b)
	}
	for _, m := range survivingMedia {
		if m.pinned {
			continue
		}
		evictable = append(evictable, m)
	}
	sort.Slice(evictable, func(i, j int) bool {
		if evictable[i].modTime.Equal(evictable[j].modTime) {
			return evictable[i].id < evictable[j].id
		}
		return evictable[i].modTime.Before(evictable[j].modTime)
	})
	for _, item := range evictable {
		if totalBytes <= maxBytes {
			break
		}
		removeHandoffPruneItem(item)
		totalBytes -= item.bytes
	}
}

func collectHandoffBriefPairs(dir string, pinnedStems map[string]bool) []*handoffPruneItem {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	byStem := map[string]*handoffPruneItem{}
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
		item := byStem[stem]
		if item == nil {
			item = &handoffPruneItem{
				id:     stem,
				pinned: pinnedStems[stem],
			}
			byStem[stem] = item
		}
		item.paths = append(item.paths, filepath.Join(dir, name))
		item.bytes += info.Size()
		if info.ModTime().After(item.modTime) {
			item.modTime = info.ModTime()
		}
	}
	groups := make([]*handoffPruneItem, 0, len(byStem))
	for _, g := range byStem {
		groups = append(groups, g)
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].modTime.Equal(groups[j].modTime) {
			return groups[i].id > groups[j].id
		}
		return groups[i].modTime.After(groups[j].modTime)
	})
	return groups
}

func collectHandoffMediaDirs(dir string, pinnedMedia map[string]bool) []*handoffPruneItem {
	mediaDir := filepath.Join(dir, handoffMediaDirName)
	entries, err := os.ReadDir(mediaDir)
	if err != nil {
		return nil
	}
	dirs := make([]*handoffPruneItem, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, infoErr := e.Info()
		if infoErr != nil {
			continue
		}
		name := e.Name()
		fullPath := filepath.Join(mediaDir, name)
		dirs = append(dirs, &handoffPruneItem{
			id:      name,
			paths:   []string{fullPath},
			isDir:   true,
			modTime: info.ModTime(),
			bytes:   dirSizeBytes(fullPath),
			pinned:  pinnedMedia[name],
		})
	}
	sort.Slice(dirs, func(i, j int) bool {
		if dirs[i].modTime.Equal(dirs[j].modTime) {
			return dirs[i].id > dirs[j].id
		}
		return dirs[i].modTime.After(dirs[j].modTime)
	})
	return dirs
}

// pruneHandoffItemsByCount retains every pinned item plus enough newest unpinned
// items so total kept is max(keep, pinnedCount). items must be sorted newest-first.
func pruneHandoffItemsByCount(items []*handoffPruneItem, keep int) []*handoffPruneItem {
	if len(items) == 0 {
		return nil
	}
	pinnedCount := 0
	for _, item := range items {
		if item.pinned {
			pinnedCount++
		}
	}
	unpinnedBudget := keep - pinnedCount
	if unpinnedBudget < 0 {
		unpinnedBudget = 0
	}
	surviving := make([]*handoffPruneItem, 0, len(items))
	unpinnedKept := 0
	for _, item := range items {
		if item.pinned {
			surviving = append(surviving, item)
			continue
		}
		if unpinnedKept < unpinnedBudget {
			unpinnedKept++
			surviving = append(surviving, item)
			continue
		}
		removeHandoffPruneItem(item)
	}
	return surviving
}

func removeHandoffPruneItem(item *handoffPruneItem) {
	if item == nil {
		return
	}
	for _, fp := range item.paths {
		if item.isDir {
			_ = os.RemoveAll(fp) // best-effort pruning of stale staged media and patches
		} else {
			_ = os.Remove(fp) // best-effort pruning of stale handoff files
		}
	}
}

func dirSizeBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, infoErr := d.Info(); infoErr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

func collectPinnedHandoffRefs(dir string) (pinnedBriefStems map[string]bool, pinnedMediaNames map[string]bool) {
	pinnedBriefStems = map[string]bool{}
	pinnedMediaNames = map[string]bool{}
	mediaPrefix := filepath.ToSlash(filepath.Clean(filepath.Join(dir, handoffMediaDirName))) + "/"
	chainDirs := []string{filepath.Join(dir, handoffChainsDirName)}
	if legacyChains := filepath.Join(filepath.Dir(dir), "agy-swap", "handoffs", handoffChainsDirName); legacyChains != chainDirs[0] {
		chainDirs = append(chainDirs, legacyChains)
	}
	for _, chainsDir := range chainDirs {
		entries, err := os.ReadDir(chainsDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
				continue
			}
			chainPath := filepath.Join(chainsDir, e.Name())
			linfo, lerr := os.Lstat(chainPath)
			if lerr != nil || linfo.Mode()&os.ModeSymlink != 0 || linfo.Size() <= 0 || linfo.Size() > maxChainMetadataBytes {
				continue
			}
			raw, readErr := os.ReadFile(chainPath)
			if readErr != nil || len(raw) == 0 {
				continue
			}
			var doc map[string]any
			if json.Unmarshal(raw, &doc) != nil || doc == nil {
				continue
			}
			pid := extractPositiveIntArg(doc, "supervisor_pid", "supervisorPid", "pid")
			if pid <= 0 || !isProcessAlive(pid) {
				continue
			}
			extractPinnedRefsFromValue(doc, mediaPrefix, pinnedBriefStems, pinnedMediaNames)
		}
	}
	return pinnedBriefStems, pinnedMediaNames
}

func extractPinnedRefsFromValue(val any, mediaPrefix string, pinnedBriefStems, pinnedMediaNames map[string]bool) {
	switch typed := val.(type) {
	case string:
		recordPinnedPathRef(typed, mediaPrefix, pinnedBriefStems, pinnedMediaNames)
	case map[string]any:
		for _, v := range typed {
			extractPinnedRefsFromValue(v, mediaPrefix, pinnedBriefStems, pinnedMediaNames)
		}
	case []any:
		for _, item := range typed {
			extractPinnedRefsFromValue(item, mediaPrefix, pinnedBriefStems, pinnedMediaNames)
		}
	}
}

func recordPinnedPathRef(raw, mediaPrefix string, pinnedBriefStems, pinnedMediaNames map[string]bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return
	}
	slash := filepath.ToSlash(trimmed)
	base := path.Base(slash)
	if strings.HasPrefix(base, "handoff-") && strings.HasSuffix(base, ".md") {
		stem := strings.TrimSuffix(base, ".md")
		stem = strings.TrimSuffix(stem, "-context")
		if stem != "" {
			pinnedBriefStems[stem] = true
		}
	}
	if strings.HasPrefix(slash, mediaPrefix) {
		rest := strings.TrimPrefix(slash, mediaPrefix)
		if seg := firstPathSegment(rest); seg != "" {
			pinnedMediaNames[seg] = true
		}
		return
	}
	marker := "/handoffs/" + handoffMediaDirName + "/"
	if idx := strings.Index(slash, marker); idx >= 0 {
		rest := slash[idx+len(marker):]
		if seg := firstPathSegment(rest); seg != "" {
			pinnedMediaNames[seg] = true
		}
	}
}

func firstPathSegment(p string) string {
	p = strings.TrimLeft(p, "/")
	if p == "" {
		return ""
	}
	if idx := strings.IndexByte(p, '/'); idx >= 0 {
		return p[:idx]
	}
	return p
}
