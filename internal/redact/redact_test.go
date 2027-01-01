package redact

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestScrubSecretsCorpus(t *testing.T) {
	body := "MIIEowIBAAKCAQEAxyz1234567890abcdefABCDEF\nqrstuvwxyz0123456789+/ABCDEFghijkl==\n"
	long := strings.Repeat("Zz9", 12)
	basicTok := base64.StdEncoding.EncodeToString([]byte("alice:secretpass1"))

	cases := map[string]struct {
		input string
		leak  string
		keep  string
	}{
		"complete pem": {
			input: "-----BEGIN RSA PRIVATE KEY-----\n" + body + "-----END RSA PRIVATE KEY-----\n$ ls",
			leak:  "MIIEowIB",
			keep:  "$ ls",
		},
		"truncated encrypted pem": {
			input: "-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0123456789ABCDEF\n\n" + body,
			leak:  "0123456789ABCDEF",
		},
		"lone end pem": {
			input: "Proc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0123456789ABCDEF\n\n" + body + "-----END RSA PRIVATE KEY-----\n$ ls",
			leak:  "MIIEowIB",
			keep:  "$ ls",
		},
		"lone end preserves prose": {
			input: "note from earlier turn\n" + body + "-----END RSA PRIVATE KEY-----\n$ ls",
			leak:  "MIIEowIB",
			keep:  "note from earlier turn",
		},
		"pgp block": {
			input: "-----BEGIN PGP PRIVATE KEY BLOCK-----\n" + body + "-----END PGP PRIVATE KEY BLOCK-----\n$ ls",
			leak:  "MIIEowIB",
			keep:  "$ ls",
		},
		"pgp lone end with crc and headers": {
			input: "Version: GnuPG v2\nComment: local key\n\n" + body + "=Qj1A\n-----END PGP PRIVATE KEY BLOCK-----\n$ ls",
			leak:  "=Qj1A",
			keep:  "$ ls",
		},
		"pgp truncated with crc": {
			input: "-----BEGIN PGP PRIVATE KEY BLOCK-----\nVersion: GnuPG v2\n\n" + body + "=Qj1A\nKeep this next line.",
			leak:  "=Qj1A",
			keep:  "Keep this next line.",
		},
		"indented lone end": {
			input: "note from turn\n  MIIEowIBAAKCAQEAxyz1234567890abcdefABCDEF\n  =Qj1A\n  -----END PGP PRIVATE KEY BLOCK-----\n$ ls",
			leak:  "MIIEowIB",
			keep:  "note from turn",
		},
		"auth short header": {
			input: "Auth: Bearer " + long,
			leak:  "Zz9",
		},
		"bare bearer": {
			input: "Bearer eyJ" + long,
			leak:  "Zz9",
		},
		"bare basic": {
			input: "Basic " + basicTok,
			leak:  basicTok,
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
		"signed url credential": {
			input: "https://storage.googleapis.com/b/o?X-Goog-Credential=" + long + "&ok=1",
			leak:  "Zz9",
			keep:  "&ok=1",
		},
		"keyring": {
			input: "go-keyring-base64:" + long,
			leak:  "Zz9",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			out, matched := ScrubSecrets(tc.input)
			if len(matched) == 0 {
				t.Fatalf("expected secret match for %q", tc.input)
			}
			if strings.Contains(out, tc.leak) {
				t.Fatalf("output leaked %q: %q", tc.leak, out)
			}
			if tc.keep != "" && !strings.Contains(out, tc.keep) {
				t.Fatalf("output dropped %q: %q", tc.keep, out)
			}
			again, matched2 := ScrubSecrets(out)
			if len(matched2) != 0 || again != out {
				t.Fatalf("not idempotent: matched2=%v again=%q out=%q", matched2, again, out)
			}
		})
	}

	prose := "Basic authentication is enabled. Bearer token flow uses standard HTTP headers. Bearer authorization works too."
	if out, matched := ScrubSecrets(prose); len(matched) != 0 || out != prose {
		t.Fatalf("false positive on prose: matched=%v out=%q", matched, out)
	}
	if out := ScrubText("contact alice@example.com"); strings.Contains(out, "alice@") || !strings.Contains(out, "[redacted-email]") {
		t.Fatalf("ScrubText did not redact email: %q", out)
	}
	for name, in := range map[string]string{
		"zero-width split email": "alice\u200b@gmail.com",
		"ansi split email":       "alice\x1b[31m@gmail.com",
	} {
		if out := ScrubText(in); strings.Contains(out, "alice") || !strings.Contains(out, "[redacted-email]") {
			t.Fatalf("ScrubText(%s) leaked email: %q", name, out)
		}
	}
}
