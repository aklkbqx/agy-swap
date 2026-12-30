package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLegacyImportPreferences(t *testing.T) {
	type prefs struct {
		history     bool
		minPct, out int
	}
	local := prefs{false, 17, 9}
	for _, tc := range []struct {
		name, fields string
		merge        bool
		want         prefs
	}{
		{"replace", `,"settings":{"schema":1}`, false, prefs{true, 10, 5}},
		{"merge", `,"settings":{"schema":1}`, true, local},
		{"absent", "", false, local},
		{"explicit", `,"settings":{"schema":1,"history":{"enabled":false},"policy":{"min_remaining_pct":0},"auto_swap":{"switch_out_pct":0}}`, false, prefs{}},
		{"mixed", `,"settings":{"history":{"enabled":true},"policy":{"min_remaining_pct":0}}`, true, prefs{true, 0, 9}},
		{"threshold", `,"settings":{"auto_swap":{"switch_out_pct":0}}`, true, prefs{false, 17, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, _ := newPhaseTestApp(t)
			s := defaultSettings()
			s.History.Enabled, s.Policy.MinRemainingPct, s.AutoSwap.SwitchOutPct = local.history, local.minPct, local.out
			if err := a.store.SaveSettings(s); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "backup.json")
			if err := os.WriteFile(path, []byte(`{"schema":1,"accounts":{}`+tc.fields+"}"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := a.importBackup(context.Background(), path, "", tc.merge); err != nil {
				t.Fatal(err)
			}
			got, err := a.store.LoadSettings()
			if err != nil {
				t.Fatal(err)
			}
			if p := (prefs{got.History.Enabled, got.Policy.MinRemainingPct, got.AutoSwap.SwitchOutPct}); p != tc.want {
				t.Fatalf("got %+v want %+v", p, tc.want)
			}
		})
	}
}

func TestInspectConfig(t *testing.T) {
	a, out, errOut := newPhaseTestApp(t)
	check := func() int {
		out.Reset()
		errOut.Reset()
		return a.Run(context.Background(), []string{"config", "check", "--json"})
	}
	if check() != 0 || !strings.Contains(out.String(), `"file_exists":false`) {
		t.Fatalf("missing config: %s %s", out, errOut)
	}
	if _, err := os.Stat(a.paths.Settings); !os.IsNotExist(err) {
		t.Fatal("created settings")
	}
	if err := ensurePrivateDir(a.paths.ConfigDir); err != nil {
		t.Fatal(err)
	}
	body := `{"history":{"enabled":false},"auto_swap":{"switch_out_pct":0},"extra":"SENSITIVE"}`
	if err := os.WriteFile(a.paths.Settings, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	var r struct {
		Data struct {
			Checks []struct {
				Key, Source string
				Value       any
			}
		}
	}
	if check() != 0 || json.Unmarshal(out.Bytes(), &r) != nil || len(r.Data.Checks) != 3 || strings.Contains(out.String(), "SENSITIVE") {
		t.Fatalf("config check %s", out)
	}
	rows := r.Data.Checks
	if rows[0].Value != false || rows[0].Source != "explicit" || rows[1].Value != float64(10) || rows[1].Source != "default" || rows[2].Value != float64(0) || rows[2].Source != "explicit" {
		t.Fatal(rows)
	}
	if data, err := os.ReadFile(a.paths.Settings); err != nil || string(data) != body {
		t.Fatal("config modified")
	}
	for _, bad := range []string{`{"auto_swap":{"switch_out_pct":51}}`, `{"history":{"enabled":null}}`, `{"policy":{"min_remaining_pct":-1}}`, `{"policy":{"name":"SENSITIVE"}}`, `null`, `[`} {
		if err := os.WriteFile(a.paths.Settings, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if check() == 0 || strings.Contains(out.String()+errOut.String(), "SENSITIVE") {
			t.Fatalf("invalid config: %s", out)
		}
	}
}
func TestLegacyImportRejectsMalformedSettings(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	s := defaultSettings()
	s.History.Enabled = false
	if err := a.store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`{"history":null}`, `{"auto_swap":null}`, `{"policy":null}`, `{"schema":999}`, `null`, `[`} {
		path := filepath.Join(t.TempDir(), "bad.json")
		if err := os.WriteFile(path, []byte(`{"schema":1,"accounts":{},"settings":`+bad+"}"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := a.importBackup(context.Background(), path, "", false); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	got, err := a.loadSettings()
	if err != nil || got.History.Enabled {
		t.Fatal("malformed backup changed local settings")
	}
}
func TestLegacyImportMergeBeforeFloor(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	s := defaultSettings()
	s.AutoSwap.SwitchOutPct = 0
	if err := a.store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "backup.json")
	if err := os.WriteFile(path, []byte(`{"schema":1,"accounts":{},"settings":{"auto_swap":{"switch_in_pct":10}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.importBackup(context.Background(), path, "", true); err != nil {
		t.Fatal(err)
	}
	got, err := a.loadSettings()
	if err != nil || got.AutoSwap.SwitchOutPct != 0 || got.AutoSwap.SwitchInPct != 10 {
		t.Fatalf("out=%d in=%d err=%v", got.AutoSwap.SwitchOutPct, got.AutoSwap.SwitchInPct, err)
	}
}
