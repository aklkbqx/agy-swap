package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/store"
)

const (
	recoveryLedgerSchemaVersion = 1
	maxRecoveryLedgerBytes      = 64 * 1024
	recoveryCrashLoopWindow     = 15 * time.Minute
)

// RecoveryRunSummary summarizes the result of a recovery pass recorded in the ledger.
type RecoveryRunSummary struct {
	BootID      string `json:"boot_id"`
	Status      string `json:"status"`
	StartedAt   string `json:"started_at"`
	CompletedAt string `json:"completed_at,omitempty"`
	Queued      int    `json:"queued"`
	Launched    int    `json:"launched"`
	Parked      int    `json:"parked"`
	WaitingUser int    `json:"waiting_user"`
	Skipped     int    `json:"skipped"`
	Failed      int    `json:"failed"`
}

// RecoveryLedger persists per-boot idempotency and 15-minute crash-loop
// circuit breaker state at ~/.gemini/agy-swap/recovery-ledger-v1.json.
type RecoveryLedger struct {
	SchemaVersion         int                 `json:"schema_version"`
	LastStartedBootID     string              `json:"last_started_boot_id,omitempty"`
	LastStartedAt         string              `json:"last_started_at,omitempty"`
	LastCompletedBootID   string              `json:"last_completed_boot_id,omitempty"`
	LastCompletedAt       string              `json:"last_completed_at,omitempty"`
	CircuitOpen           bool                `json:"circuit_open,omitempty"`
	CircuitReason         string              `json:"circuit_reason,omitempty"`
	CircuitOpenedAt       string              `json:"circuit_opened_at,omitempty"`
	ConsecutiveCrashBoots int                 `json:"consecutive_crash_boots,omitempty"`
	LastSummary           *RecoveryRunSummary `json:"last_summary,omitempty"`
}

func readRecoveryLedger(paths Paths) (RecoveryLedger, error) {
	path := paths.RecoveryLedgerPath()
	if path == "" {
		return RecoveryLedger{SchemaVersion: recoveryLedgerSchemaVersion}, nil
	}
	raw, err := readLimited(path, maxRecoveryLedgerBytes)
	if errors.Is(err, os.ErrNotExist) || len(raw) == 0 {
		return RecoveryLedger{SchemaVersion: recoveryLedgerSchemaVersion}, nil
	}
	if err != nil {
		return RecoveryLedger{}, err
	}
	var ledger RecoveryLedger
	if err := json.Unmarshal(raw, &ledger); err != nil {
		return RecoveryLedger{SchemaVersion: recoveryLedgerSchemaVersion}, nil
	}
	if ledger.SchemaVersion <= 0 {
		ledger.SchemaVersion = recoveryLedgerSchemaVersion
	}
	return ledger, nil
}

func writeRecoveryLedger(paths Paths, ledger RecoveryLedger) error {
	path := paths.RecoveryLedgerPath()
	if path == "" {
		return errors.New("recovery ledger path is empty")
	}
	if err := ensurePrivateDir(filepath.Dir(path)); err != nil {
		return err
	}
	ledger.SchemaVersion = recoveryLedgerSchemaVersion
	return atomicWriteJSON(path, ledger)
}

func tryAcquireRecoveryLock(paths Paths) (*fileLock, bool, error) {
	lockPath := paths.RecoveryLockPath()
	if lockPath == "" {
		return nil, false, errors.New("recovery lock path is empty")
	}
	if err := ensurePrivateDir(filepath.Dir(lockPath)); err != nil {
		return nil, false, err
	}
	lock, err := tryAcquireFileLock(lockPath)
	if err != nil {
		if errors.Is(err, store.ErrLockBusy) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return lock, true, nil
}

type recoveryBootGateOutcome struct {
	Allowed             bool
	Status              string
	Reason              string
	TrippedCrashBreaker bool
	Ledger              RecoveryLedger
}

// evaluateAndStartRecoveryBoot applies boot_id idempotency and the 15-minute
// crash-loop circuit breaker before any sessions are launched.
func evaluateAndStartRecoveryBoot(paths Paths, bootID string, autoMode, force, dryRun bool, now time.Time) (recoveryBootGateOutcome, error) {
	ledger, err := readRecoveryLedger(paths)
	if err != nil {
		return recoveryBootGateOutcome{}, err
	}
	bootID = strings.TrimSpace(bootID)
	nowUTC := now.UTC()

	if !force && ledger.CircuitOpen {
		return recoveryBootGateOutcome{
			Allowed: false,
			Status:  "circuit_open_safe_mode",
			Reason:  firstString(ledger.CircuitReason, "crash-loop circuit breaker is open"),
			Ledger:  ledger,
		}, nil
	}

	if autoMode && !force {
		if bootID != "" && ledger.LastCompletedBootID == bootID {
			return recoveryBootGateOutcome{
				Allowed: false,
				Status:  "already_completed_for_boot",
				Reason:  fmt.Sprintf("boot %s already recovered", bootID),
				Ledger:  ledger,
			}, nil
		}
		if ledger.LastStartedBootID != "" &&
			ledger.LastStartedBootID != bootID &&
			ledger.LastCompletedBootID != ledger.LastStartedBootID {
			if startedAt, parseErr := parseUTC(ledger.LastStartedAt); parseErr == nil && nowUTC.Sub(startedAt) <= recoveryCrashLoopWindow {
				ledger.CircuitOpen = true
				ledger.ConsecutiveCrashBoots++
				ledger.CircuitOpenedAt = isoTime(nowUTC)
				ledger.CircuitReason = fmt.Sprintf(
					"previous auto-recovery boot (%s) did not complete before reboot within %s",
					ledger.LastStartedBootID,
					recoveryCrashLoopWindow,
				)
				if !dryRun {
					if writeErr := writeRecoveryLedger(paths, ledger); writeErr != nil {
						return recoveryBootGateOutcome{}, writeErr
					}
				}
				return recoveryBootGateOutcome{
					Allowed:             false,
					Status:              "circuit_open_safe_mode",
					Reason:              ledger.CircuitReason,
					TrippedCrashBreaker: true,
					Ledger:              ledger,
				}, nil
			}
		}
	}

	if !dryRun {
		if force {
			ledger.CircuitOpen = false
			ledger.CircuitReason = ""
			ledger.CircuitOpenedAt = ""
			ledger.ConsecutiveCrashBoots = 0
		}
		if autoMode {
			ledger.LastStartedBootID = bootID
			ledger.LastStartedAt = isoTime(nowUTC)
		}
		if err := writeRecoveryLedger(paths, ledger); err != nil {
			return recoveryBootGateOutcome{}, err
		}
	}
	return recoveryBootGateOutcome{
		Allowed: true,
		Status:  "admitted",
		Ledger:  ledger,
	}, nil
}

func completeRecoveryBootLedger(paths Paths, bootID string, summary RecoveryRunSummary, now time.Time) error {
	ledger, err := readRecoveryLedger(paths)
	if err != nil {
		ledger = RecoveryLedger{SchemaVersion: recoveryLedgerSchemaVersion}
	}
	nowUTC := now.UTC()
	ledger.LastCompletedBootID = strings.TrimSpace(bootID)
	ledger.LastCompletedAt = isoTime(nowUTC)
	ledger.CircuitOpen = false
	ledger.CircuitReason = ""
	ledger.CircuitOpenedAt = ""
	ledger.ConsecutiveCrashBoots = 0
	summary.CompletedAt = isoTime(nowUTC)
	ledger.LastSummary = &summary
	return writeRecoveryLedger(paths, ledger)
}

func resetRecoveryBreakerLedger(paths Paths) (RecoveryLedger, error) {
	ledger, err := readRecoveryLedger(paths)
	if err != nil {
		return RecoveryLedger{}, err
	}
	ledger.CircuitOpen = false
	ledger.CircuitReason = ""
	ledger.CircuitOpenedAt = ""
	ledger.ConsecutiveCrashBoots = 0
	if err := writeRecoveryLedger(paths, ledger); err != nil {
		return RecoveryLedger{}, err
	}
	return ledger, nil
}
