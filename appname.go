//go:build windows

package main

import (
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	pGetForegroundWindow      = user32.NewProc("GetForegroundWindow")
	pGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	pGetWindowTextW           = user32.NewProc("GetWindowTextW")
)

var browsers = map[string]bool{"Chrome": true, "Edge": true, "Firefox": true, "Brave": true, "Opera": true, "Vivaldi": true, "Arc": true, "Zen": true}

// knownSites: a word in the tab title -> the site's name. Checked in order.
var knownSites = []struct{ key, name string }{
	{"chatgpt", "ChatGPT"}, {"gmail", "Gmail"}, {"whatsapp", "WhatsApp Web"}, {"youtube", "YouTube"},
	{"claude", "Claude"}, {"gemini", "Gemini"}, {"perplexity", "Perplexity"}, {"grok", "Grok"},
	{"deepseek", "DeepSeek"}, {"kimi", "Kimi"}, {"copilot", "Copilot"}, {"hark", "Hark"},
	{"linkedin", "LinkedIn"}, {"instagram", "Instagram"}, {"facebook", "Facebook"}, {"/ x", "X"},
	{"twitter", "X"}, {"reddit", "Reddit"}, {"github", "GitHub"}, {"google docs", "Google Docs"},
	{"google sheets", "Google Sheets"}, {"google slides", "Google Slides"}, {"google drive", "Google Drive"},
	{"google search", "Google Search"}, {"notion", "Notion"}, {"canva", "Canva"}, {"figma", "Figma"},
	{"slack", "Slack"}, {"discord", "Discord"}, {"telegram", "Telegram"}, {"outlook", "Outlook"},
	{"google meet", "Google Meet"}, {"wordpress", "WordPress"}, {"hostinger", "Hostinger"},
	{"lovable", "Lovable"}, {"bolt", "Bolt"}, {"v0", "v0"}, {"replit", "Replit"}, {"vercel", "Vercel"},
	{"groq", "Groq"}, {"amazon", "Amazon"}, {"flipkart", "Flipkart"}, {"wikipedia", "Wikipedia"},
}

var browserSuffix = regexp.MustCompile(`(?i)\s*[-\x{2013}\x{2014}|]\s*(google chrome|microsoft\x{200b}?\s*edge|mozilla firefox|firefox|brave|opera|vivaldi|arc|zen browser)\s*$`)
var edgeProfile = regexp.MustCompile(`(?i)\s*-\s*(profile \d+|personal|work)\s*$`)

func wordAt(s string, i, n int) bool {
	isW := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }
	return (i == 0 || !isW(s[i-1])) && (i+n >= len(s) || !isW(s[i+n]))
}

func windowTitle(h uintptr) string {
	buf := make([]uint16, 512)
	n, _, _ := pGetWindowTextW.Call(h, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return windows.UTF16ToString(buf[:n])
}

// knownSiteFromTitle is the fallback when the address bar can't be read: it
// only matches well-known site names in the tab title ("... - ChatGPT - Google
// Chrome" -> "ChatGPT") and otherwise returns "", so a chat or page title is
// never stored.
func knownSiteFromTitle(title string) string {
	t := strings.TrimSpace(browserSuffix.ReplaceAllString(title, ""))
	t = strings.TrimSpace(edgeProfile.ReplaceAllString(t, ""))
	if t == "" || strings.EqualFold(t, "new tab") {
		return ""
	}
	// Only the last part of the title is the site's own name ("Chat name - Claude").
	parts := regexp.MustCompile(`\s[-|\x{2013}\x{2014}\x{00b7}]\s`).Split(t, -1)
	if len(parts) < 2 {
		return ""
	}
	low := " " + strings.ToLower(strings.TrimSpace(parts[len(parts)-1])) + " "
	for _, k := range knownSites {
		// Whole words only, so "sharks" isn't Hark and "Usain Bolt" stays itself.
		if i := strings.Index(low, k.key); i >= 0 && (len(k.key) > 6 || wordAt(low, i, len(k.key))) {
			return k.name
		}
	}
	return ""
}

var friendlyApps = map[string]string{
	"chrome": "Chrome", "msedge": "Edge", "firefox": "Firefox", "brave": "Brave", "opera": "Opera",
	"code": "VS Code", "cursor": "Cursor", "windsurf": "Windsurf", "whatsapp": "WhatsApp",
	"whatsapp.root": "WhatsApp", "telegram": "Telegram", "discord": "Discord", "slack": "Slack",
	"winword": "Word", "excel": "Excel", "powerpnt": "PowerPoint", "outlook": "Outlook", "olk": "Outlook",
	"notepad": "Notepad", "windowsterminal": "Terminal", "cmd": "Command Prompt", "powershell": "PowerShell",
	"chatgpt": "ChatGPT", "claude": "Claude", "notion": "Notion", "obsidian": "Obsidian", "explorer": "File Explorer",
	"ms-teams": "Teams", "teams": "Teams", "zoom": "Zoom", "spotify": "Spotify", "hark": "Hark",
}

// foregroundApp names the app in front ("Chrome") and, for a browser, starts
// finding the site in the active tab ("ChatGPT") from its address bar. Only the
// site's name is kept, never the link, the page title or the chat name.
func foregroundApp() (app string, site <-chan string) {
	ch := make(chan string, 1)
	h, _, _ := pGetForegroundWindow.Call()
	if h == 0 {
		ch <- ""
		return "", ch
	}
	app = processName(h)
	if !browsers[app] {
		ch <- ""
		return app, ch
	}
	title := windowTitle(h)
	go func() {
		s := siteFromURL(browserURLTimeout(h, 1500*time.Millisecond))
		if s == "" {
			s = knownSiteFromTitle(title)
		}
		ch <- s
	}()
	return app, ch
}

func processName(h uintptr) string {
	var pid uint32
	pGetWindowThreadProcessId.Call(h, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return ""
	}
	ph, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(ph)
	buf := make([]uint16, 520)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(ph, 0, &buf[0], &n) != nil {
		return ""
	}
	base := strings.TrimSuffix(filepath.Base(windows.UTF16ToString(buf[:n])), filepath.Ext(windows.UTF16ToString(buf[:n])))
	low := strings.ToLower(base)
	if f, ok := friendlyApps[low]; ok {
		return f
	}
	if low == "applicationframehost" || low == "riditflow" {
		return ""
	}
	if len(base) > 0 {
		return strings.ToUpper(base[:1]) + base[1:]
	}
	return ""
}
