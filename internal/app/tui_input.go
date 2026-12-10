package app

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

var errInputPaused = errors.New("terminal input is paused")

const tuiInputPollTimeout = 120 * time.Millisecond
const tuiEscapeTimeout = 90 * time.Millisecond

// readTerminalKey decodes the small, portable key vocabulary used by the TUI.
// It accepts both Unix CSI/SS3 sequences and the legacy Windows console
// prefixes. Unknown escape sequences are treated as escape/alt input rather
// than silently disappearing, which keeps cancel actions reliable.
func readTerminalKey(reader io.Reader) string {
	return readTerminalKeyPaused(reader, nil)
}

func readTerminalKeyPaused(reader io.Reader, paused *atomic.Bool) string {
	key, _ := readTerminalKeyPausedErr(reader, paused)
	return key
}

func readTerminalKeyPausedErr(reader io.Reader, paused *atomic.Bool) (string, error) {
	first, err := readInputByteWithTimeout(reader, tuiInputPollTimeout, paused)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return "", io.EOF
		}
		return "", nil
	}
	switch first {
	case 0:
		second, err := readInputByteWithTimeout(reader, tuiEscapeTimeout, paused)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return "", io.EOF
			}
			return "", nil
		}
		switch second {
		case 'H':
			return "up", nil
		case 'P':
			return "down", nil
		case 'K':
			return "left", nil
		case 'M':
			return "right", nil
		case 'S':
			return "delete", nil
		}
		return "", nil
	case 0x1b:
		return readEscapeSequence(reader, paused), nil
	case '\r', '\n':
		return "enter", nil
	case '\t':
		return "tab", nil
	case 0x7f, 0x08:
		return "backspace", nil
	case 0x03:
		return "ctrl-c", nil
	case 0x04:
		return "ctrl-d", nil
	case 0x15:
		return "ctrl-u", nil
	case 0x17:
		return "ctrl-w", nil
	case 0x0b:
		return "ctrl-k", nil
	case 0x13:
		return "ctrl-s", nil
	default:
		buf := []byte{first}
		for !utf8.FullRune(buf) && len(buf) < utf8.UTFMax {
			next, err := readInputByteWithTimeout(reader, tuiEscapeTimeout, paused)
			if err != nil {
				if errors.Is(err, io.EOF) {
					return "", io.EOF
				}
				return "", nil
			}
			buf = append(buf, next)
		}
		if !utf8.Valid(buf) {
			return "", nil
		}
		return string(buf), nil
	}
}

func readEscapeSequence(reader io.Reader, paused *atomic.Bool) string {
	second, err := readInputByteWithTimeout(reader, tuiEscapeTimeout, paused)
	if err != nil {
		if errors.Is(err, errInputPaused) {
			return ""
		}
		return "esc"
	}
	if second == '[' {
		sequence := make([]byte, 0, 16)
		for len(sequence) < 32 {
			b, readErr := readInputByteWithTimeout(reader, tuiEscapeTimeout, paused)
			if readErr != nil {
				if errors.Is(readErr, errInputPaused) {
					return ""
				}
				return "esc"
			}
			sequence = append(sequence, b)
			if b >= 0x40 && b <= 0x7e {
				break
			}
		}
		return decodeCSI(sequence)
	}
	if second == 'O' {
		third, readErr := readInputByteWithTimeout(reader, tuiEscapeTimeout, paused)
		if readErr != nil {
			if errors.Is(readErr, errInputPaused) {
				return ""
			}
			return "esc"
		}
		switch third {
		case 'A':
			return "up"
		case 'B':
			return "down"
		case 'C':
			return "right"
		case 'D':
			return "left"
		case 'H':
			return "home"
		case 'F':
			return "end"
		default:
			return "esc"
		}
	}
	// Preserve the fact that this was an Alt chord. The controller currently
	// ignores unknown Alt commands, but tests and future commands can extend it.
	return "alt-" + string(second)
}

func decodeCSI(sequence []byte) string {
	if len(sequence) == 0 {
		return "esc"
	}
	if sequence[0] == '<' {
		s := string(sequence)
		final := s[len(s)-1]
		body := s[1 : len(s)-1]
		parts := strings.Split(body, ";")
		if len(parts) == 3 {
			btn, _ := strconv.Atoi(parts[0])
			col, _ := strconv.Atoi(parts[1])
			row, _ := strconv.Atoi(parts[2])
			if btn&64 != 0 {
				if btn == 64 {
					return fmt.Sprintf("wheel-up:%d:%d", col, row)
				}
				if btn == 65 {
					return fmt.Sprintf("wheel-down:%d:%d", col, row)
				}
			}
			if final == 'm' {
				return fmt.Sprintf("mouse:up:%d:%d", col, row)
			}
			if btn&32 != 0 {
				if btn&3 == 3 {
					// Motion with no button held: the pointer moved, for hover.
					return fmt.Sprintf("mouse:move:%d:%d", col, row)
				}
				return fmt.Sprintf("mouse:drag:%d:%d", col, row)
			}
			if btn&3 == 0 {
				return fmt.Sprintf("mouse:down:%d:%d", col, row)
			}
		}
		return "mouse:other"
	}
	final := sequence[len(sequence)-1]
	prefix := string(sequence[:len(sequence)-1])
	switch final {
	case 'Z':
		return "shift-tab"
	case 'A':
		switch prefix {
		case "1;3", "1;2", "1;4":
			return "alt-up"
		case "1;5", "1;6":
			return "ctrl-up"
		default:
			return "up"
		}
	case 'B':
		switch prefix {
		case "1;3", "1;2", "1;4":
			return "alt-down"
		case "1;5", "1;6":
			return "ctrl-down"
		default:
			return "down"
		}
	case 'C':
		switch prefix {
		case "1;3", "1;2", "1;4":
			return "alt-right"
		case "1;5", "1;6":
			return "ctrl-right"
		default:
			return "right"
		}
	case 'D':
		switch prefix {
		case "1;3", "1;2", "1;4":
			return "alt-left"
		case "1;5", "1;6":
			return "ctrl-left"
		default:
			return "left"
		}
	case 'H':
		return "home"
	case 'F':
		return "end"
	case '~':
		value := string(sequence[:len(sequence)-1])
		switch value {
		case "1", "7":
			return "home"
		case "4", "8":
			return "end"
		case "3":
			return "delete"
		case "5":
			return "page-up"
		case "6":
			return "page-down"
		}
	}
	return "esc"
}

func waitUntilInputIdle(busy *atomic.Bool, timeout time.Duration) {
	if busy == nil {
		return
	}
	deadline := time.Now().Add(timeout)
	for busy.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
}

func readInputByte(reader io.Reader) (byte, error) {
	var b [1]byte
	_, err := io.ReadFull(reader, b[:])
	return b[0], err
}

func printableKey(key string) bool {
	r, size := utf8.DecodeRuneInString(key)
	return size == len(key) && r != utf8.RuneError && unicode.IsPrint(r)
}

func removeLastRune(value string) string {
	_, size := utf8.DecodeLastRuneInString(value)
	return value[:len(value)-size]
}
