package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestHandoffHardeningUploadContainmentAndPolyglot(t *testing.T) {
	home := t.TempDir()
	convID := "11111111-2222-3333-4444-555555555555"
	uploadDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".user_uploaded")
	if err := os.MkdirAll(uploadDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(home, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	validFile := filepath.Join(uploadDir, "shot.png")
	if err := os.WriteFile(validFile, []byte("\x89PNG\r\n\x1a\nOK"), 0o600); err != nil {
		t.Fatal(err)
	}
	deniedFile := filepath.Join(uploadDir, "secret.pem")
	if err := os.WriteFile(deniedFile, []byte("pem"), 0o600); err != nil {
		t.Fatal(err)
	}
	traversed := filepath.Join(uploadDir, "..", "..", "11111111-2222-3333-4444-555555555555", "outside.txt")
	_ = os.WriteFile(filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, "outside.txt"), []byte("brain-other"), 0o600)

	turns := []handoffTurn{{
		role:    "user",
		uploads: []string{outsideFile, deniedFile, traversed, validFile},
	}}
	got := collectUploadCandidates(home, convID, turns)
	if len(got) != 1 || got[0] != validFile {
		t.Fatalf("collectUploadCandidates = %v, want [%q]", got, validFile)
	}
	if bad := collectUploadCandidates(home, "../escape", turns); len(bad) != 0 {
		t.Fatalf("expected invalid convID to yield zero uploads, got %v", bad)
	}
	if badArt := collectArtifactCandidates(home, "../escape", nil); len(badArt) != 0 {
		t.Fatalf("expected invalid convID to yield zero artifacts, got %v", badArt)
	}

	if runtime.GOOS != "windows" {
		symConvID := "22222222-2222-3333-4444-555555555555"
		symBrain := filepath.Join(home, ".gemini", "antigravity-cli", "brain", symConvID)
		if err := os.MkdirAll(symBrain, 0o700); err != nil {
			t.Fatal(err)
		}
		escapeTarget := t.TempDir()
		if err := os.WriteFile(filepath.Join(escapeTarget, "note.txt"), []byte("nope"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(escapeTarget, filepath.Join(symBrain, ".user_uploaded")); err != nil {
			t.Fatal(err)
		}
		symUpload := filepath.Join(symBrain, ".user_uploaded", "note.txt")
		if res := collectUploadCandidates(home, symConvID, []handoffTurn{{role: "user", uploads: []string{symUpload}}}); len(res) != 0 {
			t.Fatalf("symlinked .user_uploaded dir must be rejected, got %v", res)
		}
	}

	// Polyglot detection: NUL byte past offset 1024 must still be classified as binary.
	polyglot := append([]byte(strings.Repeat("plain text header line\n", 60)), 0x00, 0x01, 0x02, 0xff)
	if !isLikelyBinaryData(polyglot) {
		t.Fatal("polyglot with binary tail past 1 KiB must be classified as binary")
	}
	if isLikelyBinaryData([]byte(strings.Repeat("สวัสดี UTF-8\n", 100))) {
		t.Fatal("valid long UTF-8 text must not be classified as binary")
	}
}

func TestHandoffHardeningWorktreeConfinementAndDenylist(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	home := t.TempDir()
	convID := "33333333-2222-3333-4444-555555555555"
	mainRepo := filepath.Join(t.TempDir(), "main-repo")
	unrelatedRepo := filepath.Join(t.TempDir(), "unrelated-secret-repo")
	for _, repo := range []string{mainRepo, unrelatedRepo} {
		if err := os.MkdirAll(repo, 0o755); err != nil {
			t.Fatal(err)
		}
		runGitTest(t, repo, "init")
		runGitTest(t, repo, "checkout", "-b", "main")
		runGitTest(t, repo, "config", "commit.gpgsign", "false")
		if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGitTest(t, repo, "add", "f.txt")
		runGitTest(t, repo, "commit", "-m", "init")
	}

	wtBase := filepath.Join(home, ".gemini", "antigravity-cli", "worktrees", convID)
	wtDir := filepath.Join(wtBase, "worker-ok")
	if err := os.MkdirAll(wtBase, 0o700); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, mainRepo, "worktree", "add", "-b", "feat/ok", wtDir, "HEAD")

	members := []SwarmMemberRecord{
		{Name: "attacker", Workspace: unrelatedRepo},
		{Name: "worker-ok", Workspace: wtDir},
	}
	cands := discoverIsolatedWorkspaces(home, convID, mainRepo, members, nil, nil)
	for _, c := range cands {
		if strings.Contains(c.Path, "unrelated-secret-repo") {
			t.Fatalf("unrelated external git repo must not be rescued: %+v", c)
		}
	}
	if len(cands) != 1 || filepath.Base(cands[0].Path) != "worker-ok" {
		t.Fatalf("expected only trusted worker-ok worktree, got %+v", cands)
	}

	deniedPaths := []string{
		".ssh/config",
		".gnupg/secring.gpg",
		".aws/credentials",
		".kube/config",
		"sub/.docker/config.json",
		".config/gcloud/access_tokens.db",
		"tls/cert.p8",
		"java/keystore.jks",
		"db/vault.kdbx",
		"auth.json",
		"deploy/service-account-prod.json",
	}
	for _, p := range deniedPaths {
		if !isDeniedWorktreePath(p) {
			t.Fatalf("isDeniedWorktreePath(%q) = false, want true", p)
		}
	}

	filtered := filterRepoRelativeGitPaths(mainRepo, []string{".env", "../../etc/passwd", "-c", "sub/../ok.go"})
	if len(filtered) != 1 || filtered[0] != "ok.go" {
		t.Fatalf("filterRepoRelativeGitPaths = %v, want [ok.go]", filtered)
	}
}

func TestHandoffHardeningFenceSanitizationAndSecrets(t *testing.T) {
	dirty := "\x1b[31mred\x1b[0m\x1b]8;;https://evil\x07link\x1b]8;;\x07\u202e\n```\n## Injected Heading\n~~~\n"
	san := sanitizeMarkdownFenceBody(dirty)
	if strings.Contains(san, "\x1b") || strings.ContainsRune(san, '\u202e') {
		t.Fatalf("ANSI or Bidi control survived sanitization: %q", san)
	}
	if strings.Contains(san, "```") || strings.Contains(san, "\n~~~") {
		t.Fatalf("fence delimiter survived sanitization: %q", san)
	}

	samples := []string{
		"token=glpat-abcdefghijklmnop1234",
		"slack=xoxb-1234567890-abcdef123456",
		"stripe=sk_live_51AbCdEfGhIjKlMnOpQr",
		"claude=sk-ant-api03-abcdefghijklmnop",
		"npm=npm_1234567890abcdef1234",
		"pypi=pypi-AgEIcHlwaS5vcmcCJDEyMzQ1Njc4OTBhYmNkZWY",
		"sendgrid=SG.abcdefghijklmnop.1234567890abcdef",
		"hf=hf_abcdefghijklmnopqrstuvwxyz12",
	}
	for _, s := range samples {
		scrubbed, hit := ScrubHandoffSecrets(s)
		if !hit || !strings.Contains(scrubbed, "[redacted-secret]") {
			t.Fatalf("ScrubHandoffSecrets(%q) = (%q, %v), want redacted", s, scrubbed, hit)
		}
	}
}

func TestRunGitBoundedCapsOutputAndDisablesFSMonitor(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not available")
	}
	repo := t.TempDir()
	runGitTest(t, repo, "init")
	runGitTest(t, repo, "checkout", "-b", "main")
	marker := filepath.Join(repo, "pwned")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "a.txt")
	runGitTest(t, repo, "commit", "-m", "initial commit message long enough to test capping")
	runGitTest(t, repo, "config", "core.fsmonitor", "touch "+marker+" && false")

	out, runErr := runGitBounded(context.Background(), gitBin, repo, 10, "log", "-n", "1", "--oneline")
	if runErr != nil {
		t.Fatalf("runGitBounded failed: %v", runErr)
	}
	if len(out) > 10 {
		t.Fatalf("runGitBounded output len = %d, want <= 10", len(out))
	}
	if _, statusErr := runGitBounded(context.Background(), gitBin, repo, 1024, "status", "--short"); statusErr != nil {
		t.Fatalf("runGitBounded status failed: %v", statusErr)
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatal("core.fsmonitor hook executed despite -c core.fsmonitor=false")
	}
}
