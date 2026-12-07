//go:build windows

package main

import "unsafe"

// Compile-time checks that Go structs match the 64-bit Win32 layouts.
// Each pair fails to compile if the size is wrong in either direction.
var (
	_ [unsafe.Sizeof(keyboardInput{}) - 40]byte
	_ [40 - unsafe.Sizeof(keyboardInput{})]byte
	_ [unsafe.Sizeof(waveHdr{}) - 48]byte
	_ [48 - unsafe.Sizeof(waveHdr{})]byte
	_ [unsafe.Sizeof(notifyIconData{}) - 976]byte
	_ [976 - unsafe.Sizeof(notifyIconData{})]byte
	_ [unsafe.Sizeof(wndClassEx{}) - 80]byte
	_ [80 - unsafe.Sizeof(wndClassEx{})]byte
	_ [unsafe.Sizeof(msg{}) - 48]byte
	_ [48 - unsafe.Sizeof(msg{})]byte
	_ [unsafe.Sizeof(paintStruct{}) - 72]byte
	_ [72 - unsafe.Sizeof(paintStruct{})]byte
	_ [unsafe.Sizeof(kbdLLHookStruct{}) - 24]byte
	_ [24 - unsafe.Sizeof(kbdLLHookStruct{})]byte
	_ [unsafe.Sizeof(msLLHookStruct{}) - 32]byte
	_ [32 - unsafe.Sizeof(msLLHookStruct{})]byte
)
