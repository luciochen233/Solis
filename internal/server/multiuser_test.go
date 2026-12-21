package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"Solis/internal/config"
	"Solis/internal/db"
	"Solis/internal/labelprint/fakeservice"
)

// Two people share one Solis. These tests sign in as the second user (B) and
// go through every route the app registers and every MCP tool, aimed at the
// first user's (A's) rows by id, slug and name. Each must behave exactly as
// for a row that does not exist, leave A's data as it was, and no list,
// search or count may show anything of A's.
//
// Every route and every tool needs a case here: a new one without a case
// fails TestEveryRouteHasAnIsolationCase / TestEveryMCPToolHasAnIsolationCase.

const (
	userAEmail = "a@example.com"
	userBEmail = "b@example.com"
	userBKey   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" // B's own MCP key
	missingID  = 424242                                     // no row has it
	// Everything of A's carries this word, so it shows up wherever it leaks.
	marker = "zebra"
)

type isoEnv struct {
	t       *testing.T
	s       *Server
	mux     *routeMux
	service *fakeservice.Service
	b       *db.User
	bCookie *http.Cookie
	aCookie *http.Cookie

	aGarage, aDrawer, aShelf, aTag, aItem, aItem2, aLink, aReport int64
	aSlug, aLinkSlug, aJob                                        string

	bLoc, bArray, bDrawer, bTag, bItem, bLink int64
	bSlug                                     string

	baseline string
}

func newIsoEnv(t *testing.T) *isoEnv {
	t.Helper()
	service := fakeservice.New("solis", labelTestKey)
	backend := httptest.NewServer(service)
	t.Cleanup(backend.Close)
	target := config.LabelTarget{Name: "B21 at home", ID: "home", URL: backend.URL, App: "solis", Key: labelTestKey, Default: true, NoteFrom: config.NoteFromPublicNote}

	s := webTestServer(t, func(c *config.Config) {
		c.Labels.Targets = []config.LabelTarget{target}
		c.Users = []config.UserConfig{
			{Email: userAEmail, Name: "Anna Zebra"},
			{Email: userBEmail, Name: "Bea", MCPAPIKey: userBKey},
		}
	})
	s.labels = newLabelTargets(s.cfg.Labels)
	s.labelJobPoll = 5 * time.Millisecond
	s.labelJobWait = 50 * time.Millisecond
	if err := s.db.SyncUsers([]db.UserSpec{{Email: userAEmail, Name: "Anna Zebra"}, {Email: userBEmail, Name: "Bea"}}); err != nil {
		t.Fatal(err)
	}
	b, err := s.db.GetUserByEmail(userBEmail)
	if err != nil {
		t.Fatal(err)
	}
	e := &isoEnv{t: t, s: s, mux: s.routes(), service: service, b: b}
	e.aCookie = sessionCookie(t, s)
	token, _ := s.sessions.Create(b.ID)
	e.bCookie = &http.Cookie{Name: "session", Value: token}

	// A's rows get ids from 7001 and B's from 8001, so an id in an answer
	// can be told apart from every other number.
	e.bumpSequences(7000)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	d := s.db
	garage, err := d.CreateLocation(1, "Zebra garage", "zebra stripes", sql.NullInt64{}, "")
	must(err)
	e.aGarage = garage.ID
	must(d.SetLocationGrid(1, e.aGarage, 2, 2))
	drawer, err := d.CreateDrawer(1, e.aGarage, 0, 0, "Zebra drawer", "#ffffff")
	must(err)
	e.aDrawer = drawer.ID
	shelf, err := d.CreateLocation(1, "Zebra shelf", "", sql.NullInt64{Int64: e.aGarage, Valid: true}, "")
	must(err)
	e.aShelf = shelf.ID
	tag, err := d.CreateTag(1, "Zebra tag", "#000000", "zebra things")
	must(err)
	e.aTag = tag.ID
	item, err := d.CreateItem(1, &db.Item{Name: "Zebra wrench", SerialNumber: "ZEBRA-SN-1", Quantity: 1, Status: "In Use",
		LocationID: sql.NullInt64{Int64: e.aGarage, Valid: true}, PublicNote: "zebra note"}, []int64{e.aTag})
	must(err)
	e.aItem = item.ID
	s.syncItemShortlink(1, e.aItem, e.aGarage)
	item2, err := d.CreateItem(1, &db.Item{Name: "Zebra socket set", Quantity: 1, Status: "In Storage",
		LocationID: sql.NullInt64{Int64: e.aDrawer, Valid: true}}, nil)
	must(err)
	e.aItem2 = item2.ID
	s.syncItemShortlink(1, e.aItem2, e.aDrawer)
	link, err := d.GetLinkByItemID(1, e.aItem)
	must(err)
	e.aSlug = link.Slug
	custom, err := d.CreateLink(1, "zebralink", "https://zebra.example/", "admin", sql.NullInt64{})
	must(err)
	e.aLink, e.aLinkSlug = custom.ID, custom.Slug
	report, err := d.CreateFoundReport(&db.FoundReport{UserID: 1, ItemID: sql.NullInt64{Int64: e.aItem, Valid: true},
		ItemName: "Zebra wrench", Slug: e.aSlug, Message: "zebra found on the bus"})
	must(err)
	e.aReport = report
	must(d.SetItemShortURL(1, &db.ItemShortURL{ItemID: e.aItem, RemoteSlug: "ZB", ShortURL: "https://g.example/ZB", TargetURL: "http://localhost:8889/s/" + e.aSlug}))

	// A prints a label, so there is a print job of A's to ask about.
	answer := e.postJSON(e.aCookie, "/admin/labels/print", map[string]any{"items": []map[string]any{{"id": e.aItem}}})
	var printed struct {
		OK   bool `json:"ok"`
		Jobs []struct {
			ID string `json:"id"`
		} `json:"jobs"`
	}
	if json.Unmarshal(answer.Body.Bytes(), &printed) != nil || !printed.OK || len(printed.Jobs) == 0 {
		t.Fatalf("A's print failed: %s", answer.Body.String())
	}
	e.aJob = printed.Jobs[0].ID

	e.bumpSequences(8000)
	bLoc, err := d.CreateLocation(b.ID, "Bolt cellar", "", sql.NullInt64{}, "")
	must(err)
	e.bLoc = bLoc.ID
	bArray, err := d.CreateLocation(b.ID, "Bolt rack", "", sql.NullInt64{}, "")
	must(err)
	e.bArray = bArray.ID
	must(d.SetLocationGrid(b.ID, e.bArray, 2, 2))
	bDrawer, err := d.CreateDrawer(b.ID, e.bArray, 1, 1, "Bolt drawer", "#eeeeee")
	must(err)
	e.bDrawer = bDrawer.ID
	bTag, err := d.CreateTag(b.ID, "Bolt tag", "", "")
	must(err)
	e.bTag = bTag.ID
	bItem, err := d.CreateItem(b.ID, &db.Item{Name: "Bolt wrench", Quantity: 1, Status: "In Use",
		LocationID: sql.NullInt64{Int64: e.bLoc, Valid: true}}, []int64{e.bTag})
	must(err)
	e.bItem = bItem.ID
	s.syncItemShortlink(b.ID, e.bItem, e.bLoc)
	bItemLink, err := d.GetLinkByItemID(b.ID, e.bItem)
	must(err)
	e.bSlug = bItemLink.Slug
	bLink, err := d.CreateLink(b.ID, "boltlink", "https://bolt.example/", "admin", sql.NullInt64{})
	must(err)
	e.bLink = bLink.ID

	e.baseline = e.snapshotA()
	return e
}

func (e *isoEnv) bumpSequences(to int) {
	e.t.Helper()
	for _, table := range []string{"locations", "tags", "items", "links", "found_reports"} {
		if _, err := e.s.db.Conn.Exec("UPDATE sqlite_sequence SET seq = ? WHERE name = ?", to, table); err != nil {
			e.t.Fatal(err)
		}
		if _, err := e.s.db.Conn.Exec("INSERT INTO sqlite_sequence (name, seq) SELECT ?, ? WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = ?)", table, to, table); err != nil {
			e.t.Fatal(err)
		}
	}
}

// snapshotA is every row of A's, every column but the click counter (which
// public visits are meant to change).
func (e *isoEnv) snapshotA() string {
	e.t.Helper()
	var b strings.Builder
	for _, query := range []string{
		"SELECT * FROM users WHERE id = 1",
		"SELECT * FROM locations WHERE user_id = 1 ORDER BY id",
		"SELECT * FROM tags WHERE user_id = 1 ORDER BY id",
		"SELECT * FROM items WHERE user_id = 1 ORDER BY id",
		"SELECT id, slug, url, item_id, created_by, lifecycle_state, created_at, user_id FROM links WHERE user_id = 1 ORDER BY id",
		"SELECT * FROM found_reports WHERE user_id = 1 ORDER BY id",
		"SELECT * FROM item_tags WHERE item_id IN (SELECT id FROM items WHERE user_id = 1) ORDER BY item_id, tag_id",
		"SELECT * FROM item_short_urls WHERE item_id IN (SELECT id FROM items WHERE user_id = 1) ORDER BY item_id",
		"SELECT COUNT(*) FROM item_tags WHERE tag_id IN (SELECT id FROM tags WHERE user_id = 1)",
		"SELECT COUNT(*) FROM locations WHERE parent_id IN (SELECT id FROM locations WHERE user_id = 1)",
		"SELECT COUNT(*) FROM items WHERE location_id IN (SELECT id FROM locations WHERE user_id = 1)",
	} {
		rows, err := e.s.db.Conn.Query(query)
		if err != nil {
			e.t.Fatalf("%s: %v", query, err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			values := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range values {
				ptrs[i] = &values[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				e.t.Fatal(err)
			}
			for i, v := range values {
				if raw, ok := v.([]byte); ok {
					values[i] = string(raw)
				}
			}
			fmt.Fprintf(&b, "%s %v\n", query, values)
		}
		rows.Close()
	}
	return b.String()
}

func (e *isoEnv) checkAUnchanged(what string) {
	e.t.Helper()
	if now := e.snapshotA(); now != e.baseline {
		e.t.Errorf("%s: A's data changed\nbefore:\n%s\nafter:\n%s", what, e.baseline, now)
		e.baseline = now
	}
}

const isoCSRF = "1111111111111111111111111111111111111111111111111111111111111111"

func (e *isoEnv) request(cookie *http.Cookie, method, path string, body *bytes.Buffer, contentType string) *httptest.ResponseRecorder {
	if body == nil {
		body = &bytes.Buffer{}
	}
	req := httptest.NewRequest(method, path, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("X-CSRF-Token", isoCSRF)
	req.AddCookie(&http.Cookie{Name: "csrf", Value: isoCSRF})
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func (e *isoEnv) get(cookie *http.Cookie, path string) *httptest.ResponseRecorder {
	return e.request(cookie, http.MethodGet, path, nil, "")
}

func (e *isoEnv) postForm(cookie *http.Cookie, path string, form url.Values) *httptest.ResponseRecorder {
	if form == nil {
		form = url.Values{}
	}
	form.Set("csrf_token", isoCSRF)
	return e.request(cookie, http.MethodPost, path, bytes.NewBufferString(form.Encode()), "application/x-www-form-urlencoded")
}

func (e *isoEnv) postMultipart(cookie *http.Cookie, path string, form url.Values) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("csrf_token", isoCSRF)
	for key, values := range form {
		for _, v := range values {
			_ = w.WriteField(key, v)
		}
	}
	w.Close()
	return e.request(cookie, http.MethodPost, path, &buf, w.FormDataContentType())
}

func (e *isoEnv) postJSON(cookie *http.Cookie, path string, body any) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	return e.request(cookie, http.MethodPost, path, bytes.NewBuffer(raw), "application/json")
}

// noLeak fails if an answer to B mentions anything of A's.
func (e *isoEnv) noLeak(what string, rec *httptest.ResponseRecorder) {
	e.t.Helper()
	text := strings.ToLower(rec.Body.String() + " " + rec.Header().Get("Location"))
	for _, secret := range []string{marker, strings.ToLower(e.aSlug)} {
		if strings.Contains(text, secret) {
			e.t.Errorf("%s: the answer to B mentions %q of A's:\n%s", what, secret, rec.Body.String())
		}
	}
}

// normalise puts a placeholder where the answers for A's row and for the
// missing row may legitimately differ: the id or slug that was asked for.
func normalise(text string, values ...string) string {
	for _, v := range values {
		if v == "" {
			continue
		}
		text = regexp.MustCompile(`\b`+regexp.QuoteMeta(v)+`\b`).ReplaceAllString(text, "«ref»")
	}
	return text
}

// sameAsMissing sends B's request aimed at A's row and the same request
// aimed at a row that does not exist. The two answers must match (status,
// redirect target, body), A's data must be unchanged, and neither may
// mention anything of A's.
func (e *isoEnv) sameAsMissing(what string, send func(ref string) *httptest.ResponseRecorder, aRef, missingRef string) {
	e.t.Helper()
	missing := send(missingRef)
	got := send(aRef)
	e.checkAUnchanged(what)
	e.noLeak(what+" (A's row)", got)
	e.noLeak(what+" (missing row)", missing)
	if got.Code != missing.Code {
		e.t.Errorf("%s: status %d for A's row, %d for a missing one", what, got.Code, missing.Code)
	}
	gotLoc := normalise(got.Header().Get("Location"), aRef)
	missLoc := normalise(missing.Header().Get("Location"), missingRef)
	if gotLoc != missLoc {
		e.t.Errorf("%s: redirect %q for A's row, %q for a missing one", what, gotLoc, missLoc)
	}
	gotBody := normalise(got.Body.String(), aRef)
	missBody := normalise(missing.Body.String(), missingRef)
	if gotBody != missBody {
		e.t.Errorf("%s: the answer for A's row differs from the one for a missing row:\n%s", what, firstDifference(gotBody, missBody))
	}
}

func id(v int64) string { return strconv.FormatInt(v, 10) }

// byID returns a sender that substitutes the reference into a path pattern
// and posts form (nil for GET).
func (e *isoEnv) byID(method, pattern string, form url.Values) func(string) *httptest.ResponseRecorder {
	return func(ref string) *httptest.ResponseRecorder {
		path := strings.ReplaceAll(pattern, "{id}", ref)
		if method == http.MethodGet {
			return e.get(e.bCookie, path)
		}
		return e.postForm(e.bCookie, path, cloneForm(form))
	}
}

func cloneForm(form url.Values) url.Values {
	out := url.Values{}
	for k, v := range form {
		out[k] = append([]string(nil), v...)
	}
	return out
}

// listShowsNothingOfA checks a page or answer B gets: it worked, it shows
// B's own things (want), and nothing of A's.
func (e *isoEnv) listShowsNothingOfA(what string, rec *httptest.ResponseRecorder, wantCode int, want ...string) {
	e.t.Helper()
	if rec.Code != wantCode {
		e.t.Errorf("%s: status %d, want %d: %.300s", what, rec.Code, wantCode, rec.Body.String())
	}
	for _, w := range want {
		if !strings.Contains(rec.Body.String(), w) {
			e.t.Errorf("%s: B's own %q is missing", what, w)
		}
	}
	e.noLeak(what, rec)
	e.checkAUnchanged(what)
}

// routeCases holds one case per registered route pattern.
func routeCases() map[string]func(e *isoEnv) {
	idRoute := func(method, pattern string, aRef func(e *isoEnv) int64) func(e *isoEnv) {
		return func(e *isoEnv) {
			e.sameAsMissing(method+" "+pattern, e.byID(method, pattern, nil), id(aRef(e)), id(missingID))
		}
	}
	item := func(e *isoEnv) int64 { return e.aItem }
	loc := func(e *isoEnv) int64 { return e.aShelf }
	drawer := func(e *isoEnv) int64 { return e.aDrawer }
	tag := func(e *isoEnv) int64 { return e.aTag }
	link := func(e *isoEnv) int64 { return e.aLink }

	return map[string]func(e *isoEnv){
		// Not about anybody's data.
		"GET /static/": func(e *isoEnv) {
			e.listShowsNothingOfA("static file", e.get(e.bCookie, "/static/brand/favicon.svg"), http.StatusOK)
		},
		// Upload names are random UUIDs and served to anyone (by design).
		"GET /uploads/": func(e *isoEnv) {
			e.listShowsNothingOfA("missing upload", e.get(e.bCookie, "/uploads/nothing.png"), http.StatusNotFound)
		},
		"GET /{$}": func(e *isoEnv) {
			e.listShowsNothingOfA("root", e.get(e.bCookie, "/"), http.StatusSeeOther)
		},
		"GET /admin/login": func(e *isoEnv) {
			e.listShowsNothingOfA("login page", e.get(e.bCookie, "/admin/login"), http.StatusSeeOther)
		},
		"POST /admin/login": func(e *isoEnv) {
			// Covered by TestPasswordSignsInTheOwner: the password is the owner's.
			rec := e.postForm(nil, "/admin/login", url.Values{"username": {"admin"}, "password": {"wrong"}})
			e.listShowsNothingOfA("failed login", rec, http.StatusUnauthorized)
		},
		"POST /admin/logout": func(e *isoEnv) {
			token, _ := e.s.sessions.Create(e.b.ID)
			e.listShowsNothingOfA("logout", e.postForm(&http.Cookie{Name: "session", Value: token}, "/admin/logout", nil), http.StatusSeeOther)
			if e.s.sessions.Valid(e.aCookie.Value) == false {
				e.t.Errorf("B's logout ended A's session")
			}
		},

		// Lists, searches and filters.
		"GET /admin": func(e *isoEnv) {
			// Home: B's board shows B's places (the array and its drawer too) and items, none of A's.
			e.listShowsNothingOfA("home", e.get(e.bCookie, "/admin"), http.StatusOK, "Bolt wrench", "Bolt cellar", "Bolt rack", "Bolt drawer")
			e.listShowsNothingOfA("home filtered", e.get(e.bCookie, "/admin?q=zebra&st=Lost&tg="+id(e.aTag)), http.StatusOK, "Bolt wrench")
			// A has an open found report and B has none: no found-reports chip on B's board.
			if body := e.get(e.bCookie, "/admin").Body.String(); strings.Contains(body, "data-attn-found") {
				e.t.Errorf("B's home shows a found-reports chip")
			}
			if body := e.get(e.aCookie, "/admin").Body.String(); !strings.Contains(body, "data-attn-found") {
				e.t.Errorf("A's home does not show A's found-reports chip")
			}
			e.sameAsMissing("GET /admin?view=", e.byID(http.MethodGet, "/admin?view={id}", nil), id(e.aItem), id(missingID))
			// Old bookmarks of the list go to /admin/items with the same query.
			rec := e.get(e.bCookie, "/admin?search=wrench")
			e.listShowsNothingOfA("home old list query", rec, http.StatusFound)
			if got := rec.Header().Get("Location"); got != "/admin/items?search=wrench" {
				e.t.Errorf("old list query: redirect %q, want /admin/items?search=wrench", got)
			}
			// A has an open found report and B has none: B's nav shows no count.
			if body := e.get(e.bCookie, "/admin").Body.String(); strings.Contains(body, `class="nav-count"`) {
				e.t.Errorf("B's nav shows a found-report count")
			}
			if body := e.get(e.aCookie, "/admin").Body.String(); !strings.Contains(body, `class="nav-count"`) {
				e.t.Errorf("A's nav does not show A's open found report")
			}
		},
		"GET /admin/items": func(e *isoEnv) {
			e.listShowsNothingOfA("items list", e.get(e.bCookie, "/admin/items"), http.StatusOK, "Bolt wrench")
			e.listShowsNothingOfA("items search", e.get(e.bCookie, "/admin/items?search=wrench&show_removed=1"), http.StatusOK, "Bolt wrench")
			e.listShowsNothingOfA("items by A's location", e.get(e.bCookie, "/admin/items?location="+id(e.aGarage)), http.StatusOK)
			e.listShowsNothingOfA("items by A's tag", e.get(e.bCookie, "/admin/items?tag="+id(e.aTag)), http.StatusOK)
			e.sameAsMissing("GET /admin/items?view=", e.byID(http.MethodGet, "/admin/items?view={id}", nil), id(e.aItem), id(missingID))
		},
		"POST /admin/items/move-many": func(e *isoEnv) {
			moves := func(pairs ...[2]string) map[string]any {
				var list []map[string]any
				for _, p := range pairs {
					item, _ := strconv.ParseInt(p[0], 10, 64)
					loc, _ := strconv.ParseInt(p[1], 10, 64)
					list = append(list, map[string]any{"id": item, "location_id": loc})
				}
				return map[string]any{"moves": list}
			}
			send := func(body func(ref string) map[string]any) func(string) *httptest.ResponseRecorder {
				return func(ref string) *httptest.ResponseRecorder {
					return e.postJSON(e.bCookie, "/admin/items/move-many", body(ref))
				}
			}
			e.sameAsMissing("move-many A's item", send(func(ref string) map[string]any {
				return moves([2]string{ref, id(e.bLoc)})
			}), id(e.aItem), id(missingID))
			e.sameAsMissing("move-many B's item into A's location", send(func(ref string) map[string]any {
				return moves([2]string{id(e.bItem), ref})
			}), id(e.aGarage), id(missingID))
			// All or nothing: one of A's items among B's moves nothing at all.
			e.sameAsMissing("move-many A's item among B's", send(func(ref string) map[string]any {
				return moves([2]string{id(e.bItem), id(e.bArray)}, [2]string{ref, id(e.bArray)})
			}), id(e.aItem), id(missingID))
			if item, _ := e.s.db.GetItem(e.b.ID, e.bItem); item == nil || item.LocationID.Int64 != e.bLoc {
				e.t.Errorf("a refused move-many moved B's item anyway")
			}
			// B's own move works, answers with B's ids only, and can be undone.
			rec := e.postJSON(e.bCookie, "/admin/items/move-many", moves([2]string{id(e.bItem), id(e.bArray)}))
			e.listShowsNothingOfA("move-many B's own item", rec, http.StatusOK, `"id":`+id(e.bItem), `"from":`+id(e.bLoc), `"to":`+id(e.bArray))
			rec = e.postJSON(e.bCookie, "/admin/items/move-many", moves([2]string{id(e.bItem), id(e.bLoc)}))
			e.listShowsNothingOfA("move-many B's item back", rec, http.StatusOK)
			if item, _ := e.s.db.GetItem(e.b.ID, e.bItem); item == nil || item.LocationID.Int64 != e.bLoc {
				e.t.Errorf("B's item did not move back")
			}
		},
		"POST /admin/items/status-many": func(e *isoEnv) {
			changes := func(ids ...string) map[string]any {
				var list []map[string]any
				for _, ref := range ids {
					n, _ := strconv.ParseInt(ref, 10, 64)
					list = append(list, map[string]any{"id": n, "status": "Lost"})
				}
				return map[string]any{"changes": list}
			}
			e.sameAsMissing("status-many A's item", func(ref string) *httptest.ResponseRecorder {
				return e.postJSON(e.bCookie, "/admin/items/status-many", changes(ref))
			}, id(e.aItem), id(missingID))
			e.sameAsMissing("status-many A's item among B's", func(ref string) *httptest.ResponseRecorder {
				return e.postJSON(e.bCookie, "/admin/items/status-many", changes(id(e.bItem), ref))
			}, id(e.aItem), id(missingID))
			if item, _ := e.s.db.GetItem(e.b.ID, e.bItem); item == nil || item.Status != "In Use" {
				e.t.Errorf("a refused status-many changed B's item anyway")
			}
			rec := e.postJSON(e.bCookie, "/admin/items/status-many", changes(id(e.bItem)))
			e.listShowsNothingOfA("status-many B's own item", rec, http.StatusOK, `"from":"In Use"`, `"to":"Lost"`)
			back := e.postJSON(e.bCookie, "/admin/items/status-many", map[string]any{"changes": []map[string]any{{"id": e.bItem, "status": "In Use"}}})
			e.listShowsNothingOfA("status-many B's item back", back, http.StatusOK)
		},
		"GET /admin/locations/tree.json": func(e *isoEnv) {
			rec := e.get(e.bCookie, "/admin/locations/tree.json")
			e.listShowsNothingOfA("location tree", rec, http.StatusOK, "Bolt cellar", "Bolt rack", "Bolt drawer")
			if strings.Contains(rec.Body.String(), `"id":`+id(e.aGarage)) || strings.Contains(rec.Body.String(), `"id":1,`) {
				e.t.Errorf("B's tree lists A's locations: %s", rec.Body.String())
			}
		},
		"GET /admin/items/new": func(e *isoEnv) {
			e.listShowsNothingOfA("new item form", e.get(e.bCookie, "/admin/items/new"), http.StatusOK)
		},
		"POST /admin/items/new": func(e *isoEnv) {
			send := func(field string) func(string) *httptest.ResponseRecorder {
				return func(ref string) *httptest.ResponseRecorder {
					form := url.Values{"name": {"B thing"}, "quantity": {"1"}, "status": {"In Use"}, "location_id": {id(e.bLoc)}}
					form.Set(field, ref)
					return e.postMultipart(e.bCookie, "/admin/items/new", form)
				}
			}
			e.sameAsMissing("new item in A's location", send("location_id"), id(e.aGarage), id(missingID))
			e.sameAsMissing("new item with A's tag", send("tag_ids"), id(e.aTag), id(missingID))
		},
		"GET /admin/items/edit/{id}": idRoute(http.MethodGet, "/admin/items/edit/{id}", item),
		"POST /admin/items/edit/{id}": func(e *isoEnv) {
			e.sameAsMissing("edit A's item", func(ref string) *httptest.ResponseRecorder {
				return e.postMultipart(e.bCookie, "/admin/items/edit/"+ref, url.Values{"name": {"hijacked"}, "location_id": {id(e.bLoc)}})
			}, id(e.aItem), id(missingID))
			send := func(field string) func(string) *httptest.ResponseRecorder {
				return func(ref string) *httptest.ResponseRecorder {
					form := url.Values{"name": {"Bolt wrench"}, "quantity": {"1"}, "status": {"In Use"}, "location_id": {id(e.bLoc)}}
					form.Set(field, ref)
					return e.postMultipart(e.bCookie, "/admin/items/edit/"+id(e.bItem), form)
				}
			}
			e.sameAsMissing("B's item into A's location", send("location_id"), id(e.aGarage), id(missingID))
			e.sameAsMissing("B's item with A's tag", send("tag_ids"), id(e.aTag), id(missingID))
		},
		"POST /admin/items/delete/{id}":           idRoute(http.MethodPost, "/admin/items/delete/{id}", item),
		"POST /admin/items/remove/{id}":           idRoute(http.MethodPost, "/admin/items/remove/{id}", item),
		"POST /admin/items/archive/{id}":          idRoute(http.MethodPost, "/admin/items/archive/{id}", item),
		"POST /admin/items/restore/{id}":          idRoute(http.MethodPost, "/admin/items/restore/{id}", item),
		"POST /admin/items/permanent-delete/{id}": idRoute(http.MethodPost, "/admin/items/permanent-delete/{id}", item),
		"POST /admin/items/move": func(e *isoEnv) {
			e.sameAsMissing("move A's item", func(ref string) *httptest.ResponseRecorder {
				return e.postForm(e.bCookie, "/admin/items/move", url.Values{"item_id": {ref}, "location_id": {id(e.bLoc)}})
			}, id(e.aItem), id(missingID))
			e.sameAsMissing("move B's item into A's location", func(ref string) *httptest.ResponseRecorder {
				return e.postForm(e.bCookie, "/admin/items/move", url.Values{"item_id": {id(e.bItem)}, "location_id": {ref}})
			}, id(e.aGarage), id(missingID))
			// From the item page (next=item): the redirect must not name A's places.
			e.sameAsMissing("move A's item, next=item", func(ref string) *httptest.ResponseRecorder {
				return e.postForm(e.bCookie, "/admin/items/move", url.Values{"item_id": {ref}, "location_id": {id(e.bLoc)}, "next": {"item"}})
			}, id(e.aItem), id(missingID))
			e.sameAsMissing("move B's item into A's location, next=item", func(ref string) *httptest.ResponseRecorder {
				return e.postForm(e.bCookie, "/admin/items/move", url.Values{"item_id": {id(e.bItem)}, "location_id": {ref}, "next": {"item"}})
			}, id(e.aShelf), id(missingID))
		},
		"POST /admin/items/status/{id}": func(e *isoEnv) {
			e.sameAsMissing("status of A's item", e.byID(http.MethodPost, "/admin/items/status/{id}", url.Values{"status": {"Lost"}}), id(e.aItem), id(missingID))
			e.sameAsMissing("status of A's item as JSON", func(ref string) *httptest.ResponseRecorder {
				form := url.Values{"status": {"Lost"}, "csrf_token": {isoCSRF}}
				req := httptest.NewRequest(http.MethodPost, "/admin/items/status/"+ref, strings.NewReader(form.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Set("Accept", "application/json")
				req.Header.Set("X-CSRF-Token", isoCSRF)
				req.AddCookie(&http.Cookie{Name: "csrf", Value: isoCSRF})
				req.AddCookie(e.bCookie)
				rec := httptest.NewRecorder()
				e.mux.ServeHTTP(rec, req)
				return rec
			}, id(e.aItem), id(missingID))
			// "View as finder" is the owner's: B asking for it on A's item gets the plain guest card.
			garage, _ := e.s.db.GetLocation(1, e.aGarage)
			if body := e.get(e.bCookie, "/"+garage.Slug+"/"+e.aSlug+"?as=guest").Body.String(); strings.Contains(body, "ZEBRA-SN-1") || strings.Contains(body, "/admin/items/status/") {
				e.t.Errorf("B sees A's item record through ?as=guest")
			}
		},

		"POST /admin/items/label-printed/clear": func(e *isoEnv) {
			// A's item has a "Last printed" B must not be able to clear (or learn about).
			if _, err := e.s.db.MarkLabelsPrinted(1, []int64{e.aItem}, "2026-12-01 10:00:00"); err != nil {
				e.t.Fatal(err)
			}
			e.baseline = e.snapshotA()
			mark := func() {
				if _, err := e.s.db.MarkLabelsPrinted(e.b.ID, []int64{e.bItem}, "2026-12-02 10:00:00"); err != nil {
					e.t.Fatal(err)
				}
			}
			clear := func(next string, wantJSON bool) func(ref string) *httptest.ResponseRecorder {
				return func(ref string) *httptest.ResponseRecorder {
					mark() // B's own item has a value every time: the answers must still match
					form := url.Values{"id": {ref, id(e.bItem)}}
					if next != "" {
						form.Set("next", next)
					}
					if !wantJSON {
						return e.postForm(e.bCookie, "/admin/items/label-printed/clear", form)
					}
					form.Set("csrf_token", isoCSRF)
					req := httptest.NewRequest(http.MethodPost, "/admin/items/label-printed/clear", strings.NewReader(form.Encode()))
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					req.Header.Set("Accept", "application/json")
					req.Header.Set("X-CSRF-Token", isoCSRF)
					req.AddCookie(&http.Cookie{Name: "csrf", Value: isoCSRF})
					req.AddCookie(e.bCookie)
					rec := httptest.NewRecorder()
					e.mux.ServeHTTP(rec, req)
					return rec
				}
			}
			e.sameAsMissing("clear last printed of A's item", clear("", false), id(e.aItem), id(missingID))
			e.sameAsMissing("clear last printed of A's item, next", clear("/admin/print?unprinted=1", false), id(e.aItem), id(missingID))
			e.sameAsMissing("clear last printed of A's item as JSON", clear("", true), id(e.aItem), id(missingID))
			// B's own clear works, counts only B's item, and goes where next says.
			mark()
			rec := e.postForm(e.bCookie, "/admin/items/label-printed/clear", url.Values{"id": {id(e.aItem), id(e.bItem)}, "next": {"/admin/print?unprinted=1"}})
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/print?unprinted=1" || flashOf(rec) == "" {
				e.t.Errorf("B's clear: %d to %q, flash %q", rec.Code, rec.Header().Get("Location"), flashOf(rec))
			}
			if !strings.Contains(flashOf(rec), "label_printed_cleared_one") {
				e.t.Errorf("B's clear of one own item among A's: flash %q, want one cleared", flashOf(rec))
			}
			if item, _ := e.s.db.GetItem(e.b.ID, e.bItem); item == nil || item.LabelPrintedAt.Valid {
				e.t.Errorf("B's clear did not clear B's item")
			}
			e.checkAUnchanged("B's own clear")
		},

		"GET /admin/locations": func(e *isoEnv) {
			e.listShowsNothingOfA("locations", e.get(e.bCookie, "/admin/locations?show_removed=1"), http.StatusOK, "Bolt cellar")
			e.sameAsMissing("locations ?edit=", e.byID(http.MethodGet, "/admin/locations?edit={id}", nil), id(e.aGarage), id(missingID))
		},
		"GET /admin/locations/edit/{id}": idRoute(http.MethodGet, "/admin/locations/edit/{id}", loc),
		"POST /admin/locations/new": func(e *isoEnv) {
			e.sameAsMissing("new location under A's", func(ref string) *httptest.ResponseRecorder {
				return e.postForm(e.bCookie, "/admin/locations/new", url.Values{"name": {"B sub"}, "parent_id": {ref}})
			}, id(e.aGarage), id(missingID))
			// The same name as A's location is fine: it gets a free slug.
			rec := e.postForm(e.bCookie, "/admin/locations/new", url.Values{"name": {"Zebra garage"}})
			if rec.Code != http.StatusSeeOther {
				t := e.t
				t.Errorf("B cannot have a location named like A's: %d", rec.Code)
			}
			e.checkAUnchanged("location with A's name")
		},
		"POST /admin/locations/edit/{id}": func(e *isoEnv) {
			e.sameAsMissing("edit A's location", e.byID(http.MethodPost, "/admin/locations/edit/{id}", url.Values{"name": {"hijacked"}}), id(e.aShelf), id(missingID))
			e.sameAsMissing("B's location under A's", func(ref string) *httptest.ResponseRecorder {
				return e.postForm(e.bCookie, "/admin/locations/edit/"+id(e.bLoc), url.Values{"name": {"Bolt cellar"}, "parent_id": {ref}})
			}, id(e.aGarage), id(missingID))
		},
		"POST /admin/locations/delete/{id}":           idRoute(http.MethodPost, "/admin/locations/delete/{id}", loc),
		"POST /admin/locations/remove/{id}":           idRoute(http.MethodPost, "/admin/locations/remove/{id}", loc),
		"POST /admin/locations/archive/{id}":          idRoute(http.MethodPost, "/admin/locations/archive/{id}", loc),
		"POST /admin/locations/restore/{id}":          idRoute(http.MethodPost, "/admin/locations/restore/{id}", loc),
		"POST /admin/locations/permanent-delete/{id}": idRoute(http.MethodPost, "/admin/locations/permanent-delete/{id}", loc),
		"POST /admin/locations/move": func(e *isoEnv) {
			e.sameAsMissing("move A's location", func(ref string) *httptest.ResponseRecorder {
				return e.postForm(e.bCookie, "/admin/locations/move", url.Values{"location_id": {ref}, "parent_id": {id(e.bLoc)}})
			}, id(e.aShelf), id(missingID))
			e.sameAsMissing("move B's location under A's", func(ref string) *httptest.ResponseRecorder {
				return e.postForm(e.bCookie, "/admin/locations/move", url.Values{"location_id": {id(e.bLoc)}, "parent_id": {ref}})
			}, id(e.aGarage), id(missingID))
		},

		"POST /admin/drawers/new": func(e *isoEnv) {
			e.sameAsMissing("drawer in A's array", func(ref string) *httptest.ResponseRecorder {
				return e.postForm(e.bCookie, "/admin/drawers/new", url.Values{"array_id": {ref}, "row": {"1"}, "col": {"1"}, "name": {"B drawer"}})
			}, id(e.aGarage), id(missingID))
		},
		"POST /admin/drawers/edit/{id}": func(e *isoEnv) {
			e.sameAsMissing("edit A's drawer", e.byID(http.MethodPost, "/admin/drawers/edit/{id}", url.Values{"name": {"hijacked"}}), id(e.aDrawer), id(missingID))
			e.sameAsMissing("B's drawer into A's location", func(ref string) *httptest.ResponseRecorder {
				return e.postForm(e.bCookie, "/admin/drawers/edit/"+id(e.bDrawer), url.Values{"name": {"Bolt drawer"}, "parent_id": {ref}})
			}, id(e.aGarage), id(missingID))
		},
		"POST /admin/drawers/remove/{id}": idRoute(http.MethodPost, "/admin/drawers/remove/{id}", drawer),
		"POST /admin/drawers/place": func(e *isoEnv) {
			// A's sub-location of A's grid (no cell yet) answers B like a missing one,
			// as a form post and as a script's JSON request.
			e.sameAsMissing("place A's location", func(ref string) *httptest.ResponseRecorder {
				return e.postForm(e.bCookie, "/admin/drawers/place", url.Values{"location_id": {ref}, "row": {"1"}, "col": {"1"}})
			}, id(e.aShelf), id(missingID))
			e.sameAsMissing("place A's location (JSON)", func(ref string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, "/admin/drawers/place", strings.NewReader(url.Values{"location_id": {ref}, "row": {"1"}, "col": {"1"}}.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Set("Accept", "application/json")
				req.Header.Set("X-CSRF-Token", isoCSRF)
				req.AddCookie(&http.Cookie{Name: "csrf", Value: isoCSRF})
				req.AddCookie(e.bCookie)
				rec := httptest.NewRecorder()
				e.mux.ServeHTTP(rec, req)
				return rec
			}, id(e.aDrawer), id(missingID))
			// B's own drawer into B's own free cell works.
			rec := e.postForm(e.bCookie, "/admin/drawers/place", url.Values{"location_id": {id(e.bDrawer)}, "row": {"0"}, "col": {"0"}})
			if rec.Code != http.StatusSeeOther || !strings.Contains(flashOf(rec), "toast.drawer.placed") {
				e.t.Errorf("B placing B's drawer: %d %q", rec.Code, flashOf(rec))
			}
			e.checkAUnchanged("B places B's drawer")
		},
		"POST /admin/drawers/move": func(e *isoEnv) {
			e.sameAsMissing("move A's drawer", func(ref string) *httptest.ResponseRecorder {
				return e.postForm(e.bCookie, "/admin/drawers/move", url.Values{"drawer_id": {ref}, "row": {"1"}, "col": {"1"}})
			}, id(e.aDrawer), id(missingID))
		},

		"GET /admin/tags": func(e *isoEnv) {
			e.listShowsNothingOfA("tags", e.get(e.bCookie, "/admin/tags?show_removed=1"), http.StatusOK, "Bolt tag")
			e.sameAsMissing("tags ?edit=", e.byID(http.MethodGet, "/admin/tags?edit={id}", nil), id(e.aTag), id(missingID))
		},
		"POST /admin/tags/new": func(e *isoEnv) {
			// Tag names are per user: B may have a "Zebra tag" too.
			rec := e.postForm(e.bCookie, "/admin/tags/new", url.Values{"name": {"Zebra tag"}})
			if rec.Code != http.StatusSeeOther {
				e.t.Errorf("B cannot have a tag named like A's: %d %s", rec.Code, rec.Body.String())
			}
			e.checkAUnchanged("tag with A's name")
			if got, err := e.s.db.GetTagByName(e.b.ID, "Zebra tag"); err != nil || got.ID == e.aTag {
				e.t.Errorf("B's Zebra tag: %+v %v", got, err)
			}
		},
		"POST /admin/tags/edit/{id}": func(e *isoEnv) {
			e.sameAsMissing("edit A's tag", e.byID(http.MethodPost, "/admin/tags/edit/{id}", url.Values{"name": {"hijacked"}}), id(e.aTag), id(missingID))
		},
		"POST /admin/tags/delete/{id}":           idRoute(http.MethodPost, "/admin/tags/delete/{id}", tag),
		"POST /admin/tags/remove/{id}":           idRoute(http.MethodPost, "/admin/tags/remove/{id}", tag),
		"POST /admin/tags/archive/{id}":          idRoute(http.MethodPost, "/admin/tags/archive/{id}", tag),
		"POST /admin/tags/restore/{id}":          idRoute(http.MethodPost, "/admin/tags/restore/{id}", tag),
		"POST /admin/tags/permanent-delete/{id}": idRoute(http.MethodPost, "/admin/tags/permanent-delete/{id}", tag),

		"GET /admin/shortener": func(e *isoEnv) {
			e.listShowsNothingOfA("short links", e.get(e.bCookie, "/admin/shortener?show_removed=1"), http.StatusOK, "boltlink")
			e.sameAsMissing("short links ?edit=", e.byID(http.MethodGet, "/admin/shortener?edit={id}", nil), id(e.aLink), id(missingID))
		},
		"POST /admin/shortener/new": func(e *isoEnv) {
			// Slugs are public URLs and one namespace: B cannot take A's
			// slug, and learns that it is taken (as any visitor can, by
			// opening /s/<slug>). Nothing of A's changes.
			rec := e.postForm(e.bCookie, "/admin/shortener/new", url.Values{"slug": {e.aLinkSlug}, "url": {"https://b.example/"}})
			if !strings.Contains(flashOf(rec), "toast.link.slug_exists") {
				e.t.Errorf("B took A's slug: %d %s %q", rec.Code, rec.Header().Get("Location"), flashOf(rec))
			}
			e.checkAUnchanged("B's link with A's slug")
		},
		"POST /admin/shortener/edit/{id}": func(e *isoEnv) {
			e.sameAsMissing("edit A's link", e.byID(http.MethodPost, "/admin/shortener/edit/{id}", url.Values{"slug": {"hijack"}, "url": {"https://evil.example/"}}), id(e.aLink), id(missingID))
		},
		"POST /admin/shortener/delete/{id}":           idRoute(http.MethodPost, "/admin/shortener/delete/{id}", link),
		"POST /admin/shortener/remove/{id}":           idRoute(http.MethodPost, "/admin/shortener/remove/{id}", link),
		"POST /admin/shortener/archive/{id}":          idRoute(http.MethodPost, "/admin/shortener/archive/{id}", link),
		"POST /admin/shortener/restore/{id}":          idRoute(http.MethodPost, "/admin/shortener/restore/{id}", link),
		"POST /admin/shortener/permanent-delete/{id}": idRoute(http.MethodPost, "/admin/shortener/permanent-delete/{id}", link),
		"POST /admin/shortener/slug-length": func(e *isoEnv) {
			before := e.s.cfg.Slugs.Length
			rec := e.postForm(e.bCookie, "/admin/shortener/slug-length", url.Values{"slug_length": {"12"}})
			if rec.Code != http.StatusForbidden || e.s.cfg.Slugs.Length != before {
				e.t.Errorf("B changed the global slug length: %d, length %d", rec.Code, e.s.cfg.Slugs.Length)
			}
			if body := e.get(e.bCookie, "/admin/shortener").Body.String(); strings.Contains(body, "/admin/shortener/slug-length") {
				e.t.Errorf("the slug length control is shown to B")
			}
			if body := e.get(e.aCookie, "/admin/shortener").Body.String(); !strings.Contains(body, "/admin/shortener/slug-length") {
				e.t.Errorf("the slug length control is not shown to the owner")
			}
		},

		"GET /admin/qr/{slug}": func(e *isoEnv) {
			e.sameAsMissing("QR of A's slug", e.byID(http.MethodGet, "/admin/qr/{id}", nil), e.aSlug, "nosuchslug")
			if rec := e.get(e.bCookie, "/admin/qr/"+e.bSlug); rec.Code != http.StatusOK {
				e.t.Errorf("B's own QR: %d", rec.Code)
			}
		},
		"GET /admin/print": func(e *isoEnv) {
			e.listShowsNothingOfA("print page", e.get(e.bCookie, "/admin/print"), http.StatusOK, "Bolt wrench")
		},
		"GET /admin/labels/describe": func(e *isoEnv) {
			e.listShowsNothingOfA("label describe", e.get(e.bCookie, "/admin/labels/describe"), http.StatusOK)
		},
		"POST /admin/labels/preview": func(e *isoEnv) {
			calls := len(e.service.Calls())
			e.sameAsMissing("preview A's item", func(ref string) *httptest.ResponseRecorder {
				n, _ := strconv.ParseInt(ref, 10, 64)
				return e.postJSON(e.bCookie, "/admin/labels/preview", map[string]any{"items": []map[string]any{{"id": n}}})
			}, id(e.aItem), id(missingID))
			e.noServiceCalls("preview", calls)
		},
		"POST /admin/labels/print": func(e *isoEnv) {
			calls := len(e.service.Calls())
			e.sameAsMissing("print A's item", func(ref string) *httptest.ResponseRecorder {
				n, _ := strconv.ParseInt(ref, 10, 64)
				return e.postJSON(e.bCookie, "/admin/labels/print", map[string]any{"items": []map[string]any{{"id": e.bItem}, {"id": n}}})
			}, id(e.aItem), id(missingID))
			e.noServiceCalls("print", calls)
		},
		"GET /admin/labels/job": func(e *isoEnv) {
			e.sameAsMissing("A's print job", e.byID(http.MethodGet, "/admin/labels/job?target=home&id={id}", nil), e.aJob, "nosuchjob")
			if rec := e.get(e.aCookie, "/admin/labels/job?target=home&id="+e.aJob); !strings.Contains(rec.Body.String(), `"ok":true`) {
				e.t.Errorf("A cannot follow A's own job: %s", rec.Body.String())
			}
		},

		"GET /admin/found": func(e *isoEnv) {
			e.listShowsNothingOfA("found reports", e.get(e.bCookie, "/admin/found"), http.StatusOK)
			if body := e.get(e.aCookie, "/admin/found").Body.String(); !strings.Contains(body, "zebra found on the bus") {
				e.t.Errorf("A does not see A's own report")
			}
		},
		"POST /admin/found/delete/{id}": func(e *isoEnv) {
			e.sameAsMissing("delete A's report", e.byID(http.MethodPost, "/admin/found/delete/{id}", nil), id(e.aReport), id(missingID))
		},
		"POST /admin/found/handled/{id}": func(e *isoEnv) {
			// B marking A's report handled (or open) answers as on a missing
			// report and leaves A's report open; A's own count is untouched.
			for _, v := range []string{"1", "0"} {
				e.sameAsMissing("mark A's report handled="+v, e.byID(http.MethodPost, "/admin/found/handled/{id}", url.Values{"handled": {v}}), id(e.aReport), id(missingID))
			}
			if n, _ := e.s.db.CountOpenFoundReports(1); n != 1 {
				e.t.Errorf("A's open reports: %d, want 1", n)
			}
		},

		// MCP: TestMCPIsolation goes through every tool.
		"POST /mcp": func(e *isoEnv) {
			rec := e.request(nil, http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), "application/json")
			if rec.Code != http.StatusUnauthorized {
				e.t.Errorf("MCP without a key: %d", rec.Code)
			}
		},
		"GET /mcp": func(e *isoEnv) {
			e.listShowsNothingOfA("GET /mcp", e.get(e.bCookie, "/mcp"), http.StatusMethodNotAllowed)
		},
		"DELETE /mcp": func(e *isoEnv) {
			e.listShowsNothingOfA("DELETE /mcp", e.request(e.bCookie, http.MethodDelete, "/mcp", nil, ""), http.StatusMethodNotAllowed)
		},

		// Public pages: B gets exactly what a guest gets.
		"GET /s/{slug}": func(e *isoEnv) {
			e.guestViewOnly("/s/" + e.aSlug)
			// The owner's "view as finder" is the owner's alone: B asking for
			// it gets exactly the guest page (no preview note, no owner link).
			e.guestViewOnly("/s/" + e.aSlug + "?as=guest")
			e.guestViewOnly("/s/" + e.aLinkSlug)
			e.removedIsGone("/s/"+e.aLinkSlug, func(state string) {
				switch state {
				case "removed":
					_ = e.s.db.SoftRemoveLink(1, e.aLink)
				default:
					_ = e.s.db.RestoreLink(1, e.aLink)
				}
			})
		},
		"GET /S/{slug}": func(e *isoEnv) {
			e.guestViewOnly("/S/" + e.aSlug)
		},
		"GET /{path...}": func(e *isoEnv) {
			garage, _ := e.s.db.GetLocation(1, e.aGarage)
			e.guestViewOnly("/" + garage.Slug)
			itemPage := "/" + garage.Slug + "/" + e.aSlug
			e.guestViewOnly(itemPage)
			if body := e.get(e.bCookie, itemPage).Body.String(); strings.Contains(body, "ZEBRA-SN-1") || strings.Contains(body, "/admin/items/edit/") {
				e.t.Errorf("B sees A's item record or admin controls on its public page")
			}
			if body := e.get(e.bCookie, "/"+garage.Slug).Body.String(); strings.Contains(body, "Zebra wrench") || strings.Contains(body, "Zebra shelf") {
				e.t.Errorf("B sees the contents of A's location")
			}
			e.removedIsGone(itemPage, func(state string) {
				switch state {
				case "removed":
					_ = e.s.db.SoftRemoveItem(1, e.aItem)
				default:
					_ = e.s.db.RestoreItem(1, e.aItem)
				}
			})
		},
		"POST /found/{slug}": func(e *isoEnv) {
			// Anyone, B included, may report finding A's item; the report
			// is A's, and B does not see it.
			rec := e.postForm(e.bCookie, "/found/"+e.aSlug, url.Values{"message": {"found it at the gym"}})
			if rec.Code != http.StatusSeeOther {
				e.t.Fatalf("found report: %d", rec.Code)
			}
			reports, _ := e.s.db.ListFoundReports(1, 10)
			if len(reports) != 2 || reports[0].Message != "found it at the gym" || reports[0].UserID != 1 {
				e.t.Errorf("the report did not go to A: %+v", reports)
			}
			if mine, _ := e.s.db.ListFoundReports(e.b.ID, 10); len(mine) != 0 {
				e.t.Errorf("B got a report about A's item: %+v", mine)
			}
			e.baseline = e.snapshotA() // the new report is A's, as it should be
			e.listShowsNothingOfA("B's found reports", e.get(e.bCookie, "/admin/found"), http.StatusOK)
			// Step 2 of the finder's page goes by the report's follow-up
			// token only: B naming A's older report by its id changes nothing.
			e.postForm(e.bCookie, "/found/"+e.aSlug, url.Values{"report": {strconv.FormatInt(e.aReport, 10)}, "message": {"zebra rewrite"}})
			if older, _ := e.s.db.ListFoundReports(1, 10); len(older) < 2 || older[len(older)-1].Message != "zebra found on the bus" {
				e.t.Errorf("a report id was taken for a follow-up token: %+v", older)
			}
			e.baseline = e.snapshotA()
		},
	}
}

func (e *isoEnv) noServiceCalls(what string, before int) {
	e.t.Helper()
	for _, call := range e.service.Calls()[before:] {
		if call.Op == "preview" || call.Op == "print" {
			var body struct {
				Entries []map[string]any `json:"entries"`
			}
			_ = json.Unmarshal(call.Body, &body)
			if strings.Contains(strings.ToLower(string(call.Body)), marker) {
				e.t.Errorf("%s: A's item was sent to the label service: %s", what, call.Body)
			}
		}
	}
}

// guestViewOnly checks that B, signed in, gets the same answer for a public
// URL of A's as a visitor who is not signed in.
func (e *isoEnv) guestViewOnly(path string) {
	e.t.Helper()
	guest := e.get(nil, path)
	asB := e.get(e.bCookie, path)
	if guest.Code != asB.Code || guest.Header().Get("Location") != asB.Header().Get("Location") || guest.Body.String() != asB.Body.String() {
		e.t.Errorf("%s: B gets something else than a guest (%d vs %d):\nB: %.400s\nguest: %.400s", path, asB.Code, guest.Code, asB.Body.String(), guest.Body.String())
	}
	if strings.Contains(asB.Body.String(), "/admin/logout") {
		e.t.Errorf("%s: B gets the admin chrome on A's page", path)
	}
	e.checkAUnchanged(path)
}

// removedIsGone soft-removes A's row (as A), checks B gets the guest's 404,
// and restores it.
func (e *isoEnv) removedIsGone(path string, set func(state string)) {
	e.t.Helper()
	set("removed")
	// A removed row answers B exactly like a URL that never existed.
	missing := e.get(e.bCookie, "/s/nosuchslug")
	asB := e.get(e.bCookie, path)
	if asB.Code != http.StatusNotFound || asB.Body.String() != missing.Body.String() {
		e.t.Errorf("%s: B sees A's removed row: %d\n%s", path, asB.Code, firstDifference(asB.Body.String(), missing.Body.String()))
	}
	if asA := e.get(e.aCookie, path); asA.Code == http.StatusNotFound {
		e.t.Errorf("%s: A cannot see A's own removed row", path)
	}
	set("active")
	e.baseline = e.snapshotA() // A's own remove/restore touched updated_at
}

func TestEveryRouteHasAnIsolationCase(t *testing.T) {
	e := newIsoEnv(t)
	cases := routeCases()
	registered := map[string]bool{}
	for _, pattern := range e.mux.patterns {
		registered[pattern] = true
		if cases[pattern] == nil {
			t.Errorf("route %q has no multi-user isolation case in routeCases(): add one", pattern)
		}
	}
	for pattern := range cases {
		if !registered[pattern] {
			t.Errorf("routeCases() has a case for %q, which is not registered", pattern)
		}
	}
	if len(registered) != len(cases) {
		t.Errorf("%d routes registered, %d cases", len(registered), len(cases))
	}
	t.Logf("%d routes registered, %d isolation cases", len(registered), len(cases))
}

func TestRoutesKeepUsersApart(t *testing.T) {
	e := newIsoEnv(t)
	cases := routeCases()
	patterns := append([]string(nil), e.mux.patterns...)
	sort.Strings(patterns)
	// Logging out and the public found report run last: one ends a
	// session, the other adds a row of A's on purpose.
	last := map[string]bool{"POST /admin/logout": true, "POST /found/{slug}": true}
	ordered := []string{}
	for _, p := range patterns {
		if !last[p] {
			ordered = append(ordered, p)
		}
	}
	ordered = append(ordered, "POST /admin/logout", "POST /found/{slug}")
	for _, pattern := range ordered {
		run := cases[pattern]
		if run == nil {
			continue // reported by TestEveryRouteHasAnIsolationCase
		}
		t.Run(pattern, func(t *testing.T) {
			e.t = t
			run(e)
		})
	}
	// B's own things still work after all of that.
	e.t = t
	if item, err := e.s.db.GetItem(e.b.ID, e.bItem); err != nil || item.LocationID.Int64 != e.bLoc {
		t.Errorf("B's item: %+v %v", item, err)
	}
}

// ---------------------------------------------------------------------------
// MCP
// ---------------------------------------------------------------------------

func (e *isoEnv) mcpCall(key, tool string, args map[string]any) (string, bool) {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	e.s.handleMCP(rec, req)
	var decoded struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error *mcpError `json:"error"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &decoded) != nil || decoded.Error != nil {
		e.t.Fatalf("%s: %d %s", tool, rec.Code, rec.Body.String())
	}
	text := ""
	if len(decoded.Result.Content) > 0 {
		text = decoded.Result.Content[0].Text
	}
	return text, decoded.Result.IsError
}

// mcpSame calls a tool as B with args aimed at A's row and at a missing
// one; the answers must match once the reference itself is blanked out.
func (e *isoEnv) mcpSame(what, tool string, args func(ref any) map[string]any, aRef, missingRef any) {
	e.t.Helper()
	missText, missErr := e.mcpCall(userBKey, tool, args(missingRef))
	gotText, gotErr := e.mcpCall(userBKey, tool, args(aRef))
	e.checkAUnchanged(what)
	if gotErr != missErr || normalise(gotText, fmt.Sprint(aRef)) != normalise(missText, fmt.Sprint(missingRef)) {
		e.t.Errorf("%s: A's row (error %v): %s\nmissing row (error %v): %s", what, gotErr, gotText, missErr, missText)
	}
	for _, text := range []string{normalise(gotText, fmt.Sprint(aRef)), missText} {
		if strings.Contains(strings.ToLower(text), marker) || strings.Contains(strings.ToLower(text), strings.ToLower(e.aSlug)) {
			e.t.Errorf("%s: the answer mentions something of A's: %s", what, text)
		}
	}
}

func (e *isoEnv) mcpList(what, tool string, args map[string]any, want ...string) {
	e.t.Helper()
	text, isErr := e.mcpCall(userBKey, tool, args)
	if isErr {
		e.t.Errorf("%s: %s", what, text)
	}
	if strings.Contains(strings.ToLower(text), marker) {
		e.t.Errorf("%s: shows something of A's: %s", what, text)
	}
	for _, w := range want {
		if !strings.Contains(text, w) {
			e.t.Errorf("%s: B's own %q is missing: %s", what, w, text)
		}
	}
	e.checkAUnchanged(what)
}

func mcpCases() map[string]func(e *isoEnv) {
	num := func(ref any) any {
		if n, ok := ref.(int64); ok {
			return float64(n)
		}
		return ref
	}
	byID := func(extra map[string]any) func(ref any) map[string]any {
		return func(ref any) map[string]any {
			args := map[string]any{"id": num(ref)}
			for k, v := range extra {
				args[k] = v
			}
			return args
		}
	}
	lifecycle := func(tool string, aRef func(e *isoEnv) int64) func(e *isoEnv) {
		return func(e *isoEnv) {
			for _, action := range []string{"remove", "archive", "restore", "permanent"} {
				e.mcpSame(tool+" "+action, tool, byID(map[string]any{"action": action}), aRef(e), int64(missingID))
			}
		}
	}
	return map[string]func(e *isoEnv){
		"overview": func(e *isoEnv) {
			e.mcpList("overview", "overview", map[string]any{}, "Bolt cellar", "Bolt tag")
			text, _ := e.mcpCall(userBKey, "overview", map[string]any{})
			var o struct {
				Items struct {
					Total int `json:"total"`
				} `json:"items"`
			}
			_ = json.Unmarshal([]byte(text), &o)
			if o.Items.Total != 1 {
				e.t.Errorf("overview counts %d items for B, want 1", o.Items.Total)
			}
		},
		"list_items": func(e *isoEnv) {
			e.mcpList("list_items", "list_items", map[string]any{"show_removed": true, "detail": true}, "Bolt wrench")
			e.mcpList("list_items search", "list_items", map[string]any{"query": "wrench"}, "Bolt wrench")
			e.mcpSame("list_items in A's location", "list_items", func(ref any) map[string]any { return map[string]any{"location": num(ref)} }, e.aGarage, int64(missingID))
			e.mcpSame("list_items in A's location by name", "list_items", func(ref any) map[string]any { return map[string]any{"location": ref} }, "Zebra garage", "Qqqqq garage")
			e.mcpSame("list_items with A's tag", "list_items", func(ref any) map[string]any { return map[string]any{"tag": ref} }, "Zebra tag", "Qqqqq tag")
		},
		"get_item": func(e *isoEnv) {
			e.mcpSame("get_item id", "get_item", byID(nil), e.aItem, int64(missingID))
			e.mcpSame("get_item name", "get_item", func(ref any) map[string]any { return map[string]any{"name": ref} }, "Zebra wrench", "Qqqqq wrench")
			e.mcpSame("get_item slug", "get_item", func(ref any) map[string]any { return map[string]any{"slug": ref} }, e.aSlug, "nosuchslug")
		},
		"create_item": func(e *isoEnv) {
			e.mcpSame("create_item in A's location", "create_item", func(ref any) map[string]any {
				return map[string]any{"name": "B new", "location": num(ref)}
			}, e.aGarage, int64(missingID))
			e.mcpSame("create_item in A's location by name", "create_item", func(ref any) map[string]any {
				return map[string]any{"name": "B new", "location": ref}
			}, "Zebra garage", "Qqqqq garage")
			e.mcpSame("create_item with A's tag", "create_item", func(ref any) map[string]any {
				return map[string]any{"name": "B new", "tags": []any{ref}}
			}, "Zebra tag", "Qqqqq tag")
			e.mcpSame("create_item with A's tag id", "create_item", func(ref any) map[string]any {
				return map[string]any{"name": "B new", "tag_ids": []any{num(ref)}}
			}, e.aTag, int64(missingID))
		},
		"update_item": func(e *isoEnv) {
			e.mcpSame("update_item A's", "update_item", byID(map[string]any{"name": "hijacked"}), e.aItem, int64(missingID))
			e.mcpSame("update_item B's into A's location", "update_item", func(ref any) map[string]any {
				return map[string]any{"id": float64(e.bItem), "location_id": num(ref)}
			}, e.aGarage, int64(missingID))
			e.mcpSame("update_item B's with A's tag id", "update_item", func(ref any) map[string]any {
				return map[string]any{"id": float64(e.bItem), "tag_ids": []any{num(ref)}}
			}, e.aTag, int64(missingID))
			e.mcpSame("update_item B's add A's tag", "update_item", func(ref any) map[string]any {
				return map[string]any{"id": float64(e.bItem), "add_tags": []any{ref}}
			}, "Zebra tag", "Qqqqq tag")
		},
		"move_items": func(e *isoEnv) {
			e.mcpSame("move_items A's", "move_items", func(ref any) map[string]any {
				return map[string]any{"ids": []any{num(ref)}, "location_id": float64(e.bLoc)}
			}, e.aItem, int64(missingID))
			e.mcpSame("move_items into A's location", "move_items", func(ref any) map[string]any {
				return map[string]any{"ids": []any{float64(e.bItem)}, "location": num(ref)}
			}, e.aGarage, int64(missingID))
		},
		"delete_item": lifecycle("delete_item", func(e *isoEnv) int64 { return e.aItem }),
		"list_locations": func(e *isoEnv) {
			e.mcpList("list_locations", "list_locations", map[string]any{"show_removed": true}, "Bolt cellar")
			e.mcpList("list_locations query", "list_locations", map[string]any{"query": "garage"})
		},
		"create_location": func(e *isoEnv) {
			e.mcpSame("create_location under A's", "create_location", func(ref any) map[string]any {
				return map[string]any{"name": "B sub", "parent_id": num(ref)}
			}, e.aGarage, int64(missingID))
		},
		"update_location": func(e *isoEnv) {
			e.mcpSame("update_location A's", "update_location", byID(map[string]any{"name": "hijacked"}), e.aShelf, int64(missingID))
			e.mcpSame("update_location B's under A's", "update_location", func(ref any) map[string]any {
				return map[string]any{"id": float64(e.bLoc), "parent": num(ref)}
			}, e.aGarage, int64(missingID))
		},
		"delete_location": lifecycle("delete_location", func(e *isoEnv) int64 { return e.aShelf }),
		"list_tags": func(e *isoEnv) {
			e.mcpList("list_tags", "list_tags", map[string]any{"show_removed": true}, "Bolt tag")
		},
		"create_tag": func(e *isoEnv) {
			text, isErr := e.mcpCall(userBKey, "create_tag", map[string]any{"name": "Bolt tag two"})
			if isErr {
				e.t.Errorf("create_tag: %s", text)
			}
			e.checkAUnchanged("create_tag")
		},
		"update_tag": func(e *isoEnv) {
			e.mcpSame("update_tag A's", "update_tag", byID(map[string]any{"name": "hijacked"}), e.aTag, int64(missingID))
		},
		"delete_tag": lifecycle("delete_tag", func(e *isoEnv) int64 { return e.aTag }),
		"list_label_printers": func(e *isoEnv) {
			e.mcpList("list_label_printers", "list_label_printers", map[string]any{}, "home")
		},
		"preview_item_label": func(e *isoEnv) {
			calls := len(e.service.Calls())
			e.mcpSame("preview A's item", "preview_item_label", byID(nil), e.aItem, int64(missingID))
			e.mcpSame("preview A's item by name", "preview_item_label", func(ref any) map[string]any { return map[string]any{"name": ref} }, "Zebra wrench", "Qqqqq wrench")
			e.mcpSame("preview A's items", "preview_item_label", func(ref any) map[string]any { return map[string]any{"ids": []any{float64(e.bItem), num(ref)}} }, e.aItem, int64(missingID))
			e.noServiceCalls("preview_item_label", calls)
		},
		"print_item_label": func(e *isoEnv) {
			calls := len(e.service.Calls())
			e.mcpSame("print A's item", "print_item_label", byID(nil), e.aItem, int64(missingID))
			e.mcpSame("print A's item by slug", "print_item_label", func(ref any) map[string]any { return map[string]any{"slug": ref} }, e.aSlug, "nosuchslug")
			e.mcpSame("print A's items", "print_item_label", func(ref any) map[string]any { return map[string]any{"ids": []any{float64(e.bItem), num(ref)}} }, e.aItem, int64(missingID))
			e.noServiceCalls("print_item_label", calls)
		},
	}
}

func TestEveryMCPToolHasAnIsolationCase(t *testing.T) {
	cases := mcpCases()
	tools := map[string]bool{}
	for _, def := range mcpTools() {
		name := def["name"].(string)
		tools[name] = true
		if cases[name] == nil {
			t.Errorf("MCP tool %q has no multi-user isolation case in mcpCases(): add one", name)
		}
	}
	for name := range (&Server{}).mcpHandlers() {
		if !tools[name] {
			t.Errorf("MCP handler %q is not in mcpTools()", name)
		}
	}
	for name := range cases {
		if !tools[name] {
			t.Errorf("mcpCases() has a case for %q, which is no tool", name)
		}
	}
	t.Logf("%d MCP tools, %d isolation cases", len(tools), len(cases))
}

func TestMCPIsolation(t *testing.T) {
	e := newIsoEnv(t)
	cases := mcpCases()
	names := make([]string, 0, len(cases))
	for name := range cases {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			e.t = t
			cases[name](e)
		})
	}
	// The owner's shared key still sees the owner's things.
	e.t = t
	if text, _ := e.mcpCall("test-key", "get_item", map[string]any{"id": float64(e.aItem)}); !strings.Contains(text, "Zebra wrench") {
		t.Errorf("the shared key no longer reaches the owner's items: %s", text)
	}
}

// flashOf returns the toast an answer queued (the solis_flash cookie), "" if none.
func flashOf(rec *httptest.ResponseRecorder) string {
	for _, c := range rec.Result().Cookies() {
		if c.Name == flashCookie {
			v, _ := url.QueryUnescape(c.Value)
			return v
		}
	}
	return ""
}

// firstDifference shows where two answers part.
func firstDifference(a, b string) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	from := max(0, i-150)
	return fmt.Sprintf("A's:     …%s…\nmissing: …%s…", a[from:min(len(a), i+150)], b[from:min(len(b), i+150)])
}

// ---------------------------------------------------------------------------
// Who is signed in
// ---------------------------------------------------------------------------

// emailAccess stands in for the Cloudflare Access verifier: the token is
// the verified email itself, and "forged" is a token that fails.
type emailAccess struct{}

func (emailAccess) Email(r *http.Request) (string, error) {
	token := r.Header.Get("Cf-Access-Jwt-Assertion")
	if token == "forged" {
		return "", fmt.Errorf("bad token")
	}
	return token, nil
}

// whoAmI asks /admin as the request's user and returns the sidebar's name,
// or the status when the page was not served.
func whoAmI(e *isoEnv, accessEmail string, cookie *http.Cookie) (string, *httptest.ResponseRecorder) {
	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	if accessEmail != "" {
		req.Header.Set("Cf-Access-Jwt-Assertion", accessEmail)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	m := regexp.MustCompile(`data-user-name>([^<]*)<`).FindStringSubmatch(rec.Body.String())
	if rec.Code != http.StatusOK || m == nil {
		return "", rec
	}
	return m[1], rec
}

func TestAccessSignInMapsEmailToUser(t *testing.T) {
	e := newIsoEnv(t)
	e.s.access = emailAccess{}

	for _, tc := range []struct{ email, want string }{
		{userAEmail, "Anna Zebra"},
		{userBEmail, "Bea"},
		{"B@Example.COM", "Bea"}, // case does not matter
	} {
		name, rec := whoAmI(e, tc.email, nil)
		if name != tc.want {
			t.Errorf("Access %s: signed in as %q (%d), want %q", tc.email, name, rec.Code, tc.want)
		}
		// The session it set is that user's.
		var session *http.Cookie
		for _, c := range rec.Result().Cookies() {
			if c.Name == "session" {
				session = c
			}
		}
		if session == nil {
			t.Fatalf("Access %s: no session cookie", tc.email)
		}
		if got, _ := whoAmI(e, "", session); got != tc.want {
			t.Errorf("Access %s: the session belongs to %q", tc.email, got)
		}
	}

	// A valid token outranks a session of somebody else in the same browser.
	if name, _ := whoAmI(e, userBEmail, e.aCookie); name != "Bea" {
		t.Errorf("Access as B with A's session: signed in as %q", name)
	}

	// An email Access lets through that is no user here is refused, even
	// with a session of somebody else.
	for _, cookie := range []*http.Cookie{nil, e.aCookie} {
		_, rec := whoAmI(e, "stranger@example.com", cookie)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "not set up") {
			t.Errorf("unknown Access email: %d %s", rec.Code, rec.Body.String())
		}
	}
	// So is a forged token: no session is made from it.
	if _, rec := whoAmI(e, "forged", nil); rec.Code != http.StatusSeeOther {
		t.Errorf("forged Access token: %d, want the login redirect", rec.Code)
	}
	// The login page refuses an unknown email too, instead of offering the
	// password form.
	req := httptest.NewRequest(http.MethodGet, "/admin/login", nil)
	req.Header.Set("Cf-Access-Jwt-Assertion", "stranger@example.com")
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("login page with an unknown Access email: %d", rec.Code)
	}
	e.checkAUnchanged("sign-ins")
}

// A user dropped from [[users]] keeps her rows but can no longer sign in.
func TestAccessSignInNeedsAConfiguredUser(t *testing.T) {
	e := newIsoEnv(t)
	e.s.access = emailAccess{}
	e.s.cfg.Users = e.s.cfg.Users[:1]
	if _, rec := whoAmI(e, userBEmail, nil); rec.Code != http.StatusForbidden {
		t.Errorf("removed user signed in: %d", rec.Code)
	}
}

// Without [[users]] there is only the owner, as before: any email Access
// lets through ([admin.cloudflare_access] emails decides) is the owner.
func TestAccessSignInWithoutUsersIsTheOwner(t *testing.T) {
	s := webTestServer(t, nil)
	s.access = emailAccess{}
	e := &isoEnv{t: t, s: s, mux: s.routes()}
	_, rec := whoAmI(e, "owner@example.com", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner via Access: %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "/admin/shortener") {
		t.Errorf("owner page not served")
	}
}

func TestPasswordSignsInTheOwner(t *testing.T) {
	e := newIsoEnv(t)
	form := url.Values{"username": {"admin"}, "password": {testPassword}}
	rec := e.postForm(nil, "/admin/login", form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	var session *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "session" {
			session = c
		}
	}
	if session == nil {
		t.Fatal("no session cookie")
	}
	if id, ok := e.s.sessions.User(session.Value); !ok || id != db.OwnerID {
		t.Errorf("password session is user %d, want the owner", id)
	}
	if name, _ := whoAmI(e, "", session); name != "Anna Zebra" {
		t.Errorf("password signed in as %q", name)
	}
}

func TestMCPKeysMapToUsers(t *testing.T) {
	e := newIsoEnv(t)
	e.s.mcpAccess = emailAccess{}

	call := func(set func(*http.Request)) (*httptest.ResponseRecorder, string) {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_items","arguments":{}}}`
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		set(req)
		rec := httptest.NewRecorder()
		e.s.handleMCP(rec, req)
		return rec, rec.Body.String()
	}
	for _, tc := range []struct {
		name   string
		set    func(*http.Request)
		code   int
		want   string // an item only that user has
		absent string
	}{
		{"shared key is the owner", func(r *http.Request) { r.Header.Set("Authorization", "Bearer test-key") }, 200, "Zebra wrench", "Bolt wrench"},
		{"shared key as X-API-Key", func(r *http.Request) { r.Header.Set("X-API-Key", "test-key") }, 200, "Zebra wrench", "Bolt wrench"},
		{"Basic auth is the owner", func(r *http.Request) { r.SetBasicAuth("admin", testPassword) }, 200, "Zebra wrench", "Bolt wrench"},
		{"B's own key is B", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+userBKey) }, 200, "Bolt wrench", "Zebra wrench"},
		{"B's own key as X-API-Key", func(r *http.Request) { r.Header.Set("X-API-Key", userBKey) }, 200, "Bolt wrench", "Zebra wrench"},
		{"Access as A", func(r *http.Request) { r.Header.Set("Cf-Access-Jwt-Assertion", userAEmail) }, 200, "Zebra wrench", "Bolt wrench"},
		{"Access as B", func(r *http.Request) { r.Header.Set("Cf-Access-Jwt-Assertion", userBEmail) }, 200, "Bolt wrench", "Zebra wrench"},
		{"Access, unknown email", func(r *http.Request) { r.Header.Set("Cf-Access-Jwt-Assertion", "stranger@example.com") }, 403, "", "wrench"},
		{"wrong key", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+strings.Repeat("x", 40)) }, 401, "", "wrench"},
		{"prefix of B's key", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+userBKey[:39]) }, 401, "", "wrench"},
	} {
		rec, body := call(tc.set)
		if rec.Code != tc.code || !strings.Contains(body, tc.want) || strings.Contains(body, tc.absent) {
			t.Errorf("%s: %d %s", tc.name, rec.Code, body)
		}
	}
}
