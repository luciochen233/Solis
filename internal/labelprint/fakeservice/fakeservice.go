// Package fakeservice is a stand-in for the label service, for tests and for
// trying the print dialog without a printer. It implements the server half of
// the apps protocol on its own, from the specification rather than from
// package labelprint's code, so a mistake in the client's sealing does not
// cancel out against the same mistake here.
//
// Nothing in the Solis binary imports it.
package fakeservice

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"Solis/internal/labelprint"
)

const (
	maxClockSkew = 120 * time.Second
	replayWindow = 10 * time.Minute
	maxBodyBytes = 256 << 10

	// The B21's printable strip, and one sticker's band inside it.
	pageWidth, pageHeight = 384, 240
	stickerHeight         = 100
)

// Call is one request the service could open.
type Call struct {
	Op   string
	Body json.RawMessage
}

// Service is the fake. Set the exported fields before serving; the methods
// are safe to use while it serves.
type Service struct {
	App string
	Key string // 43 characters of base64url
	Now func() time.Time

	mu          sync.Mutex
	fields      []labelprint.Field
	styles      []labelprint.Style
	online      bool
	finalStatus string
	calls       []Call
	nonces      map[string]time.Time
	jobs        map[string]*labelprint.Job
	polls       map[string]int
	answers     map[string][]byte // requestId -> first answer
}

// New returns a service for one app with Solis's fields and a single style,
// its printer online, whose jobs end as "done".
func New(app, key string) *Service {
	return &Service{
		App: app,
		Key: key,
		Now: time.Now,
		fields: []labelprint.Field{
			{Name: "name", Label: "Item name", Kind: "text", Required: true, MaxChars: 40},
			{Name: "qr", Label: "Short link", Kind: "qr", MaxChars: 120},
			{Name: "note", Label: "Short note", Kind: "text", MaxChars: 60},
		},
		styles:      []labelprint.Style{{ID: "1", Name: "Standard", Default: true, EntriesPerPage: 2}},
		online:      true,
		finalStatus: labelprint.JobDone,
		nonces:      map[string]time.Time{},
		jobs:        map[string]*labelprint.Job{},
		polls:       map[string]int{},
		answers:     map[string][]byte{},
	}
}

// SetOnline says whether the printer is reachable.
func (s *Service) SetOnline(online bool) { s.mu.Lock(); s.online = online; s.mu.Unlock() }

// SetFinalStatus chooses how jobs end: done, unconfirmed or failed.
func (s *Service) SetFinalStatus(status string) { s.mu.Lock(); s.finalStatus = status; s.mu.Unlock() }

// SetFields replaces the fields the service asks for.
func (s *Service) SetFields(fields []labelprint.Field) { s.mu.Lock(); s.fields = fields; s.mu.Unlock() }

// SetStyles replaces the styles the service offers.
func (s *Service) SetStyles(styles []labelprint.Style) { s.mu.Lock(); s.styles = styles; s.mu.Unlock() }

// Calls returns the requests opened so far, oldest first.
func (s *Service) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Call(nil), s.calls...)
}

type envelope struct {
	V     int    `json:"v"`
	App   string `json:"app,omitempty"`
	TS    int64  `json:"ts"`
	Nonce string `json:"nonce"`
	Box   string `json:"box"`
}

func (s *Service) aead(info string) cipher.AEAD {
	psk, _ := base64.RawURLEncoding.DecodeString(s.Key)
	key, err := hkdf.Key(sha256.New, psk, nil, info, 32)
	if err != nil {
		panic(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return gcm
}

// ServeHTTP answers POST /apps/v1/<op>. Whatever it cannot open gets a bare
// 401, as the real service does.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	op, ok := strings.CutPrefix(r.URL.Path, "/apps/v1/")
	if !ok || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil || len(raw) > maxBodyBytes {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	plaintext, env, ok := s.openRequest(op, raw)
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}

	s.mu.Lock()
	s.calls = append(s.calls, Call{Op: op, Body: plaintext})
	answer := s.answer(op, plaintext)
	s.mu.Unlock()

	nonce := make([]byte, 12)
	_, _ = rand.Read(nonce)
	ts := s.Now().Unix()
	aad := fmt.Sprintf("1\n%s\n%d\n%s\n%s", s.App, ts, op, env.Nonce)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(envelope{
		V:     1,
		TS:    ts,
		Nonce: base64.StdEncoding.EncodeToString(nonce),
		Box:   base64.StdEncoding.EncodeToString(s.aead("niimbot-apps/1 response").Seal(nil, nonce, answer, []byte(aad))),
	})
}

func (s *Service) openRequest(op string, raw []byte) ([]byte, envelope, bool) {
	var env envelope
	if json.Unmarshal(raw, &env) != nil || env.V != 1 || env.App != s.App {
		return nil, env, false
	}
	now := s.Now()
	if d := now.Sub(time.Unix(env.TS, 0)); d > maxClockSkew || d < -maxClockSkew {
		return nil, env, false
	}
	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil || len(nonce) != 12 {
		return nil, env, false
	}
	box, err := base64.StdEncoding.DecodeString(env.Box)
	if err != nil {
		return nil, env, false
	}
	aad := fmt.Sprintf("1\n%s\n%d\n%s", env.App, env.TS, op)
	plaintext, err := s.aead("niimbot-apps/1 request").Open(nil, nonce, box, []byte(aad))
	if err != nil {
		return nil, env, false
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for seen, at := range s.nonces {
		if now.Sub(at) > replayWindow {
			delete(s.nonces, seen)
		}
	}
	if _, replayed := s.nonces[env.Nonce]; replayed {
		return nil, env, false
	}
	s.nonces[env.Nonce] = now
	return plaintext, env, true
}

func refusal(code, message string) []byte {
	b, _ := json.Marshal(map[string]any{"ok": false, "error": map[string]string{"code": code, "message": message}})
	return b
}

// answer runs one operation; the caller holds s.mu.
func (s *Service) answer(op string, plaintext []byte) []byte {
	switch op {
	case "describe":
		b, _ := json.Marshal(map[string]any{
			"ok": true, "service": "niimbot", "version": "fake", "protocol": 1,
			"app":    map[string]string{"id": s.App, "name": "Solis"},
			"fields": s.fields,
			"styles": s.styles,
			"printer": labelprint.Printer{Online: s.online, Model: "B21", Paper: &labelprint.Paper{
				Key: "t50x15-2r", Name: "T50*15/2R, two 50 x 15 mm stickers", LabelMm: [2]float64{50, 15}, LabelsPerPage: 2,
			}},
			"limits": labelprint.Limits{MaxEntries: 40, MaxCopies: 10},
		})
		return b
	case "preview", "print":
		return s.render(op, plaintext)
	case "job":
		var req struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(plaintext, &req)
		job, ok := s.jobs[req.ID]
		if !ok {
			return refusal("bad_request", "no such job")
		}
		// Each look moves the job on: queued, printing, then its end.
		switch s.polls[req.ID]++; s.polls[req.ID] {
		case 1:
			job.Status, job.Progress = labelprint.JobPrinting, 50
		default:
			job.Status, job.Progress = s.finalStatus, 100
			if s.finalStatus == labelprint.JobFailed {
				job.Error, job.Progress = "the printer stopped answering", 60
			}
		}
		b, _ := json.Marshal(map[string]any{"ok": true, "job": job})
		return b
	}
	return refusal("bad_request", "unknown operation")
}

func (s *Service) render(op string, plaintext []byte) []byte {
	var req labelprint.Request
	if json.Unmarshal(plaintext, &req) != nil || len(req.Entries) == 0 {
		return refusal("bad_request", "entries is required")
	}
	if req.Copies == 0 {
		req.Copies = 1
	}
	if req.Copies < 1 || req.Copies > 10 {
		return refusal("bad_request", "copies must be between 1 and 10")
	}
	if len(req.Entries) > 40 {
		return refusal("too_many_entries", "at most 40 entries in one request")
	}
	if op == "print" && req.RequestID != "" {
		if first, ok := s.answers[req.RequestID]; ok {
			return first
		}
	}

	warnings := []labelprint.Warning{}
	known := map[string]labelprint.Field{}
	for _, f := range s.fields {
		known[f.Name] = f
	}
	styleOf := func(e labelprint.Entry) labelprint.Style {
		fallback := s.styles[0]
		for _, st := range s.styles {
			if st.Default {
				fallback = st
			}
			if st.ID == e[labelprint.StyleKey] {
				return st
			}
		}
		return fallback
	}
	for i, entry := range req.Entries {
		i := i
		for _, f := range s.fields {
			value := entry[f.Name]
			if f.Required && strings.TrimSpace(value) == "" {
				return refusal("missing_field", fmt.Sprintf("entry %d has no %s", i+1, f.Name))
			}
			if f.Kind == "text" && f.MaxChars > 0 && utf8.RuneCountInString(value) > f.MaxChars {
				entry[f.Name] = string([]rune(value)[:f.MaxChars])
				warnings = append(warnings, labelprint.Warning{Entry: &i, Field: f.Name, Code: "truncated",
					Message: fmt.Sprintf("%s cut to %d characters", f.Name, f.MaxChars)})
			}
			if f.Kind == "qr" && len(value) > 40 {
				return refusal("qr_too_dense", fmt.Sprintf("entry %d: the link is too long for the code's box", i+1))
			}
		}
		for key := range entry {
			if _, ok := known[key]; !ok && key != labelprint.StyleKey {
				warnings = append(warnings, labelprint.Warning{Entry: &i, Field: key, Code: "unknown_field", Message: key + " is not a field of this app"})
			}
		}
		if asked := entry[labelprint.StyleKey]; asked != "" && styleOf(entry).ID != asked {
			warnings = append(warnings, labelprint.Warning{Entry: &i, Field: labelprint.StyleKey, Code: "unknown_style", Message: "style " + asked + " does not exist; the default is used"})
		}
	}
	if op == "print" && !s.online {
		return refusal("printer_offline", "the printer is not answering; press its power button")
	}

	// Entries fill pages in order; entries of different styles never share one.
	pages := []labelprint.Page{}
	for i := 0; i < len(req.Entries); {
		style := styleOf(req.Entries[i])
		per := max(style.EntriesPerPage, 1)
		indexes := []int{i}
		for i++; len(indexes) < per && i < len(req.Entries) && styleOf(req.Entries[i]).ID == style.ID; i++ {
			indexes = append(indexes, i)
		}
		pages = append(pages, labelprint.Page{
			PNG: drawPage(req.Entries, indexes, per), Px: [2]int{pageWidth, pageHeight}, Mm: [2]float64{48, 30},
			Entries: indexes, Style: style.ID,
		})
	}

	out := map[string]any{"ok": true, "pages": pages, "warnings": warnings}
	if op == "print" {
		jobs := make([]labelprint.Job, len(pages))
		for i := range pages {
			id := make([]byte, 6)
			_, _ = rand.Read(id)
			jobs[i] = labelprint.Job{ID: hex.EncodeToString(id), Status: labelprint.JobQueued, Page: i}
			stored := jobs[i]
			s.jobs[stored.ID] = &stored
		}
		out["jobs"] = jobs
	}
	b, _ := json.Marshal(out)
	if op == "print" && req.RequestID != "" {
		s.answers[req.RequestID] = b
	}
	return b
}

// drawPage draws a 1-bit page that only resembles a label: per sticker a
// block pattern where the QR code goes, and "greeked" bars for the name and
// the note whose lengths follow the text, so a change in the data is visible.
// An odd last entry is repeated, like the real service's default.
func drawPage(entries []labelprint.Entry, indexes []int, perPage int) string {
	img := image.NewPaletted(image.Rect(0, 0, pageWidth, pageHeight), color.Palette{color.White, color.Black})
	fill := func(x0, y0, x1, y1 int) {
		for y := max(y0, 0); y < min(y1, pageHeight); y++ {
			for x := max(x0, 0); x < min(x1, pageWidth); x++ {
				img.SetColorIndex(x, y, 1)
			}
		}
	}
	bars := func(text string, x, y, height int) {
		for _, r := range text {
			if x > pageWidth-12 {
				break
			}
			width := 4 + int(r)%5
			if r != ' ' {
				fill(x, y, x+width, y+height)
			}
			x += width + 3
		}
	}
	for slot := 0; slot < perPage; slot++ {
		entry := entries[indexes[min(slot, len(indexes)-1)]]
		top := 10 + slot*(pageHeight/perPage)
		left := 8
		if entry["qr"] != "" {
			sum := sha256.Sum256([]byte(entry["qr"]))
			for m := 0; m < 21*21; m++ {
				finder := (m%21 < 7 || m%21 > 13) && m/21 < 7 || m%21 < 7 && m/21 > 13
				if finder || sum[m%32]>>(m%8)&1 == 1 {
					fill(8+m%21*4, top+8+m/21*4, 12+m%21*4, top+12+m/21*4)
				}
			}
			left = 104
		}
		bars(entry["name"], left, top+16, 30)
		fill(left, top+56, left+60, top+59)
		bars(entry["note"], left, top+68, 14)
		fill(0, top+stickerHeight+4, pageWidth, top+stickerHeight+5)
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}
