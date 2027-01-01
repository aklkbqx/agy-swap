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

type handoffSecretPattern struct {
	name        string
	re          *regexp.Regexp
	replacement string
}

var (
	handoffEmailRE             = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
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

	handoffSecretRE = []handoffSecretPattern{
		{
			name:        "pem_private_key",
			re:          regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----.*?-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`),
			replacement: "[redacted-private-key]",
		},
		{
			name:        "pem_private_key_truncated",
			re:          regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----(?:\r?\n(?:[ \t]*\r?\n)*(?:(?:Proc-Type|DEK-Info|Version|Comment):[^\r\n]*|[A-Za-z0-9+/=]{8,}))*`),
			replacement: "[redacted-private-key]",
		},
		{
			// A capture can hold only the tail of a key: hide the key text before a lone END line.
			name:        "pem_private_key_lone_end",
			re:          regexp.MustCompile(`(?m)(?:^(?:(?:Proc-Type|DEK-Info):[^\r\n]*|[ \t]*|[A-Za-z0-9+/=]{8,})\r?\n)*-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`),
			replacement: "[redacted-private-key]",
		},
		{
			name:        "google_oauth_access_token",
			re:          regexp.MustCompile(`\bya29\.[A-Za-z0-9._\-]{12,}`),
			replacement: "[redacted-secret]",
		},
		{
			name:        "google_oauth_refresh_token",
			re:          regexp.MustCompile(`((?:^|[\s"'` + "`" + `:=(\[,{]))(1//[A-Za-z0-9._\-]{12,})`),
			replacement: "${1}[redacted-secret]",
		},
		{
			name:        "google_api_key",
			re:          regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{20,}\b`),
			replacement: "[redacted-secret]",
		},
		{
			name:        "jwt",
			re:          regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\b`),
			replacement: "[redacted-secret]",
		},
		{
			name:        "github_token",
			re:          regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,})\b`),
			replacement: "[redacted-secret]",
		},
		{
			name:        "gitlab_pat",
			re:          regexp.MustCompile(`\bglpat-[A-Za-z0-9_\-]{16,}\b`),
			replacement: "[redacted-secret]",
		},
		{
			name:        "slack_token",
			re:          regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z\-]{10,}\b`),
			replacement: "[redacted-secret]",
		},
		{
			name:        "stripe_key",
			re:          regexp.MustCompile(`\b(?:sk|rk)_live_[0-9A-Za-z]{16,}\b`),
			replacement: "[redacted-secret]",
		},
		{
			name:        "anthropic_key",
			re:          regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_\-]{16,}\b`),
			replacement: "[redacted-secret]",
		},
		{
			name:        "npm_token",
			re:          regexp.MustCompile(`\bnpm_[A-Za-z0-9]{16,}\b`),
			replacement: "[redacted-secret]",
		},
		{
			name:        "pypi_token",
			re:          regexp.MustCompile(`\bpypi-[A-Za-z0-9_\-]{24,}\b`),
			replacement: "[redacted-secret]",
		},
		{
			name:        "sendgrid_key",
			re:          regexp.MustCompile(`\bSG\.[A-Za-z0-9_\-]{16,}\.[A-Za-z0-9_\-]{16,}\b`),
			replacement: "[redacted-secret]",
		},
		{
			name:        "huggingface_token",
			re:          regexp.MustCompile(`\bhf_[A-Za-z0-9]{20,}\b`),
			replacement: "[redacted-secret]",
		},
		{
			name:        "sk_secret_key",
			re:          regexp.MustCompile(`((?:^|[\s"'` + "`" + `:=(\[,{]))(sk-[A-Za-z0-9_\-]{16,})\b`),
			replacement: "${1}[redacted-secret]",
		},
		{
			name:        "aws_access_key",
			re:          regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`),
			replacement: "[redacted-secret]",
		},
		{
			name:        "auth_header",
			re:          regexp.MustCompile(`(?i)((?:authorization|proxy-authorization|auth)\s*[:=]\s*["']?(?:Bearer|Basic)\s+)([A-Za-z0-9._\-+/=]{8,})`),
			replacement: "${1}[redacted-secret]",
		},
		{
			name:        "credentialed_uri",
			re:          regexp.MustCompile(`(?i)\b((?:postgres(?:ql)?|mysql|mariadb|mongodb(?:\+srv)?|redis|rediss|amqp|amqps|mssql|sqlserver|http|https|ftp|ftps|sftp|ldap|ldaps|clickhouse|nats|kafka)://)([^\s/@"'` + "`" + `<>:]*):([^\s/@"'` + "`" + `<>]+)@`),
			replacement: "${1}[redacted-creds]@",
		},
		{
			name:        "signed_url_query_param",
			re:          regexp.MustCompile(`(?i)([?&](?:token|sig|signature|access_token|refresh_token|id_token|api_key|apikey|client_secret|X-Goog-Signature|X-Goog-Credential|X-Amz-Signature|X-Amz-Security-Token)=)([^&\s"'` + "`" + `<>()\]\}\[]+)`),
			replacement: "${1}[redacted-secret]",
		},
		{
			name:        "signed_header_kv",
			re:          regexp.MustCompile(`(?i)(\b(?:X-Goog-Signature|X-Amz-Signature|X-Amz-Security-Token)=)([^&\s"'` + "`" + `<>()\]\}\[]+)`),
			replacement: "${1}[redacted-secret]",
		},
		{
			name:        "go_keyring_base64",
			re:          regexp.MustCompile(`go-keyring-base64:[A-Za-z0-9+/=_\-]{8,}`),
			replacement: "[redacted-secret]",
		},
	}

	handoffSecretBareBearerRE = regexp.MustCompile(`(\bBearer\s+)([A-Za-z0-9._\-+/=]{12,})`)
	handoffSecretBareBasicRE  = regexp.MustCompile(`(\bBasic\s+)([A-Za-z0-9+/=]{12,})`)
	handoffCanaryYa29RE       = regexp.MustCompile(`\bya29\.[^\s"'` + "`" + `<>()\[\]]+`)
	handoffCanaryRefreshRE    = regexp.MustCompile(`((?:^|[\s"'` + "`" + `:=(\[,{]))(1//[^\s"'` + "`" + `<>()\[\]]+)`)
	handoffCanaryPEMRE        = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`)
	handoffANSICSIRE          = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	handoffANSIOSCRE          = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	handoffBidiRE             = regexp.MustCompile("[\u200e\u200f\u202a-\u202e\u2066-\u2069\u061c]")
	handoffTildeFenceLineRE   = regexp.MustCompile(`(?m)^([ \t]*)~~~`)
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
