package hud

import (
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	spaces16  = "                "
	spaces64  = spaces16 + spaces16 + spaces16 + spaces16
	spaces256 = spaces64 + spaces64 + spaces64 + spaces64
)

var (
	pctStrings = [101]string{
		"0%", "1%", "2%", "3%", "4%", "5%", "6%", "7%", "8%", "9%",
		"10%", "11%", "12%", "13%", "14%", "15%", "16%", "17%", "18%", "19%",
		"20%", "21%", "22%", "23%", "24%", "25%", "26%", "27%", "28%", "29%",
		"30%", "31%", "32%", "33%", "34%", "35%", "36%", "37%", "38%", "39%",
		"40%", "41%", "42%", "43%", "44%", "45%", "46%", "47%", "48%", "49%",
		"50%", "51%", "52%", "53%", "54%", "55%", "56%", "57%", "58%", "59%",
		"60%", "61%", "62%", "63%", "64%", "65%", "66%", "67%", "68%", "69%",
		"70%", "71%", "72%", "73%", "74%", "75%", "76%", "77%", "78%", "79%",
		"80%", "81%", "82%", "83%", "84%", "85%", "86%", "87%", "88%", "89%",
		"90%", "91%", "92%", "93%", "94%", "95%", "96%", "97%", "98%", "99%",
		"100%",
	}
	spacePctStrings = [101]string{
		" 0%", " 1%", " 2%", " 3%", " 4%", " 5%", " 6%", " 7%", " 8%", " 9%",
		" 10%", " 11%", " 12%", " 13%", " 14%", " 15%", " 16%", " 17%", " 18%", " 19%",
		" 20%", " 21%", " 22%", " 23%", " 24%", " 25%", " 26%", " 27%", " 28%", " 29%",
		" 30%", " 31%", " 32%", " 33%", " 34%", " 35%", " 36%", " 37%", " 38%", " 39%",
		" 40%", " 41%", " 42%", " 43%", " 44%", " 45%", " 46%", " 47%", " 48%", " 49%",
		" 50%", " 51%", " 52%", " 53%", " 54%", " 55%", " 56%", " 57%", " 58%", " 59%",
		" 60%", " 61%", " 62%", " 63%", " 64%", " 65%", " 66%", " 67%", " 68%", " 69%",
		" 70%", " 71%", " 72%", " 73%", " 74%", " 75%", " 76%", " 77%", " 78%", " 79%",
		" 80%", " 81%", " 82%", " 83%", " 84%", " 85%", " 86%", " 87%", " 88%", " 89%",
		" 90%", " 91%", " 92%", " 93%", " 94%", " 95%", " 96%", " 97%", " 98%", " 99%",
		" 100%",
	}
)

func spaces(n int) string {
	if n <= 0 {
		return ""
	}
	if n <= len(spaces256) {
		return spaces256[:n]
	}
	return strings.Repeat(" ", n)
}

func pctString(pct float64) string {
	idx := int(math.Round(clamp(pct, 0, 100)))
	if idx < 0 {
		idx = 0
	} else if idx > 100 {
		idx = 100
	}
	return pctStrings[idx]
}

func spacePctString(pct float64) string {
	idx := int(math.Round(clamp(pct, 0, 100)))
	if idx < 0 {
		idx = 0
	} else if idx > 100 {
		idx = 100
	}
	return spacePctStrings[idx]
}

func formatPrefixInt(prefix string, n int) string {
	return prefix + strconv.Itoa(n)
}

func formatTokens(n int) string {
	var buf [24]byte
	if n >= 1_000_000 {
		prec := 1
		if n%1_000_000 == 0 || n >= 10_000_000 {
			prec = 0
		}
		b := strconv.AppendFloat(buf[:0], float64(n)/1_000_000.0, 'f', prec, 64)
		b = append(b, 'M')
		return string(b)
	}
	if n >= 1_000 {
		k := int64(math.Round(float64(n) / 1_000.0))
		b := strconv.AppendInt(buf[:0], k, 10)
		b = append(b, 'k')
		return string(b)
	}
	return strconv.Itoa(n)
}

func formatMoney(usd float64) string {
	var buf [24]byte
	buf[0] = '$'
	prec := 2
	if usd >= 100 {
		prec = 0
	}
	b := strconv.AppendFloat(buf[:1], usd, 'f', prec, 64)
	return string(b)
}

func formatCompactSpan(seconds int64) string {
	if seconds <= 0 {
		return "0s"
	}
	var buf [24]byte
	if seconds < 60 {
		b := strconv.AppendInt(buf[:0], seconds, 10)
		b = append(b, 's')
		return string(b)
	}
	m := int64(math.Round(float64(seconds) / 60.0))
	if m < 60 {
		b := strconv.AppendInt(buf[:0], m, 10)
		b = append(b, 'm')
		return string(b)
	}
	if m < 1440 {
		h := m / 60
		rm := m % 60
		b := strconv.AppendInt(buf[:0], h, 10)
		b = append(b, 'h')
		if rm < 10 {
			b = append(b, '0')
		}
		b = strconv.AppendInt(b, rm, 10)
		b = append(b, 'm')
		return string(b)
	}
	d := m / 1440
	rh := (m % 1440) / 60
	b := strconv.AppendInt(buf[:0], d, 10)
	b = append(b, 'd')
	b = strconv.AppendInt(b, rh, 10)
	b = append(b, 'h')
	return string(b)
}

func parseTimestamp(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts, true
		}
	}
	return time.Time{}, false
}

func runeWidth(r rune) int {
	if r == 0 {
		return 0
	}
	if r < 0x80 {
		return 1
	}
	if r >= 0x0E00 && r <= 0x0E7F {
		if r == 0x0E31 || (r >= 0x0E34 && r <= 0x0E3A) || (r >= 0x0E47 && r <= 0x0E4E) {
			return 0
		}
		return 1
	}
	if r >= 0x2010 && r <= 0x2BFF {
		if r == 0x2329 || r == 0x232A {
			return 2
		}
		if (r >= 0x202A && r <= 0x202E) || (r >= 0x2060 && r <= 0x206F) || (r >= 0x20D0 && r <= 0x20FF) {
			return 0
		}
		return 1
	}
	if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
		return 0
	}
	if isWideRune(r) {
		return 2
	}
	return 1
}

func isWideRune(r rune) bool {
	switch {
	case r >= 0x1100 && r <= 0x115F,
		r == 0x2329 || r == 0x232A,
		r >= 0x2E80 && r <= 0x303E,
		r >= 0x3040 && r <= 0x33FF,
		r >= 0x3400 && r <= 0x4DBF,
		r >= 0x4E00 && r <= 0x9FFF,
		r >= 0xA000 && r <= 0xA4CF,
		r >= 0xAC00 && r <= 0xD7AF,
		r >= 0xF900 && r <= 0xFAFF,
		r >= 0xFE10 && r <= 0xFE19,
		r >= 0xFE30 && r <= 0xFE6F,
		r >= 0xFF01 && r <= 0xFF60,
		r >= 0xFFE0 && r <= 0xFFE6,
		r >= 0x1F300 && r <= 0x1FAFF,
		r >= 0x20000 && r <= 0x3FFFF:
		return true
	default:
		return false
	}
}

// DisplayWidth measures terminal column width ignoring zero-width combining marks.
func DisplayWidth(s string) int {
	w := 0
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= 0x80 {
			return w + displayWidthSlow(s[i:])
		}
		if b != 0 {
			w++
		}
	}
	return w
}

func displayWidthSlow(s string) int {
	w := 0
	for _, r := range s {
		w += runeWidth(r)
	}
	return w
}

func clip(s string, maxCols int) string {
	if maxCols <= 0 {
		return ""
	}
	if DisplayWidth(s) <= maxCols {
		return s
	}
	if maxCols == 1 {
		return "…"
	}
	limit := maxCols - 1
	var b strings.Builder
	w := 0
	for _, r := range s {
		rw := runeWidth(r)
		if rw > 0 && w+rw > limit {
			break
		}
		b.WriteRune(r)
		w += rw
	}
	b.WriteRune('…')
	return b.String()
}

func shortAlias(name string, maxCols int) string {
	name = strings.TrimSpace(name)
	if name == "" || maxCols <= 0 {
		return ""
	}
	if DisplayWidth(name) <= maxCols {
		return name
	}
	fields := strings.Fields(name)
	if len(fields) >= 2 && DisplayWidth(fields[0]) >= 4 && DisplayWidth(fields[0]) <= maxCols {
		r, _ := utf8.DecodeRuneInString(fields[1])
		if r != utf8.RuneError {
			candidate := fields[0] + " " + string(r) + "."
			if DisplayWidth(candidate) <= maxCols {
				return candidate
			}
		}
		return fields[0]
	}
	return clip(name, maxCols)
}

// scanEscapeSequence returns the byte index immediately after an ANSI CSI or OSC
// sequence starting at s[i] == 0x1b, or (0, false) if s[i:] is not CSI/OSC.
func scanEscapeSequence(s string, i int) (end int, isOSC bool, ok bool) {
	if i+1 >= len(s) || s[i] != 0x1b {
		return 0, false, false
	}
	switch s[i+1] {
	case '[':
		end = i + 2
		for end < len(s) && (s[end] < 0x40 || s[end] > 0x7e) {
			end++
		}
		if end < len(s) {
			end++
		}
		return end, false, true
	case ']':
		end = i + 2
		for end < len(s) {
			if s[end] == 0x07 {
				return end + 1, true, true
			}
			if s[end] == 0x1b && end+1 < len(s) && s[end+1] == '\\' {
				return end + 2, true, true
			}
			end++
		}
		return len(s), true, true
	default:
		return 0, false, false
	}
}

func osc8StateDelta(seq string) (changes bool, opened bool) {
	if !strings.HasPrefix(seq, "\x1b]8;") {
		return false, false
	}
	body := strings.TrimPrefix(seq, "\x1b]8;")
	body = strings.TrimSuffix(body, "\x07")
	body = strings.TrimSuffix(body, "\x1b\\")
	semi := strings.IndexByte(body, ';')
	if semi < 0 {
		return false, false
	}
	uri := body[semi+1:]
	return true, uri != ""
}

// DisplayWidthANSI measures terminal column width ignoring ANSI CSI and OSC escape sequences.
func DisplayWidthANSI(styled string) int {
	w := 0
	for i := 0; i < len(styled); {
		if end, _, ok := scanEscapeSequence(styled, i); ok {
			i = end
			continue
		}
		b := styled[i]
		if b < 0x80 {
			if b != 0 {
				w++
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(styled[i:])
		w += runeWidth(r)
		i += size
	}
	return w
}

func hardTruncateANSI(styled string, maxCols int, hasColor bool) string {
	if maxCols <= 0 {
		return ""
	}
	if DisplayWidthANSI(styled) <= maxCols {
		return styled
	}
	if maxCols == 1 {
		if hasColor {
			return "…\x1b[0m"
		}
		return "…"
	}
	limit := maxCols - 1
	var b strings.Builder
	w := 0
	truncated := false
	openOSC8 := false
	for i := 0; i < len(styled); {
		if end, isOSC, ok := scanEscapeSequence(styled, i); ok {
			seq := styled[i:end]
			if isOSC {
				if changes, opened := osc8StateDelta(seq); changes {
					openOSC8 = opened
				}
			}
			b.WriteString(seq)
			i = end
			continue
		}
		r, size := utf8.DecodeRuneInString(styled[i:])
		rw := runeWidth(r)
		if rw > 0 && w+rw > limit {
			truncated = true
			break
		}
		b.WriteString(styled[i : i+size])
		w += rw
		i += size
	}
	if truncated {
		if openOSC8 {
			b.WriteString("\x1b]8;;\x1b\\")
		}
		b.WriteRune('…')
		if hasColor {
			b.WriteString("\x1b[0m")
		}
	}
	return b.String()
}

func clamp(v, lo, hi float64) float64 {
	if math.IsNaN(v) {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
