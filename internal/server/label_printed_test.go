package server

import (
	"database/sql"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"Solis/internal/db"
	"Solis/internal/labelprint"
)

// printedAt is an item's stored "Last printed" ("" for NULL).
func printedAt(t *testing.T, s *Server, id int64) string {
	t.Helper()
	item, err := s.db.GetItem(1, id)
	if err != nil {
		t.Fatal(err)
	}
	if !item.LabelPrintedAt.Valid {
		return ""
	}
	return item.LabelPrintedAt.String
}

// pollJob looks at a job until the fake has ended it (it ends on the second look).
func pollJob(t *testing.T, s *Server, mux http.Handler, cookie *http.Cookie, jobID string) string {
	t.Helper()
	var status string
	for i := 0; i < 4; i++ {
		answer := decodeLabelAnswer(t, get(mux, "/admin/labels/job?target=home&id="+jobID, cookie))
		job, _ := answer["job"].(map[string]any)
		status, _ = job["status"].(string)
		if (labelprint.Job{Status: status}).Finished() {
			break
		}
	}
	return status
}

func jobIDs(t *testing.T, answer map[string]any) []string {
	t.Helper()
	if answer["ok"] != true {
		t.Fatalf("print: %v", answer)
	}
	var ids []string
	for _, j := range answer["jobs"].([]any) {
		ids = append(ids, j.(map[string]any)["id"].(string))
	}
	return ids
}

func printBody(ids ...int64) map[string]any {
	var items []map[string]any
	for _, id := range ids {
		items = append(items, map[string]any{"id": id})
	}
	return map[string]any{"items": items}
}

// A print from the dialog sets "Last printed" on every item in it; an
// unconfirmed job counts as printed; a failed one gives the items on its page
// their old value back, unless a later print or a clear has changed it since.
func TestLastPrintedFromTheDialog(t *testing.T) {
	s, service := labelTestServer(t, nil)
	mux := labelMux(s)
	cookie := sessionCookie(t, s)
	wrench := addLabelItem(t, s, db.Item{Name: "Torque wrench"})
	level := addLabelItem(t, s, db.Item{Name: "Spirit level"})
	tape := addLabelItem(t, s, db.Item{Name: "Tape measure"})
	if printedAt(t, s, wrench.ID) != "" {
		t.Fatal("a new item has a last printed value")
	}

	// Done: both items get the time the answer reports.
	answer := labelPost(t, s, mux, "/admin/labels/print", printBody(wrench.ID, level.ID))
	stamp, _ := answer["printed_at"].(string)
	if stamp == "" || printedAt(t, s, wrench.ID) != stamp || printedAt(t, s, level.ID) != stamp {
		t.Fatalf("after a print: answer %q, wrench %q, level %q", stamp, printedAt(t, s, wrench.ID), printedAt(t, s, level.ID))
	}
	if printedAt(t, s, tape.ID) != "" {
		t.Error("an item that was not printed got a value")
	}
	if status := pollJob(t, s, mux, cookie, jobIDs(t, answer)[0]); status != labelprint.JobDone || printedAt(t, s, wrench.ID) != stamp {
		t.Errorf("done job: %q, value %q", status, printedAt(t, s, wrench.ID))
	}

	// Unconfirmed: very likely printed, so the value stays.
	service.SetFinalStatus(labelprint.JobUnconfirmed)
	answer = labelPost(t, s, mux, "/admin/labels/print", printBody(tape.ID))
	if status := pollJob(t, s, mux, cookie, jobIDs(t, answer)[0]); status != labelprint.JobUnconfirmed || printedAt(t, s, tape.ID) == "" {
		t.Errorf("unconfirmed job: %q, value %q", status, printedAt(t, s, tape.ID))
	}

	// Failed: the old value comes back (here: a value from long ago).
	old := "2025-01-02 03:04:05"
	if _, err := s.db.MarkLabelsPrinted(1, []int64{wrench.ID}, old); err != nil {
		t.Fatal(err)
	}
	service.SetFinalStatus(labelprint.JobFailed)
	answer = labelPost(t, s, mux, "/admin/labels/print", printBody(wrench.ID))
	if printedAt(t, s, wrench.ID) == old {
		t.Fatal("the print did not record")
	}
	if status := pollJob(t, s, mux, cookie, jobIDs(t, answer)[0]); status != labelprint.JobFailed || printedAt(t, s, wrench.ID) != old {
		t.Errorf("failed job: %q, value %q, want %q back", status, printedAt(t, s, wrench.ID), old)
	}

	// Failed after a later print of the same item: the later print stays.
	if _, err := s.db.MarkLabelsPrinted(1, []int64{level.ID}, old); err != nil {
		t.Fatal(err)
	}
	first := jobIDs(t, labelPost(t, s, mux, "/admin/labels/print", printBody(level.ID)))
	service.SetFinalStatus(labelprint.JobDone)
	later := labelPost(t, s, mux, "/admin/labels/print", printBody(level.ID))
	laterStamp := later["printed_at"].(string)
	service.SetFinalStatus(labelprint.JobFailed)
	if status := pollJob(t, s, mux, cookie, first[0]); status != labelprint.JobFailed || printedAt(t, s, level.ID) != laterStamp {
		t.Errorf("earlier print failed after a later one: %q, value %q, want %q", status, printedAt(t, s, level.ID), laterStamp)
	}

	// Failed after a clear: the clear stays.
	pending := jobIDs(t, labelPost(t, s, mux, "/admin/labels/print", printBody(tape.ID)))
	if n, err := s.db.ClearLabelPrinted(1, []int64{tape.ID}); err != nil || n != 1 {
		t.Fatalf("clear: %d, %v", n, err)
	}
	if status := pollJob(t, s, mux, cookie, pending[0]); status != labelprint.JobFailed || printedAt(t, s, tape.ID) != "" {
		t.Errorf("print failed after a clear: %q, value %q", status, printedAt(t, s, tape.ID))
	}

	// One job per page: a failed page reverts only the items on it.
	for _, id := range []int64{wrench.ID, level.ID, tape.ID} {
		if _, err := s.db.MarkLabelsPrinted(1, []int64{id}, old); err != nil {
			t.Fatal(err)
		}
	}
	answer = labelPost(t, s, mux, "/admin/labels/print", printBody(wrench.ID, level.ID, tape.ID)) // pages: [wrench, level], [tape]
	stamp = answer["printed_at"].(string)
	jobs := jobIDs(t, answer)
	if len(jobs) != 2 {
		t.Fatalf("want two pages, got %d jobs", len(jobs))
	}
	pollJob(t, s, mux, cookie, jobs[1])
	if printedAt(t, s, wrench.ID) != stamp || printedAt(t, s, level.ID) != stamp || printedAt(t, s, tape.ID) != old {
		t.Errorf("page 2 failed: wrench %q, level %q, tape %q", printedAt(t, s, wrench.ID), printedAt(t, s, level.ID), printedAt(t, s, tape.ID))
	}

	// The same press again (same request id) records nothing new.
	service.SetFinalStatus(labelprint.JobDone)
	press := map[string]any{"request_id": "press-7", "items": []map[string]any{{"id": wrench.ID}}}
	firstAnswer := labelPost(t, s, mux, "/admin/labels/print", press)
	if _, err := s.db.MarkLabelsPrinted(1, []int64{wrench.ID}, old); err != nil {
		t.Fatal(err)
	}
	if again := labelPost(t, s, mux, "/admin/labels/print", press); again["printed_at"] != firstAnswer["printed_at"] || printedAt(t, s, wrench.ID) != old {
		t.Errorf("a repeated request id recorded again: %v, value %q", again["printed_at"], printedAt(t, s, wrench.ID))
	}
}

// The MCP print records the same way, and get_item / list_items report it.
func TestLastPrintedOverMCP(t *testing.T) {
	srv, service := labelTestServer(t, nil)
	wrench := addLabelItem(t, srv, db.Item{Name: "Torque wrench"})
	level := addLabelItem(t, srv, db.Item{Name: "Spirit level"})

	if got := mustCall(t, srv, "get_item", map[string]any{"id": wrench.ID}); got["label_printed_at"] != nil {
		t.Errorf("never printed, yet get_item says %v", got["label_printed_at"])
	}
	result := mustCall(t, srv, "print_item_label", map[string]any{"id": wrench.ID})
	stamp, _ := result["label_printed_at"].(string)
	if stamp == "" {
		t.Fatalf("print result has no label_printed_at: %v", result)
	}
	if got := mustCall(t, srv, "get_item", map[string]any{"id": wrench.ID}); got["label_printed_at"] != stamp {
		t.Errorf("get_item: %v, want %q", got["label_printed_at"], stamp)
	}
	listed := mustCall(t, srv, "list_items", map[string]any{})
	found := false
	for _, raw := range listed["items"].([]any) {
		it := raw.(map[string]any)
		if it["id"] == float64(wrench.ID) && it["label_printed_at"] == stamp {
			found = true
		}
		if it["id"] == float64(level.ID) && it["label_printed_at"] != nil {
			t.Errorf("list_items: never printed item has %v", it["label_printed_at"])
		}
	}
	if !found {
		t.Errorf("list_items does not report the wrench's label_printed_at: %v", listed)
	}

	service.SetFinalStatus(labelprint.JobUnconfirmed)
	mustCall(t, srv, "print_item_label", map[string]any{"id": level.ID})
	if printedAt(t, srv, level.ID) == "" {
		t.Error("an unconfirmed MCP print was not recorded")
	}

	old := "2025-01-02 03:04:05"
	if _, err := srv.db.MarkLabelsPrinted(1, []int64{wrench.ID}, old); err != nil {
		t.Fatal(err)
	}
	service.SetFinalStatus(labelprint.JobFailed)
	result = mustCall(t, srv, "print_item_label", map[string]any{"id": wrench.ID})
	if _, has := result["label_printed_at"]; has || printedAt(t, srv, wrench.ID) != old {
		t.Errorf("failed MCP print: result %v, value %q, want %q", result["label_printed_at"], printedAt(t, srv, wrench.ID), old)
	}
}

// The Labels page shows the value on every row, filters on it, and keeps the
// filter in its links; the item page shows it with a Clear form.
func TestLastPrintedOnPages(t *testing.T) {
	e := newIsoEnv(t)
	if _, err := e.s.db.MarkLabelsPrinted(1, []int64{e.aItem}, "2026-12-01 10:00:00"); err != nil {
		t.Fatal(err)
	}
	body := e.get(e.aCookie, "/admin/print").Body.String()
	for _, want := range []string{"Last printed", "Never", `datetime="2026-12-01T10:00:00Z"`, `name="unprinted"`, "Not printed yet", "data-label-clear-printed"} {
		if !strings.Contains(body, want) {
			t.Errorf("Labels page lacks %q", want)
		}
	}
	rowNames := func(query string) []string {
		var names []string
		for _, m := range regexp.MustCompile(`data-label-row data-name="([^"]*)"`).FindAllStringSubmatch(e.get(e.aCookie, "/admin/print"+query).Body.String(), -1) {
			names = append(names, m[1])
		}
		return names
	}
	all, unprinted := rowNames(""), rowNames("?unprinted=1")
	if len(unprinted) != len(all)-1 {
		t.Errorf("unprinted=1: %d rows of %d, want one fewer", len(unprinted), len(all))
	}
	for _, n := range unprinted {
		if n == "zebra wrench" {
			t.Error("unprinted=1 lists the printed item")
		}
	}
	if b := e.get(e.aCookie, "/admin/print?unprinted=1").Body.String(); !regexp.MustCompile(`name="unprinted" value="1" data-labels-filter checked`).MatchString(b) {
		t.Error("the filter box is not ticked with unprinted=1")
	}
	if b := e.get(e.aCookie, "/admin/print?unprinted=1&view=sheet").Body.String(); !strings.Contains(b, `href="/admin/print?unprinted=1"`) {
		t.Error("Back to labels loses unprinted=1")
	}

	itemURL := e.s.itemURLFor(1, e.aItem)
	page := e.get(e.aCookie, itemURL).Body.String()
	for _, want := range []string{"Last printed", `datetime="2026-12-01T10:00:00Z"`, `action="/admin/items/label-printed/clear"`, `name="next" value="` + itemURL + `"`} {
		if !strings.Contains(page, want) {
			t.Errorf("item page lacks %q", want)
		}
	}

	// Clear from the item page: back to it with a toast, value gone, "Never" shown.
	rec := e.postForm(e.aCookie, "/admin/items/label-printed/clear", url.Values{"id": {id(e.aItem)}, "next": {itemURL}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != itemURL || !strings.Contains(flashOf(rec), "toast.item.label_printed_cleared_one") {
		t.Errorf("clear: %d to %q, flash %q", rec.Code, rec.Header().Get("Location"), flashOf(rec))
	}
	if item, _ := e.s.db.GetItem(1, e.aItem); item.LabelPrintedAt.Valid {
		t.Error("clear left the value")
	}
	page = e.get(e.aCookie, itemURL).Body.String()
	if !strings.Contains(page, "Never") || strings.Contains(page, `action="/admin/items/label-printed/clear"`) {
		t.Error("item page after a clear: want Never and no Clear")
	}

	// Several at once; nothing to clear; a next that leaves the site is ignored.
	if _, err := e.s.db.MarkLabelsPrinted(1, []int64{e.aItem, e.aItem2}, "2026-12-01 10:00:00"); err != nil {
		t.Fatal(err)
	}
	rec = e.postForm(e.aCookie, "/admin/items/label-printed/clear", url.Values{"id": {id(e.aItem), id(e.aItem2)}, "next": {"//evil.example/"}})
	if rec.Header().Get("Location") != "/admin/print" || !strings.Contains(flashOf(rec), "toast.item.label_printed_cleared") {
		t.Errorf("clear two: to %q, flash %q", rec.Header().Get("Location"), flashOf(rec))
	}
	rec = e.postForm(e.aCookie, "/admin/items/label-printed/clear", url.Values{"id": {id(e.aItem)}})
	if !strings.Contains(flashOf(rec), "toast.item.label_printed_none") {
		t.Errorf("clear nothing: flash %q", flashOf(rec))
	}
}

// Storage: the value survives a round trip and a revert only touches a row
// that still holds the print's value.
func TestLabelPrintedStorage(t *testing.T) {
	s, _ := labelTestServer(t, nil)
	it := addLabelItem(t, s, db.Item{Name: "Drill"})
	prev, err := s.db.MarkLabelsPrinted(1, []int64{it.ID, 99999}, "2026-12-03 01:02:03")
	if err != nil || len(prev) != 1 || prev[it.ID].Valid {
		t.Fatalf("mark: %v, %v", prev, err)
	}
	if changed, _ := s.db.RevertLabelPrinted(1, it.ID, sql.NullString{}, "2026-12-03 09:09:09"); changed {
		t.Error("revert with another print's value changed the row")
	}
	if changed, _ := s.db.RevertLabelPrinted(1, it.ID, sql.NullString{}, "2026-12-03 01:02:03"); !changed || printedAt(t, s, it.ID) != "" {
		t.Error("revert did not put NULL back")
	}
	if got := db.LabelPrintedTime(sql.NullString{String: "2026-12-03 01:02:03", Valid: true}); got.IsZero() || got.Hour() != 1 {
		t.Errorf("parse: %v", got)
	}
}
