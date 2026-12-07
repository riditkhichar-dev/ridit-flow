//go:build windows

package main

import (
	"bufio"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Every dictation is kept on this PC only, one JSON line per entry, in
// %APPDATA%\RiditFlow\history.jsonl. Nothing here is sent anywhere.

type histEntry struct {
	T     int64  `json:"t"`           // unix seconds
	Text  string `json:"x"`           // final text that was typed
	Words int    `json:"w"`           // word count
	MS    int    `json:"ms"`          // audio length in ms
	App   string `json:"a,omitempty"` // app it was typed into
	Site  string `json:"s,omitempty"` // website name, when typed into a browser
}

var histMu sync.Mutex

func histPath() string { return filepath.Join(appDir, "history.jsonl") }

func countWords(s string) int { return len(strings.Fields(s)) }

func appendHistory(text string, audioMS int, app, site string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	b, err := json.Marshal(histEntry{T: time.Now().Unix(), Text: text, Words: countWords(text), MS: audioMS, App: app, Site: site})
	if err != nil {
		return
	}
	histMu.Lock()
	defer histMu.Unlock()
	f, err := os.OpenFile(histPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		logf("history write failed: %v", err)
		return
	}
	f.Write(append(b, '\n'))
	f.Close()
	trimHistory()
}

// trimHistory keeps the file under ~8 MB (years of talking) by dropping the oldest half.
func trimHistory() {
	st, err := os.Stat(histPath())
	if err != nil || st.Size() < 8<<20 {
		return
	}
	all := readHistory()
	all = all[len(all)/2:]
	writeHistory(all)
}

func readHistory() []histEntry {
	f, err := os.Open(histPath())
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []histEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	for sc.Scan() {
		var e histEntry
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.T > 0 {
			out = append(out, e)
		}
	}
	return out
}

func writeHistory(all []histEntry) {
	tmp := histPath() + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	w := bufio.NewWriter(f)
	for _, e := range all {
		b, _ := json.Marshal(e)
		w.Write(append(b, '\n'))
	}
	w.Flush()
	f.Close()
	os.Rename(tmp, histPath())
}

func deleteHistoryEntry(t int64, text string) {
	histMu.Lock()
	defer histMu.Unlock()
	all := readHistory()
	out := all[:0]
	for _, e := range all {
		if e.T == t && e.Text == text {
			continue
		}
		out = append(out, e)
	}
	writeHistory(out)
}

func clearHistory() {
	histMu.Lock()
	defer histMu.Unlock()
	os.Remove(histPath())
}

// ---- stats for the dashboard ----

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

type dayBar struct {
	Label string `json:"label"`
	Words int    `json:"words"`
}

type appStat struct {
	Name  string `json:"name"`
	Words int    `json:"words"`
	Count int    `json:"count"`
}

type weekRecap struct {
	Words, LastWeek, Dictations int
	SavedMin                    float64
	TopPlace, BestDay           string
	BestDayWords                int
}

type stats struct {
	Recap                   weekRecap
	Places                  []string // every app/site ever dictated into, most used first
	SavedMin                float64  // minutes saved vs typing at 40 wpm
	Apps                    []appStat
	Today, Week, Month, All int // words
	Dictations              int
	Minutes                 float64
	WPM                     int
	Streak                  int
	Days                    []dayBar
}

func computeStats(all []histEntry, now time.Time) stats {
	var s stats
	y, m, d := now.Date()
	loc := now.Location()
	today := time.Date(y, m, d, 0, 0, 0, 0, loc)
	wd := (int(today.Weekday()) + 6) % 7 // Monday = 0
	week := today.AddDate(0, 0, -wd)
	month := time.Date(y, m, 1, 0, 0, 0, 0, loc)
	start14 := today.AddDate(0, 0, -13)

	perDay := map[string]int{}
	apps := map[string]*appStat{}
	lastWeek := week.AddDate(0, 0, -7)
	weekPlaces := map[string]int{}
	var weekMS int
	var ms int
	for _, e := range all {
		t := time.Unix(e.T, 0).In(loc)
		s.All += e.Words
		s.Dictations++
		ms += e.MS
		if !t.Before(today) {
			s.Today += e.Words
		}
		if !t.Before(week) {
			s.Week += e.Words
			s.Recap.Dictations++
			weekMS += e.MS
			if w := firstNonEmpty(e.Site, e.App); w != "" {
				weekPlaces[w] += e.Words
			}
		} else if !t.Before(lastWeek) {
			s.Recap.LastWeek += e.Words
		}
		if !t.Before(month) {
			s.Month += e.Words
		}
		perDay[t.Format("2006-01-02")] += e.Words
		where := e.Site
		if where == "" {
			where = e.App
		}
		if where != "" {
			a := apps[where]
			if a == nil {
				a = &appStat{Name: where}
				apps[where] = a
			}
			a.Words += e.Words
			a.Count++
		}
	}
	for _, a := range apps {
		s.Apps = append(s.Apps, *a)
	}
	sort.Slice(s.Apps, func(i, j int) bool { return s.Apps[i].Words > s.Apps[j].Words })
	s.Places = []string{}
	for _, a := range s.Apps {
		s.Places = append(s.Places, a.Name)
	}
	s.Recap.Words = s.Week
	s.Recap.SavedMin = math.Max(0, float64(s.Week)/40-float64(weekMS)/60000)
	for w, n := range weekPlaces {
		if n > weekPlaces[s.Recap.TopPlace] || (n == weekPlaces[s.Recap.TopPlace] && w < s.Recap.TopPlace) {
			s.Recap.TopPlace = w
		}
	}
	for d := week; !d.After(today); d = d.AddDate(0, 0, 1) {
		if n := perDay[d.Format("2006-01-02")]; n > s.Recap.BestDayWords {
			s.Recap.BestDayWords, s.Recap.BestDay = n, d.Format("Monday")
		}
	}
	if len(s.Apps) > 6 {
		s.Apps = s.Apps[:6]
	}
	if s.Apps == nil {
		s.Apps = []appStat{}
	}
	s.Minutes = float64(ms) / 60000
	s.SavedMin = math.Max(0, float64(s.All)/40-s.Minutes)
	if s.Minutes > 0.05 {
		s.WPM = int(float64(s.All) / s.Minutes)
	}
	for i := 0; i < 14; i++ {
		day := start14.AddDate(0, 0, i)
		s.Days = append(s.Days, dayBar{Label: day.Format("Mon 2"), Words: perDay[day.Format("2006-01-02")]})
	}
	// streak: consecutive days with dictation, ending today (or yesterday)
	day := today
	if perDay[day.Format("2006-01-02")] == 0 {
		day = day.AddDate(0, 0, -1)
	}
	for perDay[day.Format("2006-01-02")] > 0 {
		s.Streak++
		day = day.AddDate(0, 0, -1)
	}
	return s
}
