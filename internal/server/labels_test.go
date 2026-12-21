package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"Solis/internal/config"
	"Solis/internal/db"
	"Solis/internal/labelprint"
	"Solis/internal/labelprint/fakeservice"
)

const labelTestKey = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"

// labelTestServer is webTestServer with one label target ("home") backed by
// a fake label service.
func labelTestServer(t *testing.T, mutate func(*config.LabelTarget)) (*Server, *fakeservice.Service) {
	t.Helper()
	service := fakeservice.New("solis", labelTestKey)
	backend := httptest.NewServer(service)
	t.Cleanup(backend.Close)

	target := config.LabelTarget{Name: "B21 at home", ID: "home", URL: backend.URL, App: "solis", Key: labelTestKey, Default: true, NoteFrom: config.NoteFromPublicNote}
	if mutate != nil {
		mutate(&target)
	}
	s := webTestServer(t, func(c *config.Config) { c.Labels.Targets = []config.LabelTarget{target} })
	s.labels = newLabelTargets(s.cfg.Labels)
	s.labelJobPoll = 5 * time.Millisecond
	return s, service
}

func addLabelItem(t *testing.T, s *Server, item db.Item) *db.Item {
	t.Helper()
	item.Quantity, item.Status = 1, "In Storage"
	item.LocationID = sql.NullInt64{Int64: 1, Valid: true}
	created, err := s.db.CreateItem(1, &item, nil)
	if err != nil {
		t.Fatalf("create item: %v", err)
	}
	s.syncItemShortlink(1, created.ID, 1)
	loaded, err := s.db.GetItem(1, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	return loaded
}

// lastEntries returns the entries of the newest preview or print the fake saw.
func lastEntries(t *testing.T, service *fakeservice.Service) []labelprint.Entry {
	t.Helper()
	calls := service.Calls()
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].Op == "preview" || calls[i].Op == "print" {
			var req labelprint.Request
			if err := json.Unmarshal(calls[i].Body, &req); err != nil {
				t.Fatal(err)
			}
			return req.Entries
		}
	}
	t.Fatal("the label service saw no preview or print")
	return nil
}

// An entry carries the item's name, its QR link exactly as Solis's own QR
// image uses it, and a note chosen by note_from; nothing else, and nothing
// about layout.
func TestLabelEntryForAnItem(t *testing.T) {
	s, _ := labelTestServer(t, nil)
	item := addLabelItem(t, s, db.Item{
		Name: "Nikon  Z8", PublicNote: "Reward if returned", ModelNumber: "N2137",
		Description: "Camera body.\nBought used, shutter count 12k.",
	})
	link, _ := s.db.GetLinkByItemID(1, item.ID)
	target := s.labels[0]
	ctx := context.Background()

	order, err := s.newLabelOrder(ctx, target, []labelItem{{Item: item}}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	want := labelprint.Entry{"name": "Nikon Z8", "qr": "http://localhost:8889/s/" + link.Slug, "note": "Reward if returned"}
	if got := order.Request.Entries[0]; len(got) != len(want) || got["name"] != want["name"] || got["qr"] != want["qr"] || got["note"] != want["note"] {
		t.Errorf("entry = %v, want %v", got, want)
	}
	if order.Request.Copies != 1 || order.Sent[0].LongLink {
		t.Errorf("order: %+v", order)
	}

	for from, wantNote := range map[string]string{
		config.NoteFromModelNumber: "N2137",
		config.NoteFromLocation:    item.LocationName.String,
		config.NoteFromDescription: "Camera body.",
		config.NoteFromNone:        "",
	} {
		target.NoteFrom = from
		order, err := s.newLabelOrder(ctx, target, []labelItem{{Item: item}}, "", 1)
		if err != nil {
			t.Fatal(err)
		}
		if got, sent := order.Request.Entries[0]["note"], order.Sent[0].Note; got != wantNote || sent != wantNote {
			t.Errorf("note_from %s: entry %q, shown %q, want %q", from, got, sent, wantNote)
		}
		if _, present := order.Request.Entries[0]["note"]; present && wantNote == "" {
			t.Errorf("note_from %s: an empty note was sent", from)
		}
	}

	// A note given for this print wins, even an empty one.
	for _, override := range []string{"for the  shelf", ""} {
		order, err := s.newLabelOrder(ctx, target, []labelItem{{Item: item, Note: &override}}, "", 1)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := order.Sent[0].Note, oneLine(override); got != want {
			t.Errorf("override %q: note %q", override, got)
		}
	}
}

// Solis sends only the fields the service lists, names a style only when a
// non-default one was picked, and leaves limits it knows about unbroken.
func TestLabelOrderFollowsTheServiceDescription(t *testing.T) {
	s, service := labelTestServer(t, nil)
	item := addLabelItem(t, s, db.Item{Name: "Drill", PublicNote: "Garage"})
	target := s.labels[0]
	ctx := context.Background()

	service.SetStyles([]labelprint.Style{{ID: "1", Name: "Standard", Default: true, EntriesPerPage: 2}, {ID: "shelf", Name: "Shelf", EntriesPerPage: 1}})
	for ref, want := range map[string]string{"": "", "1": "", "standard": "", "shelf": "shelf", "Shelf": "shelf"} {
		order, err := s.newLabelOrder(ctx, target, []labelItem{{Item: item}}, ref, 1)
		if err != nil {
			t.Fatalf("style %q: %v", ref, err)
		}
		if got, present := order.Request.Entries[0][labelprint.StyleKey]; got != want || present != (want != "") {
			t.Errorf("style %q: entry asks for %q (present %v), want %q", ref, got, present, want)
		}
	}
	if _, err := s.newLabelOrder(ctx, target, []labelItem{{Item: item}}, "fancy", 1); err == nil || !strings.Contains(err.Error(), "shelf") {
		t.Errorf("unknown style: %v, want an error listing the styles", err)
	}
	if _, err := s.newLabelOrder(ctx, target, []labelItem{{Item: item}}, "", 11); err == nil {
		t.Error("11 copies accepted although the service allows 10")
	}
	if _, err := s.newLabelOrder(ctx, target, nil, "", 1); err == nil {
		t.Error("an order without items was accepted")
	}

	// The service stops asking for a note: none is sent.
	service.SetFields([]labelprint.Field{{Name: "name", Kind: "text", Required: true, MaxChars: 40}, {Name: "qr", Kind: "qr", MaxChars: 120}})
	target.client.Forget()
	order, err := s.newLabelOrder(ctx, target, []labelItem{{Item: item}}, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, present := order.Request.Entries[0]["note"]; present || order.Sent[0].Note != "" {
		t.Errorf("note sent although the service has no note field: %v", order.Request.Entries[0])
	}
}

// With Glimmer the QR field carries Glimmer's short link as it is (the label
// service does the compact encoding); when Glimmer is down it carries the
// built-in link and says so.
func TestLabelQRUsesTheGlimmerLink(t *testing.T) {
	s, _ := labelTestServer(t, nil)
	s.cfg.Server.BaseURL = "https://solis.example"
	fake, glimmer := newFakeGlimmer(t)
	s.glimmer = glimmer
	item := addLabelItem(t, s, db.Item{Name: "Passport folder"})
	link, _ := s.db.GetLinkByItemID(1, item.ID)
	ctx := context.Background()

	order, err := s.newLabelOrder(ctx, s.labels[0], []labelItem{{Item: item}}, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := order.Request.Entries[0]["qr"]; got != "https://g.example/ga" || order.Sent[0].LongLink {
		t.Errorf("qr = %q (long %v), want the Glimmer link untouched", got, order.Sent[0].LongLink)
	}

	other := addLabelItem(t, s, db.Item{Name: "Umbrella"})
	otherLink, _ := s.db.GetLinkByItemID(1, other.ID)
	fake.mu.Lock()
	fake.fail = true
	fake.mu.Unlock()
	order, err = s.newLabelOrder(ctx, s.labels[0], []labelItem{{Item: item}, {Item: other}}, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if order.Sent[0].LongLink || order.Sent[0].QR != "https://g.example/ga" {
		t.Errorf("known link: %+v (slug %s)", order.Sent[0], link.Slug)
	}
	if want := "https://solis.example/s/" + otherLink.Slug; !order.Sent[1].LongLink || order.Sent[1].QR != want {
		t.Errorf("fallback: %+v, want %s flagged as long", order.Sent[1], want)
	}
}

func labelMux(s *Server) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin/labels/describe", s.requireAuth(s.labelDeadline(s.handleLabelDescribe)))
	mux.HandleFunc("POST /admin/labels/preview", s.requireAuth(s.requireCSRF(s.labelDeadline(s.handleLabelPreview))))
	mux.HandleFunc("POST /admin/labels/print", s.requireAuth(s.requireCSRF(s.labelDeadline(s.handleLabelPrint))))
	mux.HandleFunc("GET /admin/labels/job", s.requireAuth(s.labelDeadline(s.handleLabelJob)))
	return mux
}

// labelPost sends the dialog's JSON as a signed-in admin with a CSRF token.
func labelPost(t *testing.T, s *Server, mux http.Handler, path string, body any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	token := strings.Repeat("c", 64)
	req.Header.Set("X-CSRF-Token", token)
	req.AddCookie(&http.Cookie{Name: "csrf", Value: token})
	req.AddCookie(sessionCookie(t, s))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return decodeLabelAnswer(t, rec)
}

func decodeLabelAnswer(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("answer is not JSON (%d): %s", rec.Code, rec.Body.String())
	}
	return out
}

func TestLabelRoutes(t *testing.T) {
	s, service := labelTestServer(t, nil)
	item := addLabelItem(t, s, db.Item{Name: "Torque wrench", PublicNote: "Garage, top drawer"})
	second := addLabelItem(t, s, db.Item{Name: "Spirit level"})
	third := addLabelItem(t, s, db.Item{Name: "Tape measure"})
	mux := labelMux(s)
	cookie := sessionCookie(t, s)

	// Admin only, and a POST needs the CSRF token.
	if rec := get(mux, "/admin/labels/describe"); rec.Code != http.StatusSeeOther {
		t.Errorf("guest describe: %d, want a redirect to the login", rec.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/labels/print", strings.NewReader(`{"items":[{"id":1}]}`))
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || len(service.Calls()) != 0 {
		t.Fatalf("print without CSRF token: %d, service calls %d", rec.Code, len(service.Calls()))
	}

	described := decodeLabelAnswer(t, get(mux, "/admin/labels/describe", cookie))
	if described["ok"] != true || described["target"] != "home" || described["note_from"] != "public_note" {
		t.Fatalf("describe: %v", described)
	}
	if printer := described["service"].(map[string]any)["printer"].(map[string]any); printer["online"] != true {
		t.Errorf("printer: %v", printer)
	}
	if strings.Contains(get(mux, "/admin/labels/describe", cookie).Body.String(), labelTestKey) {
		t.Error("the describe answer contains the key")
	}

	// One item: the default note comes back so the dialog can show it.
	preview := labelPost(t, s, mux, "/admin/labels/preview", map[string]any{"items": []map[string]any{{"id": item.ID}}})
	if preview["ok"] != true {
		t.Fatalf("preview: %v", preview)
	}
	entry := preview["entries"].([]any)[0].(map[string]any)
	if entry["name"] != "Torque wrench" || entry["note"] != "Garage, top drawer" || !strings.Contains(entry["qr"].(string), "/s/") {
		t.Errorf("entries: %v", entry)
	}
	page := preview["pages"].([]any)[0].(map[string]any)
	if png, _ := page["png"].(string); len(png) < 100 {
		t.Errorf("page has no image: %v", page)
	}
	if _, has := preview["jobs"]; has {
		t.Error("a preview must not report jobs")
	}

	// A note that is too long is not trimmed here: the service's warning comes back.
	long := strings.Repeat("long note ", 8)
	preview = labelPost(t, s, mux, "/admin/labels/preview", map[string]any{"items": []map[string]any{{"id": item.ID, "note": long}}})
	if warnings := preview["warnings"].([]any); len(warnings) != 1 || warnings[0].(map[string]any)["code"] != "truncated" {
		t.Errorf("warnings: %v", preview["warnings"])
	}

	// Several items: three labels on two pages, then two jobs to follow.
	batch := map[string]any{"target": "home", "copies": 2, "request_id": "press-1", "items": []map[string]any{{"id": item.ID}, {"id": second.ID}, {"id": third.ID}}}
	printed := labelPost(t, s, mux, "/admin/labels/print", batch)
	if printed["ok"] != true || len(printed["pages"].([]any)) != 2 || len(printed["jobs"].([]any)) != 2 {
		t.Fatalf("print: %v", printed)
	}
	if entries := lastEntries(t, service); len(entries) != 3 || entries[2]["name"] != "Tape measure" {
		t.Errorf("service got %v", entries)
	}
	jobID := printed["jobs"].([]any)[0].(map[string]any)["id"].(string)
	// The same press again (its answer was lost, say) prints nothing more.
	if again := labelPost(t, s, mux, "/admin/labels/print", batch); again["jobs"].([]any)[0].(map[string]any)["id"] != jobID {
		t.Errorf("a repeated request id made new jobs: %v", again["jobs"])
	}
	var status string
	for i := 0; i < 3 && status != labelprint.JobDone; i++ {
		answer := decodeLabelAnswer(t, get(mux, "/admin/labels/job?target=home&id="+jobID, cookie))
		status, _ = answer["job"].(map[string]any)["status"].(string)
	}
	if status != labelprint.JobDone {
		t.Errorf("job ended as %q", status)
	}

	// Bad requests are the caller's fault and say so.
	for name, body := range map[string]any{
		"unknown item":   map[string]any{"items": []map[string]any{{"id": 9999}}},
		"no items":       map[string]any{"items": []map[string]any{}},
		"unknown target": map[string]any{"target": "office", "items": []map[string]any{{"id": item.ID}}},
	} {
		if answer := labelPost(t, s, mux, "/admin/labels/preview", body); answer["ok"] != false || answer["error"].(map[string]any)["kind"] != "invalid" {
			t.Errorf("%s: %v", name, answer)
		}
	}
}

// The three ways a print can be impossible are told apart, because the
// person at the screen has to do something different for each.
func TestLabelFailuresAreDistinct(t *testing.T) {
	kindOf := func(answer map[string]any) string {
		if answer["ok"] != false {
			t.Fatalf("expected a failure, got %v", answer)
		}
		return answer["error"].(map[string]any)["kind"].(string)
	}

	s, service := labelTestServer(t, nil)
	item := addLabelItem(t, s, db.Item{Name: "Torque wrench"})
	mux := labelMux(s)
	order := map[string]any{"items": []map[string]any{{"id": item.ID}}}

	// Printer offline: the preview still works, the print does not.
	service.SetOnline(false)
	if answer := labelPost(t, s, mux, "/admin/labels/preview", order); answer["ok"] != true {
		t.Errorf("preview while offline: %v", answer)
	}
	if kind := kindOf(labelPost(t, s, mux, "/admin/labels/print", order)); kind != "offline" {
		t.Errorf("print while offline: kind %q", kind)
	}
	service.SetOnline(true)

	// The service refuses for a reason of its own: its words are passed on.
	service.SetFields([]labelprint.Field{{Name: "name", Kind: "text", Required: true}, {Name: "note", Kind: "text", Required: true}})
	s.labels[0].client.Forget()
	answer := labelPost(t, s, mux, "/admin/labels/preview", order)
	if failure := answer["error"].(map[string]any); kindOf(answer) != "refused" || failure["code"] != "missing_field" || failure["message"] == "" {
		t.Errorf("missing field: %v", answer)
	}

	// Wrong key.
	s, _ = labelTestServer(t, func(target *config.LabelTarget) { target.Key = "ICEiIyQlJicoKSorLC0uLzAxMjM0NTY3ODk6Ozw9Pj8" })
	item = addLabelItem(t, s, db.Item{Name: "Torque wrench"})
	order = map[string]any{"items": []map[string]any{{"id": item.ID}}}
	if kind := kindOf(labelPost(t, s, labelMux(s), "/admin/labels/preview", order)); kind != "unauthorized" {
		t.Errorf("wrong key: kind %q", kind)
	}
	described := decodeLabelAnswer(t, get(labelMux(s), "/admin/labels/describe", sessionCookie(t, s)))
	if kindOf(described) != "unauthorized" || len(described["targets"].([]any)) != 1 {
		t.Errorf("describe with a wrong key should still list the targets: %v", described)
	}

	// Nothing answers at the address.
	s, _ = labelTestServer(t, func(target *config.LabelTarget) { target.URL = "http://127.0.0.1:1" })
	item = addLabelItem(t, s, db.Item{Name: "Torque wrench"})
	order = map[string]any{"items": []map[string]any{{"id": item.ID}}}
	if kind := kindOf(labelPost(t, s, labelMux(s), "/admin/labels/print", order)); kind != "unreachable" {
		t.Errorf("closed port: kind %q", kind)
	}
}

// The print dialog comes with the Labels page when a label service is
// configured, with its strings (all translated) and labels.js. Without a
// service the page has no dialog and no printer button, but labels.js still
// loads, so the print event can say that printing is off.
func TestLabelControlsInPages(t *testing.T) {
	i18nBlock := regexp.MustCompile(`(?s)<script type="application/json" data-i18n>(.*?)</script>`)

	s, _ := labelTestServer(t, nil)
	addItem(t, s, "Blue umbrella")
	cookie := sessionCookie(t, s)
	mux := s.routes()

	body := get(mux, "/admin/print", cookie).Body.String()
	for _, want := range []string{`id="label-dialog"`, "data-label-batch", "data-label-item", "js/labels.js", "css/labels.css", "Blue umbrella"} {
		if !strings.Contains(body, want) {
			t.Errorf("Labels page lacks %q", want)
		}
	}
	texts := map[string]string{}
	for _, m := range i18nBlock.FindAllStringSubmatch(body, -1) {
		var block map[string]string
		if err := json.Unmarshal([]byte(m[1]), &block); err != nil {
			t.Fatalf("an i18n block is not JSON: %v", err)
		}
		for k, v := range block {
			texts[k] = v
		}
	}
	for _, key := range []string{"labels.job.unconfirmed", "labels.looked", "labels.state.unconfirmed", "labels.off", "print.selected"} {
		if texts[key] == "" || texts[key] == key {
			t.Errorf("string %q is missing from the page", key)
		}
	}
	for key, value := range texts {
		if strings.HasPrefix(value, "labels.") || strings.HasPrefix(value, "print.") {
			t.Errorf("text %q has no translation", key)
		}
	}
	if strings.Contains(body, "style=") || strings.Contains(body, "onclick") {
		t.Error("inline style or handler on the Labels page")
	}

	plain := webTestServer(t, nil)
	addItem(t, plain, "Blue umbrella")
	body = get(plain.routes(), "/admin/print", sessionCookie(t, plain)).Body.String()
	if strings.Contains(body, `id="label-dialog"`) || strings.Contains(body, "data-label-batch") {
		t.Error("label printer controls shown although no label service is configured")
	}
	if !strings.Contains(body, "js/labels.js") || !strings.Contains(body, "No label printer is set up") || !strings.Contains(body, "data-label-sheet") {
		t.Error("without a service: no labels.js (for the toast), no note or no sheet button")
	}
}

// The Labels page filters on the server too (no JS): name, a location with
// everything under it, and a tag.
func TestLabelsPageFilters(t *testing.T) {
	e := newIsoEnv(t)
	shelfItem, err := e.s.db.CreateItem(1, &db.Item{Name: "Zebra level", Quantity: 1, Status: "In Use",
		LocationID: sql.NullInt64{Int64: e.aShelf, Valid: true}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.s.syncItemShortlink(1, shelfItem.ID, e.aShelf)

	rows := func(query string) string {
		t.Helper()
		rec := e.get(e.aCookie, "/admin/print"+query)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", query, rec.Code)
		}
		var names []string
		for _, m := range regexp.MustCompile(`data-label-row data-name="([^"]*)"`).FindAllStringSubmatch(rec.Body.String(), -1) {
			names = append(names, m[1])
		}
		return strings.Join(names, ",")
	}
	if got := rows("?q=SOCKET"); got != "zebra socket set" {
		t.Errorf("q=SOCKET: %q", got)
	}
	if got := rows(fmt.Sprintf("?location=%d", e.aGarage)); !strings.Contains(got, "zebra level") || !strings.Contains(got, "zebra wrench") {
		t.Errorf("garage and what is under it: %q", got)
	}
	if got := rows(fmt.Sprintf("?location=%d", e.aShelf)); got != "zebra level" {
		t.Errorf("shelf: %q", got)
	}
	if got := rows(fmt.Sprintf("?tag=%d", e.aTag)); got != "zebra wrench" {
		t.Errorf("tag: %q", got)
	}
	if body := e.get(e.aCookie, "/admin/print?q=nothing-matches").Body.String(); !strings.Contains(body, "No items match these filters.") {
		t.Error("no empty state for filters that match nothing")
	}
}

// The printable sheet prints the ticked items (or every listed one); an item
// without a link yet gets one, so every label has a code.
func TestLabelsSheet(t *testing.T) {
	e := newIsoEnv(t)
	bare, err := e.s.db.CreateItem(1, &db.Item{Name: "Zebra tape", Quantity: 1, Status: "In Use",
		LocationID: sql.NullInt64{Int64: e.aGarage, Valid: true}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.db.GetLinkByItemID(1, bare.ID); err == nil {
		t.Fatal("the test item already has a link")
	}

	body := e.get(e.aCookie, fmt.Sprintf("/admin/print?view=sheet&id=%d&id=%d", bare.ID, e.aItem)).Body.String()
	link, err := e.s.db.GetLinkByItemID(1, bare.ID)
	if err != nil {
		t.Fatal("the sheet did not give the item a link")
	}
	for _, want := range []string{"Zebra tape", "Zebra wrench", "/admin/qr/" + link.Slug, "/admin/qr/" + e.aSlug, "2 labels", "data-print-page"} {
		if !strings.Contains(body, want) {
			t.Errorf("sheet lacks %q", want)
		}
	}
	if strings.Contains(body, "Zebra socket set") {
		t.Error("the sheet prints an item that was not ticked")
	}
	// No ids: the whole filtered list.
	body = e.get(e.aCookie, "/admin/print?view=sheet&q=socket").Body.String()
	if !strings.Contains(body, "Zebra socket set") || strings.Contains(body, "Zebra wrench") || !strings.Contains(body, `href="/admin/print?q=socket"`) {
		t.Errorf("sheet of the filtered list is wrong, or Back to labels loses the filter: socket %v wrench %v back %v",
			strings.Contains(body, "Zebra socket set"), strings.Contains(body, "Zebra wrench"), strings.Contains(body, `href="/admin/print?q=socket"`))
	}
	// Another user's ids print nothing of A's.
	body = e.get(e.bCookie, fmt.Sprintf("/admin/print?view=sheet&id=%d", e.aItem)).Body.String()
	if strings.Contains(body, "Zebra") {
		t.Error("B's sheet shows A's item")
	}
}

// base.html renders the print dialog once on every signed-in page (and loads
// labels.js and labels.css once); no page includes it again, and guests never
// get it.
func TestLabelDialogOncePerPage(t *testing.T) {
	s, _ := labelTestServer(t, nil)
	id, _ := addItem(t, s, "Blue umbrella")
	item, _ := s.db.GetItem(1, id)
	cookie := sessionCookie(t, s)
	mux := s.routes()
	page := s.itemPageURL(1, item)
	loc := strings.Split(page, "/")[1]
	for _, p := range []string{"/admin", "/admin/items", "/admin/items/new", "/admin/locations", "/admin/tags", "/admin/shortener", "/admin/print", "/admin/found", page, "/" + loc, "/no-such/page/x"} {
		body := get(mux, p, cookie).Body.String()
		for _, one := range []string{`id="label-dialog"`, `js/labels.js`, `css/labels.css`} {
			if n := strings.Count(body, one); n != 1 {
				t.Errorf("%s: %s appears %d times, want once", p, one, n)
			}
		}
	}
	slug := strings.Split(page, "/")[2]
	for _, p := range []string{"/s/" + slug, "/admin/login", "/no-such/page/x"} {
		if body := get(mux, p).Body.String(); strings.Contains(body, `id="label-dialog"`) || strings.Contains(body, "js/labels.js") {
			t.Errorf("guest page %s carries the print dialog", p)
		}
	}
}

// A guest on a location's page (public_locations on) gets the public page:
// its name and description on the guest layout, nothing kept there.
func TestGuestLocationPage(t *testing.T) {
	s := webTestServer(t, func(c *config.Config) { c.Server.PublicLocations = true })
	loc, err := s.db.CreateLocation(1, "Hall closet", "By the front door", sql.NullInt64{}, "")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.db.CreateItem(1, &db.Item{Name: "Secret umbrella", Quantity: 1, Status: "In Use", LocationID: sql.NullInt64{Int64: loc.ID, Valid: true}}, nil)
	rec := get(s.routes(), "/"+loc.Slug)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `class="place-public"`) || !strings.Contains(body, "Hall closet") || !strings.Contains(body, "By the front door") {
		t.Fatalf("guest location page: %d %.300s", rec.Code, body)
	}
	for _, leak := range []string{"Secret umbrella", "data-drop-location", "loc-dialog", `class="sidebar"`} {
		if strings.Contains(body, leak) {
			t.Errorf("guest location page shows %q", leak)
		}
	}
}
