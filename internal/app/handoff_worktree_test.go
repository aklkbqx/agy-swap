package app

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test Author",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test Author",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestHandoffV3WorktreePatchFailClosed(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}

	home := t.TempDir()
	mainRepo := filepath.Join(t.TempDir(), "main-repo")
	outsideDir := t.TempDir()
	if err := os.MkdirAll(mainRepo, 0o755); err != nil {
		t.Fatalf("mkdir mainRepo: %v", err)
	}

	// Create real git repo with initial commit.
	runGitTest(t, mainRepo, "init")
	runGitTest(t, mainRepo, "checkout", "-b", "main")
	runGitTest(t, mainRepo, "config", "commit.gpgsign", "false")
	writeFileTest(t, filepath.Join(mainRepo, "app.go"), "package main\n\nfunc hello() string {\n\treturn \"v1\"\n}\n")
	writeFileTest(t, filepath.Join(mainRepo, "keep.go"), "package main\n\nconst version = 1\n")
	runGitTest(t, mainRepo, "add", "app.go", "keep.go")
	runGitTest(t, mainRepo, "commit", "-m", "initial commit")

	convID := "11111111-2222-3333-4444-555555555555"
	workerUUID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	wtBase := filepath.Join(home, ".gemini", "antigravity-cli", "worktrees", convID)
	wtDir := filepath.Join(wtBase, "worker-rescue")
	if err := os.MkdirAll(wtBase, 0o700); err != nil {
		t.Fatalf("mkdir wtBase: %v", err)
	}
	runGitTest(t, mainRepo, "worktree", "add", "-b", "feat/worker-rescue", wtDir, "HEAD")

	// Also point members.json and subagents/*.json at the same worktree (URL-encoded file://)
	// to verify union + deduplication.
	sysDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated")
	writeFileTest(t, filepath.Join(sysDir, "swarm", "swarm.json"), `{"swarm_id":"99999999-8888-7777-6666-555555555555","title":"Worktree Rescue Test"}`)
	writeFileTest(t, filepath.Join(sysDir, "swarm", "members.json"), fmt.Sprintf(`[
		{"name":"coordinator","role":"coordinator","status":"working","last_read_seq":1,"conversation_id":%q},
		{"name":"worker-rescue","role":"worker","status":"working","wake_mode":"working","workspace":%q,"workspace_mode":"share","conversation_id":%q}
	]`, convID, wtDir, workerUUID))
	wtURI := (&url.URL{Scheme: "file", Path: filepath.ToSlash(wtDir)}).String()
	writeFileTest(t, filepath.Join(sysDir, "subagents", "worker-rescue.json"), fmt.Sprintf(`{
		"conversationId": %q,
		"state": "SUBAGENT_STATE_ALIVE",
		"workspaceUris": [%q]
	}`, workerUUID, wtURI))

	// 1. Committed valid edit in worktree (tests commits-ahead + cherry-pick + unified patch).
	writeFileTest(t, filepath.Join(wtDir, "keep.go"), "package main\n\nconst version = 2\n")
	runGitTest(t, wtDir, "add", "keep.go")
	runGitTest(t, wtDir, "commit", "-m", "bump version in worktree")

	// 2. Unstaged valid edit + safe untracked file + safe .env.example.
	writeFileTest(t, filepath.Join(wtDir, "app.go"), "package main\n\nfunc hello() string {\n\treturn \"v2-rescued\"\n}\n")
	writeFileTest(t, filepath.Join(wtDir, "helper.txt"), "rescued helper note\nline two\n")
	writeFileTest(t, filepath.Join(wtDir, ".env.example"), "PORT=8080\n")

	// 3. Pre-diff denied sensitive files (must NEVER enter patch or brief).
	writeFileTest(t, filepath.Join(wtDir, ".env"), "DATABASE_PASSWORD=super_secret_env_value_999\n")
	writeFileTest(t, filepath.Join(wtDir, "mcp_oauth_tokens.json"), `{"access_token":"ya29.a0AfH6SMC_mcp_denied_token_123"}`)
	writeFileTest(t, filepath.Join(wtDir, "id_rsa"), "PRIVATE_SSH_KEY_MATERIAL_SHOULD_DENY\n")

	// 4. Benign-named files containing high-confidence PEM (staged/tracked diff path)
	//    and ya29. secrets (untracked diff path): ENTIRE file hunks must be dropped
	//    with safe placeholder notes.
	pemLeak := "package main\n\nconst benignBeforePEM = \"DROP_WHOLE_PEM_FILE_CONTEXT\"\nconst k = `-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAsecretpembody\n-----END RSA PRIVATE KEY-----`\n"
	ya29Leak := "package main\n\nconst benignBeforeToken = \"DROP_WHOLE_YA29_FILE_CONTEXT\"\nconst tok = \"ya29.a0AfH6SMC_worktree_secret_token_999\"\n"
	writeFileTest(t, filepath.Join(wtDir, "tainted_pem.go"), pemLeak)
	runGitTest(t, wtDir, "add", "tainted_pem.go")
	writeFileTest(t, filepath.Join(wtDir, "tainted_oauth.go"), ya29Leak)

	// 5. Binary file and oversized (>256 KB) file must be omitted.
	if err := os.WriteFile(filepath.Join(wtDir, "blob.bin"), []byte{0x89, 'P', 'N', 'G', 0x00, 0x01, 0x02}, 0o600); err != nil {
		t.Fatalf("write blob.bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "oversized.txt"), bytes.Repeat([]byte("Z"), 270*1024), 0o600); err != nil {
		t.Fatalf("write oversized.txt: %v", err)
	}

	// 6. Symlink escaping worktree root must be rejected fail-closed by EvalSymlinks.
	outsideSecretPath := filepath.Join(outsideDir, "outside.txt")
	writeFileTest(t, outsideSecretPath, "OUTSIDE_SYMLINK_ESCAPE_PAYLOAD_DO_NOT_READ\n")
	symlinkCreated := false
	if err := os.Symlink(outsideSecretPath, filepath.Join(wtDir, "escape.txt")); err == nil {
		symlinkCreated = true
	} else if runtime.GOOS != "windows" {
		t.Fatalf("create escape symlink: %v", err)
	}

	set := HandoffRedactionSet{Emails: []string{"owner@gmail.com"}}
	res := HarvestSessionOrchestration(home, convID, mainRepo, "", &set)

	// Read-only guarantee: mainRepo must remain 100% clean.
	if st := runGitTest(t, mainRepo, "status", "--porcelain"); st != "" {
		t.Fatalf("mainRepo was mutated! git status:\n%s", st)
	}

	if len(res.StagedPatches) != 1 {
		t.Fatalf("len(StagedPatches) = %d, want 1 (patches=%v)", len(res.StagedPatches), res.StagedPatches)
	}
	patchPath := res.StagedPatches[0]

	// Patch path must NOT contain convID or workerUUID, and must be 0600 on Unix.
	if strings.Contains(patchPath, convID) || strings.Contains(patchPath, workerUUID) {
		t.Fatalf("patchPath leaked session/worker UUID: %s", patchPath)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(patchPath)
		if err != nil {
			t.Fatalf("stat patchPath: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("patch permissions = %04o, want 0600", perm)
		}
	}

	patchBytes, err := os.ReadFile(patchPath)
	if err != nil {
		t.Fatalf("read patch: %v", err)
	}
	patchText := string(patchBytes)

	// Valid changes MUST be present in patch.
	for _, want := range []string{
		"diff --git a/app.go b/app.go",
		`+	return "v2-rescued"`,
		"diff --git a/keep.go b/keep.go",
		"+const version = 2",
		"diff --git a/helper.txt b/helper.txt",
		"+rescued helper note",
		"diff --git a/.env.example b/.env.example",
		"+PORT=8080",
	} {
		if !strings.Contains(patchText, want) {
			t.Errorf("patch missing expected safe content %q\n---\n%s", want, patchText)
		}
	}

	// Sensitive files, secret-tainted whole hunks, binary, oversized, and symlink escape MUST be omitted!
	allOutputs := patchText + "\n" + res.Tier1Markdown + "\n" + res.Tier2Markdown
	forbidden := []string{
		"super_secret_env_value_999",
		"ya29.a0AfH6SMC_mcp_denied_token_123",
		"PRIVATE_SSH_KEY_MATERIAL_SHOULD_DENY",
		"DROP_WHOLE_PEM_FILE_CONTEXT",
		"MIIEowIBAAKCAQEAsecretpembody",
		"BEGIN RSA PRIVATE KEY",
		"DROP_WHOLE_YA29_FILE_CONTEXT",
		"ya29.a0AfH6SMC_worktree_secret_token_999",
		"OUTSIDE_SYMLINK_ESCAPE_PAYLOAD_DO_NOT_READ",
		convID,
		workerUUID,
		"antigravity-cli/worktrees/",
	}
	for _, needle := range forbidden {
		if strings.Contains(allOutputs, needle) {
			t.Errorf("FAIL-CLOSED VIOLATION: found forbidden content %q in patch/markdown", needle)
		}
	}

	// Verify whole-hunk omission placeholders & Tier-1 instructions.
	for _, want := range []string{
		"[omitted file tainted_pem.go: detected sensitive credential pattern]",
		"[omitted file tainted_oauth.go: detected sensitive credential pattern]",
		"[omitted file .env: matches sensitive file denylist]",
		"[omitted file mcp_oauth_tokens.json: matches sensitive file denylist]",
		"feat/worker-rescue",
		"git cherry-pick ",
		"git apply --check " + patchPath,
	} {
		if !strings.Contains(res.Tier1Markdown, want) {
			t.Errorf("Tier1Markdown missing expected %q\n---\n%s", want, res.Tier1Markdown)
		}
	}
	if symlinkCreated && !strings.Contains(res.Tier1Markdown, "[omitted file escape.txt:") {
		t.Errorf("expected symlink escape omission note in Tier1Markdown:\n%s", res.Tier1Markdown)
	}

	// Verify Hints detected the dirty worktree branch.
	if len(res.Hints.DirtyWorktreeBranches) != 1 || res.Hints.DirtyWorktreeBranches[0] != "feat/worker-rescue" {
		t.Fatalf("DirtyWorktreeBranches = %v, want [feat/worker-rescue]", res.Hints.DirtyWorktreeBranches)
	}

	// CRITICAL END-TO-END CHECK: staged patch MUST pass `git apply --check` cleanly against mainRepo!
	runGitTest(t, mainRepo, "apply", "--check", patchPath)
}

func TestWorktreeDenylistPatterns(t *testing.T) {
	denied := []string{
		".env",
		".env.local",
		".env.production",
		"sub/.env.staging",
		"certs/server.pem",
		"tls/priv.key",
		"store.p12",
		"cert.pfx",
		"ssh/id_rsa",
		"ssh/id_rsa.pub",
		"ssh/my_id_ed25519_key",
		"config/app_secret.yaml",
		"config/credentials.json",
		"accounts.json",
		"vault.json",
		"mcp_oauth_tokens.json",
		"oauth_creds.json",
		"google_accounts.json",
		".netrc",
		".npmrc",
		".pypirc",
		"infra/prod.tfstate",
		"infra/prod.tfstate.backup",
	}
	for _, p := range denied {
		if !isDeniedWorktreePath(p) {
			t.Errorf("isDeniedWorktreePath(%q) = false, want true", p)
		}
	}

	allowed := []string{
		".env.example",
		".env.sample",
		".env.template",
		"config/.env.example",
		"internal/app/handoff_worktree.go",
		"README.md",
	}
	for _, p := range allowed {
		if isDeniedWorktreePath(p) {
			t.Errorf("isDeniedWorktreePath(%q) = true, want false", p)
		}
	}
}

func TestWorktreeRejectsInRepoSymlinkToDeniedFileAndModifiedSymlinkHunk(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}

	// 1. Direct check on isBinaryOrEscapingDiffHunk for modified tracked symlink (index ... 120000).
	modifiedSymHunk := strings.Join([]string{
		"diff --git a/link.txt b/link.txt",
		"index 1111111..2222222 120000",
		"--- a/link.txt",
		"+++ b/link.txt",
		"@@ -1 +1 @@",
		"-README.md",
		"+.env",
	}, "\n") + "\n"
	if !isBinaryOrEscapingDiffHunk(modifiedSymHunk) {
		t.Fatal("modified tracked symlink hunk (index ... 120000) must be rejected")
	}

	if runtime.GOOS == "windows" {
		return
	}

	// 2. End-to-end worktree inspection: in-repo symlink safe.txt -> .env must be
	// omitted and must never leak non-regex secrets into the staged patch.
	repo := t.TempDir()
	runGitTest(t, repo, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "app.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "app.go")
	runGitTest(t, repo, "commit", "-m", "initial")
	mainHead := runGitTest(t, repo, "rev-parse", "HEAD")

	// Add legitimate edit + .env with plain non-regex secret + in-repo symlink safe.txt -> .env.
	if err := os.WriteFile(filepath.Join(repo, "app.go"), []byte("package main\nfunc main() { println(\"ok\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const plainSecret = "PLAIN_NON_REGEX_ENV_PASSWORD_987654"
	if err := os.WriteFile(filepath.Join(repo, ".env"), []byte("DB_PASS="+plainSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".env", filepath.Join(repo, "safe.txt")); err != nil {
		t.Fatal(err)
	}

	gitBin, _ := exec.LookPath("git")
	wt, rawPatch := inspectSingleWorktree(gitBin, worktreeCandidate{Path: repo, Alias: "sym-check"}, mainHead, HandoffRedactionSet{}, 1)
	if strings.Contains(rawPatch, plainSecret) || strings.Contains(wt.DiffPreview, plainSecret) {
		t.Fatalf("in-repo symlink safe.txt -> .env leaked secret into patch!\n%s", rawPatch)
	}
	if !strings.Contains(rawPatch, "app.go") {
		t.Fatalf("expected legitimate app.go edit to survive in patch:\n%s", rawPatch)
	}
	joinedNotes := strings.Join(wt.OmittedNotes, "\n")
	if !strings.Contains(joinedNotes, "[omitted file safe.txt:") {
		t.Fatalf("expected omission note for safe.txt symlink, got notes: %q", joinedNotes)
	}
}

func TestWorktreeOrphanMergeBaseFallbackPreservesTrackedEdits(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not available")
	}

	// Build a standalone orphan worktree whose history shares no merge-base with mainHead.
	wtDir := t.TempDir()
	runGitTest(t, wtDir, "init", "-b", "orphan-work")
	if err := os.WriteFile(filepath.Join(wtDir, "feature.go"), []byte("package feat\nfunc Run() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, wtDir, "add", "feature.go")
	runGitTest(t, wtDir, "commit", "-m", "orphan base")

	// Uncommitted tracked edit on top of orphan HEAD.
	if err := os.WriteFile(filepath.Join(wtDir, "feature.go"), []byte("package feat\nfunc Run() int { return 42 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	unrelatedMainHead := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	wt, rawPatch := inspectSingleWorktree(gitBin, worktreeCandidate{Path: wtDir, Alias: "orphan"}, unrelatedMainHead, HandoffRedactionSet{}, 1)
	if !wt.Dirty || wt.ChangedFileCount != 1 {
		t.Fatalf("expected orphan worktree tracked edit to be rescued (dirty=%v count=%d)", wt.Dirty, wt.ChangedFileCount)
	}
	if !strings.Contains(rawPatch, "return 42") {
		t.Fatalf("expected orphan tracked diff to fall back to HEAD and preserve edit:\n%s", rawPatch)
	}
}
