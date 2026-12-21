//go:build !windows

package app

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestGeminiSecurityArgsUpdateInPlace(t *testing.T) {
	setLine := geminiSecurityInteractiveLine("set", "stub-token")
	if !strings.HasPrefix(setLine, "add-generic-password -U -a antigravity -s gemini -X ") || strings.Contains(setLine, "-A") || strings.Contains(setLine, "stub-token") {
		t.Fatalf("set line = %q (must use -U -X <hex> without -A or plaintext token)", setLine)
	}
	createLine := geminiSecurityInteractiveLine("create", "stub-token")
	if !strings.HasPrefix(createLine, "add-generic-password -a antigravity -s gemini -X ") || !strings.HasSuffix(strings.TrimSpace(createLine), "-T /usr/bin/security") || strings.Contains(createLine, "-A") || strings.Contains(createLine, "stub-token") {
		t.Fatalf("create line = %q", createLine)
	}
	if got := strings.Join(geminiSecurityArgs("set", "stub-token"), " "); got != "-i" {
		t.Fatalf("set args = %q, want -i", got)
	}
	if got := strings.Join(geminiSecurityArgs("exists", ""), " "); got != "find-generic-password -a antigravity -s gemini" {
		t.Fatalf("exists args = %q (it must not read the secret)", got)
	}
	if strings.Contains(setLine, "delete-generic-password") {
		t.Fatal("set rewrites the item by deleting it first")
	}
	if got := strings.Join(geminiSecurityArgs("get", ""), " "); got != "find-generic-password -a antigravity -s gemini -w" {
		t.Fatalf("get args = %q", got)
	}
	if got := strings.Join(geminiSecurityArgs("delete", ""), " "); got != "delete-generic-password -a antigravity -s gemini" {
		t.Fatalf("delete args = %q", got)
	}
}

func TestPlatformCredentialSecurityStubFailure(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("gemini session credential uses /usr/bin/security on darwin")
	}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "args")
	stub := filepath.Join(dir, "security")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> " + shellQuote(logPath) + "\nif [ \"$1\" = \"-i\" ]; then\n  IFS= read -r line || true\n  printf 'stdin:%s\\n' \"$line\" >> " + shellQuote(logPath) + "\nfi\nprintf '\\n' >> " + shellQuote(logPath) + "\n" +
		"if [ \"$1\" = find-generic-password ]; then exit 44; fi\nexit 1\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	previous := securityBinary
	securityBinary = stub
	t.Cleanup(func() { securityBinary = previous })

	if platformCredentialSet(context.Background(), "stub-token") {
		t.Fatal("set reported success")
	}
	if got := platformCredentialGet(context.Background()); got != "" {
		t.Fatalf("get returned %q", got)
	}
	if platformCredentialDelete(context.Background()) {
		t.Fatal("delete reported success")
	}
	if platformCredentialSet(context.Background(), "") {
		t.Fatal("empty token was sent to security")
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	rawCalls := strings.Split(strings.TrimRight(string(data), "\n"), "\n\n")
	calls := make([]string, 0, len(rawCalls))
	for _, call := range rawCalls {
		if call != "" {
			calls = append(calls, call)
		}
	}
	// The failing stub reports the item missing, so set tries to create it.
	if len(calls) != 4 {
		t.Fatalf("security invocations = %d, want 4\n%s", len(calls), data)
	}
	if calls[0] != "find-generic-password\n-a\nantigravity\n-s\ngemini" {
		t.Fatalf("exists invocation =\n%s", calls[0])
	}
	wantCreate := "-i\nstdin:" + strings.TrimSpace(geminiSecurityInteractiveLine("create", "stub-token"))
	if calls[1] != wantCreate {
		t.Fatalf("create invocation =\n%s\nwant:\n%s", calls[1], wantCreate)
	}
	if calls[2] != "find-generic-password\n-a\nantigravity\n-s\ngemini\n-w" {
		t.Fatalf("get invocation =\n%s", calls[2])
	}
	if calls[3] != "delete-generic-password\n-a\nantigravity\n-s\ngemini" {
		t.Fatalf("delete invocation =\n%s", calls[3])
	}
}

// securityStub replaces /usr/bin/security with a script that logs its
// arguments and answers find-generic-password with findStatus.
func securityStub(t *testing.T, findStatus int) func() []string {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "args")
	stub := filepath.Join(dir, "security")
	script := "#!/bin/sh\n{\n  printf '%s ' \"$@\"\n  if [ \"$1\" = \"-i\" ]; then\n    IFS= read -r line || true\n    printf 'stdin:%s' \"$line\"\n  fi\n  printf '\\n'\n} >> " + shellQuote(logPath) +
		"\nif [ \"$1\" = find-generic-password ]; then exit " + strconv.Itoa(findStatus) + "; fi\nexit 0\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	previous := securityBinary
	securityBinary = stub
	t.Cleanup(func() { securityBinary = previous })
	return func() []string {
		data, _ := os.ReadFile(logPath)
		var calls []string
		for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
			calls = append(calls, strings.TrimSpace(line))
		}
		return calls
	}
}

func TestSwitchUpdatesAnExistingSessionItemWithoutTouchingItsAccess(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("gemini session credential uses /usr/bin/security on darwin")
	}
	calls := securityStub(t, 0)
	if !platformCredentialSet(context.Background(), "stub-token") {
		t.Fatal("set reported failure")
	}
	got := calls()
	want := []string{
		"find-generic-password -a antigravity -s gemini",
		"-i stdin:" + strings.TrimSpace(geminiSecurityInteractiveLine("set", "stub-token")),
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("security calls = %q, want %q", got, want)
	}
}

func TestSwitchStopsOnSessionLookupFailure(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires the macOS security stub")
	}
	calls := securityStub(t, 1)
	if platformCredentialSet(context.Background(), "stub-token") {
		t.Fatal("unexpected success after lookup failure")
	}
	if got := calls(); len(got) != 1 || got[0] != "find-generic-password -a antigravity -s gemini" {
		t.Fatalf("unexpected calls after lookup failure: %q", got)
	}
}

func TestSwitchCreatesAMissingSessionItemRestrictedToSecurityBinary(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("gemini session credential uses /usr/bin/security on darwin")
	}
	calls := securityStub(t, 44) // security's "item not found"
	if !platformCredentialSet(context.Background(), "stub-token") {
		t.Fatal("set reported failure")
	}
	got := calls()
	want := []string{
		"find-generic-password -a antigravity -s gemini",
		"-i stdin:" + strings.TrimSpace(geminiSecurityInteractiveLine("create", "stub-token")),
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("security calls = %q, want %q", got, want)
	}
}

func shellQuote(path string) string {
	return "'" + strings.ReplaceAll(path, "'", "'\\''") + "'"
}
