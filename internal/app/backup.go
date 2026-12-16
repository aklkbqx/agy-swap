package app

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/term"
)

type encryptedBackup struct {
	Schema     int    `json:"schema"`
	Encrypted  bool   `json:"encrypted"`
	KDF        string `json:"kdf"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
	AAD        bool   `json:"aad,omitempty"`
}

func backupEnvelopeAAD(schema int, kdf, salt string) []byte {
	return []byte(fmt.Sprintf("agy-backup|v%d|%s|%s", schema, kdf, salt))
}

func backupKey(passphrase string, salt []byte) []byte {
	seed := append([]byte(passphrase), salt...)
	digest := sha256.Sum256(seed)
	key := digest[:]
	for i := 0; i < 120000; i++ {
		next := sha256.Sum256(append(key, seed...))
		key = next[:]
	}
	return key
}

func encryptBackup(passphrase string, plaintext []byte) (encryptedBackup, error) {
	if utf8.RuneCountInString(passphrase) < 8 {
		return encryptedBackup{}, errors.New("passphrase must contain at least 8 characters")
	}
	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return encryptedBackup{}, err
	}
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, 600000, 32)
	if err != nil {
		return encryptedBackup{}, err
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return encryptedBackup{}, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return encryptedBackup{}, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return encryptedBackup{}, err
	}
	saltB64 := base64.StdEncoding.EncodeToString(salt)
	aad := backupEnvelopeAAD(2, "pbkdf2-sha256-600k", saltB64)
	ciphertext := gcm.Seal(nil, nonce, plaintext, aad)
	return encryptedBackup{Schema: 2, Encrypted: true, KDF: "pbkdf2-sha256-600k", Salt: saltB64, Nonce: base64.StdEncoding.EncodeToString(nonce), Ciphertext: base64.StdEncoding.EncodeToString(ciphertext), AAD: true}, nil
}

func decryptBackup(passphrase string, envelope encryptedBackup) ([]byte, error) {
	if !envelope.Encrypted {
		return nil, errors.New("backup is not encrypted")
	}
	salt, err := base64.StdEncoding.DecodeString(envelope.Salt)
	if err != nil || len(salt) != 16 {
		return nil, errors.New("invalid backup salt")
	}
	nonce, err := base64.StdEncoding.DecodeString(envelope.Nonce)
	if err != nil || len(nonce) != 12 {
		return nil, errors.New("invalid backup nonce")
	}
	ciphertext, err := base64.StdEncoding.DecodeString(envelope.Ciphertext)
	if err != nil {
		return nil, errors.New("invalid backup ciphertext")
	}
	var key []byte
	switch {
	case envelope.Schema == 1 && envelope.KDF == "sha256-120k":
		key = backupKey(passphrase, salt)
	case envelope.Schema == 2 && envelope.KDF == "pbkdf2-sha256-600k":
		key, err = pbkdf2.Key(sha256.New, passphrase, salt, 600000, 32)
	default:
		return nil, errors.New("unsupported backup schema or KDF")
	}
	if err != nil {
		return nil, err
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	aad := backupEnvelopeAAD(envelope.Schema, envelope.KDF, envelope.Salt)
	plaintext, err := gcm.Open(nil, nonce, ciphertext, aad)
	if err != nil && !envelope.AAD {
		plaintext, err = gcm.Open(nil, nonce, ciphertext, nil)
	}
	if err != nil {
		return nil, errors.New("wrong passphrase or corrupted backup")
	}
	return plaintext, nil
}

func (a *Application) backupDocument(ctx context.Context, includeSecrets bool) ([]byte, error) {
	accountsData, err := os.ReadFile(a.paths.Accounts)
	if errors.Is(err, os.ErrNotExist) {
		accountsData = []byte("{}")
	} else if err != nil {
		return nil, err
	}
	accounts, decodeErr := decodeOrderedAccounts(accountsData)
	if decodeErr != nil {
		return nil, decodeErr
	}
	for _, email := range accounts.Order {
		if includeSecrets {
			if token, tokenErr := a.accountToken(ctx, accounts.ByEmail[email]); tokenErr == nil {
				accounts.ByEmail[email]["token_data"] = token
			} else {
				return nil, fmt.Errorf("cannot export secret for %s: %w", email, tokenErr)
			}
		} else {
			delete(accounts.ByEmail[email], "token_data")
		}
		delete(accounts.ByEmail[email], "secret_ref")
	}
	accountsData, err = encodeOrderedAccounts(accounts)
	if err != nil {
		return nil, err
	}
	settings, err := a.loadSettings()
	if err != nil {
		return nil, err
	}
	document := map[string]any{"schema": stateSchema, "created_at": isoTime(time.Now().UTC()), "version": a.Version, "settings": settings, "accounts": json.RawMessage(accountsData), "contains_secrets": includeSecrets}
	return json.MarshalIndent(document, "", "  ")
}

func (a *Application) promptBackupPassphrase(confirm bool) (string, error) {
	inFile, ok := a.In.(*os.File)
	if !ok || !a.stdinTTY {
		return "", nil
	}
	fmt.Fprint(a.Err, "Backup passphrase: ")
	first, err := term.ReadPassword(int(inFile.Fd()))
	fmt.Fprintln(a.Err)
	if err != nil {
		return "", err
	}
	defer clear(first)
	pass := string(first)
	if confirm {
		fmt.Fprint(a.Err, "Confirm passphrase: ")
		second, err := term.ReadPassword(int(inFile.Fd()))
		fmt.Fprintln(a.Err)
		if err != nil {
			return "", err
		}
		defer clear(second)
		if pass != string(second) {
			return "", errors.New("passphrases do not match")
		}
	}
	return pass, nil
}

func isEncryptedBackupFile(path string) bool {
	raw, err := readLimited(path, maxBackupBytes)
	if err != nil {
		return false
	}
	var probe struct {
		Encrypted bool `json:"encrypted"`
	}
	return json.Unmarshal(raw, &probe) == nil && probe.Encrypted
}

func (a *Application) backupPassphrase(opts extendedOptions) (string, error) {
	if !opts.PassphraseStdin {
		if strings.TrimSpace(opts.Passphrase) != "" && a != nil && a.Err != nil && !opts.JSON {
			fmt.Fprintln(a.Err, "Warning: passing --passphrase on the command line may expose secrets in process listings; prefer --passphrase-stdin or interactive prompt.")
		}
		return opts.Passphrase, nil
	}
	data, err := io.ReadAll(io.LimitReader(a.In, maxTokenBytes+1))
	if err != nil {
		return "", err
	}
	defer clear(data)
	if len(data) > maxTokenBytes {
		return "", errors.New("passphrase input exceeds limit")
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r"), nil
}

func (a *Application) cmdBackup(ctx context.Context, opts extendedOptions, positional []string) int {
	sub := "export"
	if len(positional) > 0 {
		sub = positional[0]
	}
	switch sub {
	case "export":
		if !opts.IncludeSecrets && (opts.Passphrase != "" || opts.PassphraseStdin) {
			return a.extendedError("backup export", opts, errors.New("--passphrase and --passphrase-stdin require --include-secrets"))
		}
		passphrase, passphraseErr := a.backupPassphrase(opts)
		if passphraseErr != nil {
			return a.extendedError("backup export", opts, passphraseErr)
		}
		if opts.IncludeSecrets && passphrase == "" && !opts.PassphraseStdin && a.stdinTTY && !opts.JSON {
			passphrase, passphraseErr = a.promptBackupPassphrase(true)
			if passphraseErr != nil {
				return a.extendedError("backup export", opts, passphraseErr)
			}
		}
		if opts.IncludeSecrets {
			opts.Passphrase = passphrase
		}
		plaintext, err := a.backupDocument(ctx, opts.IncludeSecrets)
		if err != nil {
			return a.extendedError("backup export", opts, err)
		}
		var output []byte
		encrypted := false
		if opts.IncludeSecrets {
			envelope, encryptErr := encryptBackup(opts.Passphrase, plaintext)
			if encryptErr != nil {
				return a.extendedError("backup export", opts, encryptErr)
			}
			output, err = encodeBackupEnvelope(envelope)
			if err != nil {
				return a.extendedError("backup export", opts, err)
			}
			encrypted = true
		} else {
			output = plaintext
		}
		target := opts.Output
		if target == "" && len(positional) > 1 {
			target = positional[1]
		}
		if target == "" {
			target = "agy-swap-backup.json"
		}
		if target == "-" {
			if opts.JSON {
				return a.extendedResult("backup export", opts, map[string]any{
					"path":             "-",
					"encrypted":        encrypted,
					"contains_secrets": opts.IncludeSecrets,
					"backup":           string(output),
				}, nil)
			}
			fmt.Fprintln(a.Out, string(output))
			return 0
		}
		if fi, lerr := os.Lstat(target); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
			return a.extendedError("backup export", opts, errors.New("refusing to write backup through symlink"))
		}
		if err := atomicWrite(target, append(output, '\n'), 0o600); err != nil {
			return a.extendedError("backup export", opts, err)
		}
		data := map[string]any{"path": target, "encrypted": encrypted, "contains_secrets": opts.IncludeSecrets}
		if opts.JSON {
			return a.extendedResult("backup export", opts, data, nil)
		}
		fmt.Fprintf(a.Out, "Backup written to %s (%s).\n", target, map[bool]string{true: "encrypted", false: "metadata-only"}[encrypted])
		return 0
	case "import":
		if len(positional) < 2 {
			return a.extendedError("backup import", opts, errors.New("usage: backup import FILE [--merge] [--passphrase PASS]"))
		}
		passphrase, passphraseErr := a.backupPassphrase(opts)
		if passphraseErr != nil {
			return a.extendedError("backup import", opts, passphraseErr)
		}
		if passphrase == "" && !opts.PassphraseStdin && a.stdinTTY && !opts.JSON && isEncryptedBackupFile(positional[1]) {
			passphrase, passphraseErr = a.promptBackupPassphrase(false)
			if passphraseErr != nil {
				return a.extendedError("backup import", opts, passphraseErr)
			}
		}
		if passphrase != "" {
			opts.Passphrase = passphrase
		}
		count, migrated, err := a.importBackup(ctx, positional[1], opts.Passphrase, opts.Merge)
		if err != nil {
			return a.extendedError("backup import", opts, err)
		}

		data := map[string]any{"accounts": count, "vault_migrated": migrated, "merged": opts.Merge}
		if opts.JSON {
			return a.extendedResult("backup import", opts, data, nil)
		}
		fmt.Fprintf(a.Out, "Imported %d account(s); moved %d secret(s) into the vault.\n", count, migrated)
		return 0
	case "verify":
		if len(positional) < 2 {
			return a.extendedError("backup verify", opts, errors.New("usage: backup verify FILE [--passphrase PASS]"))
		}
		passphrase, err := a.backupPassphrase(opts)
		if err == nil && passphrase == "" && !opts.PassphraseStdin && a.stdinTTY && !opts.JSON && isEncryptedBackupFile(positional[1]) {
			passphrase, err = a.promptBackupPassphrase(false)
		}
		if err == nil {
			_, err = readBackup(positional[1], passphrase)
		}
		if err != nil {
			return a.extendedError("backup verify", opts, err)
		}

		if opts.JSON {
			return a.extendedResult("backup verify", opts, map[string]any{"valid": true}, nil)
		}
		fmt.Fprintln(a.Out, "Backup is valid.")
		return 0
	default:
		return a.extendedError("backup", opts, fmt.Errorf("unknown subcommand %q", sub))
	}
}

// encodeBackupEnvelope formats an encrypted backup envelope for writing.
func encodeBackupEnvelope(envelope any) ([]byte, error) {
	return json.MarshalIndent(envelope, "", "  ")
}
