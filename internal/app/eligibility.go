package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// eligibilityError is Google's answer that an account cannot use Antigravity
// until its owner acts in a browser: verify the account or appeal a block.
type eligibilityError struct {
	Reason    string
	Message   string
	URL       string // a checked Google page, or empty
	Suspended bool   // true for TOS_VIOLATION / appeal blocks (distinct from VERIFY)
}

func (e *eligibilityError) Error() string {
	if e.Suspended {
		if e.Message != "" {
			return "Google suspended this account: " + e.Message
		}
		return "Google suspended this account"
	}
	if e.Message != "" {
		return eligibilityErrorPrefix + ": " + e.Message
	}
	return eligibilityErrorPrefix + " before Antigravity can use it"
}

// eligibilityErrorPrefix starts every eligibilityError message.
const eligibilityErrorPrefix = "Google needs this account verified"

// isSuspendedEligibility reports whether Google's error indicates an account
// suspension / ToS block (as opposed to a routine identity verification check).
func isSuspendedEligibility(reason, message, appealURL string) bool {
	if strings.TrimSpace(appealURL) != "" {
		return true
	}
	upper := strings.ToUpper(reason)
	if strings.Contains(upper, "TOS_VIOLATION") || strings.Contains(upper, "SUSPEND") || strings.Contains(upper, "BANNED") || strings.Contains(upper, "DISABLED") {
		return true
	}
	lower := strings.ToLower(message)
	return strings.Contains(lower, "suspended") || strings.Contains(lower, "terms of service") || strings.Contains(lower, "policy violation")
}

// verificationReason says whether Google's reason code asks for verification.
func verificationReason(reason string) bool {
	reason = strings.ToUpper(reason)
	return strings.Contains(reason, "VALIDATION") || strings.Contains(reason, "VERIF")
}

// verificationText matches either a verification reason code or explicit
// verification/appeal wording in Google's user-facing message.
func verificationText(reason, message string) bool {
	if verificationReason(reason) {
		return true
	}
	lower := strings.ToLower(message)
	return strings.Contains(lower, "verify") || strings.Contains(lower, "validation") || strings.Contains(lower, "appeal")
}

// eligibilityFromErrorBody reads a Google RPC error. Only a 400 or 403
// google.rpc.ErrorInfo detail carrying a verification/appeal page or
// verification intent counts.
func eligibilityFromErrorBody(status int, body []byte) *eligibilityError {
	if status != http.StatusBadRequest && status != http.StatusForbidden {
		return nil
	}
	var envelope struct {
		Error struct {
			Details []struct {
				Type     string            `json:"@type"`
				Reason   string            `json:"reason"`
				Metadata map[string]string `json:"metadata"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return nil
	}
	for _, detail := range envelope.Error.Details {
		if detail.Type != "" && !strings.HasSuffix(detail.Type, "/google.rpc.ErrorInfo") {
			continue
		}
		meta := detail.Metadata
		link := firstNonEmpty(meta["validation_url"], meta["appeal_url"])
		message := cleanText(meta["uiMessage"])
		suspended := isSuspendedEligibility(detail.Reason, message, meta["appeal_url"])
		if link == "" && !suspended && !verificationText(detail.Reason, message) {
			continue
		}
		return &eligibilityError{Reason: cleanText(detail.Reason), Message: message, URL: safeGoogleURL(link), Suspended: suspended}
	}
	return nil
}

// eligibilityFromOperationError extracts an eligibilityError from a Google
// Long-Running Operation error payload (onboardUser).
func eligibilityFromOperationError(opErr map[string]any) *eligibilityError {
	if opErr == nil {
		return nil
	}
	raw, err := json.Marshal(map[string]any{"error": opErr})
	if err != nil {
		return nil
	}
	return eligibilityFromErrorBody(http.StatusForbidden, raw)
}

// allowedTierID returns a usable Antigravity tier offered by loadCodeAssist,
// preferring free-tier (matching Antigravity's ValidateAndOnboardAccount).
func allowedTierID(info map[string]any) string {
	tiers := getSlice(info["allowedTiers"])
	for _, raw := range tiers {
		if cleanText(getString(getMap(raw), "id")) == "free-tier" {
			return "free-tier"
		}
	}
	for _, raw := range tiers {
		tier := getMap(raw)
		if isDefault, _ := tier["isDefault"].(bool); isDefault {
			if id := cleanText(getString(tier, "id")); id != "" {
				return id
			}
		}
	}
	return ""
}

// eligibilityFromLoad reads loadCodeAssist's ineligible tiers. An account
// with a project and a tier (or an offered allowed tier awaiting onboarding)
// is not blocked by unrelated tier notices.
func eligibilityFromLoad(info map[string]any) *eligibilityError {
	if extractCloudProject(info["cloudaicompanionProject"]) != "" && (getMap(info["currentTier"]) != nil || getMap(info["paidTier"]) != nil) {
		return nil
	}
	if allowedTierID(info) != "" {
		return nil
	}
	ineligible := getSlice(info["ineligibleTiers"])
	checkTier := func(tier map[string]any) *eligibilityError {
		appealURL := getString(tier, "appealUrl")
		link := firstNonEmpty(getString(tier, "validationUrl"), appealURL)
		message := cleanText(firstNonEmpty(getString(tier, "reasonMessage"), getString(tier, "validationErrorMessage")))
		reason := getString(tier, "reasonCode")
		suspended := isSuspendedEligibility(reason, message, appealURL)
		if link == "" && !suspended && !verificationText(reason, message) {
			return nil
		}
		return &eligibilityError{Reason: cleanText(reason), Message: message, URL: safeGoogleURL(link), Suspended: suspended}
	}
	for _, raw := range ineligible {
		tier := getMap(raw)
		tierID := strings.ToLower(strings.TrimSpace(getString(tier, "tierId")))
		if tierID == "" || tierID == "free-tier" {
			if hit := checkTier(tier); hit != nil {
				return hit
			}
		}
	}
	for _, raw := range ineligible {
		if hit := checkTier(getMap(raw)); hit != nil {
			return hit
		}
	}
	return nil
}

// safeGoogleURL returns raw only when it is an https page on google.com,
// *.google.com, or *.google.
func safeGoogleURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return ""
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" {
			return ""
		}
	}
	isGoogleCom := host == "google.com" || strings.HasSuffix(host, ".google.com")
	isDotGoogle := strings.HasSuffix(host, ".google") && strings.Count(host, ".") >= 1
	if !isGoogleCom && !isDotGoogle {
		return ""
	}
	return u.String()
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func (e *eligibilityError) record(now time.Time) map[string]any {
	state := "verify_required"
	if e.Suspended {
		state = "suspended"
	}
	return map[string]any{"state": state, "reason": e.Reason, "message": e.Message, "url": e.URL, "checked_at": isoTime(now)}
}

// accountEligibility reads the stored record and checks its link again.
func accountEligibility(account Account) (*eligibilityError, bool) {
	record := getMap(account["eligibility"])
	state := getString(record, "state")
	if state != "verify_required" && state != "suspended" {
		return nil, false
	}
	return &eligibilityError{
		Reason:    cleanText(getString(record, "reason")),
		Message:   cleanText(getString(record, "message")),
		URL:       safeGoogleURL(getString(record, "url")),
		Suspended: state == "suspended",
	}, true
}

func accountIsSuspended(account Account) bool {
	elig, ok := accountEligibility(account)
	return ok && elig.Suspended
}

func accountIsProtected(account Account) bool {
	if account == nil {
		return false
	}
	v, _ := account["protected"].(bool)
	return v
}

// eligibilityPassedError marks errors occurring after Google confirmed the
// account has a valid Code Assist project and passed eligibility checks.
type eligibilityPassedError struct {
	err error
}

func (e eligibilityPassedError) Error() string { return e.err.Error() }
func (e eligibilityPassedError) Unwrap() error { return e.err }

func markEligibilityPassed(err error) error {
	if err == nil {
		return nil
	}
	var ineligible *eligibilityError
	if errors.As(err, &ineligible) {
		return err
	}
	return eligibilityPassedError{err: err}
}

// eligibilityPositivelyCleared reports whether err indicates Google positively
// confirmed the account is eligible (either refresh succeeded or failed only
// after loadCodeAssist confirmed a valid Code Assist project).
func eligibilityPositivelyCleared(err error) bool {
	if err == nil {
		return true
	}
	var passed eligibilityPassedError
	return errors.As(err, &passed)
}

// shouldClearEligibility clears a stored verify_required record when Google
// positively confirmed eligibility or when credentials failed permanently (so
// sign-in errors replace VERIFY, while OAuth 5xx/429 and captive portals
// preserve the saved verification link).
//
// Fail-closed safety: a stored "suspended" record (TOS_VIOLATION / appeal
// block) is NEVER cleared on authInvalidationError (e.g. HTTP 400
// invalid_grant, which Google routinely returns after suspending an account).
// Suspended accounts clear only on positive confirmation (err == nil or
// eligibilityPassedError).
func shouldClearEligibility(account Account, err error) bool {
	if eligibilityPositivelyCleared(err) {
		return true
	}
	if accountIsSuspended(account) {
		return false
	}
	return authInvalidationError(err)
}

func authInvalidationError(err error) bool {
	if errors.Is(err, errVaultEntryUnavailable) {
		return true
	}
	var cloud *cloudError
	if errors.As(err, &cloud) && cloud.Status == http.StatusUnauthorized {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "refresh token is unavailable") ||
		strings.Contains(msg, "OAuth refresh failed (HTTP 400)") ||
		strings.Contains(msg, "OAuth refresh failed (HTTP 401)") ||
		strings.Contains(msg, "refreshed token identity does not match") ||
		strings.Contains(msg, "account has no saved token") ||
		strings.Contains(msg, "secret vault entry is unavailable")
}
