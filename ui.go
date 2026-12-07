//go:build windows

package main

import (
	"fmt"
	"math"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Everything in this file runs on the locked UI thread, except the small
// thread-safe helpers (setPill, notify*) that post or call Shell_NotifyIcon.

const (
	msgTray = WM_APP + 1
	msgPill = WM_APP + 2
	msgQuit = WM_APP + 3
	// msgReload = WM_APP + 4 (dashboard.go)
	msgMeeting = WM_APP + 5 // from the dashboard: wParam 1 start, 0 stop
	msgQuitNow = WM_APP + 6

	pillHidden    = 0
	pillListening = 1
	pillFixing    = 2
	pillMeeting   = 3  // red dot + elapsed time while meeting notes record
	pillMeetOn    = 10 // requests, resolved in applyPill
	pillMeetOff   = 11

	menuAutostart = 1
	menuPill      = 2
	menuKey       = 3
	menuQuit      = 4
	menuInfo      = 5
	menuAutoSend  = 6
	menuOpen      = 7
	menuMeeting   = 8
)

var (
	hInstance      uintptr
	mainHwnd       uintptr
	pillHwnd       uintptr
	wndProcCB      uintptr
	taskbarCreated uintptr
	appIcon        uintptr
	pillState      = pillHidden
	pillBrush      uintptr
	pillFont       uintptr
	barBrush       uintptr
	dimBrush       uintptr
	borderPen      uintptr
	animPhase      float64
	animLevel      float64
	pillW, pillH   int32
	trayMu         sync.Mutex
	trayTip        = "Ridit Flow"
	redBrush       uintptr
	timerFont      uintptr
)

func dpiScale() float64 {
	if pGetDpiForSystem.Find() == nil {
		if d, _, _ := pGetDpiForSystem.Call(); d > 0 {
			return float64(d) / 96
		}
	}
	return 1
}

func registerClass(name string, cursor bool) {
	wc := wndClassEx{
		WndProc:   wndProcCB,
		Instance:  hInstance,
		ClassName: u16(name),
		Icon:      appIcon,
		IconSm:    appIcon,
	}
	if cursor {
		wc.Cursor, _, _ = pLoadCursorW.Call(0, IDC_ARROW)
	}
	wc.Size = uint32(unsafe.Sizeof(wc))
	pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
}

func createWindows() {
	wndProcCB = windows.NewCallback(wndProc)
	appIcon = loadAppIcon()

	registerClass("RiditFlowMain", false)
	registerClass("RiditFlowPill", true)

	mainHwnd, _, _ = pCreateWindowExW.Call(0,
		uintptr(unsafe.Pointer(u16("RiditFlowMain"))), uintptr(unsafe.Pointer(u16("Ridit Flow"))),
		WS_OVERLAPPED, 0, 0, 0, 0, 0, 0, hInstance, 0)

	s := dpiScale()
	pillW, pillH = int32(72*s), int32(26*s)
	pillHwnd, _, _ = pCreateWindowExW.Call(
		WS_EX_TOPMOST|WS_EX_TOOLWINDOW|WS_EX_NOACTIVATE|WS_EX_LAYERED|WS_EX_TRANSPARENT,
		uintptr(unsafe.Pointer(u16("RiditFlowPill"))), uintptr(unsafe.Pointer(u16("Ridit Flow"))),
		WS_POPUP, 0, 0, uintptr(pillW), uintptr(pillH), 0, 0, hInstance, 0)
	pSetLayeredWindowAttributes.Call(pillHwnd, 0, 250, LWA_ALPHA)
	rgn, _, _ := pCreateRoundRectRgn.Call(0, 0, uintptr(pillW+1), uintptr(pillH+1), uintptr(pillH), uintptr(pillH))
	pSetWindowRgn.Call(pillHwnd, rgn, 1) // the window owns rgn now
	pillBrush, _, _ = pCreateSolidBrush.Call(rgb(0, 0, 0))
	barBrush, _, _ = pCreateSolidBrush.Call(rgb(255, 255, 255))
	dimBrush, _, _ = pCreateSolidBrush.Call(rgb(150, 150, 150))
	borderPen, _, _ = pCreatePen.Call(0, uintptr(int32(math.Max(1, math.Round(s)))), rgb(58, 58, 58))
	pillFont, _, _ = pCreateFontW.Call(uintptr(int32(-15*s)), 0, 0, 0, 600, 0, 0, 0, 1, 0, 0, 5, 0,
		uintptr(unsafe.Pointer(u16("Segoe UI"))))
	redBrush, _, _ = pCreateSolidBrush.Call(rgb(235, 64, 52))
	timerFont, _, _ = pCreateFontW.Call(uintptr(int32(-12*s)), 0, 0, 0, 600, 0, 0, 0, 1, 0, 0, 5, 0,
		uintptr(unsafe.Pointer(u16("Segoe UI"))))

	taskbarCreated, _, _ = pRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(u16("TaskbarCreated"))))
}

func rgb(r, g, b byte) uintptr { return uintptr(r) | uintptr(g)<<8 | uintptr(b)<<16 }

func loadAppIcon() uintptr {
	cx, _, _ := pGetSystemMetrics.Call(SM_CXSMICON)
	cy, _, _ := pGetSystemMetrics.Call(SM_CYSMICON)
	// go-winres stores the icon group under resource name "APP".
	h, _, _ := pLoadImageW.Call(hInstance, uintptr(unsafe.Pointer(u16("APP"))), IMAGE_ICON, cx, cy, LR_DEFAULTCOLOR)
	if h == 0 {
		h, _, _ = pLoadImageW.Call(hInstance, 1, IMAGE_ICON, cx, cy, LR_DEFAULTCOLOR)
	}
	if h == 0 {
		h, _, _ = pLoadImageW.Call(0, IDI_APPLICATION, IMAGE_ICON, cx, cy, LR_SHARED)
	}
	return h
}

func wndProc(hwnd, m, wParam, lParam uintptr) uintptr {
	if hwnd == pillHwnd && pillHwnd != 0 {
		switch m {
		case WM_PAINT:
			paintPill(hwnd)
			return 0
		case WM_ERASEBKGND:
			return 1
		case WM_TIMER:
			tickPill()
			return 0
		case WM_NCHITTEST:
			return HTTRANSPARENT
		case WM_MOUSEACTIVATE:
			return MA_NOACTIVATE
		}
	} else {
		switch m {
		case msgTray:
			switch lParam & 0xFFFF {
			case WM_RBUTTONUP:
				showMenu()
			case WM_LBUTTONUP:
				go openDashboard()
			}
			return 0
		case msgPill:
			applyPill(int(wParam))
			return 0
		case msgReload:
			old := getCfg().GroqAPIKey
			loadConfig()
			if k := getCfg().GroqAPIKey; k != "" && k != old {
				go refreshModels(k)
			}
			if !getCfg().ShowPill {
				applyPill(pillHidden)
			}
			return 0
		case msgMeeting:
			if wParam == 1 {
				go startMeeting()
			} else {
				go stopMeeting(false)
			}
			return 0
		case msgQuit:
			if meetingActive.Load() {
				// Save what we have first (waits up to ~20 s for the last part).
				go func() {
					stopMeeting(true)
					pPostMessageW.Call(mainHwnd, msgQuitNow, 0, 0)
				}()
				return 0
			}
			pDestroyWindow.Call(mainHwnd)
			return 0
		case msgQuitNow:
			pDestroyWindow.Call(mainHwnd)
			return 0
		case WM_CLOSE:
			return 0 // only Quit from the tray ends the app
		case WM_DESTROY:
			if hwnd == mainHwnd {
				removeTray()
				pPostQuitMessage.Call(0)
			}
			return 0
		}
		if m == taskbarCreated && taskbarCreated != 0 {
			addTray() // Explorer restarted
			return 0
		}
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, m, wParam, lParam)
	return r
}

// ---- listening pill ----

// setPill can be called from any goroutine.
func setPill(state int) {
	pPostMessageW.Call(mainHwnd, msgPill, uintptr(state), 0)
}

func applyPill(state int) {
	switch state {
	case pillMeetOn: // don't interrupt a dictation's pill; it comes back afterwards
		if pillState == pillListening || pillState == pillFixing {
			return
		}
		state = pillMeeting
	case pillMeetOff:
		if pillState != pillMeeting {
			return
		}
		state = pillHidden
	}
	if (state == pillListening || state == pillFixing) && !getCfg().ShowPill {
		state = pillHidden
	}
	// While meeting notes record, the pill always shows the red dot and timer
	// (even with the listening pill turned off): it's the recording indicator.
	if state == pillHidden && meetingActive.Load() {
		state = pillMeeting
	}
	pillState = state
	if state == pillHidden {
		pKillTimer.Call(pillHwnd, 1)
		pShowWindow.Call(pillHwnd, SW_HIDE)
		animLevel = 0
		return
	}
	var wa rect
	pSystemParametersInfoW.Call(SPI_GETWORKAREA, 0, uintptr(unsafe.Pointer(&wa)), 0)
	// Centred horizontally, just above the taskbar.
	x := wa.Left + (wa.Right-wa.Left-pillW)/2
	y := wa.Bottom - pillH - int32(28*dpiScale())
	if state == pillMeeting {
		// Bottom-right, so it never covers Zoom's or Meet's controls bar.
		pSetTimer.Call(pillHwnd, 1, 500, 0) // the clock only needs 2 fps
		x = wa.Right - pillW - int32(16*dpiScale())
		y = wa.Bottom - pillH - int32(14*dpiScale())
	} else {
		pSetTimer.Call(pillHwnd, 1, 33, 0) // ~30 fps animation
	}
	const hwndTopmost = ^uintptr(0) // HWND_TOPMOST = -1
	pSetWindowPos.Call(pillHwnd, hwndTopmost, uintptr(x), uintptr(y), uintptr(pillW), uintptr(pillH), SWP_NOACTIVATE)
	pInvalidateRect.Call(pillHwnd, 0, 1)
	pShowWindow.Call(pillHwnd, SW_SHOWNOACTIVATE)
}

// tickPill advances the waveform animation; runs on the UI thread from WM_TIMER.
func tickPill() {
	if pillState == pillMeeting {
		pInvalidateRect.Call(pillHwnd, 0, 0)
		return
	}
	target := 0.0
	if pillState == pillListening {
		lv := float64(micLevel.Load())
		target = math.Sqrt(math.Min(1, math.Max(0, (lv-250)/9000)))
	}
	if target > animLevel {
		animLevel += (target - animLevel) * 0.55 // rise fast
	} else {
		animLevel += (target - animLevel) * 0.18 // fall smoothly
	}
	animPhase += 0.33
	pInvalidateRect.Call(pillHwnd, 0, 0)
}

// paintPill draws a black pill with moving white bars, double-buffered.
func paintPill(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := pBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	defer pEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	var rc rect
	pGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	w, h := rc.Right-rc.Left, rc.Bottom-rc.Top
	mdc, _, _ := pCreateCompatibleDC.Call(hdc)
	bmp, _, _ := pCreateCompatibleBitmap.Call(hdc, uintptr(w), uintptr(h))
	oldBmp, _, _ := pSelectObject.Call(mdc, bmp)
	pFillRect.Call(mdc, uintptr(unsafe.Pointer(&rc)), pillBrush)

	s := dpiScale()
	if pillState == pillMeeting {
		paintMeetingPill(mdc, w, h, s)
	} else {
		paintBars(mdc, w, h, s)
	}
	// thin grey outline, like the reference pill
	oldPen, _, _ := pSelectObject.Call(mdc, borderPen)
	nullBrush, _, _ := pGetStockObject.Call(5) // NULL_BRUSH
	oldBr, _, _ := pSelectObject.Call(mdc, nullBrush)
	pRoundRect.Call(mdc, 0, 0, uintptr(w), uintptr(h), uintptr(h), uintptr(h))
	pSelectObject.Call(mdc, oldBr)
	pSelectObject.Call(mdc, oldPen)
	pBitBlt.Call(hdc, 0, 0, uintptr(w), uintptr(h), mdc, 0, 0, SRCCOPY)
	pSelectObject.Call(mdc, oldBmp)
	pDeleteObject.Call(bmp)
	pDeleteDC.Call(mdc)
}

// paintMeetingPill: a small red dot and the elapsed time, centred.
func paintMeetingPill(mdc uintptr, w, h int32, s float64) {
	sec := int(time.Since(time.Unix(0, meetStartNano.Load())).Seconds())
	txt := fmt.Sprintf("%d:%02d", sec/60, sec%60)
	if sec >= 3600 {
		txt = fmt.Sprintf("%d:%02d:%02d", sec/3600, sec/60%60, sec%60)
	}
	t := u16(txt)
	oldFont, _, _ := pSelectObject.Call(mdc, timerFont)
	var tr rect
	pDrawTextW.Call(mdc, uintptr(unsafe.Pointer(t)), ^uintptr(0), uintptr(unsafe.Pointer(&tr)), DT_CALCRECT|DT_SINGLELINE|DT_NOPREFIX)
	tw := tr.Right - tr.Left
	d := int32(math.Max(5, math.Round(6*s)))
	gap := int32(math.Round(5 * s))
	x := (w - (d + gap + tw)) / 2
	// dot (filled with a null pen so it stays round and crisp)
	nullPen, _, _ := pGetStockObject.Call(8) // NULL_PEN
	oldPen, _, _ := pSelectObject.Call(mdc, nullPen)
	oldBr, _, _ := pSelectObject.Call(mdc, redBrush)
	dy := (h - d) / 2
	pEllipse.Call(mdc, uintptr(x), uintptr(dy), uintptr(x+d+1), uintptr(dy+d+1))
	pSelectObject.Call(mdc, oldBr)
	pSelectObject.Call(mdc, oldPen)
	pSetBkMode.Call(mdc, 1) // TRANSPARENT
	pSetTextColor.Call(mdc, rgb(255, 255, 255))
	r := rect{Left: x + d + gap, Top: 0, Right: x + d + gap + tw + 2, Bottom: h}
	pDrawTextW.Call(mdc, uintptr(unsafe.Pointer(t)), ^uintptr(0), uintptr(unsafe.Pointer(&r)), DT_VCENTER|DT_SINGLELINE|DT_NOPREFIX)
	pSelectObject.Call(mdc, oldFont)
}

// paintBars: the moving white voice bars (or the "fixing" dot).
func paintBars(mdc uintptr, w, h int32, s float64) {
	const n = 13
	bw := int32(math.Max(1, math.Round(s)))
	gap := int32(math.Max(1, math.Round(s)))
	total := n*bw + (n-1)*gap
	x := (w - total) / 2
	minH := float64(h) * 0.16
	maxH := float64(h) * 0.5
	for i := 0; i < n; i++ {
		c := float64(i) - float64(n-1)/2
		env := math.Exp(-c * c / 14) // taller in the middle
		var bh float64
		brush := barBrush
		if pillState == pillFixing {
			// a small dot travelling left to right while the text is being fixed
			d := math.Mod(animPhase*0.9, n+3) - 1.5 - float64(i)
			bh = minH*(0.7+0.6*env) + maxH*0.18*math.Max(0, 1-math.Abs(d)/1.5)
			brush = dimBrush
			if math.Abs(d) < 1.5 {
				brush = barBrush
			}
		} else {
			wave := 0.55 + 0.45*math.Sin(animPhase*1.3+float64(i)*0.85)*math.Sin(animPhase*0.7+float64(i)*0.37+1)
			bh = minH*(0.7+0.6*env) + (maxH-minH)*animLevel*env*wave
			if animLevel < 0.03 {
				brush = dimBrush // silent: flat, still dots
			}
		}
		top := int32((float64(h) - bh) / 2)
		r := rect{Left: x, Top: top, Right: x + bw, Bottom: top + int32(bh)}
		pFillRect.Call(mdc, uintptr(unsafe.Pointer(&r)), brush)
		x += bw + gap
	}
}

// ---- tray ----

func trayData() notifyIconData {
	var nid notifyIconData
	nid.Size = uint32(unsafe.Sizeof(nid))
	nid.Wnd = mainHwnd
	nid.ID = 1
	return nid
}

func addTray() {
	trayMu.Lock()
	defer trayMu.Unlock()
	nid := trayData()
	nid.Flags = NIF_MESSAGE | NIF_ICON | NIF_TIP
	nid.CallbackMessage = msgTray
	nid.Icon = appIcon
	copyUTF16(nid.Tip[:], trayTip)
	pShellNotifyIconW.Call(NIM_ADD, uintptr(unsafe.Pointer(&nid)))
}

// setTrayTip changes the tray icon's hover text (any goroutine).
func setTrayTip(text string) {
	trayMu.Lock()
	defer trayMu.Unlock()
	trayTip = text
	nid := trayData()
	nid.Flags = NIF_TIP
	copyUTF16(nid.Tip[:], text)
	pShellNotifyIconW.Call(NIM_MODIFY, uintptr(unsafe.Pointer(&nid)))
}

func removeTray() {
	trayMu.Lock()
	defer trayMu.Unlock()
	nid := trayData()
	pShellNotifyIconW.Call(NIM_DELETE, uintptr(unsafe.Pointer(&nid)))
}

func balloon(text string, flags uint32) {
	trayMu.Lock()
	defer trayMu.Unlock()
	nid := trayData()
	nid.Flags = NIF_INFO
	nid.InfoFlags = flags | NIIF_NOSOUND
	copyUTF16(nid.InfoTitle[:], "Ridit Flow")
	copyUTF16(nid.Info[:], text)
	pShellNotifyIconW.Call(NIM_MODIFY, uintptr(unsafe.Pointer(&nid)))
}

func notifyError(text string) {
	logf("error shown: %s", text)
	balloon(text, NIIF_ERROR)
}

func notifyInfo(text string) { balloon(text, NIIF_INFO) }

func showMenu() {
	c := getCfg()
	menu, _, _ := pCreatePopupMenu.Call()
	defer pDestroyMenu.Call(menu)
	add := func(flags, id uintptr, text string) {
		p := u16(text)
		pAppendMenuW.Call(menu, flags, id, uintptr(unsafe.Pointer(p)))
	}
	add(MF_STRING|MF_GRAYED, menuInfo, "Hold Ctrl+Win or click mouse Back to talk. Say \"press enter\" to send.")
	add(MF_SEPARATOR, 0, "")
	add(MF_STRING|MF_DEFAULT, menuOpen, "Open Ridit Flow")
	if meetingActive.Load() {
		sec := int(time.Since(time.Unix(0, meetStartNano.Load())).Seconds())
		add(MF_STRING, menuMeeting, fmt.Sprintf("Stop meeting notes (%d:%02d)", sec/60, sec%60))
	} else {
		add(MF_STRING, menuMeeting, "Start meeting notes")
	}
	add(MF_SEPARATOR, 0, "")
	check := func(on bool) uintptr {
		if on {
			return MF_CHECKED
		}
		return 0
	}
	add(MF_STRING|check(c.Autostart), menuAutostart, "Start with Windows")
	add(MF_STRING|check(c.ShowPill), menuPill, "Show listening pill")
	add(MF_STRING|check(c.AutoSend), menuAutoSend, "Auto-send (press Enter after every dictation)")
	add(MF_STRING, menuKey, "Change API key")
	add(MF_SEPARATOR, 0, "")
	add(MF_STRING, menuQuit, "Quit")

	var pt point
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	pSetForegroundWindow.Call(mainHwnd) // required so the menu closes when you click away
	cmd, _, _ := pTrackPopupMenu.Call(menu, TPM_RETURNCMD|TPM_RIGHTBUTTON|TPM_NONOTIFY,
		uintptr(pt.X), uintptr(pt.Y), 0, mainHwnd, 0)
	pPostMessageW.Call(mainHwnd, WM_NULL, 0, 0)

	switch cmd {
	case menuAutostart:
		on := !c.Autostart
		updateCfg(func(c *Config) { c.Autostart = on })
		if err := setAutostart(on); err != nil {
			notifyError("Couldn't update the Start with Windows setting: " + err.Error())
		}
	case menuPill:
		on := !c.ShowPill
		updateCfg(func(c *Config) { c.ShowPill = on })
		if !on {
			applyPill(pillHidden)
		}
	case menuAutoSend:
		on := !c.AutoSend
		updateCfg(func(c *Config) { c.AutoSend = on })
	case menuOpen:
		go openDashboard()
	case menuMeeting:
		go toggleMeeting()
	case menuKey:
		go promptForKey(false)
	case menuQuit:
		pPostMessageW.Call(mainHwnd, msgQuit, 0, 0)
	}
}
