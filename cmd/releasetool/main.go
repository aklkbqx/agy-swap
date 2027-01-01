package main

import (
	"bufio"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "releasetool:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: releasetool <checksums|sign-checksums|verify-signature|verify-version|verify-assets|verify-metadata|verify-source|verify-builds|verify-live|verify-published|release-notes|bump> [args]")
	}
	switch args[0] {
	case "bump":
		if len(args) < 2 || len(args) > 3 {
			return errors.New("usage: releasetool bump <patch|minor|major|VERSION> [ROOT]")
		}
		root := "."
		if len(args) == 3 {
			root = args[2]
		}
		return bumpVersion(args[1], root)
	case "checksums":
		if len(args) != 2 {
			return errors.New("usage: releasetool checksums DIST_DIR")
		}
		return writeChecksums(args[1], filepath.Join(args[1], "checksums.txt"))
	case "sign-checksums":
		if len(args) != 4 {
			return errors.New("usage: releasetool sign-checksums CHECKSUMS_FILE KEY_FILE SIG_FILE")
		}
		return signChecksums(args[1], args[2], args[3])
	case "verify-signature":
		if len(args) != 4 {
			return errors.New("usage: releasetool verify-signature CHECKSUMS_FILE SIG_FILE PUBKEY")
		}
		return verifySignatureCmd(args[1], args[2], args[3])
	case "verify-version":
		if len(args) != 3 {
			return errors.New("usage: releasetool verify-version VERSION INSTALLER")
		}
		return verifyVersion(args[1], args[2])
	case "verify-metadata":
		if len(args) != 3 {
			return errors.New("usage: releasetool verify-metadata VERSION ROOT")
		}
		return verifyMetadata(args[1], args[2])
	case "verify-assets":
		if len(args) != 3 {
			return errors.New("usage: releasetool verify-assets VERSION DIST_DIR")
		}
		return verifyAssets(args[1], args[2])
	case "verify-source":
		if len(args) != 3 {
			return errors.New("usage: releasetool verify-source VERSION ROOT")
		}
		return verifySource(args[1], args[2], runtime.Version())
	case "release-notes":
		if len(args) != 3 {
			return errors.New("usage: releasetool release-notes VERSION CHANGELOG")
		}
		notes, err := releaseNotes(args[1], args[2])
		if err != nil {
			return err
		}
		_, err = fmt.Print(notes)
		return err
	case "verify-live":
		if len(args) != 4 {
			return errors.New("usage: releasetool verify-live VERSION DIST_DIR BASE_URL")
		}
		return verifyLive(args[1], args[2], args[3], liveClient())
	case "verify-published":
		if len(args) != 2 {
			return errors.New("usage: releasetool verify-published VERSION")
		}
		return verifyPublished(args[1], publishedReleases, liveClient())
	case "verify-builds":
		if len(args) != 4 {
			return errors.New("usage: releasetool verify-builds VERSION DIST_DIR ROOT")
		}
		module, floor, err := readModuleFloor(args[3])
		if err != nil {
			return err
		}
		return verifyBuilds(args[1], args[2], module, floor)
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func verifyAssets(version, dir string) error {
	allowed := map[string]bool{
		"checksums.txt":     true,
		"checksums.txt.sig": true,
	}
	for _, target := range releaseTargets {
		allowed["agy-swap_v"+version+"_"+target] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !allowed[entry.Name()] || !entry.Type().IsRegular() {
			return fmt.Errorf("unexpected release entry: %s", entry.Name())
		}
	}
	checksums, err := readChecksums(filepath.Join(dir, "checksums.txt"))
	if err != nil {
		return err
	}
	if len(checksums) != len(releaseTargets) {
		return errors.New("release checksums must contain exactly the six expected assets")
	}
	for _, target := range releaseTargets {
		name := "agy-swap_v" + version + "_" + target
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			return fmt.Errorf("release asset missing: %s", name)
		}
		if _, ok := checksums[name]; !ok {
			return fmt.Errorf("release checksum missing: %s", name)
		}
		file, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		digest := sha256.New()
		_, copyErr := io.Copy(digest, file)
		closeErr := file.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if !strings.EqualFold(hex.EncodeToString(digest.Sum(nil)), checksums[name]) {
			return fmt.Errorf("release checksum mismatch: %s", name)
		}
	}
	if pub := strings.TrimSpace(os.Getenv("AGY_SWAP_RELEASE_PUBKEY")); pub != "" {
		sigPath := filepath.Join(dir, "checksums.txt.sig")
		if err := verifySignatureCmd(filepath.Join(dir, "checksums.txt"), sigPath, pub); err != nil {
			return err
		}
	}
	return nil
}

func parseEd25519PrivateKey(raw []byte) (ed25519.PrivateKey, error) {
	trimmed := strings.TrimSpace(string(raw))
	if block, _ := pem.Decode(raw); block != nil {
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse PKCS8 signing key: %w", err)
		}
		priv, ok := key.(ed25519.PrivateKey)
		if !ok {
			return nil, errors.New("signing key is not Ed25519")
		}
		return priv, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		return nil, fmt.Errorf("decode signing key: %w", err)
	}
	switch len(decoded) {
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(decoded), nil
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(decoded), nil
	default:
		return nil, fmt.Errorf("invalid Ed25519 private key length %d", len(decoded))
	}
}

func parseEd25519PublicKey(spec string) (ed25519.PublicKey, error) {
	rawSpec := strings.TrimSpace(spec)
	if data, err := os.ReadFile(rawSpec); err == nil {
		if block, _ := pem.Decode(data); block != nil {
			key, parseErr := x509.ParsePKIXPublicKey(block.Bytes)
			if parseErr != nil {
				return nil, fmt.Errorf("parse PKIX public key: %w", parseErr)
			}
			pub, ok := key.(ed25519.PublicKey)
			if !ok {
				return nil, errors.New("public key is not Ed25519")
			}
			return pub, nil
		}
		rawSpec = strings.TrimSpace(string(data))
	}
	decoded, err := base64.StdEncoding.DecodeString(rawSpec)
	if err != nil || len(decoded) != ed25519.PublicKeySize {
		return nil, errors.New("invalid Ed25519 public key")
	}
	return ed25519.PublicKey(decoded), nil
}

func signChecksums(checksumsPath, keyPath, sigPath string) error {
	manifest, err := os.ReadFile(checksumsPath)
	if err != nil {
		return err
	}
	keyBytes, err := os.ReadFile(keyPath)
	if err != nil {
		return err
	}
	priv, err := parseEd25519PrivateKey(keyBytes)
	if err != nil {
		return err
	}
	sig := ed25519.Sign(priv, manifest)
	encoded := base64.StdEncoding.EncodeToString(sig) + "\n"
	return os.WriteFile(sigPath, []byte(encoded), 0o644)
}

func verifySignatureCmd(checksumsPath, sigPath, pubSpec string) error {
	manifest, err := os.ReadFile(checksumsPath)
	if err != nil {
		return err
	}
	sigRaw, err := os.ReadFile(sigPath)
	if err != nil {
		return err
	}
	pub, err := parseEd25519PublicKey(pubSpec)
	if err != nil {
		return err
	}
	var sig []byte
	if len(sigRaw) == ed25519.SignatureSize {
		sig = sigRaw
	} else {
		decoded, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigRaw)))
		if decErr != nil || len(decoded) != ed25519.SignatureSize {
			return errors.New("invalid checksums signature encoding")
		}
		sig = decoded
	}
	if !ed25519.Verify(pub, manifest, sig) {
		return errors.New("checksums signature verification failed")
	}
	return nil
}

func writeChecksums(dir, output string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == filepath.Base(output) || !strings.HasPrefix(entry.Name(), "agy-swap_v") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	if len(names) == 0 {
		return errors.New("no release assets found")
	}
	var result strings.Builder
	for _, name := range names {
		file, openErr := os.Open(filepath.Join(dir, name))
		if openErr != nil {
			return openErr
		}
		digest := sha256.New()
		_, copyErr := io.Copy(digest, file)
		closeErr := file.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		fmt.Fprintf(&result, "%s  %s\n", hex.EncodeToString(digest.Sum(nil)), name)
	}
	return os.WriteFile(output, []byte(result.String()), 0o644)
}

func readChecksums(path string) (map[string]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	return parseChecksums(file)
}

func parseChecksums(r io.Reader) (map[string]string, error) {
	checksums := map[string]string{}
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 || len(fields[0]) != sha256.Size*2 {
			return nil, fmt.Errorf("invalid checksum line %q", scanner.Text())
		}
		if _, err := hex.DecodeString(fields[0]); err != nil {
			return nil, fmt.Errorf("invalid checksum digest: %w", err)
		}
		name := strings.TrimPrefix(fields[1], "*")
		if _, exists := checksums[name]; exists {
			return nil, fmt.Errorf("duplicate checksum: %s", name)
		}
		checksums[name] = strings.ToLower(fields[0])
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(checksums) == 0 {
		return nil, errors.New("empty checksum manifest")
	}
	return checksums, nil
}

func verifyVersion(version, installerPath string) error {
	installer, err := os.ReadFile(installerPath)
	if err != nil {
		return err
	}
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	if installerHasVersion(string(installer), version) {
		return nil
	}
	return fmt.Errorf("%s does not contain the expected installer version %s", installerPath, version)
}

// installerHasVersion reports whether a shell or PowerShell installer pins version.
func installerHasVersion(text, version string) bool {
	for _, pattern := range []string{
		`VERSION="` + version + `"`,
		`VERSION="${AGY_SWAP_VERSION:-` + version + `}"`,
		`$Version = '` + version + `'`,
		`$Version = "` + version + `"`,
	} {
		if strings.Contains(text, pattern) {
			return true
		}
	}
	return false
}

func verifyMetadata(version, root string) error {
	version = strings.TrimPrefix(version, "v")
	for _, name := range []string{"install.sh", "install.ps1"} {
		if err := verifyVersion(version, filepath.Join(root, name)); err != nil {
			return err
		}
	}
	if err := verifyInstallerRedirects(version, filepath.Join(root, "site/nginx.conf")); err != nil {
		return err
	}
	for name, expected := range map[string]string{
		"Makefile":             "VERSION ?= " + version + "\n",
		"cmd/agy-swap/main.go": "version = \"" + version + "\"",
		"site/index.html":      "\"softwareVersion\": \"v" + version + "\"",
		"CHANGELOG.md":         "## " + version + "\n",
	} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			return err
		}
		normalized := strings.ReplaceAll(string(data), "\r\n", "\n")
		if !strings.Contains(normalized, expected) {
			return fmt.Errorf("version drift in %s: expected %s", name, version)
		}
	}
	for _, name := range []string{"site/package.json", "site/package-lock.json"} {
		name = filepath.Join(root, name)
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		var document struct {
			Version  string `json:"version"`
			Packages map[string]struct {
				Version string `json:"version"`
			} `json:"packages"`
		}
		if err := json.Unmarshal(data, &document); err != nil {
			return err
		}
		if document.Version != version {
			return fmt.Errorf("version drift in %s", name)
		}
		if pkg, ok := document.Packages[""]; ok && pkg.Version != version {
			return fmt.Errorf("root package version drift in %s", name)
		}
	}
	return nil
}

// verifyInstallerRedirects checks that the website hands out the installers of
// this release, not whatever is on the main branch.
func verifyInstallerRedirects(version, path string) error {
	nginx, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	for _, name := range []string{"install.sh", "install.ps1"} {
		if !strings.Contains(string(nginx), "/agy-swap/v"+version+"/"+name+";") {
			return fmt.Errorf("version drift in site/nginx.conf: /%s must redirect to v%s", name, version)
		}
	}
	return nil
}

func readCurrentVersion(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "VERSION ?= ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "VERSION ?= ")), nil
		}
	}
	return "", errors.New("cannot find VERSION in Makefile")
}

func parseSemVerComponent(part string) (int, error) {
	if part == "" {
		return 0, errors.New("empty version component")
	}
	for i := 0; i < len(part); i++ {
		if part[i] < '0' || part[i] > '9' {
			return 0, fmt.Errorf("non-digit in version component %q", part)
		}
	}
	if len(part) > 1 && part[0] == '0' {
		return 0, fmt.Errorf("leading zero in version component %q", part)
	}
	return strconv.Atoi(part)
}

func parseSemVer(v string) (int, int, int, error) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return 0, 0, 0, fmt.Errorf("invalid semver %q", v)
	}
	major, err := parseSemVerComponent(parts[0])
	if err != nil {
		return 0, 0, 0, fmt.Errorf("invalid semver %q: %w", v, err)
	}
	minor, err := parseSemVerComponent(parts[1])
	if err != nil {
		return 0, 0, 0, fmt.Errorf("invalid semver %q: %w", v, err)
	}
	patch, err := parseSemVerComponent(parts[2])
	if err != nil {
		return 0, 0, 0, fmt.Errorf("invalid semver %q: %w", v, err)
	}
	return major, minor, patch, nil
}

func calculateNextVersion(current, target string) (string, error) {
	target = strings.TrimSpace(target)
	major, minor, patch, err := parseSemVer(current)
	if err != nil {
		return "", fmt.Errorf("current version %q is invalid: %w", current, err)
	}
	switch strings.ToLower(target) {
	case "patch":
		return fmt.Sprintf("%d.%d.%d", major, minor, patch+1), nil
	case "minor":
		return fmt.Sprintf("%d.%d.%d", major, minor+1, 0), nil
	case "major":
		return fmt.Sprintf("%d.%d.%d", major+1, 0, 0), nil
	default:
		target = strings.TrimPrefix(target, "v")
		if _, _, _, err := parseSemVer(target); err != nil {
			return "", fmt.Errorf("invalid target version %q: must be patch, minor, major, or X.Y.Z", target)
		}
		return target, nil
	}
}

func replaceInFile(path, oldText, newText string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	content := string(data)
	if !strings.Contains(content, oldText) {
		if strings.Contains(content, newText) {
			return nil
		}
		return fmt.Errorf("text %q not found in %s", oldText, path)
	}
	replaced := strings.ReplaceAll(content, oldText, newText)
	return os.WriteFile(path, []byte(replaced), 0o644)
}

func replacePackageLockVersion(path, oldVer, newVer string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	lines := strings.Split(string(data), "\n")
	oldField := `"version": "` + oldVer + `"`
	newField := `"version": "` + newVer + `"`
	for i, line := range lines {
		if strings.Contains(line, `"node_modules/`) || strings.Contains(line, `"dependencies":`) {
			break
		}
		lines[i] = strings.ReplaceAll(line, oldField, newField)
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644)
}

func updateChangelog(path, oldVer, newVer string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	content := string(data)
	if strings.Contains(content, "## "+newVer) {
		return nil
	}
	target := "## " + oldVer
	offset := 0
	if !strings.Contains(content, target) {
		target = "\n## "
		if !strings.Contains(content, target) {
			return fmt.Errorf("cannot find insertion point in %s", path)
		}
		offset = 1
	}
	entry := fmt.Sprintf("## %s\n\n", newVer)
	idx := strings.Index(content, target) + offset
	content = content[:idx] + entry + content[idx:]
	return os.WriteFile(path, []byte(content), 0o644)
}

func bumpVersion(target, root string) error {
	current, err := readCurrentVersion(root)
	if err != nil {
		return err
	}
	next, err := calculateNextVersion(current, target)
	if err != nil {
		return err
	}
	if current == next {
		return fmt.Errorf("target version %s matches current version", next)
	}

	fmt.Printf("Bumping version %s -> %s across repository...\n", current, next)

	type replacement struct{ file, old, new string }
	replacements := []replacement{
		{"Makefile", "VERSION ?= " + current, "VERSION ?= " + next},
		{"cmd/agy-swap/main.go", `version = "` + current + `"`, `version = "` + next + `"`},
		{"cmd/agy-swap-demo/main.go", `version = "` + current + `"`, `version = "` + next + `"`},
		{"install.sh", `VERSION="${AGY_SWAP_VERSION:-` + current + `}"`, `VERSION="${AGY_SWAP_VERSION:-` + next + `}"`},
		{"install.ps1", `$Version = '` + current + `'`, `$Version = '` + next + `'`},
		{"docs/reference.md", `-X main.version=` + current, `-X main.version=` + next},
		{"site/index.html", `"softwareVersion": "v` + current + `"`, `"softwareVersion": "v` + next + `"`},
		{"site/nginx.conf", "/agy-swap/v" + current + "/install.", "/agy-swap/v" + next + "/install."},
		{"site/package.json", `"version": "` + current + `"`, `"version": "` + next + `"`},
		{"internal/app/app_test.go", `"` + current + `": "v` + current + `"`, `"` + next + `": "v` + next + `"`},
		{"internal/app/app_test.go", `Version: "` + current + `"`, `Version: "` + next + `"`},
		{"internal/app/app_test.go", `BuildID: "release-v` + current + `"`, `BuildID: "release-v` + next + `"`},
	}

	for _, file := range []string{"site/index.html", "site/install.html"} {
		const boot = `class="agy-boot-status">v`
		replacements = append(replacements, replacement{file, boot + current, boot + next})
	}
	for _, file := range []string{
		"README.md", "docs/i18n/README.th.md", "docs/i18n/README.ko.md", "docs/i18n/README.ja.md", "docs/i18n/README.zh-CN.md",
		"docs/assets/banner-dark.svg", "docs/assets/banner-light.svg",
		"site/public/llms.txt", "site/public/llms-full.txt",
	} {
		replacements = append(replacements, replacement{file, "v" + current, "v" + next})
	}
	for _, name := range []string{"runtime-frames", "story-frames", "story-frames-th", "story-frames-ja", "story-frames-zh", "story-frames-ko"} {
		replacements = append(replacements, replacement{"site/src/generated/tui-" + name + ".json", current, next})
	}

	// Snapshot original contents before modifying any file so partial bumps roll back cleanly.
	type fileBackup struct {
		data []byte
		mode os.FileMode
	}
	backups := make(map[string]fileBackup, len(replacements)+1)
	snapshot := func(path string) error {
		if _, seen := backups[path]; seen {
			return nil
		}
		info, statErr := os.Stat(path)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				return nil
			}
			return statErr
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		backups[path] = fileBackup{data: raw, mode: info.Mode().Perm()}
		return nil
	}
	rollback := func(cause error) error {
		for path, b := range backups {
			_ = os.WriteFile(path, b.data, b.mode)
		}
		return cause
	}

	for _, r := range replacements {
		if err := snapshot(filepath.Join(root, r.file)); err != nil {
			return err
		}
	}
	if err := snapshot(filepath.Join(root, "site", "package-lock.json")); err != nil {
		return err
	}
	if err := snapshot(filepath.Join(root, "CHANGELOG.md")); err != nil {
		return err
	}

	for _, r := range replacements {
		filePath := filepath.Join(root, r.file)
		if err := replaceInFile(filePath, r.old, r.new); err != nil {
			return rollback(fmt.Errorf("failed replacing in %s: %w", r.file, err))
		}
	}

	if err := replacePackageLockVersion(filepath.Join(root, "site", "package-lock.json"), current, next); err != nil {
		return rollback(fmt.Errorf("failed updating site/package-lock.json: %w", err))
	}

	if err := updateChangelog(filepath.Join(root, "CHANGELOG.md"), current, next); err != nil {
		return rollback(fmt.Errorf("failed updating CHANGELOG.md: %w", err))
	}

	if err := verifyMetadata(next, root); err != nil {
		return rollback(fmt.Errorf("metadata verification failed after bump: %w", err))
	}

	fmt.Printf("✓ Version successfully bumped from %s to %s across all surfaces.\n", current, next)
	return nil
}
