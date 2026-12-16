package hudipc

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestAccountKeyIsNonPIIAndDeterministic(t *testing.T) {
	k1 := AccountKey("  Alice.Example@Gmail.COM ")
	k2 := AccountKey("alice.example@gmail.com")
	if k1 == "" || len(k1) != 12 || !isLowerHex(k1) {
		t.Fatalf("expected 12-char lowercase hex key, got %q", k1)
	}
	if k1 != k2 {
		t.Fatalf("expected normalized case-insensitive match: %q vs %q", k1, k2)
	}
	if strings.Contains(k1, "@") || strings.Contains(k1, "alice") {
		t.Fatalf("key leaked email content: %q", k1)
	}
	if got := AccountKey("  "); got != "" {
		t.Fatalf("expected empty key for blank email, got %q", got)
	}
}

func TestClickSecretLifecycleAndHMACVerification(t *testing.T) {
	swapDir := t.TempDir()
	if _, err := LoadClickSecret(swapDir); err == nil {
		t.Fatal("LoadClickSecret must fail closed when secret is missing")
	}

	sec1, err := LoadOrCreateClickSecret(swapDir)
	if err != nil {
		t.Fatalf("LoadOrCreateClickSecret failed: %v", err)
	}
	if len(sec1) != 32 {
		t.Fatalf("expected 32-byte secret, got %d", len(sec1))
	}
	st, err := os.Stat(ClickSecretPath(swapDir))
	if err != nil {
		t.Fatalf("stat secret: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 secret permissions, got %o", st.Mode().Perm())
	}

	sec2, err := LoadOrCreateClickSecret(swapDir)
	if err != nil {
		t.Fatalf("second LoadOrCreateClickSecret failed: %v", err)
	}
	if string(sec1) != string(sec2) {
		t.Fatal("expected LoadOrCreateClickSecret to reuse existing secret")
	}

	loaded, err := LoadClickSecret(swapDir)
	if err != nil || string(loaded) != string(sec1) {
		t.Fatalf("LoadClickSecret mismatch: err=%v", err)
	}

	now := time.Unix(1760000100, 0).UTC()
	curBucket := ClickWindowBucket(now)
	key := AccountKey("backup@example.com")
	sig := SignClickToken(sec1, "switch", key, 4242, curBucket)

	if !VerifyClickToken(sec1, "switch", key, 4242, curBucket, sig, now) {
		t.Fatal("expected current-bucket signature to verify")
	}
	if !VerifyClickToken(sec1, "switch", key, 4242, curBucket, sig, now.Add(ClickWindowSeconds*time.Second)) {
		t.Fatal("expected immediately preceding bucket signature to verify")
	}
	if VerifyClickToken(sec1, "switch", key, 4242, curBucket, sig, now.Add(2*ClickWindowSeconds*time.Second)) {
		t.Fatal("expected expired (>2 buckets) signature to fail")
	}
	if VerifyClickToken(sec1, "switch", key, 4242, curBucket, sig, now.Add(-ClickWindowSeconds*time.Second)) {
		t.Fatal("expected future-bucket signature to fail")
	}
	if VerifyClickToken(sec1, "cancel", key, 4242, curBucket, sig, now) {
		t.Fatal("expected tampered action to fail")
	}
	if VerifyClickToken(sec1, "switch", AccountKey("other@example.com"), 4242, curBucket, sig, now) {
		t.Fatal("expected tampered account key to fail")
	}
	if VerifyClickToken(sec1, "switch", key, 9999, curBucket, sig, now) {
		t.Fatal("expected tampered supervisor PID to fail")
	}
}

func TestBuildAndParseClickURLValidation(t *testing.T) {
	key := AccountKey("user@example.com")
	sec := []byte("0123456789abcdef0123456789abcdef")
	bucket := int64(5866667)
	sig := SignClickToken(sec, "switch", key, 1234, bucket)

	raw := BuildClickURL("switch", key, 1234, bucket, sig)
	if strings.Contains(raw, "@") {
		t.Fatalf("click URL leaked raw email marker: %q", raw)
	}
	parsed, err := ParseClickURL(raw)
	if err != nil {
		t.Fatalf("ParseClickURL valid failed: %v", err)
	}
	if parsed.Action != "switch" || parsed.AccountKey != key || parsed.SupervisorPID != 1234 || parsed.Bucket != bucket || parsed.Signature != sig {
		t.Fatalf("unexpected parsed action: %+v", parsed)
	}

	invalid := []string{
		"",
		"http://127.0.0.1:37919/v1/swap",
		"agy-swap://exec?k=" + key + "&p=1&b=1&n=" + sig,
		"agy-swap://switch?k=user@example.com&p=1&b=1&n=" + sig,
		"agy-swap://switch?k=" + key + "&p=1&b=1&n=" + sig + "&cmd=$(rm)",
		"agy-swap://switch?k=" + key + "&p=-1&b=1&n=" + sig,
		"agy-swap://switch?k=" + key + "&p=1&b=1&n=deadbeef&extra=1",
		"agy-swap://switch/path?k=" + key + "&p=1&b=1&n=" + sig,
		"agy-swap://switch?k=" + key + "&p=1&b=1&n=" + sig + "#frag",
	}
	for _, tc := range invalid {
		if _, err := ParseClickURL(tc); err == nil {
			t.Fatalf("expected ParseClickURL to reject %q", tc)
		}
	}
}

func TestHitMapSwitchRequestAndSessionHUDStateRoundTrip(t *testing.T) {
	stateDir := t.TempDir()
	swapDir := t.TempDir()
	hm := HitMap{
		PID:          555,
		Width:        140,
		TotalRows:    2,
		RowSignature: "● Dev Pro ULTRA",
		UpdatedAtMs:  1760000000123,
		Targets: []HitTarget{
			{Kind: "account", AccountKey: AccountKey("dev@example.com"), Alias: "Dev Pro", Status: "ready", RowFromBottom: 0, StartCol: 1, EndCol: 26},
		},
	}
	if err := WriteHitMap(stateDir, hm); err != nil {
		t.Fatalf("WriteHitMap: %v", err)
	}
	gotHM, ok := ReadHitMap(stateDir, 555)
	if !ok || len(gotHM.Targets) != 1 || gotHM.Targets[0].EndCol != 26 {
		t.Fatalf("ReadHitMap mismatch: ok=%v got=%+v", ok, gotHM)
	}

	req := SwitchRequest{
		RequestID:   "req-1",
		Action:      "switch",
		AccountKey:  AccountKey("dev@example.com"),
		TargetEmail: "dev@example.com",
		Source:      "osc8",
		RequestedAt: "2026-12-07T11:00:00Z",
	}
	if err := WriteSwitchRequest(swapDir, 555, req); err != nil {
		t.Fatalf("WriteSwitchRequest: %v", err)
	}
	gotReq, ok := ReadSwitchRequest(swapDir, 555)
	if !ok || gotReq.TargetEmail != "dev@example.com" || gotReq.Action != "switch" {
		t.Fatalf("ReadSwitchRequest mismatch: ok=%v got=%+v", ok, gotReq)
	}
	RemoveSwitchRequest(swapDir, 555)
	if _, remOK := ReadSwitchRequest(swapDir, 555); remOK {
		t.Fatal("expected SwitchRequest to be removed")
	}

	if err := os.MkdirAll(filepath.Join(swapDir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(swapDir, "sessions", "555.json"), []byte(`{"pid":555,"state":"blocked","wait_reason":"dwell_wait","pending_switch_alias":"Dev Pro"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, ok := ReadSessionHUDState(swapDir, 555)
	if !ok || st.WaitReason != "dwell_wait" || st.PendingSwitchAlias != "Dev Pro" {
		t.Fatalf("ReadSessionHUDState mismatch: ok=%v st=%+v", ok, st)
	}

	now := time.Date(2026, 12, 7, 11, 0, 5, 0, time.UTC)
	if err := WriteLastDiskSwitch(swapDir, LastDiskSwitch{
		AccountKey: AccountKey("dev@example.com"),
		Alias:      "Dev Pro",
		SwitchedAt: now.Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("WriteLastDiskSwitch: %v", err)
	}
	if got, ok := ReadLastDiskSwitch(swapDir, now.Add(4*time.Second), 8*time.Second); !ok || got.Alias != "Dev Pro" {
		t.Fatalf("expected fresh LastDiskSwitch, ok=%v got=%+v", ok, got)
	}
	if _, ok := ReadLastDiskSwitch(swapDir, now.Add(10*time.Second), 8*time.Second); ok {
		t.Fatal("expected expired LastDiskSwitch to return false")
	}
}

func TestResolveHUDStateDirRejectsSymlinkFallbackHijack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink/0700 tmpdir check on unix")
	}
	base := t.TempDir()
	victimDir := filepath.Join(base, "victim")
	if err := os.MkdirAll(victimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hijacked := filepath.Join(base, "agy-statusline-hijack")
	if err := os.Symlink(victimDir, hijacked); err != nil {
		t.Fatal(err)
	}
	resolved := ensurePrivateHUDStateDir(hijacked)
	if resolved == hijacked {
		t.Fatalf("ensurePrivateHUDStateDir accepted symlink path %q", resolved)
	}
	if resolved != "" {
		defer func() { _ = os.RemoveAll(resolved) }()
		info, err := os.Lstat(resolved)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o700 {
			t.Fatalf("fallback dir not private 0700 directory: info=%v err=%v", info, err)
		}
	}
	// Normal private creation works and enforces 0700.
	cleanDir := filepath.Join(base, "agy-statusline-clean")
	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cleanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := ensurePrivateHUDStateDir(cleanDir); got != cleanDir {
		t.Fatalf("expected cleanDir %q, got %q", cleanDir, got)
	}
	info, _ := os.Stat(cleanDir)
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("expected cleanDir chmod 0700, got %o", info.Mode().Perm())
	}
}
