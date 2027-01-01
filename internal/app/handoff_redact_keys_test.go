package app

import (
	"strings"
	"testing"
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
