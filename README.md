<div align="center">

<img src="docs/logo.png" width="96" alt="Ridit Flow logo">

# Ridit Flow

**Speak anywhere you can type. Push-to-talk dictation and AI meeting notes for Windows.**

Hold a key, talk, let go, and clean text appears where your cursor is.
It's fast, light, and private. Built with Go and Win32, powered by Groq.

[![Download](https://img.shields.io/badge/Download-v1.5.0-1E4D47?style=for-the-badge&logo=windows&logoColor=white)](https://github.com/riditkhichar-dev/ridit-flow/releases/latest)
[![License: MIT](https://img.shields.io/badge/License-MIT-C8B8E6?style=for-the-badge)](LICENSE)
![Platform](https://img.shields.io/badge/Windows-10%20%7C%2011-17181A?style=for-the-badge)
![Go](https://img.shields.io/badge/Go-Win32-00ADD8?style=for-the-badge&logo=go&logoColor=white)

<img src="docs/screenshots/home-light.png" width="860" alt="Ridit Flow dashboard">

</div>

---

## ✨ Why Ridit Flow

| | |
|---|---|
| ⚡ **Instant** | Groq's Whisper turns your voice into text in about a second. |
| 🪶 **Featherweight** | It's an ~8 MB exe and a ~2.8 MB installer, and it sits idle in the tray. The dashboard only runs while it's open. |
| 🧹 **Auto clean-up** | Fixes punctuation, capitals and mis-hearings, removes filler words, and handles self-corrections ("at 5, no, at 6" becomes "at 6"). |
| 🇮🇳 **English + Hinglish** | It keeps what you said the way you said it. |
| 🎙️ **Meeting notes** | Live transcript, summary, action items and keywords for Zoom and Google Meet. |
| 🔒 **Private by design** | Bring your own Groq key. History lives only on your PC, and audio is never saved to disk. |

## 🎮 How to use

| Action | What it does |
|---|---|
| **Hold `Ctrl` + `Win`** | Talk while holding, let go to insert the text |
| **Mouse Back button** | Click to start, click again to stop and insert |
| **Mouse Forward button** | Presses Enter to send your message |
| **Say "send it" / "press enter"** | Inserts the text and sends it |

A tiny black pill with live voice bars shows while you speak. It never steals focus from the window you're typing in.

## 📝 Meeting Notes <sup>new in 1.5</sup>

Start it from the tray or the **Meetings** tab. Ridit Flow records what you hear plus your mic. Every ~3 minutes it adds that part to the live transcript, and when you stop it writes:

- a title and a 3–5 line **summary**
- **key points**, **decisions** and **action items**
- 8–15 **keywords** that jump straight to that spot in the transcript

<p align="center">
  <img src="docs/screenshots/meeting-summary.png" width="49%" alt="Meeting summary">
  <img src="docs/screenshots/meetings-dark.png" width="49%" alt="Meetings list, dark theme">
</p>
<p align="center">
  <img src="docs/screenshots/meeting-transcript.png" width="49%" alt="Meeting transcript">
  <img src="docs/screenshots/meeting-keywords.png" width="49%" alt="Meeting keywords">
</p>

> Always tell participants you're recording.

## 📊 Dashboard

- **Home:** words today, this week, this month and all time, time saved, WPM, streak, a 14-day chart, a weekly recap, and your top apps and sites
- **History:** searchable, with filter chips by app or website (site names only, links are never stored)
- **Settings:** Groq key, **custom dictionary**, **tone per app** (Default / Casual / Pro / Plain), and light, dark or system theme

<p align="center">
  <img src="docs/screenshots/history.png" width="49%" alt="History">
  <img src="docs/screenshots/settings-tones.png" width="49%" alt="Tone per app">
</p>

## 🚀 Install

1. Download **`RiditFlow-Setup-1.5.0.exe`** from [Releases](https://github.com/riditkhichar-dev/ridit-flow/releases/latest).
2. Run it. No admin rights are needed. If SmartScreen warns you (the app isn't code-signed yet), click **More info → Run anyway**.
3. Paste a free Groq API key from [console.groq.com/keys](https://console.groq.com/keys).
4. Look for the icon in your system tray, and you're ready.

## 🔐 Privacy

- Audio and text go **only** to Groq (`api.groq.com`), using **your own** key.
- Your key, settings, history and meetings stay in `%APPDATA%\RiditFlow` on your PC.
- Audio is never written to disk. The log records timings and errors only, never what you said.

## 🛠️ Build from source

You need Go 1.27+. Cross-compiling works from Linux or macOS.

```bash
git clone https://github.com/riditkhichar-dev/ridit-flow.git
cd ridit-flow
./build.sh                         # -> dist/RiditFlow.exe
./installer/build-installer.sh     # -> dist/RiditFlow-Setup.exe (needs NSIS 3)
```

`WebView2Loader.dll` (from the [WebView2 SDK](https://www.nuget.org/packages/Microsoft.Web.WebView2)) goes next to the exe for the dashboard.

<details>
<summary><b>Project layout</b></summary>

| File | Purpose |
|---|---|
| `main.go`, `win.go`, `ui.go` | Tray, hotkeys, mouse hooks, the pill |
| `audio.go`, `wasapi.go` | Mic capture and system-audio loopback |
| `groq.go` | Whisper transcription and clean-up |
| `meeting.go`, `meetai.go` | Meeting recording, chunking and summaries |
| `dashboard.go`, `dashboard.html` | WebView2 dashboard |
| `history.go`, `config.go`, `appname.go` | Local history, settings, app and site detection |
| `paste.go` | Inserts text at the cursor |
| `installer/` | NSIS installer script |

</details>

## 🗺️ Roadmap

- [ ] Code signing (no more SmartScreen warning)
- [ ] Custom hotkey
- [ ] You vs Them speaker labels in meetings
- [ ] Snippets and voice commands

## 🤝 Contributing

Issues and pull requests are welcome. If you find a bug, open an issue with your Windows version and what you saw.

## 📄 License

[MIT](LICENSE) © 2026 Ridit Khichar

<div align="center">
<sub>Made with ❤️ in Rajasthan, India</sub>
</div>
