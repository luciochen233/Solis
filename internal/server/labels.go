package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"Solis/internal/config"
	"Solis/internal/db"
	"Solis/internal/labelprint"
)

// Printing item labels on a label service ([[labels.targets]]).
//
// Solis's whole part is to say what an item's label is about: its name, the
// link for its QR code and a short note. How that looks on paper (fields,
// lengths, layout, fonts, printer, paper) belongs to the service, which also
// draws the preview shown before a print. The web dialog and the MCP tools
// both go through labelOrder below, so they cannot drift apart.

const (
	// One page view or tool call may wait this long for Glimmer and the
	// label service together; the server's usual 10 s write timeout is
	// extended to match (see labelDeadline).
	labelCallTimeout = 45 * time.Second
	// More items than this in one request is a mistake, whatever the
	// service's own limit is.
	labelMaxItems = 200
)

// labelTarget is one configured label service and the client for it.
type labelTarget struct {
	config.LabelTarget
	client *labelprint.Client
}

func newLabelTargets(cfg config.LabelsConfig) []*labelTarget {
	targets := make([]*labelTarget, 0, len(cfg.Targets))
	for _, t := range cfg.Targets {
		client, err := labelprint.New(t.URL, t.App, t.Key)
		if err != nil {
			// config.Load has checked the key; this guards a Config built by hand.
			log.Printf("label target %q is not usable: %v", t.ID, err)
			continue
		}
		targets = append(targets, &labelTarget{LabelTarget: t, client: client})
	}
	return targets
}

// errLabelsOff is what every entry point answers without a target.
var errLabelsOff = errors.New("label printing is not set up on this Solis (no [[labels.targets]] in its config)")

// labelTargetFor finds a target by id or, failing that, by its display name;
// an empty ref means the default one.
func (s *Server) labelTargetFor(ref string) (*labelTarget, error) {
	if len(s.labels) == 0 {
		return nil, errLabelsOff
	}
	ref = strings.TrimSpace(ref)
	var names []string
	for _, t := range s.labels {
		if ref == "" && t.Default || ref != "" && (t.ID == ref || strings.EqualFold(t.Name, ref)) {
			return t, nil
		}
		names = append(names, fmt.Sprintf("%q (%s)", t.ID, t.Name))
	}
	if ref == "" {
		return s.labels[0], nil
	}
	return nil, fmt.Errorf("no label printer %q. Configured: %s", ref, strings.Join(names, ", "))
}

// labelItem is one item to print, with the note to use instead of the
// target's default when Note is set (an empty string means no note).
type labelItem struct {
	Item *db.Item
	Note *string
}

// labelSent is what was sent for one label, for showing to the person or
// agent who asked.
type labelSent struct {
	ItemID int64  `json:"item_id"`
	Name   string `json:"name"`
	QR     string `json:"qr,omitempty"`
	Note   string `json:"note,omitempty"`
	// Birthday is the item's birthday, YYYY-MM-DD. It is reported whether or
	// not the service has a "birthday" field to print it in.
	Birthday string `json:"birthday,omitempty"`
	// LongLink is set when the QR link is Solis's own /s/ address although
	// Glimmer short links are configured (Glimmer was unreachable). It works,
	// but the longer text makes a denser code.
	LongLink bool `json:"long_link,omitempty"`
}

// labelOrder is one preview or print, fully resolved.
type labelOrder struct {
	Target  *labelTarget
	Request labelprint.Request
	Sent    []labelSent
}

// newLabelOrder turns items into the entries the target's service asks for.
// style is a style id or name ("" for the service's default); copies of 0
// means one.
func (s *Server) newLabelOrder(ctx context.Context, target *labelTarget, items []labelItem, style string, copies int) (*labelOrder, error) {
	if len(items) == 0 {
		return nil, errors.New("no items to print")
	}
	if len(items) > labelMaxItems {
		return nil, fmt.Errorf("at most %d labels in one go", labelMaxItems)
	}
	described, err := target.client.Describe(ctx)
	if err != nil {
		return nil, err
	}
	if copies == 0 {
		copies = 1
	}
	if limit := described.Limits.MaxCopies; copies < 1 || limit > 0 && copies > limit {
		return nil, fmt.Errorf("copies must be between 1 and %d", max(limit, 1))
	}
	styleID, err := labelStyle(described, style)
	if err != nil {
		return nil, err
	}

	order := &labelOrder{Target: target, Request: labelprint.Request{Copies: copies}}
	for _, it := range items {
		sent := labelSent{ItemID: it.Item.ID, Name: oneLine(it.Item.Name)}
		sent.QR, sent.LongLink = s.labelLink(ctx, it.Item)
		if it.Note != nil {
			sent.Note = oneLine(*it.Note)
		} else {
			sent.Note = defaultLabelNote(it.Item, target.NoteFrom)
		}

		// Only what the service lists is sent, and nothing empty: the
		// service's template decides what a label without a note or a code
		// looks like. Over-long text is left for the service to cut, so its
		// "truncated" warning comes back and is shown.
		entry := labelprint.Entry{}
		if it.Item.Birthday.Valid {
			sent.Birthday = it.Item.Birthday.String
			if _, wanted := described.Field("birthday"); wanted {
				entry["birthday"] = sent.Birthday
			}
		}
		for field, value := range map[string]*string{"name": &sent.Name, "qr": &sent.QR, "note": &sent.Note} {
			if _, wanted := described.Field(field); !wanted {
				*value = ""
			}
			if *value != "" {
				entry[field] = *value
			}
		}
		if styleID != "" {
			entry[labelprint.StyleKey] = styleID
		}
		order.Request.Entries = append(order.Request.Entries, entry)
		order.Sent = append(order.Sent, sent)
	}
	return order, nil
}

// labelStyle resolves a style given by id or name. The default style and ""
// both resolve to "": an entry names a style only when a different one was
// picked.
func labelStyle(described *labelprint.Description, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", nil
	}
	var names []string
	for _, style := range described.Styles {
		if style.ID == ref || strings.EqualFold(style.Name, ref) {
			if style.Default {
				return "", nil
			}
			return style.ID, nil
		}
		names = append(names, fmt.Sprintf("%q (%s)", style.ID, style.Name))
	}
	return "", fmt.Errorf("no label style %q. Available: %s", ref, strings.Join(names, ", "))
}

// labelLink returns the link an item's QR code should carry: the same one
// Solis's own QR image uses (qrTarget), untouched, since the label service
// encodes it compactly itself. long reports the built-in fallback while
// Glimmer is configured. An item without a link gets a label without a code.
func (s *Server) labelLink(ctx context.Context, item *db.Item) (link string, long bool) {
	itemLink, err := s.db.GetLinkByItemID(item.UserID, item.ID)
	if err != nil {
		s.syncItemShortlink(item.UserID, item.ID, item.LocationID.Int64)
		if itemLink, err = s.db.GetLinkByItemID(item.UserID, item.ID); err != nil {
			return "", false
		}
	}
	link = s.qrTarget(ctx, itemLink)
	return link, s.glimmer != nil && link == s.builtinShortURL(itemLink.Slug)
}

// defaultLabelNote picks the label's note from the item, per the target's
// note_from setting.
func defaultLabelNote(item *db.Item, from string) string {
	switch from {
	case config.NoteFromPublicNote:
		return oneLine(item.PublicNote)
	case config.NoteFromModelNumber:
		return oneLine(item.ModelNumber)
	case config.NoteFromLocation:
		return oneLine(item.LocationName.String)
	case config.NoteFromDescription:
		// A description can run to paragraphs; its first line is the note.
		first, _, _ := strings.Cut(strings.TrimSpace(item.Description), "\n")
		return oneLine(first)
	}
	return ""
}

// oneLine collapses all runs of white space, line breaks included: every
// label field is a single line of text.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// labelFailure is why a preview or print did not happen, sorted into the
// few kinds a person can act on.
type labelFailure struct {
	// Kind: unreachable, unauthorized, offline, busy, refused, bad_answer
	// or invalid (the request itself was wrong).
	Kind string `json:"kind"`
	// Code is the service's own error code when it refused.
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
}

func (f *labelFailure) Error() string { return f.Message }

// newLabelFailure sorts an error from the client or from newLabelOrder.
func newLabelFailure(err error) *labelFailure {
	var (
		transport *labelprint.TransportError
		status    *labelprint.StatusError
		refused   *labelprint.ServiceError
	)
	switch {
	case errors.As(err, &transport):
		return &labelFailure{Kind: "unreachable", Message: "The label service cannot be reached."}
	case errors.Is(err, labelprint.ErrUnauthorized):
		return &labelFailure{Kind: "unauthorized", Message: "The label service did not accept Solis's key. Check the key and app id in Solis's config against the service, and that both clocks are right."}
	case errors.As(err, &refused) && refused.Code == labelprint.CodePrinterOffline:
		return &labelFailure{Kind: "offline", Code: refused.Code, Message: "The printer is off or asleep. Wake it and try again; nothing was printed."}
	case errors.As(err, &refused):
		return &labelFailure{Kind: "refused", Code: refused.Code, Message: refused.Message}
	case errors.As(err, &status) && status.Code == http.StatusTooManyRequests:
		return &labelFailure{Kind: "busy", Message: "The printer's queue is full. Wait for it to finish, then try again."}
	case errors.As(err, &status), errors.Is(err, labelprint.ErrBadAnswer):
		return &labelFailure{Kind: "bad_answer", Message: "The label service gave an answer Solis could not read."}
	}
	return &labelFailure{Kind: "invalid", Message: err.Error()}
}

// ---------------------------------------------------------------------------
// Web: /admin/labels/…, JSON in and out, for the print dialog (labels.js)
// ---------------------------------------------------------------------------

// labelDeadline lifts the server's short write timeout for the label routes,
// which wait on Glimmer and the label service, and gives the work a deadline
// of its own.
func (s *Server) labelDeadline(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(labelCallTimeout + 5*time.Second))
		ctx, cancel := context.WithTimeout(r.Context(), labelCallTimeout)
		defer cancel()
		next(w, r.WithContext(ctx))
	}
}

// writeLabelJSON answers the dialog. Failures of the label service travel as
// {"ok": false, "error": …} on HTTP 200: a 502 or 503 of our own could be
// replaced by a proxy's error page on the way to the browser.
func writeLabelJSON(w http.ResponseWriter, status int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	// Previews show item names and notes; nothing may keep them.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeLabelFailure(w http.ResponseWriter, err error) {
	failure := newLabelFailure(err)
	status := http.StatusOK
	if failure.Kind == "invalid" {
		status = http.StatusBadRequest
	}
	writeLabelJSON(w, status, map[string]any{"ok": false, "error": failure})
}

// handleLabelDescribe tells the dialog which targets exist and what the
// chosen one offers: styles, copies limit, fields, printer and paper.
// ?fresh=1 asks the service again instead of using the remembered answer
// ("is the printer back?").
func (s *Server) handleLabelDescribe(w http.ResponseWriter, r *http.Request) {
	target, err := s.labelTargetFor(r.URL.Query().Get("target"))
	if err != nil {
		writeLabelFailure(w, err)
		return
	}
	type choice struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	targets := make([]choice, len(s.labels))
	for i, t := range s.labels {
		targets[i] = choice{ID: t.ID, Name: t.Name}
	}
	if r.URL.Query().Get("fresh") == "1" {
		target.client.Forget()
	}
	described, err := target.client.Describe(r.Context())
	if err != nil {
		// The targets still go out, so the dialog can offer another one.
		writeLabelJSON(w, http.StatusOK, map[string]any{"ok": false, "error": newLabelFailure(err), "targets": targets, "target": target.ID})
		return
	}
	writeLabelJSON(w, http.StatusOK, map[string]any{
		"ok": true, "targets": targets, "target": target.ID, "note_from": target.NoteFrom, "service": described,
	})
}

// labelWebRequest is the dialog's preview or print request.
type labelWebRequest struct {
	Target string `json:"target"`
	Items  []struct {
		ID int64 `json:"id"`
		// Note replaces the default note when present, even when empty.
		Note *string `json:"note"`
	} `json:"items"`
	Style  string `json:"style"`
	Copies int    `json:"copies"`
	// RequestID identifies one press of Print. The dialog sends the same id
	// again when it could not tell whether the first attempt arrived, and
	// the service then prints nothing twice.
	RequestID string `json:"request_id"`
}

func (s *Server) labelOrderFromWeb(r *http.Request) (*labelOrder, string, error) {
	var req labelWebRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, "", errors.New("the request is not valid JSON")
	}
	target, err := s.labelTargetFor(req.Target)
	if err != nil {
		return nil, "", err
	}
	items := make([]labelItem, 0, len(req.Items))
	for _, ref := range req.Items {
		item, err := s.db.GetItem(uid(r), ref.ID)
		if err != nil {
			return nil, "", fmt.Errorf("item %d was not found", ref.ID)
		}
		items = append(items, labelItem{Item: item, Note: ref.Note})
	}
	order, err := s.newLabelOrder(r.Context(), target, items, req.Style, req.Copies)
	return order, req.RequestID, err
}

func (s *Server) handleLabelPreview(w http.ResponseWriter, r *http.Request) {
	order, _, err := s.labelOrderFromWeb(r)
	if err != nil {
		writeLabelFailure(w, err)
		return
	}
	rendering, err := order.Target.client.Preview(r.Context(), order.Request)
	if err != nil {
		writeLabelFailure(w, err)
		return
	}
	writeLabelJSON(w, http.StatusOK, map[string]any{
		"ok": true, "entries": order.Sent, "pages": rendering.Pages, "warnings": rendering.Warnings,
	})
}

// handleLabelPrint queues the labels and answers at once with the job ids;
// the dialog follows them through handleLabelJob.
func (s *Server) handleLabelPrint(w http.ResponseWriter, r *http.Request) {
	order, requestID, err := s.labelOrderFromWeb(r)
	if err != nil {
		writeLabelFailure(w, err)
		return
	}
	if len(requestID) > 64 {
		writeLabelFailure(w, errors.New("request_id is too long"))
		return
	}
	order.Request.RequestID = requestID
	rendering, err := order.Target.client.Print(r.Context(), order.Request)
	if err != nil {
		writeLabelFailure(w, err)
		return
	}
	printedAt := s.recordLabelPrint(uid(r), order, rendering)
	log.Printf("labels: %d label(s) x %d sent to %q, %d job(s)", len(order.Sent), order.Request.Copies, order.Target.ID, len(rendering.Jobs))
	writeLabelJSON(w, http.StatusOK, map[string]any{
		"ok": true, "entries": order.Sent, "pages": rendering.Pages, "warnings": rendering.Warnings, "jobs": rendering.Jobs,
		"printed_at": printedAt,
	})
}

func (s *Server) handleLabelJob(w http.ResponseWriter, r *http.Request) {
	target, err := s.labelTargetFor(r.URL.Query().Get("target"))
	if err != nil {
		writeLabelFailure(w, err)
		return
	}
	// Only jobs this user started here can be followed: another user's job
	// (or one this server never started) is unknown, answered without asking
	// the service.
	jobID := r.URL.Query().Get("id")
	if !s.labelJobs.owns(uid(r), target.ID, jobID) {
		writeLabelFailure(w, errLabelJobUnknown)
		return
	}
	job, err := target.client.Job(r.Context(), jobID)
	if err != nil {
		writeLabelFailure(w, err)
		return
	}
	s.labelJobSeen(uid(r), target.ID, *job)
	writeLabelJSON(w, http.StatusOK, map[string]any{"ok": true, "job": job})
}

// errLabelJobUnknown answers a question about a job that is not the
// asker's.
var errLabelJobUnknown = errors.New("no such print job")

// labelJobOwners remembers which user started which print job, so the
// dialog's job polling (handleLabelJob) only ever shows a user their own,
// and what each print did to its items' "Last printed", so a job seen to
// have failed can give those items their previous value back.
// It lives in memory: after a restart old jobs are simply unknown, which
// only matters to a dialog that was open across the restart (and a failure
// seen after a restart is not reverted).
type labelJobOwners struct {
	mu     sync.Mutex
	owner  map[string]int64             // target + "/" + job id -> user id
	prints map[string]*labelPrintRecord // target + "/" + job id -> the print it belongs to
	order  []string                     // oldest first, to bound the maps
}

// labelPrintRecord is one print's "Last printed" bookkeeping.
type labelPrintRecord struct {
	uid int64
	at  string // the label_printed_at value this print set
	// prev holds, per item, the value from before this print, for items that
	// may still be reverted: an item leaves it once reverted, or once a later
	// print of the same user has set its value again.
	prev  map[int64]sql.NullString
	pages map[int][]int64 // page index -> the items on that page (one job per page)
	all   []int64
}

const labelJobMemory = 2000

func (o *labelJobOwners) add(uid int64, target string, jobs []labelprint.Job) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.addLocked(uid, target, jobs)
}

func (o *labelJobOwners) addLocked(uid int64, target string, jobs []labelprint.Job) {
	if o.owner == nil {
		o.owner = map[string]int64{}
	}
	for _, job := range jobs {
		key := target + "/" + job.ID
		if _, known := o.owner[key]; !known {
			o.order = append(o.order, key)
		}
		o.owner[key] = uid
	}
	for len(o.order) > labelJobMemory {
		delete(o.owner, o.order[0])
		delete(o.prints, o.order[0])
		o.order = o.order[1:]
	}
}

func (o *labelJobOwners) owns(uid int64, target, jobID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	owner, ok := o.owner[target+"/"+jobID]
	return ok && owner == uid
}

// recordLabelPrint is called once the label service has accepted a print: it
// remembers the jobs as the user's and sets "Last printed" on every item of
// the print (a job that later ends unconfirmed counts as printed: it very
// likely did). It returns the stored time, "" when nothing was recorded. A
// repeated request id brings back the same jobs: the print is recorded once.
func (s *Server) recordLabelPrint(uid int64, order *labelOrder, rendering *labelprint.Rendering) string {
	target := order.Target.ID
	o := &s.labelJobs
	o.mu.Lock()
	for _, job := range rendering.Jobs {
		if rec := o.prints[target+"/"+job.ID]; rec != nil && rec.uid == uid {
			o.mu.Unlock()
			return rec.at
		}
	}
	o.addLocked(uid, target, rendering.Jobs)
	o.mu.Unlock()
	if len(rendering.Jobs) == 0 || len(order.Sent) == 0 {
		return ""
	}

	rec := &labelPrintRecord{uid: uid, at: time.Now().UTC().Format(db.LabelPrintedFormat), pages: map[int][]int64{}}
	seen := map[int64]bool{}
	for _, sent := range order.Sent {
		if !seen[sent.ItemID] {
			seen[sent.ItemID] = true
			rec.all = append(rec.all, sent.ItemID)
		}
	}
	for p, page := range rendering.Pages {
		for _, e := range page.Entries {
			if e >= 0 && e < len(order.Sent) {
				rec.pages[p] = append(rec.pages[p], order.Sent[e].ItemID)
			}
		}
	}
	prev, err := s.db.MarkLabelsPrinted(uid, rec.all, rec.at)
	if err != nil {
		log.Printf("labels: last printed not recorded for user %d: %v", uid, err)
		return ""
	}
	rec.prev = prev

	o.mu.Lock()
	if o.prints == nil {
		o.prints = map[string]*labelPrintRecord{}
	}
	// A later print wins: an earlier print of these items that fails from now
	// on must not take this print's value away.
	for _, other := range o.prints {
		if other.uid == uid && other != rec {
			for id := range prev {
				delete(other.prev, id)
			}
		}
	}
	for _, job := range rendering.Jobs {
		if key := target + "/" + job.ID; o.owner[key] == uid {
			o.prints[key] = rec
		}
	}
	o.mu.Unlock()

	for _, job := range rendering.Jobs {
		s.labelJobSeen(uid, target, job)
	}
	return rec.at
}

// labelJobSeen is told every job status Solis learns. When a job has failed,
// the items on its page get back the "Last printed" they had before that
// print, where they still hold the value the print set (a later print or a
// clear is never undone). A job whose page is unknown reverts the whole print.
func (s *Server) labelJobSeen(uid int64, target string, job labelprint.Job) {
	if job.Status != labelprint.JobFailed {
		return
	}
	o := &s.labelJobs
	o.mu.Lock()
	rec := o.prints[target+"/"+job.ID]
	if rec == nil || rec.uid != uid {
		o.mu.Unlock()
		return
	}
	items, ok := rec.pages[job.Page]
	if !ok {
		items = rec.all
	}
	type revert struct {
		id   int64
		prev sql.NullString
	}
	var todo []revert
	for _, id := range items {
		if p, ok := rec.prev[id]; ok {
			todo = append(todo, revert{id, p})
			delete(rec.prev, id)
		}
	}
	at := rec.at
	o.mu.Unlock()
	for _, rv := range todo {
		if _, err := s.db.RevertLabelPrinted(uid, rv.id, rv.prev, at); err != nil {
			log.Printf("labels: last printed of item %d not reverted: %v", rv.id, err)
		}
	}
}
