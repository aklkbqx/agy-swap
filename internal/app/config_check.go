package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// Old encoders omitted false and zero. Keep presence separate from the
// effective settings so that an import can respect explicit preferences.
type preferenceFields struct {
	History struct {
		Enabled json.RawMessage `json:"enabled"`
	} `json:"history"`
	Policy struct {
		Minimum json.RawMessage `json:"min_remaining_pct"`
	} `json:"policy"`
	Swap struct {
		Threshold json.RawMessage `json:"switch_out_pct"`
	} `json:"auto_swap"`
}

func decodePreferences(data []byte, local *AppSettings) (AppSettings, preferenceFields, error) {
	var fields preferenceFields
	var doc map[string]json.RawMessage
	if json.Unmarshal(data, &doc) != nil || doc == nil {
		return AppSettings{}, fields, errors.New("expected a settings object")
	}
	for _, key := range []string{"history", "auto_swap", "policy"} {
		if string(doc[key]) == "null" {
			return AppSettings{}, fields, fmt.Errorf("%s must be an object", key)
		}
	}
	settings := defaultSettings()
	if err := json.Unmarshal(data, &settings); err != nil {
		return AppSettings{}, fields, err
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return AppSettings{}, fields, err
	}
	for _, v := range []json.RawMessage{fields.History.Enabled, fields.Policy.Minimum, fields.Swap.Threshold} {
		if string(v) == "null" {
			return AppSettings{}, fields, errors.New("preference cannot be null")
		}
	}
	// Resolve omitted keys before applying the switch-in safety margin.
	if local != nil {
		fields.mergeMissing(&settings, *local)
	}
	settings, err := normalizeSettings(settings)
	return settings, fields, err
}

func (f preferenceFields) mergeMissing(dst *AppSettings, local AppSettings) {
	if f.History.Enabled == nil {
		dst.History.Enabled = local.History.Enabled
	}
	if f.Policy.Minimum == nil {
		dst.Policy.MinRemainingPct = local.Policy.MinRemainingPct
	}
	if f.Swap.Threshold == nil {
		dst.AutoSwap.SwitchOutPct = local.AutoSwap.SwitchOutPct
	}
}

type configCheckRow struct {
	Key    string `json:"key"`
	Value  any    `json:"value"`
	Source string `json:"source"`
}

func preferenceCheck(key string, value any, field json.RawMessage) configCheckRow {
	source := "explicit"
	if field == nil {
		source = "default"
	}
	return configCheckRow{Key: key, Value: value, Source: source}
}

func (a *Application) cmdConfigCheck(opts extendedOptions) int {
	const cmd = "config check"
	data, err := os.ReadFile(a.paths.Settings)
	exists := !errors.Is(err, os.ErrNotExist)
	if !exists {
		data = []byte("{}")
	} else if err != nil {
		return a.extendedError(cmd, opts, errors.New("cannot read settings file"))
	}
	s, f, err := decodePreferences(data, nil)
	if err != nil {
		return a.extendedError(cmd, opts, errors.New("invalid settings file; check value types and allowed ranges"))
	}
	// The runtime clamps this threshold for compatibility. Diagnose the
	// saved value using the same limits as config set.
	if raw := f.Swap.Threshold; raw != nil {
		if err := setConfigValue(&s, "auto_swap.switch_out_pct", string(raw)); err != nil {
			return a.extendedError(cmd, opts, fmt.Errorf("auto_swap.switch_out_pct: %w", err))
		}
	}
	checks := []configCheckRow{
		preferenceCheck("history.enabled", s.History.Enabled, f.History.Enabled),
		preferenceCheck("policy.min_remaining_pct", s.Policy.MinRemainingPct, f.Policy.Minimum),
		preferenceCheck("auto_swap.switch_out_pct", s.AutoSwap.SwitchOutPct, f.Swap.Threshold),
	}
	if opts.JSON {
		return a.extendedResult(cmd, opts, map[string]any{"file_exists": exists, "checks": checks}, nil)
	}
	if !exists {
		fmt.Fprintln(a.Out, "No settings file. Using defaults.")
	}
	missing := false
	for _, row := range checks {
		value := fmt.Sprint(row.Value) + "%"
		if row.Key == "history.enabled" {
			value = "off"
			if s.History.Enabled {
				value = "on"
			}
		}
		fmt.Fprintf(a.Out, "%-25s %-5s %s\n", row.Key, value, row.Source)
		missing = missing || row.Source == "default"
	}
	if exists && missing {
		fmt.Fprintln(a.Out, "Missing settings use defaults. Previous values are unknown.")
	}
	fmt.Fprintln(a.Out, "To choose a value, run agy-swap config set KEY VALUE.")
	return 0
}
