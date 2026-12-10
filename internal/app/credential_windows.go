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
	"antigravity/antigravity",
	"antigravity-cli:antigravity",
	"antigravity-cli/antigravity",
	"antigravity-oauth:antigravity",
	"antigravity-oauth/antigravity",
	"gemini:antigravity-cli",
	"gemini/antigravity-cli",
	"gemini-cli-oauth:main-account",
	"gemini-cli-oauth/main-account",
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
var procCredEnumerate = advapi.NewProc("CredEnumerateW")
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

func enumerateWindowsAntigravityCredential() string {
	var count uint32
	var credsPtr **credential
	ok, _, _ := procCredEnumerate.Call(0, 0, uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&credsPtr)))
	if ok == 0 || credsPtr == nil {
		return ""
	}
	defer procCredFree.Call(uintptr(unsafe.Pointer(credsPtr)))
	if count == 0 {
		return ""
	}

	entries := unsafe.Slice(credsPtr, count)
	bestVal := ""
	bestPriority := 0
	var bestWritten int64
	for _, item := range entries {
		if item == nil || item.Type != credTypeGeneric || item.CredentialBlobSize == 0 || item.CredentialBlob == nil {
			continue
		}
		target := ""
		if item.TargetName != nil {
			target = windows.UTF16PtrToString(item.TargetName)
		}
		user := ""
		if item.UserName != nil {
			user = windows.UTF16PtrToString(item.UserName)
		}
		priority := windowsCredentialTargetPriority(target, user)
		if priority == 0 {
			continue
		}
		val := decodeWindowsCredentialBlob(unsafe.Slice(item.CredentialBlob, item.CredentialBlobSize))
		if !hasOAuthSession(val) {
			continue
		}
		written := item.LastWritten.Nanoseconds()
		if bestVal == "" || priority > bestPriority || (priority == bestPriority && written > bestWritten) {
			bestVal = val
			bestPriority = priority
			bestWritten = written
		}
	}
	return bestVal
}

func deleteEnumeratedWindowsAntigravityCredentials(excludeTarget string) bool {
	var count uint32
	var credsPtr **credential
	ok, _, _ := procCredEnumerate.Call(0, 0, uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&credsPtr)))
	if ok == 0 || credsPtr == nil {
		return true
	}
	defer procCredFree.Call(uintptr(unsafe.Pointer(credsPtr)))
	if count == 0 {
		return true
	}

	var targets []string
	for _, item := range unsafe.Slice(credsPtr, count) {
		if item == nil || item.Type != credTypeGeneric || item.TargetName == nil || item.CredentialBlobSize == 0 || item.CredentialBlob == nil {
			continue
		}
		target := windows.UTF16PtrToString(item.TargetName)
		if target == "" || target == excludeTarget {
			continue
		}
		user := ""
		if item.UserName != nil {
			user = windows.UTF16PtrToString(item.UserName)
		}
		if !isAntigravityWindowsCredentialTarget(target, user) {
			continue
		}
		val := decodeWindowsCredentialBlob(unsafe.Slice(item.CredentialBlob, item.CredentialBlobSize))
		if !hasOAuthSession(val) {
			continue
		}
		targets = append(targets, target)
	}

	allOK := true
	for _, name := range targets {
		targetPtr, err := windows.UTF16PtrFromString(name)
		if err != nil {
			continue
		}
		delOK, _, callErr := procCredDelete.Call(uintptr(unsafe.Pointer(targetPtr)), credTypeGeneric, 0)
		if delOK == 0 && callErr != syscall.ERROR_NOT_FOUND && callErr != errorNoSuchLogonSession {
			allOK = false
		}
	}
	return allOK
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
	if enumerated := enumerateWindowsAntigravityCredential(); enumerated != "" {
		return enumerated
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
		_ = deleteEnumeratedWindowsAntigravityCredentials("gemini:antigravity")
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
	if !deleteEnumeratedWindowsAntigravityCredentials("") {
		allOK = false
	}
	return allOK
}
