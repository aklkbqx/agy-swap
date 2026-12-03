package app

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func newTestCoreJSONApp(t *testing.T) (*Application, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	paths := testPaths(t)
	var out, errOut bytes.Buffer
	st := NewStore(paths)
	vault := NewFileAccountVault(paths.ConfigDir + "/vault.json")
	creds := NewCredentials(paths)
	httpSvc := NewHTTPService(&errOut)
	quotaSvc := NewQuotaService(httpSvc, st)
	quotaSvc.SetVault(vault)

	app := &Application{
		Version:     "3.0.0-test",
		BuildID:     "test",
		In:          strings.NewReader(""),
		Out:         &out,
		Err:         &errOut,
		paths:       paths,
		store:       st,
		credentials: creds,
		vault:       vault,
		http:        httpSvc,
		quota:       quotaSvc,
		p:           makePalette(false),
	}

	now := time.Now().UTC()
	tokA := tokenBlob(t, "alpha@example.test", true, "ref-alpha", now.Add(time.Hour))
	tokB := tokenBlob(t, "beta@example.test", true, "ref-beta", now.Add(time.Hour))
	if !vault.Set(context.Background(), "ref-a", tokA) || !vault.Set(context.Background(), "ref-b", tokB) {
		t.Fatal("failed seeding synthetic vault")
	}

	accs := NewAccounts()
	accs.Set("alpha@example.test", Account{
		"email":        "alpha@example.test",
		"name":         "Alpha",
		"secret_ref":   "ref-a",
		"token_hash":   hashToken(tokA),
		"refresh_hash": hashToken("ref-alpha"),
		"quota_schema": quotaSchema,
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(now),
			"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "paid": true},
			"groups": []any{
				map[string]any{
					"id":   "gemini",
					"name": "Gemini models",
					"buckets": []any{
						map[string]any{"id": "gemini-5h", "name": "5-Hour", "window": "5h", "remaining_fraction": 0.75, "reset_at": isoTime(now.Add(2 * time.Hour))},
					},
				},
			},
		},
	})
	accs.Set("beta@example.test", Account{
		"email":        "beta@example.test",
		"name":         "Beta",
		"secret_ref":   "ref-b",
		"token_hash":   hashToken(tokB),
		"refresh_hash": hashToken("ref-beta"),
		"quota_schema": quotaSchema,
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(now),
			"tier":        map[string]any{"id": "g1-ultra-tier", "name": "Google AI Ultra", "paid": true},
			"groups": []any{
				map[string]any{
					"id":   "gemini",
					"name": "Gemini models",
					"buckets": []any{
						map[string]any{"id": "gemini-5h", "name": "5-Hour", "window": "5h", "remaining_fraction": 0.95, "reset_at": isoTime(now.Add(3 * time.Hour))},
					},
				},
			},
		},
	})
	if err := st.Save(accs); err != nil {
		t.Fatalf("save accounts: %v", err)
	}
	if !creds.ApplyWithoutReload(context.Background(), tokA, "alpha@example.test") {
		t.Fatal("failed applying initial active account")
	}
	return app, &out, &errOut
}

func TestCoreCommandsJSONEnvelopeAndZeroSecrets(t *testing.T) {
	app, out, errOut := newTestCoreJSONApp(t)
	ctx := context.Background()

	runParseJSON := func(argv ...string) (int, extendedEnvelope, string) {
		out.Reset()
		errOut.Reset()
		code := app.Run(ctx, argv)
		raw := out.String()
		var env extendedEnvelope
		if err := json.Unmarshal([]byte(raw), &env); err != nil {
			t.Fatalf("command %v emitted invalid JSON (%v): %q (stderr=%q)", argv, err, raw, errOut.String())
		}
		for _, secret := range []string{"ref-alpha", "ref-beta", "go-keyring-base64", "access_token", "refresh_token"} {
			if strings.Contains(raw, secret) {
				t.Fatalf("command %v leaked secret marker %q in JSON output", argv, secret)
			}
		}
		return code, env, raw
	}

	// 1. list --json
	code, env, _ := runParseJSON("list", "--json")
	if code != 0 || !env.OK || env.Command != "list" || env.Schema != stateSchema {
		t.Fatalf("list --json unexpected: code=%d env=%+v", code, env)
	}
	data := env.Data.(map[string]any)
	if data["active"] != "alpha@example.test" || int(data["count"].(float64)) != 2 {
		t.Fatalf("list --json data mismatch: %+v", data)
	}

	// 2. status --json
	code, env, _ = runParseJSON("status", "--json")
	if code != 0 || !env.OK || env.Command != "status" {
		t.Fatalf("status --json unexpected: code=%d env=%+v", code, env)
	}
	sdata := env.Data.(map[string]any)
	if sdata["logged_in"] != true || sdata["managed"] != true {
		t.Fatalf("status --json data mismatch: %+v", sdata)
	}

	// 3. limits --json (cached, no network)
	code, env, _ = runParseJSON("limits", "--json")
	if code != 0 || !env.OK || env.Command != "limits" {
		t.Fatalf("limits --json unexpected: code=%d env=%+v", code, env)
	}

	// 4. switch <acct> --no-restart-ide --json
	code, env, _ = runParseJSON("switch", "beta@example.test", "--no-restart-ide", "--json")
	if code != 0 || !env.OK || env.Command != "switch" {
		t.Fatalf("switch --json unexpected: code=%d env=%+v", code, env)
	}
	sw := env.Data.(map[string]any)
	if sw["switched"] != true || sw["from"] != "alpha@example.test" || sw["to"] != "beta@example.test" {
		t.Fatalf("switch --json data mismatch: %+v", sw)
	}

	// 5. next --no-restart-ide --json rotates back to alpha@example.test
	code, env, _ = runParseJSON("next", "--no-restart-ide", "--json")
	if code != 0 || !env.OK || env.Command != "next" {
		t.Fatalf("next --json unexpected: code=%d env=%+v", code, env)
	}
	nx := env.Data.(map[string]any)
	if nx["switched"] != true || nx["to"] != "alpha@example.test" {
		t.Fatalf("next --json data mismatch: %+v", nx)
	}

	// 6. Verify human output remains intact when --json is omitted.
	out.Reset()
	if c := app.Run(ctx, []string{"status"}); c != 0 || !strings.Contains(out.String(), "Active Account:") {
		t.Fatalf("human status regressed: code=%d out=%q", c, out.String())
	}
}
