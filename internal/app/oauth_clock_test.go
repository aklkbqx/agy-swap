package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// clockTestGoogle stands in for Google with a clock that differs from this
// machine's by offset. rejectAccess decides which access tokens get a 401.
type clockTestGoogle struct {
	refreshes, rejected int
	offset              time.Duration
	refreshStatus       int
	rejectAccess        func(token string) bool
}

func (g *clockTestGoogle) start(t *testing.T) *QuotaService {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Date", time.Now().UTC().Add(g.offset).Format(http.TimeFormat))
		if strings.HasSuffix(r.URL.Path, "/oauth") {
			g.refreshes++
			if g.refreshStatus != 0 {
				w.WriteHeader(g.refreshStatus)
				fmt.Fprint(w, `{"error":"invalid_grant"}`)
				return
			}
			fmt.Fprintf(w, `{"access_token":"fresh-%d","expires_in":3600}`, g.refreshes)
			return
		}
		if g.rejectAccess != nil && g.rejectAccess(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) {
			g.rejected++
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"code":401,"status":"UNAUTHENTICATED"}}`)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, ":loadCodeAssist"):
			fmt.Fprint(w, `{"cloudaicompanionProject":"p","currentTier":{"id":"free-tier"}}`)
		case strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary"):
			fmt.Fprint(w, `{"groups":[{"groupId":"gemini","displayName":"Gemini","buckets":[{"bucketId":"gemini-5h","displayName":"5h","window":"5h","remainingFraction":0.8,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
		case strings.HasSuffix(r.URL.Path, ":fetchAvailableModels"):
			fmt.Fprint(w, `{"models":{"gemini-2.5-pro":{"quotaInfo":{"remainingFraction":0.75,"resetTime":"2030-01-01T00:00:00Z"}}}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	h := NewHTTPService(io.Discard)
	h.oauthURL = server.URL + "/oauth"
	h.cloudAPI = server.URL + "/v1internal:"
	return NewQuotaService(h, nil)
}

func clockTestAccount(t *testing.T, expiry time.Time) Account {
	const email = "clock@example.com"
	return Account{"email": email, "token_data": tokenBlob(t, email, true, "refresh", expiry)}
}

func TestFreshTokenIsReusedWhenLocalClockIsWrong(t *testing.T) {
	for _, offset := range []time.Duration{0, 30 * time.Minute, 65 * time.Minute, -65 * time.Minute} {
		t.Run(offset.String(), func(t *testing.T) {
			g := &clockTestGoogle{offset: offset}
			q := g.start(t)
			account := clockTestAccount(t, time.Now().UTC().Add(-time.Hour))
			for range 4 {
				if _, err := q.Fetch(context.Background(), account); err != nil {
					t.Fatalf("Fetch: %v", err)
				}
			}
			if g.refreshes != 1 {
				t.Fatalf("4 reads made %d token refreshes, want 1", g.refreshes)
			}
		})
	}
}

func TestImplausibleServerDateIsNotUsedAsClockSkew(t *testing.T) {
	h := NewHTTPService(io.Discard)
	h.skew.Store(int64(time.Minute))
	for _, offset := range []time.Duration{-20 * 365 * 24 * time.Hour, 25 * time.Hour} {
		date := time.Now().UTC().Add(offset)
		h.observeResponseDate(&http.Response{Header: http.Header{"Date": {date.Format(http.TimeFormat)}}})
		if got := h.clockSkew(); got != time.Minute {
			t.Fatalf("clockSkew after a Date %v away = %v, want the earlier 1m", offset, got)
		}
	}
}

func TestRejectedAccessTokenIsRefreshedOnce(t *testing.T) {
	g := &clockTestGoogle{rejectAccess: func(token string) bool { return token == "access" }}
	account := clockTestAccount(t, time.Now().UTC().Add(time.Hour))
	q := g.start(t)
	if _, err := q.Fetch(context.Background(), account); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if g.refreshes != 1 || g.rejected != 1 {
		t.Fatalf("refreshes=%d rejected=%d, want 1 and 1", g.refreshes, g.rejected)
	}
	if got := getString(tokenObject(decodeToken(getString(account, "token_data"))), "access_token"); got != "fresh-1" {
		t.Fatalf("saved access token = %q, want fresh-1", got)
	}
}

func TestRejectedAccessTokenDoesNotLoop(t *testing.T) {
	all := func(string) bool { return true }
	for _, tc := range []struct {
		name          string
		expiry        time.Duration
		refreshStatus int
		wantRejected  int
	}{
		{"still rejected after refresh", time.Hour, 0, 2},
		{"already refreshed in this read", -time.Hour, 0, 1},
		{"refresh rejected", time.Hour, http.StatusBadRequest, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &clockTestGoogle{rejectAccess: all, refreshStatus: tc.refreshStatus}
			q := g.start(t)
			_, err := q.Fetch(context.Background(), clockTestAccount(t, time.Now().UTC().Add(tc.expiry)))
			if err == nil || !authInvalidationError(err) {
				t.Fatalf("Fetch error = %v, want an auth error", err)
			}
			if g.refreshes != 1 || g.rejected != tc.wantRejected {
				t.Fatalf("refreshes=%d rejected=%d, want 1 and %d", g.refreshes, g.rejected, tc.wantRejected)
			}
		})
	}
}
