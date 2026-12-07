//go:build windows

package main

// The dashboard is a separate process (RiditFlow.exe --dashboard) that
// draws its UI with the WebView2 runtime built into Windows 10/11. It only
// runs while its window is open; closing it frees everything, so the
// always-on dictation process stays tiny and its hooks are never blocked.

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unsafe"

	webview2 "github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
)

//go:embed dashboard.html
var dashboardHTML string

const appVersion = "1.5.0"

var (
	dwmapi                 = windows.NewLazySystemDLL("dwmapi.dll")
	pDwmSetWindowAttribute = dwmapi.NewProc("DwmSetWindowAttribute")
	pFindWindowW           = user32.NewProc("FindWindowW")
	pIsIconic              = user32.NewProc("IsIconic")
	dashHwnd               uintptr
)

const msgReload = WM_APP + 4

// notifyMain tells the running dictation process to re-read config.json.
func notifyMain() {
	h, _, _ := pFindWindowW.Call(uintptr(unsafe.Pointer(u16("RiditFlowMain"))), 0)
	if h != 0 {
		pPostMessageW.Call(h, msgReload, 0, 0)
	}
}

// openDashboard starts the dashboard process (or focuses the open one).
func openDashboard() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	var si windows.StartupInfo
	var pi windows.ProcessInformation
	si.Cb = uint32(unsafe.Sizeof(si))
	cmd, _ := windows.UTF16PtrFromString(`"` + exe + `" --dashboard`)
	if err := windows.CreateProcess(nil, cmd, nil, nil, false, 0, nil, nil, &si, &pi); err != nil {
		logf("could not open dashboard: %v", err)
		return
	}
	windows.CloseHandle(pi.Thread)
	windows.CloseHandle(pi.Process)
}

func setDarkTitle(dark bool) {
	if dashHwnd == 0 {
		return
	}
	v := int32(0)
	if dark {
		v = 1
	}
	pDwmSetWindowAttribute.Call(dashHwnd, 20, uintptr(unsafe.Pointer(&v)), 4) // DWMWA_USE_IMMERSIVE_DARK_MODE
	col := uint32(0x00E1EDF4)                                                 // COLORREF 0x00BBGGRR, matches the page
	if dark {
		col = 0x001A1817
	}
	pDwmSetWindowAttribute.Call(dashHwnd, 35, uintptr(unsafe.Pointer(&col)), 4) // DWMWA_CAPTION_COLOR (Win 11)
}

type dashSettings struct {
	HasKey     bool              `json:"hasKey"`
	KeyHint    string            `json:"keyHint"`
	ShowPill   bool              `json:"showPill"`
	Autostart  bool              `json:"autostart"`
	AutoSend   bool              `json:"autoSend"`
	Theme      string            `json:"theme"`
	Dictionary []string          `json:"dictionary"`
	Tones      map[string]string `json:"tones"`
}

type dashData struct {
	Version  string       `json:"version"`
	Stats    stats        `json:"stats"`
	Entries  []histEntry  `json:"entries"`
	Settings dashSettings `json:"settings"`
}

func histStamp() int64 {
	st, err := os.Stat(histPath())
	if err != nil {
		return 0
	}
	return st.ModTime().UnixNano() ^ st.Size()
}

func runDashboard() int {
	setPaths()
	_ = os.MkdirAll(appDir, 0o700)
	loadConfig()

	// One dashboard at a time: focus the open one.
	mn, _ := windows.UTF16PtrFromString(`Local\RiditFlowDashboard`)
	mu, err := windows.CreateMutex(nil, false, mn)
	if err == windows.ERROR_ALREADY_EXISTS {
		h, _, _ := pFindWindowW.Call(uintptr(unsafe.Pointer(u16("webview"))), uintptr(unsafe.Pointer(u16("Ridit Flow"))))
		if h != 0 {
			if ic, _, _ := pIsIconic.Call(h); ic != 0 {
				pShowWindow.Call(h, 9) // SW_RESTORE
			}
			pSetForegroundWindow.Call(h)
		}
		return 0
	}
	defer windows.CloseHandle(mu)

	if pSetProcessDPIAware.Find() == nil {
		pSetProcessDPIAware.Call()
	}
	var mod windows.Handle
	_ = windows.GetModuleHandleEx(0, nil, &mod)
	hInstance = uintptr(mod)

	// Keep WebView2's disk cache from growing: the page is built in, nothing to cache.
	wvDir := filepath.Join(appDir, "webview")
	_ = os.RemoveAll(filepath.Join(wvDir, "EBWebView", "Default", "Cache"))
	_ = os.RemoveAll(filepath.Join(wvDir, "EBWebView", "Default", "Code Cache"))
	_ = os.RemoveAll(filepath.Join(wvDir, "EBWebView", "Default", "GPUCache"))

	s := dpiScale()
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		DataPath:  wvDir,
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title:  "Ridit Flow",
			Width:  uint(1100 * s),
			Height: uint(720 * s),
			Center: true,
		},
	})
	if w == nil {
		messageBox("Ridit Flow's window needs the Microsoft Edge WebView2 Runtime, which comes with Windows 11 and most Windows 10 PCs.\n\nInstall it free from microsoft.com/edge/webview2, then open Ridit Flow again. Dictation keeps working without it.",
			"Ridit Flow", MB_ICONINFORMATION)
		return 1
	}
	defer w.Destroy()
	dashHwnd = uintptr(w.Window())
	w.SetSize(int(860*s), int(560*s), webview2.HintMin)

	if ic := loadIconSize(SM_CXICON); ic != 0 {
		pSendMessageW.Call(dashHwnd, 0x0080, 1, ic) // WM_SETICON, ICON_BIG
	}
	if ic := loadIconSize(SM_CXSMICON); ic != 0 {
		pSendMessageW.Call(dashHwnd, 0x0080, 0, ic) // ICON_SMALL
	}

	w.Bind("rfData", func() dashData {
		loadConfig()
		all := readHistory()
		st := computeStats(all, time.Now())
		sort.SliceStable(all, func(i, j int) bool { return all[i].T > all[j].T })
		if len(all) > 1000 {
			all = all[:1000]
		}
		c := getCfg()
		hint := ""
		if k := strings.TrimSpace(c.GroqAPIKey); len(k) > 8 {
			hint = k[:4] + "••••••••" + k[len(k)-4:]
		}
		if all == nil {
			all = []histEntry{}
		}
		return dashData{Version: appVersion, Stats: st, Entries: all, Settings: dashSettings{
			HasKey: c.GroqAPIKey != "", KeyHint: hint, ShowPill: c.ShowPill,
			Autostart: c.Autostart, AutoSend: c.AutoSend, Theme: c.Theme,
			Dictionary: nonNilList(c.Dictionary), Tones: nonNilMap(c.Tones),
		}}
	})
	w.Bind("rfStamp", func() int64 { return histStamp() })
	w.Bind("rfSetting", func(name string, on bool) string {
		switch name {
		case "showPill":
			updateCfg(func(c *Config) { c.ShowPill = on })
		case "autoSend":
			updateCfg(func(c *Config) { c.AutoSend = on })
		case "autostart":
			if err := setAutostart(on); err != nil {
				return "Couldn't change Start with Windows: " + err.Error()
			}
			updateCfg(func(c *Config) { c.Autostart = on })
		}
		notifyMain()
		return ""
	})
	w.Bind("rfTheme", func(theme string, dark bool) {
		updateCfg(func(c *Config) { c.Theme = theme })
		setDarkTitle(dark)
	})
	w.Bind("rfSaveKey", func(key string) map[string]any {
		key = cleanKey(key)
		if !validKeyChars(key) || len(key) < 20 {
			return map[string]any{"ok": false, "msg": "That doesn't look like a Groq key. It starts with gsk_."}
		}
		if _, err := listModels(key); err != nil {
			if err == errUnauthorized || strings.Contains(err.Error(), "401") {
				return map[string]any{"ok": false, "msg": "Groq rejected this key. Check it and try again."}
			}
			return map[string]any{"ok": false, "msg": "Couldn't reach Groq to check the key: " + err.Error()}
		}
		updateCfg(func(c *Config) { c.GroqAPIKey = key })
		notifyMain()
		return map[string]any{"ok": true, "msg": "Key saved and working."}
	})
	w.Bind("rfSetDict", func(words []string) []string {
		seen := map[string]bool{}
		var out []string
		for _, x := range words {
			x = strings.TrimSpace(x)
			if x == "" || len(x) > 60 || seen[strings.ToLower(x)] || len(out) >= 200 {
				continue
			}
			seen[strings.ToLower(x)] = true
			out = append(out, x)
		}
		updateCfg(func(c *Config) { c.Dictionary = out })
		notifyMain()
		return nonNilList(out)
	})
	w.Bind("rfSetTone", func(place, tone string) {
		if _, ok := toneRules[tone]; !ok {
			tone = ""
		}
		updateCfg(func(c *Config) {
			if c.Tones == nil {
				c.Tones = map[string]string{}
			}
			if tone == "" {
				delete(c.Tones, place)
			} else {
				c.Tones[place] = tone
			}
		})
		notifyMain()
	})
	bindMeetings(w)
	w.Bind("rfCopy", func(text string) bool { return writeClipboardText(text) })
	w.Bind("rfDelete", func(t int64, text string) { deleteHistoryEntry(t, text) })
	w.Bind("rfClear", func() { clearHistory() })

	setDarkTitle(getCfg().Theme == "dark")
	w.SetHtml(dashboardHTML)
	w.Run()
	return 0
}

func nonNilList(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func loadIconSize(metric uintptr) uintptr {
	cx, _, _ := pGetSystemMetrics.Call(metric)
	h, _, _ := pLoadImageW.Call(hInstance, uintptr(unsafe.Pointer(u16("APP"))), IMAGE_ICON, cx, cx, LR_DEFAULTCOLOR)
	if h == 0 {
		h, _, _ = pLoadImageW.Call(hInstance, 1, IMAGE_ICON, cx, cx, LR_DEFAULTCOLOR)
	}
	return h
}

// ---- Meetings tab ----

type meetItem struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Start    int64  `json:"start"`
	Duration int    `json:"duration"`
	App      string `json:"app"`
	Status   string `json:"status"`
	Words    int    `json:"words"`
	Snippet  string `json:"snippet,omitempty"`
	MicOnly  bool   `json:"micOnly,omitempty"`
}

type meetList struct {
	Recording string     `json:"recording"` // id of the meeting being recorded now
	Running   bool       `json:"running"`   // the main Ridit Flow process is running
	Busy      []string   `json:"busy"`      // summaries being written by this window
	Items     []meetItem `json:"items"`
}

var (
	sumBusyMu sync.Mutex
	sumBusy   = map[string]bool{}
)

func mainRunning() uintptr {
	h, _, _ := pFindWindowW.Call(uintptr(unsafe.Pointer(u16("RiditFlowMain"))), 0)
	return h
}

// snippet returns ~140 characters of text around the first match of q.
func snippet(text, q string) string {
	low := strings.ToLower(text)
	i := strings.Index(low, q)
	if i < 0 {
		return ""
	}
	r := []rune(text)
	ri := len([]rune(text[:i]))
	a, b := max(0, ri-50), min(len(r), ri+90)
	out := strings.TrimSpace(string(r[a:b]))
	if a > 0 {
		out = "…" + out
	}
	if b < len(r) {
		out += "…"
	}
	return out
}

func bindMeetings(w webview2.WebView) {
	w.Bind("rfMeetStamp", func() int64 { return meetStamp() })
	w.Bind("rfMeetings", func(q string) meetList {
		q = strings.ToLower(strings.TrimSpace(q))
		running := mainRunning() != 0
		out := meetList{Running: running, Items: []meetItem{}, Busy: []string{}}
		sumBusyMu.Lock()
		for id := range sumBusy {
			out.Busy = append(out.Busy, id)
		}
		sumBusyMu.Unlock()
		for _, m := range listMeetings() {
			if m.Status == "recording" && running && out.Recording == "" {
				out.Recording = m.ID
			}
			words := 0
			var all strings.Builder
			for _, sg := range m.Segments {
				if !sg.Err {
					words += countWords(sg.X)
					all.WriteString(sg.X)
					all.WriteByte(' ')
				}
			}
			it := meetItem{ID: m.ID, Title: m.Title, Start: m.Start, Duration: m.Duration, App: m.App,
				Status: m.Status, Words: words, MicOnly: m.MicOnly}
			if q != "" {
				head := strings.ToLower(m.Title + " " + m.App + " " + m.Summary + " " + strings.Join(m.Keywords, " ") + " " +
					strings.Join(m.KeyPoints, " ") + " " + strings.Join(m.ActionItems, " ") + " " + strings.Join(m.Decisions, " "))
				sn := snippet(all.String(), q)
				if sn == "" && !strings.Contains(head, q) {
					continue
				}
				if sn == "" {
					sn = snippet(m.Summary, q)
				}
				it.Snippet = sn
			}
			out.Items = append(out.Items, it)
		}
		return out
	})
	w.Bind("rfMeeting", func(id string) *Meeting {
		m, err := loadMeeting(id)
		if err != nil {
			return nil
		}
		return m
	})
	w.Bind("rfMeetCtl", func(start bool) string {
		h := mainRunning()
		if h == 0 {
			return "Ridit Flow isn't running. Open it from the Start menu, then try again."
		}
		if start && strings.TrimSpace(getCfg().GroqAPIKey) == "" {
			return "Add your Groq API key in Settings first."
		}
		wp := uintptr(0)
		if start {
			wp = 1
		}
		pPostMessageW.Call(h, msgMeeting, wp, 0)
		return ""
	})
	w.Bind("rfMeetDelete", func(id string) string {
		if m, err := loadMeeting(id); err == nil && m.Status != "done" && mainRunning() != 0 {
			return "This meeting is still being recorded or processed. Stop it first."
		}
		if err := deleteMeeting(id); err != nil {
			return "Couldn't delete it: " + err.Error()
		}
		return ""
	})
	w.Bind("rfMeetRename", func(id, title string) string {
		title = strings.TrimSpace(title)
		if len([]rune(title)) > 120 {
			title = string([]rune(title)[:120])
		}
		m, err := loadMeeting(id)
		if err != nil {
			return "Couldn't open this meeting."
		}
		if m.Status != "done" && mainRunning() != 0 {
			return "You can rename it once the notes are ready."
		}
		m.Title = title
		if err := saveMeeting(m); err != nil {
			return "Couldn't save: " + err.Error()
		}
		return ""
	})
	// rfMeetSummarize writes (or rewrites) the summary in the background.
	w.Bind("rfMeetSummarize", func(id string) string {
		m, err := loadMeeting(id)
		if err != nil {
			return "Couldn't open this meeting."
		}
		if m.Status != "done" && mainRunning() != 0 {
			return "The summary is already being written."
		}
		if strings.TrimSpace(getCfg().GroqAPIKey) == "" {
			return "Add your Groq API key in Settings first."
		}
		sumBusyMu.Lock()
		if sumBusy[id] {
			sumBusyMu.Unlock()
			return ""
		}
		sumBusy[id] = true
		sumBusyMu.Unlock()
		go func() {
			defer func() {
				sumBusyMu.Lock()
				delete(sumBusy, id)
				sumBusyMu.Unlock()
				w.Dispatch(func() { w.Eval("window.meetChanged&&meetChanged()") })
			}()
			applyNotes(m)
			if cur, err := loadMeeting(id); err == nil { // keep a rename made meanwhile
				if cur.Title != "" && cur.Title != "Untitled meeting" && cur.Title != m.Title && m.SummaryErr == "" {
					m.Title = cur.Title
				}
				_ = saveMeeting(m)
			}
		}()
		return ""
	})
	// rfMeetExport saves Markdown to the Downloads folder and shows it in Explorer.
	w.Bind("rfMeetExport", func(name, md string) map[string]any {
		dir, err := windows.KnownFolderPath(windows.FOLDERID_Downloads, 0)
		if err != nil || dir == "" {
			dir, _ = os.UserHomeDir()
		}
		name = safeFileName(name)
		p := filepath.Join(dir, name+".md")
		for i := 2; i < 100; i++ {
			if _, err := os.Stat(p); err != nil {
				break
			}
			p = filepath.Join(dir, fmt.Sprintf("%s (%d).md", name, i))
		}
		if err := os.WriteFile(p, []byte(md), 0o644); err != nil {
			return map[string]any{"ok": false, "msg": "Couldn't save: " + err.Error()}
		}
		_ = windows.ShellExecute(0, u16("open"), u16("explorer.exe"), u16(`/select,"`+p+`"`), nil, 1)
		return map[string]any{"ok": true, "msg": "Saved to Downloads as " + filepath.Base(p)}
	})
}

func safeFileName(s string) string {
	s = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"/\|?*`, r) || r < 32 {
			return '-'
		}
		return r
	}, strings.TrimSpace(s))
	s = strings.Trim(s, ". ")
	if r := []rune(s); len(r) > 80 {
		s = string(r[:80])
	}
	if s == "" {
		s = "Meeting notes"
	}
	return s
}
