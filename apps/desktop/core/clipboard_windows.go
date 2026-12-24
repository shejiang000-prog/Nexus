package main

import (
	"errors"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32           = windows.NewLazySystemDLL("user32.dll")
	openClipboard    = user32.NewProc("OpenClipboard")
	closeClipboard   = user32.NewProc("CloseClipboard")
	emptyClipboard   = user32.NewProc("EmptyClipboard")
	setClipboardData = user32.NewProc("SetClipboardData")
	registerFormat   = user32.NewProc("RegisterClipboardFormatW")
	clipKernel32     = windows.NewLazySystemDLL("kernel32.dll")
	globalAlloc      = clipKernel32.NewProc("GlobalAlloc")
	globalFree       = clipKernel32.NewProc("GlobalFree")
	globalLock       = clipKernel32.NewProc("GlobalLock")
	globalUnlock     = clipKernel32.NewProc("GlobalUnlock")
	moveMemory       = clipKernel32.NewProc("RtlMoveMemory")
)

var errClipboard = errors.New("clipboard unavailable")

// copySecret puts text on the clipboard and keeps it out of clipboard history and
// cloud sync, as password managers do. Replaced in tests.
var copySecret = func(text string) error {
	data, err := windows.UTF16FromString(text)
	if err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString("ExcludeClipboardContentFromMonitorProcessing")
	if err != nil {
		return err
	}
	// The clipboard belongs to the thread that opened it.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for try := 0; ; try++ {
		if ok, _, _ := openClipboard.Call(0); ok != 0 {
			break
		}
		if try == 20 {
			return errClipboard
		}
		time.Sleep(25 * time.Millisecond)
	}
	defer closeClipboard.Call()
	if ok, _, _ := emptyClipboard.Call(); ok == 0 {
		return errClipboard
	}
	private, _, _ := registerFormat.Call(uintptr(unsafe.Pointer(name)))
	if private == 0 || !setClipboard(private, []uint16{0}) {
		return errClipboard
	}
	const unicodeText = 13
	if !setClipboard(unicodeText, data) {
		return errClipboard
	}
	return nil
}

// setClipboard hands a movable copy of data to the system, which then owns it.
func setClipboard(format uintptr, data []uint16) bool {
	const movable = 2
	size := uintptr(len(data) * 2)
	h, _, _ := globalAlloc.Call(movable, size)
	if h == 0 {
		return false
	}
	p, _, _ := globalLock.Call(h)
	if p != 0 {
		moveMemory.Call(p, uintptr(unsafe.Pointer(&data[0])), size)
		globalUnlock.Call(h)
		if ok, _, _ := setClipboardData.Call(format, h); ok != 0 {
			return true
		}
	}
	globalFree.Call(h)
	return false
}
