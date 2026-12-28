package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
	"unicode"
)

type sysHoldPaneInfo struct {
	PaneID            string            `json:"pane_id"`
	WorkspaceID       string            `json:"workspace_id"`
	WorkspaceName     string            `json:"workspace_name"`
	TabID             string            `json:"tab_id"`
	TabName           string            `json:"tab_name"`
	Agent             string            `json:"agent"`
	SessionState      string            `json:"session_state"`
	SessionID         string            `json:"session_id,omitempty"`
	StatusUpdatedAtMs int64             `json:"status_updated_at_ms,omitempty"`
	Cwd               string            `json:"cwd,omitempty"`
	FgName            string            `json:"fg_name,omitempty"`
	FgCwd             string            `json:"fg_cwd,omitempty"`
	Title             string            `json:"title,omitempty"`
	Exited            bool              `json:"exited,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
}

func (p sysHoldPaneInfo) isShellForeground() bool {
	fg := strings.ToLower(strings.TrimSpace(p.FgName))
	if fg == "" {
		return true
	}
	switch fg {
	case "sh", "bash", "zsh", "fish", "dash", "ksh", "nu", "pwsh", "login", "-zsh", "-bash":
		return true
	default:
		return false
	}
}

func (p sysHoldPaneInfo) isBareShell() bool {
	return !p.Exited && p.isShellForeground()
}

type recoverPaneDriver interface {
	ListPanes(ctx context.Context) ([]sysHoldPaneInfo, error)
	SendText(ctx context.Context, paneID, text string, enter bool) error
	CaptureScreen(ctx context.Context, paneID string, lines int) (string, error)
	SetPaneStatus(ctx context.Context, paneID, status, agent, sessionID, detail string, park bool) error
	Notify(ctx context.Context, title, body, level, group string) error
}

type sysHoldCLIDriver struct {
	home        string
	binOverride string
}

func newSysHoldCLIDriver(home, binOverride string) *sysHoldCLIDriver {
	return &sysHoldCLIDriver{
		home:        home,
		binOverride: binOverride,
	}
}

func (d *sysHoldCLIDriver) bin() (string, error) {
	bin := resolveSysHoldBinary(d.home, d.binOverride)
	if bin == "" {
		return "", errors.New("syshold CLI binary not found (set --syshold-bin or SYSHOLD_BIN)")
	}
	return bin, nil
}

func (d *sysHoldCLIDriver) runCommand(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	bin, err := d.bin()
	if err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bin, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return out, fmt.Errorf("syshold %s: %w (%s)", strings.Join(args, " "), err, msg)
		}
		return out, fmt.Errorf("syshold %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

func (d *sysHoldCLIDriver) ListPanes(ctx context.Context) ([]sysHoldPaneInfo, error) {
	out, err := d.runCommand(ctx, 4*time.Second, "pane", "list", "--json")
	if err != nil {
		return nil, err
	}
	var panes []sysHoldPaneInfo
	if err := json.Unmarshal(out, &panes); err != nil {
		return nil, fmt.Errorf("decode syshold pane list: %w", err)
	}
	return panes, nil
}

func (d *sysHoldCLIDriver) SendText(ctx context.Context, paneID, text string, enter bool) error {
	if strings.IndexFunc(text, unicode.IsControl) >= 0 {
		return errors.New("pane send text contains control characters")
	}
	enterFlag := "--enter=false"
	if enter {
		enterFlag = "--enter=true"
	}
	_, err := d.runCommand(ctx, 4*time.Second, "pane", "send", enterFlag, "--", paneID, text)
	return err
}

func (d *sysHoldCLIDriver) CaptureScreen(ctx context.Context, paneID string, lines int) (string, error) {
	if lines <= 0 {
		lines = 40
	}
	out, err := d.runCommand(ctx, 4*time.Second, "pane", "capture", "--lines", fmt.Sprintf("%d", lines), "--", paneID)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func paneStatusArgs(paneID, status, agent, sessionID, detail string, park bool) []string {
	args := []string{"pane", "status"}
	if park {
		args = append(args, "--park")
	}
	if strings.TrimSpace(agent) != "" {
		args = append(args, "--agent", strings.TrimSpace(agent))
	}
	if strings.TrimSpace(sessionID) != "" {
		args = append(args, "--session", strings.TrimSpace(sessionID))
	}
	if strings.TrimSpace(detail) != "" {
		args = append(args, "--detail", strings.TrimSpace(detail))
	}
	return append(args, "--", paneID, status)
}

func (d *sysHoldCLIDriver) SetPaneStatus(ctx context.Context, paneID, status, agent, sessionID, detail string, park bool) error {
	args := paneStatusArgs(paneID, status, agent, sessionID, detail, park)
	_, err := d.runCommand(ctx, 4*time.Second, args...)
	return err
}

func (d *sysHoldCLIDriver) Notify(ctx context.Context, title, body, level, group string) error {
	if _, err := d.bin(); err != nil {
		return nil // notifications are best-effort when syshold binary is absent
	}
	args := []string{"notify"}
	if strings.TrimSpace(title) != "" {
		args = append(args, "--title", strings.TrimSpace(title))
	}
	if strings.TrimSpace(body) != "" {
		args = append(args, "--body", strings.TrimSpace(body))
	}
	if strings.TrimSpace(level) != "" {
		args = append(args, "--level", strings.TrimSpace(level))
	}
	if strings.TrimSpace(group) != "" {
		args = append(args, "--group", strings.TrimSpace(group))
	}
	_, err := d.runCommand(ctx, 6*time.Second, args...)
	return err
}
