package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"Solis/internal/config"
	"Solis/internal/shortlink"
)

// fakeGlimmer is a stand-in for Glimmer's /api/links that records calls.
type fakeGlimmer struct {
	mu      sync.Mutex
	calls   []string          // "METHOD path"
	links   map[string]string // slug -> target
	fail    bool
	baseURL string
}

func newFakeGlimmer(t *testing.T) (*fakeGlimmer, *shortlink.Glimmer) {
	t.Helper()
	f := &fakeGlimmer{links: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer test-app-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if f.fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var body struct {
			URL string `json:"url"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		slug := strings.TrimPrefix(r.URL.Path, "/api/links/")
		switch {
		case r.Method == http.MethodPost:
			slug = "g" + string(rune('a'+len(f.links)))
			f.links[slug] = body.URL
		case r.Method == http.MethodPatch:
			if _, ok := f.links[slug]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			f.links[slug] = body.URL
		case r.Method == http.MethodDelete:
			if _, ok := f.links[slug]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			delete(f.links, slug)
			_ = json.NewEncoder(w).Encode(map[string]any{"deleted": true})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"slug": slug, "url": f.links[slug], "short_url": "https://g.example/" + slug})
	}))
	t.Cleanup(srv.Close)
	f.baseURL = srv.URL
	return f, shortlink.NewGlimmer(srv.URL, "test-app-key")
}

func (f *fakeGlimmer) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// With the Glimmer provider an item's QR code points at a Glimmer short link
// that leads back to this server's own /s/<slug>. The link is created once.
func TestQRTargetUsesGlimmerForItems(t *testing.T) {
	s := webTestServer(t, func(c *config.Config) { c.Server.BaseURL = "https://solis.example" })
	fake, client := newFakeGlimmer(t)
	s.glimmer = client
	_, slug := addItem(t, s, "Tripod")
	link, _ := s.db.GetLinkBySlug(1, slug)

	got := s.qrTarget(context.Background(), link)
	if got != "https://g.example/ga" {
		t.Fatalf("qr target = %q, want the Glimmer short URL", got)
	}
	if fake.links["ga"] != "https://solis.example/s/"+slug {
		t.Errorf("Glimmer link points at %q, want this server's /s/ address", fake.links["ga"])
	}
	if again := s.qrTarget(context.Background(), link); again != got || fake.callCount() != 1 {
		t.Errorf("second lookup: %q after %d API calls, want the stored URL and no new call", again, fake.callCount())
	}

}

func TestQRTargetBuiltinWhenNoProviderOrNotAnItem(t *testing.T) {
	s := webTestServer(t, func(c *config.Config) { c.Server.BaseURL = "https://solis.example/" })
	_, slug := addItem(t, s, "Lens cap")
	link, _ := s.db.GetLinkBySlug(1, slug)
	if got := s.qrTarget(context.Background(), link); got != "https://solis.example/s/"+slug {
		t.Errorf("no provider: %q, want the built-in short URL", got)
	}

	fake, client := newFakeGlimmer(t)
	s.glimmer = client
	link.ItemID.Valid = false // a custom short link, not an item
	if got := s.qrTarget(context.Background(), link); got != "https://solis.example/s/"+slug || fake.callCount() != 0 {
		t.Errorf("custom link: %q after %d API calls, want built-in and none", got, fake.callCount())
	}
}

// A label must always be printable: if Glimmer is down or refuses, the QR
// code falls back to the built-in link, and a later attempt tries again.
func TestQRTargetFallsBackWhenGlimmerFails(t *testing.T) {
	s := webTestServer(t, func(c *config.Config) { c.Server.BaseURL = "https://solis.example" })
	fake, client := newFakeGlimmer(t)
	s.glimmer = client
	_, slug := addItem(t, s, "Flash")
	link, _ := s.db.GetLinkBySlug(1, slug)

	fake.fail = true
	if got := s.qrTarget(context.Background(), link); got != "https://solis.example/s/"+slug {
		t.Errorf("while Glimmer fails: %q, want the built-in short URL", got)
	}
	if _, err := s.db.GetItemShortURL(1, link.ItemID.Int64); err == nil {
		t.Error("a failed attempt must not be remembered")
	}
	fake.fail = false
	if got := s.qrTarget(context.Background(), link); got != "https://g.example/ga" {
		t.Errorf("after recovery: %q, want the Glimmer short URL", got)
	}

	// Wrong key: also falls back.
	s.glimmer = shortlink.NewGlimmer(fake.baseURL, "wrong-key")
	_, slug2 := addItem(t, s, "Strap")
	link2, _ := s.db.GetLinkBySlug(1, slug2)
	if got := s.qrTarget(context.Background(), link2); got != "https://solis.example/s/"+slug2 {
		t.Errorf("with a rejected key: %q, want the built-in short URL", got)
	}
}

// If this server's address for the item changes, the existing Glimmer link is
// repointed instead of replaced, so printed labels keep working.
func TestQRTargetRepointsWhenBaseURLChanges(t *testing.T) {
	s := webTestServer(t, func(c *config.Config) { c.Server.BaseURL = "https://old.example" })
	fake, client := newFakeGlimmer(t)
	s.glimmer = client
	_, slug := addItem(t, s, "Battery")
	link, _ := s.db.GetLinkBySlug(1, slug)
	first := s.qrTarget(context.Background(), link)

	s.cfg.Server.BaseURL = "https://new.example"
	if got := s.qrTarget(context.Background(), link); got != first {
		t.Errorf("short URL changed from %q to %q; printed labels would break", first, got)
	}
	if fake.links["ga"] != "https://new.example/s/"+slug || len(fake.links) != 1 {
		t.Errorf("Glimmer links: %v, want the one link repointed", fake.links)
	}
}

func TestPermanentDeleteRemovesGlimmerLink(t *testing.T) {
	s := webTestServer(t, func(c *config.Config) { c.Server.BaseURL = "https://solis.example" })
	fake, client := newFakeGlimmer(t)
	s.glimmer = client
	id, slug := addItem(t, s, "Old charger")
	link, _ := s.db.GetLinkBySlug(1, slug)
	s.qrTarget(context.Background(), link)
	if len(fake.links) != 1 {
		t.Fatalf("setup: %v", fake.links)
	}

	s.dropExternalShortLink(1, id)
	if len(fake.links) != 0 {
		t.Errorf("Glimmer link survived the item's deletion: %v", fake.links)
	}
	if _, err := s.db.GetItemShortURL(1, id); err == nil {
		t.Error("stored short URL survived the item's deletion")
	}
	s.dropExternalShortLink(1, id) // nothing left: must be a no-op, not an error
}

// ---------------------------------------------------------------------------
// Shortlinks page (/admin/shortener)
// ---------------------------------------------------------------------------

// /s/ finds slugs in lower case, so a slug typed with capitals is saved in
// lower case (it used to be stored as typed and could never be reached). A
// relative target is accepted.
func TestShortlinkSlugsAreSavedLowerCase(t *testing.T) {
	e := newIsoEnv(t)
	rec := e.postForm(e.aCookie, "/admin/shortener/new", url.Values{"slug": {"Warranty1"}, "url": {"/desk/lamp"}})
	if rec.Code != http.StatusSeeOther || flashKey(rec) != "toast.link.created" {
		t.Fatalf("create: %d %q", rec.Code, flashKey(rec))
	}
	link, err := e.s.db.GetLinkBySlug(1, "warranty1")
	if err != nil {
		t.Fatalf("no lower-case link: %v", err)
	}
	if link.URL != "/desk/lamp" {
		t.Errorf("target %q, want the relative path", link.URL)
	}
	if loc := publicRedirect(t, e, "/s/Warranty1"); loc != "/desk/lamp" {
		t.Errorf("/s/Warranty1 leads to %q", loc)
	}

	rec = e.postForm(e.aCookie, fmt.Sprintf("/admin/shortener/edit/%d", link.ID), url.Values{"slug": {"MiXed-Case"}, "url": {"https://example.com/m.pdf"}})
	if flashKey(rec) != "toast.link.saved" {
		t.Fatalf("edit: %d %q", rec.Code, flashKey(rec))
	}
	if got, _ := e.s.db.GetLink(1, link.ID); got.Slug != "mixed-case" {
		t.Errorf("edited slug %q, want mixed-case", got.Slug)
	}

	// A slug that differs from a taken one only in case is taken.
	rec = e.postForm(e.aCookie, "/admin/shortener/new", url.Values{"slug": {"MIXED-case"}, "url": {"/x"}})
	if flashKey(rec) != "toast.link.slug_exists" {
		t.Errorf("case-only duplicate: %q", flashKey(rec))
	}
}

// publicRedirect follows nothing: it returns the Location of a public GET.
func publicRedirect(t *testing.T, e *isoEnv, path string) string {
	t.Helper()
	rec := e.get(nil, path)
	if rec.Code < 300 || rec.Code > 399 {
		t.Fatalf("%s: %d, want a redirect", path, rec.Code)
	}
	loc := rec.Header().Get("Location")
	if strings.HasPrefix(loc, "/s/") && !strings.EqualFold(loc, path) {
		return publicRedirect(t, e, loc)
	}
	if strings.EqualFold(loc, path) {
		t.Fatalf("%s redirects to itself", path)
	}
	return loc
}

// A refused form goes back to the page with the dialog open on load.
func TestShortlinkRefusedFormReopensTheDialog(t *testing.T) {
	e := newIsoEnv(t)
	rec := e.postForm(e.aCookie, "/admin/shortener/new", url.Values{"slug": {e.aLinkSlug}, "url": {"/x"}})
	if loc := rec.Header().Get("Location"); loc != "/admin/shortener?new=1" {
		t.Errorf("refused create goes to %q", loc)
	}
	body := e.get(e.aCookie, "/admin/shortener?new=1").Body.String()
	if !strings.Contains(body, `id="link-dialog"`) || !strings.Contains(body, "data-open-on-load") {
		t.Error("?new=1 does not open the dialog")
	}

	rec = e.postForm(e.aCookie, fmt.Sprintf("/admin/shortener/edit/%d", e.aLink), url.Values{"slug": {"bad slug!"}, "url": {"/x"}})
	if loc := rec.Header().Get("Location"); loc != fmt.Sprintf("/admin/shortener?edit=%d", e.aLink) {
		t.Errorf("refused edit goes to %q", loc)
	}
	body = e.get(e.aCookie, fmt.Sprintf("/admin/shortener?edit=%d", e.aLink)).Body.String()
	if !strings.Contains(body, fmt.Sprintf(`action="/admin/shortener/edit/%d"`, e.aLink)) || !strings.Contains(body, "data-open-on-load") ||
		!strings.Contains(body, `value="https://zebra.example/"`) {
		t.Error("?edit= does not open the edit dialog with the link's values")
	}
	// An item link is never edited here.
	itemLink, _ := e.s.db.GetLinkByItemID(1, e.aItem)
	body = e.get(e.aCookie, fmt.Sprintf("/admin/shortener?edit=%d", itemLink.ID)).Body.String()
	if strings.Contains(body, "data-open-on-load") {
		t.Error("?edit= opens the dialog for an item link")
	}
}

// Item links show the item's name and place (not "#<id>"); an archived free
// link offers Edit and Unarchive; a removed one Restore and a two-step
// Delete forever.
func TestShortlinksPageRows(t *testing.T) {
	e := newIsoEnv(t)
	if err := e.s.db.ArchiveLink(1, e.aLink); err != nil {
		t.Fatal(err)
	}
	body := e.get(e.aCookie, "/admin/shortener").Body.String()
	for _, want := range []string{"Zebra wrench", "Zebra garage", "data-kind=\"item\"", "data-state=\"archived\"",
		fmt.Sprintf(`action="/admin/shortener/restore/%d"`, e.aLink), "data-link-edit", "Archived links still redirect"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, fmt.Sprintf("#%d", e.aItem)) {
		t.Error("an item link still shows the item's id")
	}
	if strings.Contains(body, fmt.Sprintf(`action="/admin/shortener/archive/%d"`, e.aLink)) {
		t.Error("an archived link offers Archive")
	}

	if err := e.s.db.SoftRemoveLink(1, e.aLink); err != nil {
		t.Fatal(err)
	}
	body = e.get(e.aCookie, "/admin/shortener?show_removed=1").Body.String()
	if !strings.Contains(body, fmt.Sprintf(`action="/admin/shortener/permanent-delete/%d" data-confirm=`, e.aLink)) {
		t.Error("removed link: no two-step Delete forever")
	}
	if strings.Contains(body, "window.confirm") || strings.Contains(body, "onclick") || strings.Contains(body, "onchange") {
		t.Error("inline handlers on the page")
	}
	// Restoring a removed link goes back to the list of removed ones, an
	// archived one to the plain list.
	if loc := e.postForm(e.aCookie, fmt.Sprintf("/admin/shortener/restore/%d", e.aLink), nil).Header().Get("Location"); loc != "/admin/shortener?show_removed=1" {
		t.Errorf("restore of a removed link goes to %q", loc)
	}
	_ = e.s.db.ArchiveLink(1, e.aLink)
	if loc := e.postForm(e.aCookie, fmt.Sprintf("/admin/shortener/restore/%d", e.aLink), nil).Header().Get("Location"); loc != "/admin/shortener" {
		t.Errorf("unarchive goes to %q", loc)
	}
	if l, _ := e.s.db.GetLink(1, e.aLink); l.LifecycleState != "active" {
		t.Errorf("unarchive left the link %q", l.LifecycleState)
	}
}

// The slug length is the owner's setting, kept in the database: a restart
// (a new Server on the same database) keeps it, and new slugs follow it.
func TestSlugLengthIsStoredAndOwnerOnly(t *testing.T) {
	e := newIsoEnv(t)
	rec := e.postForm(e.aCookie, "/admin/shortener/slug-length", url.Values{"slug_length": {"9"}})
	if flashKey(rec) != "toast.link.length_set" || e.s.cfg.Slugs.Length != 9 {
		t.Fatalf("owner set: %d %q, length %d", rec.Code, flashKey(rec), e.s.cfg.Slugs.Length)
	}
	if n, ok, err := e.s.db.SlugLength(); err != nil || !ok || n != 9 {
		t.Fatalf("stored length %d %v %v", n, ok, err)
	}

	// "Restart": the config says 6 again; the stored value wins.
	e.s.cfg.Slugs.Length = 6
	e.s.loadStoredSettings()
	if e.s.cfg.Slugs.Length != 9 {
		t.Errorf("after a restart the length is %d", e.s.cfg.Slugs.Length)
	}
	if body := e.get(e.aCookie, "/admin/shortener").Body.String(); !strings.Contains(body, `name="slug_length" min="3" max="16" value="9"`) ||
		!strings.Contains(body, "random 9-character slug") {
		t.Error("the page does not show the stored length")
	}
	e.postForm(e.aCookie, "/admin/shortener/new", url.Values{"url": {"https://example.com/auto"}})
	rows, _ := e.s.db.ListLinkRows(1, false)
	found := false
	for _, r := range rows {
		if r.URL == "https://example.com/auto" {
			found = true
			if len(r.Slug) != 9 {
				t.Errorf("auto slug %q is not 9 characters", r.Slug)
			}
		}
	}
	if !found {
		t.Error("the auto-slug redirect was not created")
	}

	// Out of range is refused and changes nothing.
	if rec := e.postForm(e.aCookie, "/admin/shortener/slug-length", url.Values{"slug_length": {"2"}}); flashKey(rec) != "toast.link.length_range" || e.s.cfg.Slugs.Length != 9 {
		t.Errorf("length 2: %q, length %d", flashKey(rec), e.s.cfg.Slugs.Length)
	}

	// The second user neither sees nor changes it.
	if body := e.get(e.bCookie, "/admin/shortener").Body.String(); strings.Contains(body, "slug-length") || strings.Contains(body, "Length of new slugs") {
		t.Error("the slug length card is shown to the second user")
	}
	if rec := e.postForm(e.bCookie, "/admin/shortener/slug-length", url.Values{"slug_length": {"12"}}); rec.Code != http.StatusForbidden {
		t.Errorf("second user's change: %d", rec.Code)
	}
	if n, _, _ := e.s.db.SlugLength(); n != 9 {
		t.Errorf("stored length changed to %d by the second user", n)
	}
}

// Free links stored with capitals (before slugs were lower-cased on save)
// are lower-cased at start, unless that would collide with another link.
func TestStoredSlugsAreLowerCasedAtStart(t *testing.T) {
	e := newIsoEnv(t)
	d := e.s.db
	if _, err := d.CreateLink(1, "Warranty2", "/w", "admin", sql.NullInt64{}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CreateLink(1, "dup", "/a", "admin", sql.NullInt64{}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CreateLink(e.b.ID, "Dup", "/b", "admin", sql.NullInt64{}); err != nil {
		t.Fatal(err)
	}
	e.s.loadStoredSettings()
	if _, err := d.GetLinkBySlug(1, "warranty2"); err != nil {
		t.Error("Warranty2 was not lower-cased")
	}
	if _, err := d.GetLinkBySlug(e.b.ID, "Dup"); err != nil {
		t.Error("Dup was changed although dup exists")
	}
}

// flashKey is the i18n key of the toast a response queued ("" for none).
func flashKey(rec *httptest.ResponseRecorder) string {
	parts := strings.Split(flashOf(rec), "|")
	if len(parts) < 2 {
		return ""
	}
	return parts[1]
}
