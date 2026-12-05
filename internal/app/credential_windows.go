//go:build windows

package app

import (
	"context"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	credTypeGeneric                       = 1
	errorNoSuchLogonSession syscall.Errno = 1312
)

var lastCredNoLogonSession atomic.Bool

// windowsCredentialTargetNames lists the Windows Credential Manager target names
// written by Antigravity CLI/IDE builds, with the canonical go-keyring target first.
var windowsCredentialTargetNames = []string{
	"gemini:antigravity",
	"gemini/antigravity",
	"antigravity:antigravity",
	"antigravity-cli:antigravity",
}

func (osCredentialBackend) NoLogonSession() bool {
	return lastCredNoLogonSession.Load()
}

type credential struct {
	Flags              uint32
	Type               uint32
	TargetName         *uint16
	Comment            *uint16
	LastWritten        windows.Filetime
	CredentialBlobSize uint32
	CredentialBlob     *byte
	Persist            uint32
	AttributeCount     uint32
	Attributes         uintptr
	TargetAlias        *uint16
	UserName           *uint16
}

var advapi = windows.NewLazySystemDLL("advapi32.dll")
var procCredRead = advapi.NewProc("CredReadW")
var procCredWrite = advapi.NewProc("CredWriteW")
var procCredDelete = advapi.NewProc("CredDeleteW")
var procCredFree = advapi.NewProc("CredFree")

func readWindowsCredentialTarget(targetName string) string {
	target, err := windows.UTF16PtrFromString(targetName)
	if err != nil {
		return ""
	}
	var pointer *credential
	ok, _, _ := procCredRead.Call(uintptr(unsafe.Pointer(target)), credTypeGeneric, 0, uintptr(unsafe.Pointer(&pointer)))
	if ok == 0 || pointer == nil {
		return ""
	}
	defer procCredFree.Call(uintptr(unsafe.Pointer(pointer)))
	if pointer.CredentialBlobSize == 0 {
		return ""
	}
	blob := unsafe.Slice(pointer.CredentialBlob, pointer.CredentialBlobSize)
	return decodeWindowsCredentialBlob(blob)
}

func platformCredentialGet(context.Context) string {
	fallback := ""
	for _, name := range windowsCredentialTargetNames {
		val := readWindowsCredentialTarget(name)
		if val == "" {
			continue
		}
		if hasOAuthSession(val) {
			return val
		}
		if fallback == "" {
			fallback = val
		}
	}
	return fallback
}
func (osCredentialBackend) PrepareSession(value string) (string, error) {
	return windowsSessionCredential(value)
}

func platformCredentialSet(_ context.Context, value string) bool {
	target, _ := windows.UTF16PtrFromString("gemini:antigravity")
	user, _ := windows.UTF16PtrFromString("antigravity")
	blob := []byte(value)
	if len(blob) == 0 || len(blob) > windowsCredentialBlobLimit {
		return false
	}
	item := credential{Type: credTypeGeneric, TargetName: target, CredentialBlobSize: uint32(len(blob)), CredentialBlob: &blob[0], Persist: 3, UserName: user}
	ok, _, err := procCredWrite.Call(uintptr(unsafe.Pointer(&item)), 0)
	if ok != 0 {
		for _, alt := range windowsCredentialTargetNames {
			if alt == "gemini:antigravity" {
				continue
			}
			if altPtr, ptrErr := windows.UTF16PtrFromString(alt); ptrErr == nil {
				_, _, _ = procCredDelete.Call(uintptr(unsafe.Pointer(altPtr)), credTypeGeneric, 0)
			}
		}
		lastCredNoLogonSession.Store(false)
		return true
	}
	lastCredNoLogonSession.Store(err == errorNoSuchLogonSession)
	return false
}
func platformCredentialDelete(context.Context) bool {
	allOK := true
	for _, name := range windowsCredentialTargetNames {
		target, err := windows.UTF16PtrFromString(name)
		if err != nil {
			continue
		}
		ok, _, callErr := procCredDelete.Call(uintptr(unsafe.Pointer(target)), credTypeGeneric, 0)
		if ok == 0 && callErr != syscall.ERROR_NOT_FOUND && callErr != errorNoSuchLogonSession {
			allOK = false
		}
	}
	return allOK
}
