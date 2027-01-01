package app

import (
	"regexp"
)

const (
	defaultHandoffMaxBytes        = 48 * 1024
	defaultHandoffContextMaxBytes = 192 * 1024
	maxRetainedHandoffs           = 40
	maxHandoffTotalBytes          = 256 * 1024 * 1024
	handoffMediaDirName           = "media"
	handoffPatchesDirName         = "patches"
	handoffChainsDirName          = "chains"
	minRedactionLiteralLen        = 4
	maxHandoffEditedFiles         = 15
	maxHandoffCommands            = 8
	maxHandoffExchangeTurns       = 12
	maxHandoffTurnRunes           = 4000
	maxHandoffFailedCmdBytes      = 3 * 1024
	maxHandoffFailedCmdFullBytes  = 16 * 1024
	maxHandoffUploadTurns         = 6
	maxHandoffStagedUploads       = 12
	maxHandoffStagedArtifacts     = 20
	maxHandoffFilesRead           = 20
	maxHandoffInFlightTools       = 3
	maxHandoffNonShellTools       = 12
	maxHandoffDiffBytes           = 8 * 1024
	maxHandoffContextDiffBytes    = 48 * 1024
	maxTranscriptLineBytes        = 16 * 1024 * 1024
	maxStagedMediaBytes           = 10 * 1024 * 1024
	maxStagedArtifactBytes        = 256 * 1024
)

var (
	handoffSlugRE              = regexp.MustCompile(`[^a-z0-9]+`)
	handoffBrainUUIDRE         = regexp.MustCompile(`(brain[/\\])[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	handoffWorktreeUUIDRE      = regexp.MustCompile(`(?i)((?:brain|worktrees|conversations|log|daemon|cache)(?:[/\\]|%2f|%5c))[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	handoffConvJSONUUIDRE      = regexp.MustCompile(`(["']?\b(?:conversationId|conversation_id|session_id|cascade_id|cascadeId|trajectory_id|trajectoryId|installation_id|installation_uuid|prompt_cache_key|swarm_id|swarmId|rootConversationId|root_conversation_id|parentConversationId|parent_conversation_id|request_id|requestId|sender|recipient|agent_id|agentId|member_id|memberId|task_id|taskId|worktree_id|worktreeId|gaia_id|gaiaId|cloudaicompanionProject|cloud_ai_companion_project)\b["']?\s*[:=]\s*["']?)([A-Za-z0-9_\-:.+/=]{6,})(["']?)`)
	handoffThoughtSigRE        = regexp.MustCompile(`(["']?\b(?:thoughtSignature|thought_signature)\b["']?\s*[:=]\s*["']?)([A-Za-z0-9+/=_\-]{12,})(["']?)`)
	handoffCryptoSigRE         = regexp.MustCompile(`(["']?\bsignature\b["']?\s*[:=]\s*["']?)([A-Za-z0-9+/=_\-]{24,})(["']?)`)
	handoffInternalURIRE       = regexp.MustCompile(`(?i)\b(?:conversation|sidecar)://[^\s"'` + "`" + `<>()\]\},;]+`)
	handoffUnstagedBrainPathRE = regexp.MustCompile(`(?i)[^\s"'` + "`" + `<>()]*(?:\.|%2e)gemini(?:[/\\]|%2f|%5c)antigravity(?:-cli)?(?:[/\\]|%2f|%5c)(?:brain|worktrees|conversations|log|daemon|cache)(?:[/\\]|%2f|%5c)[^\s"'` + "`" + `<>()]+`)
	handoffFileURIRE           = regexp.MustCompile(`(?i)file://[^\s"'` + "`" + `<>()]+`)
	handoffConvDBPathRE        = regexp.MustCompile(`(?i)[^\s"'` + "`" + `<>()]*(?:[/\\]|%2f|%5c)conversations(?:[/\\]|%2f|%5c)[^\s"'` + "`" + `<>()]+\.db(?:-wal|-shm)?`)
	handoffLogConvIDRE         = regexp.MustCompile(`(?:Sending user message to conversation|Forwarding user message to conversation|Stream goroutine exited for|Stream completed for)\s+([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})`)
	handoffLogUserMsgConvIDRE  = regexp.MustCompile(`(?:Sending user message to conversation|Forwarding user message to conversation)\s+([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})`)
	handoffUserRequestRE       = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)
	handoffAdditionalMetaRE    = regexp.MustCompile(`(?s)<ADDITIONAL_METADATA>(.*?)</ADDITIONAL_METADATA>`)
	handoffUploadedPathRE      = regexp.MustCompile(`[^\s"'` + "`" + `<>]+\.user_uploaded[/\\][^\s"'` + "`" + `<>]+`)
	handoffScratchPathRE       = regexp.MustCompile(`(?i)[^\s"'` + "`" + `<>()]*\.gemini[/\\]antigravity(?:-cli)?[/\\]brain[/\\][^\s"'` + "`" + `<>()]+[/\\]scratch[/\\][^\s"'` + "`" + `<>()]+`)

	handoffTildeFenceLineRE = regexp.MustCompile(`(?m)^([ \t]*)~~~`)
)

// HandoffRedactionSet collects all dynamic cross-account identifiers (coordinator
// and swarm/subagent/worktree UUIDs, saved/active account emails, and literal
// account/installation/project identifiers) to scrub before Account B sees any
// handoff brief, context bundle, staged upload/artifact/patch, or chain state.
type HandoffRedactionSet struct {
	UUIDs    []string
	Emails   []string
	Literals []string
}

type handoffStep struct {
	Title  string
	Status string
}

type handoffCmdOutcome struct {
	Seq        int
	CallID     string
	Command    string
	Summary    string
	FullOutput string
	Failed     bool
}

type handoffToolAction struct {
	CallID  string
	Name    string
	KeyArgs string
	Outcome string
	Failed  bool
}

type handoffQAPair struct {
	CallID   string
	Question string
	Answer   string
}

type handoffFileRead struct {
	Path      string
	StartLine int
	EndLine   int
}

type handoffBriefOptions struct {
	MaxBytes        int
	ContextMaxBytes int
	SeedCheckpoint  string
	FallbackPrompt  string
	RedactEmails    []string
}

type handoffBriefResult struct {
	Markdown        string
	ContextMarkdown string
	ActiveWork      bool
	StepCount       int
	ActiveStepCount int
	EditedFileCount int
	StagedFiles     []string
}

type handoffTurn struct {
	role    string // "user" or "assistant"
	text    string
	uploads []string
}
