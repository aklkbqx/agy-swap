package app

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func encodeTestUTF16(s string, littleEndian, withBOM bool) []byte {
	u16 := utf16.Encode([]rune(s))
	buf := make([]byte, 0, len(u16)*2+2)
	if withBOM {
		if littleEndian {
			buf = append(buf, 0xFF, 0xFE)
		} else {
			buf = append(buf, 0xFE, 0xFF)
		}
	}
	var pair [2]byte
	for _, v := range u16 {
		if littleEndian {
			binary.LittleEndian.PutUint16(pair[:], v)
		} else {
			binary.BigEndian.PutUint16(pair[:], v)
		}
		buf = append(buf, pair[:]...)
	}
	return buf
}

func TestHandoffV3RedactionSetSecretsAndCanaryGate(t *testing.T) {
	coordUUID := "11111111-2222-3333-4444-555555555555"
	workerUUID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	subagentUUID := "22222222-3333-4444-5555-666666666666"
	worktreeUUID := "33333333-4444-5555-6666-777777777777"
	swarmUUID := "44444444-5555-6666-7777-888888888888"

	set := HandoffRedactionSet{
		UUIDs: []string{coordUUID, workerUUID, subagentUUID, worktreeUUID, swarmUUID},
		Emails: []string{
			"acct-a@example.com",
			"Acct-B@Company.Org",
			"owner@gmail.com",
		},
		Literals: []string{
			"inst-short-1234",
			"inst-short-1234-extended-suffix",
			"install-uuid-9876543210",
			"gcp-companion-proj-42",
		},
	}

	merged := HandoffRedactionSet{UUIDs: []string{coordUUID}}.Merge(HandoffRedactionSet{
		UUIDs:    []string{workerUUID, coordUUID},
		Emails:   []string{"acct-a@example.com"},
		Literals: []string{"gcp-companion-proj-42"},
	})
	if len(merged.UUIDs) != 2 || len(merged.Emails) != 1 || len(merged.Literals) != 1 {
		t.Fatalf("unexpected Merge result: %+v", merged)
	}

	raw := strings.Join([]string{
		"Coordinator=" + coordUUID + " Worker=" + strings.ToUpper(workerUUID) + " Subagent=" + subagentUUID,
		"Longest-first literal check: inst-short-1234-extended-suffix vs inst-short-1234 and gcp-companion-proj-42 and install-uuid-9876543210",
		`{"swarm_id":"99999999-1111-2222-3333-444444444444","swarmId":"88888888-1111-2222-3333-444444444444","rootConversationId":"77777777-1111-2222-3333-444444444444","parentConversationId":"66666666-1111-2222-3333-444444444444"}`,
		`{"request_id":"req_9876543210ab","sender":"sender_secret_99","recipient":"recip_secret_88","agent_id":"agent_secret_77","member_id":"member_secret_66","task_id":"task_secret_55","worktree_id":"wt_secret_44","gaia_id":"109876543210987654321","cloudaicompanionProject":"proj-hidden-99"}`,
		"URIs: [link](conversation://" + coordUUID + "/tab) and sidecar://" + workerUUID + "/panel",
		"IDE brain: /Users/me/.gemini/antigravity/brain/" + coordUUID + "/notes.md",
		"Worktree path: /Users/me/.gemini/antigravity-cli/worktrees/" + worktreeUUID + "/swarm-a/main.go",
		"Encoded file URI: file:///Users/me/.gemini/antigravity-cli/worktrees/" + worktreeUUID + "/my%20dir/app.go",
		"Fully encoded URI: file:///Users/me/%2Egemini%2Fantigravity-cli%2Fbrain%2F" + subagentUUID + "%2Fplan.md",
		"Log/daemon/cache: /Users/me/.gemini/antigravity-cli/log/cli-swap-123.log /Users/me/.gemini/antigravity-cli/daemon/ipc.sock /Users/me/.gemini/antigravity-cli/cache/last_conversations.json",
		"Relative worktree UUID: worktrees/" + worktreeUUID + "/pkg/file.go",
		"Staged media preserved: /Users/me/.gemini/agy-swap/handoffs/media/repo-123/plan.md",
		"Workspace code preserved: /Users/me/projects/agy-swap/internal/app/handoff.go",
		"Emails: acct-a@example.com, acct-b@company.org, owner@gmail.com, keep@example.com",
	}, "\n")

	redacted := RedactHandoffTextWithSet(raw, set)

	for _, forbidden := range []string{
		coordUUID,
		workerUUID,
		strings.ToUpper(workerUUID),
		subagentUUID,
		worktreeUUID,
		swarmUUID,
		"inst-short-1234",
		"-extended-suffix",
		"install-uuid-9876543210",
		"gcp-companion-proj-42",
		"99999999-1111-2222-3333-444444444444",
		"88888888-1111-2222-3333-444444444444",
		"77777777-1111-2222-3333-444444444444",
		"66666666-1111-2222-3333-444444444444",
		"req_9876543210ab",
		"sender_secret_99",
		"recip_secret_88",
		"agent_secret_77",
		"member_secret_66",
		"task_secret_55",
		"wt_secret_44",
		"109876543210987654321",
		"proj-hidden-99",
		"conversation://",
		"sidecar://",
		"antigravity/brain/",
		"antigravity-cli/worktrees/",
		"antigravity-cli/log/",
		"antigravity-cli/daemon/",
		"antigravity-cli/cache/",
		"%2Egemini%2Fantigravity-cli",
		"acct-a@example.com",
		"acct-b@company.org",
		"owner@gmail.com",
	} {
		if strings.Contains(redacted, forbidden) {
			t.Fatalf("RedactHandoffTextWithSet leaked %q:\n%s", forbidden, redacted)
		}
	}

	for _, preserved := range []string{
		"/Users/me/.gemini/agy-swap/handoffs/media/repo-123/plan.md",
		"/Users/me/projects/agy-swap/internal/app/handoff.go",
		"keep@example.com",
	} {
		if !strings.Contains(redacted, preserved) {
			t.Fatalf("RedactHandoffTextWithSet over-redacted %q:\n%s", preserved, redacted)
		}
	}

	// Backward compatibility of redactHandoffText, redactHandoffTextWithEmails, and rewriteAndRedactHandoffText.
	legacy := redactHandoffText("Session "+coordUUID+" personal@gmail.com", coordUUID)
	if strings.Contains(legacy, coordUUID) || strings.Contains(legacy, "personal@gmail.com") {
		t.Fatalf("redactHandoffText leaked sensitive info: %s", legacy)
	}
	rewritten := rewriteAndRedactHandoffText(
		"See /tmp/a/plan.md for "+coordUUID+" acct-a@example.com",
		map[string]string{"/tmp/a/plan.md": "/staged/plan.md"},
		coordUUID,
		[]string{"acct-a@example.com"},
	)
	if !strings.Contains(rewritten, "/staged/plan.md") || strings.Contains(rewritten, coordUUID) || strings.Contains(rewritten, "acct-a@example.com") {
		t.Fatalf("rewriteAndRedactHandoffText failed: %q", rewritten)
	}

	// Secret scrubber suite: every required pattern triggers hitHighConfidence=true and is idempotent.
	secretCases := []struct {
		name      string
		input     string
		forbidden string
	}{
		{"ya29", "token=ya29.a0AfH6SMC_fake_access_token_1234567890", "ya29.a0AfH6SMC"},
		{"refresh_1//", "refresh=1//0gAbCdEfGhIjKlMnOpQrStUvWxYz", "1//0gAbCdEf"},
		{"AIza", "GOOGLE_API_KEY=AIzaSyDummyKey1234567890abcdefghijk", "AIzaSyDummyKey"},
		{"JWT", "jwt=eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV", "eyJhbGciOiJSUzI1NiI"},
		{"ghp", "token ghp_1234567890abcdefghijklmnop", "ghp_1234567890"},
		{"github_pat", "token github_pat_11ABCDEFG0123456789_abcdefghijkl", "github_pat_11ABCDEFG"},
		{"sk_proj", "OPENAI_API_KEY=sk-proj-1234567890abcdefghijklmnop", "sk-proj-1234567890"},
		{"sk_ant", "ANTHROPIC_API_KEY=sk-ant-api03-1234567890abcdefghij", "sk-ant-api03-123456"},
		{"AKIA", "aws_access_key_id=AKIAIOSFODNN7EXAMPLE", "AKIAIOSFODNN7EXAMPLE"},
		{"auth_bearer", "Authorization: Bearer tok_secret_abcdef123456", "tok_secret_abcdef123456"},
		{"bare_bearer", "header Bearer tok_9876543210abcdef", "tok_9876543210abcdef"},
		{"auth_basic", "Authorization: Basic dXNlcjpzZWNyZXRwYXNz", "dXNlcjpzZWNyZXRwYXNz"},
		{"bare_basic", "Basic dXNlcjpzZWNyZXRwYXNz", "dXNlcjpzZWNyZXRwYXNz"},
		{"pem_full", "-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEAtestkeydata\n-----END RSA PRIVATE KEY-----", "MIIEpAIBAAKCAQEA"},
		{"pem_truncated", "-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEItruncatedKeyData\nKeep this next line.", "BEGIN EC PRIVATE KEY"},
		{"postgres_uri", "DATABASE_URL=postgres://dbadmin:SuperSecret99@prod-db.internal:5432/app", "SuperSecret99"},
		{"http_uri", "git clone https://alice:my_secret_pw@git.internal/org/repo.git", "my_secret_pw"},
		{"redis_uri", "REDIS_URL=redis://:redispass123@10.0.0.5:6379/0", "redispass123"},
		{"signed_url_token", "https://storage.googleapis.com/b/o?token=secretTok999&sig=sigVal888&X-Goog-Signature=deadbeef123456", "deadbeef123456"},
		{"keyring_b64", "stored=go-keyring-base64:ZXlKaGJHY2lPaUpJVXpJMU5pSXNJblI1Y0NJZ0==", "ZXlKaGJHY2lPaUpJVXpJ"},
	}

	for _, tc := range secretCases {
		scrubbed, hit := ScrubHandoffSecrets(tc.input)
		if !hit {
			t.Fatalf("ScrubHandoffSecrets(%s) expected hitHighConfidence=true, got false (out=%q)", tc.name, scrubbed)
		}
		if strings.Contains(scrubbed, tc.forbidden) {
			t.Fatalf("ScrubHandoffSecrets(%s) leaked %q in %q", tc.name, tc.forbidden, scrubbed)
		}
		if tc.name == "pem_truncated" && !strings.Contains(scrubbed, "Keep this next line.") {
			t.Fatalf("ScrubHandoffSecrets(pem_truncated) over-ate subsequent prose: %q", scrubbed)
		}
		if tc.name == "signed_url_token" && (strings.Contains(scrubbed, "secretTok999") || strings.Contains(scrubbed, "sigVal888")) {
			t.Fatalf("ScrubHandoffSecrets(signed_url_token) leaked token/sig param: %q", scrubbed)
		}
		// Must be strictly idempotent.
		second, hit2 := ScrubHandoffSecrets(scrubbed)
		if hit2 || second != scrubbed {
			t.Fatalf("ScrubHandoffSecrets(%s) not idempotent: hit2=%v second=%q vs first=%q", tc.name, hit2, second, scrubbed)
		}
	}

	// Non-secret prose must NOT trigger false-positive secret hits.
	cleanProse := "Basic authentication is enabled. Bearer token flow uses standard HTTP headers. See https://example.com:8080/docs?page=2 and task-brain."
	if out, hit := ScrubHandoffSecrets(cleanProse); hit || out != cleanProse {
		t.Fatalf("ScrubHandoffSecrets false-positived on clean prose: hit=%v out=%q", hit, out)
	}

	// CanaryScanRendered: clean text untouched byte-for-byte with zero leaks.
	cleanDoc := "# Clean Brief\n\nAll good for dev@example.com.\n"
	canaryClean, leaks := CanaryScanRendered(cleanDoc, set)
	if len(leaks) != 0 || canaryClean != cleanDoc {
		t.Fatalf("CanaryScanRendered modified clean doc: leaks=%v out=%q", leaks, canaryClean)
	}

	// CanaryScanRendered: residual leaks are caught and fail-closed scrubbed, and leak labels never contain raw secrets.
	leakyDoc := strings.Join([]string{
		"# Leaky Brief",
		"UUID: " + workerUUID,
		"Literal: gcp-companion-proj-42",
		"Email: acct-a@example.com",
		"Path: /Users/me/.gemini/antigravity-cli/brain/" + coordUUID + "/task.md",
		"URI: conversation://" + subagentUUID,
		"Token: ya29.shortleak",
		"Refresh: 1//shortrefresh",
		"PEM: -----BEGIN PRIVATE KEY-----\nABC123\n-----END PRIVATE KEY-----",
	}, "\n") + "\n"
	scrubbedCanary, canaryLeaks := CanaryScanRendered(leakyDoc, set)
	if len(canaryLeaks) < 5 {
		t.Fatalf("CanaryScanRendered expected multiple leak categories, got %v", canaryLeaks)
	}
	for _, rawSecret := range []string{
		workerUUID,
		coordUUID,
		subagentUUID,
		"gcp-companion-proj-42",
		"acct-a@example.com",
		"antigravity-cli/brain/",
		"conversation://",
		"ya29.shortleak",
		"1//shortrefresh",
		"BEGIN PRIVATE KEY",
	} {
		if strings.Contains(scrubbedCanary, rawSecret) {
			t.Fatalf("CanaryScanRendered failed to scrub %q:\n%s", rawSecret, scrubbedCanary)
		}
		for _, tag := range canaryLeaks {
			if strings.Contains(tag, rawSecret) {
				t.Fatalf("CanaryScanRendered leak tag exposed raw secret %q: %q", rawSecret, tag)
			}
		}
	}
	if _, secondLeaks := CanaryScanRendered(scrubbedCanary, set); len(secondLeaks) != 0 {
		t.Fatalf("CanaryScanRendered second pass still reported leaks: %v\n%s", secondLeaks, scrubbedCanary)
	}
}

func TestHandoffV3AssetsUploadRedactionPathOrderUTF16PatchesAndPinnedPruning(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "v3-assets-repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	convID := "12121212-3434-5656-7878-909090909090"
	workerID := "abababab-cdcd-efef-1212-343434343434"
	brainDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID)
	uploadDir := filepath.Join(brainDir, ".user_uploaded")
	if err := os.MkdirAll(uploadDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// 1. applyPathReplacements sorts keys longest-first (no prefix corruption).
	repl := map[string]string{
		"/tmp/brain/doc":          "/staged/short",
		"/tmp/brain/doc.md":       "/staged/doc.md",
		"/tmp/brain/doc.md.extra": "/staged/doc.md.extra",
	}
	for range 20 {
		got := applyPathReplacements("A=/tmp/brain/doc.md.extra B=/tmp/brain/doc.md C=/tmp/brain/doc", repl)
		want := "A=/staged/doc.md.extra B=/staged/doc.md C=/staged/short"
		if got != want {
			t.Fatalf("applyPathReplacements prefix corruption:\ngot:  %q\nwant: %q", got, want)
		}
	}

	// 2. isLikelyBinaryData: UTF-16 BOM & BOM-less text are NOT binary; PNG/PDF/NUL blobs ARE binary.
	utf16LEBOM := encodeTestUTF16("owner@gmail.com conv="+convID+" token=ya29.a0AfH6SMC_utf16_secret_1234", true, true)
	utf16BEBOM := encodeTestUTF16("owner@gmail.com worker="+workerID, false, true)
	utf16LENoBOM := encodeTestUTF16("plain utf16le text with owner@gmail.com and "+convID, true, false)
	longThaiUTF8 := []byte(strings.Repeat("ก", 300)) // 900 bytes, splits a 3-byte UTF-8 rune at byte 512.
	if isLikelyBinaryData(utf16LEBOM) {
		t.Fatal("UTF-16LE with BOM must not be classified as binary")
	}
	if isLikelyBinaryData(utf16BEBOM) {
		t.Fatal("UTF-16BE with BOM must not be classified as binary")
	}
	if isLikelyBinaryData(utf16LENoBOM) {
		t.Fatal("BOM-less UTF-16LE text must not be classified as binary")
	}
	if isLikelyBinaryData(longThaiUTF8) {
		t.Fatal("valid multi-byte UTF-8 crossing 512-byte boundary must not be classified as binary")
	}
	if !isLikelyBinaryData([]byte("\x89PNG\r\n\x1a\nFAKEPNG")) {
		t.Fatal("PNG bytes must be classified as binary")
	}
	if !isLikelyBinaryData([]byte("%PDF-1.7\n1 0 obj")) {
		t.Fatal("PDF bytes must be classified as binary")
	}
	if !isLikelyBinaryData([]byte{0x00, 0x01, 0x02, 0x03, 0xFF, 0x00, 0x7F}) {
		t.Fatal("raw binary blob with NUL bytes must be classified as binary")
	}

	// 3. Stage .user_uploaded JSON, SVG, UTF-16LE, and binary PNG using full HandoffRedactionSet.
	jsonUpload := filepath.Join(uploadDir, "payload.json")
	svgUpload := filepath.Join(uploadDir, "diagram.svg")
	utf16Upload := filepath.Join(uploadDir, "notes-utf16.txt")
	pngUpload := filepath.Join(uploadDir, "shot.png")

	if err := os.WriteFile(jsonUpload, []byte(`{"worker":"`+workerID+`","email":"acct@example.com","token":"ya29.a0AfH6SMC_upload_secret_9999"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(svgUpload, []byte(`<svg><text>User acct@example.com project gcp-proj-secret-77</text></svg>`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(utf16Upload, utf16LEBOM, 0o600); err != nil {
		t.Fatal(err)
	}
	pngBytes := []byte("\x89PNG\r\n\x1a\nFAKEPNG")
	if err := os.WriteFile(pngUpload, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	set := HandoffRedactionSet{
		UUIDs:    []string{convID, workerID},
		Emails:   []string{"acct@example.com"},
		Literals: []string{"gcp-proj-secret-77"},
	}
	turns := []handoffTurn{{
		role:    "user",
		text:    "Inspect uploaded files",
		uploads: []string{jsonUpload, svgUpload, utf16Upload, pngUpload},
	}}
	_, stagedMedia, _, _, stagingDir := StageHandoffAssetsWithSet(home, convID, workspace, turns, nil, set)
	if len(stagedMedia) != 4 || stagingDir == "" {
		t.Fatalf("expected 4 staged uploads and non-empty stagingDir, got %d (%q)", len(stagedMedia), stagingDir)
	}
	for _, dst := range stagedMedia {
		rawBytes, readErr := os.ReadFile(dst)
		if readErr != nil {
			t.Fatalf("read staged %q: %v", dst, readErr)
		}
		if strings.HasSuffix(dst, ".png") {
			if !bytes.Equal(rawBytes, pngBytes) {
				t.Fatalf("binary PNG upload was altered during staging")
			}
			continue
		}
		content := string(rawBytes)
		for _, forbidden := range []string{convID, workerID, "acct@example.com", "owner@gmail.com", "gcp-proj-secret-77", "ya29.a0AfH6SMC"} {
			if strings.Contains(content, forbidden) {
				t.Fatalf("staged upload %q leaked %q:\n%s", filepath.Base(dst), forbidden, content)
			}
		}
		if bytes.Contains(rawBytes, encodeTestUTF16("owner@gmail.com", true, false)) {
			t.Fatalf("staged UTF-16 upload %q retained raw UTF-16 secret bytes", filepath.Base(dst))
		}
	}

	// 4. Shared patch staging helper writes 0600 redacted patch under <stagingDir>/patches/<safe-alias>.patch.
	rawPatch := strings.Join([]string{
		"diff --git a/main.go b/main.go",
		"--- a/main.go",
		"+++ b/main.go",
		"@@ -1,2 +1,3 @@",
		" package main",
		"+// path /Users/me/.gemini/antigravity-cli/worktrees/" + workerID + "/repo/main.go",
		"+const tok = \"ya29.a0AfH6SMC_patch_secret_12345\" // acct@example.com",
	}, "\n") + "\n"
	patchPath, patchErr := StageRedactedPatchFile(stagingDir, "../../Worker Alpha!", rawPatch, set)
	if patchErr != nil {
		t.Fatalf("StageRedactedPatchFile failed: %v", patchErr)
	}
	wantPatchDir := filepath.Join(stagingDir, handoffPatchesDirName)
	if filepath.Dir(patchPath) != wantPatchDir || !strings.HasSuffix(patchPath, ".patch") {
		t.Fatalf("unexpected patch path %q (want under %q)", patchPath, wantPatchDir)
	}
	patchInfo, statErr := os.Stat(patchPath)
	if statErr != nil {
		t.Fatalf("stat patch %q: %v", patchPath, statErr)
	}
	if runtime.GOOS != "windows" && patchInfo.Mode().Perm() != 0o600 {
		t.Fatalf("patch mode = %04o, want 0600", patchInfo.Mode().Perm())
	}
	patchData, readPatchErr := os.ReadFile(patchPath)
	if readPatchErr != nil {
		t.Fatal(readPatchErr)
	}
	for _, forbidden := range []string{workerID, "acct@example.com", "ya29.a0AfH6SMC", "antigravity-cli/worktrees/"} {
		if strings.Contains(string(patchData), forbidden) {
			t.Fatalf("staged patch leaked %q:\n%s", forbidden, string(patchData))
		}
	}
	if !strings.HasSuffix(string(patchData), "\n") {
		t.Fatalf("staged patch must preserve trailing newline for git apply")
	}

	// 5. writeHandoffBriefWithContext and writeHandoffBriefWithContextAndSet run fail-closed canary gate on Tier-1 & Tier-2.
	legacyBriefPath, legacyCtxPath, legacyErr := writeHandoffBriefWithContext(
		home,
		workspace,
		"# Legacy Brief\nToken ya29.a0AfH6SMC_legacy_secret_9999 and /Users/me/.gemini/antigravity-cli/brain/"+convID+"/plan.md\n",
		"# Context\n\n## Details\nOwner owner@gmail.com\n",
	)
	if legacyErr != nil {
		t.Fatalf("writeHandoffBriefWithContext failed: %v", legacyErr)
	}
	legacyBriefRaw, readLegacyErr := os.ReadFile(legacyBriefPath)
	if readLegacyErr != nil {
		t.Fatal(readLegacyErr)
	}
	legacyCtxRaw, readLegacyCtxErr := os.ReadFile(legacyCtxPath)
	if readLegacyCtxErr != nil {
		t.Fatal(readLegacyCtxErr)
	}
	if strings.Contains(string(legacyBriefRaw), "ya29.a0AfH6SMC") || strings.Contains(string(legacyBriefRaw), "antigravity-cli/brain/") || strings.Contains(string(legacyCtxRaw), "owner@gmail.com") {
		t.Fatalf("writeHandoffBriefWithContext failed to enforce canary gate")
	}

	briefPath, ctxPath, writeBriefErr := writeHandoffBriefWithContextAndSet(
		home,
		workspace,
		"# Clean Brief\nLeak: "+workerID+" gcp-proj-secret-77 ya29.a0AfH6SMC_brief_leak_1234\n",
		"# Context\n\n## Details\nEmail acct@example.com and 1//0gRefreshLeakToken123456\n",
		set,
	)
	if writeBriefErr != nil {
		t.Fatalf("writeHandoffBriefWithContextAndSet failed: %v", writeBriefErr)
	}
	writtenBrief, readBriefErr := os.ReadFile(briefPath)
	if readBriefErr != nil {
		t.Fatal(readBriefErr)
	}
	writtenCtx, readCtxErr := os.ReadFile(ctxPath)
	if readCtxErr != nil {
		t.Fatal(readCtxErr)
	}
	for _, forbidden := range []string{workerID, "gcp-proj-secret-77", "ya29.a0AfH6SMC", "acct@example.com", "1//0gRefreshLeak"} {
		if strings.Contains(string(writtenBrief), forbidden) || strings.Contains(string(writtenCtx), forbidden) {
			t.Fatalf("writeHandoffBriefWithContextAndSet canary gate leaked %q", forbidden)
		}
	}
	if !strings.Contains(string(writtenBrief), ctxPath) {
		t.Fatalf("written brief missing context TOC pointer %q", ctxPath)
	}

	// 6. pruneOldHandoffs: maxRetainedHandoffs == 40, pins live chain refs, prunes dead chain refs + patches, enforces byte cap.
	if maxRetainedHandoffs != 40 {
		t.Fatalf("maxRetainedHandoffs = %d, want 40", maxRetainedHandoffs)
	}
	pruneHome := t.TempDir()
	handoffsDir := filepath.Join(pruneHome, ".gemini", "agy-swap", "handoffs")
	mediaRoot := filepath.Join(handoffsDir, handoffMediaDirName)
	chainsDir := filepath.Join(handoffsDir, handoffChainsDirName)
	for _, d := range []string{handoffsDir, mediaRoot, chainsDir} {
		if mkdirErr := os.MkdirAll(d, 0o700); mkdirErr != nil {
			t.Fatal(mkdirErr)
		}
	}

	// Create 5 brief pairs and 5 media dirs (each with a patches/ file) with explicit staggered mtimes.
	baseTime := time.Now().Add(-10 * time.Minute)
	var briefPaths []string
	var mediaDirs []string
	for i := range 5 {
		stem := fmt.Sprintf("handoff-repo-%02d", i)
		bp := filepath.Join(handoffsDir, stem+".md")
		cp := filepath.Join(handoffsDir, stem+"-context.md")
		md := filepath.Join(mediaRoot, fmt.Sprintf("repo-%02d", i))
		pd := filepath.Join(md, handoffPatchesDirName)
		if mkdirErr := os.MkdirAll(pd, 0o700); mkdirErr != nil {
			t.Fatal(mkdirErr)
		}
		if wErr := os.WriteFile(bp, []byte(strings.Repeat("b", 1024)), 0o600); wErr != nil {
			t.Fatal(wErr)
		}
		if wErr := os.WriteFile(cp, []byte(strings.Repeat("c", 1024)), 0o600); wErr != nil {
			t.Fatal(wErr)
		}
		if wErr := os.WriteFile(filepath.Join(pd, "w1.patch"), []byte(strings.Repeat("p", 2048)), 0o600); wErr != nil {
			t.Fatal(wErr)
		}
		ts := baseTime.Add(time.Duration(i) * time.Minute)
		_ = os.Chtimes(bp, ts, ts)
		_ = os.Chtimes(cp, ts, ts)
		_ = os.Chtimes(md, ts, ts)
		briefPaths = append(briefPaths, bp)
		mediaDirs = append(mediaDirs, md)
	}

	// Pin oldest (#0) with a LIVE supervisor_pid (current test process) and #1 with a DEAD supervisor_pid.
	liveChain, marshalLiveErr := json.Marshal(map[string]any{
		"supervisor_pid":    os.Getpid(),
		"latest_brief_path": briefPaths[0],
		"staged_files":      []string{filepath.Join(mediaDirs[0], handoffPatchesDirName, "w1.patch")},
	})
	if marshalLiveErr != nil {
		t.Fatal(marshalLiveErr)
	}
	deadChain, marshalDeadErr := json.Marshal(map[string]any{
		"supervisor_pid":    99999999,
		"latest_brief_path": briefPaths[1],
		"latest_media_dir":  mediaDirs[1],
	})
	if marshalDeadErr != nil {
		t.Fatal(marshalDeadErr)
	}
	if wErr := os.WriteFile(filepath.Join(chainsDir, "live.json"), liveChain, 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	if wErr := os.WriteFile(filepath.Join(chainsDir, "dead.json"), deadChain, 0o600); wErr != nil {
		t.Fatal(wErr)
	}

	// Keep 3: #0 (pinned live) + #4, #3 must survive; #1 (dead chain) & #2 (unpinned) must be pruned (including patches).
	pruneOldHandoffsWithLimits(handoffsDir, 3, maxHandoffTotalBytes)
	if _, checkErr := os.Stat(briefPaths[0]); checkErr != nil {
		t.Fatalf("live-chain pinned brief #0 was pruned: %v", checkErr)
	}
	if _, checkErr := os.Stat(filepath.Join(mediaDirs[0], handoffPatchesDirName, "w1.patch")); checkErr != nil {
		t.Fatalf("live-chain pinned media/patch #0 was pruned: %v", checkErr)
	}
	if _, checkErr := os.Stat(briefPaths[1]); !os.IsNotExist(checkErr) {
		t.Fatalf("dead-chain brief #1 should have been pruned, stat err=%v", checkErr)
	}
	if _, checkErr := os.Stat(mediaDirs[1]); !os.IsNotExist(checkErr) {
		t.Fatalf("dead-chain media+patches dir #1 should have been pruned, stat err=%v", checkErr)
	}
	if _, checkErr := os.Stat(briefPaths[4]); checkErr != nil {
		t.Fatalf("newest brief #4 should be retained: %v", checkErr)
	}

	// Enforce tight byte cap (5000 bytes): oldest unpinned items (#3 brief/media, #4 media) must be pruned,
	// while live-chain pinned #0 and newest brief #4 remain intact!
	pruneOldHandoffsWithLimits(handoffsDir, 40, 5000)
	if _, checkErr := os.Stat(briefPaths[0]); checkErr != nil {
		t.Fatalf("byte-cap pruning must never delete live-chain pinned brief #0: %v", checkErr)
	}
	if _, checkErr := os.Stat(mediaDirs[0]); checkErr != nil {
		t.Fatalf("byte-cap pruning must never delete live-chain pinned media #0: %v", checkErr)
	}
	if _, checkErr := os.Stat(mediaDirs[3]); !os.IsNotExist(checkErr) {
		t.Fatalf("byte-cap pruning should have evicted older unpinned media #3")
	}
}

func TestHandoffV3DeepTranscriptStripPostCompactPlanModeAndSyntheticFilter(t *testing.T) {
	// 1. Deep recursive transcript stripping + dropping SYSTEM_MESSAGE / ERROR_MESSAGE.
	if SanitizeTranscriptEntry(map[string]any{"type": "SYSTEM_MESSAGE", "content": "SECRET"}) {
		t.Fatal("SYSTEM_MESSAGE must be dropped")
	}
	if SanitizeTranscriptEntry(map[string]any{"type": "ERROR_MESSAGE", "content": "quota trace"}) {
		t.Fatal("ERROR_MESSAGE must be dropped")
	}

	nestedEntry := map[string]any{
		"type":              "PLANNER_RESPONSE",
		"step_index":        99,
		"prompt_cache_key":  "pcache-top",
		"thinking":          "TOP_THINKING",
		"thought":           "TOP_THOUGHT",
		"redacted_thinking": "TOP_REDACTED",
		"reasoning":         "TOP_REASONING",
		"thoughtSignature":  "TOP_SIG_1",
		"thought_signature": "TOP_SIG_2",
		"signature":         "TOP_SIG_3",
		"content": map[string]any{
			"prompt_cache_key": "pcache-nested",
			"parts": []any{
				map[string]any{"type": "thinking", "thinking": "PART_THINKING", "signature": "PART_SIG"},
				map[string]any{"type": "redacted_thinking", "data": "PART_REDACTED", "text": "PART_REDACTED_TEXT"},
				map[string]any{"type": "reasoning", "text": "PART_REASONING"},
				map[string]any{"thought": true, "text": "GEMINI_BOOL_THOUGHT", "thoughtSignature": "GEMINI_SIG"},
				map[string]any{"text": "VISIBLE_ANSWER", "thought_signature": "INLINE_SIG", "step_index": 5},
			},
		},
	}
	if !SanitizeTranscriptEntry(nestedEntry) {
		t.Fatal("PLANNER_RESPONSE should be retained after sanitization")
	}
	sanitizedJSON, err := json.Marshal(nestedEntry)
	if err != nil {
		t.Fatal(err)
	}
	sanitizedStr := string(sanitizedJSON)
	for _, forbidden := range []string{
		"pcache-top",
		"pcache-nested",
		"TOP_THINKING",
		"TOP_THOUGHT",
		"TOP_REDACTED",
		"TOP_REASONING",
		"TOP_SIG_1",
		"TOP_SIG_2",
		"TOP_SIG_3",
		"PART_THINKING",
		"PART_SIG",
		"PART_REDACTED",
		"PART_REASONING",
		"GEMINI_BOOL_THOUGHT",
		"GEMINI_SIG",
		"INLINE_SIG",
		"step_index",
		"prompt_cache_key",
		"thoughtSignature",
		"thought_signature",
	} {
		if strings.Contains(sanitizedStr, forbidden) {
			t.Fatalf("SanitizeTranscriptEntry leaked %q in %s", forbidden, sanitizedStr)
		}
	}
	if gotText := extractTranscriptText(nestedEntry, "content", "text"); gotText != "VISIBLE_ANSWER" {
		t.Fatalf("extractTranscriptText after sanitize = %q, want VISIBLE_ANSWER", gotText)
	}

	// 2. P0 post-compact stall fix: snapshot preCheckpointSteps + preserve sticky planModeActive.
	scan := newHandoffTranscriptScan("")
	scan.consumeEntry(map[string]any{
		"type": "PLANNER_RESPONSE",
		"tool_calls": []any{
			map[string]any{"name": "enter_plan_mode", "args": map[string]any{}},
			map[string]any{
				"name": "update_steps",
				"args": map[string]any{
					"steps": []any{
						map[string]any{"title": "Step 1", "status": "done"},
						map[string]any{"title": "Step 2", "status": "in_progress"},
						map[string]any{"title": "Step 3", "status": "pending"},
					},
				},
			},
		},
	})
	if !scan.planModeActive {
		t.Fatal("enter_plan_mode must set planModeActive=true")
	}
	scan.consumeEntry(map[string]any{
		"type":    "CHECKPOINT",
		"content": "## Next Steps\n- Continue Step 2",
	})
	if len(scan.latestSteps) != 0 {
		t.Fatalf("resetForCheckpoint should still clear latestSteps, got %d", len(scan.latestSteps))
	}
	if !scan.hasIncompletePreCheckpointSteps() {
		t.Fatal("hasIncompletePreCheckpointSteps() must be true when pre-checkpoint steps were in_progress/pending")
	}
	if !scan.planModeActive {
		t.Fatal("resetForCheckpoint must NEVER wipe sticky planModeActive")
	}
	// Second checkpoint with no new steps must retain the pre-checkpoint incomplete steps snapshot.
	scan.resetForCheckpoint("## Next Steps\n- Second checkpoint")
	if !scan.hasIncompletePreCheckpointSteps() {
		t.Fatal("second resetForCheckpoint with empty latestSteps must preserve preCheckpointSteps")
	}

	// When all steps are done before checkpoint, hasIncompletePreCheckpointSteps() must become false.
	scan.consumeEntry(map[string]any{
		"type": "PLANNER_RESPONSE",
		"tool_calls": []any{
			map[string]any{
				"name": "update_steps",
				"args": map[string]any{
					"steps": []any{
						map[string]any{"title": "Step 1", "status": "done"},
						map[string]any{"title": "Step 2", "status": "skipped"},
					},
				},
			},
		},
	})
	scan.resetForCheckpoint("## Next Steps\n- All done")
	if scan.hasIncompletePreCheckpointSteps() {
		t.Fatal("hasIncompletePreCheckpointSteps() must be false when all pre-checkpoint steps were done/skipped")
	}

	// 3. Plan Mode tracking via GENERIC lines (before isIgnorableGenericNoise drops them) and user /plan / /fast.
	pmScan := newHandoffTranscriptScan("")
	pmScan.consumeEntry(map[string]any{"type": "GENERIC", "content": "Created At: 2026-12-03\nPlan mode is on."})
	if !pmScan.planModeActive {
		t.Fatal("GENERIC 'Plan mode is on.' must set planModeActive=true before noise filter")
	}
	if len(pmScan.recentNonShellTools()) != 0 {
		t.Fatal("GENERIC 'Plan mode is on.' must still be ignored as non-shell tool noise")
	}
	pmScan.consumeEntry(map[string]any{"type": "GENERIC", "content": "Plan mode is off."})
	if pmScan.planModeActive {
		t.Fatal("GENERIC 'Plan mode is off.' must set planModeActive=false")
	}
	pmScan.consumeEntry(map[string]any{"type": "USER_INPUT", "source": "USER_EXPLICIT", "content": "/plan design v3"})
	if !pmScan.planModeActive {
		t.Fatal("user '/plan' must set planModeActive=true")
	}
	pmScan.consumeEntry(map[string]any{"type": "USER_INPUT", "source": "USER_EXPLICIT", "content": "/faster please"})
	if !pmScan.planModeActive {
		t.Fatal("'/faster' must NOT toggle planModeActive off")
	}
	pmScan.consumeEntry(map[string]any{"type": "USER_INPUT", "source": "USER_EXPLICIT", "content": "/fast implement now"})
	if pmScan.planModeActive {
		t.Fatal("user '/fast' must set planModeActive=false")
	}
	pmScan.consumeEntry(map[string]any{
		"type": "PLANNER_RESPONSE",
		"tool_calls": []any{
			map[string]any{"name": "enter_plan_mode", "args": map[string]any{}},
		},
	})
	if !pmScan.planModeActive {
		t.Fatal("enter_plan_mode must set planModeActive=true")
	}
	pmScan.consumeEntry(map[string]any{
		"type": "PLANNER_RESPONSE",
		"tool_calls": []any{
			map[string]any{"name": "exit_plan_mode", "args": map[string]any{"plan": "# Ready"}},
		},
	})
	if pmScan.planModeActive {
		t.Fatal("exit_plan_mode must set planModeActive=false")
	}

	// 4. Synthetic auto-swap relaunch prompt filter.
	syntheticPrompts := []string{
		"Session auto-swapped due to quota. Read /Users/me/.gemini/agy-swap/handoffs/handoff-app-123.md immediately and continue the in-progress task.",
		"/swarm Session auto-swapped due to quota. Read /tmp/h.md immediately and continue.",
		"/goal Session auto-swapped after a rate limit. Read /tmp/h.md to load context.",
		"Session moved to another account after compacting the conversation on low quota. Read /tmp/h.md immediately and continue.",
		"/goal Session moved to another account after compacting the conversation on low quota. Read /tmp/h.md immediately.",
		"Session adopted the active account after another terminal switched. Read /tmp/h.md immediately and continue.",
		"Session swapped to a user-approved fallback account (previous model unavailable on this account). Read /tmp/h.md immediately.",
		"Session restarted on the same account after an upstream error. Continue the in-progress task from where it stopped.",
		"Session restarted after refreshing an expired sign-in. Continue the in-progress task.",
		"Session resumed after quota reset. Continue the in-progress task.",
		"Resumed cross-account session failed before completing its first turn; continuing cleanly from the handoff brief. Read /tmp/h.md immediately.",
		"Previous relaunch with slash-mode prefix failed before completing its first turn; continuing cleanly from the handoff brief. Read /tmp/h.md immediately.",
		proactiveSwarmDrainPrompt,
		"Read /Users/me/.gemini/agy-swap/handoffs/handoff-repo-12345.md and continue.",
	}
	for _, p := range syntheticPrompts {
		if !isSyntheticAutoSwapPrompt(p) {
			t.Fatalf("isSyntheticAutoSwapPrompt(%q) = false, want true", p)
		}
	}

	realPrompts := []string{
		"Fix the bug where Session auto-swapped prompts repeat in handoff briefs",
		"/goal Implement v3 redaction pipeline",
		"Read README.md and continue.",
		"ช่วยออกแบบระบบ handoff v3",
		"",
	}
	for _, p := range realPrompts {
		if isSyntheticAutoSwapPrompt(p) {
			t.Fatalf("isSyntheticAutoSwapPrompt(%q) = true, want false", p)
		}
	}

	// consumeUserInput must not record synthetic relaunch boilerplate as a real user goal turn.
	chainScan := newHandoffTranscriptScan("")
	chainScan.consumeEntry(map[string]any{
		"type":    "USER_INPUT",
		"source":  "USER_EXPLICIT",
		"content": "<USER_REQUEST>\nSession auto-swapped due to quota. Read /tmp/handoff-1.md immediately and continue.\n</USER_REQUEST>",
	})
	if chainScan.hasUserTurn() {
		t.Fatalf("synthetic auto-swap prompt must not be recorded as a real user turn: %+v", chainScan.turns)
	}
	if !chainScan.lastTurnInterrupted {
		t.Fatal("unanswered synthetic continuation turn should still mark lastTurnInterrupted=true")
	}
	chainScan.consumeEntry(map[string]any{
		"type":    "USER_INPUT",
		"source":  "USER_EXPLICIT",
		"content": "Now run the final verification pass",
	})
	if !chainScan.hasUserTurn() || len(chainScan.turns) != 1 || chainScan.turns[0].text != "Now run the final verification pass" {
		t.Fatalf("real follow-up turn was not recorded cleanly: %+v", chainScan.turns)
	}
}

func TestStageHandoffAssetsRejectsSymlinkEscapes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test requires unix permissions")
	}
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "sym-assets-repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	convID := "5555eeee-1234-1234-1234-1234567890ab"
	brainDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID)
	scratchDir := filepath.Join(brainDir, "scratch")
	uploadsDir := filepath.Join(home, ".user_uploaded")
	outsideDir := t.TempDir()
	for _, d := range []string{scratchDir, uploadsDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Sensitive outside binary file (PNG magic header so text redaction would skip it).
	secretBin := filepath.Join(outsideDir, "secret.bin")
	if err := os.WriteFile(secretBin, append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}, []byte("SENSITIVE_BINARY_PAYLOAD")...), 0o600); err != nil {
		t.Fatal(err)
	}
	// Symlinks planted in brain top-level, scratch file, scratch subdir, and uploads.
	if err := os.Symlink(secretBin, filepath.Join(brainDir, "task.md")); err != nil {
		t.Fatal(err)
	}
	scratchSym := filepath.Join(scratchDir, "leak.bin")
	if err := os.Symlink(secretBin, scratchSym); err != nil {
		t.Fatal(err)
	}
	scratchSubSym := filepath.Join(scratchDir, "escaped")
	if err := os.Symlink(outsideDir, scratchSubSym); err != nil {
		t.Fatal(err)
	}
	uploadSym := filepath.Join(uploadsDir, "leak.png")
	if err := os.Symlink(secretBin, uploadSym); err != nil {
		t.Fatal(err)
	}
	// Legitimate regular artifact inside brainDir should still stage.
	if err := os.WriteFile(filepath.Join(brainDir, "notes.md"), []byte("# Safe notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	turns := []handoffTurn{{role: "user", text: "check uploads", uploads: []string{uploadSym}}}
	refs := []string{
		"see " + scratchSym + " and " + filepath.Join(scratchSubSym, "secret.bin"),
	}
	_, stagedMedia, stagedArtifacts, allStaged, _ := StageHandoffAssetsWithSet(home, convID, workspace, turns, refs, HandoffRedactionSet{UUIDs: []string{convID}})
	if len(stagedMedia) != 0 {
		t.Fatalf("symlinked upload must not be staged, got: %v", stagedMedia)
	}
	if len(stagedArtifacts) != 1 || filepath.Base(stagedArtifacts[0]) != "notes.md" {
		t.Fatalf("only regular notes.md should be staged (symlinks rejected), got: %v", stagedArtifacts)
	}
	if len(allStaged) != 1 {
		t.Fatalf("unexpected staged files count: %v", allStaged)
	}
}
