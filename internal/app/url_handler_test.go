package app

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

func TestOpenURLValidationAndDispatch(t *testing.T) {
	origNow := autoSwapNow
	origAlive := sessionProcessAliveFunc
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	autoSwapNow = func() time.Time { return now }
	t.Cleanup(func() {
		autoSwapNow = origNow
		sessionProcessAliveFunc = origAlive
	})

	t.Setenv("AGY_SWAP_CLICK_DEBUG", "1")
	a, stdout, stderr := newPhaseTestApp(t)
	accs := NewAccounts()
	accA := seedFamilyQuotaAccount("alpha@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 90, now)
	accA["name"] = "Alpha"
	accB := seedFamilyQuotaAccount("beta@example.invalid", "g1-pro-tier", "Google AI Pro", 95, 95, now)
	accB["name"] = "Beta"
	accs.Set("alpha@example.invalid", accA)
	accs.Set("beta@example.invalid", accB)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	if !a.credentials.ApplyWithoutReload(context.Background(), getString(accA, "token_data"), "alpha@example.invalid") {
		t.Fatal("failed to seed initial credentials")
	}

	sec, err := hudipc.LoadOrCreateClickSecret(a.paths.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	keyB := hudipc.AccountKey("beta@example.invalid")
	bucket := hudipc.ClickWindowBucket(now)

	// 1. Live supervised PID -> writes SwitchRequest without overwriting disk credentials directly.
	supPID := 55111
	sessionProcessAliveFunc = func(pid int) bool { return pid == supPID }
	if err := WriteSessionStateFile(a.paths, SessionStateRecord{
		PID:                  supPID,
		Account:              "alpha@example.invalid",
		State:                "active",
		SupportsManualSwitch: true,
	}); err != nil {
		t.Fatal(err)
	}

	sigValid := hudipc.SignClickToken(sec, "switch", keyB, supPID, bucket)
	validURI := hudipc.BuildClickURL("switch", keyB, supPID, bucket, sigValid)
	stdout.Reset()
	stderr.Reset()
	code := a.Run(context.Background(), []string{"_open-url", "--json", validURI})
	if code != 0 {
		t.Fatalf("_open-url supervised valid exit=%d, stderr=%q", code, stderr.String())
	}
	req, ok := hudipc.ReadSwitchRequest(a.paths.ConfigDir, supPID)
	if !ok || req.Action != "switch" || req.AccountKey != keyB || req.Source != "osc8" {
		t.Fatalf("expected SwitchRequest on disk for %d, got ok=%v req=%+v", supPID, ok, req)
	}
	if got := a.credentials.StoredActiveEmail(); got != "alpha@example.invalid" {
		t.Fatalf("supervised _open-url must let supervisor swap, disk active=%q", got)
	}

	// Cancel URI dispatches Action="cancel".
	hudipc.RemoveSwitchRequest(a.paths.ConfigDir, supPID)
	sigCancel := hudipc.SignClickToken(sec, "cancel", keyB, supPID, bucket)
	cancelURI := hudipc.BuildClickURL("cancel", keyB, supPID, bucket, sigCancel)
	if cancelCode := a.Run(context.Background(), []string{"_open-url", cancelURI}); cancelCode != 0 {
		t.Fatalf("_open-url cancel exit=%d, stderr=%q", cancelCode, stderr.String())
	}
	reqCancel, ok := hudipc.ReadSwitchRequest(a.paths.ConfigDir, supPID)
	if !ok || reqCancel.Action != "cancel" || reqCancel.AccountKey != keyB {
		t.Fatalf("expected cancel SwitchRequest, got ok=%v req=%+v", ok, reqCancel)
	}

	// 2. Dead or missing supervisor (pid=0 or dead pid) -> unsupervised disk switch + LastDiskSwitch marker.
	sessionProcessAliveFunc = func(int) bool { return false }
	sigDisk := hudipc.SignClickToken(sec, "switch", keyB, 0, bucket)
	diskURI := hudipc.BuildClickURL("switch", keyB, 0, bucket, sigDisk)
	stdout.Reset()
	stderr.Reset()
	if diskCode := a.Run(context.Background(), []string{"_open-url", "--json", diskURI}); diskCode != 0 {
		t.Fatalf("_open-url unsupervised disk switch exit=%d, stderr=%q", diskCode, stderr.String())
	}
	if got := a.credentials.StoredActiveEmail(); got != "beta@example.invalid" {
		t.Fatalf("expected active disk account beta@example.invalid, got %q", got)
	}
	marker, mOK := hudipc.ReadLastDiskSwitch(a.paths.ConfigDir, now, 10*time.Second)
	if !mOK || marker.AccountKey != keyB || marker.Alias != "Beta" {
		t.Fatalf("expected LastDiskSwitch marker, got ok=%v marker=%+v", mOK, marker)
	}

	// 3. Reject invalid/tampered/expired/injection URIs and unknown keys.
	badSigURI := hudipc.BuildClickURL("switch", keyB, 0, bucket, strings.Repeat("a", 64))
	expiredBucket := hudipc.ClickWindowBucket(now.Add(-20 * time.Minute))
	expiredURI := hudipc.BuildClickURL("switch", keyB, 0, expiredBucket, hudipc.SignClickToken(sec, "switch", keyB, 0, expiredBucket))
	unknownKey := strings.Repeat("f", 12)
	unknownURI := hudipc.BuildClickURL("switch", unknownKey, 0, bucket, hudipc.SignClickToken(sec, "switch", unknownKey, 0, bucket))
	invalidCases := []string{
		"https://evil.example/switch?k=" + keyB + "&sig=abc",
		"agy-swap://exec?k=" + keyB + "&sig=" + sigDisk,
		"agy-swap://switch?k=" + keyB + ";rm%20-rf&sig=" + sigDisk,
		badSigURI,
		expiredURI,
		unknownURI,
	}
	for _, raw := range invalidCases {
		stderr.Reset()
		if badCode := a.Run(context.Background(), []string{"_open-url", raw}); badCode == 0 {
			t.Fatalf("expected non-zero exit for invalid URI %q", raw)
		}
	}

	// Verify legacy supervisor without SupportsManualSwitch falls back to disk switch cleanly (no SIGUSR1 risk).
	legacyPID := 55222
	sessionProcessAliveFunc = func(pid int) bool { return pid == legacyPID }
	if err := WriteSessionStateFile(a.paths, SessionStateRecord{
		PID:     legacyPID,
		Account: "alpha@example.invalid",
		State:   "active",
	}); err != nil {
		t.Fatal(err)
	}
	if !a.credentials.ApplyWithoutReload(context.Background(), getString(accA, "token_data"), "alpha@example.invalid") {
		t.Fatal("failed to reset initial credentials to alpha")
	}
	sigLegacy := hudipc.SignClickToken(sec, "switch", keyB, legacyPID, bucket)
	legacyURI := hudipc.BuildClickURL("switch", keyB, legacyPID, bucket, sigLegacy)
	stdout.Reset()
	stderr.Reset()
	if codeLegacy := a.Run(context.Background(), []string{"_open-url", "--json", legacyURI}); codeLegacy != 0 {
		t.Fatalf("_open-url legacy supervisor fallback exit=%d, stderr=%q", codeLegacy, stderr.String())
	}
	if _, exists := hudipc.ReadSwitchRequest(a.paths.ConfigDir, legacyPID); exists {
		t.Fatalf("legacy supervisor without SupportsManualSwitch must NOT receive SwitchRequest / SIGUSR1")
	}
	if got := a.credentials.StoredActiveEmail(); got != "beta@example.invalid" {
		t.Fatalf("expected legacy supervisor fallback to switch disk credentials to beta@example.invalid, got %q", got)
	}

	// Verify active credentials did not change to anything bogus.
	var parsed map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		t.Fatalf("expected valid JSON from prior supervised/disk call, got %q: %v", stdout.String(), err)
	}

	urlEvents, readErr := hudipc.ReadClickDebugEvents(a.paths.ConfigDir, hudipc.ClickDebugFilter{Component: "url", Limit: 50})
	if readErr != nil {
		t.Fatalf("ReadClickDebugEvents: %v", readErr)
	}
	seenURL := make(map[string]hudipc.ClickDebugEvent)
	for _, ev := range urlEvents {
		seenURL[ev.Event] = ev
		if _, hasRawEmail := ev.Data["target_email"]; hasRawEmail {
			t.Fatalf("click-debug event must not expose raw target_email: %+v", ev.Data)
		}
		if _, hasRawSessAcct := ev.Data["session_account"]; hasRawSessAcct {
			t.Fatalf("click-debug event must not expose raw session_account: %+v", ev.Data)
		}
		if ev.Event == "supervisor_check" && ev.Reason == "legacy_supervisor_no_manual_switch" {
			seenURL["legacy_check"] = ev
		}
		if rawURL, hasURL := ev.Data["url_redacted"].(string); hasURL {
			if strings.Contains(rawURL, sigValid) || strings.Contains(rawURL, sigDisk) || strings.Contains(rawURL, sigLegacy) {
				t.Fatalf("click-debug url_redacted leaked raw HMAC signature: %q", rawURL)
			}
		}
	}
	for _, want := range []string{
		"invoked",
		"supervisor_check",
		"legacy_check",
		"dispatch_switch_supervised",
		"dispatch_cancel",
		"dispatch_switch_disk",
		"verify_failed",
		"parse_failed",
	} {
		if _, ok := seenURL[want]; !ok {
			t.Fatalf("missing expected url click-debug event %q in %+v", want, urlEvents)
		}
	}
}

func TestClickHandlerStatusAndIsolatedLifecycle(t *testing.T) {
	t.Setenv("AGY_SWAP_CLICK_DEBUG", "1")
	a, stdout, stderr := newPhaseTestApp(t)
	handlerDir := t.TempDir()
	t.Setenv("AGY_SWAP_HANDLER_APP_DIR", handlerDir)
	t.Setenv("AGY_SWAP_SKIP_LSREGISTER", "1")

	stdout.Reset()
	stderr.Reset()
	code := a.Run(context.Background(), []string{"click-handler", "status", "--json"})
	if code != 0 {
		t.Fatalf("click-handler status failed: code=%d stderr=%q", code, stderr.String())
	}
	var statusResp struct {
		OK   bool             `json:"ok"`
		Data ClickHandlerInfo `json:"data"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &statusResp); err != nil {
		t.Fatalf("decode status JSON: %v (%q)", err, stdout.String())
	}
	if !statusResp.OK || !statusResp.Data.Supported || statusResp.Data.Installed {
		t.Fatalf("unexpected initial click-handler status: %+v", statusResp)
	}

	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		fakeBin := filepath.Join(t.TempDir(), "agy-swap")
		if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		info, err := InstallClickHandlerForBinary(fakeBin)
		if err != nil {
			t.Fatalf("InstallClickHandlerForBinary failed: %v", err)
		}
		if !info.Installed || info.Path == "" {
			t.Fatalf("expected installed handler info, got %+v", info)
		}
		inspected := InspectClickHandler()
		if !inspected.Installed {
			t.Fatalf("InspectClickHandler should report installed after install, got %+v", inspected)
		}
		switch runtime.GOOS {
		case "linux":
			rawDesktop, readErr := os.ReadFile(inspected.Path)
			if readErr != nil || !strings.Contains(string(rawDesktop), fakeBin) {
				t.Fatalf("expected .desktop referencing %s, got err=%v content=%q", fakeBin, readErr, string(rawDesktop))
			}
		case "darwin":
			plistRaw, readErr := os.ReadFile(filepath.Join(inspected.Path, "Contents", "Info.plist"))
			if readErr != nil || !strings.Contains(string(plistRaw), "LSBackgroundOnly") {
				t.Fatalf("expected macOS Info.plist with LSBackgroundOnly, got err=%v", readErr)
			}
		}

		if unErr := UninstallClickHandler(); unErr != nil {
			t.Fatalf("UninstallClickHandler failed: %v", unErr)
		}
		if after := InspectClickHandler(); after.Installed {
			t.Fatalf("expected handler uninstalled after UninstallClickHandler, got %+v", after)
		}
	}
	_ = strconv.Itoa(0)
}

func TestDarwinHandlerInfoPlistVariants(t *testing.T) {
	cocoa := darwinHandlerInfoPlistForExecutable("AgySwapHandler")
	if !strings.Contains(cocoa, "<key>CFBundleExecutable</key>\n\t<string>AgySwapHandler</string>") {
		t.Fatalf("expected Cocoa Info.plist CFBundleExecutable=AgySwapHandler, got:\n%s", cocoa)
	}
	osa := darwinHandlerInfoPlistForExecutable("applet")
	if !strings.Contains(osa, "<key>CFBundleExecutable</key>\n\t<string>applet</string>") {
		t.Fatalf("expected osacompile Info.plist CFBundleExecutable=applet, got:\n%s", osa)
	}
	for _, plist := range []string{cocoa, osa} {
		for _, want := range []string{"<string>agy-swap</string>", "<key>LSBackgroundOnly</key>", "<key>LSUIElement</key>"} {
			if !strings.Contains(plist, want) {
				t.Fatalf("missing %q in darwin Info.plist:\n%s", want, plist)
			}
		}
	}
}

func TestResolveStableBrewOrSymlinkExecutablePath(t *testing.T) {
	// macOS can expose the temporary directory through the /var symlink.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cellarBinDir := filepath.Join(root, "Cellar", "agy-swap", "3.1.0", "bin")
	brewBinDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(cellarBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(brewBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realSwap := filepath.Join(cellarBinDir, "agy-swap")
	if err := os.WriteFile(realSwap, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	stableSwap := filepath.Join(brewBinDir, "agy-swap")
	if err := os.Symlink(realSwap, stableSwap); err != nil {
		t.Fatal(err)
	}
	stableStatusline := filepath.Join(brewBinDir, "agy-statusline")
	if err := os.Symlink("agy-swap", stableStatusline); err != nil {
		t.Fatal(err)
	}

	if got := resolveStableBinaryFromExe(stableStatusline); got != stableSwap {
		t.Fatalf("resolveStableBinaryFromExe(%q) = %q, want %q", stableStatusline, got, stableSwap)
	}
	if got := resolveStableBinaryFromExe(realSwap); got != stableSwap {
		t.Fatalf("resolveStableBinaryFromExe(%q) = %q, want %q", realSwap, got, stableSwap)
	}
}
