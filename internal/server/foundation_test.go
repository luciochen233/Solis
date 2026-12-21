package server

import (
	"database/sql"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"Solis/internal/config"
	"Solis/internal/db"
	"Solis/internal/i18n"
)

// strictTemplates turns on TestTemplatesHaveNoInlineCode. The lead flips it
// once every page is migrated, and then switches the enforced CSP to cspStrict.
const strictTemplates = false

// ---------------------------------------------------------------------------
// Every page renders, in every language
// ---------------------------------------------------------------------------

// renderEnv makes a server with one of everything, signed in as the owner.
func renderEnv(t *testing.T, lang string) (*Server, *routeMux, *http.Cookie, string, string) {
	t.Helper()
	s := webTestServer(t, func(c *config.Config) { c.Server.Language = lang })
	tr, err := i18n.New(lang)
	if err != nil {
		t.Fatal(err)
	}
	s.i18n = tr
	initTemplates(tr)
	box, err := s.db.CreateLocation(1, "Attic box", "", sql.NullInt64{}, "")
	if err != nil {
		t.Fatal(err)
	}
	tag, _ := s.db.CreateTag(1, "Camera", "#8A94A6", "")
	item, err := s.db.CreateItem(1, &db.Item{Name: "Tripod", Quantity: 1, Status: "Borrowed", LocationID: sql.NullInt64{Int64: box.ID, Valid: true}}, []int64{tag.ID})
	if err != nil {
		t.Fatal(err)
	}
	s.syncItemShortlink(1, item.ID, box.ID)
	link, _ := s.db.GetLinkByItemID(1, item.ID)
	_, _ = s.db.CreateFoundReport(&db.FoundReport{UserID: 1, ItemID: sql.NullInt64{Int64: item.ID, Valid: true}, ItemName: "Tripod", Slug: link.Slug})
	return s, s.routes(), sessionCookie(t, s), box.Slug, link.Slug
}

func TestEveryPageRendersInEveryLanguage(t *testing.T) {
	for _, lang := range i18n.Languages() {
		t.Run(lang, func(t *testing.T) {
			s, mux, cookie, boxSlug, itemSlug := renderEnv(t, lang)
			item, _ := s.db.GetLinkByItemID(1, 1)
			_ = item
			pages := map[string]int{
				"/admin":                       200,
				"/admin/items":                 200,
				"/admin/items?show_removed=1":  200,
				"/admin/items/new":             200,
				"/admin/items/edit/1":          200,
				"/admin/locations":             200,
				"/admin/tags":                  200,
				"/admin/shortener":             200,
				"/admin/print":                 200,
				"/admin/found":                 200,
				"/" + boxSlug:                  200,
				"/" + boxSlug + "/" + itemSlug: 200,
				"/no-such-page/at-all/x":       404,
			}
			for path, want := range pages {
				rec := get(mux, path, cookie)
				if rec.Code != want || strings.Contains(rec.Body.String(), "Template execution error") {
					t.Errorf("%s %s: %d (want %d) %.200s", lang, path, rec.Code, want, rec.Body.String())
				}
			}
			for path, want := range map[string]int{"/admin/login": 200, "/s/" + itemSlug: 200, "/nope/x/y": 404} {
				rec := get(mux, path)
				if rec.Code != want || strings.Contains(rec.Body.String(), "Template execution error") {
					t.Errorf("guest %s %s: %d (want %d) %.200s", lang, path, rec.Code, want, rec.Body.String())
				}
			}
		})
	}
}

// The signed-in shell: the nav in its order with the current page marked,
// the user's name, the found count, the shared dialogs, versioned assets.
func TestShellMarkup(t *testing.T) {
	_, mux, cookie, _, _ := renderEnv(t, "en")
	body := get(mux, "/admin/tags", cookie).Body.String()
	order := []string{`href="/admin"`, `href="/admin/items"`, `href="/admin/locations"`, `href="/admin/tags"`, `href="/admin/shortener"`, `href="/admin/print"`, `href="/admin/found"`}
	last := -1
	for _, h := range order {
		i := strings.Index(body, `<a `+h)
		if i < 0 || i < last {
			t.Errorf("nav link %s missing or out of order", h)
		}
		last = i
	}
	for _, want := range []string{
		`<a href="/admin/tags" aria-current="page">`,
		`class="nav-count"`, `id="qr-dialog"`, `id="move-dialog"`, `id="toasts"`,
		`data-theme-set="dark"`, `class="skip-link"`, `<main class="main" id="main">`,
		`/static/css/solis.css?v=`, `/static/js/solis.js?v=`, `id="solis-i18n"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("shell lacks %s", want)
		}
	}
	if strings.Contains(body, "htmx") || strings.Contains(body, "main.js") || strings.Contains(body, "styles.css") {
		t.Error("the shell still loads htmx, main.js or styles.css")
	}
	// The i18n block is valid JSON with real strings.
	m := regexp.MustCompile(`(?s)<script type="application/json" data-i18n id="solis-i18n">(.*?)</script>`).FindStringSubmatch(body)
	var strs map[string]string
	if m == nil || json.Unmarshal([]byte(m[1]), &strs) != nil || strs["move.go"] != "Move here" {
		t.Errorf("solis-i18n block: %v", m)
	}
}

// ---------------------------------------------------------------------------
// Static files: content hashes and cache headers
// ---------------------------------------------------------------------------

func TestAssetURLsAndCacheHeaders(t *testing.T) {
	u, err := assetURL("css/solis.css")
	if err != nil || !regexp.MustCompile(`^/static/css/solis\.css\?v=[0-9a-f]{10}$`).MatchString(u) {
		t.Fatalf("asset: %q %v", u, err)
	}
	if _, err := assetURL("css/nope.css"); err == nil {
		t.Error("an unknown asset did not fail")
	}
	h := staticHandler()
	rec := get(h, u)
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Errorf("current hash: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	rec = get(h, "/static/css/solis.css?v=0000000000")
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("old hash: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if rec = get(h, "/static/css/"); rec.Code != http.StatusNotFound {
		t.Errorf("directory listing: %d", rec.Code)
	}
}

// Every {{asset "…"}} in the templates names a file that exists.
func TestTemplateAssetsExist(t *testing.T) {
	re := regexp.MustCompile(`\{\{asset "([^"]+)"\}\}`)
	_ = fs.WalkDir(templateFS, "templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, _ := templateFS.ReadFile(p)
		for _, m := range re.FindAllStringSubmatch(string(data), -1) {
			if _, err := assetURL(m[1]); err != nil {
				t.Errorf("%s: %v", p, err)
			}
		}
		if strings.Contains(string(data), `src="/static/`) || strings.Contains(string(data), `href="/static/`) {
			t.Errorf("%s: a static URL without {{asset}}", p)
		}
		return nil
	})
}

// ---------------------------------------------------------------------------
// Content-Security-Policy
// ---------------------------------------------------------------------------

func TestCSPHeaders(t *testing.T) {
	s := webTestServer(t, nil)
	rec := httptest.NewRecorder()
	s.securityHeaders(http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if got := rec.Header().Get("Content-Security-Policy"); got != cspCurrent {
		t.Errorf("enforced CSP: %q", got)
	}
	strict := rec.Header().Get("Content-Security-Policy-Report-Only")
	for _, want := range []string{"default-src 'none'", "script-src 'self';", "style-src 'self';", "img-src 'self' data:;", "frame-ancestors 'none'"} {
		if !strings.Contains(strict, want) {
			t.Errorf("report-only CSP lacks %q: %q", want, strict)
		}
	}
	if strings.Contains(strict, "unsafe-inline") {
		t.Error("the strict policy allows inline code")
	}
}

var (
	reStyleAttr   = regexp.MustCompile(`\sstyle="`)
	reStyleTag    = regexp.MustCompile(`<style[\s>]`)
	reScriptTag   = regexp.MustCompile(`<script\b[^>]*>`)
	reEventAttr   = regexp.MustCompile(`\son[a-z]+=`)
	reScriptSrcOK = regexp.MustCompile(`\ssrc=|type="application/json"`)
)

// inlineCode lists the inline style and script a template carries.
func inlineCode(text string) []string {
	var found []string
	if reStyleAttr.MatchString(text) {
		found = append(found, `style=""`)
	}
	if reStyleTag.MatchString(text) {
		found = append(found, "<style>")
	}
	for _, tag := range reScriptTag.FindAllString(text, -1) {
		if !reScriptSrcOK.MatchString(tag) {
			found = append(found, "inline <script>")
			break
		}
	}
	if reEventAttr.MatchString(text) {
		found = append(found, "on*= attribute")
	}
	return found
}

// No template may carry inline code under the strict CSP. Skipped until the
// pages are migrated (strictTemplates); the foundation's own files are
// checked now by TestFoundationTemplatesHaveNoInlineCode.
func TestTemplatesHaveNoInlineCode(t *testing.T) {
	if !strictTemplates {
		t.Skip("strictTemplates is off until every page is migrated")
	}
	_ = fs.WalkDir(templateFS, "templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, _ := templateFS.ReadFile(p)
		if found := inlineCode(string(data)); len(found) > 0 {
			t.Errorf("%s: %s", p, strings.Join(found, ", "))
		}
		return nil
	})
}

func TestFoundationTemplatesHaveNoInlineCode(t *testing.T) {
	for _, p := range []string{"templates/base.html", "templates/login.html", "templates/404.html", "templates/home.html", "templates/qr_dialog.html", "templates/partials/shell.html", "templates/partials/icons.html"} {
		data, err := templateFS.ReadFile(p)
		if err != nil {
			continue // a page agent may have replaced home.html
		}
		if found := inlineCode(string(data)); len(found) > 0 {
			t.Errorf("%s: %s", p, strings.Join(found, ", "))
		}
	}
	if found := inlineCode(`<div style="x"><script>alert(1)</script><button onclick="x">`); len(found) != 3 {
		t.Errorf("the detector missed something: %v", found)
	}
	if found := inlineCode(`<script src="/a.js" defer></script><script type="application/json" id="x">{}</script>`); len(found) != 0 {
		t.Errorf("the detector flags allowed markup: %v", found)
	}
}

// ---------------------------------------------------------------------------
// Toasts: the flash cookie
// ---------------------------------------------------------------------------

func TestFlashShowsOnceAndOnlyKnownKeys(t *testing.T) {
	s, mux, cookie, _, _ := renderEnv(t, "en")
	rec := httptest.NewRecorder()
	s.flash(rec, flashSuccess, "toast.link.length_set", "7")
	var flashC *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == flashCookie {
			flashC = c
		}
	}
	if flashC == nil || flashC.MaxAge != 60 || !flashC.HttpOnly || flashC.Path != "/" {
		t.Fatalf("flash cookie: %+v", flashC)
	}
	page := get(mux, "/admin/shortener", cookie, flashC)
	body := page.Body.String()
	if !strings.Contains(body, "New short names have 7 characters") || !strings.Contains(body, `class="toast s-success"`) {
		t.Errorf("toast not shown: %.300s", body)
	}
	cleared := false
	for _, c := range page.Result().Cookies() {
		if c.Name == flashCookie && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Error("the flash cookie was not cleared")
	}
	// A cookie with a key outside toast.* (or an unknown one) shows nothing.
	for _, v := range []string{"success|nav.home", "success|toast.nope", "evil|toast.item.saved", "success"} {
		body := get(mux, "/admin/shortener", cookie, &http.Cookie{Name: flashCookie, Value: v}).Body.String()
		if strings.Contains(body, `class="toast `) {
			t.Errorf("flash %q rendered a toast", v)
		}
	}
	// The old query toasts are gone: the URL cannot make the page say anything.
	if body := get(mux, "/admin/tags?toast=Your+session+expired&toast_type=success", cookie).Body.String(); strings.Contains(body, "Your session expired") {
		t.Error("?toast= still renders")
	}
}

// Every key passed to s.flash exists in every language.
func TestFlashKeysExist(t *testing.T) {
	re := regexp.MustCompile(`"(toast\.[a-z_.]+)"`)
	files, _ := filepath.Glob("*.go")
	keys := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		data, _ := os.ReadFile(f)
		for _, m := range re.FindAllStringSubmatch(string(data), -1) {
			keys[m[1]] = true
		}
	}
	if len(keys) < 20 {
		t.Fatalf("found only %d toast keys in the source", len(keys))
	}
	for _, lang := range i18n.Languages() {
		tr, err := i18n.New(lang)
		if err != nil {
			t.Fatal(err)
		}
		for k := range keys {
			if !tr.Has(k) {
				t.Errorf("%s lacks %s", lang, k)
			}
		}
	}
}

// A redirect after a change carries its toast in the cookie, never in the URL.
func TestRedirectsCarryNoToastInTheURL(t *testing.T) {
	e := newIsoEnv(t)
	rec := e.postForm(e.bCookie, "/admin/tags/new", url.Values{"name": {"Bolt two"}})
	if rec.Code != http.StatusSeeOther || strings.Contains(rec.Header().Get("Location"), "toast") || !strings.Contains(flashOf(rec), "toast.tag.created") {
		t.Errorf("tag create: %d %q flash %q", rec.Code, rec.Header().Get("Location"), flashOf(rec))
	}
	rec = e.postForm(e.bCookie, "/admin/items/archive/"+id(e.bItem), nil)
	if rec.Header().Get("Location") != "/admin/items" || !strings.Contains(flashOf(rec), "toast.item.archived") {
		t.Errorf("item archive: %q flash %q", rec.Header().Get("Location"), flashOf(rec))
	}
	_ = e.s.db.RestoreItem(e.b.ID, e.bItem)
}

// ---------------------------------------------------------------------------
// Sign-in: the return path
// ---------------------------------------------------------------------------

func TestRequireAuthKeepsTheReturnPath(t *testing.T) {
	_, mux, _, _, _ := renderEnv(t, "en")
	for path, want := range map[string]string{
		"/admin/tags?show_removed=1": "/admin/login?next=" + url.QueryEscape("/admin/tags?show_removed=1"),
		"/admin":                     "/admin/login",
	} {
		rec := get(mux, path)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != want {
			t.Errorf("GET %s signed out: %d %q, want %q", path, rec.Code, rec.Header().Get("Location"), want)
		}
	}
	// A POST signed out goes to the plain sign-in page.
	req := httptest.NewRequest("POST", "/admin/tags/new", strings.NewReader("name=x"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Header().Get("Location") != "/admin/login" {
		t.Errorf("POST signed out: %q", rec.Header().Get("Location"))
	}
	// A script asking for JSON gets a JSON 401.
	req = httptest.NewRequest("GET", "/admin/locations/tree.json", nil)
	req.Header.Set("Accept", "application/json")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"code":"session"`) {
		t.Errorf("JSON signed out: %d %s", rec.Code, rec.Body.String())
	}
}

// The sign-in page's errors are translated keys, with a title and a body.
func TestLoginErrorIsTranslated(t *testing.T) {
	s := webTestServer(t, nil)
	rec := loginForm(t, s, "wrong", "")
	body := rec.Body.String()
	if rec.Code != http.StatusUnauthorized || !strings.Contains(body, "That did not match") || !strings.Contains(body, `role="alert"`) || strings.Contains(body, "login.error") {
		t.Errorf("login error: %d %.400s", rec.Code, body)
	}
}

// ---------------------------------------------------------------------------
// Guest pages: language and the URL rule
// ---------------------------------------------------------------------------

func TestGuestLanguageFollowsTheRequest(t *testing.T) {
	_, mux, _, _, itemSlug := renderEnv(t, "en")
	req := httptest.NewRequest("GET", "/s/"+itemSlug, nil)
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `<html lang="zh">`) || !strings.Contains(rec.Header().Get("Vary"), "Accept-Language") {
		t.Errorf("zh guest: %q vary %q", rec.Body.String()[:60], rec.Header().Get("Vary"))
	}
	if body := get(mux, "/s/"+itemSlug+"?lang=en").Body.String(); !strings.Contains(body, `<html lang="en">`) {
		t.Error("?lang=en ignored")
	}
	for header, want := range map[string]string{"en-US,en;q=0.9": "en", "fr, zh;q=0.5, en;q=0.4": "zh", "de": "", "en;q=0.1, zh;q=0.8": "zh"} {
		if got := acceptLanguage(header); got != want {
			t.Errorf("Accept-Language %q: %q, want %q", header, got, want)
		}
	}
}

// A guest never receives a URL or a page that names the item's location:
// /s/<slug> renders in place, /<location>/<slug> (any location) answers with
// a redirect to /s/<slug>, and a found report comes back to /s/<slug>.
func TestGuestNeverSeesTheLocationSlug(t *testing.T) {
	s := webTestServer(t, nil)
	attic, err := s.db.CreateLocation(1, "Secret attic", "", sql.NullInt64{}, "")
	if err != nil {
		t.Fatal(err)
	}
	item, _ := s.db.CreateItem(1, &db.Item{Name: "Blue umbrella", Quantity: 1, Status: "In Use", LocationID: sql.NullInt64{Int64: attic.ID, Valid: true}}, nil)
	s.syncItemShortlink(1, item.ID, attic.ID)
	link, _ := s.db.GetLinkByItemID(1, item.ID)
	mux := s.routes()
	leak := func(what string, rec *httptest.ResponseRecorder) {
		t.Helper()
		text := strings.ToLower(rec.Body.String() + " " + rec.Header().Get("Location"))
		if strings.Contains(text, attic.Slug) || strings.Contains(text, "secret attic") {
			t.Errorf("%s: the answer names the location: %d %q %.300s", what, rec.Code, rec.Header().Get("Location"), rec.Body.String())
		}
	}

	rec := get(mux, "/s/"+link.Slug)
	leak("GET /s/", rec)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Blue umbrella") {
		t.Errorf("GET /s/: %d", rec.Code)
	}
	rec = get(mux, "/S/"+strings.ToUpper(link.Slug))
	leak("GET /S/ upper case", rec)
	for _, loc := range []string{attic.Slug, "default-room", "elsewhere"} {
		rec := get(mux, "/"+loc+"/"+link.Slug+"?reported=1")
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/s/"+link.Slug+"?reported=1" {
			t.Errorf("GET /%s/<slug>: %d %q, want 302 to /s/<slug>", loc, rec.Code, rec.Header().Get("Location"))
		}
		if loc != attic.Slug {
			leak("GET /"+loc+"/<slug>", rec)
		}
	}
	rec = get(mux, "/s/"+link.Slug+"?reported=1")
	leak("GET /s/?reported=1", rec)

	// The found report's redirect.
	const csrf = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	req := httptest.NewRequest("POST", "/found/"+link.Slug, strings.NewReader(url.Values{"csrf_token": {csrf}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "csrf", Value: csrf})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	leak("POST /found/", rec)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/s/"+link.Slug+"?reported=1" {
		t.Errorf("found report: %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// The owner keeps the canonical URL.
	cookie := sessionCookie(t, s)
	if rec := get(mux, "/s/"+link.Slug, cookie); rec.Header().Get("Location") != "/"+attic.Slug+"/"+link.Slug {
		t.Errorf("owner /s/: %q", rec.Header().Get("Location"))
	}
	if rec := get(mux, "/elsewhere/"+link.Slug, cookie); rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/"+attic.Slug+"/"+link.Slug {
		t.Errorf("owner wrong location: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := get(mux, "/"+attic.Slug+"/"+link.Slug, cookie); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Blue umbrella") {
		t.Errorf("owner item page: %d", rec.Code)
	}
}

// ---------------------------------------------------------------------------
// Bulk endpoints and the tree
// ---------------------------------------------------------------------------

func TestMoveManyAndStatusMany(t *testing.T) {
	s, mux, cookie, boxSlug, _ := renderEnv(t, "en")
	shelf, _ := s.db.CreateLocation(1, "Shelf", "", sql.NullInt64{}, "")
	two, _ := s.db.CreateItem(1, &db.Item{Name: "Lens", Quantity: 1, Status: "In Use"}, nil) // no location
	post := func(path string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		const csrf = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		req := httptest.NewRequest("POST", path, strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", csrf)
		req.AddCookie(&http.Cookie{Name: "csrf", Value: csrf})
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	rec := post("/admin/items/move-many", map[string]any{"moves": []map[string]any{{"id": 1, "location_id": shelf.ID}, {"id": two.ID, "location_id": shelf.ID}}})
	var answer struct {
		OK    bool `json:"ok"`
		Moved []struct {
			ID   int64  `json:"id"`
			From *int64 `json:"from"`
			To   int64  `json:"to"`
			Href string `json:"href"`
		} `json:"moved"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &answer) != nil || len(answer.Moved) != 2 {
		t.Fatalf("move-many: %d %s", rec.Code, rec.Body.String())
	}
	if m := answer.Moved[0]; m.From == nil || m.To != shelf.ID || !strings.HasPrefix(m.Href, "/"+shelf.Slug+"/") {
		t.Errorf("moved[0]: %+v", m)
	}
	if answer.Moved[1].From != nil {
		t.Errorf("an item with no location: from %v, want null", *answer.Moved[1].From)
	}
	_ = boxSlug
	for body, want := range map[string]int{
		`{"moves":[]}`: 400, `not json`: 400,
		`{"moves":[{"id":1,"location_id":99999}]}`: 404,
	} {
		var v any
		if json.Unmarshal([]byte(body), &v) != nil {
			v = body
		}
		if rec := post("/admin/items/move-many", v); rec.Code != want || !strings.Contains(rec.Body.String(), `"ok":false`) {
			t.Errorf("move-many %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	many := make([]map[string]any, 501)
	for i := range many {
		many[i] = map[string]any{"id": 1, "location_id": shelf.ID}
	}
	if rec := post("/admin/items/move-many", map[string]any{"moves": many}); rec.Code != 400 {
		t.Errorf("501 moves: %d", rec.Code)
	}

	if rec := post("/admin/items/status-many", map[string]any{"changes": []map[string]any{{"id": 1, "status": "Gone"}}}); rec.Code != 400 {
		t.Errorf("unknown status: %d", rec.Code)
	}
	rec = post("/admin/items/status-many", map[string]any{"changes": []map[string]any{{"id": 1, "status": "Lost"}}})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"from":"Borrowed","to":"Lost"`) {
		t.Errorf("status-many: %d %s", rec.Code, rec.Body.String())
	}
	// A removed item cannot be moved or changed (all or nothing).
	_ = s.db.SoftRemoveItem(1, two.ID)
	if rec := post("/admin/items/status-many", map[string]any{"changes": []map[string]any{{"id": 1, "status": "In Use"}, {"id": two.ID, "status": "In Use"}}}); rec.Code != 404 {
		t.Errorf("status-many with a removed item: %d", rec.Code)
	}
	if got, _ := s.db.GetItem(1, 1); got.Status != "Lost" {
		t.Errorf("a refused status-many changed an item: %s", got.Status)
	}
}

func TestLocationsTree(t *testing.T) {
	s, mux, cookie, _, _ := renderEnv(t, "en")
	box, _ := s.db.GetLocation(1, 2) // "Attic box" from renderEnv
	inner, _ := s.db.CreateLocation(1, "Inner", "", sql.NullInt64{Int64: box.ID, Valid: true}, "")
	old, _ := s.db.CreateLocation(1, "Old shed", "", sql.NullInt64{}, "")
	_ = s.db.ArchiveLocation(1, old.ID)
	rec := get(mux, "/admin/locations/tree.json", cookie)
	var answer struct {
		OK        bool        `json:"ok"`
		DefaultID int64       `json:"default_id"`
		Locations []treePlace `json:"locations"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &answer) != nil {
		t.Fatalf("tree.json: %d %s", rec.Code, rec.Body.String())
	}
	if len(answer.Locations) == 0 || !answer.Locations[0].Default || answer.Locations[0].ID != answer.DefaultID {
		t.Errorf("the Default Room is not first: %+v", answer.Locations)
	}
	var sawInner bool
	for i, p := range answer.Locations {
		if p.Name == "Old shed" {
			t.Error("an archived location is listed")
		}
		if p.ID == inner.ID {
			sawInner = true
			if p.Depth != 1 || p.Path != "Attic box / Inner" || p.ParentID == nil || *p.ParentID != box.ID || answer.Locations[i-1].ID != box.ID {
				t.Errorf("inner: %+v", p)
			}
		}
		if p.ID == box.ID && p.Items != 1 {
			t.Errorf("Attic box counts %d items, want 1", p.Items)
		}
	}
	if !sawInner {
		t.Error("the child location is missing")
	}
}
