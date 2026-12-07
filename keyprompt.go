//go:build windows

package main

import (
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

var prompting atomic.Bool

// ---- native Win32 key dialog (in-memory DLGTEMPLATE, no child processes) ----

var (
	pDialogBoxIndirectParamW = user32.NewProc("DialogBoxIndirectParamW")
	pEndDialog               = user32.NewProc("EndDialog")
	pGetDlgItem              = user32.NewProc("GetDlgItem")
	pGetDlgItemTextW         = user32.NewProc("GetDlgItemTextW")
	pSetFocus                = user32.NewProc("SetFocus")
	pSendMessageW            = user32.NewProc("SendMessageW")
)

const (
	idOK       = 1
	idCancel   = 2
	idKeyEdit  = 100
	idKeyLabel = 101

	wmInitDialog = 0x0110
	wmSetIcon    = 0x0080
	emLimitText  = 0x00C5

	wsChild      = 0x40000000
	wsVisible    = 0x10000000
	wsTabStop    = 0x00010000
	wsGroup      = 0x00020000
	wsBorder     = 0x00800000
	wsCaption    = 0x00C00000
	wsSysMenu    = 0x00080000
	dsModalFrame = 0x0080
	dsSetFont    = 0x0040
	dsSetFgnd    = 0x0200
	dsCenter     = 0x0800
	esPassword   = 0x0020
	esAutoHScrl  = 0x0080
	bsDefPush    = 0x0001
	ssNoPrefix   = 0x0080
	wsExTopmost  = 0x00000008
	wsExDlgFrame = 0x00000001

	atomButton = 0x0080
	atomEdit   = 0x0081
	atomStatic = 0x0082

	maxKeyLen = 512
)

// dlgTemplate builds a DLGTEMPLATE (+ items) as a WORD stream.
type dlgTemplate struct{ w []uint16 }

func (t *dlgTemplate) word(v uint16)  { t.w = append(t.w, v) }
func (t *dlgTemplate) dword(v uint32) { t.w = append(t.w, uint16(v), uint16(v>>16)) }
func (t *dlgTemplate) str(s string) {
	u, _ := windows.UTF16FromString(s) // includes the terminating 0
	t.w = append(t.w, u...)
}
func (t *dlgTemplate) align() { // items start on a DWORD boundary
	if len(t.w)%2 != 0 {
		t.w = append(t.w, 0)
	}
}
func (t *dlgTemplate) item(style, ex uint32, x, y, cx, cy int16, id uint16, atom uint16, text string) {
	t.align()
	t.dword(style)
	t.dword(ex)
	t.word(uint16(x))
	t.word(uint16(y))
	t.word(uint16(cx))
	t.word(uint16(cy))
	t.word(id)
	t.word(0xFFFF)
	t.word(atom)
	t.str(text)
	t.word(0) // no creation data
}

func buildKeyDialog() []uint16 {
	t := &dlgTemplate{}
	t.dword(wsPopupStyle | wsCaption | wsSysMenu | dsModalFrame | dsSetFont | dsSetFgnd | dsCenter)
	t.dword(wsExTopmost | wsExDlgFrame)
	t.word(4)                          // control count
	t.word(0)                          // x
	t.word(0)                          // y
	t.word(250)                        // cx (dialog units)
	t.word(78)                         // cy
	t.word(0)                          // no menu
	t.word(0)                          // default class
	t.str("Ridit Flow - Groq API key") // title
	t.word(9)                          // font size (pt)
	t.str("Segoe UI")

	t.item(wsChild|wsVisible|ssNoPrefix, 0, 7, 7, 236, 20, idKeyLabel, atomStatic,
		"Paste your Groq API key below (get a free one at console.groq.com/keys).\r\nIt is stored only on this PC.")
	t.item(wsChild|wsVisible|wsTabStop|wsGroup|wsBorder|esPassword|esAutoHScrl, 0, 7, 32, 236, 14, idKeyEdit, atomEdit, "")
	t.item(wsChild|wsVisible|wsTabStop|wsGroup|bsDefPush, 0, 139, 56, 50, 15, idOK, atomButton, "Save")
	t.item(wsChild|wsVisible|wsTabStop, 0, 193, 56, 50, 15, idCancel, atomButton, "Cancel")
	return t.w
}

const wsPopupStyle = WS_POPUP

var (
	keyDlgOnce sync.Once
	keyDlgCB   uintptr
	keyDlgOut  string // written by the dialog proc, read once by askKeyDialog
)

func keyDlgProc(hwnd, m, wParam, lParam uintptr) uintptr {
	switch m {
	case wmInitDialog:
		if appIcon != 0 {
			pSendMessageW.Call(hwnd, wmSetIcon, 0, appIcon) // ICON_SMALL
			pSendMessageW.Call(hwnd, wmSetIcon, 1, appIcon) // ICON_BIG
		}
		const hwndTopmost = ^uintptr(0)
		const swpNoMoveSize = 0x0001 | 0x0002
		pSetWindowPos.Call(hwnd, hwndTopmost, 0, 0, 0, 0, swpNoMoveSize)
		pSetForegroundWindow.Call(hwnd)
		edit, _, _ := pGetDlgItem.Call(hwnd, idKeyEdit)
		pSendMessageW.Call(edit, emLimitText, maxKeyLen, 0)
		pSetFocus.Call(edit)
		return 0 // we set the focus ourselves
	case WM_COMMAND:
		switch wParam & 0xFFFF {
		case idOK:
			buf := make([]uint16, maxKeyLen+1)
			n, _, _ := pGetDlgItemTextW.Call(hwnd, idKeyEdit, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
			keyDlgOut = windows.UTF16ToString(buf[:n])
			for i := range buf {
				buf[i] = 0
			}
			pEndDialog.Call(hwnd, idOK)
			return 1
		case idCancel:
			keyDlgOut = ""
			pEndDialog.Call(hwnd, idCancel)
			return 1
		}
	case WM_CLOSE:
		keyDlgOut = ""
		pEndDialog.Call(hwnd, idCancel)
		return 1
	}
	return 0
}

// askKeyDialog shows a small always-on-top modal box with a masked field.
// It returns "" when the user cancels. The key is never logged.
func askKeyDialog() (string, error) {
	keyDlgOnce.Do(func() { keyDlgCB = windows.NewCallback(keyDlgProc) })

	// A modal dialog runs its own message loop on the calling thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	tmpl := buildKeyDialog()
	keyDlgOut = ""
	r, _, callErr := pDialogBoxIndirectParamW.Call(hInstance, uintptr(unsafe.Pointer(&tmpl[0])), 0, keyDlgCB, 0)
	runtime.KeepAlive(tmpl)
	if int(r) <= 0 { // -1 = failure, 0 = invalid parent
		if callErr == nil || callErr == windows.ERROR_SUCCESS {
			callErr = errors.New("DialogBoxIndirectParamW failed")
		}
		return "", callErr
	}
	out := keyDlgOut
	keyDlgOut = ""
	if r != idOK {
		return "", nil
	}
	return cleanKey(out), nil
}

func cleanKey(s string) string {
	s = strings.TrimPrefix(s, "\uFEFF")
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "\"'` ")
	return strings.TrimSpace(s)
}

// promptForKey asks for a key, checks it with Groq and saves it.
func promptForKey(firstRun bool) {
	if !prompting.CompareAndSwap(false, true) {
		return
	}
	defer prompting.Store(false)

	for {
		key, err := askKeyDialog()
		if err != nil {
			logf("key dialog failed: %v", err)
			messageBox("Couldn't open the API key box.\n\nYou can also put your key in:\n"+cfgPath+"\nas \"groq_api_key\", then restart Ridit Flow.",
				"Ridit Flow", MB_ICONERROR)
			return
		}
		if key == "" {
			if firstRun || getCfg().GroqAPIKey == "" {
				messageBox("Ridit Flow needs a Groq API key to turn speech into text.\n\nRight-click the Ridit Flow tray icon and choose \"Change API key\" when you have one.",
					"Ridit Flow", MB_ICONINFORMATION)
			}
			return
		}
		ids, err := listModels(key)
		if errors.Is(err, errUnauthorized) {
			logf("API key rejected by Groq")
			messageBox("Groq rejected that API key. Please check it and try again.", "Ridit Flow", MB_ICONWARNING)
			continue
		}
		updateCfg(func(c *Config) { c.GroqAPIKey = key })
		if err != nil {
			logf("could not verify key: %v", err)
			messageBox("Saved your key, but couldn't reach Groq to check it right now:\n"+err.Error(), "Ridit Flow", MB_ICONWARNING)
			return
		}
		chooseModels(ids, getCfg().CleanupModel)
		logf("API key saved and verified")
		notifyInfo("Ready. Hold Ctrl+Win, or click your mouse Back button, and speak.")
		return
	}
}
