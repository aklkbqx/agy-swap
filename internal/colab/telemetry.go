package colab

import (
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	maxCodeInspectBytes   = 4096
	keepaliveTailBytes    = 32 * 1024
	defaultWarmVRAMMiB    = 1500.0
	defaultBusyUtilPct    = 20.0
	defaultActiveWindow   = 5 * time.Minute
	maxActivitySummaryLen = 64
)

var (
	reQueryGPUFlags = regexp.MustCompile(`--query-gpu=([^\s'"]+)`)
	reBracketGPU    = regexp.MustCompile(`(?i)\bgpu\s*=\s*\[([^\]]+)\]`)
	rePrefixGPU     = regexp.MustCompile(`(?i)^(?:gpu\s*[:=]\s*)(.+)$`)
	reKVUtil        = regexp.MustCompile(`(?i)\b(?:gpu_)?util(?:ization)?\s*[:=]\s*([0-9]+(?:\.[0-9]+)?)\s*%?`)
	reKVMem         = regexp.MustCompile(`(?i)\b(?:mem|vram)\s*[:=]\s*([0-9]+(?:\.[0-9]+)?)\s*(mib|mb|gib|gb)?\s*/\s*([0-9]+(?:\.[0-9]+)?)\s*(mib|mb|gib|gb)?`)
	reKVTemp        = regexp.MustCompile(`(?i)\btemp(?:erature)?\s*[:=]\s*([0-9]+(?:\.[0-9]+)?)\s*(?:°?\s*c)?`)
	reKVPower       = regexp.MustCompile(`(?i)\b(?:power|pwr)\s*[:=]\s*([0-9]+(?:\.[0-9]+)?)\s*w?`)
	reTableModel    = regexp.MustCompile(`\|\s*\d+\s+([^|]+?)\s+(?:On|Off|N/A)\s*\|`)
	reTableMetrics  = regexp.MustCompile(`\|\s*(?:[0-9]+%|N/A)\s+(?:([0-9]+)C|N/A)\s+\S+\s+(?:([0-9]+(?:\.[0-9]+)?)W|N/A)\s*/\s*(?:[0-9]+(?:\.[0-9]+)?W|N/A)\s*\|\s*(?:([0-9]+)MiB|N/A)\s*/\s*(?:([0-9]+)MiB|N/A)\s*\|\s*(?:([0-9]+)%|N/A)`)
	reLineTimestamp = regexp.MustCompile(`(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?)`)
	reUnixHomePath  = regexp.MustCompile(`/(?:home|Users)/[^/\s'"]+`)
	reWinUserPath   = regexp.MustCompile(`(?i)[A-Z]:\\Users\\[^\\\s'"]+`)
)

func isSafeHistorySessionName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, "/\\\x00") || strings.Contains(name, "..") {
		return false
	}
	return filepath.Base(name) == name
}

func openRegularFileReadOnly(path string) (*os.File, os.FileInfo, error) {
	info, lstatErr := os.Lstat(path)
	if lstatErr != nil {
		return nil, nil, lstatErr
	}
	if !info.Mode().IsRegular() {
		return nil, nil, os.ErrInvalid
	}
	f, openErr := os.Open(path)
	if openErr != nil {
		return nil, nil, openErr
	}
	statInfo, statErr := f.Stat()
	if statErr != nil || !statInfo.Mode().IsRegular() || !os.SameFile(info, statInfo) {
		_ = f.Close()
		return nil, nil, os.ErrInvalid
	}
	return f, statInfo, nil
}

// ParseNvidiaSMISample extracts normalized GPU telemetry from common nvidia-smi output formats.
func ParseNvidiaSMISample(text string, queryCode string) map[string]any {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	if len(queryCode) > maxCodeInspectBytes {
		queryCode = queryCode[:maxCodeInspectBytes]
	}

	if fields := extractQueryGPUFields(queryCode); len(fields) > 0 {
		if sample := parseQueryCSV(trimmed, fields); len(sample) > 0 {
			return sample
		}
	}
	if sample := parseHeaderAwareCSV(trimmed); len(sample) > 0 {
		return sample
	}
	if sample := parseNvidiaSMITable(trimmed); len(sample) > 0 {
		return sample
	}

	lines := strings.Split(trimmed, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		if sample := parseSingleLineSample(line, queryCode); len(sample) > 0 {
			return sample
		}
	}
	return nil
}

// CollectGPULoad gathers passive local GPU load telemetry from history JSONL, keepalive logs, and session metadata.
func CollectGPULoad(rental GPURental, historyDir string, now time.Time, staleAfter time.Duration) GPULoadInfo {
	if staleAfter <= 0 {
		staleAfter = DefaultStaleAfter
	}
	nowUTC := now.UTC()

	var info GPULoadInfo
	info.Status = "unknown"
	info.TelemetrySource = "none"

	var sample map[string]any
	var sampleAt time.Time

	if historyDir != "" && isSafeHistorySessionName(rental.SessionName) {
		histPath := filepath.Join(historyDir, rental.SessionName+".jsonl")
		histSample, histSampleAt, actSummary, actAt := scanHistoryTail(histPath)
		if len(histSample) > 0 {
			sample = histSample
			sampleAt = histSampleAt
			info.TelemetrySource = "history"
		}
		if actSummary != "" {
			info.LastActivity = actSummary
		}
		if !actAt.IsZero() {
			info.LastActivityAtUTC = actAt.UTC().Format(time.RFC3339)
		}
	}

	if rental.KeepaliveLog != "" {
		kaSample, kaAt := scanKeepaliveTail(rental.KeepaliveLog)
		if len(kaSample) > 0 && (len(sample) == 0 || (!kaAt.IsZero() && (sampleAt.IsZero() || kaAt.After(sampleAt)))) {
			sample = kaSample
			sampleAt = kaAt
			info.TelemetrySource = "keepalive_log"
		}
		if info.LastActivityAtUTC == "" && !kaAt.IsZero() {
			info.LastActivityAtUTC = kaAt.UTC().Format(time.RFC3339)
		}
		if info.LastActivity == "" && len(kaSample) > 0 {
			info.LastActivity = "keepalive heartbeat"
		}
	}

	if execTime, ok := ParseTimestampUTC(rental.LastExecAt, true); ok {
		histActAt, histHasAct := ParseTimestampUTC(info.LastActivityAtUTC, false)
		if !histHasAct || execTime.After(histActAt) {
			info.LastActivityAtUTC = execTime.UTC().Format(time.RFC3339)
			if target := sanitizeActivityTarget(rental.LastExecTarget); target != "" {
				info.LastActivity = "exec " + target
			}
		}
	}

	if info.LastActivity == "" && rental.Running != "" {
		info.LastActivity = sanitizeActivityText(rental.Running)
	}
	if info.TelemetrySource == "none" && (rental.LastExecAt != "" || rental.Running != "") {
		info.TelemetrySource = "sessions_only"
	}

	applyTelemetrySample(&info, sample, sampleAt)
	if info.GPUModel == "" && rental.GPUType != "" {
		info.GPUModel = rental.GPUType
	}

	classifyGPULoad(&info, rental, nowUTC, staleAfter)
	return info
}

func applyTelemetrySample(info *GPULoadInfo, sample map[string]any, sampleAt time.Time) {
	if len(sample) == 0 {
		return
	}
	if model, ok := sample["gpu_model"].(string); ok && model != "" {
		info.GPUModel = model
	}
	if util, ok := sample["gpu_util_pct"].(float64); ok {
		v := util
		info.GPUUtilPct = &v
	}
	if used, ok := sample["vram_used_mib"].(float64); ok {
		v := used
		info.VRAMUsedMiB = &v
	}
	if total, ok := sample["vram_total_mib"].(float64); ok {
		v := total
		info.VRAMTotalMiB = &v
	}
	if temp, ok := sample["temp_c"].(float64); ok {
		v := temp
		info.TempC = &v
	}
	if power, ok := sample["power_w"].(float64); ok {
		v := power
		info.PowerW = &v
	}
	if !sampleAt.IsZero() {
		info.ObservedAtUTC = sampleAt.UTC().Format(time.RFC3339)
	}
}

func classifyGPULoad(info *GPULoadInfo, rental GPURental, nowUTC time.Time, staleAfter time.Duration) {
	var refTime time.Time
	if obs, hasObs := ParseTimestampUTC(info.ObservedAtUTC, false); hasObs {
		refTime = obs
	} else if act, hasAct := ParseTimestampUTC(info.LastActivityAtUTC, false); hasAct {
		refTime = act
	}

	if !refTime.IsZero() {
		age := nowUTC.Sub(refTime)
		if age < 0 {
			age = 0
		}
		if age > staleAfter {
			info.Stale = true
		}
	}

	if strings.TrimSpace(rental.Running) != "" {
		info.Status = "busy"
		return
	}

	hasTelemetry := info.GPUUtilPct != nil || info.VRAMUsedMiB != nil || info.TempC != nil || info.PowerW != nil
	if hasTelemetry && !info.Stale {
		if info.GPUUtilPct != nil && *info.GPUUtilPct >= defaultBusyUtilPct {
			info.Status = "busy"
			return
		}
		if info.VRAMUsedMiB != nil && *info.VRAMUsedMiB >= defaultWarmVRAMMiB {
			info.Status = "warm"
			return
		}
		if info.GPUUtilPct != nil && *info.GPUUtilPct > 0 {
			info.Status = "active"
			return
		}
		if act, ok := ParseTimestampUTC(info.LastActivityAtUTC, false); ok {
			actAge := nowUTC.Sub(act)
			if actAge >= 0 && actAge <= defaultActiveWindow {
				info.Status = "active"
				return
			}
		}
		info.Status = "idle"
		return
	}

	if info.Stale {
		info.Status = "stale"
		return
	}

	if act, ok := ParseTimestampUTC(info.LastActivityAtUTC, false); ok {
		actAge := nowUTC.Sub(act)
		if actAge >= 0 && actAge <= defaultActiveWindow {
			info.Status = "active"
		} else {
			info.Status = "idle"
		}
		return
	}

	info.Status = "unknown"
}

type historyRecord struct {
	EventType string `json:"event_type"`
	Timestamp string `json:"timestamp"`
	Code      string `json:"code"`
	Op        string `json:"op"`
	Local     string `json:"local"`
	Remote    string `json:"remote"`
	Reason    string `json:"reason"`
	Outputs   any    `json:"outputs"`
}

func scanHistoryTail(path string) (map[string]any, time.Time, string, time.Time) {
	f, statInfo, openErr := openRegularFileReadOnly(path)
	if openErr != nil {
		return nil, time.Time{}, "", time.Time{}
	}
	defer func() { _ = f.Close() }()

	if statInfo.Size() == 0 {
		return nil, time.Time{}, "", time.Time{}
	}
	fileSize := statInfo.Size()

	windows := []int64{256 * 1024, 1024 * 1024, MaxHistoryTailBytes}
	var bestActivity string
	var bestActTime time.Time

	for _, win := range windows {
		offset := int64(0)
		if fileSize > win {
			offset = fileSize - win
		}
		bufSize := fileSize - offset
		buf := make([]byte, bufSize)
		n, readErr := f.ReadAt(buf, offset)
		if readErr != nil && readErr != io.EOF {
			return nil, time.Time{}, bestActivity, bestActTime
		}
		content := string(buf[:n])
		if offset > 0 {
			if nl := strings.IndexByte(content, '\n'); nl >= 0 {
				content = content[nl+1:]
			} else {
				content = ""
			}
		}

		lines := strings.Split(content, "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			line := strings.TrimSpace(lines[i])
			if line == "" {
				continue
			}
			var rec historyRecord
			if parseErr := json.Unmarshal([]byte(line), &rec); parseErr != nil {
				continue
			}

			recTime, hasTime := ParseTimestampUTC(rec.Timestamp, false)
			if bestActivity == "" {
				if summary := summarizeHistoryRecord(rec); summary != "" {
					bestActivity = summary
					if hasTime {
						bestActTime = recTime
					}
				}
			}

			codePrefix := rec.Code
			if len(codePrefix) > maxCodeInspectBytes {
				codePrefix = codePrefix[:maxCodeInspectBytes]
			}
			outText := extractHistoryOutputsText(rec.Outputs)
			if outText != "" {
				if sample := ParseNvidiaSMISample(outText, codePrefix); len(sample) > 0 {
					return sample, recTime, bestActivity, bestActTime
				}
			}
		}

		if offset == 0 {
			break
		}
	}
	return nil, time.Time{}, bestActivity, bestActTime
}

func scanKeepaliveTail(path string) (map[string]any, time.Time) {
	f, statInfo, openErr := openRegularFileReadOnly(path)
	if openErr != nil {
		return nil, time.Time{}
	}
	defer func() { _ = f.Close() }()

	if statInfo.Size() == 0 {
		return nil, time.Time{}
	}

	fileSize := statInfo.Size()
	offset := int64(0)
	if fileSize > keepaliveTailBytes {
		offset = fileSize - keepaliveTailBytes
	}
	buf := make([]byte, fileSize-offset)
	n, readErr := f.ReadAt(buf, offset)
	if readErr != nil && readErr != io.EOF {
		return nil, time.Time{}
	}
	content := string(buf[:n])
	if offset > 0 {
		if nl := strings.IndexByte(content, '\n'); nl >= 0 {
			content = content[nl+1:]
		} else {
			content = ""
		}
	}

	lines := strings.Split(content, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		if sample := ParseNvidiaSMISample(line, ""); len(sample) > 0 {
			var ts time.Time
			if m := reLineTimestamp.FindStringSubmatch(line); len(m) > 1 {
				if parsed, ok := ParseTimestampUTC(m[1], true); ok {
					ts = parsed
				}
			}
			return sample, ts
		}
	}
	return nil, time.Time{}
}

func extractHistoryOutputsText(outputs any) string {
	switch typed := outputs.(type) {
	case string:
		return typed
	case []any:
		var sb strings.Builder
		for _, item := range typed {
			switch elem := item.(type) {
			case string:
				if sb.Len() > 0 {
					sb.WriteByte('\n')
				}
				sb.WriteString(elem)
			case map[string]any:
				if txt, ok := elem["text"].(string); ok && txt != "" {
					if sb.Len() > 0 {
						sb.WriteByte('\n')
					}
					sb.WriteString(txt)
				}
			}
		}
		return sb.String()
	default:
		return ""
	}
}

func summarizeHistoryRecord(rec historyRecord) string {
	switch {
	case rec.Op != "":
		target := sanitizeActivityTarget(rec.Remote)
		if target == "" {
			target = sanitizeActivityTarget(rec.Local)
		}
		if target != "" {
			return sanitizeActivityText(rec.Op + " " + target)
		}
		return sanitizeActivityText(rec.Op)
	case rec.Code != "":
		code := rec.Code
		if len(code) > maxCodeInspectBytes {
			code = code[:maxCodeInspectBytes]
		}
		for _, rawLine := range strings.Split(code, "\n") {
			line := strings.TrimSpace(rawLine)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			return sanitizeActivityText("code: " + line)
		}
		return "execution"
	case rec.Reason != "":
		return sanitizeActivityText(rec.EventType + ": " + rec.Reason)
	case rec.EventType != "":
		return sanitizeActivityText(rec.EventType)
	default:
		return ""
	}
}

func sanitizeActivityTarget(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	trimmed = scrubInlineSecrets(trimmed)
	if strings.Contains(trimmed, "/") || strings.Contains(trimmed, `\`) {
		slash := strings.ReplaceAll(trimmed, `\`, "/")
		base := filepath.Base(slash)
		if base != "." && base != "/" && base != "" {
			return base
		}
	}
	return trimmed
}

func sanitizeActivityText(raw string) string {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return ""
	}
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	cleaned = scrubInlineSecrets(cleaned)
	cleaned = reUnixHomePath.ReplaceAllString(cleaned, "~")
	cleaned = reWinUserPath.ReplaceAllString(cleaned, "~")
	if runes := []rune(cleaned); len(runes) > maxActivitySummaryLen {
		cleaned = string(runes[:maxActivitySummaryLen-3]) + "..."
	}
	return cleaned
}

func parseSingleLineSample(line string, queryCode string) map[string]any {
	if strings.HasPrefix(line, "{") && strings.HasSuffix(line, "}") {
		if sample := parseJSONLineSample(line, queryCode); len(sample) > 0 {
			return sample
		}
	}

	if m := reBracketGPU.FindStringSubmatch(line); len(m) > 1 {
		if sample := parseBracketOrCSVTokens(m[1], ""); len(sample) > 0 {
			return sample
		}
	}

	if m := rePrefixGPU.FindStringSubmatch(line); len(m) > 1 {
		if sample := parseBracketOrCSVTokens(m[1], queryCode); len(sample) > 0 {
			return sample
		}
	}

	if sample := parseKVSample(line); len(sample) > 0 {
		return sample
	}

	if strings.Contains(line, ",") {
		if sample := parseBracketOrCSVTokens(line, queryCode); len(sample) > 0 {
			return sample
		}
	}
	return nil
}

func parseJSONLineSample(line string, queryCode string) map[string]any {
	var obj map[string]any
	if unmarshalErr := json.Unmarshal([]byte(line), &obj); unmarshalErr != nil {
		return nil
	}
	for _, key := range []string{"gpu", "nvidia_smi", "stdout", "text", "msg"} {
		if val, ok := obj[key].(string); ok && strings.TrimSpace(val) != "" {
			if sample := ParseNvidiaSMISample(val, queryCode); len(sample) > 0 {
				return sample
			}
		}
	}
	out := make(map[string]any)
	if model, ok := obj["gpu_model"].(string); ok && model != "" {
		out["gpu_model"] = model
	}
	for _, numKey := range []string{"gpu_util_pct", "vram_used_mib", "vram_total_mib", "temp_c", "power_w"} {
		if f, ok := obj[numKey].(float64); ok {
			out[numKey] = f
		}
	}
	if len(out) > 0 {
		return out
	}
	return nil
}

func extractQueryGPUFields(queryCode string) []string {
	m := reQueryGPUFlags.FindStringSubmatch(queryCode)
	if len(m) < 2 {
		return nil
	}
	parts := strings.Split(m[1], ",")
	var fields []string
	for _, p := range parts {
		f := strings.ToLower(strings.TrimSpace(p))
		if f != "" {
			fields = append(fields, f)
		}
	}
	return fields
}

func parseHeaderAwareCSV(text string) map[string]any {
	lines := strings.Split(text, "\n")
	var latest map[string]any
	for i := 0; i < len(lines)-1; i++ {
		hdr := strings.TrimSpace(lines[i])
		if hdr == "" || !strings.Contains(hdr, ",") {
			continue
		}
		lower := strings.ToLower(hdr)
		if !strings.Contains(lower, "memory.used") && !strings.Contains(lower, "utilization.gpu") && !strings.Contains(lower, "temperature.gpu") {
			continue
		}
		fields := splitCSVTrimmed(lower)
		for j := i + 1; j < len(lines); j++ {
			data := strings.TrimSpace(lines[j])
			if data == "" {
				continue
			}
			dl := strings.ToLower(data)
			if strings.Contains(dl, "memory.used") || strings.Contains(dl, "utilization.gpu") || strings.Contains(dl, "temperature.gpu") {
				break
			}
			if sample := mapCSVByFields(data, fields); len(sample) > 0 {
				latest = sample
				continue
			}
			break
		}
	}
	return latest
}

func parseQueryCSV(text string, fields []string) map[string]any {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		if strings.Contains(lower, "utilization.gpu") || strings.Contains(lower, "memory.used") {
			continue
		}
		if strings.HasPrefix(line, "{") && strings.HasSuffix(line, "}") {
			if sample := parseJSONLineSample(line, "--query-gpu="+strings.Join(fields, ",")); len(sample) > 0 {
				return sample
			}
			continue
		}
		if m := rePrefixGPU.FindStringSubmatch(line); len(m) > 1 {
			line = m[1]
		}
		if sample := mapCSVByFields(line, fields); len(sample) > 0 {
			return sample
		}
	}
	return nil
}

func mapCSVByFields(line string, fields []string) map[string]any {
	vals := splitCSVTrimmed(line)
	if len(vals) < 2 || len(vals) < len(fields) {
		return nil
	}
	out := make(map[string]any)
	var memUsed, memFree, memTotal float64
	var hasUsed, hasFree, hasTotal bool

	for idx, rawField := range fields {
		field := rawField
		if bracket := strings.IndexByte(field, '['); bracket >= 0 {
			field = strings.TrimSpace(field[:bracket])
		}
		raw := vals[idx]
		if raw == "" || strings.EqualFold(raw, "[N/A]") || strings.EqualFold(raw, "N/A") {
			continue
		}
		switch field {
		case "name", "gpu_name":
			out["gpu_model"] = raw
		case "utilization.gpu":
			if f, ok := parseNumberToken(raw, "%"); ok {
				out["gpu_util_pct"] = f
			}
		case "memory.used":
			if f, ok := parseMemoryMiB(raw); ok {
				memUsed = f
				hasUsed = true
			}
		case "memory.free":
			if f, ok := parseMemoryMiB(raw); ok {
				memFree = f
				hasFree = true
			}
		case "memory.total":
			if f, ok := parseMemoryMiB(raw); ok {
				memTotal = f
				hasTotal = true
			}
		case "temperature.gpu":
			if f, ok := parseNumberToken(raw, "c"); ok {
				out["temp_c"] = f
			}
		case "power.draw", "power.draw.instant":
			if f, ok := parseNumberToken(raw, "w"); ok {
				out["power_w"] = f
			}
		}
	}

	if hasUsed {
		out["vram_used_mib"] = memUsed
	}
	if hasTotal {
		out["vram_total_mib"] = memTotal
	} else if hasUsed && hasFree {
		out["vram_total_mib"] = memUsed + memFree
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseBracketOrCSVTokens(raw string, queryCode string) map[string]any {
	tokens := splitCSVTrimmed(raw)
	if len(tokens) < 2 {
		return nil
	}

	out := make(map[string]any)
	var model string
	var memVals []float64
	var unitlessNums []float64
	var hasUnits bool

	for _, tok := range tokens {
		if tok == "" || strings.EqualFold(tok, "N/A") || strings.EqualFold(tok, "[N/A]") {
			continue
		}
		lower := strings.ToLower(tok)
		if model == "" && looksLikeGPUModel(tok) {
			model = tok
			continue
		}
		if strings.HasSuffix(lower, "%") {
			if f, ok := parseNumberToken(tok, "%"); ok {
				hasUnits = true
				if _, exists := out["gpu_util_pct"]; !exists {
					out["gpu_util_pct"] = f
				}
				continue
			}
		}
		if strings.HasSuffix(lower, "mib") || strings.HasSuffix(lower, "mb") || strings.HasSuffix(lower, "gib") || strings.HasSuffix(lower, "gb") {
			if f, ok := parseMemoryMiB(tok); ok {
				hasUnits = true
				memVals = append(memVals, f)
				continue
			}
		}
		if strings.HasSuffix(lower, "c") || strings.HasSuffix(lower, "°c") {
			if f, ok := parseNumberToken(tok, "c"); ok {
				hasUnits = true
				out["temp_c"] = f
				continue
			}
		}
		if strings.HasSuffix(lower, "w") {
			if f, ok := parseNumberToken(tok, "w"); ok {
				hasUnits = true
				out["power_w"] = f
				continue
			}
		}
		if f, parseErr := strconv.ParseFloat(tok, 64); parseErr == nil {
			unitlessNums = append(unitlessNums, f)
		}
	}

	if model != "" {
		out["gpu_model"] = model
	}

	if hasUnits {
		if len(memVals) >= 2 {
			used := memVals[0]
			second := memVals[1]
			out["vram_used_mib"] = used
			out["vram_total_mib"] = resolveTotalVRAM(model, used, second, strings.Contains(strings.ToLower(queryCode), "memory.free"))
		} else if len(memVals) == 1 {
			out["vram_used_mib"] = memVals[0]
		}
		if _, hasTemp := out["temp_c"]; !hasTemp && len(unitlessNums) == 1 {
			if unitlessNums[0] >= 10 && unitlessNums[0] <= 120 {
				out["temp_c"] = unitlessNums[0]
			}
		}
		if len(out) > 0 {
			return out
		}
		return nil
	}

	// Unitless CSV: [<model>, ] <util>, <used_mib>, <total_mib>[, <temp_c>[, <power_w>]]
	if len(unitlessNums) >= 3 && (model != "" || len(tokens) >= 3) {
		if _, hasUtil := out["gpu_util_pct"]; !hasUtil {
			out["gpu_util_pct"] = unitlessNums[0]
		}
		used := unitlessNums[1]
		second := unitlessNums[2]
		out["vram_used_mib"] = used
		out["vram_total_mib"] = resolveTotalVRAM(model, used, second, strings.Contains(strings.ToLower(queryCode), "memory.free"))
		if len(unitlessNums) >= 4 {
			out["temp_c"] = unitlessNums[3]
		}
		if len(unitlessNums) >= 5 {
			out["power_w"] = unitlessNums[4]
		}
		return out
	}

	if len(out) == 0 {
		return nil
	}
	return out
}

func resolveTotalVRAM(model string, used float64, second float64, explicitFree bool) float64 {
	if explicitFree {
		return used + second
	}
	sum := used + second
	if used <= 0 || second <= 0 {
		return second
	}
	knownTotals := knownVRAMTotalsForModel(model)
	for _, known := range knownTotals {
		// If second itself matches a known total, treat it as total directly.
		if math.Abs(second-known) <= known*0.015 {
			return second
		}
	}
	for _, known := range knownTotals {
		// If used + second is within ~2% of a known total and second is noticeably smaller, second is memory.free.
		if math.Abs(sum-known) <= known*0.025 && second < known*0.99 {
			return sum
		}
	}
	return second
}

func knownVRAMTotalsForModel(model string) []float64 {
	upper := strings.ToUpper(model)
	switch {
	case strings.Contains(upper, "A100"):
		if strings.Contains(upper, "80") {
			return []float64{81920, 81559, 81051}
		}
		return []float64{40960, 40536}
	case strings.Contains(upper, "H100"):
		return []float64{81920, 81559}
	case strings.Contains(upper, "L4"):
		return []float64{24576, 23034, 22528}
	case strings.Contains(upper, "T4"):
		return []float64{16384, 15360, 15110, 15109}
	case strings.Contains(upper, "6000") || strings.Contains(upper, "G4"):
		return []float64{98304, 97887}
	default:
		return []float64{15360, 16384, 23034, 24576, 40536, 40960, 81920, 97887, 98304}
	}
}

func parseKVSample(line string) map[string]any {
	out := make(map[string]any)
	if m := reKVUtil.FindStringSubmatch(line); len(m) > 1 {
		if f, parseErr := strconv.ParseFloat(m[1], 64); parseErr == nil {
			out["gpu_util_pct"] = f
		}
	}
	if m := reKVMem.FindStringSubmatch(line); len(m) > 4 {
		used, usedErr := strconv.ParseFloat(m[1], 64)
		total, totalErr := strconv.ParseFloat(m[3], 64)
		if usedErr == nil && totalErr == nil {
			usedUnit := strings.ToLower(m[2])
			totalUnit := strings.ToLower(m[4])
			if usedUnit == "" {
				usedUnit = totalUnit
			}
			if usedUnit == "gib" || usedUnit == "gb" {
				used *= 1024
			}
			if totalUnit == "gib" || totalUnit == "gb" {
				total *= 1024
			}
			out["vram_used_mib"] = used
			out["vram_total_mib"] = total
		}
	}
	if m := reKVTemp.FindStringSubmatch(line); len(m) > 1 {
		if f, parseErr := strconv.ParseFloat(m[1], 64); parseErr == nil {
			out["temp_c"] = f
		}
	}
	if m := reKVPower.FindStringSubmatch(line); len(m) > 1 {
		if f, parseErr := strconv.ParseFloat(m[1], 64); parseErr == nil {
			out["power_w"] = f
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseNvidiaSMITable(text string) map[string]any {
	out := make(map[string]any)
	lines := strings.Split(text, "\n")
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if !strings.HasPrefix(line, "|") {
			continue
		}
		if m := reTableModel.FindStringSubmatch(line); len(m) > 1 {
			candidate := strings.TrimSpace(m[1])
			if looksLikeGPUModel(candidate) {
				out["gpu_model"] = candidate
			}
		}
		if m := reTableMetrics.FindStringSubmatch(line); len(m) > 5 {
			if m[1] != "" {
				if temp, err1 := strconv.ParseFloat(m[1], 64); err1 == nil {
					out["temp_c"] = temp
				}
			}
			if m[2] != "" {
				if power, err2 := strconv.ParseFloat(m[2], 64); err2 == nil {
					out["power_w"] = power
				}
			}
			if m[3] != "" {
				if used, err3 := strconv.ParseFloat(m[3], 64); err3 == nil {
					out["vram_used_mib"] = used
				}
			}
			if m[4] != "" {
				if total, err4 := strconv.ParseFloat(m[4], 64); err4 == nil {
					out["vram_total_mib"] = total
				}
			}
			if m[5] != "" {
				if util, err5 := strconv.ParseFloat(m[5], 64); err5 == nil {
					out["gpu_util_pct"] = util
				}
			}
		}
	}
	if _, hasUtil := out["gpu_util_pct"]; hasUtil {
		return out
	}
	if _, hasUsed := out["vram_used_mib"]; hasUsed {
		return out
	}
	return nil
}

func splitCSVTrimmed(s string) []string {
	raw := strings.Split(s, ",")
	out := make([]string, 0, len(raw))
	for _, part := range raw {
		out = append(out, strings.TrimSpace(part))
	}
	return out
}

func parseNumberToken(raw string, unitSuffix string) (float64, bool) {
	cleaned := strings.TrimSpace(raw)
	cleaned = strings.TrimSuffix(cleaned, "°"+strings.ToUpper(unitSuffix))
	cleaned = strings.TrimSuffix(cleaned, "°"+strings.ToLower(unitSuffix))
	if unitSuffix != "" {
		lower := strings.ToLower(cleaned)
		if strings.HasSuffix(lower, strings.ToLower(unitSuffix)) {
			cleaned = cleaned[:len(cleaned)-len(unitSuffix)]
		}
	}
	cleaned = strings.TrimSpace(cleaned)
	f, parseErr := strconv.ParseFloat(cleaned, 64)
	if parseErr != nil {
		return 0, false
	}
	return f, true
}

func parseMemoryMiB(raw string) (float64, bool) {
	lower := strings.ToLower(strings.TrimSpace(raw))
	mult := 1.0
	for _, suffix := range []string{"mib", "mb", "gib", "gb"} {
		if strings.HasSuffix(lower, suffix) {
			if suffix == "gib" || suffix == "gb" {
				mult = 1024.0
			}
			lower = strings.TrimSpace(strings.TrimSuffix(lower, suffix))
			break
		}
	}
	f, parseErr := strconv.ParseFloat(lower, 64)
	if parseErr != nil {
		return 0, false
	}
	return f * mult, true
}

func looksLikeGPUModel(s string) bool {
	upper := strings.ToUpper(s)
	for _, token := range []string{"NVIDIA", "TESLA", "A100", "H100", "L4", "T4", "RTX", "V100", "P100", "QUADRO", "GEFORCE"} {
		if strings.Contains(upper, token) {
			return true
		}
	}
	return false
}
