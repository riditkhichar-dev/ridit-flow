//go:build windows

package main

// Meeting notes: records what you hear (WASAPI loopback) plus your mic,
// sends ~3-minute chunks to Groq Whisper on a background goroutine, and
// writes a summary with a Groq chat model when the meeting stops.
//
// Only text is kept, in %APPDATA%\RiditFlow\meetings\<id>.json. Audio lives
// in memory just long enough to be transcribed and is never written to disk.

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"
)

const (
	meetChunkSec = 180              // send audio to Whisper about every 3 minutes
	meetMaxDur   = 3 * time.Hour    // safety auto-stop
	meetBytesSec = sampleRate * 2   // 16 kHz mono 16-bit
	meetCutLook  = 8 * meetBytesSec // look this far back for a quiet place to cut
)

type meetSeg struct {
	T   float64 `json:"t"`             // seconds from the start of the meeting
	X   string  `json:"x"`             // text
	Err bool    `json:"err,omitempty"` // this part couldn't be transcribed
}

type Meeting struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Start       int64     `json:"start"`    // unix seconds
	Duration    int       `json:"duration"` // seconds
	App         string    `json:"app,omitempty"`
	Status      string    `json:"status"` // recording, transcribing, summarizing, done
	MicOnly     bool      `json:"mic_only,omitempty"`
	Note        string    `json:"note,omitempty"`
	Language    string    `json:"language,omitempty"`
	Pending     int       `json:"pending,omitempty"` // chunks waiting for Whisper
	NextAt      int       `json:"next_at,omitempty"` // seconds offset of the next transcript update
	Failed      int       `json:"failed,omitempty"`
	Segments    []meetSeg `json:"segments"`
	Summary     string    `json:"summary,omitempty"`
	KeyPoints   []string  `json:"key_points,omitempty"`
	Decisions   []string  `json:"decisions,omitempty"`
	ActionItems []string  `json:"action_items,omitempty"`
	Keywords    []string  `json:"keywords,omitempty"`
	SummaryErr  string    `json:"summary_error,omitempty"`
	Updated     int64     `json:"updated"`
}

// ---- storage (shared by the app and the dashboard process) ----

var meetIDRe = regexp.MustCompile(`^\d{8}-\d{6}$`)

func meetDir() string { return filepath.Join(appDir, "meetings") }

func meetPath(id string) string { return filepath.Join(meetDir(), id+".json") }

func saveMeeting(m *Meeting) error {
	m.Updated = time.Now().Unix()
	b, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		return err
	}
	return writeMeetingFile(m.ID, b)
}

func writeMeetingFile(id string, b []byte) error {
	if !meetIDRe.MatchString(id) {
		return errors.New("bad meeting id")
	}
	_ = os.MkdirAll(meetDir(), 0o700)
	tmp := meetPath(id) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	var err error
	for i := 0; i < 20; i++ { // the dashboard may be reading it this instant
		if err = os.Rename(tmp, meetPath(id)); err == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = os.Remove(tmp)
	return err
}

func loadMeeting(id string) (*Meeting, error) {
	if !meetIDRe.MatchString(id) {
		return nil, errors.New("bad meeting id")
	}
	b, err := os.ReadFile(meetPath(id))
	if err != nil {
		return nil, err
	}
	var m Meeting
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if m.Segments == nil {
		m.Segments = []meetSeg{}
	}
	return &m, nil
}

func listMeetings() []*Meeting {
	ents, _ := os.ReadDir(meetDir())
	var out []*Meeting
	for _, e := range ents {
		n := e.Name()
		if !strings.HasSuffix(n, ".json") {
			continue
		}
		if m, err := loadMeeting(strings.TrimSuffix(n, ".json")); err == nil {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start > out[j].Start })
	return out
}

func deleteMeeting(id string) error {
	if !meetIDRe.MatchString(id) {
		return errors.New("bad meeting id")
	}
	return os.Remove(meetPath(id))
}

func meetStamp() int64 {
	ents, _ := os.ReadDir(meetDir())
	var h int64 = int64(len(ents))
	for _, e := range ents {
		if fi, err := e.Info(); err == nil {
			h = h*31 + fi.ModTime().UnixNano() ^ fi.Size()
		}
	}
	return h
}

// transcriptLines renders "[mm:ss] text" lines for the summary.
func transcriptLines(m *Meeting) []string {
	var out []string
	for _, s := range m.Segments {
		if s.Err {
			continue
		}
		out = append(out, "["+clock(s.T)+"] "+s.X)
	}
	return out
}

func clock(sec float64) string {
	t := int(sec)
	if t >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", t/3600, t/60%60, t%60)
	}
	return fmt.Sprintf("%02d:%02d", t/60, t%60)
}

// applyNotes summarizes a finished meeting's transcript into m (no save).
func applyNotes(m *Meeting) {
	lines := transcriptLines(m)
	if len(lines) == 0 {
		m.SummaryErr = "Nothing was said that could be transcribed, so there's nothing to summarize."
		if m.Title == "" {
			m.Title = "Untitled meeting"
		}
		return
	}
	n, err := summarizeTranscript(getCfg().GroqAPIKey, lines, m.Language)
	if err != nil {
		m.SummaryErr = "The summary couldn't be written: " + err.Error()
		if errors.Is(err, errUnauthorized) {
			m.SummaryErr = "Groq rejected your API key, so the summary couldn't be written."
		}
		logf("meeting %s: summary failed: %v", m.ID, err)
		return
	}
	m.SummaryErr = ""
	if n.Title != "" && (m.Title == "" || m.Title == "Untitled meeting") {
		m.Title = n.Title
	}
	m.Summary, m.KeyPoints, m.Decisions, m.ActionItems, m.Keywords = n.Summary, n.KeyPoints, n.Decisions, n.ActionItems, n.Keywords
}

// ---- recording session (main app process only) ----

type meetChunk struct {
	pcm []byte
	off float64 // seconds from the start
}

type meetSession struct {
	mu       sync.Mutex
	m        *Meeting
	t0       time.Time
	cap      *meetCapture
	buf      []byte
	bufStart float64
	queue    chan meetChunk
	done     chan struct{}
	prevTail string
	langs    map[string]int
	autoStop *time.Timer
	warned   bool
	stopped  chan struct{}
}

var (
	meetMu        sync.Mutex
	meetCur       *meetSession
	meetingActive atomic.Bool
	meetStartNano atomic.Int64
	dictating     atomic.Bool // a Ctrl+Win / mouse dictation is recording right now
)

func toggleMeeting() {
	if meetingActive.Load() {
		stopMeeting(false)
	} else {
		startMeeting()
	}
}

func startMeeting() {
	meetMu.Lock()
	defer meetMu.Unlock()
	if meetCur != nil {
		return
	}
	if getCfg().GroqAPIKey == "" {
		notifyError("Add your Groq API key first: right-click the tray icon, Change API key.")
		go promptForKey(false)
		return
	}
	now := time.Now()
	s := &meetSession{t0: now, queue: make(chan meetChunk, 16), done: make(chan struct{}),
		langs: map[string]int{}, stopped: make(chan struct{})}
	s.buf = make([]byte, 0, (meetChunkSec+2)*meetBytesSec)
	s.m = &Meeting{ID: now.Format("20060102-150405"), Start: now.Unix(), Status: "recording",
		Segments: []meetSeg{}, NextAt: meetChunkSec, App: detectMeetingApp()}
	c, err := startMeetCapture(s.onAudio, dictating.Load)
	if err != nil {
		notifyError("Couldn't start meeting notes: " + err.Error())
		return
	}
	s.cap = c
	if !c.loopOK.Load() {
		s.m.MicOnly = true
		s.m.Note = "Only your microphone is being recorded: Windows didn't share the meeting audio (" + c.loopErr + "). Other people's voices may be missing."
	} else if !c.micOK.Load() {
		s.m.Note = "Your microphone couldn't be opened (" + c.micErr + "), so only the other people are being recorded."
	}
	_ = saveMeeting(s.m)
	meetCur = s
	meetStartNano.Store(now.UnixNano())
	meetingActive.Store(true)
	go s.transcriber()
	go s.watchApp()
	s.autoStop = time.AfterFunc(meetMaxDur, func() {
		notifyInfo("Meeting notes stopped by themselves after 3 hours.")
		stopMeeting(false)
	})
	setPill(pillMeetOn)
	setTrayTip("Ridit Flow · recording meeting notes")
	if s.m.MicOnly {
		notifyInfo("Meeting notes are on (your mic only - the meeting audio wasn't available). Tell participants you're recording.")
	} else {
		notifyInfo("Meeting notes are on. Tell participants you're recording.")
	}
	logf("meeting %s started (app %q, loopback %v, mic %v)", s.m.ID, s.m.App, c.loopOK.Load(), c.micOK.Load())
}

// stopMeeting ends the recording. The last chunk and the summary are done
// in the background, unless the app is quitting (then it waits a little for
// the last chunk and skips the summary; the dashboard can write it later).
func stopMeeting(quitting bool) {
	meetMu.Lock()
	s := meetCur
	meetCur = nil
	meetMu.Unlock()
	if s == nil {
		return
	}
	meetingActive.Store(false)
	s.autoStop.Stop()
	close(s.stopped)
	s.cap.stop() // flushes the last audio through onAudio
	s.mu.Lock()
	if len(s.buf) >= meetBytesSec {
		s.enqueueLocked(s.buf, s.bufStart)
	}
	s.buf = nil
	s.m.Duration = int(time.Since(s.t0).Seconds())
	s.m.NextAt = 0
	s.m.Status = "transcribing"
	s.saveLocked()
	s.mu.Unlock()
	close(s.queue)
	setPill(pillMeetOff)
	setTrayTip("Ridit Flow")
	logf("meeting %s stopped after %ds", s.m.ID, s.m.Duration)

	finish := func() {
		<-s.done
		s.mu.Lock()
		if quitting {
			s.m.Status = "done"
			s.m.Note = strings.TrimSpace(s.m.Note + " Ridit Flow was closed before the summary was written.")
			s.saveLocked()
			s.mu.Unlock()
			return
		}
		s.m.Status = "summarizing"
		s.saveLocked()
		m := *s.m
		s.mu.Unlock()
		applyNotes(&m)
		m.Status = "done"
		_ = saveMeeting(&m)
		if m.SummaryErr == "" {
			notifyInfo("Meeting notes ready: " + m.Title)
		} else {
			notifyInfo("Meeting transcript saved. " + m.SummaryErr)
		}
	}
	if !quitting {
		go finish()
		return
	}
	ch := make(chan struct{})
	go func() { finish(); close(ch) }()
	select {
	case <-ch:
	case <-time.After(20 * time.Second):
		s.mu.Lock()
		s.m.Status = "done"
		s.m.Note = strings.TrimSpace(s.m.Note + " Ridit Flow was closed before the end of the meeting was transcribed.")
		s.saveLocked()
		s.mu.Unlock()
	}
}

func (s *meetSession) saveLocked() {
	if err := saveMeeting(s.m); err != nil {
		logf("meeting %s: save failed: %v", s.m.ID, err)
	}
}

// onAudio runs on the capture thread with ~100 ms of mixed audio.
func (s *meetSession) onAudio(samples []int16) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.buf == nil {
		return
	}
	for _, v := range samples {
		s.buf = binary.LittleEndian.AppendUint16(s.buf, uint16(v))
	}
	if len(s.buf) < meetChunkSec*meetBytesSec {
		return
	}
	cut := quietCut(s.buf, meetCutLook)
	rest := s.buf[cut:]
	nb := make([]byte, len(rest), (meetChunkSec+2)*meetBytesSec)
	copy(nb, rest)
	s.enqueueLocked(s.buf[:cut], s.bufStart)
	s.bufStart += float64(cut) / meetBytesSec
	s.buf = nb
	s.m.NextAt = int(s.bufStart) + meetChunkSec
	s.m.Duration = int(time.Since(s.t0).Seconds())
	s.saveLocked()
}

func (s *meetSession) enqueueLocked(pcm []byte, off float64) {
	select {
	case s.queue <- meetChunk{pcm: pcm, off: off}:
		s.m.Pending++
	default: // can't happen in practice: each chunk is retried once, then dropped
		s.m.Failed++
		s.m.Segments = append(s.m.Segments, meetSeg{T: off, X: "[Couldn't transcribe this part: too many parts waiting]", Err: true})
	}
}

func (s *meetSession) transcriber() {
	defer close(s.done)
	for ch := range s.queue {
		s.transcribeChunk(ch)
	}
}

func (s *meetSession) transcribeChunk(ch meetChunk) {
	defer func() {
		if r := recover(); r != nil {
			logf("meeting chunk panic: %v", r)
		}
		s.mu.Lock()
		s.m.Pending--
		if s.m.Status == "recording" {
			s.m.Duration = int(time.Since(s.t0).Seconds())
		}
		s.saveLocked()
		s.mu.Unlock()
	}()
	if !hasSpeech(ch.pcm) {
		logf("meeting chunk at %s skipped (silent)", clock(ch.off))
		return
	}
	key := getCfg().GroqAPIKey
	prompt := whisperPrompt(s.prevTail)
	t0 := time.Now()
	segs, lang, err := transcribeTimed(key, ch.pcm, prompt)
	if err != nil && !errors.Is(err, errUnauthorized) {
		wait := 3 * time.Second
		var rl errRateLimit
		if errors.As(err, &rl) {
			wait = rl.wait
		}
		logf("meeting chunk at %s failed (%v), retrying in %s", clock(ch.off), err, wait)
		time.Sleep(wait)
		segs, lang, err = transcribeTimed(key, ch.pcm, prompt)
	}
	audioSec := float64(len(ch.pcm)) / meetBytesSec
	ch.pcm = nil // let the audio go as soon as possible
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.m.Failed++
		msg := err.Error()
		if errors.Is(err, errUnauthorized) {
			msg = "Groq rejected the API key"
		}
		s.m.Segments = append(s.m.Segments, meetSeg{T: ch.off, X: "[Couldn't transcribe this part (" + clock(ch.off) + "–" + clock(ch.off+audioSec) + "): " + msg + "]", Err: true})
		if !s.warned {
			s.warned = true
			notifyError("Meeting notes: part of the meeting couldn't be transcribed. " + msg)
		}
		logf("meeting chunk at %s failed twice: %v", clock(ch.off), err)
		return
	}
	if lang != "" {
		s.langs[lang]++
		best := 0
		for l, n := range s.langs {
			if n > best {
				best, s.m.Language = n, l
			}
		}
	}
	added := mergeSegs(segs, ch.off)
	s.m.Segments = append(s.m.Segments, added...)
	if len(added) > 0 {
		t := added[len(added)-1].X
		if r := []rune(t); len(r) > 200 {
			t = string(r[len(r)-200:])
		}
		s.prevTail = t
	}
	logf("meeting chunk at %s: %.0fs audio -> %d segments in %d ms", clock(ch.off), audioSec, len(added), time.Since(t0).Milliseconds())
}

// whisperPrompt: the custom dictionary as spelling hints, then the end of
// the previous part so sentences carry on naturally (Whisper reads ~224 tokens).
func whisperPrompt(prev string) string {
	hint := strings.Join(getCfg().Dictionary, ", ")
	if len(hint) > 400 {
		hint = hint[:400]
	}
	return strings.TrimSpace(hint + " " + prev)
}

// mergeSegs drops likely hallucinations on silence and joins Whisper's short
// segments into readable 10-25 s blocks.
func mergeSegs(segs []whisperSeg, off float64) []meetSeg {
	var out []meetSeg
	var cur strings.Builder
	start, end := -1.0, 0.0
	flush := func() {
		if t := strings.TrimSpace(cur.String()); t != "" {
			out = append(out, meetSeg{T: off + start, X: t})
		}
		cur.Reset()
		start = -1
	}
	for _, sg := range segs {
		t := strings.TrimSpace(sg.Text)
		if t == "" || (sg.NoSpeech > 0.6 && sg.AvgLogprob < -0.7) {
			continue
		}
		if start >= 0 && sg.Start-end > 4 {
			flush()
		}
		if start < 0 {
			start = sg.Start
		}
		if cur.Len() > 0 {
			cur.WriteByte(' ')
		}
		cur.WriteString(t)
		end = sg.End
		long := end-start >= 25
		sentence := strings.HasSuffix(t, ".") || strings.HasSuffix(t, "?") || strings.HasSuffix(t, "!") || strings.HasSuffix(t, "।")
		if long || (end-start >= 10 && sentence) {
			flush()
		}
	}
	flush()
	return out
}

// hasSpeech: at least ~0.5 s of the chunk is louder than background noise.
func hasSpeech(pcm []byte) bool {
	loud := 0
	for i := 0; i+3200 <= len(pcm); i += 3200 {
		if pcmPeak(pcm[i:i+3200]) > 600 {
			loud++
			if loud >= 5 {
				return true
			}
		}
	}
	return false
}

// quietCut finds the quietest 300 ms in the last `look` bytes, so a chunk
// boundary falls between words instead of through one.
func quietCut(buf []byte, look int) int {
	const win = 9600 // 300 ms
	const step = 1600
	from := len(buf) - look
	if from < 0 {
		from = 0
	}
	best, bestAt := int64(-1), len(buf)
	for at := from; at+win <= len(buf); at += step {
		var e int64
		for i := at; i+1 < at+win; i += 8 { // every 4th sample is plenty
			v := int64(int16(binary.LittleEndian.Uint16(buf[i:])))
			if v < 0 {
				v = -v
			}
			e += v
		}
		if best < 0 || e < best {
			best, bestAt = e, at+win/2
		}
	}
	return bestAt &^ 1
}

func (s *meetSession) watchApp() {
	for i := 0; i < 30; i++ { // keep looking for ~10 minutes if no meeting window was open yet
		select {
		case <-s.stopped:
			return
		case <-time.After(20 * time.Second):
		}
		s.mu.Lock()
		known := s.m.App != ""
		s.mu.Unlock()
		if known {
			return
		}
		if app := detectMeetingApp(); app != "" {
			s.mu.Lock()
			s.m.App = app
			s.saveLocked()
			s.mu.Unlock()
			return
		}
	}
}

// recoverMeetings marks meetings left half-done by a crash or shutdown.
func recoverMeetings() {
	for _, m := range listMeetings() {
		if m.Status == "done" {
			continue
		}
		m.Status = "done"
		m.Pending, m.NextAt = 0, 0
		if m.Duration == 0 && len(m.Segments) > 0 {
			m.Duration = int(m.Segments[len(m.Segments)-1].T)
		}
		m.Note = strings.TrimSpace(m.Note + " The recording was cut short (Ridit Flow closed or the PC restarted).")
		_ = saveMeeting(m)
		logf("meeting %s recovered after an interrupted session", m.ID)
	}
}

// ---- which meeting app is open ----

var (
	pEnumWindows      = user32.NewProc("EnumWindows")
	pIsWindowVisible  = user32.NewProc("IsWindowVisible")
	enumWindowsCB     uintptr
	enumOnce          sync.Once
	enumMu            sync.Mutex
	enumFound         string
	meetTabRe         = regexp.MustCompile(`(?i)^meet\s*[-\x{2013}\x{2014}:]\s|google meet`)
	zoomMeetingWindow = regexp.MustCompile(`(?i)zoom (meeting|webinar)|meeting controls|^meeting$`)
)

func enumProc(h, _ uintptr) uintptr {
	if v, _, _ := pIsWindowVisible.Call(h); v == 0 {
		return 1
	}
	title := windowTitle(h)
	if title == "" {
		return 1
	}
	app := processName(h)
	switch {
	case app == "Zoom":
		if zoomMeetingWindow.MatchString(title) {
			enumFound = "Zoom"
			return 0
		}
		if enumFound == "" {
			enumFound = "Zoom?"
		}
	case browsers[app] && meetTabRe.MatchString(strings.TrimSpace(browserSuffix.ReplaceAllString(title, ""))):
		enumFound = "Google Meet"
		return 0
	case app == "Teams" && strings.Contains(strings.ToLower(title), "meeting"):
		if enumFound == "" || enumFound == "Zoom?" {
			enumFound = "Teams"
		}
	}
	return 1
}

// detectMeetingApp looks at the open windows for a Zoom meeting or a Google
// Meet tab (only the tab each browser window is showing has a title).
func detectMeetingApp() string {
	enumOnce.Do(func() { enumWindowsCB = windows.NewCallback(enumProc) })
	enumMu.Lock()
	defer enumMu.Unlock()
	enumFound = ""
	pEnumWindows.Call(enumWindowsCB, 0)
	if enumFound == "Zoom?" {
		return "Zoom"
	}
	return enumFound
}
