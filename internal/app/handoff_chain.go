package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/config"
)

const (
	maxChainFailedApproaches  = 8
	maxChainRefinements       = 12
	maxChainQADecisions       = 32
	maxChainTouchedFiles      = 40
	maxChainReferencedFiles   = 24
	maxChainGoalRunes         = 4000
	maxChainRefinementRunes   = 1200
	maxChainVerificationRunes = 800
	maxChainFailedRunes       = 500
	maxChainGitLogLines       = 15
)

var (
	handoffChainIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,79}$`)
	gitHexSHARE      = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)
)

// HandoffGoalAnchor stores the immutable initial user goal, append-only human
// refinements, sticky slash/plan/language state, and deduplicated user Q&A
// decisions across an entire swap chain.
type HandoffGoalAnchor struct {
	InitialRequest string           `json:"initial_request"`
	Refinements    []string         `json:"refinements,omitempty"`
	ModeState      handoffModeState `json:"mode_state"`
	QADecisions    []handoffQAPair  `json:"qa_decisions,omitempty"`
}

// HandoffChain is the supervisor-owned canonical handoff state persisted at
// <paths.ChainsDirPath()>/<chain-id>.json (0600 inside 0700 dir). ChainID is an
// agy-swap-local random hex identifier — never an Antigravity convID and never
// emitted into prompts.
type HandoffChain struct {
	ChainID          string            `json:"chain_id"`
	SupervisorPID    int               `json:"supervisor_pid"`
	Status           string            `json:"status,omitempty"`
	Generation       int               `json:"generation"`
	BaseGitHead      string            `json:"base_git_head,omitempty"`
	CWD              string            `json:"cwd,omitempty"`
	GoalAnchor       HandoffGoalAnchor `json:"goal_anchor"`
	FailedApproaches []string          `json:"failed_approaches,omitempty"`
	TouchedFiles     []string          `json:"touched_files,omitempty"`
	LastVerification string            `json:"last_verification,omitempty"`
	ReferencedBriefs []string          `json:"referenced_briefs,omitempty"`
	ReferencedMedia  []string          `json:"referenced_media,omitempty"`
	UpdatedAt        string            `json:"updated_at,omitempty"`
}

// HandoffChainUpdate supplies incremental observations to merge into a
// HandoffChain before scrubbing and persisting it with 0600 permissions.
type HandoffChainUpdate struct {
	Scan             *handoffTranscriptScan
	FallbackPrompt   string
	ExtraUserPrompt  string
	OrigArgs         []string
	ModeState        *handoffModeState
	QADecisions      []handoffQAPair
	FailedApproaches []string
	TouchedFiles     []string
	LastVerification string
	BriefPath        string
	ContextPath      string
	StagedMedia      []string
	IncrementGen     bool
	Status           string
}

// HasUnattendedMode reports whether the chain is running under an unattended
// continuation mode (/goal or /swarm).
func (c *HandoffChain) HasUnattendedMode() bool {
	if c == nil {
		return false
	}
	return c.GoalAnchor.ModeState.hasSlashMode("/goal") || c.GoalAnchor.ModeState.hasSlashMode("/swarm")
}

func newHandoffChainID() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generate handoff chain id: %w", err)
	}
	return "chain-" + hex.EncodeToString(buf[:]), nil
}

func handoffChainFilePath(paths config.Paths, chainID string) (string, error) {
	chainsDir := strings.TrimSpace(paths.ChainsDirPath())
	if chainsDir == "" {
		return "", errors.New("handoff chains directory is empty")
	}
	chainID = strings.TrimSpace(chainID)
	if !handoffChainIDRE.MatchString(chainID) {
		return "", fmt.Errorf("invalid handoff chain id %q", chainID)
	}
	cleanDir := filepath.Clean(chainsDir)
	target := filepath.Join(cleanDir, chainID+".json")
	if filepath.Dir(target) != cleanDir {
		return "", fmt.Errorf("handoff chain id escapes chains dir: %q", chainID)
	}
	return target, nil
}

// LoadOrCreateHandoffChain loads an existing supervisor chain from
// <paths.ChainsDirPath()>/<chainID>.json or creates and persists a new chain
// with a fresh agy-swap-local random hex ChainID.
func LoadOrCreateHandoffChain(paths config.Paths, chainID, cwd string, supervisorPID int) (*HandoffChain, error) {
	chainsDir := strings.TrimSpace(paths.ChainsDirPath())
	if chainsDir == "" {
		return nil, errors.New("handoff chains directory is empty")
	}
	if err := ensurePrivateDir(chainsDir); err != nil {
		return nil, fmt.Errorf("create handoff chains dir: %w", err)
	}
	if supervisorPID <= 0 {
		supervisorPID = os.Getpid()
	}
	rawCwd := ""
	cleanCwd := ""
	if trimmed := strings.TrimSpace(cwd); trimmed != "" {
		rawCwd = filepath.Clean(trimmed)
		// Scrub before filepath.Clean so patterns like "1//" are not collapsed to "1/".
		if scrubbed := scrubChainText(trimmed, HandoffRedactionSet{}); scrubbed != "" {
			cleanCwd = filepath.Clean(scrubbed)
		}
	}

	chainID = strings.TrimSpace(chainID)
	if chainID != "" {
		chainPath, pathErr := handoffChainFilePath(paths, chainID)
		if pathErr != nil {
			return nil, pathErr
		}
		loaded, ok, loadErr := readHandoffChainFile(chainPath)
		if loadErr != nil {
			return nil, loadErr
		}
		if ok {
			loaded.ChainID = chainID
			loaded.SupervisorPID = supervisorPID
			if loaded.Status == "" {
				loaded.Status = "active"
			}
			if loaded.CWD == "" && cleanCwd != "" {
				loaded.CWD = cleanCwd
			} else if loaded.CWD != "" {
				loaded.CWD = scrubChainText(loaded.CWD, HandoffRedactionSet{})
			}
			if !gitHexSHARE.MatchString(loaded.BaseGitHead) {
				if rawCwd != "" {
					loaded.BaseGitHead = gitHeadSHA(rawCwd)
				} else if loaded.CWD != "" {
					loaded.BaseGitHead = gitHeadSHA(loaded.CWD)
				}
			}
			return loaded, nil
		}
	} else {
		generated, genErr := newHandoffChainID()
		if genErr != nil {
			return nil, genErr
		}
		chainID = generated
	}

	chain := &HandoffChain{
		ChainID:       chainID,
		SupervisorPID: supervisorPID,
		Status:        "active",
		Generation:    0,
		BaseGitHead:   gitHeadSHA(rawCwd),
		CWD:           cleanCwd,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
	}
	if err := SaveHandoffChain(paths, chain, HandoffRedactionSet{}); err != nil {
		return nil, err
	}
	return chain, nil
}

func readHandoffChainFile(path string) (*HandoffChain, bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, false, fmt.Errorf("refusing symlink handoff chain file: %s", path)
	}
	if info.IsDir() || info.Size() <= 0 || info.Size() > maxChainMetadataBytes {
		return nil, false, fmt.Errorf("invalid handoff chain file size: %d", info.Size())
	}
	raw, readErr := os.ReadFile(path)
	if readErr != nil {
		return nil, false, readErr
	}
	var chain HandoffChain
	if unmarshalErr := json.Unmarshal(raw, &chain); unmarshalErr != nil {
		return nil, false, fmt.Errorf("parse handoff chain file: %w", unmarshalErr)
	}
	return &chain, true, nil
}

// SaveHandoffChain scrubs every stored string through RedactHandoffTextWithSet,
// ScrubHandoffSecrets, and CanaryScanRendered before persisting the chain file
// atomically with mode 0600 inside a 0700 directory.
func SaveHandoffChain(paths config.Paths, chain *HandoffChain, set HandoffRedactionSet) error {
	if chain == nil {
		return errors.New("handoff chain is nil")
	}
	chainsDir := strings.TrimSpace(paths.ChainsDirPath())
	if chainsDir == "" {
		return errors.New("handoff chains directory is empty")
	}
	if err := ensurePrivateDir(chainsDir); err != nil {
		return fmt.Errorf("create handoff chains dir: %w", err)
	}
	chainPath, err := handoffChainFilePath(paths, chain.ChainID)
	if err != nil {
		return err
	}
	scrubHandoffChain(chain, set)
	data, marshalErr := json.MarshalIndent(chain, "", "  ")
	if marshalErr != nil {
		return fmt.Errorf("marshal handoff chain: %w", marshalErr)
	}
	data = append(data, '\n')
	return atomicWrite(chainPath, data, 0o600)
}

// UpdateHandoffChain merges new transcript, mode, Q&A, failure, verification,
// and brief/media pinning observations into chain while preserving the
// immutable GoalAnchor.InitialRequest, scrubs every stored string, and persists
// the chain with 0600 permissions.
func UpdateHandoffChain(paths config.Paths, chain *HandoffChain, upd HandoffChainUpdate, set HandoffRedactionSet) error {
	if chain == nil {
		return errors.New("handoff chain is nil")
	}
	applyHandoffChainUpdate(chain, upd, set)
	return SaveHandoffChain(paths, chain, set)
}

// applyHandoffChainUpdate merges upd into chain in memory and scrubs all
// updated strings so callers can render fresh briefs before persisting to disk.
func applyHandoffChainUpdate(chain *HandoffChain, upd HandoffChainUpdate, set HandoffRedactionSet) {
	if chain == nil {
		return
	}
	if upd.IncrementGen {
		chain.Generation++
	}
	if status := strings.TrimSpace(upd.Status); status != "" {
		chain.Status = status
	} else if chain.Status == "" {
		chain.Status = "active"
	}
	if chain.SupervisorPID <= 0 {
		chain.SupervisorPID = os.Getpid()
	}
	if !gitHexSHARE.MatchString(chain.BaseGitHead) && chain.CWD != "" {
		chain.BaseGitHead = gitHeadSHA(chain.CWD)
	}

	if len(upd.OrigArgs) > 0 && chain.Generation <= 1 {
		if strings.EqualFold(extractModeFlagFromArgs(upd.OrigArgs), "plan") {
			chain.GoalAnchor.ModeState.PlanModeActive = true
		}
	}

	var userPrompts []string
	if upd.Scan != nil {
		for _, t := range upd.Scan.turns {
			if t.role != "user" {
				continue
			}
			if trimmed := strings.TrimSpace(t.text); trimmed != "" && !isSyntheticAutoSwapPrompt(trimmed) {
				userPrompts = append(userPrompts, trimmed)
			}
		}
	}
	if len(userPrompts) == 0 {
		if fb := strings.TrimSpace(upd.FallbackPrompt); fb != "" && !isSyntheticAutoSwapPrompt(fb) {
			userPrompts = append(userPrompts, fb)
		}
	}
	if extra := strings.TrimSpace(upd.ExtraUserPrompt); extra != "" && !isSyntheticAutoSwapPrompt(extra) {
		userPrompts = append(userPrompts, extra)
	}

	planDecided := false
	planVal := false
	for _, rawPrompt := range userPrompts {
		scrubbed := scrubChainText(rawPrompt, set)
		if scrubbed == "" {
			continue
		}
		for _, tok := range detectSlashCommandToken(scrubbed) {
			switch tok {
			case "/plan", "/planning":
				planDecided = true
				planVal = true
			case "/fast":
				planDecided = true
				planVal = false
			}
		}
		updateModeStateFromText(&chain.GoalAnchor.ModeState, scrubbed)
		if chain.GoalAnchor.InitialRequest == "" {
			chain.GoalAnchor.InitialRequest = truncateRunes(scrubbed, maxChainGoalRunes)
			continue
		}
		if stripLeadingSlashModeTokens(scrubbed) == "" {
			continue
		}
		recordChainRefinement(chain, scrubbed)
	}

	if upd.Scan != nil {
		if upd.Scan.planModeActive {
			planDecided = true
			planVal = true
			chain.GoalAnchor.ModeState.PlanModeActive = true
		} else if upd.Scan.planModeExplicit || strings.TrimSpace(upd.Scan.latestPlan) != "" {
			planDecided = true
			planVal = false
			chain.GoalAnchor.ModeState.PlanModeActive = false
		}
		if lang := detectUserLanguage(upd.Scan.turns); lang != "" {
			chain.GoalAnchor.ModeState.UserLanguage = lang
		}
		mergeChainQAs(chain, upd.Scan.allQAs, set)
		mergeChainStrings(&chain.TouchedFiles, allSuccessfulScanEdits(upd.Scan), maxChainTouchedFiles, set)
		observeScanCommandsForChain(chain, upd.Scan.allCmds, set)
	}

	if upd.ModeState != nil {
		mergeChainModeState(&chain.GoalAnchor.ModeState, *upd.ModeState, set)
	}
	if planDecided {
		chain.GoalAnchor.ModeState.PlanModeActive = planVal
	}
	if len(upd.QADecisions) > 0 {
		mergeChainQAs(chain, upd.QADecisions, set)
	}
	for _, failed := range upd.FailedApproaches {
		appendChainFailedApproach(chain, failed, set)
	}
	if len(upd.TouchedFiles) > 0 {
		mergeChainStrings(&chain.TouchedFiles, upd.TouchedFiles, maxChainTouchedFiles, set)
	}
	if v := scrubChainText(upd.LastVerification, set); v != "" {
		chain.LastVerification = truncateRunes(v, maxChainVerificationRunes)
	}
	var briefRefs []string
	if strings.TrimSpace(upd.BriefPath) != "" {
		briefRefs = append(briefRefs, upd.BriefPath)
	}
	if strings.TrimSpace(upd.ContextPath) != "" {
		briefRefs = append(briefRefs, upd.ContextPath)
	}
	if len(briefRefs) > 0 {
		mergeChainStrings(&chain.ReferencedBriefs, briefRefs, maxChainReferencedFiles, set)
	}
	if len(upd.StagedMedia) > 0 {
		mergeChainStrings(&chain.ReferencedMedia, upd.StagedMedia, maxChainReferencedFiles, set)
	}

	chain.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	scrubHandoffChain(chain, set)
}

func scrubChainText(raw string, set HandoffRedactionSet) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	redacted := RedactHandoffTextWithSet(trimmed, set)
	clean, _ := CanaryScanRendered(redacted, set)
	return strings.TrimSpace(clean)
}

func scrubHandoffChain(chain *HandoffChain, set HandoffRedactionSet) {
	if chain == nil {
		return
	}
	if !gitHexSHARE.MatchString(chain.BaseGitHead) {
		chain.BaseGitHead = ""
	}
	if chain.CWD != "" {
		chain.CWD = scrubChainText(chain.CWD, set)
	}
	chain.GoalAnchor.InitialRequest = truncateRunes(scrubChainText(chain.GoalAnchor.InitialRequest, set), maxChainGoalRunes)
	chain.GoalAnchor.Refinements = scrubStringSlice(chain.GoalAnchor.Refinements, maxChainRefinements, maxChainRefinementRunes, set)
	chain.GoalAnchor.ModeState.UserLanguage = scrubChainText(chain.GoalAnchor.ModeState.UserLanguage, set)
	chain.GoalAnchor.ModeState.LastRealUserPrompt = truncateRunes(scrubChainText(chain.GoalAnchor.ModeState.LastRealUserPrompt, set), maxHandoffTurnRunes)

	var cleanModes []string
	seenModes := map[string]bool{}
	for _, m := range chain.GoalAnchor.ModeState.ActiveSlashModes {
		norm := lowerASCII(strings.TrimSpace(m))
		if isSupportedSlashModeToken(norm) && !seenModes[norm] {
			seenModes[norm] = true
			cleanModes = append(cleanModes, norm)
		}
	}
	chain.GoalAnchor.ModeState.ActiveSlashModes = cleanModes

	var cleanQAs []handoffQAPair
	seenQA := map[string]bool{}
	for _, qa := range chain.GoalAnchor.QADecisions {
		q := scrubChainText(qa.Question, set)
		a := scrubChainText(qa.Answer, set)
		if q == "" && a == "" {
			continue
		}
		key := lowerASCII(q) + "\x00" + lowerASCII(a)
		if seenQA[key] {
			continue
		}
		seenQA[key] = true
		cleanQAs = append(cleanQAs, handoffQAPair{Question: q, Answer: a})
	}
	if len(cleanQAs) > maxChainQADecisions {
		cleanQAs = cleanQAs[len(cleanQAs)-maxChainQADecisions:]
	}
	chain.GoalAnchor.QADecisions = cleanQAs

	chain.FailedApproaches = scrubStringSlice(chain.FailedApproaches, maxChainFailedApproaches, maxChainFailedRunes, set)
	chain.TouchedFiles = scrubStringSlice(chain.TouchedFiles, maxChainTouchedFiles, 400, set)
	chain.LastVerification = truncateRunes(scrubChainText(chain.LastVerification, set), maxChainVerificationRunes)
	chain.ReferencedBriefs = scrubStringSlice(chain.ReferencedBriefs, maxChainReferencedFiles, 512, set)
	chain.ReferencedMedia = scrubStringSlice(chain.ReferencedMedia, maxChainReferencedFiles, 512, set)
}

func scrubStringSlice(items []string, maxCount, maxRunes int, set HandoffRedactionSet) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		clean := scrubChainText(raw, set)
		if clean == "" {
			continue
		}
		if maxRunes > 0 {
			clean = truncateRunes(clean, maxRunes)
		}
		if seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	if maxCount > 0 && len(out) > maxCount {
		out = out[len(out)-maxCount:]
	}
	return out
}

func recordChainRefinement(chain *HandoffChain, scrubbed string) {
	if chain == nil || scrubbed == "" {
		return
	}
	trimmed := truncateRunes(scrubbed, maxChainRefinementRunes)
	if strings.EqualFold(trimmed, strings.TrimSpace(chain.GoalAnchor.InitialRequest)) {
		return
	}
	for _, existing := range chain.GoalAnchor.Refinements {
		if strings.EqualFold(existing, trimmed) {
			return
		}
	}
	chain.GoalAnchor.Refinements = append(chain.GoalAnchor.Refinements, trimmed)
	if len(chain.GoalAnchor.Refinements) > maxChainRefinements {
		chain.GoalAnchor.Refinements = chain.GoalAnchor.Refinements[len(chain.GoalAnchor.Refinements)-maxChainRefinements:]
	}
}

func mergeChainModeState(dst *handoffModeState, src handoffModeState, set HandoffRedactionSet) {
	if dst == nil {
		return
	}
	dst.PlanModeActive = src.PlanModeActive
	for _, m := range src.ActiveSlashModes {
		norm := lowerASCII(strings.TrimSpace(m))
		if isSupportedSlashModeToken(norm) {
			dst.addSlashMode(norm)
		}
	}
	if lang := scrubChainText(src.UserLanguage, set); lang != "" {
		dst.UserLanguage = lang
	}
	if last := scrubChainText(src.LastRealUserPrompt, set); last != "" && !isSyntheticAutoSwapPrompt(last) {
		dst.LastRealUserPrompt = truncateRunes(last, maxHandoffTurnRunes)
	}
}

func mergeChainQAs(chain *HandoffChain, qas []handoffQAPair, set HandoffRedactionSet) {
	if chain == nil || len(qas) == 0 {
		return
	}
	seen := make(map[string]bool, len(chain.GoalAnchor.QADecisions)+len(qas))
	for _, existing := range chain.GoalAnchor.QADecisions {
		seen[lowerASCII(existing.Question)+"\x00"+lowerASCII(existing.Answer)] = true
	}
	for _, qa := range qas {
		q := scrubChainText(qa.Question, set)
		a := scrubChainText(qa.Answer, set)
		if q == "" && a == "" {
			continue
		}
		key := lowerASCII(q) + "\x00" + lowerASCII(a)
		if seen[key] {
			continue
		}
		seen[key] = true
		chain.GoalAnchor.QADecisions = append(chain.GoalAnchor.QADecisions, handoffQAPair{
			Question: q,
			Answer:   a,
		})
	}
	if len(chain.GoalAnchor.QADecisions) > maxChainQADecisions {
		chain.GoalAnchor.QADecisions = chain.GoalAnchor.QADecisions[len(chain.GoalAnchor.QADecisions)-maxChainQADecisions:]
	}
}

func mergeChainStrings(dst *[]string, items []string, maxCount int, set HandoffRedactionSet) {
	if dst == nil || len(items) == 0 {
		return
	}
	seen := make(map[string]bool, len(*dst)+len(items))
	for _, existing := range *dst {
		seen[existing] = true
	}
	for _, raw := range items {
		clean := scrubChainText(raw, set)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		*dst = append(*dst, clean)
	}
	if maxCount > 0 && len(*dst) > maxCount {
		*dst = (*dst)[len(*dst)-maxCount:]
	}
}

func appendChainFailedApproach(chain *HandoffChain, entry string, set HandoffRedactionSet) {
	if chain == nil {
		return
	}
	clean := truncateRunes(scrubChainText(entry, set), maxChainFailedRunes)
	if clean == "" {
		return
	}
	filtered := make([]string, 0, len(chain.FailedApproaches)+1)
	for _, existing := range chain.FailedApproaches {
		if existing != clean {
			filtered = append(filtered, existing)
		}
	}
	filtered = append(filtered, clean)
	if len(filtered) > maxChainFailedApproaches {
		filtered = filtered[len(filtered)-maxChainFailedApproaches:]
	}
	chain.FailedApproaches = filtered
}

func allSuccessfulScanEdits(scan *handoffTranscriptScan) []string {
	if scan == nil || len(scan.allEdits) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(scan.allEdits))
	var out []string
	for _, rec := range scan.allEdits {
		if rec.failed || rec.path == "" || seen[rec.path] {
			continue
		}
		seen[rec.path] = true
		out = append(out, rec.path)
	}
	return out
}

func observeScanCommandsForChain(chain *HandoffChain, cmds []handoffCmdOutcome, set HandoffRedactionSet) {
	if chain == nil || len(cmds) == 0 {
		return
	}
	for _, cmd := range cmds {
		cmdLine := scrubChainText(cmd.Command, set)
		if cmdLine == "" {
			continue
		}
		summary := compactChainCmdSummary(scrubChainText(cmd.Summary, set), 220)
		if cmd.Failed {
			entry := cmdLine
			if summary != "" {
				entry += " -> " + summary
			}
			appendChainFailedApproach(chain, entry, set)
		}
		if isVerificationCommand(cmdLine) {
			status := "ok"
			if cmd.Failed {
				status = "failed"
			}
			ver := fmt.Sprintf("`%s` (%s)", truncateRunes(cmdLine, 200), status)
			if summary != "" {
				ver += " -> " + truncateRunes(summary, 240)
			}
			chain.LastVerification = truncateRunes(ver, maxChainVerificationRunes)
		}
	}
}

func compactChainCmdSummary(s string, maxRunes int) string {
	var parts []string
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			parts = append(parts, trimmed)
			if len(parts) >= 3 {
				break
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return truncateRunes(strings.Join(parts, " | "), maxRunes)
}

func isVerificationCommand(cmdLine string) bool {
	lower := lowerASCII(cmdLine)
	for _, marker := range []string{
		"go test",
		"go vet",
		"golangci-lint",
		"make test",
		"make qa",
		"make check",
		"make release-check",
		"npm test",
		"pnpm test",
		"yarn test",
		"bun test",
		"node --test",
		"pytest",
		"cargo test",
		"vitest",
		"jest",
		"tsc --noemit",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// RenderCanonicalGoalAnchor renders the immutable Goal Anchor section for
// Tier-1 handoff briefs. It NEVER emits ChainID or SupervisorPID.
func RenderCanonicalGoalAnchor(chain *HandoffChain) string {
	if chain == nil {
		return ""
	}
	initial := strings.TrimSpace(chain.GoalAnchor.InitialRequest)
	if initial == "" && len(chain.GoalAnchor.Refinements) == 0 && len(chain.GoalAnchor.QADecisions) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n## Canonical Goal Anchor\n")
	if initial != "" {
		sb.WriteString("\n### Original User Request (Immutable)\n")
		sb.WriteString(initial + "\n")
	}
	if len(chain.GoalAnchor.Refinements) > 0 {
		sb.WriteString("\n### Human Refinements\n")
		for _, ref := range chain.GoalAnchor.Refinements {
			if trimmed := strings.TrimSpace(ref); trimmed != "" {
				sb.WriteString("- " + trimmed + "\n")
			}
		}
	}
	if len(chain.GoalAnchor.QADecisions) > 0 {
		sb.WriteString("\n### Locked User Decisions\n")
		for _, qa := range chain.GoalAnchor.QADecisions {
			switch {
			case qa.Question != "" && qa.Answer != "":
				sb.WriteString("- **Q:** " + qa.Question + " -> **A:** " + qa.Answer + "\n")
			case qa.Answer != "":
				sb.WriteString("- **A:** " + qa.Answer + "\n")
			case qa.Question != "":
				sb.WriteString("- **Q:** " + qa.Question + "\n")
			}
		}
	}
	return sb.String()
}

// BuildGroundTruthLedger recomputes fresh workspace ground truth on every swap:
// commits since baseGitHead (up to 15), git status --short, git diff --stat,
// last verification outcome, failed approaches ring buffer, and deep
// .task-brain/.beads summary. Never emits ChainID.
func BuildGroundTruthLedger(cwd, baseGitHead string, chain *HandoffChain) string {
	cwd = strings.TrimSpace(cwd)
	baseGitHead = strings.TrimSpace(baseGitHead)
	if baseGitHead == "" && chain != nil {
		baseGitHead = strings.TrimSpace(chain.BaseGitHead)
	}

	var parts []string

	if cwd != "" {
		if gitParts := collectLedgerGitParts(cwd, baseGitHead); len(gitParts) > 0 {
			parts = append(parts, gitParts...)
		}
	}

	if chain != nil {
		if v := strings.TrimSpace(chain.LastVerification); v != "" {
			parts = append(parts, "### Last Verification\n- "+v)
		}
		if len(chain.FailedApproaches) > 0 {
			var fb strings.Builder
			fb.WriteString("### Failed Approaches (Do Not Repeat)\n")
			for _, item := range chain.FailedApproaches {
				if trimmed := strings.TrimSpace(item); trimmed != "" {
					fb.WriteString("- " + trimmed + "\n")
				}
			}
			parts = append(parts, strings.TrimRight(fb.String(), "\n"))
		}
	}

	if tracker := collectDeepTaskTrackerSummary(cwd); tracker != "" {
		parts = append(parts, "### Deep Task Tracker Summary\n"+tracker)
	}

	if len(parts) == 0 {
		return ""
	}
	return "\n## Ground-Truth Execution Ledger\n\n" + strings.Join(parts, "\n\n") + "\n"
}

func collectLedgerGitParts(cwd, baseGitHead string) []string {
	gitBin, err := exec.LookPath("git")
	if err != nil || gitBin == "" {
		return nil
	}
	runGit := func(args ...string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		out, cmdErr := runGitBounded(ctx, gitBin, cwd, maxGitCommandOutputBytes, args...)
		if cmdErr != nil {
			return ""
		}
		return strings.TrimSpace(out)
	}

	var parts []string
	if gitHexSHARE.MatchString(baseGitHead) {
		commits := runGit("log", "--oneline", "--no-ext-diff", "--no-textconv", fmt.Sprintf("-n%d", maxChainGitLogLines), baseGitHead+"..HEAD")
		if commits != "" {
			parts = append(parts, fmt.Sprintf("Commits since chain start (`git log --oneline %s..HEAD`):\n```text\n%s\n```", shortGitSHA(baseGitHead), sanitizeMarkdownFenceBody(commits)))
		}
	} else if commits := runGit("log", "--oneline", "--no-ext-diff", "--no-textconv", "-n5"); commits != "" {
		parts = append(parts, "Recent commits (`git log --oneline -n5`):\n```text\n"+sanitizeMarkdownFenceBody(commits)+"\n```")
	}

	if statusShort := runGit("status", "--short"); statusShort != "" {
		parts = append(parts, formatCappedGitBlock("Working tree (`git status --short`):", statusShort, 30, false))
	}
	if stagedStat := runGit("diff", "--cached", "--stat", "--no-ext-diff", "--no-textconv"); stagedStat != "" {
		parts = append(parts, formatCappedGitBlock("Staged diff stat (`git diff --cached --stat`):", stagedStat, 20, true))
	}
	if diffStat := runGit("diff", "--stat", "--no-ext-diff", "--no-textconv"); diffStat != "" {
		parts = append(parts, formatCappedGitBlock("Unstaged diff stat (`git diff --stat`):", diffStat, 20, true))
	}
	return parts
}

func gitHeadSHA(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	gitBin, err := exec.LookPath("git")
	if err != nil || gitBin == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, cmdErr := runGitBounded(ctx, gitBin, cwd, 4096, "rev-parse", "HEAD")
	if cmdErr != nil {
		return ""
	}
	sha := strings.TrimSpace(out)
	if !gitHexSHARE.MatchString(sha) {
		return ""
	}
	return sha
}

func shortGitSHA(sha string) string {
	if len(sha) > 10 {
		return sha[:10]
	}
	return sha
}
