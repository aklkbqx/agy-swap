package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/aklkbqx/agy-swap/v3/internal/daemon/providers"
)

func validateHCAddress(addr string) (string, error) {
	return providers.ValidateCLIArg("terminal address", addr, true)
}

func validateHCLabel(key, val string) error {
	cleanKey, err := providers.ValidateCLIArg("label key", key, true)
	if err != nil {
		return err
	}
	if strings.ContainsAny(cleanKey, "=\t \r\n") {
		return fmt.Errorf("invalid label key %q", cleanKey)
	}
	return providers.RejectControlChars("label value", val)
}

// HCForeground models the `foreground` process descriptor returned by `hc get <addr> --json`.
type HCForeground struct {
	PID  int      `json:"pid,omitempty"`
	Name string   `json:"name,omitempty"`
	Argv []string `json:"argv,omitempty"`
	CWD  string   `json:"cwd,omitempty"`
}

// HCStatus decodes both the compact string form returned by `hc ls --json`
// (e.g. "idle", "working", "done") and the full object form returned by
// `hc get <addr> --json` (e.g. {"state":"idle","app":"antigravity","msg":"..."} or null).
type HCStatus struct {
	State string `json:"state,omitempty"` // OSC 7501: working, idle, blocked, done
	App   string `json:"app,omitempty"`
	Msg   string `json:"msg,omitempty"`
}

func (s *HCStatus) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*s = HCStatus{}
		return nil
	}
	if strings.HasPrefix(trimmed, "\"") {
		var state string
		if err := json.Unmarshal(data, &state); err != nil {
			return err
		}
		*s = HCStatus{State: state}
		return nil
	}
	type hcStatusAlias HCStatus
	var obj hcStatusAlias
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	*s = HCStatus(obj)
	return nil
}

// HCTerminal models `hc ls --json` compact summaries enriched with `hc get <addr> --json`.
type HCTerminal struct {
	Address    string            `json:"address"`
	ID         string            `json:"id,omitempty"`
	Agent      string            `json:"agent,omitempty"`
	State      string            `json:"state,omitempty"` // "live" | "finished"
	PID        int               `json:"pid,omitempty"`   // outer shell PID
	CWD        string            `json:"cwd,omitempty"`
	LastCWD    string            `json:"last_cwd,omitempty"`
	Foreground HCForeground      `json:"foreground,omitempty"`
	Status     HCStatus          `json:"status,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
}

// EffectiveID returns the canonical terminal address/ID.
func (t HCTerminal) EffectiveID() string {
	if s := strings.TrimSpace(t.Address); s != "" {
		return s
	}
	return strings.TrimSpace(t.ID)
}

// EffectivePID returns the active foreground agent PID when known, falling back
// to the outer terminal shell PID.
func (t HCTerminal) EffectivePID() int {
	if t.Foreground.PID > 0 {
		return t.Foreground.PID
	}
	return t.PID
}

// EffectiveCWD returns the freshest known working directory for the terminal.
func (t HCTerminal) EffectiveCWD() string {
	for _, cand := range []string{t.Foreground.CWD, t.LastCWD, t.CWD} {
		if s := strings.TrimSpace(cand); s != "" {
			return s
		}
	}
	return ""
}

// IsIdleShell reports whether the foreground process is an interactive shell
// (e.g. after an agent exited cleanly to unix_agent_argv's persistent shell).
func (t HCTerminal) IsIdleShell() bool {
	fg := strings.ToLower(strings.TrimSpace(t.Foreground.Name))
	switch fg {
	case "", "zsh", "-zsh", "bash", "-bash", "fish", "sh", "login":
		return true
	default:
		return false
	}
}

// IsTurnBoundary reports whether OSC 7501 or foreground status indicates the
// agent is idle at a safe turn boundary (NOT actively streaming/working).
func (t HCTerminal) IsTurnBoundary() bool {
	st := strings.ToLower(strings.TrimSpace(t.Status.State))
	if st == "working" || st == "running" {
		return false
	}
	if st == "idle" || st == "done" || st == "ready" || st == "waiting" {
		return true
	}
	return t.IsIdleShell()
}

// HCClient abstracts all interactions with `herdr-core` (`hc`) so the
// turn-boundary supervisor and handoff engine are 100% unit-testable.
type HCClient interface {
	Available() bool
	ListTerminals(ctx context.Context) ([]HCTerminal, error)
	GetTerminal(ctx context.Context, addr string) (HCTerminal, error)
	SetLabels(ctx context.Context, addr string, labels map[string]string) error
	Send(ctx context.Context, addr, text string) error
	Interrupt(ctx context.Context, addr string) error
	Read(ctx context.Context, addr string, lines int) (string, error)
	RunBackground(ctx context.Context, cwd string, argv []string, labels map[string]string) (string, error)
}

// ExecHCClient invokes the local `hc` binary over OS subprocesses.
type ExecHCClient struct {
	bin    string
	runner providers.CommandRunner
}

func NewExecHCClient(bin string, runner providers.CommandRunner) *ExecHCClient {
	if runner == nil {
		runner = providers.OSCommandRunner{}
	}
	return &ExecHCClient{bin: bin, runner: runner}
}

func (c *ExecHCClient) resolveBin() (string, error) {
	if strings.TrimSpace(c.bin) != "" {
		return c.bin, nil
	}
	if c.runner == nil {
		return "", errors.New("command runner unavailable")
	}
	return c.runner.LookPath("hc")
}

func (c *ExecHCClient) Available() bool {
	_, err := c.resolveBin()
	return err == nil
}

func (c *ExecHCClient) ListTerminals(ctx context.Context) ([]HCTerminal, error) {
	bin, err := c.resolveBin()
	if err != nil {
		return nil, err
	}
	stdout, stderr, code, runErr := c.runner.Run(ctx, bin, "ls", "--json")
	if runErr != nil || code != 0 {
		return nil, fmt.Errorf("hc ls failed (exit %d): %s", code, strings.TrimSpace(string(stderr)))
	}
	summaries, err := parseHCLSOutput(stdout)
	if err != nil {
		return nil, err
	}
	return c.enrichLiveTerminals(ctx, summaries), nil
}

func parseHCLSOutput(stdout []byte) ([]HCTerminal, error) {
	var list []HCTerminal
	if err := json.Unmarshal(stdout, &list); err == nil {
		return list, nil
	}
	var wrapped struct {
		Terminals []HCTerminal `json:"terminals"`
	}
	if err := json.Unmarshal(stdout, &wrapped); err != nil {
		return nil, fmt.Errorf("parse hc ls --json: %w", err)
	}
	return wrapped.Terminals, nil
}

func (c *ExecHCClient) enrichLiveTerminals(ctx context.Context, summaries []HCTerminal) []HCTerminal {
	live := make([]HCTerminal, 0, len(summaries))
	for _, s := range summaries {
		if strings.EqualFold(strings.TrimSpace(s.State), "finished") {
			continue
		}
		if s.EffectiveID() == "" {
			continue
		}
		live = append(live, s)
	}
	if len(live) == 0 {
		return []HCTerminal{}
	}

	out := make([]HCTerminal, len(live))
	copy(out, live)

	const maxConcurrentGets = 4
	sem := make(chan struct{}, maxConcurrentGets)
	var wg sync.WaitGroup
	for i, summary := range live {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, s HCTerminal) {
			defer wg.Done()
			defer func() { <-sem }()
			full, err := c.GetTerminal(ctx, s.EffectiveID())
			if err != nil {
				// Best-effort enrichment: keep compact summary if terminal closed or remote is unreachable.
				return
			}
			if full.Agent == "" {
				full.Agent = s.Agent
			}
			if full.State == "" {
				full.State = s.State
			}
			if full.Status.State == "" && s.Status.State != "" {
				full.Status.State = s.Status.State
			}
			out[idx] = full
		}(i, summary)
	}
	wg.Wait()
	return out
}

func (c *ExecHCClient) GetTerminal(ctx context.Context, addr string) (HCTerminal, error) {
	cleanAddr, err := validateHCAddress(addr)
	if err != nil {
		return HCTerminal{}, err
	}
	bin, err := c.resolveBin()
	if err != nil {
		return HCTerminal{}, err
	}
	stdout, stderr, code, runErr := c.runner.Run(ctx, bin, "get", cleanAddr, "--json")
	if runErr != nil || code != 0 {
		return HCTerminal{}, fmt.Errorf("hc get %s failed (exit %d): %s", addr, code, strings.TrimSpace(string(stderr)))
	}
	var term HCTerminal
	if err := json.Unmarshal(stdout, &term); err != nil {
		return HCTerminal{}, fmt.Errorf("parse hc get --json: %w", err)
	}
	return term, nil
}

func (c *ExecHCClient) SetLabels(ctx context.Context, addr string, labels map[string]string) error {
	if len(labels) == 0 {
		return nil
	}
	cleanAddr, err := validateHCAddress(addr)
	if err != nil {
		return err
	}
	bin, err := c.resolveBin()
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		if err := validateHCLabel(k, labels[k]); err != nil {
			return err
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	args := make([]string, 0, 2+len(keys))
	args = append(args, "label", cleanAddr)
	for _, k := range keys {
		args = append(args, fmt.Sprintf("%s=%s", k, labels[k]))
	}
	_, stderr, code, runErr := c.runner.Run(ctx, bin, args...)
	if runErr != nil || code != 0 {
		return fmt.Errorf("hc label failed (exit %d): %s", code, strings.TrimSpace(string(stderr)))
	}
	return nil
}

func (c *ExecHCClient) Send(ctx context.Context, addr, text string) error {
	cleanAddr, err := validateHCAddress(addr)
	if err != nil {
		return err
	}
	if validateErr := providers.RejectControlChars("hc send text", text); validateErr != nil {
		return validateErr
	}
	bin, err := c.resolveBin()
	if err != nil {
		return err
	}
	_, stderr, code, runErr := c.runner.Run(ctx, bin, "send", cleanAddr, "--", text)
	if runErr != nil || code != 0 {
		return fmt.Errorf("hc send failed (exit %d): %s", code, strings.TrimSpace(string(stderr)))
	}
	return nil
}

func (c *ExecHCClient) Interrupt(ctx context.Context, addr string) error {
	cleanAddr, err := validateHCAddress(addr)
	if err != nil {
		return err
	}
	bin, err := c.resolveBin()
	if err != nil {
		return err
	}
	_, stderr, code, runErr := c.runner.Run(ctx, bin, "interrupt", cleanAddr)
	if runErr != nil || code != 0 {
		return fmt.Errorf("hc interrupt failed (exit %d): %s", code, strings.TrimSpace(string(stderr)))
	}
	return nil
}

func (c *ExecHCClient) Read(ctx context.Context, addr string, lines int) (string, error) {
	cleanAddr, err := validateHCAddress(addr)
	if err != nil {
		return "", err
	}
	bin, err := c.resolveBin()
	if err != nil {
		return "", err
	}
	if lines <= 0 {
		lines = 40
	}
	stdout, stderr, code, runErr := c.runner.Run(ctx, bin, "read", cleanAddr, "--lines", fmt.Sprintf("%d", lines))
	if runErr != nil || code != 0 {
		return "", fmt.Errorf("hc read failed (exit %d): %s", code, strings.TrimSpace(string(stderr)))
	}
	return string(stdout), nil
}

func (c *ExecHCClient) RunBackground(ctx context.Context, cwd string, argv []string, labels map[string]string) (string, error) {
	bin, err := c.resolveBin()
	if err != nil {
		return "", err
	}
	if len(argv) == 0 {
		return "", errors.New("hc run requires non-empty argv")
	}
	args := []string{"run", "--bg", "--keep", "--json"}
	if strings.TrimSpace(cwd) != "" {
		if err := providers.RejectControlChars("cwd", cwd); err != nil {
			return "", err
		}
		args = append(args, "--cwd", cwd)
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		if err := validateHCLabel(k, labels[k]); err != nil {
			return "", err
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "--label", fmt.Sprintf("%s=%s", k, labels[k]))
	}
	args = append(args, "--")
	args = append(args, argv...)
	stdout, stderr, code, runErr := c.runner.Run(ctx, bin, args...)
	if runErr != nil || code != 0 {
		return "", fmt.Errorf("hc run failed (exit %d): %s", code, strings.TrimSpace(string(stderr)))
	}
	return parseHCRunTerminalID(stdout), nil
}

func parseHCRunTerminalID(stdout []byte) string {
	trimmed := strings.TrimSpace(string(stdout))
	if trimmed == "" {
		return ""
	}
	var obj struct {
		Address  string `json:"address"`
		Terminal string `json:"terminal"`
		ID       string `json:"id"`
	}
	if err := json.Unmarshal([]byte(trimmed), &obj); err == nil {
		for _, cand := range []string{obj.Address, obj.Terminal, obj.ID} {
			if s := strings.TrimSpace(cand); s != "" {
				return s
			}
		}
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return ""
	}
	return fields[len(fields)-1]
}
