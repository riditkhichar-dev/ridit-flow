//go:build windows

// Ridit Flow: push-to-talk dictation for Windows.
//
//	Hold Ctrl+Win      -> talk, release to insert the text
//	Mouse Back button  -> click to start, click again to insert
//	Mouse Forward      -> Enter (send the message)
package main

import (
	"errors"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func init() {
	// Hooks, windows and the message loop must all live on one OS thread.
	runtime.LockOSThread()
}

// ---- events from the hooks to the worker ----

type evKind int

const (
	evComboDown evKind = iota
	evComboUp
	evMouseToggle
	evEnter
	evAutoStop
	evComboArm
	evComboCancel
)

type event struct {
	kind evKind
	gen  int
}

var events = make(chan event, 64)

func post(e event) {
	select {
	case events <- e:
	default: // never block inside a hook
	}
}

// ---- low-level hooks (run on the UI thread; must stay fast) ----

var (
	kbHook, msHook            uintptr
	lctrl, rctrl, lwin, rwin  bool
	comboActive, comboUsedWin bool
)

func kbProc(nCode, wParam, lParam uintptr) uintptr {
	if int32(nCode) == 0 {
		k := *(**kbdLLHookStruct)(unsafe.Pointer(&lParam))
		if k.Flags&LLKHF_INJECTED == 0 {
			down := wParam == WM_KEYDOWN || wParam == WM_SYSKEYDOWN
			up := wParam == WM_KEYUP || wParam == WM_SYSKEYUP
			if down || up {
				isWin := false
				switch k.VkCode {
				case VK_LCONTROL, VK_RCONTROL:
					if k.VkCode == VK_LCONTROL {
						lctrl = down
					} else {
						rctrl = down
					}
					// Windows can hide a Win key-up from hooks (Win+L, lock screen,
					// UAC prompts), leaving Win "stuck" so plain Ctrl started dictation.
					// Re-read the real Win state whenever Ctrl changes.
					lwin, rwin = keyDown(VK_LWIN), keyDown(VK_RWIN)
				case VK_LWIN, VK_RWIN:
					if k.VkCode == VK_LWIN {
						lwin = down
					} else {
						rwin = down
					}
					isWin = true
					lctrl, rctrl = keyDown(VK_LCONTROL), keyDown(VK_RCONTROL)
				}
				if down && comboActive && !isWin && k.VkCode != VK_LCONTROL && k.VkCode != VK_RCONTROL {
					post(event{kind: evComboCancel}) // e.g. Ctrl+Win+D / arrows: not dictation
				}
				both := (lctrl || rctrl) && (lwin || rwin)
				if both && !comboActive {
					comboActive, comboUsedWin = true, true
					post(event{kind: evComboDown})
				} else if !both && comboActive {
					comboActive = false
					post(event{kind: evComboUp})
				}
				if isWin && up && comboUsedWin {
					if !lwin && !rwin {
						comboUsedWin = false
					}
					// Swallow the real Win-up and replay it behind a dummy key,
					// so Windows doesn't treat it as "Win tapped" and open Start.
					sendMaskedWinUp(uint16(k.VkCode))
					return 1
				}
			}
		}
	}
	r, _, _ := pCallNextHookEx.Call(0, nCode, wParam, lParam)
	return r
}

func msProc(nCode, wParam, lParam uintptr) uintptr {
	if int32(nCode) == 0 && (wParam == WM_XBUTTONDOWN || wParam == WM_XBUTTONUP) {
		m := *(**msLLHookStruct)(unsafe.Pointer(&lParam))
		if m.Flags&LLMHF_INJECTED == 0 {
			switch m.MouseData >> 16 {
			case 1: // XBUTTON1 = Back
				if wParam == WM_XBUTTONDOWN {
					post(event{kind: evMouseToggle})
				}
				return 1 // swallow so the browser doesn't go back
			case 2: // XBUTTON2 = Forward
				if wParam == WM_XBUTTONDOWN {
					post(event{kind: evEnter})
				}
				return 1
			}
		}
	}
	r, _, _ := pCallNextHookEx.Call(0, nCode, wParam, lParam)
	return r
}

func installHooks() error {
	kb, _, err := pSetWindowsHookExW.Call(WH_KEYBOARD_LL, windows.NewCallback(kbProc), hInstance, 0)
	if kb == 0 {
		return err
	}
	ms, _, err := pSetWindowsHookExW.Call(WH_MOUSE_LL, windows.NewCallback(msProc), hInstance, 0)
	if ms == 0 {
		pUnhookWindowsHookEx.Call(kb)
		return err
	}
	kbHook, msHook = kb, ms
	return nil
}

// ---- worker: owns recording state, hands slow work to goroutines ----

const (
	srcCombo = 1
	srcMouse = 2

	minPCMBytes  = sampleRate * 2 * 3 / 10 // 0.3 s
	maxRecording = 5 * time.Minute
	silencePeak  = 300 // of 32767; below this the clip is treated as silence
)

var (
	busy    atomic.Bool
	recApp  string        // app in front when recording started
	recSite <-chan string // website in that browser tab, found while you talk
)

func worker() {
	var rec *recorder
	src, gen := 0, 0
	comboHeld, comboGen := false, 0

	start := func(s int) {
		if busy.Load() {
			return // still inserting the last one
		}
		if getCfg().GroqAPIKey == "" {
			notifyError("Add your Groq API key first: right-click the tray icon, Change API key.")
			go promptForKey(false)
			return
		}
		r, err := startRecorder()
		if err != nil {
			notifyError(err.Error())
			return
		}
		rec, src = r, s
		dictating.Store(true) // keeps your dictation out of meeting notes
		recApp, recSite = foregroundApp()
		gen++
		g := gen
		time.AfterFunc(maxRecording, func() { post(event{kind: evAutoStop, gen: g}) })
		setPill(pillListening)
	}

	stop := func() {
		pcm := rec.stop()
		rec, src = nil, 0
		dictating.Store(false)
		if len(pcm) < minPCMBytes {
			setPill(pillHidden)
			return
		}
		if pcmPeak(pcm) < silencePeak {
			logf("recording was silent (%d ms), ignored", len(pcm)/32)
			setPill(pillHidden)
			return
		}
		busy.Store(true)
		setPill(pillFixing)
		app, siteCh := recApp, recSite
		go func() {
			site := ""
			select {
			case site = <-siteCh:
			case <-time.After(2 * time.Second):
			}
			process(pcm, app, site)
		}()
	}

	for e := range events {
		switch e.kind {
		case evEnter:
			go sendEnter()
		case evComboDown:
			// Wait a moment so a quick Ctrl+Win tap or shortcut never flashes the pill.
			comboHeld = true
			comboGen++
			cg := comboGen
			time.AfterFunc(250*time.Millisecond, func() { post(event{kind: evComboArm, gen: cg}) })
		case evComboArm:
			// Double-check both keys are physically held right now.
			bothHeld := (keyDown(VK_LCONTROL) || keyDown(VK_RCONTROL)) && (keyDown(VK_LWIN) || keyDown(VK_RWIN))
			if comboHeld && e.gen == comboGen && rec == nil && bothHeld {
				start(srcCombo)
			}
		case evComboCancel:
			comboHeld = false
			comboGen++
			if rec != nil && src == srcCombo {
				rec.stop()
				rec, src = nil, 0
				dictating.Store(false)
				setPill(pillHidden)
			}
		case evComboUp:
			comboHeld = false
			if rec != nil && src == srcCombo {
				stop()
			}
		case evMouseToggle:
			if rec == nil {
				start(srcMouse)
			} else {
				stop()
			}
		case evAutoStop:
			if rec != nil && e.gen == gen {
				stop()
			}
		}
	}
}

func process(pcm []byte, app, site string) {
	defer func() {
		if r := recover(); r != nil {
			logf("panic while processing: %v", r)
		}
		busy.Store(false)
		setPill(pillHidden)
	}()
	key := getCfg().GroqAPIKey
	t0 := time.Now()
	raw, err := transcribe(key, makeWAV(pcm))
	if err != nil {
		if errors.Is(err, errUnauthorized) {
			notifyError("Groq rejected your API key. Right-click the tray icon and choose Change API key.")
		} else {
			notifyError("Transcription failed: " + err.Error())
		}
		return
	}
	if raw == "" {
		logf("empty transcript (%d ms audio)", len(pcm)/32)
		return
	}
	raw, spokenSend := stripSendCommand(raw)
	t1 := time.Now()
	text := raw
	if text != "" {
		text = cleanup(key, raw, toneFor(app, site))
		var s2 bool
		text, s2 = stripSendCommand(text)
		spokenSend = spokenSend || s2
		insertText(text)
		appendHistory(text, len(pcm)/32, app, site)
	}
	t2 := time.Now()
	if spokenSend || getCfg().AutoSend {
		time.Sleep(120 * time.Millisecond)
		sendEnter()
	}
	logf("dictation ok: audio %d ms, stt %d ms, cleanup %d ms, %d -> %d chars",
		len(pcm)/32, t1.Sub(t0).Milliseconds(), t2.Sub(t1).Milliseconds(), len(raw), len(text))
}

// ---- entry point ----

func main() {
	if code, handled := runCLI(os.Args[1:]); handled {
		os.Exit(code)
	}
	if len(os.Args) > 1 && os.Args[1] == "--dashboard" {
		os.Exit(runDashboard())
	}
	initPaths()

	mutexName, _ := windows.UTF16PtrFromString(`Local\RiditFlowSingleInstance`)
	mu, err := windows.CreateMutex(nil, false, mutexName)
	if err == windows.ERROR_ALREADY_EXISTS {
		openDashboard() // already running: opening the app again shows its window
		return
	}
	defer windows.CloseHandle(mu)

	existed := loadConfig()
	if !existed {
		_ = saveConfig() // write the defaults (pill on, autostart on)
	}
	logf("Ridit Flow starting")
	recoverMeetings()

	if pSetProcessDPIAware.Find() == nil {
		pSetProcessDPIAware.Call()
	}
	var mod windows.Handle
	_ = windows.GetModuleHandleEx(0, nil, &mod)
	hInstance = uintptr(mod)

	createWindows()
	addTray()

	if getCfg().Autostart {
		if err := setAutostart(true); err != nil {
			logf("autostart registry write failed: %v", err)
		}
	}

	if err := installHooks(); err != nil {
		logf("installing hooks failed: %v", err)
		messageBox("Ridit Flow couldn't install its keyboard/mouse hooks:\n"+err.Error(), "Ridit Flow", MB_ICONERROR)
		return
	}

	go worker()
	if key := getCfg().GroqAPIKey; key == "" {
		go promptForKey(true)
	} else {
		go refreshModels(key)
	}

	var m msg
	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}

	pUnhookWindowsHookEx.Call(kbHook)
	pUnhookWindowsHookEx.Call(msHook)
	logf("Ridit Flow stopped")
}

func refreshModels(key string) {
	ids, err := listModels(key)
	if err != nil {
		if errors.Is(err, errUnauthorized) {
			notifyError("Groq rejected your saved API key. Right-click the tray icon and choose Change API key.")
		} else {
			logf("could not list models: %v", err)
		}
		return
	}
	chooseModels(ids, getCfg().CleanupModel)
}

// sendCmdRe matches a spoken "send" command at the very end of a dictation.
var sendCmdRe = regexp.MustCompile(`(?i)[\s,.;:!-]*\b(?:(?:press|hit) enter|send it|send karo|send kar do|enter (?:dabao|daba do))[\s.!]*$`)

// stripSendCommand removes a trailing "press enter" / "send it" and reports whether it was there.
// toneFor picks the writing style set for this website, else for this app.
func toneFor(app, site string) string {
	t := getCfg().Tones
	if site != "" && t[site] != "" {
		return t[site]
	}
	return t[app]
}

func stripSendCommand(s string) (string, bool) {
	loc := sendCmdRe.FindStringIndex(s)
	if loc == nil {
		return s, false
	}
	return strings.TrimSpace(s[:loc[0]]), true
}
