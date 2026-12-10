package hudstudio

import (
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const escDisambiguateDelay = 35 * time.Millisecond

// KeyKind identifies normalized keyboard and mouse events decoded from terminal input.
type KeyKind uint8

const (
	KeyNone KeyKind = iota
	KeyRune
	KeyEnter
	KeyEsc
	KeyTab
	KeyBackTab
	KeyBackspace
	KeyDelete
	KeyUp
	KeyDown
	KeyLeft
	KeyRight
	KeyHome
	KeyEnd
	KeyPageUp
	KeyPageDown
	KeyCtrlC
	KeyCtrlD
	KeyCtrlS
	KeyCtrlR
	KeyCtrlL
	KeyCtrlU
	KeyCtrlW
	KeyMouseLeft
	KeyMouseWheelUp
	KeyMouseWheelDown
)

// InputEvent represents a single decoded key press or mouse action.
type InputEvent struct {
	Kind   KeyKind
	Rune   rune
	MouseX int // 1-based terminal column
	MouseY int // 1-based terminal row
}

// ParseEvents decodes as many complete events as possible from buf.
// When flushEsc is false, an incomplete trailing escape sequence or partial UTF-8
// rune stops parsing so the caller can wait briefly for the remaining bytes.
func ParseEvents(buf []byte, flushEsc bool) ([]InputEvent, int) {
	var events []InputEvent
	i := 0
	n := len(buf)

	for i < n {
		b := buf[i]
		switch b {
		case 0x03: // Ctrl+C
			events = append(events, InputEvent{Kind: KeyCtrlC})
			i++
		case 0x04: // Ctrl+D
			events = append(events, InputEvent{Kind: KeyCtrlD})
			i++
		case 0x09: // Tab
			events = append(events, InputEvent{Kind: KeyTab})
			i++
		case '\r':
			events = append(events, InputEvent{Kind: KeyEnter})
			if i+1 < n && buf[i+1] == '\n' {
				i += 2
			} else {
				i++
			}
		case '\n':
			events = append(events, InputEvent{Kind: KeyEnter})
			i++
		case 0x0c: // Ctrl+L
			events = append(events, InputEvent{Kind: KeyCtrlL})
			i++
		case 0x12: // Ctrl+R
			events = append(events, InputEvent{Kind: KeyCtrlR})
			i++
		case 0x13: // Ctrl+S
			events = append(events, InputEvent{Kind: KeyCtrlS})
			i++
		case 0x15: // Ctrl+U
			events = append(events, InputEvent{Kind: KeyCtrlU})
			i++
		case 0x17: // Ctrl+W
			events = append(events, InputEvent{Kind: KeyCtrlW})
			i++
		case 0x08, 0x7f: // BS / DEL
			events = append(events, InputEvent{Kind: KeyBackspace})
			i++
		case 0x1b: // ESC or escape sequence
			ev, step, needMore := parseEscapeSequence(buf[i:], flushEsc)
			if needMore {
				return events, i
			}
			if ev.Kind != KeyNone {
				events = append(events, ev)
			}
			i += step
		default:
			if b < 0x20 {
				// Ignore other unhandled ASCII control bytes cleanly.
				i++
				continue
			}
			if b < 0x80 {
				events = append(events, InputEvent{Kind: KeyRune, Rune: rune(b)})
				i++
				continue
			}
			if !utf8.FullRune(buf[i:]) && !flushEsc && n-i < utf8.UTFMax {
				return events, i
			}
			r, size := utf8.DecodeRune(buf[i:])
			if r == utf8.RuneError && size == 1 {
				i++
				continue
			}
			events = append(events, InputEvent{Kind: KeyRune, Rune: r})
			i += size
		}
	}

	return events, i
}

func parseEscapeSequence(seq []byte, flush bool) (ev InputEvent, consumed int, needMore bool) {
	if len(seq) == 1 {
		if !flush {
			return InputEvent{}, 0, true
		}
		return InputEvent{Kind: KeyEsc}, 1, false
	}

	switch seq[1] {
	case '[': // CSI
		return parseCSISequence(seq, flush)
	case 'O': // SS3
		if len(seq) < 3 {
			if !flush {
				return InputEvent{}, 0, true
			}
			return InputEvent{Kind: KeyEsc}, 1, false
		}
		switch seq[2] {
		case 'A':
			return InputEvent{Kind: KeyUp}, 3, false
		case 'B':
			return InputEvent{Kind: KeyDown}, 3, false
		case 'C':
			return InputEvent{Kind: KeyRight}, 3, false
		case 'D':
			return InputEvent{Kind: KeyLeft}, 3, false
		case 'H':
			return InputEvent{Kind: KeyHome}, 3, false
		case 'F':
			return InputEvent{Kind: KeyEnd}, 3, false
		default:
			return InputEvent{}, 3, false
		}
	case ']': // OSC sequence: consume up to BEL or ST (ESC \)
		for j := 2; j < len(seq); j++ {
			if seq[j] == 0x07 {
				return InputEvent{}, j + 1, false
			}
			if seq[j] == 0x1b && j+1 < len(seq) && seq[j+1] == '\\' {
				return InputEvent{}, j + 2, false
			}
		}
		if !flush {
			return InputEvent{}, 0, true
		}
		return InputEvent{Kind: KeyEsc}, 1, false
	case 0x1b:
		return InputEvent{Kind: KeyEsc}, 1, false
	default:
		// Alt+key sequence; swallow cleanly rather than leaking ESC.
		return InputEvent{}, 2, false
	}
}

func parseCSISequence(seq []byte, flush bool) (ev InputEvent, consumed int, needMore bool) {
	// Scan parameter & intermediate bytes until final byte in [0x40, 0x7E].
	end := -1
	for j := 2; j < len(seq); j++ {
		if seq[j] >= 0x40 && seq[j] <= 0x7e {
			end = j
			break
		}
		if j-2 > 48 {
			// Guard against malformed endless sequence.
			return InputEvent{}, j + 1, false
		}
	}
	if end < 0 {
		if !flush {
			return InputEvent{}, 0, true
		}
		return InputEvent{Kind: KeyEsc}, 1, false
	}

	final := seq[end]
	params := string(seq[2:end])
	consumed = end + 1

	// SGR mouse tracking: ESC [ < b ; x ; y (M|m)
	if strings.HasPrefix(params, "<") {
		return parseSGRMouse(params[1:], final), consumed, false
	}

	switch final {
	case 'A':
		return InputEvent{Kind: KeyUp}, consumed, false
	case 'B':
		return InputEvent{Kind: KeyDown}, consumed, false
	case 'C':
		return InputEvent{Kind: KeyRight}, consumed, false
	case 'D':
		return InputEvent{Kind: KeyLeft}, consumed, false
	case 'H':
		return InputEvent{Kind: KeyHome}, consumed, false
	case 'F':
		return InputEvent{Kind: KeyEnd}, consumed, false
	case 'Z':
		return InputEvent{Kind: KeyBackTab}, consumed, false
	case '~':
		code := params
		if idx := strings.IndexByte(code, ';'); idx >= 0 {
			code = code[:idx]
		}
		switch code {
		case "1", "7":
			return InputEvent{Kind: KeyHome}, consumed, false
		case "3":
			return InputEvent{Kind: KeyDelete}, consumed, false
		case "4", "8":
			return InputEvent{Kind: KeyEnd}, consumed, false
		case "5":
			return InputEvent{Kind: KeyPageUp}, consumed, false
		case "6":
			return InputEvent{Kind: KeyPageDown}, consumed, false
		}
	}
	return InputEvent{}, consumed, false
}

func parseSGRMouse(body string, final byte) InputEvent {
	parts := strings.Split(body, ";")
	if len(parts) != 3 {
		return InputEvent{}
	}
	btn, err1 := strconv.Atoi(parts[0])
	x, err2 := strconv.Atoi(parts[1])
	y, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return InputEvent{}
	}

	// Wheel events have bit 6 (64) set.
	if btn&64 != 0 {
		if btn&1 == 0 {
			return InputEvent{Kind: KeyMouseWheelUp, MouseX: x, MouseY: y}
		}
		return InputEvent{Kind: KeyMouseWheelDown, MouseX: x, MouseY: y}
	}

	// Left button press (ignoring motion bit 32 and release 'm').
	if final == 'M' && (btn&32) == 0 && (btn&3) == 0 {
		return InputEvent{Kind: KeyMouseLeft, MouseX: x, MouseY: y}
	}
	return InputEvent{}
}

// InputReader asynchronously decodes terminal input into normalized InputEvent values.
type InputReader struct {
	events chan InputEvent
	done   chan struct{}
}

// StartInputReader spawns a reader over r and emits decoded events until EOF or Stop.
func StartInputReader(r io.Reader) *InputReader {
	ir := &InputReader{
		events: make(chan InputEvent, 32),
		done:   make(chan struct{}),
	}
	rawCh := make(chan []byte, 16)
	eofCh := make(chan struct{}, 1)

	go readRawBytes(r, rawCh, eofCh, ir.done)
	go ir.decodeLoop(rawCh, eofCh)
	return ir
}

func readRawBytes(r io.Reader, rawCh chan<- []byte, eofCh chan<- struct{}, done <-chan struct{}) {
	buf := make([]byte, 256)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			cp := make([]byte, n)
			copy(cp, buf[:n])
			select {
			case rawCh <- cp:
			case <-done:
				return
			}
		}
		if err != nil {
			select {
			case eofCh <- struct{}{}:
			case <-done:
			}
			return
		}
	}
}

func (ir *InputReader) decodeLoop(rawCh <-chan []byte, eofCh <-chan struct{}) {
	defer close(ir.events)
	var pending []byte
	var timer *time.Timer
	var timerC <-chan time.Time

	stopTimer := func() {
		if timer == nil {
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer = nil
		timerC = nil
	}
	resetTimer := func() {
		stopTimer()
		timer = time.NewTimer(escDisambiguateDelay)
		timerC = timer.C
	}
	emitAll := func(evs []InputEvent) bool {
		for _, ev := range evs {
			select {
			case ir.events <- ev:
			case <-ir.done:
				return false
			}
		}
		return true
	}

	for {
		select {
		case <-ir.done:
			stopTimer()
			return
		case chunk := <-rawCh:
			stopTimer()
			pending = append(pending, chunk...)
			evs, used := ParseEvents(pending, false)
			if used > 0 {
				pending = append(pending[:0], pending[used:]...)
			}
			if !emitAll(evs) {
				return
			}
			if len(pending) > 0 {
				resetTimer()
			}
		case <-timerC:
			timer = nil
			timerC = nil
			if len(pending) > 0 {
				evs, used := ParseEvents(pending, true)
				if used > 0 {
					pending = append(pending[:0], pending[used:]...)
				}
				if !emitAll(evs) {
					return
				}
				if len(pending) > 0 {
					resetTimer()
				}
			}
		case <-eofCh:
			stopTimer()
			if len(pending) > 0 {
				evs, _ := ParseEvents(pending, true)
				_ = emitAll(evs)
			}
			return
		}
	}
}

// Events returns the channel of decoded InputEvent items.
func (ir *InputReader) Events() <-chan InputEvent {
	return ir.events
}

// Stop signals the decoder loop to exit.
func (ir *InputReader) Stop() {
	select {
	case <-ir.done:
	default:
		close(ir.done)
	}
}
