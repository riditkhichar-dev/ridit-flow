//go:build windows

package main

// Command-line modes used by the installer (RiditFlow-Setup.exe). They run
// before the single-instance check and never show a window.
//
//	RiditFlow.exe --has-key
//	    exit 0 if %APPDATA%\RiditFlow\config.json holds a non-empty
//	    "groq_api_key", exit 1 otherwise.
//	RiditFlow.exe --setup [--key-file <path>] [--autostart on|off]
//	    merges the key (read from <path>, which is then deleted) and/or the
//	    autostart flag into config.json, keeping every other field.
//
// The key is never put on a command line and never logged.

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"unicode/utf16"
)

const (
	cliOK       = 0
	cliNoKey    = 1
	cliUsage    = 2
	cliBadKey   = 3
	cliIOFailed = 4
)

// runCLI returns handled=false when the arguments aren't an installer mode,
// so the app starts normally.
func runCLI(args []string) (code int, handled bool) {
	if len(args) == 0 {
		return 0, false
	}
	switch args[0] {
	case "--has-key":
		setPaths()
		return hasKey(), true
	case "--setup":
		setPaths()
		return setupCLI(args[1:]), true
	}
	return 0, false
}

func hasKey() int {
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		return cliNoKey
	}
	var c Config
	if json.Unmarshal(b, &c) != nil || strings.TrimSpace(c.GroqAPIKey) == "" {
		return cliNoKey
	}
	return cliOK
}

func setupCLI(args []string) int {
	keyFile, autostart := "", ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--key-file":
			if i+1 >= len(args) {
				return cliUsage
			}
			i++
			keyFile = args[i]
		case "--autostart":
			if i+1 >= len(args) || (args[i+1] != "on" && args[i+1] != "off") {
				return cliUsage
			}
			i++
			autostart = args[i]
		default:
			return cliUsage
		}
	}
	if keyFile == "" && autostart == "" {
		return cliUsage
	}

	key := ""
	if keyFile != "" {
		raw, err := os.ReadFile(keyFile)
		_ = os.Remove(keyFile) // never leave the key lying around in %TEMP%
		if err != nil {
			return cliBadKey
		}
		key = cleanKey(decodeText(raw))
		for i := range raw {
			raw[i] = 0
		}
		if !validKeyChars(key) {
			return cliBadKey
		}
	}

	if err := os.MkdirAll(appDir, 0o700); err != nil {
		return cliIOFailed
	}

	// Merge into the existing file so fields we don't know about survive.
	fields := map[string]json.RawMessage{}
	if b, err := os.ReadFile(cfgPath); err == nil {
		if json.Unmarshal(b, &fields) != nil || fields == nil {
			_ = os.WriteFile(cfgPath+".bak", b, 0o600) // keep the unreadable file
			fields = map[string]json.RawMessage{}
		}
	}
	if len(fields) == 0 {
		def, _ := json.Marshal(Config{ShowPill: true, Autostart: true})
		_ = json.Unmarshal(def, &fields)
	}
	if key != "" {
		v, _ := json.Marshal(key) // proper JSON escaping
		fields["groq_api_key"] = v
	}
	if autostart != "" {
		fields["autostart"] = json.RawMessage(map[bool]string{true: "true", false: "false"}[autostart == "on"])
	}

	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return cliIOFailed
	}
	tmp := cfgPath + ".tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return cliIOFailed
	}
	if err := os.Rename(tmp, cfgPath); err != nil {
		_ = os.Remove(tmp)
		return cliIOFailed
	}
	logf("settings updated by installer (key %s, autostart %s)",
		map[bool]string{true: "set", false: "unchanged"}[key != ""], orDash(autostart))
	return cliOK
}

// decodeText accepts UTF-8 (with or without BOM) or UTF-16LE with BOM.
func decodeText(b []byte) string {
	if len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE {
		b = b[2:]
		u := make([]uint16, len(b)/2)
		for i := range u {
			u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
		}
		return string(utf16.Decode(u))
	}
	return string(bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF}))
}

// Groq keys are printable ASCII with no spaces.
func validKeyChars(k string) bool {
	if k == "" || len(k) > maxKeyLen {
		return false
	}
	for i := 0; i < len(k); i++ {
		if k[i] < 0x21 || k[i] > 0x7E {
			return false
		}
	}
	return true
}

func orDash(s string) string {
	if s == "" {
		return "unchanged"
	}
	return s
}
