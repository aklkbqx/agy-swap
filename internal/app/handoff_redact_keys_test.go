package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aklkbqx/agy-swap/v3/internal/daemon"
)

// A capture can hold only one end of a key, or an encrypted key with headers.
func TestRedactHandoffTextCoversPartialAndEncryptedKeys(t *testing.T) {
	body := "MIIEowIBAAKCAQEAxyz1234567890abcdefABCDEF\nqrstuvwxyz0123456789+/ABCDEFghijkl==\n"
	for name, in := range map[string]string{
		"lone end":                   body + "-----END RSA PRIVATE KEY-----\n$ ls",
		"lone end with headers":      "Proc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0123456789ABCDEF\n\n" + body + "-----END RSA PRIVATE KEY-----\n$ ls",
		"begin with headers, no end": "-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0123456789ABCDEF\n\n" + body,
		"pgp block":                  "-----BEGIN PGP PRIVATE KEY BLOCK-----\n" + body + "-----END PGP PRIVATE KEY BLOCK-----\n$ ls",
		"pgp block, no end":          "-----BEGIN PGP PRIVATE KEY BLOCK-----\n\n" + body,
	} {
		t.Run(name, func(t *testing.T) {
			out := redactHandoffText(in, "")
			for _, leak := range []string{"MIIEowIB", "qrstuvwxyz0123456789", "0123456789ABCDEF", "DEK-Info"} {
				if strings.Contains(out, leak) {
					t.Fatalf("output still contains %q:\n%s", leak, out)
				}
			}
			if !strings.Contains(out, "[redacted-private-key]") {
				t.Fatalf("key not marked as redacted:\n%s", out)
			}
			if !strings.Contains(out, "$ ls") && name != "begin with headers, no end" && name != "pgp block, no end" {
				t.Fatalf("text after the key was removed:\n%s", out)
			}
		})
	}
}

func TestAppAndDaemonRedactionParity(t *testing.T) {
	body := "MIIEowIBAAKCAQEAxyz1234567890abcdefABCDEF\nqrstuvwxyz0123456789+/ABCDEFghijkl==\n"
	long := strings.Repeat("Zz9", 12)
	cases := map[string]struct {
		input string
		leak  string
	}{
		"truncated encrypted pem": {
			input: "-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0123456789ABCDEF\n\n" + body,
			leak:  "MIIEowIB",
		},
		"lone end pem": {
			input: "Proc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0123456789ABCDEF\n\n" + body + "-----END RSA PRIVATE KEY-----\n$ ls",
			leak:  "0123456789ABCDEF",
		},
		"pgp block": {
			input: "-----BEGIN PGP PRIVATE KEY BLOCK-----\n" + body + "-----END PGP PRIVATE KEY BLOCK-----\n",
			leak:  "MIIEowIB",
		},
		"auth short header": {
			input: "Auth: Bearer " + long,
			leak:  "Zz9",
		},
		"bare bearer": {
			input: "Bearer eyJ" + long,
			leak:  "Zz9",
		},
		"x-goog-credential kv": {
			input: "X-Goog-Credential=" + long,
			leak:  "Zz9",
		},
		"slash sk-ant": {
			input: "/tmp/sk-ant-" + long,
			leak:  "Zz9",
		},
		"slash sk-proj": {
			input: "/tmp/sk-proj-" + long,
			leak:  "Zz9",
		},
		"slash refresh": {
			input: "/tmp/1//" + long,
			leak:  "Zz9",
		},
		"ansi split token": {
			input: "ya29.\x1b[31m" + long,
			leak:  "Zz9",
		},
		"zero width split token": {
			input: "ya29.\u200b" + long,
			leak:  "Zz9",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			appOut := RedactHandoffTextWithSet(tc.input, HandoffRedactionSet{})
			if strings.Contains(appOut, tc.leak) {
				t.Errorf("app output leaked %q: %q", tc.leak, appOut)
			}
			daemonOut := daemon.RedactHandoffText(tc.input)
			if strings.Contains(daemonOut, tc.leak) {
				t.Errorf("daemon output leaked %q: %q", tc.leak, daemonOut)
			}
		})
	}
}

func TestSaveHandoffChainRedactsWorkspaceSecrets(t *testing.T) {
	paths := testPaths(t)
	long := strings.Repeat("Q7", 20)
	for name, folder := range map[string]string{
		"ya29":    "ya29." + long,
		"sk-ant":  "sk-ant-" + long,
		"sk-proj": "sk-proj-" + long,
		"refresh": "1//" + long,
	} {
		t.Run(name, func(t *testing.T) {
			cwd := "/tmp/" + folder
			chain, err := LoadOrCreateHandoffChain(paths, "", cwd, 1234)
			if err != nil {
				t.Fatalf("LoadOrCreateHandoffChain: %v", err)
			}
			if strings.Contains(chain.CWD, "Q7") {
				t.Fatalf("returned chain CWD leaked secret: %q", chain.CWD)
			}
			chainPath := filepath.Join(paths.ChainsDirPath(), chain.ChainID+".json")
			raw, err := os.ReadFile(chainPath)
			if err != nil {
				t.Fatalf("read chain file: %v", err)
			}
			if strings.Contains(string(raw), "Q7") {
				t.Fatalf("persisted chain file leaked secret:\n%s", string(raw))
			}
		})
	}
}

func TestControlSequenceSplitIdentifiersDoNotBypassRedactionOrCanary(t *testing.T) {
	const (
		coordUUID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
		literal   = "gcp-companion-proj-99"
	)
	set := HandoffRedactionSet{
		UUIDs:    []string{coordUUID},
		Emails:   []string{"acct-a@example.com"},
		Literals: []string{literal},
	}
	cases := map[string]struct {
		input      string
		leak       string
		canaryOnly bool
	}{
		"zero-width split email": {
			input: "contact alice\u200b@gmail.com",
			leak:  "alice",
		},
		"ansi split email": {
			input: "contact alice\x1b[31m@gmail.com",
			leak:  "alice",
		},
		"bidi split email": {
			input: "contact alice\u202e@gmail.com",
			leak:  "alice",
		},
		"zero-width split uuid": {
			input: "conv aaaaaaaa-bbbb\u200b-cccc-dddd-eeeeeeeeeeee",
			leak:  "eeeeeeeeeeee",
		},
		"ansi split literal": {
			input: "proj gcp-companion\x1b[31m-proj-99",
			leak:  "proj-99",
		},
		"split session path": {
			input: "/Users/me/.gemini/antigravity-cli/\u200bbrain/" + coordUUID + "/task.md",
			leak:  "brain/",
		},
		"long ansi split ya29": {
			input: "ya29.abcdef\x1b[31mghijkl99",
			leak:  "ghijkl99",
		},
		"short ansi split ya29": {
			input:      "ya29.short\x1b[31mtail99",
			leak:       "tail99",
			canaryOnly: true,
		},
		"short ansi split refresh": {
			input:      "1//short\x1b[31mtail99",
			leak:       "tail99",
			canaryOnly: true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if !tc.canaryOnly {
				redacted := RedactHandoffTextWithSet(tc.input, set)
				if strings.Contains(redacted, tc.leak) {
					t.Errorf("RedactHandoffTextWithSet leaked %q: %q", tc.leak, redacted)
				}
			}
			canary, leaks := CanaryScanRendered(tc.input, set)
			if len(leaks) == 0 || strings.Contains(canary, tc.leak) {
				t.Errorf("CanaryScanRendered leaked %q (leaks=%v): %q", tc.leak, leaks, canary)
			}
		})
	}
}
