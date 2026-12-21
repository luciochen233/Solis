package server

import (
	"bytes"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"Solis/internal/db"
)

const itemTestCSRF = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// itemRequest sends a request signed in as the owner, with a valid CSRF token.
func itemRequest(mux http.Handler, cookie *http.Cookie, method, path string, form url.Values, accept string) *httptest.ResponseRecorder {
	var body bytes.Buffer
	if form != nil {
		form.Set("csrf_token", itemTestCSRF)
		body.WriteString(form.Encode())
	}
	req := httptest.NewRequest(method, path, &body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	req.Header.Set("X-CSRF-Token", itemTestCSRF)
	req.AddCookie(&http.Cookie{Name: "csrf", Value: itemTestCSRF})
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestItemPageOwnerView(t *testing.T) {
	s, mux, cookie, boxSlug, slug := renderEnv(t, "en")
	item, _ := s.db.GetItem(1, 1)
	item.Description = "First line\n\nSecond paragraph"
	item.SerialNumber = "SN-12345"
	item.PublicNote = "Reward if returned"
	item.CustomFields = `{"converted_purchase_price":"16000 CNY","part_no":"AB12"}`
	item.PurchasePrice = sql.NullFloat64{Float64: 2272, Valid: true}
	item.PurchaseDate = sql.NullString{String: "2025-12-01", Valid: true}
	item.WarrantyMonths = sql.NullInt64{Int64: 24, Valid: true}
	item.ReceiptPath = "receipt.pdf"
	var tagIDs []int64
	for _, tg := range item.Tags {
		tagIDs = append(tagIDs, tg.ID)
	}
	if err := s.db.UpdateItem(1, item, tagIDs); err != nil {
		t.Fatal(err)
	}

	rec := itemRequest(mux, cookie, "GET", "/"+boxSlug+"/"+slug, nil, "")
	if rec.Code != 200 {
		t.Fatalf("item page: %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<title>Tripod · Solis</title>",
		`action="/admin/items/status/1"`,
		`data-item-move="1"`,
		`data-note="Reward if returned"`,                // the label note is the printer's (public note), not the description
		`href="/` + boxSlug + `/` + slug + `?as=guest"`, // view as finder
		"Converted purchase price",
		"$2,272.00",
		"Open receipt (PDF)",
		`id="found-reports"`,
		`href="/admin/items?tag=`,
		"Attic box",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("item page lacks %q", want)
		}
	}
	if strings.Contains(body, `data-note="First line`) {
		t.Error("the screen label's note is the description, not what the printer prints")
	}
	for _, bad := range inlineCode(body) {
		t.Errorf("inline code on the item page: %s", bad)
	}
	if strings.Contains(body, `aria-current="true" disabled`) == false {
		t.Error("the current status is not marked in the status menu")
	}
}

func TestItemPageLifecycle(t *testing.T) {
	s, mux, cookie, boxSlug, slug := renderEnv(t, "en")
	page := "/" + boxSlug + "/" + slug

	_ = s.db.ArchiveItem(1, 1)
	body := itemRequest(mux, cookie, "GET", page, nil, "").Body.String()
	if !strings.Contains(body, "/admin/items/restore/1") || !strings.Contains(body, `data-item-move="1"`) {
		t.Error("an archived item has no Restore, or lost its actions")
	}

	_ = s.db.SoftRemoveItem(1, 1)
	body = itemRequest(mux, cookie, "GET", page, nil, "").Body.String()
	if strings.Contains(body, `data-item-move=`) || strings.Contains(body, "/admin/items/status/1") || strings.Contains(body, "data-print-items") {
		t.Error("a removed item still offers move, status or print")
	}
	if !strings.Contains(body, "/admin/items/permanent-delete/1") || !strings.Contains(body, "data-confirm=") {
		t.Error("a removed item has no two-step Delete forever")
	}

	_ = s.db.RestoreItem(1, 1)
	body = itemRequest(mux, cookie, "GET", page, nil, "").Body.String()
	if strings.Contains(body, "/admin/items/permanent-delete/1") {
		t.Error("Delete forever is offered for an item that is not removed")
	}
}

func TestItemStatusRoute(t *testing.T) {
	s, mux, cookie, boxSlug, slug := renderEnv(t, "en")
	rec := itemRequest(mux, cookie, "POST", "/admin/items/status/1", url.Values{"status": {"Lost"}}, "")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/"+boxSlug+"/"+slug {
		t.Fatalf("status: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if got := flashOf(rec); !strings.Contains(got, "toast.item.status_set") {
		t.Errorf("status toast: %q", got)
	}
	if item, _ := s.db.GetItem(1, 1); item.Status != "Lost" {
		t.Errorf("status not stored: %q", item.Status)
	}
	// Lost with no note for finders: the page says what a finder sees.
	if body := itemRequest(mux, cookie, "GET", "/"+boxSlug+"/"+slug, nil, "").Body.String(); !strings.Contains(body, "#public_note") || !strings.Contains(body, "Marked lost") {
		t.Error("no hint to add a note for finders on a lost item")
	}

	rec = itemRequest(mux, cookie, "POST", "/admin/items/status/1", url.Values{"status": {"In Storage"}}, "application/json")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"from":"Lost"`) || !strings.Contains(rec.Body.String(), `"url":"/`+boxSlug+`/`+slug+`"`) {
		t.Errorf("status as JSON: %d %s", rec.Code, rec.Body.String())
	}
	for _, bad := range []string{"Gone", "in use", ""} {
		if rec := itemRequest(mux, cookie, "POST", "/admin/items/status/1", url.Values{"status": {bad}}, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("status %q: %d, want 400", bad, rec.Code)
		}
	}
	if item, _ := s.db.GetItem(1, 1); item.Status != "In Storage" {
		t.Errorf("a refused status changed the item: %q", item.Status)
	}
	_ = s.db.SoftRemoveItem(1, 1)
	if rec := itemRequest(mux, cookie, "POST", "/admin/items/status/1", url.Values{"status": {"In Use"}}, ""); rec.Code != http.StatusNotFound {
		t.Errorf("status of a removed item: %d, want 404", rec.Code)
	}
	if rec := itemRequest(mux, cookie, "POST", "/admin/items/status/99999", url.Values{"status": {"In Use"}}, ""); rec.Code != http.StatusNotFound {
		t.Errorf("status of a missing item: %d, want 404", rec.Code)
	}
}

func TestItemMoveFromItemPage(t *testing.T) {
	s, mux, cookie, _, slug := renderEnv(t, "en")
	shelf, _ := s.db.CreateLocation(1, "Shelf", "", sql.NullInt64{}, "")
	rec := itemRequest(mux, cookie, "POST", "/admin/items/move", url.Values{"item_id": {"1"}, "location_id": {id(shelf.ID)}, "next": {"item"}}, "")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/"+shelf.Slug+"/"+slug {
		t.Fatalf("move next=item: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = itemRequest(mux, cookie, "POST", "/admin/items/move", url.Values{"item_id": {"1"}, "location_id": {"1"}}, "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"url":"/`) {
		t.Errorf("move as JSON: %d %s", rec.Code, rec.Body.String())
	}
	// A removed target is refused like a missing one, and nothing leaks.
	_ = s.db.SoftRemoveLocation(1, shelf.ID)
	rec = itemRequest(mux, cookie, "POST", "/admin/items/move", url.Values{"item_id": {"1"}, "location_id": {id(shelf.ID)}}, "")
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "sql") {
		t.Errorf("move into a removed location: %d %s", rec.Code, rec.Body.String())
	}
}

func TestItemViewAsFinder(t *testing.T) {
	s, mux, cookie, boxSlug, slug := renderEnv(t, "en")
	item, _ := s.db.GetItem(1, 1)
	item.SerialNumber = "SECRET-SN-9"
	item.Description = "kept in the attic"
	item.PurchasePrice = sql.NullFloat64{Float64: 99, Valid: true}
	_ = s.db.UpdateItem(1, item, nil)
	rec := itemRequest(mux, cookie, "GET", "/"+boxSlug+"/"+slug+"?as=guest", nil, "")
	if rec.Code != 200 {
		t.Fatalf("as=guest: %d", rec.Code)
	}
	body := rec.Body.String()
	for _, secret := range []string{"SECRET-SN-9", "kept in the attic", "$99", "/admin/items/edit/", boxSlug} {
		if strings.Contains(body, secret) {
			t.Errorf("the finder preview shows %q", secret)
		}
	}
	if !strings.Contains(body, "Tripod") {
		t.Error("the finder preview lacks the item's name")
	}
}

func TestWarrantyOf(t *testing.T) {
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.Local)
	item := func(date string, months int64) *db.Item {
		it := &db.Item{WarrantyMonths: sql.NullInt64{Int64: months, Valid: months != 0}}
		if date != "" {
			it.PurchaseDate = sql.NullString{String: date, Valid: true}
		}
		return it
	}
	cases := []struct {
		date   string
		months int64
		state  string
		end    string
		days   int
	}{
		{"2025-12-01", 24, "active", "2027-12-01", 0},
		{"2024-12-01", 24, "ended", "2026-12-01", 0},
		{"2025-01-10", 24, "soon", "2027-01-10", 21},
		{"2024-12-30", 25, "soon", "2027-01-30", 41 - 0},
		{"2024-01-01", 12, "ended", "2025-01-01", 0},
		{"2025-12-20", 12, "active", "2026-12-20", 0},
		{"", 12, "nodate", "", 0},
	}
	cases[3].state, cases[3].days = "active", 0 // 41 days left
	cases[5].state, cases[5].days = "soon", 0   // ends today: 0 days left
	for _, c := range cases {
		w := warrantyOf(item(c.date, c.months), now)
		if w == nil || w.State != c.state || w.End != c.end || w.DaysLeft != c.days {
			t.Errorf("warranty %s + %d months: %+v, want %s until %s (%d days)", c.date, c.months, w, c.state, c.end, c.days)
		}
	}
	if warrantyOf(item("2025-01-01", 0), now) != nil {
		t.Error("no warranty months, yet a warranty")
	}
}

func TestItemViewHelpers(t *testing.T) {
	for in, want := range map[float64]string{2272: "$2,272.00", 5: "$5.00", 1234567.5: "$1,234,567.50", 999: "$999.00"} {
		if got := priceText(sql.NullFloat64{Float64: in, Valid: true}); got != want {
			t.Errorf("priceText(%v) = %q, want %q", in, got, want)
		}
	}
	for _, c := range []struct {
		row, col int64
		want     string
	}{{0, 0, "A1"}, {1, 1, "B2"}, {25, 3, "Z4"}, {26, 0, "AA1"}} {
		if got := cellName(c.row, c.col); got != c.want {
			t.Errorf("cellName(%d, %d) = %q, want %q", c.row, c.col, got, c.want)
		}
	}
	if got := fieldLabel("converted_purchase_price"); got != "Converted purchase price" {
		t.Errorf("fieldLabel: %q", got)
	}
	if !looksLikeID("AB-123") || looksLikeID("16000 CNY") || looksLikeID("black") {
		t.Error("looksLikeID")
	}
	locs := []db.Location{
		{ID: 1, Name: "Cabinet", Slug: "cabinet"},
		{ID: 2, Name: "Box", Slug: "box", ParentID: sql.NullInt64{Int64: 1, Valid: true}, GridRow: sql.NullInt64{Int64: 1, Valid: true}, GridCol: sql.NullInt64{Int64: 1, Valid: true}},
	}
	path := locationPath(locs, 2)
	if len(path) != 2 || path[0].Name != "Cabinet" || path[1].Href != "/box" || path[1].Cell != "B2" {
		t.Errorf("locationPath: %+v", path)
	}
}
