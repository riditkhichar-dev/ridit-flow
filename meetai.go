//go:build windows

package main

// Groq calls for meeting notes: chunk transcription with timestamps, and the
// end-of-meeting summary (chunked map/merge for long meetings).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Uploading a 3-minute chunk (~5.8 MB) can take a while on a slow line.
var meetHTTP = &http.Client{Timeout: 150 * time.Second}

type errRateLimit struct{ wait time.Duration }

// errModel: the request itself was refused (no access to the model, bad
// request), so retrying the same model won't help.
type errModel struct{ err error }

func (e errModel) Error() string { return e.err.Error() }

var (
	badModelsMu sync.Mutex
	badModels   = map[string]bool{}
)

func (e errRateLimit) Error() string { return "Groq rate limit reached" }

func rateErr(resp *http.Response) error {
	wait := 20 * time.Second
	if s := resp.Header.Get("Retry-After"); s != "" {
		if n, err := strconv.ParseFloat(s, 64); err == nil && n > 0 {
			wait = time.Duration(n*1000) * time.Millisecond
		}
	}
	if wait > 90*time.Second {
		wait = 90 * time.Second
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return errRateLimit{wait}
}

type whisperSeg struct {
	Start      float64 `json:"start"`
	End        float64 `json:"end"`
	Text       string  `json:"text"`
	NoSpeech   float64 `json:"no_speech_prob"`
	AvgLogprob float64 `json:"avg_logprob"`
}

func wavHeader(n int) []byte {
	h := makeWAV(nil)
	h[4], h[5], h[6], h[7] = byte(36+n), byte((36+n)>>8), byte((36+n)>>16), byte((36+n)>>24)
	h[40], h[41], h[42], h[43] = byte(n), byte(n>>8), byte(n>>16), byte(n>>24)
	return h
}

// transcribeTimed sends 16 kHz mono PCM to Whisper and returns its segments.
// The audio is streamed straight from pcm, never copied or written to disk.
func transcribeTimed(key string, pcm []byte, prompt string) ([]whisperSeg, string, error) {
	modelsMu.Lock()
	model := sttModel
	modelsMu.Unlock()

	var head bytes.Buffer
	w := multipart.NewWriter(&head)
	_ = w.WriteField("model", model)
	_ = w.WriteField("response_format", "verbose_json")
	_ = w.WriteField("timestamp_granularities[]", "segment")
	_ = w.WriteField("temperature", "0")
	if prompt != "" {
		_ = w.WriteField("prompt", prompt)
	}
	if _, err := w.CreateFormFile("file", "meeting.wav"); err != nil {
		return nil, "", err
	}
	prefix := append([]byte(nil), head.Bytes()...)
	head.Reset()
	_ = w.Close()
	trailer := append([]byte(nil), head.Bytes()...)
	hdr := wavHeader(len(pcm))
	body := io.MultiReader(bytes.NewReader(prefix), bytes.NewReader(hdr), bytes.NewReader(pcm), bytes.NewReader(trailer))

	req, _ := http.NewRequest("POST", groqBase+"/audio/transcriptions", body)
	req.ContentLength = int64(len(prefix) + len(hdr) + len(pcm) + len(trailer))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := meetHTTP.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == 401:
		return nil, "", errUnauthorized
	case resp.StatusCode == 429:
		return nil, "", rateErr(resp)
	case resp.StatusCode != 200:
		return nil, "", apiError(resp)
	}
	var out struct {
		Text     string       `json:"text"`
		Language string       `json:"language"`
		Segments []whisperSeg `json:"segments"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, "", err
	}
	if len(out.Segments) == 0 && strings.TrimSpace(out.Text) != "" {
		out.Segments = []whisperSeg{{Text: out.Text}}
	}
	return out.Segments, out.Language, nil
}

// chatJSON asks a chat model for a JSON object.
func chatJSON(ctx context.Context, key, model, system, user string, maxTok int) (string, error) {
	req := map[string]any{
		"model":           model,
		"temperature":     0.2,
		"response_format": map[string]string{"type": "json_object"},
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
	}
	if strings.HasPrefix(model, "openai/gpt-oss") {
		req["reasoning_effort"] = "low"
		req["include_reasoning"] = false
		maxTok += 1500
	}
	req["max_completion_tokens"] = maxTok
	b, _ := json.Marshal(req)
	hr, _ := http.NewRequestWithContext(ctx, "POST", groqBase+"/chat/completions", bytes.NewReader(b))
	hr.Header.Set("Authorization", "Bearer "+key)
	hr.Header.Set("Content-Type", "application/json")
	resp, err := meetHTTP.Do(hr)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == 401:
		return "", errUnauthorized
	case resp.StatusCode == 429:
		return "", rateErr(resp)
	case resp.StatusCode == 400 || resp.StatusCode == 403 || resp.StatusCode == 404:
		e := apiError(resp)
		if strings.Contains(strings.ToLower(e.Error()), "json") {
			return "", e // the model produced bad JSON once: worth a retry
		}
		return "", errModel{e}
	case resp.StatusCode != 200:
		return "", apiError(resp)
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if len(out.Choices) == 0 {
		return "", errors.New("no choices in response")
	}
	if out.Choices[0].FinishReason == "length" {
		return "", errors.New("response cut off")
	}
	return out.Choices[0].Message.Content, nil
}

// ---- summary ----

const notesSchema = `Return only one JSON object with exactly these keys:
{"title": "short meeting title, 3-8 words",
 "summary": "3 to 5 short lines separated by \n",
 "key_points": ["..."],
 "decisions": ["..."],
 "action_items": ["Who: what (by when), when known"],
 "keywords": ["8 to 15 key terms: topics, names, products, places"]}`

const notesRules = `Rules:
- Write everything in the language the meeting was mostly spoken in. Hinglish (Hindi in Latin letters mixed with English) stays Hinglish in Latin letters; Devanagari stays Devanagari. Never translate.
- Use only what is said. Never invent names, numbers, dates or owners. If nobody is named, write the action without a name.
- Use empty arrays when there were no decisions or action items.
- Speakers are not labelled: the audio mixes the user's microphone with the other participants.
- Ignore markers like [Couldn't transcribe this part].`

type meetNotes struct {
	Title       string
	Summary     string
	KeyPoints   []string
	Decisions   []string
	ActionItems []string
	Keywords    []string
}

const sumChunkChars = 12000 // ~3k tokens of English per request; fits Groq's free-tier 8K TPM

// summarizeTranscript writes the notes for a whole meeting. Long transcripts
// are summarized part by part, then the parts are merged.
func summarizeTranscript(key string, lines []string, lang string) (meetNotes, error) {
	modelsMu.Lock()
	known := modelsKnown
	modelsMu.Unlock()
	if !known {
		if ids, err := listModels(key); err == nil {
			chooseModels(ids, getCfg().CleanupModel)
		}
	}
	hint := ""
	if lang != "" {
		hint = "\nSpeech recognition detected the language as: " + lang + "."
	}
	parts := splitLines(lines, sumChunkChars)
	if len(parts) == 0 {
		return meetNotes{}, errors.New("the transcript is empty")
	}
	if len(parts) == 1 {
		return askNotes(key, "You write meeting notes from a transcript with [mm:ss] timestamps.\n"+notesSchema+"\n"+notesRules+hint,
			"<transcript>\n"+parts[0]+"\n</transcript>")
	}
	var partial []string
	for i, p := range parts {
		n, err := askNotes(key, fmt.Sprintf("You write notes for part %d of %d of one long meeting, from a transcript with [mm:ss] timestamps.\n%s\n%s%s", i+1, len(parts), notesSchema, notesRules, hint),
			"<transcript>\n"+p+"\n</transcript>")
		if err != nil {
			return meetNotes{}, fmt.Errorf("part %d of %d: %w", i+1, len(parts), err)
		}
		b, _ := json.Marshal(n.asMap())
		partial = append(partial, string(b))
	}
	return mergeNotes(key, partial, hint)
}

func mergeNotes(key string, partial []string, hint string) (meetNotes, error) {
	groups := splitLines(partial, sumChunkChars)
	if len(groups) > 1 {
		var next []string
		for _, g := range groups {
			n, err := mergeNotes(key, strings.Split(g, "\n"), hint)
			if err != nil {
				return meetNotes{}, err
			}
			b, _ := json.Marshal(n.asMap())
			next = append(next, string(b))
		}
		if len(next) < len(partial) {
			return mergeNotes(key, next, hint)
		}
	}
	sys := "You merge notes from consecutive parts of ONE meeting (one JSON object per line, in order) into notes for the whole meeting. Remove repeats, keep every real decision and action item, pick the 8-15 most important keywords overall, and write a 3-5 line summary of the whole meeting.\n" + notesSchema + "\n" + notesRules + hint
	return askNotes(key, sys, strings.Join(partial, "\n"))
}

func splitLines(lines []string, max int) []string {
	var out []string
	var cur strings.Builder
	for _, l := range lines {
		if len(l) > max {
			l = l[:max]
		}
		if cur.Len() > 0 && cur.Len()+len(l)+1 > max {
			out = append(out, cur.String())
			cur.Reset()
		}
		if cur.Len() > 0 {
			cur.WriteByte('\n')
		}
		cur.WriteString(l)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// askNotes tries each summary model, waiting out rate limits a few times.
func askNotes(key, system, user string) (meetNotes, error) {
	modelsMu.Lock()
	models := append([]string(nil), sumModels...)
	modelsMu.Unlock()
	var last error
	for _, m := range models {
		badModelsMu.Lock()
		bad := badModels[m]
		badModelsMu.Unlock()
		if bad {
			continue
		}
		for attempt := 0; attempt < 4; attempt++ {
			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
			out, err := chatJSON(ctx, key, m, system, user, 1800)
			cancel()
			if err == nil {
				if n, perr := parseNotes(out); perr == nil {
					return n, nil
				} else {
					err = perr
				}
			}
			last = err
			if errors.Is(err, errUnauthorized) {
				return meetNotes{}, err
			}
			var rl errRateLimit
			if errors.As(err, &rl) {
				logf("summary: %s rate limited, waiting %s", m, rl.wait)
				time.Sleep(rl.wait)
				continue
			}
			logf("summary with %s failed: %v", m, err)
			var em errModel
			if errors.As(err, &em) {
				badModelsMu.Lock()
				badModels[m] = true
				badModelsMu.Unlock()
				break
			}
			if attempt >= 1 {
				break
			}
		}
	}
	if last == nil {
		last = errors.New("no model available")
	}
	return meetNotes{}, last
}

func parseNotes(s string) (meetNotes, error) {
	s = strings.TrimSpace(s)
	if i, j := strings.Index(s, "{"), strings.LastIndex(s, "}"); i >= 0 && j > i {
		s = s[i : j+1]
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(s), &raw); err != nil {
		return meetNotes{}, fmt.Errorf("summary wasn't valid JSON: %w", err)
	}
	n := meetNotes{
		Title:       strings.TrimSpace(strings.Join(toStrings(raw["title"]), " ")),
		Summary:     strings.TrimSpace(strings.Join(toStrings(raw["summary"]), "\n")),
		KeyPoints:   toStrings(raw["key_points"]),
		Decisions:   toStrings(raw["decisions"]),
		ActionItems: toStrings(raw["action_items"]),
		Keywords:    toStrings(raw["keywords"]),
	}
	if n.Summary == "" && len(n.KeyPoints) == 0 {
		return meetNotes{}, errors.New("summary came back empty")
	}
	if len([]rune(n.Title)) > 80 {
		n.Title = string([]rune(n.Title)[:80])
	}
	if len(n.Keywords) > 15 {
		n.Keywords = n.Keywords[:15]
	}
	return n, nil
}

// toStrings accepts a string, a list of strings, or a list of objects
// (some models return action items as {"owner":..,"task":..}).
func toStrings(v any) []string {
	switch t := v.(type) {
	case nil:
		return []string{}
	case string:
		if s := strings.TrimSpace(t); s != "" {
			return []string{s}
		}
		return []string{}
	case []any:
		out := []string{}
		for _, x := range t {
			switch y := x.(type) {
			case string:
				if s := strings.TrimSpace(y); s != "" {
					out = append(out, s)
				}
			case map[string]any:
				var parts []string
				for _, k := range []string{"owner", "who", "assignee", "task", "what", "item", "action", "due", "when", "deadline"} {
					if s, ok := y[k].(string); ok && strings.TrimSpace(s) != "" {
						parts = append(parts, strings.TrimSpace(s))
					}
				}
				if len(parts) > 0 {
					out = append(out, strings.Join(parts, " · "))
				}
			default:
				out = append(out, fmt.Sprint(y))
			}
		}
		return out
	default:
		return []string{fmt.Sprint(t)}
	}
}

func (n meetNotes) asMap() map[string]any {
	return map[string]any{"title": n.Title, "summary": n.Summary, "key_points": n.KeyPoints,
		"decisions": n.Decisions, "action_items": n.ActionItems, "keywords": n.Keywords}
}
