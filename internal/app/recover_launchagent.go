package app

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

const (
	recoverLaunchAgentLabel  = "com.agy-swap.recover"
	watchdogLaunchAgentLabel = "com.agy-swap.watchdog"
)

func resolveLaunchAgentExePath() string {
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		if resolved, evalErr := filepath.EvalSymlinks(exe); evalErr == nil && strings.TrimSpace(resolved) != "" {
			return resolved
		}
		return exe
	}
	return "agy-swap"
}

func xmlEscapeString(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func buildLaunchAgentPlistXML(label string, programArgs []string, runAtLoad, keepAlive bool, stdoutPath, stderrPath string, envVars map[string]string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n")
	b.WriteString("<dict>\n")
	b.WriteString("\t<key>Label</key>\n")
	fmt.Fprintf(&b, "\t<string>%s</string>\n", xmlEscapeString(label))
	b.WriteString("\t<key>ProgramArguments</key>\n")
	b.WriteString("\t<array>\n")
	for _, arg := range programArgs {
		fmt.Fprintf(&b, "\t\t<string>%s</string>\n", xmlEscapeString(arg))
	}
	b.WriteString("\t</array>\n")
	if len(envVars) > 0 {
		keys := make([]string, 0, len(envVars))
		for k := range envVars {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString("\t<key>EnvironmentVariables</key>\n")
		b.WriteString("\t<dict>\n")
		for _, k := range keys {
			v := envVars[k]
			if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
				continue
			}
			fmt.Fprintf(&b, "\t\t<key>%s</key>\n", xmlEscapeString(k))
			fmt.Fprintf(&b, "\t\t<string>%s</string>\n", xmlEscapeString(v))
		}
		b.WriteString("\t</dict>\n")
	}
	b.WriteString("\t<key>RunAtLoad</key>\n")
	if runAtLoad {
		b.WriteString("\t<true/>\n")
	} else {
		b.WriteString("\t<false/>\n")
	}
	b.WriteString("\t<key>KeepAlive</key>\n")
	if keepAlive {
		b.WriteString("\t<true/>\n")
	} else {
		b.WriteString("\t<false/>\n")
	}
	if strings.TrimSpace(stdoutPath) != "" {
		b.WriteString("\t<key>StandardOutPath</key>\n")
		fmt.Fprintf(&b, "\t<string>%s</string>\n", xmlEscapeString(stdoutPath))
	}
	if strings.TrimSpace(stderrPath) != "" {
		b.WriteString("\t<key>StandardErrorPath</key>\n")
		fmt.Fprintf(&b, "\t<string>%s</string>\n", xmlEscapeString(stderrPath))
	}
	b.WriteString("</dict>\n")
	b.WriteString("</plist>\n")
	return b.String()
}

func buildRecoverLaunchAgentPlist(home, binPath string, opts recoverOptions) string {
	if strings.TrimSpace(binPath) == "" {
		binPath = resolveLaunchAgentExePath()
	}
	args := []string{
		binPath,
		"recover",
		"--auto",
		"--max-slots", strconv.Itoa(opts.MaxSlots),
		"--max-age", opts.MaxAge.String(),
		"--idle-park", opts.IdlePark.String(),
		"--preflight-timeout", opts.PreflightTimeout.String(),
	}
	for _, wp := range opts.WaitPaths {
		if trimmed := strings.TrimSpace(wp); trimmed != "" {
			args = append(args, "--wait-path", trimmed)
		}
	}
	if strings.TrimSpace(opts.SysHoldBin) != "" {
		args = append(args, "--syshold-bin", strings.TrimSpace(opts.SysHoldBin))
	}
	var envVars map[string]string
	if pathVal := strings.TrimSpace(os.Getenv("PATH")); pathVal != "" {
		envVars = map[string]string{"PATH": pathVal}
	}
	logPath := ""
	if strings.TrimSpace(home) != "" {
		logPath = filepath.Join(home, "Library", "Logs", "agy-swap-recover.log")
	}
	return buildLaunchAgentPlistXML(recoverLaunchAgentLabel, args, true, false, logPath, logPath, envVars)
}

func buildWatchdogLaunchAgentPlist(home, binPath string, opts watchdogOptions) string {
	if strings.TrimSpace(binPath) == "" {
		binPath = resolveLaunchAgentExePath()
	}
	args := []string{
		binPath,
		"watchdog",
		"--interval", opts.Interval.String(),
		"--dwell", opts.Dwell.String(),
		"--swap-mb", strconv.FormatInt(opts.SwapMB, 10),
		"--idle-min", opts.IdleMin.String(),
	}
	if opts.ShutdownSimulators {
		args = append(args, "--shutdown-simulators")
	}
	if strings.TrimSpace(opts.SysHoldBin) != "" {
		args = append(args, "--syshold-bin", strings.TrimSpace(opts.SysHoldBin))
	}
	var envVars map[string]string
	if pathVal := strings.TrimSpace(os.Getenv("PATH")); pathVal != "" {
		envVars = map[string]string{"PATH": pathVal}
	}
	logPath := ""
	if strings.TrimSpace(home) != "" {
		logPath = filepath.Join(home, "Library", "Logs", "agy-swap-watchdog.log")
	}
	return buildLaunchAgentPlistXML(watchdogLaunchAgentLabel, args, true, true, logPath, logPath, envVars)
}

func defaultLaunchAgentPlistPath(home, label string) string {
	if strings.TrimSpace(home) == "" {
		return label + ".plist"
	}
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist")
}

func (a *Application) installLaunchAgentPlist(label, plistPath, xmlContent string, dryRun, noLoad bool) int {
	if dryRun {
		fmt.Fprint(a.Out, xmlContent)
		return 0
	}
	if strings.TrimSpace(plistPath) == "" {
		plistPath = defaultLaunchAgentPlistPath(a.paths.Home, label)
	}
	if err := os.MkdirAll(filepath.Dir(plistPath), 0o700); err != nil {
		fmt.Fprintf(a.Err, "agy-swap: create LaunchAgents dir: %v\n", err)
		return 1
	}
	if err := atomicWrite(plistPath, []byte(xmlContent), 0o600); err != nil {
		fmt.Fprintf(a.Err, "agy-swap: write plist %s: %v\n", plistPath, err)
		return 1
	}
	uid := os.Getuid()
	bootstrapCmd := fmt.Sprintf("launchctl bootout gui/%d/%s 2>/dev/null || true; launchctl bootstrap gui/%d %s", uid, label, uid, shellSingleQuote(plistPath))
	if noLoad || runtime.GOOS != "darwin" {
		fmt.Fprintf(a.Out, "Wrote LaunchAgent plist: %s\n", plistPath)
		if runtime.GOOS == "darwin" {
			fmt.Fprintf(a.Out, "Activate with:\n  %s\n", bootstrapCmd)
		}
		return 0
	}
	_ = exec.Command("launchctl", "bootout", fmt.Sprintf("gui/%d/%s", uid, label)).Run()
	out, err := exec.Command("launchctl", "bootstrap", fmt.Sprintf("gui/%d", uid), plistPath).CombinedOutput()
	if err != nil {
		fmt.Fprintf(a.Err, "agy-swap: wrote %s but launchctl bootstrap failed: %v (%s)\n", plistPath, err, strings.TrimSpace(string(out)))
		return 1
	}
	fmt.Fprintf(a.Out, "Installed and loaded LaunchAgent %s (%s)\n", label, plistPath)
	return 0
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
