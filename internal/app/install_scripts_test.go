package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// runShellInstaller runs install.sh with a curl that always fails, so it stops
// at the download step and never leaves the test directory.
func runShellInstaller(t *testing.T, env ...string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("install.sh supports macOS and Linux")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err = os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(bin, "curl"), []byte("#!/bin/sh\nexit 60\n"), 0o755); err != nil { //nolint:gosec // the stub must be executable
		t.Fatal(err)
	}
	cmd := exec.Command(bash, "../../install.sh")
	cmd.Env = append([]string{
		"HOME=" + root,
		"PATH=" + bin + ":/usr/bin:/bin",
		"AGY_SWAP_TARGET_DIR=" + filepath.Join(root, "target"),
	}, env...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("installer succeeded without a download:\n%s", out)
	}
	return string(out)
}

func TestShellInstallerWarnsWhenCertificateChecksAreOff(t *testing.T) {
	const warning = "TLS certificate checks are off"
	if out := runShellInstaller(t); strings.Contains(out, warning) {
		t.Fatalf("default install printed the insecure warning:\n%s", out)
	}
	out := runShellInstaller(t, "AGY_SWAP_INSECURE=1")
	if !strings.Contains(out, warning) || !strings.Contains(out, "cannot detect a tampered download") {
		t.Fatalf("insecure install did not explain the risk:\n%s", out)
	}
}

func TestShellInstallerReportsMissingCABundle(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.pem")
	out := runShellInstaller(t, "AGY_SWAP_CA_BUNDLE="+missing)
	if !strings.Contains(out, "AGY_SWAP_CA_BUNDLE file was not found: "+missing) {
		t.Fatalf("missing CA bundle was ignored silently:\n%s", out)
	}
}

func TestPowerShellInstallerUsesTheCABundleItRecommends(t *testing.T) {
	raw, err := os.ReadFile("../../install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	ps := string(raw)
	for _, want := range []string{
		"$caBundle = $env:AGY_SWAP_CA_BUNDLE",
		"--proto-redir '=https'",
		"--cacert $caBundle",
		"AGY_SWAP_CA_BUNDLE file was not found",
		"AGY_SWAP_INSECURE=1 ignores AGY_SWAP_CA_BUNDLE",
		"TLS certificate checks are off",
		"cannot detect a tampered download",
	} {
		if !strings.Contains(ps, want) {
			t.Errorf("install.ps1 is missing %q", want)
		}
	}
	if strings.Contains(ps, "keeps SHA-256 check") {
		t.Error("install.ps1 presents the checksum as protection when certificate checks are off")
	}
}
