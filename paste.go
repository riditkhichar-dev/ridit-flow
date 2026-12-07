//go:build windows

package main

import (
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Marker placed in dwExtraInfo of every key we inject.
const injectMarker = 0x52464C57 // "RFLW"

func keyEvent(vk uint16, up bool) keyboardInput {
	var flags uint32
	if up {
		flags |= KEYEVENTF_KEYUP
	}
	switch vk {
	case VK_LWIN, VK_RWIN, VK_RCONTROL, VK_RMENU:
		flags |= KEYEVENTF_EXTENDEDKEY
	}
	var scan uintptr
	if vk != VK_MASK {
		scan, _, _ = pMapVirtualKeyW.Call(uintptr(vk), 0)
	}
	return keyboardInput{Type: INPUT_KEYBOARD, Vk: vk, Scan: uint16(scan), Flags: flags, ExtraInfo: injectMarker}
}

func sendKeys(in []keyboardInput) {
	if len(in) == 0 {
		return
	}
	pSendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
}

// sendMaskedWinUp releases a Win key with a dummy keystroke in front of it so the
// Start menu does not open.
func sendMaskedWinUp(vk uint16) {
	sendKeys([]keyboardInput{keyEvent(VK_MASK, false), keyEvent(VK_MASK, true), keyEvent(vk, true)})
}

func sendEnter() {
	waitModifiersReleased(800 * time.Millisecond)
	sendKeys([]keyboardInput{keyEvent(VK_RETURN, false), keyEvent(VK_RETURN, true)})
}

func keyDown(vk int) bool {
	r, _, _ := pGetAsyncKeyState.Call(uintptr(vk))
	return r&0x8000 != 0
}

var modifierKeys = []uint16{VK_LWIN, VK_RWIN, VK_LCONTROL, VK_RCONTROL, VK_LMENU, VK_RMENU, VK_LSHIFT, VK_RSHIFT}

// waitModifiersReleased gives the user a moment to let go of Ctrl/Win/Alt/Shift,
// then forces key-ups for anything still held so a paste is a plain Ctrl+V.
func waitModifiersReleased(max time.Duration) {
	deadline := time.Now().Add(max)
	for time.Now().Before(deadline) {
		held := false
		for _, vk := range modifierKeys {
			if keyDown(int(vk)) {
				held = true
				break
			}
		}
		if !held {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	var in []keyboardInput
	for _, vk := range modifierKeys {
		if keyDown(int(vk)) {
			if vk == VK_LWIN || vk == VK_RWIN {
				in = append(in, keyEvent(VK_MASK, false), keyEvent(VK_MASK, true))
			}
			in = append(in, keyEvent(vk, true))
		}
	}
	if len(in) > 0 {
		logf("forced release of %d held modifier event(s) before paste", len(in))
		sendKeys(in)
		time.Sleep(30 * time.Millisecond)
	}
}

func openClipboard() bool {
	for i := 0; i < 25; i++ {
		if r, _, _ := pOpenClipboard.Call(mainHwnd); r != 0 {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// readClipboardText returns the current text (if any) and whether the clipboard
// held anything at all.
func readClipboardText() (text string, hasText bool, hasAny bool) {
	if !openClipboard() {
		return "", false, true
	}
	defer pCloseClipboard.Call()
	n, _, _ := pCountClipboardFormats.Call()
	hasAny = n > 0
	if r, _, _ := pIsClipboardFormatAvailable.Call(CF_UNICODETEXT); r == 0 {
		return "", false, hasAny
	}
	h, _, _ := pGetClipboardData.Call(CF_UNICODETEXT)
	if h == 0 {
		return "", false, hasAny
	}
	p, _, _ := pGlobalLock.Call(h)
	if p == 0 {
		return "", false, hasAny
	}
	defer pGlobalUnlock.Call(h)
	size, _, _ := pGlobalSize.Call(h)
	units := unsafe.Slice((*uint16)(ptrAt(p)), size/2)
	end := 0
	for end < len(units) && units[end] != 0 {
		end++
	}
	return windows.UTF16ToString(units[:end]), true, hasAny
}

func writeClipboardText(s string) bool {
	u, err := windows.UTF16FromString(s)
	if err != nil { // text contained a NUL; drop it
		u, _ = windows.UTF16FromString(stripNUL(s))
	}
	if !openClipboard() {
		return false
	}
	defer pCloseClipboard.Call()
	pEmptyClipboard.Call()
	n := uintptr(len(u) * 2)
	h, _, _ := pGlobalAlloc.Call(GMEM_MOVEABLE, n)
	if h == 0 {
		return false
	}
	p, _, _ := pGlobalLock.Call(h)
	if p == 0 {
		pGlobalFree.Call(h)
		return false
	}
	copy(unsafe.Slice((*uint16)(ptrAt(p)), len(u)), u)
	pGlobalUnlock.Call(h)
	if r, _, _ := pSetClipboardData.Call(CF_UNICODETEXT, h); r == 0 {
		pGlobalFree.Call(h)
		return false
	}
	return true // the system owns h now
}

func stripNUL(s string) string {
	b := []rune{}
	for _, r := range s {
		if r != 0 {
			b = append(b, r)
		}
	}
	return string(b)
}

// insertText pastes s into whatever window has focus and then puts the old
// clipboard text back.
func insertText(s string) {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
	waitModifiersReleased(2 * time.Second)
	old, hadText, _ := readClipboardText()
	if !writeClipboardText(s) {
		notifyError("Couldn't use the clipboard to insert text. Another app may be holding it.")
		return
	}
	seq, _, _ := pGetClipboardSequenceNumber.Call()
	time.Sleep(40 * time.Millisecond)
	sendKeys([]keyboardInput{
		keyEvent(VK_CONTROL, false), keyEvent(VK_V, false),
		keyEvent(VK_V, true), keyEvent(VK_CONTROL, true),
	})
	time.Sleep(400 * time.Millisecond)
	// Restore only if nobody else changed the clipboard in the meantime.
	if now, _, _ := pGetClipboardSequenceNumber.Call(); hadText && now == seq {
		writeClipboardText(old)
	}
}
