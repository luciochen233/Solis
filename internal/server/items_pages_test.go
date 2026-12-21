package server

import (
	"bytes"
	"database/sql"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"Solis/internal/config"
	"Solis/internal/db"
)

// itemsEnv drives the assets list and the item form through the real routes.
type itemsEnv struct {
	t      *testing.T
	s      *Server
	mux    http.Handler
	cookie *http.Cookie
}

func newItemsEnv(t *testing.T) *itemsEnv {
	t.Helper()
	s := webTestServer(t, func(c *config.Config) { c.Upload.MaxSize = 4 })
	s.catalog = []config.CatalogCategory{{ID: "tech", Name: "Tech & Electronics", Color: "#8A94A6",
		Items: []config.CatalogItem{{Name: "Smartphones", Brands: []string{"Apple", "Samsung"}}}}}
	return &itemsEnv{t: t, s: s, mux: s.routes(), cookie: sessionCookie(t, s)}
}

type upload struct {
	field, name string
	body        []byte
}

func (e *itemsEnv) do(method, path string, form url.Values, files ...upload) *httptest.ResponseRecorder {
	e.t.Helper()
	var body bytes.Buffer
	ctype := ""
	if method == http.MethodPost {
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("csrf_token", isoCSRF)
		for k, vs := range form {
			for _, v := range vs {
				_ = mw.WriteField(k, v)
			}
		}
		for _, f := range files {
			fw, _ := mw.CreateFormFile(f.field, f.name)
			_, _ = fw.Write(f.body)
		}
		mw.Close()
		ctype = mw.FormDataContentType()
	}
	req := httptest.NewRequest(method, path, &body)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	req.Header.Set("X-CSRF-Token", isoCSRF)
	req.AddCookie(&http.Cookie{Name: "csrf", Value: isoCSRF})
	req.AddCookie(e.cookie)
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func (e *itemsEnv) items() []db.Item {
	e.t.Helper()
	items, err := e.s.db.ListItems(1, true)
	if err != nil {
		e.t.Fatal(err)
	}
	return items
}

var pngBytes = []byte("\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 64))

func TestItemsListPage(t *testing.T) {
	e := newItemsEnv(t)
	shelf, err := e.s.db.CreateLocation(1, "Shelf", "", sql.NullInt64{Int64: 1, Valid: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	box, err := e.s.db.CreateLocation(1, "Box", "", sql.NullInt64{Int64: shelf.ID, Valid: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := addItem(t, e.s, "Torque wrench")
	_, _ = addItem(t, e.s, "Camping stove")
	if err := e.s.db.MoveItemLocation(1, a, box.ID); err != nil {
		t.Fatal(err)
	}
	e.s.syncItemShortlink(1, a, box.ID)

	rec := e.do(http.MethodGet, "/admin/items", nil)
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("list: %d", rec.Code)
	}
	for _, want := range []string{`data-select="items"`, `data-bulkbar="items"`, `data-move-items="selection:items"`, "2 assets",
		"Shelf / Box", `name="next" value="/admin/items"`, `data-qr=`} {
		if !strings.Contains(body, want) {
			t.Errorf("list lacks %q", want)
		}
	}
	if strings.Contains(body, `style="`) || strings.Contains(body, "onclick") {
		t.Error("list carries inline style or handlers")
	}

	// A filter that matches: count, chip, and a chip link without that filter.
	body = e.do(http.MethodGet, "/admin/items?search=wrench&status=In+Storage", nil).Body.String()
	if !strings.Contains(body, "1 of 2 match") || !strings.Contains(body, `href="/admin/items?status=In&#43;Storage"`) {
		t.Errorf("filtered list: no count or chip without search:\n%s", body)
	}
	if strings.Contains(body, ">assets.") || strings.Contains(body, "items.filter") {
		t.Error("filtered list shows an untranslated key")
	}
	// A filter that matches nothing says so and offers to clear.
	body = e.do(http.MethodGet, "/admin/items?search=nothing-like-this", nil).Body.String()
	if !strings.Contains(body, "Nothing matches these filters.") {
		t.Error("no filtered empty state")
	}

	// Archive from a filtered list comes back to it; archived rows offer Unarchive.
	rec = e.do(http.MethodPost, "/admin/items/archive/"+itoa(a), url.Values{"next": {"/admin/items?search=wrench"}})
	if got := rec.Header().Get("Location"); got != "/admin/items?search=wrench" {
		t.Errorf("archive returned to %q", got)
	}
	body = e.do(http.MethodGet, "/admin/items", nil).Body.String()
	if !strings.Contains(body, "/admin/items/restore/"+itoa(a)) {
		t.Error("archived row has no Unarchive")
	}
	// next never leaves the list.
	for _, bad := range []string{"https://evil.example/admin/items", "//evil.example/admin/items", "/admin/locations", "/admin/items/../x"} {
		rec = e.do(http.MethodPost, "/admin/items/restore/"+itoa(a), url.Values{"next": {bad}})
		if got := rec.Header().Get("Location"); got != "/admin/items?show_removed=1" {
			t.Errorf("next %q: redirect %q", bad, got)
		}
	}
	// Removed rows: Restore and a two-step Delete forever, no selection box.
	e.do(http.MethodPost, "/admin/items/remove/"+itoa(a), nil)
	body = e.do(http.MethodGet, "/admin/items?show_removed=1", nil).Body.String()
	if !strings.Contains(body, "/admin/items/permanent-delete/"+itoa(a)) || !strings.Contains(body, `data-confirm="Delete forever?"`) {
		t.Error("removed row lacks the two-step Delete forever")
	}
	if strings.Contains(body, `data-select="items" value="`+itoa(a)+`"`) {
		t.Error("removed row can be selected")
	}
}

func TestItemFormNewAndCreate(t *testing.T) {
	e := newItemsEnv(t)
	shelf, _ := e.s.db.CreateLocation(1, "Shelf", "", sql.NullInt64{}, "")

	// ?location_id= preselects the location; the picker data and quick add are there.
	body := e.do(http.MethodGet, "/admin/items/new?location_id="+itoa(shelf.ID), nil).Body.String()
	if !strings.Contains(body, `<option value="`+itoa(shelf.ID)+`" selected>`) {
		t.Error("new form: location_id not preselected")
	}
	for _, want := range []string{`id="catalog-data"`, "Smartphones", `name="wizard_flow" value="true"`, `action="/admin/items/new"`} {
		if !strings.Contains(body, want) {
			t.Errorf("new form lacks %q", want)
		}
	}
	if strings.Contains(body, `style="`) {
		t.Error("form carries inline style")
	}

	// Full form with a photo, a receipt and the catalog's category: lands on the item page.
	rec := e.do(http.MethodPost, "/admin/items/new", url.Values{
		"name": {"  Apple Smartphones "}, "quantity": {"2"}, "status": {"In Use"}, "location_id": {itoa(shelf.ID)},
		"catalog_category": {"tech"}, "custom_fields": {"b: 2\na: 1\nno colon"}, "public_note": {"Reward"},
	}, upload{"image", "p.png", pngBytes}, upload{"receipt", "r.pdf", []byte("%PDF-1.4\n" + strings.Repeat("x", 64))})
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/shelf/") {
		t.Fatalf("create: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	if flashOf(rec) == "" || !strings.Contains(flashOf(rec), "toast.item.created") {
		t.Errorf("create flash %q", flashOf(rec))
	}
	items := e.items()
	if len(items) != 1 {
		t.Fatalf("%d items", len(items))
	}
	it, _ := e.s.db.GetItem(1, items[0].ID)
	if it.Name != "Apple Smartphones" || it.Quantity != 2 || it.ImagePath == "" || !strings.HasSuffix(it.ReceiptPath, ".pdf") || it.Description != "" {
		t.Errorf("created %+v", it)
	}
	if len(it.Tags) != 1 || it.Tags[0].Name != "Tech & Electronics" {
		t.Errorf("category tag: %+v", it.Tags)
	}
	if got := formatCustomFields(it.CustomFields); got != "a: 1\nb: 2\n" {
		t.Errorf("custom fields %q, want sorted", got)
	}

	// Invalid input: nothing stored, the form comes back with what was typed.
	for _, bad := range []url.Values{
		{"name": {"   "}, "quantity": {"1"}, "status": {"In Use"}},
		{"name": {"Thing"}, "quantity": {"0"}, "status": {"In Use"}},
		{"name": {"Thing"}, "quantity": {"1"}, "status": {"Gone"}},
		{"name": {"Thing"}, "quantity": {"1"}, "status": {"In Use"}, "purchase_price": {"-3"}},
	} {
		bad.Set("public_note", "kept text")
		rec := e.do(http.MethodPost, "/admin/items/new", bad)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "kept text") || !strings.Contains(rec.Body.String(), `class="help err"`) {
			t.Errorf("invalid %v: %d", bad, rec.Code)
		}
	}
	if n := len(e.items()); n != 1 {
		t.Errorf("invalid posts stored items: %d", n)
	}
}

func TestItemQuickAdd(t *testing.T) {
	e := newItemsEnv(t)
	shelf, _ := e.s.db.CreateLocation(1, "Shelf", "", sql.NullInt64{}, "")
	rec := e.do(http.MethodPost, "/admin/items/new", url.Values{"wizard_flow": {"true"}, "category": {"tech"}, "item": {"Smartphones"}, "brand": {"Apple"}, "location_id": {itoa(shelf.ID)}})
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/admin/items/edit/") {
		t.Fatalf("quick add: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	it := e.items()[0]
	if it.Name != "Apple Smartphones" || it.Description != "" || it.Status != "In Storage" || it.LocationID.Int64 != shelf.ID {
		t.Errorf("quick add made %+v", it)
	}
	// Someone else's or a missing location falls back to the last used one.
	rec = e.do(http.MethodPost, "/admin/items/new", url.Values{"wizard_flow": {"true"}, "category": {"tech"}, "location_id": {"9999"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("quick add, unknown location: %d", rec.Code)
	}
	if it := e.items()[0]; it.LocationID.Int64 != shelf.ID {
		t.Errorf("quick add with an unknown location went to %d", it.LocationID.Int64)
	}
}

func TestItemEditUploadsAndRemoval(t *testing.T) {
	e := newItemsEnv(t)
	id, _ := addItem(t, e.s, "Field recorder")
	base := url.Values{"name": {"Field recorder"}, "quantity": {"1"}, "status": {"In Use"}, "location_id": {"1"}}

	// The edit page: own template, birthday anchor, custom fields sorted.
	it, _ := e.s.db.GetItem(1, id)
	it.CustomFields = `{"zeta":"1","alpha":"2"}`
	_ = e.s.db.UpdateItem(1, it, nil)
	body := e.do(http.MethodGet, "/admin/items/edit/"+itoa(id), nil).Body.String()
	if !strings.Contains(body, `id="birthday"`) || !strings.Contains(body, "alpha: 2\nzeta: 1") || !strings.Contains(body, `action="/admin/items/edit/`+itoa(id)+`"`) {
		t.Error("edit form: birthday anchor, sorted fields or action missing")
	}

	// A refused type is reported, the rest saved.
	form := url.Values{}
	for k, v := range base {
		form[k] = v
	}
	form.Set("description", "new words")
	rec := e.do(http.MethodPost, "/admin/items/edit/"+itoa(id), form, upload{"image", "a.gif", []byte("GIF89a" + strings.Repeat("\x00", 64))})
	if rec.Code != http.StatusSeeOther || !strings.Contains(flashOf(rec), "toast.item.photo_rejected") {
		t.Errorf("gif: %d flash %q", rec.Code, flashOf(rec))
	}
	if it, _ := e.s.db.GetItem(1, id); it.Description != "new words" || it.ImagePath != "" {
		t.Errorf("after gif: %+v", it)
	}

	// A good photo, then "Remove the photo on save" deletes it.
	rec = e.do(http.MethodPost, "/admin/items/edit/"+itoa(id), base, upload{"image", "p.png", pngBytes})
	if !strings.Contains(flashOf(rec), "toast.item.saved") {
		t.Errorf("png flash %q", flashOf(rec))
	}
	it, _ = e.s.db.GetItem(1, id)
	path := filepath.Join(e.s.cfg.Upload.Dir, it.ImagePath)
	if it.ImagePath == "" {
		t.Fatal("photo not stored")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	form = url.Values{"remove_image": {"1"}}
	for k, v := range base {
		form[k] = v
	}
	e.do(http.MethodPost, "/admin/items/edit/"+itoa(id), form)
	if it, _ := e.s.db.GetItem(1, id); it.ImagePath != "" {
		t.Error("remove_image kept the photo")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("removed photo still on disk")
	}

	// A bad quantity is not stored.
	form = url.Values{}
	for k, v := range base {
		form[k] = v
	}
	form.Set("quantity", "-2")
	if rec := e.do(http.MethodPost, "/admin/items/edit/"+itoa(id), form); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("bad quantity: %d", rec.Code)
	}
	if it, _ := e.s.db.GetItem(1, id); it.Quantity != 1 {
		t.Errorf("bad quantity stored: %d", it.Quantity)
	}
}

func TestListNext(t *testing.T) {
	for in, want := range map[string]string{
		"":                              "/fallback",
		"/admin/items?tag=3&search=x":   "/admin/items?search=x&tag=3",
		"/admin/items?view=4":           "/admin/items",
		"/admin":                        "/fallback",
		"https://e.example/admin/items": "/fallback",
		"/admin/items/new":              "/fallback",
		`/admin/items\x`:                "/fallback",
	} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(url.Values{"next": {in}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if got := listNext(r, "/fallback"); got != want {
			t.Errorf("listNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
