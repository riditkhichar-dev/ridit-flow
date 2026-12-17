//go:build windows

package main

import (
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The site is named from the browser's address bar, read through Windows UI
// Automation. Only the domain is used to pick a name ("chatgpt.com" -> "ChatGPT");
// the link itself, the page title and the chat name are never kept.

var (
	clsidCUIAutomation = windows.GUID{Data1: 0xFF48DBA4, Data2: 0x60EF, Data3: 0x4201, Data4: [8]byte{0xAA, 0x87, 0x54, 0x10, 0x3E, 0xEF, 0x59, 0x4E}}
	iidIUIAutomation   = windows.GUID{Data1: 0x30CBE57D, Data2: 0xD9D0, Data3: 0x452A, Data4: [8]byte{0xAB, 0x13, 0x7A, 0xC5, 0xAC, 0x48, 0x25, 0xEE}}

	oleaut32       = windows.NewLazySystemDLL("oleaut32.dll")
	pVariantClear  = oleaut32.NewProc("VariantClear")
	pSysFreeString = oleaut32.NewProc("SysFreeString")
)

const (
	vUIAElementFromHandle       = 6  // IUIAutomation
	vUIACreatePropertyCondition = 23 // IUIAutomation
	vUIAFindFirst               = 5  // IUIAutomationElement
	vUIAGetCurrentPropertyValue = 10 // IUIAutomationElement

	uiaControlTypeProperty = 30003
	uiaValueValueProperty  = 30045
	uiaEditControlType     = 50004
	treeScopeDescendants   = 4
	coinitApartment        = 0x2
	vtI4                   = 3
	vtBSTR                 = 8
)

// variant is a Windows VARIANT (24 bytes on 64-bit).
type variant struct {
	vt  uint16
	_   [3]uint16
	val uintptr
	_   uintptr
}

// browserURL returns the text in the address bar of browser window h, or "".
func browserURL(h uintptr) string {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if r, _, _ := pCoInitializeEx.Call(0, coinitApartment); !hrFailed(r) {
		defer pCoUninitialize.Call()
	}
	var uia uintptr
	if r, _, _ := pCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidCUIAutomation)), 0, 1 /*CLSCTX_INPROC_SERVER*/, uintptr(unsafe.Pointer(&iidIUIAutomation)), uintptr(unsafe.Pointer(&uia))); hrFailed(r) || uia == 0 {
		return ""
	}
	defer comRelease(uia)

	var win uintptr
	if r, _, _ := syscall.SyscallN(vt(uia, vUIAElementFromHandle), uia, h, uintptr(unsafe.Pointer(&win))); hrFailed(r) || win == 0 {
		return ""
	}
	defer comRelease(win)

	v := variant{vt: vtI4, val: uiaEditControlType}
	var cond uintptr
	if r, _, _ := syscall.SyscallN(vt(uia, vUIACreatePropertyCondition), uia, uiaControlTypeProperty, uintptr(unsafe.Pointer(&v)), uintptr(unsafe.Pointer(&cond))); hrFailed(r) || cond == 0 {
		return ""
	}
	defer comRelease(cond)

	// The address bar is the first edit box in the browser window.
	var edit uintptr
	if r, _, _ := syscall.SyscallN(vt(win, vUIAFindFirst), win, treeScopeDescendants, cond, uintptr(unsafe.Pointer(&edit))); hrFailed(r) || edit == 0 {
		return ""
	}
	defer comRelease(edit)

	var out variant
	if r, _, _ := syscall.SyscallN(vt(edit, vUIAGetCurrentPropertyValue), edit, uiaValueValueProperty, uintptr(unsafe.Pointer(&out))); hrFailed(r) {
		return ""
	}
	defer pVariantClear.Call(uintptr(unsafe.Pointer(&out)))
	if out.vt != vtBSTR || out.val == 0 {
		return ""
	}
	return windows.UTF16PtrToString((*uint16)(ptrAt(out.val)))
}

// browserURLTimeout gives up after d so a slow browser never holds up dictation.
func browserURLTimeout(h uintptr, d time.Duration) string {
	ch := make(chan string, 1)
	go func() {
		defer func() { recover() }()
		ch <- browserURL(h)
	}()
	select {
	case s := <-ch:
		return s
	case <-time.After(d):
		return ""
	}
}

// knownDomains: domain (or domain + path start) -> the site's name.
var knownDomains = map[string]string{
	"chatgpt.com": "ChatGPT", "chat.openai.com": "ChatGPT", "openai.com": "OpenAI",
	"claude.ai": "Claude", "gemini.google.com": "Gemini", "aistudio.google.com": "AI Studio",
	"perplexity.ai": "Perplexity", "grok.com": "Grok", "chat.deepseek.com": "DeepSeek", "deepseek.com": "DeepSeek",
	"kimi.com": "Kimi", "kimi.moonshot.cn": "Kimi", "copilot.microsoft.com": "Copilot", "hark.com": "Hark",
	"chat.mistral.ai": "Mistral", "poe.com": "Poe", "notebooklm.google.com": "NotebookLM",
	"mail.google.com": "Gmail", "web.whatsapp.com": "WhatsApp Web", "youtube.com": "YouTube",
	"linkedin.com": "LinkedIn", "instagram.com": "Instagram", "facebook.com": "Facebook", "x.com": "X",
	"twitter.com": "X", "reddit.com": "Reddit", "github.com": "GitHub",
	"docs.google.com/document": "Google Docs", "docs.google.com/spreadsheets": "Google Sheets",
	"docs.google.com/presentation": "Google Slides", "docs.google.com/forms": "Google Forms",
	"docs.google.com": "Google Docs", "drive.google.com": "Google Drive", "meet.google.com": "Google Meet",
	"calendar.google.com": "Google Calendar", "google.com": "Google Search", "notion.so": "Notion",
	"canva.com": "Canva", "figma.com": "Figma", "slack.com": "Slack", "discord.com": "Discord",
	"web.telegram.org": "Telegram", "outlook.live.com": "Outlook", "outlook.office.com": "Outlook",
	"wordpress.com": "WordPress", "hostinger.com": "Hostinger", "hostinger.in": "Hostinger",
	"lovable.dev": "Lovable", "bolt.new": "Bolt", "v0.dev": "v0", "v0.app": "v0", "replit.com": "Replit",
	"vercel.com": "Vercel", "groq.com": "Groq", "amazon.in": "Amazon", "amazon.com": "Amazon",
	"flipkart.com": "Flipkart", "wikipedia.org": "Wikipedia", "supabase.com": "Supabase",
	"render.com": "Render", "n8n.io": "n8n", "n8n.cloud": "n8n",
}

// twoPartTLDs end a domain with two labels, so the name is the label before them.
var twoPartTLDs = map[string]bool{"co.in": true, "co.uk": true, "com.au": true, "org.in": true, "net.in": true, "gov.in": true, "ac.in": true, "edu.in": true, "co.jp": true,
	// hosting platforms: the app's own name is the part before them
	"vercel.app": true, "netlify.app": true, "github.io": true, "onrender.com": true, "pages.dev": true,
	"web.app": true, "firebaseapp.com": true, "herokuapp.com": true, "lovable.app": true, "replit.app": true}

// siteFromURL turns "https://chatgpt.com/c/68ab..." into "ChatGPT" and
// "app.supabase.com/project/x" into "Supabase". It returns "" for no URL.
func siteFromURL(u string) string {
	u = strings.TrimSpace(strings.ToLower(u))
	if u == "" || strings.ContainsAny(u, " \t") {
		return "" // empty, or a search being typed
	}
	if i := strings.Index(u, "://"); i >= 0 {
		scheme := u[:i]
		if scheme != "http" && scheme != "https" {
			return "" // chrome://, edge://, file:// and the like
		}
		u = u[i+3:]
	}
	host, path := u, ""
	if i := strings.IndexAny(u, "/?#"); i >= 0 {
		host, path = u[:i], u[i:]
	}
	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}
	if i := strings.Index(host, ":"); i >= 0 {
		host = host[:i]
	}
	host = strings.TrimPrefix(strings.TrimSuffix(host, "."), "www.")
	if host == "" || !strings.Contains(host, ".") || host == "localhost" {
		return ""
	}
	// Exact host with its first path part, then the host, then each parent domain.
	if seg := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 2)[0]; seg != "" {
		if n, ok := knownDomains[host+"/"+seg]; ok {
			return n
		}
	}
	for h := host; strings.Contains(h, "."); h = h[strings.Index(h, ".")+1:] {
		if n, ok := knownDomains[h]; ok {
			return n
		}
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return ""
	}
	name := labels[len(labels)-2]
	if len(labels) >= 3 && twoPartTLDs[strings.Join(labels[len(labels)-2:], ".")] {
		name = labels[len(labels)-3]
	}
	if name == "" || allDigits(name) {
		return ""
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

func allDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
