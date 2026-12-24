package main

import (
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The copy runs in its own window station, whose clipboard is separate from the user's.
func TestSubscriptionClipboard(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const access = 0x37f // WINSTA_ALL_ACCESS
	old, _, _ := user32.NewProc("GetProcessWindowStation").Call()
	station, _, err := user32.NewProc("CreateWindowStationW").Call(0, 0, access, 0)
	if station == 0 {
		t.Skip("no separate window station: ", err)
	}
	set := user32.NewProc("SetProcessWindowStation")
	if ok, _, err := set.Call(station); ok == 0 || station == old {
		t.Skip("cannot leave the user's window station: ", err)
	}
	defer func() {
		set.Call(old)
		user32.NewProc("CloseWindowStation").Call(station)
	}()

	const link = "https://panel.example/s/订阅?token=synthetic"
	for range 2 { // the second copy replaces the first
		if err := copySecret(link); err != nil {
			t.Fatal(err)
		}
	}
	if ok, _, err := openClipboard.Call(0); ok == 0 {
		t.Fatal(err)
	}
	defer closeClipboard.Call()
	h, _, err := user32.NewProc("GetClipboardData").Call(13)
	if h == 0 {
		t.Fatal(err)
	}
	size, _, _ := clipKernel32.NewProc("GlobalSize").Call(h)
	p, _, _ := globalLock.Call(h)
	defer globalUnlock.Call(h)
	got := make([]uint16, size/2)
	if p == 0 || len(got) == 0 {
		t.Fatal("empty clipboard")
	}
	moveMemory.Call(uintptr(unsafe.Pointer(&got[0])), p, uintptr(len(got)*2))
	if text := windows.UTF16ToString(got); text != link {
		t.Fatalf("clipboard holds %q", text)
	}
	name, _ := windows.UTF16PtrFromString("ExcludeClipboardContentFromMonitorProcessing")
	private, _, _ := registerFormat.Call(uintptr(unsafe.Pointer(name)))
	if ok, _, _ := user32.NewProc("IsClipboardFormatAvailable").Call(private); ok == 0 {
		t.Fatal("copy is not kept out of the clipboard history")
	}
}
