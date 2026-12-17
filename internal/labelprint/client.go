// Package labelprint is a client for a label service that speaks niimbot's
// "apps" protocol (version 1): Solis sends entries of plain data (an item's
// name, the link for its QR code, a note) and the service decides everything
// about the label itself: which fields it wants, how long they may be, the
// layout, the fonts, the printer and the paper. Nothing in this package or in
// Solis knows what a label looks like.
//
// Requests travel over plain HTTP on a private network and are sealed with a
// pre-shared key (see envelope.go), which both encrypts them and proves who
// sent them.
package labelprint

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	requestTimeout = 5 * time.Second
	// Previews are PNGs in base64, a few kilobytes a page; this leaves room
	// for a long run without letting a broken service fill memory.
	maxResponseBytes = 4 << 20
	describeTTL      = 60 * time.Second
)

// Field is one piece of data the service asks for.
type Field struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Kind     string `json:"kind"` // "text" or "qr"
	Required bool   `json:"required"`
	MaxChars int    `json:"maxChars"`
}

// Style is a named version of the label's layout.
type Style struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Default        bool   `json:"default"`
	EntriesPerPage int    `json:"entriesPerPage"`
}

// Paper is what is loaded in the printer.
type Paper struct {
	Key           string     `json:"key"`
	Name          string     `json:"name"`
	LabelMm       [2]float64 `json:"labelMm"`
	LabelsPerPage int        `json:"labelsPerPage"`
}

// Printer is the printer behind the service, as last seen by it.
type Printer struct {
	Online bool   `json:"online"`
	Model  string `json:"model"`
	Paper  *Paper `json:"paper"`
}

// Limits bound one print request.
type Limits struct {
	MaxEntries int `json:"maxEntries"`
	MaxCopies  int `json:"maxCopies"`
}

// Description is the answer to describe: what this app may send, and onto what.
type Description struct {
	Service  string `json:"service"`
	Version  string `json:"version"`
	Protocol int    `json:"protocol"`
	App      struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"app"`
	Fields  []Field `json:"fields"`
	Styles  []Style `json:"styles"`
	Printer Printer `json:"printer"`
	Limits  Limits  `json:"limits"`
}

// Field returns the field with that name, if the service asks for it.
func (d *Description) Field(name string) (Field, bool) {
	for _, f := range d.Fields {
		if f.Name == name {
			return f, true
		}
	}
	return Field{}, false
}

// StyleKey is the key under which an entry asks for a style other than the
// app's default one.
const StyleKey = "custom_style_version"

// Entry is one label's data: field name to text.
type Entry map[string]string

// Request is what preview and print take.
type Request struct {
	Entries []Entry `json:"entries"`
	Copies  int     `json:"copies"`
	// RequestID makes a print safe to send twice: within ten minutes the
	// service answers a repeated id with its first answer and prints nothing
	// more. Unused by preview.
	RequestID string `json:"requestId,omitempty"`
}

// Page is one cut of paper as it would print.
type Page struct {
	PNG     string     `json:"png"` // base64, 1 bit, exactly the dots that would print
	Px      [2]int     `json:"px"`
	Mm      [2]float64 `json:"mm"`
	Entries []int      `json:"entries"`
	Style   string     `json:"style"`
}

// Warning is something the service changed or ignored; it does not stop a print.
type Warning struct {
	Entry   *int   `json:"entry"`
	Field   string `json:"field"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Job statuses.
const (
	JobQueued   = "queued"
	JobPrinting = "printing"
	JobDone     = "done"
	// JobUnconfirmed: every row was sent and the printer did not confirm the
	// end. The label has very likely printed; it must never be resent
	// without someone looking at the paper.
	JobUnconfirmed = "unconfirmed"
	JobFailed      = "failed"
)

// Job is one page on its way through the printer.
type Job struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Page     int    `json:"page"`
	Error    string `json:"error"`
	Progress int    `json:"progress"` // percent of rows sent
}

// Finished reports whether the job's status will not change any more.
func (j Job) Finished() bool {
	return j.Status == JobDone || j.Status == JobUnconfirmed || j.Status == JobFailed
}

// Rendering is the answer to preview and to print; Jobs is set by print only.
type Rendering struct {
	Pages    []Page    `json:"pages"`
	Warnings []Warning `json:"warnings"`
	Jobs     []Job     `json:"jobs"`
}

// ErrUnauthorized is the service's bare 401: it could not open the request.
// It never says why; the usual causes are a wrong or replaced key, an app
// that is unknown or switched off there, or clocks more than two minutes
// apart.
var ErrUnauthorized = errors.New("label service did not accept the request (key, app id or clock)")

// ErrBadAnswer means the service answered with something this client could
// not open or read, so nothing in it can be trusted.
var ErrBadAnswer = errors.New("label service sent an unreadable answer")

// TransportError means the service was not reached, or did not answer in time.
type TransportError struct{ Err error }

func (e *TransportError) Error() string { return "label service unreachable: " + e.Err.Error() }
func (e *TransportError) Unwrap() error { return e.Err }

// StatusError is an HTTP status other than 200 and 401 (413 for a request
// that is too large, 429 when the print queue is full).
type StatusError struct{ Code int }

func (e *StatusError) Error() string { return fmt.Sprintf("label service answered %d", e.Code) }

// ServiceError is a refusal the service explained, e.g. printer_offline,
// missing_field, qr_too_dense, too_many_entries, no_template, bad_request.
type ServiceError struct {
	Code    string
	Message string
}

func (e *ServiceError) Error() string {
	return fmt.Sprintf("label service refused (%s): %s", e.Code, e.Message)
}

// CodePrinterOffline is the ServiceError code for a print while the printer
// is off, asleep or unplugged.
const CodePrinterOffline = "printer_offline"

// Client talks to one label service as one app.
type Client struct {
	baseURL string
	app     string
	sealer  *sealer
	http    *http.Client
	now     func() time.Time // injectable for tests

	mu          sync.Mutex
	described   *Description
	describedAt time.Time
}

// New returns a client for the service at baseURL (for example
// "http://100.64.0.5:8768"), acting as app with its pre-shared key.
func New(baseURL, app, key string) (*Client, error) {
	psk, err := ParseKey(key)
	if err != nil {
		return nil, err
	}
	sealer, err := newSealer(psk)
	if err != nil {
		return nil, err
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		app:     app,
		sealer:  sealer,
		http: &http.Client{
			Timeout: requestTimeout,
			// The service never redirects; following one would hand a
			// sealed print request to whoever answered.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now: time.Now,
	}, nil
}

// Describe returns what the service wants from this app and the state of its
// printer. The answer is kept for a minute, which is how a change made in
// the service's own settings reaches Solis without a restart.
func (c *Client) Describe(ctx context.Context) (*Description, error) {
	c.mu.Lock()
	if c.described != nil && c.now().Sub(c.describedAt) < describeTTL {
		d := c.described
		c.mu.Unlock()
		return d, nil
	}
	c.mu.Unlock()

	var d Description
	if err := c.call(ctx, "describe", struct{}{}, &d); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.described, c.describedAt = &d, c.now()
	c.mu.Unlock()
	return &d, nil
}

// Forget drops the remembered description, so the next Describe asks again:
// for "is the printer back?" and after the service refused something that
// the remembered description allowed.
func (c *Client) Forget() {
	c.mu.Lock()
	c.described = nil
	c.mu.Unlock()
}

// Preview renders the entries and prints nothing.
func (c *Client) Preview(ctx context.Context, req Request) (*Rendering, error) {
	req.RequestID = ""
	return c.render(ctx, "preview", req)
}

// Print renders the entries and queues them for printing. It returns as soon
// as the jobs are queued; follow them with Job.
func (c *Client) Print(ctx context.Context, req Request) (*Rendering, error) {
	return c.render(ctx, "print", req)
}

func (c *Client) render(ctx context.Context, op string, req Request) (*Rendering, error) {
	var out Rendering
	if err := c.call(ctx, op, req, &out); err != nil {
		var refused *ServiceError
		if errors.As(err, &refused) {
			// The printer went away or the fields changed since describe.
			c.Forget()
		}
		return nil, err
	}
	for _, page := range out.Pages {
		if !isPNG(page.PNG) {
			return nil, ErrBadAnswer
		}
	}
	return &out, nil
}

// Job reports how a print job is going. A service only shows an app the jobs
// that app submitted.
func (c *Client) Job(ctx context.Context, id string) (*Job, error) {
	var out struct {
		Job Job `json:"job"`
	}
	if err := c.call(ctx, "job", map[string]string{"id": id}, &out); err != nil {
		return nil, err
	}
	return &out.Job, nil
}

// isPNG reports whether s is base64 for something that starts like a PNG.
// Page images are handed to browsers and MCP clients as they come, so this
// keeps anything else from travelling under that name.
func isPNG(s string) bool {
	raw, err := base64.StdEncoding.DecodeString(s)
	return err == nil && bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n"))
}

// call seals payload, posts it to the operation and opens the answer into out.
func (c *Client) call(ctx context.Context, op string, payload, out any) error {
	plaintext, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	ts := c.now().Unix()
	sent := envelope{
		V:     protocolVersion,
		App:   c.app,
		TS:    ts,
		Nonce: base64.StdEncoding.EncodeToString(nonce),
		Box:   seal(c.sealer.request, nonce, plaintext, requestAAD(c.app, ts, op)),
	}
	body, err := json.Marshal(sent)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/apps/v1/"+op, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return &TransportError{Err: err}
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return ErrUnauthorized
	case resp.StatusCode != http.StatusOK:
		return &StatusError{Code: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return &TransportError{Err: err}
	}
	if len(raw) > maxResponseBytes {
		return ErrBadAnswer
	}

	var got envelope
	if err := json.Unmarshal(raw, &got); err != nil || got.V != protocolVersion {
		return ErrBadAnswer
	}
	// The response's additional data carries our own nonce, so only an
	// answer to this very request opens.
	answer, err := open(c.sealer.response, got.Nonce, got.Box, responseAAD(c.app, got.TS, op, sent.Nonce))
	if err != nil {
		return ErrBadAnswer
	}

	var status struct {
		OK    bool `json:"ok"`
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(answer, &status); err != nil {
		return ErrBadAnswer
	}
	if !status.OK {
		return &ServiceError{Code: status.Error.Code, Message: status.Error.Message}
	}
	if err := json.Unmarshal(answer, out); err != nil {
		return ErrBadAnswer
	}
	return nil
}
