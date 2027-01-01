package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func writeBriefText(t *testing.T, cwd, source, target, goal, tail string) string {
	t.Helper()
	path, err := NewHandoffEngine(t.TempDir(), "").WriteBrief(cwd, source, target, goal, tail)
	if err != nil {
		t.Fatalf("WriteBrief: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read brief: %v", err)
	}
	return string(raw)
}

func TestWriteBriefRedactsTokenAcrossTailLimit(t *testing.T) {
	secret := "ya29." + strings.Repeat("Q7", 60)
	for _, pad := range []int{0, 1, 100, briefTailMaxBytes - 125, briefTailMaxBytes - 100, briefTailMaxBytes - 20, briefTailMaxBytes - 1, briefTailMaxBytes} {
		text := writeBriefText(t, "/tmp/w", "antigravity", "claude", "g", strings.Repeat("x", 300)+" "+secret+" "+strings.Repeat("y", pad))
		if strings.Contains(text, "Q7") {
			t.Errorf("pad=%d: brief contains part of the token", pad)
		}
	}
}

func TestWriteBriefRedactsPrivateKeyBlocks(t *testing.T) {
	const begin, end = "-----BEGIN OPENSSH PRIVATE KEY-----", "-----END OPENSSH PRIVATE KEY-----"
	body := strings.Repeat("SECRETKEYLINE0123456789abcdef\n", 200)
	for name, tail := range map[string]string{
		"complete":                  begin + "\n" + body + end + "\ndone",
		"missing end":               begin + "\n" + body,
		"missing end, more text":    "cat key\n" + begin + "\nProc-Type: 4,ENCRYPTED\n\n" + body,
		"missing begin":             body + end + "\n$ ls",
		"missing begin with header": "Proc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0123456789ABCDEF\n\n" + body + end + "\n$ ls",
	} {
		t.Run(name, func(t *testing.T) {
			text := writeBriefText(t, "/tmp/w", "antigravity", "claude", "g", tail)
			if strings.Contains(text, "SECRETKEY") || strings.Contains(text, "DEK-Info") || strings.Contains(text, "0123456789ABCDEF") {
				t.Fatal("brief contains private key material")
			}
			if !strings.Contains(text, "[redacted-private-key]") {
				t.Fatal("brief does not mark the redacted key")
			}
			if !strings.Contains(text, "## Next Steps") {
				t.Fatal("redaction removed the rest of the brief")
			}
		})
	}
}

func TestWriteBriefRedactsEveryField(t *testing.T) {
	secret := "ya29." + strings.Repeat("Q7", 30)
	// A color code inside the token must not hide it from the patterns.
	split := "ya29.\x1b[31m" + strings.Repeat("Q7", 30)
	for name, value := range map[string]string{"plain": secret, "color code inside": split} {
		t.Run(name, func(t *testing.T) {
			text := writeBriefText(t, "/tmp/"+value, value, value, "goal "+value, "tail "+value)
			if strings.Contains(text, "Q7") {
				t.Fatalf("brief contains the token:\n%s", text)
			}
		})
	}
}

func TestRedactHandoffTextCoversCommonCredentials(t *testing.T) {
	long := strings.Repeat("Zz9", 12)
	for name, in := range map[string]string{
		"gitlab":         "glpat-" + long,
		"slack":          "xoxb-" + long,
		"npm":            "npm_" + long,
		"pypi":           "pypi-" + long,
		"hugging face":   "hf_" + long,
		"stripe":         "sk_live_" + long,
		"sendgrid":       "SG." + long + "." + long,
		"database url":   "postgres://admin:" + long + "@db.example.com/app",
		"signed url":     "https://example.com/f?a=1&access_token=" + long,
		"bearer in curl": `curl -H "Authorization: Bearer ` + long + `"`,
	} {
		if out := RedactHandoffText(in); strings.Contains(out, long) {
			t.Errorf("%s: secret kept in %q", name, out)
		}
	}
	plain := "go test ./... ok\nhttps://example.com/docs?page=2\nsee task 12"
	if out := RedactHandoffText(plain); out != plain {
		t.Errorf("ordinary text changed: %q", out)
	}
}

func TestWriteBriefKeepsTailLimitAndUTF8(t *testing.T) {
	text := writeBriefText(t, "/tmp/w", "antigravity", "claude", "g", strings.Repeat("ก", 3000)+"END")
	_, rest, ok := strings.Cut(text, "```text\n")
	body, _, ok2 := strings.Cut(rest, "\n```")
	if !ok || !ok2 {
		t.Fatalf("brief layout changed:\n%s", text)
	}
	if len(body) > briefTailMaxBytes || len(body) < briefTailMaxBytes-utf8.UTFMax || !utf8.ValidString(body) || !strings.HasSuffix(body, "END") {
		t.Fatalf("tail is %d bytes, valid=%v", len(body), utf8.ValidString(body))
	}
}

// The file name comes from the workspace folder, which can hold a token too.
func TestWriteBriefFileNameDoesNotLeakWorkspaceSecret(t *testing.T) {
	long := strings.Repeat("Q7", 30)
	for name, folder := range map[string]string{
		"google access token": "ya29." + long,
		"anthropic key":       "sk-ant-" + long,
		"openai project key":  "sk-proj-" + long,
		"google refresh":      "1//" + long,
	} {
		t.Run(name, func(t *testing.T) {
			path, err := NewHandoffEngine(t.TempDir(), "").WriteBrief("/tmp/"+folder, "antigravity", "claude", "g", "tail")
			if err != nil {
				t.Fatalf("WriteBrief: %v", err)
			}
			if strings.Contains(strings.ToLower(path), "q7") {
				t.Fatalf("brief file name contains the token: %s", path)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "Q7") {
				t.Fatalf("brief contains the token:\n%s", raw)
			}
		})
	}
}

func TestBriefRedactsPGPPrivateKeyBlocks(t *testing.T) {
	body := "lQdGBF1234567890abcdefABCDEFghij\nqrstuvwxyz0123456789+/ABCDEFghijkl==\n"
	for name, tail := range map[string]string{
		"whole block": "-----BEGIN PGP PRIVATE KEY BLOCK-----\n\n" + body + "-----END PGP PRIVATE KEY BLOCK-----\n$ ls",
		"lone end":    body + "-----END PGP PRIVATE KEY BLOCK-----\n$ ls",
		"no end":      "-----BEGIN PGP PRIVATE KEY BLOCK-----\n\n" + body,
	} {
		t.Run(name, func(t *testing.T) {
			text := writeBriefText(t, "/tmp/w", "antigravity", "claude", "g", tail)
			if strings.Contains(text, "lQdGBF") || strings.Contains(text, "qrstuvwxyz0123") {
				t.Fatalf("brief contains key material:\n%s", text)
			}
		})
	}
}

func TestListChainsRedactsWorkspace(t *testing.T) {
	dir := t.TempDir()
	chains := filepath.Join(dir, "handoffs", "chains")
	if err := os.MkdirAll(chains, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := "ya29." + strings.Repeat("Q7", 30)
	doc := `{"chain_id":"c1","status":"active","generation":1,"cwd":"/tmp/` + secret + `","updated_at":"2026-12-31T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(chains, "c1.json"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	got := NewHandoffEngine(t.TempDir(), dir).ListChains(10)
	if len(got) != 1 {
		t.Fatalf("want 1 chain, got %+v", got)
	}
	if strings.Contains(got[0].CWD, "Q7") {
		t.Fatalf("chain workspace contains the token: %q", got[0].CWD)
	}
}
