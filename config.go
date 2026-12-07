//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/windows/registry"
)

// Config lives at %APPDATA%\RiditFlow\config.json.
type Config struct {
	GroqAPIKey string `json:"groq_api_key"`
	ShowPill   bool   `json:"show_pill"`
	Autostart  bool   `json:"autostart"`
	// Press Enter after every dictation.
	AutoSend bool `json:"auto_send"`
	// Optional override for the clean-up model (empty = pick automatically).
	CleanupModel string `json:"cleanup_model,omitempty"`
	// Dashboard theme: "light", "dark" or "" (follow Windows).
	Theme string `json:"theme,omitempty"`
	// Words and names to always spell exactly like this (custom dictionary).
	Dictionary []string `json:"dictionary,omitempty"`
	// Writing style per app or website name: "casual", "professional" or "plain".
	Tones map[string]string `json:"tones,omitempty"`
}

var (
	cfgMu   sync.Mutex
	cfg     = Config{ShowPill: true, Autostart: true}
	appDir  string
	cfgPath string
	logPath string

	logMu sync.Mutex
)

// setPaths fills appDir/cfgPath/logPath without touching the disk.
func setPaths() {
	base := os.Getenv("APPDATA")
	if base == "" {
		base, _ = os.UserConfigDir()
	}
	appDir = filepath.Join(base, "RiditFlow")
	cfgPath = filepath.Join(appDir, "config.json")
	logPath = filepath.Join(appDir, "log.txt")
}

func initPaths() {
	setPaths()
	_ = os.MkdirAll(appDir, 0o700)
	// Keep the log small: start over once it passes 512 KB.
	if st, err := os.Stat(logPath); err == nil && st.Size() > 512*1024 {
		_ = os.Remove(logPath)
	}
}

// loadConfig returns true when a config file already existed.
func loadConfig() bool {
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		return false
	}
	cfgMu.Lock()
	defer cfgMu.Unlock()
	if err := json.Unmarshal(b, &cfg); err != nil {
		logf("config.json unreadable, using defaults: %v", err)
	}
	return true
}

func saveConfig() error {
	cfgMu.Lock()
	b, err := json.MarshalIndent(cfg, "", "  ")
	cfgMu.Unlock()
	if err != nil {
		return err
	}
	tmp := cfgPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, cfgPath)
}

func getCfg() Config {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	return cfg
}

func updateCfg(f func(c *Config)) {
	cfgMu.Lock()
	f(&cfg)
	cfgMu.Unlock()
	if err := saveConfig(); err != nil {
		logf("saving config failed: %v", err)
	}
}

// logf writes one line to log.txt. Never pass the API key or transcripts here.
func logf(format string, a ...any) {
	logMu.Lock()
	defer logMu.Unlock()
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s  %s\r\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, a...))
}

const runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`

func setAutostart(on bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !on {
		err = k.DeleteValue("RiditFlow")
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return k.SetStringValue("RiditFlow", `"`+exe+`"`)
}
