package app

import (
	"regexp"
)

const (
	defaultHandoffMaxBytes        = 48 * 1024
	defaultHandoffContextMaxBytes = 192 * 1024
	maxRetainedHandoffs           = 20
	handoffMediaDirName           = "media"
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
	handoffEmailRE             = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	handoffSlugRE              = regexp.MustCompile(`[^a-z0-9]+`)
	handoffBrainUUIDRE         = regexp.MustCompile(`(brain[/\\])[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	handoffConvJSONUUIDRE      = regexp.MustCompile(`("?(?:conversationId|conversation_id|session_id|cascade_id|cascadeId|trajectory_id|trajectoryId|installation_id|installation_uuid|prompt_cache_key)"?\s*[:=]\s*["']?)([A-Za-z0-9_\-:.+/=]{8,})(["']?)`)
	handoffThoughtSigRE        = regexp.MustCompile(`("?(?:thoughtSignature|thought_signature)"?\s*[:=]\s*["']?)([A-Za-z0-9+/=_\-]{12,})(["']?)`)
	handoffUnstagedBrainPathRE = regexp.MustCompile(`[^\s"'` + "`" + `<>()]*\.gemini[/\\]antigravity-cli[/\\]brain[/\\][^\s"'` + "`" + `<>()]+`)
	handoffConvDBPathRE        = regexp.MustCompile(`[^\s"'` + "`" + `<>()]*[/\\]conversations[/\\][^\s"'` + "`" + `<>()]+\.db(?:-wal|-shm)?`)
	handoffLogConvIDRE         = regexp.MustCompile(`(?:Sending user message to conversation|Forwarding user message to conversation|Stream goroutine exited for|Stream completed for)\s+([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})`)
	handoffUserRequestRE       = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)
	handoffAdditionalMetaRE    = regexp.MustCompile(`(?s)<ADDITIONAL_METADATA>(.*?)</ADDITIONAL_METADATA>`)
	handoffUploadedPathRE      = regexp.MustCompile(`[^\s"'` + "`" + `<>]+\.user_uploaded[/\\][^\s"'` + "`" + `<>]+`)
	handoffScratchPathRE       = regexp.MustCompile(`[^\s"'` + "`" + `<>()]*\.gemini[/\\]antigravity-cli[/\\]brain[/\\][^\s"'` + "`" + `<>()]+[/\\]scratch[/\\][^\s"'` + "`" + `<>()]+`)
)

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
