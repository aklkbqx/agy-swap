package hudstudio

import (
	"strings"

	"github.com/aklkbqx/agy-swap/v3/internal/hud"
)

func findCycleOption(opts []hud.StyleOption, id string) (label, sample string) {
	for _, opt := range opts {
		if opt.ID == id {
			return opt.Label, opt.Sample
		}
	}
	if len(opts) > 0 {
		return opts[0].Label, opts[0].Sample
	}
	return id, ""
}

func padBetweenANSI(left, right string, width int, st hud.ThemeStyles) string {
	lw := visibleWidthANSI(left)
	rw := visibleWidthANSI(right)
	if lw+rw+1 > width {
		availLeft := width - rw - 1
		if availLeft <= 0 {
			return fitWidthANSI(left, width, st)
		}
		left = hud.HardTruncateANSI(left, availLeft, st.ColorEnabled)
		lw = visibleWidthANSI(left)
	}
	gap := width - lw - rw
	if gap < 1 {
		gap = 1
	}
	return left + strings.Repeat(" ", gap) + right
}

func fitWidthANSI(s string, width int, st hud.ThemeStyles) string {
	if width <= 0 {
		return ""
	}
	clipped := hud.HardTruncateANSI(s, width, st.ColorEnabled)
	w := visibleWidthANSI(clipped)
	if w >= width {
		return clipped
	}
	return clipped + strings.Repeat(" ", width-w)
}

func padPlain(s string, width int) string {
	w := hud.DisplayWidth(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}

// visibleWidthANSI measures terminal column width ignoring ANSI CSI escape sequences.
func visibleWidthANSI(s string) int {
	return hud.DisplayWidthANSI(s)
}

// paintSurface paints a background escape across the entire string, restoring the surface bg after inner resets.
func paintSurface(s, bg string, st hud.ThemeStyles) string {
	if !st.ColorEnabled || bg == "" {
		return s
	}
	return bg + strings.ReplaceAll(s, st.Reset, st.Reset+bg) + st.Reset
}

// paintSurfaceRow fits content to width and paints a consistent background surface across every cell.
func paintSurfaceRow(content string, width int, bg string, st hud.ThemeStyles) string {
	fitted := fitWidthANSI(content, width, st)
	return paintSurface(fitted, bg, st)
}

// stripANSI removes CSI and OSC escape sequences so overlays can safely dim or slice plain text.
func stripANSI(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '\x1b' && i+1 < len(s) {
			switch s[i+1] {
			case '[':
				i += 2
				for i < len(s) {
					c := s[i]
					i++
					if c >= 0x40 && c <= 0x7e {
						break
					}
				}
				continue
			case ']':
				i += 2
				for i < len(s) {
					if s[i] == 0x07 {
						i++
						break
					}
					if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// dimLines softens existing frame lines behind centered modal dialogs while preserving column alignment.
func dimLines(lines []string, st hud.ThemeStyles) []string {
	if !st.ColorEnabled {
		out := make([]string, len(lines))
		copy(out, lines)
		return out
	}
	dimCol := st.Dim
	if st.Track != "" && !st.ANSI16 {
		dimCol = st.Track
	}
	out := make([]string, len(lines))
	for i, ln := range lines {
		out[i] = dimCol + stripANSI(ln) + st.Reset
	}
	return out
}

// slicePlainCols extracts columns [from, to) from a plain (ANSI-stripped) string.
func slicePlainCols(plain string, from, to int) string {
	if to <= from {
		return ""
	}
	var b strings.Builder
	col := 0
	for _, r := range plain {
		rw := hud.DisplayWidth(string(r))
		if col+rw <= from {
			col += rw
			continue
		}
		if col >= to {
			break
		}
		if col < from || col+rw > to {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
		col += rw
	}
	for col < to {
		if col >= from {
			b.WriteByte(' ')
		}
		col++
	}
	return b.String()
}

// overlayCenteredDialog composites a pre-styled dialog box over dimmed backdrop lines.
func overlayCenteredDialog(base, dialog []string, cols int, st hud.ThemeStyles) []string {
	if len(base) == 0 || len(dialog) == 0 {
		return base
	}
	out := dimLines(base, st)
	boxW := visibleWidthANSI(dialog[0])
	left := maxInt(0, (cols-boxW)/2)
	startRow := maxInt(0, (len(out)-len(dialog))/2)

	dimCol := st.Dim
	if st.Track != "" && !st.ANSI16 {
		dimCol = st.Track
	}

	for i, dline := range dialog {
		row := startRow + i
		if row < 0 || row >= len(out) {
			continue
		}
		plain := stripANSI(out[row])
		leftSpan := slicePlainCols(plain, 0, left)
		rightSpan := slicePlainCols(plain, left+boxW, cols)
		if st.ColorEnabled {
			out[row] = dimCol + leftSpan + st.Reset + dline + st.Reset + dimCol + rightSpan + st.Reset
		} else {
			out[row] = leftSpan + dline + rightSpan
		}
	}
	return out
}

// wrapText breaks plain text into at most maxLines lines fitting maxCols columns.
func wrapText(s string, maxCols, maxLines int) []string {
	s = strings.TrimSpace(s)
	if s == "" || maxCols <= 4 || maxLines <= 0 {
		return nil
	}
	words := strings.Fields(s)
	var lines []string
	cur := ""
	for _, w := range words {
		if cur == "" {
			cur = w
			continue
		}
		if hud.DisplayWidth(cur)+1+hud.DisplayWidth(w) <= maxCols {
			cur += " " + w
		} else {
			lines = append(lines, cur)
			if len(lines) >= maxLines {
				lines[maxLines-1] = hud.ClipText(lines[maxLines-1]+" "+w, maxCols)
				return lines
			}
			cur = w
		}
	}
	if cur != "" {
		lines = append(lines, hud.ClipText(cur, maxCols))
	}
	return lines
}
