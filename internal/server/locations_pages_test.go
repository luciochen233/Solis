package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
)

// Tests for the Locations page, a location's own page (drawer grid) and the
// Tags page. The two-user fixture of multiuser_test.go is reused: A owns the
// "Zebra" rows, B the "Bolt" ones.

// postJSONForm sends a form the way locations.js and drawers.js do
// (Solis.post): form fields, asking for JSON back.
func (e *isoEnv) postJSONForm(cookie *http.Cookie, path string, form url.Values) (*httptest.ResponseRecorder, map[string]any) {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-CSRF-Token", isoCSRF)
	req.AddCookie(&http.Cookie{Name: "csrf", Value: isoCSRF})
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	var answer map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &answer)
	return rec, answer
}

func TestLocationTreeCountsIncludeWhatIsInside(t *testing.T) {
	e := newIsoEnv(t)
	tree, err := e.s.userTree(1, false)
	if err != nil {
		t.Fatal(err)
	}
	garage := tree.ByID[e.aGarage]
	if garage == nil {
		t.Fatal("A's garage is not in A's tree")
	}
	// Zebra wrench is in the garage, Zebra socket set in its drawer.
	if garage.Direct != 1 || garage.Total != 2 {
		t.Errorf("garage counts: direct %d total %d, want 1 and 2", garage.Direct, garage.Total)
	}
	if !strings.Contains(garage.DescendantIDs(), id(e.aDrawer)) || !strings.Contains(garage.DescendantIDs(), id(e.aShelf)) {
		t.Errorf("garage descendants %q miss the drawer or the shelf", garage.DescendantIDs())
	}
	if d := tree.ByID[e.aDrawer]; d == nil || d.Path != "Zebra garage / Zebra drawer" || d.Cell() != "A1" {
		t.Errorf("drawer node: %+v", d)
	}

	// B's tree holds none of A's rows, and B's own Default Room is B's default
	// (found by the user's default_location_id, not by id 1).
	bTree, err := e.s.userTree(e.b.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []int64{e.aGarage, e.aDrawer, e.aShelf} {
		if bTree.ByID[a] != nil {
			t.Errorf("A's location %d is in B's tree", a)
		}
	}
	b, err := e.s.db.GetUser(e.b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if b.DefaultLocationID == 0 || b.DefaultLocationID == 1 {
		t.Fatalf("B's default location is %d", b.DefaultLocationID)
	}
	if n := bTree.ByID[b.DefaultLocationID]; n == nil || !n.IsDefault {
		t.Errorf("B's Default Room is not marked as B's default")
	}
	if len(bTree.Roots) == 0 || !bTree.Roots[0].IsDefault {
		t.Errorf("B's Default Room does not come first")
	}

	page := e.get(e.aCookie, "/admin/locations")
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Zebra garage") {
		t.Fatalf("A's Locations page: %d", page.Code)
	}
	e.listShowsNothingOfA("B's Locations page", e.get(e.bCookie, "/admin/locations"), http.StatusOK, "Bolt cellar", "Bolt rack")
}

func TestTagCountsPerUser(t *testing.T) {
	e := newIsoEnv(t)
	a, err := e.s.db.ItemCountsByTag(1)
	if err != nil {
		t.Fatal(err)
	}
	if a[e.aTag] != 1 {
		t.Errorf("A's tag count %d, want 1", a[e.aTag])
	}
	b, err := e.s.db.ItemCountsByTag(e.b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := b[e.aTag]; ok || b[e.bTag] != 1 {
		t.Errorf("B's tag counts: %v", b)
	}
	e.listShowsNothingOfA("B's Tags page", e.get(e.bCookie, "/admin/tags"), http.StatusOK, "Bolt tag")
}

func TestDrawerPlaceAndMoveAnswerJSON(t *testing.T) {
	e := newIsoEnv(t)
	// The shelf inside A's grid has no cell yet: place it in B2.
	rec, answer := e.postJSONForm(e.aCookie, "/admin/drawers/place", url.Values{"location_id": {id(e.aShelf)}, "row": {"1"}, "col": {"1"}})
	if rec.Code != http.StatusOK || answer["status"] != "success" {
		t.Fatalf("place: %d %s", rec.Code, rec.Body.String())
	}
	if d, _ := answer["drawer"].(map[string]any); d == nil || d["cell"] != "B2" {
		t.Errorf("place answer: %s", rec.Body.String())
	}
	// A cell that is taken, and one outside the grid, are refused.
	if rec, answer = e.postJSONForm(e.aCookie, "/admin/drawers/place", url.Values{"location_id": {id(e.aShelf)}, "row": {"0"}, "col": {"0"}}); rec.Code != http.StatusBadRequest || answer["code"] != "refused" {
		t.Errorf("place on a taken cell: %d %s", rec.Code, rec.Body.String())
	}
	if rec, _ = e.postJSONForm(e.aCookie, "/admin/drawers/place", url.Values{"location_id": {id(e.aShelf)}, "row": {"5"}, "col": {"0"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("place outside the grid: %d", rec.Code)
	}
	// A plain form post comes back to the grid with a toast.
	form := e.postForm(e.aCookie, "/admin/drawers/place", url.Values{"location_id": {id(e.aShelf)}, "row": {"0"}, "col": {"1"}})
	if form.Code != http.StatusSeeOther || !strings.Contains(flashOf(form), "toast.drawer.placed") {
		t.Errorf("place as a form: %d %q", form.Code, flashOf(form))
	}

	// Moving the drawer onto the shelf's cell swaps the two.
	rec, answer = e.postJSONForm(e.aCookie, "/admin/drawers/move", url.Values{"drawer_id": {id(e.aDrawer)}, "row": {"0"}, "col": {"1"}})
	if rec.Code != http.StatusOK || answer["status"] != "success" {
		t.Fatalf("move: %d %s", rec.Code, rec.Body.String())
	}
	swapped, _ := answer["swapped"].(map[string]any)
	if swapped == nil || swapped["cell"] != "A1" {
		t.Errorf("move answer has no swap to A1: %s", rec.Body.String())
	}
	shelf, err := e.s.db.GetLocation(1, e.aShelf)
	if err != nil {
		t.Fatal(err)
	}
	if shelf.GridRow.Int64 != 0 || shelf.GridCol.Int64 != 0 {
		t.Errorf("shelf did not take the drawer's cell: %v,%v", shelf.GridRow, shelf.GridCol)
	}
	// A missing drawer answers 404 in JSON.
	if rec, answer = e.postJSONForm(e.aCookie, "/admin/drawers/move", url.Values{"drawer_id": {id(missingID)}, "row": {"0"}, "col": {"0"}}); rec.Code != http.StatusNotFound || answer["code"] != "not_found" {
		t.Errorf("move a missing drawer: %d %s", rec.Code, rec.Body.String())
	}
}

func TestLocationEditRefusalsChangeNothing(t *testing.T) {
	e := newIsoEnv(t)
	// The shelf goes to B2, so the 2 x 2 grid cannot shrink to 1 x 1.
	if rec, _ := e.postJSONForm(e.aCookie, "/admin/drawers/place", url.Values{"location_id": {id(e.aShelf)}, "row": {"1"}, "col": {"1"}}); rec.Code != http.StatusOK {
		t.Fatalf("place: %d", rec.Code)
	}
	rec := e.postForm(e.aCookie, "/admin/locations/edit/"+id(e.aGarage), url.Values{"name": {"Zebra garage"}, "description": {"changed"}, "is_array": {"1"}, "grid_rows": {"1"}, "grid_cols": {"1"}})
	if !strings.Contains(flashOf(rec), "toast.location.grid_shrink") {
		t.Errorf("shrink: flash %q", flashOf(rec))
	}
	garage, err := e.s.db.GetLocation(1, e.aGarage)
	if err != nil {
		t.Fatal(err)
	}
	if garage.GridRows != 2 || garage.GridCols != 2 || garage.Description != "zebra stripes" {
		t.Errorf("a refused shrink changed the garage: %dx%d %q", garage.GridRows, garage.GridCols, garage.Description)
	}

	// A location cannot go inside something inside it.
	rec = e.postForm(e.aCookie, "/admin/locations/edit/"+id(e.aGarage), url.Values{"name": {"Zebra garage"}, "parent_id": {id(e.aShelf)}, "is_array": {"1"}, "grid_rows": {"2"}, "grid_cols": {"2"}})
	if flashOf(rec) == "" || strings.HasPrefix(flashOf(rec), "success") {
		t.Errorf("cycle by edit: flash %q", flashOf(rec))
	}
	rec2, answer := e.postJSONForm(e.aCookie, "/admin/locations/move", url.Values{"location_id": {id(e.aGarage)}, "parent_id": {id(e.aDrawer)}})
	if rec2.Code != http.StatusBadRequest || answer["code"] != "cycle" {
		t.Errorf("cycle by move: %d %s", rec2.Code, rec2.Body.String())
	}
	if garage, _ = e.s.db.GetLocation(1, e.aGarage); garage.ParentID.Valid {
		t.Errorf("the garage moved under %d", garage.ParentID.Int64)
	}

	// B's Default Room keeps its place, wherever its id is.
	b, _ := e.s.db.GetUser(e.b.ID)
	rec2, answer = e.postJSONForm(e.bCookie, "/admin/locations/move", url.Values{"location_id": {id(b.DefaultLocationID)}, "parent_id": {id(e.bLoc)}})
	if rec2.Code != http.StatusBadRequest || answer["code"] != "default" {
		t.Errorf("moving B's Default Room: %d %s", rec2.Code, rec2.Body.String())
	}
	// A move that works says where the location came from, for Undo.
	rec2, answer = e.postJSONForm(e.bCookie, "/admin/locations/move", url.Values{"location_id": {id(e.bArray)}, "parent_id": {id(e.bLoc)}})
	if rec2.Code != http.StatusOK || answer["status"] != "success" {
		t.Fatalf("B moves B's rack: %d %s", rec2.Code, rec2.Body.String())
	}
	if loc, _ := answer["location"].(map[string]any); loc == nil || loc["path"] != "Bolt cellar / Bolt rack" {
		t.Errorf("move answer: %s", rec2.Body.String())
	}
}

func TestTagDuplicateNamesAndStoredColour(t *testing.T) {
	e := newIsoEnv(t)
	// "zebra TAG" is "Zebra tag" in other letters: refused, nothing created.
	before, _ := e.s.db.ListTags(1, true)
	rec := e.postForm(e.aCookie, "/admin/tags/new", url.Values{"name": {"zebra TAG"}})
	if !strings.Contains(flashOf(rec), "toast.tag.duplicate") {
		t.Errorf("duplicate tag: flash %q", flashOf(rec))
	}
	if after, _ := e.s.db.ListTags(1, true); len(after) != len(before) {
		t.Errorf("a duplicate tag was created")
	}
	// The same name for B is fine: names are per user.
	if rec = e.postForm(e.bCookie, "/admin/tags/new", url.Values{"name": {"Zebra tag"}}); !strings.Contains(flashOf(rec), "toast.tag.created") {
		t.Errorf("B's own Zebra tag: flash %q", flashOf(rec))
	}

	// An edit without a colour keeps the stored one; a new valid one replaces it.
	rec = e.postForm(e.aCookie, "/admin/tags/edit/"+id(e.aTag), url.Values{"name": {"Zebra tag"}, "description": {"renamed"}})
	if !strings.Contains(flashOf(rec), "toast.tag.saved") {
		t.Errorf("edit tag: flash %q", flashOf(rec))
	}
	tag, err := e.s.db.GetTag(1, e.aTag)
	if err != nil {
		t.Fatal(err)
	}
	if tag.Color != "#000000" || tag.Description != "renamed" {
		t.Errorf("tag after edit without colour: %q %q", tag.Color, tag.Description)
	}
	e.postForm(e.aCookie, "/admin/tags/edit/"+id(e.aTag), url.Values{"name": {"Zebra tag"}, "color": {"#3F4B60"}})
	if tag, _ = e.s.db.GetTag(1, e.aTag); !strings.EqualFold(tag.Color, "#3F4B60") {
		t.Errorf("colour not saved: %q", tag.Color)
	}
	// A name taken by another tag of A's in other letters is refused on edit too.
	other := e.postForm(e.aCookie, "/admin/tags/new", url.Values{"name": {"Zebra spare"}})
	if !strings.Contains(flashOf(other), "toast.tag.created") {
		t.Fatalf("create: %q", flashOf(other))
	}
	if rec = e.postForm(e.aCookie, "/admin/tags/edit/"+id(e.aTag), url.Values{"name": {"ZEBRA SPARE"}}); !strings.Contains(flashOf(rec), "toast.tag.duplicate") {
		t.Errorf("rename onto another tag: flash %q", flashOf(rec))
	}
}

func TestGuestLocationPageShowsNameAndDescriptionOnly(t *testing.T) {
	e := newIsoEnv(t)
	garage, err := e.s.db.GetLocation(1, e.aGarage)
	if err != nil {
		t.Fatal(err)
	}
	e.s.cfg.Server.PublicLocations = true
	rec := e.get(nil, "/"+garage.Slug)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "Zebra garage") || !strings.Contains(body, "zebra stripes") {
		t.Fatalf("guest view: %d %.300s", rec.Code, body)
	}
	for _, hidden := range []string{"Zebra wrench", "Zebra drawer", "Zebra shelf", "data-drawer-grid", "/admin/logout"} {
		if strings.Contains(body, hidden) {
			t.Errorf("guest view shows %q", hidden)
		}
	}
	// The owner gets the full page.
	if own := e.get(e.aCookie, "/"+garage.Slug).Body.String(); !strings.Contains(own, "Zebra wrench") || !strings.Contains(own, "data-drawer-grid") {
		t.Errorf("owner view misses its items or its grid")
	}
	e.s.cfg.Server.PublicLocations = false
	rec = e.get(nil, "/"+garage.Slug)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/admin/login") {
		t.Errorf("guest with public_locations off: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestLocationTemplatesHaveNoInlineCode(t *testing.T) {
	inline := []*regexp.Regexp{
		regexp.MustCompile(`\sstyle="`),
		regexp.MustCompile(`<style`),
		regexp.MustCompile(`<script(\s[^>]*)?>[^<]*[^\s<][^<]*</script>`),
		regexp.MustCompile(`\son[a-z]+="`),
	}
	json := regexp.MustCompile(`<script type="application/json"`)
	for _, name := range []string{"locations.html", "location_folder.html", "tags.html"} {
		raw, err := os.ReadFile("templates/" + name)
		if err != nil {
			t.Fatal(err)
		}
		text := json.ReplaceAllString(string(raw), "<data")
		for _, re := range inline {
			if m := re.FindString(text); m != "" {
				t.Errorf("%s has inline code: %q", name, m)
			}
		}
	}
}
