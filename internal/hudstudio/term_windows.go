//go:build windows

package hudstudio

import (
	"syscall"
	"time"
	"unsafe"
)

const (
	winEnableProcessedInput            = 0x0001
	winEnableLineInput                 = 0x0002
	winEnableEchoInput                 = 0x0004
	winEnableWindowInput               = 0x0008
	winEnableMouseInput                = 0x0010
	winEnableVirtualTerminalInput      = 0x0200
	winEnableProcessedOutput           = 0x0001
	winEnableVirtualTerminalProcessing = 0x0004
	winDisableNewlineAutoReturn        = 0x0008
)

var (
	kernel32DLL                    = syscall.NewLazyDLL("kernel32.dll")
	procSetConsoleMode             = kernel32DLL.NewProc("SetConsoleMode")
	procGetConsoleScreenBufferInfo = kernel32DLL.NewProc("GetConsoleScreenBufferInfo")
)

type coord struct {
	X int16
	Y int16
}

type smallRect struct {
	Left   int16
	Top    int16
	Right  int16
	Bottom int16
}

type consoleScreenBufferInfo struct {
	Size              coord
	CursorPosition    coord
	Attributes        uint16
	Window            smallRect
	MaximumWindowSize coord
}

// TermState holds original Windows console input and output modes for restoration.
type TermState struct {
	inHandle  syscall.Handle
	outHandle syscall.Handle
	inMode    uint32
	outMode   uint32
	hasOut    bool
}

// IsTTY reports whether fd refers to an interactive Windows console handle.
func IsTTY(fd uintptr) bool {
	var mode uint32
	return syscall.GetConsoleMode(syscall.Handle(fd), &mode) == nil
}

// EnterRawMode configures VT input/output and raw line-free reading on Windows consoles.
func EnterRawMode(inFD, outFD uintptr) (*TermState, error) {
	inH := syscall.Handle(inFD)
	var inMode uint32
	if err := syscall.GetConsoleMode(inH, &inMode); err != nil {
		return nil, err
	}
	st := &TermState{
		inHandle:  inH,
		outHandle: syscall.Handle(outFD),
		inMode:    inMode,
	}

	newIn := (inMode &^ (winEnableEchoInput | winEnableLineInput | winEnableProcessedInput | winEnableWindowInput | winEnableMouseInput)) | winEnableVirtualTerminalInput
	if err := setConsoleMode(inH, newIn); err != nil {
		return nil, err
	}

	var outMode uint32
	if err := syscall.GetConsoleMode(st.outHandle, &outMode); err == nil {
		st.outMode = outMode
		st.hasOut = true
		newOut := outMode | winEnableProcessedOutput | winEnableVirtualTerminalProcessing | winDisableNewlineAutoReturn
		_ = setConsoleMode(st.outHandle, newOut)
	}
	return st, nil
}

// Restore reverts the Windows console back to its original input and output modes.
func (s *TermState) Restore() error {
	if s == nil {
		return nil
	}
	err := setConsoleMode(s.inHandle, s.inMode)
	if s.hasOut {
		if err2 := setConsoleMode(s.outHandle, s.outMode); err == nil {
			err = err2
		}
	}
	return err
}

// GetSize returns the console window columns and rows for fd.
func GetSize(fd uintptr) (cols, rows int, err error) {
	var info consoleScreenBufferInfo
	r1, _, e1 := procGetConsoleScreenBufferInfo.Call(fd, uintptr(unsafe.Pointer(&info)))
	if r1 == 0 {
		return 0, 0, e1
	}
	cols = int(info.Window.Right-info.Window.Left) + 1
	rows = int(info.Window.Bottom-info.Window.Top) + 1
	return cols, rows, nil
}

// WatchResize polls console window dimensions until stop is called.
func WatchResize(outFD uintptr, onResize func()) (stop func()) {
	done := make(chan struct{})
	prevCols, prevRows, _ := GetSize(outFD)
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				c, r, err := GetSize(outFD)
				if err == nil && (c != prevCols || r != prevRows) {
					prevCols, prevRows = c, r
					if onResize != nil {
						onResize()
					}
				}
			}
		}
	}()
	return func() { close(done) }
}

func setConsoleMode(h syscall.Handle, mode uint32) error {
	r1, _, e1 := procSetConsoleMode.Call(uintptr(h), uintptr(mode))
	if r1 == 0 {
		return e1
	}
	return nil
}
