package server

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"Solis/internal/db"
)

func homeLoc(id int64, name string, parent int64, state string) db.Location {
	l := db.Location{ID: id, Name: name, Slug: strings.ToLower(strings.ReplaceAll(name, " ", "-")), LifecycleState: state}
	if parent != 0 {
		l.ParentID = sql.NullInt64{Int64: parent, Valid: true}
	}
	return l
}

func homeItem(id int64, name string, loc int64) db.BoardItem {
	it := db.BoardItem{ID: id, Name: name, Status: "In Use", Quantity: 1, LifecycleState: "active", ShortSlug: "s" + name[:1]}
	if loc != 0 {
		it.LocationID = sql.NullInt64{Int64: loc, Valid: true}
	}
	return it
}

func placeByID(ps []*HomePlace, id int64) *HomePlace {
	for _, p := range ps {
		if p.ID == id {
			return p
		}
		if q := placeByID(p.Children, id); q != nil {
			return q
		}
		if q := placeByID(p.DrawerList, id); q != nil {
			return q
		}
	}
	return nil
}

func TestBuildHomeNestingAndDefaultFirst(t *testing.T) {
	locs := []db.Location{
		homeLoc(1, "Default Room", 0, "active"),
		homeLoc(3, "Desk", 0, "active"),
		homeLoc(4, "Living Room Cabinet", 0, "active"),
		homeLoc(5, "Living Room Cabinet - Box", 4, "active"),
		homeLoc(6, "Living Room Cabinet - Poker Box", 4, "active"),
		homeLoc(7, "Camera Corner", 0, "active"),
		homeLoc(8, "Office", 0, "active"),
		homeLoc(9, "Desk", 8, "active"),
	}
	items := []db.BoardItem{homeItem(1, "Cable", 1), homeItem(2, "Shuttlecocks", 5), homeItem(3, "Cards", 6), homeItem(4, "Bag", 4), homeItem(5, "Chips", 6)}
	v := buildHome(locs, items, nil, 1)

	var names []string
	for _, p := range v.Places {
		names = append(names, p.Name)
	}
	if got := strings.Join(names, ","); got != "Default Room,Camera Corner,Desk,Living Room Cabinet,Office" {
		t.Fatalf("board order %q", got)
	}
	cab := placeByID(v.Places, 4)
	if len(cab.Children) != 2 || cab.Children[0].Short != "Box" || cab.Children[1].Short != "Poker Box" {
		t.Fatalf("cabinet children %+v", cab.Children)
	}
	if cab.Direct != 1 || cab.Below != 4 || cab.Children[1].Direct != 2 {
		t.Errorf("counts: cabinet %d/%d, poker box %d", cab.Direct, cab.Below, cab.Children[1].Direct)
	}
	if desk := placeByID(v.Places, 9); desk.Short != "Desk" || desk.Path != "Office / Desk" || desk.Depth != 1 {
		t.Errorf("Desk under Office: %+v", desk)
	}
	if v.Unplaced != nil || v.Attention.InDefault != 1 || v.ItemCount != 5 || v.PlaceCount != 8 {
		t.Errorf("view: unplaced %v, in default %d, items %d, places %d", v.Unplaced, v.Attention.InDefault, v.ItemCount, v.PlaceCount)
	}
	if !strings.HasPrefix(cab.FoldedLine, "Bag, Shuttlecocks, Cards") || !strings.HasSuffix(cab.FoldedLine, "+1") {
		t.Errorf("folded line %q", cab.FoldedLine)
	}
}

func TestBuildHomeUnplaced(t *testing.T) {
	locs := []db.Location{
		homeLoc(1, "Default Room", 0, "active"),
		homeLoc(2, "Shed", 0, "archived"),
		homeLoc(3, "Shed shelf", 2, "active"),
	}
	archivedItem := homeItem(4, "Old lamp", 1)
	archivedItem.LifecycleState = "archived"
	items := []db.BoardItem{homeItem(1, "Rake", 2), homeItem(2, "Hose", 0), homeItem(3, "Saw", 3), archivedItem}
	v := buildHome(locs, items, nil, 1)
	if v.Unplaced == nil || len(v.Unplaced.Items) != 2 || v.Attention.Unplaced != 2 {
		t.Fatalf("unplaced: %+v", v.Unplaced)
	}
	for _, it := range v.Unplaced.Items {
		if it.PlaceID != 0 {
			t.Errorf("unplaced row %q has place %d", it.Name, it.PlaceID)
		}
	}
	shelf := placeByID(v.Places, 3)
	if shelf == nil || shelf.Depth != 0 || shelf.ParentHidden != "" && shelf.ParentHidden != "Shed" {
		t.Fatalf("a child of an archived place is a card of its own: %+v", shelf)
	}
	if v.ArchivedItems != 1 || v.ItemCount != 3 {
		t.Errorf("archived %d, items %d", v.ArchivedItems, v.ItemCount)
	}
}

func TestBuildHomeCycleTerminates(t *testing.T) {
	locs := []db.Location{homeLoc(1, "Default Room", 0, "active"), homeLoc(2, "A", 3, "active"), homeLoc(3, "B", 2, "active")}
	v := buildHome(locs, []db.BoardItem{homeItem(1, "Thing", 3)}, nil, 1)
	if placeByID(v.Places, 2) == nil || placeByID(v.Places, 3) == nil {
		t.Fatalf("a location in a cycle went missing: %+v", v.Places)
	}
	if v.Unplaced != nil {
		t.Errorf("the item in the cycle is not on its place")
	}
}

func TestBuildHomeDrawerGrid(t *testing.T) {
	cab := homeLoc(2, "Tool cabinet", 0, "active")
	cab.GridRows, cab.GridCols = 2, 2
	a1 := homeLoc(3, "Tool cabinet A1", 2, "active")
	a1.GridRow, a1.GridCol = sql.NullInt64{Int64: 0, Valid: true}, sql.NullInt64{Int64: 0, Valid: true}
	b2 := homeLoc(4, "B2", 2, "active")
	b2.GridRow, b2.GridCol = sql.NullInt64{Int64: 1, Valid: true}, sql.NullInt64{Int64: 1, Valid: true}
	loose := homeLoc(5, "Tool cabinet top", 2, "active")
	locs := []db.Location{homeLoc(1, "Default Room", 0, "active"), cab, a1, b2, loose}
	v := buildHome(locs, []db.BoardItem{homeItem(1, "Bits", 3), homeItem(2, "Saw", 5)}, nil, 1)
	p := placeByID(v.Places, 2)
	if !p.IsArray || len(p.Drawers) != 2 || len(p.Drawers[0]) != 2 {
		t.Fatalf("grid %+v", p.Drawers)
	}
	if p.Drawers[0][0].Place == nil || p.Drawers[0][0].Place.Short != "A1" || p.Drawers[0][1].Place != nil || p.Drawers[1][1].Place == nil {
		t.Errorf("cells %+v", p.Drawers)
	}
	if len(p.DrawerList) != 2 || len(p.Children) != 1 || p.Children[0].ID != 5 {
		t.Errorf("drawers %d, children %+v", len(p.DrawerList), p.Children)
	}
	if p.Below != 2 || p.Drawers[0][0].Place.Below != 1 {
		t.Errorf("counts %d %d", p.Below, p.Drawers[0][0].Place.Below)
	}
}

func TestBuildHomeEmptyStates(t *testing.T) {
	def := []db.Location{homeLoc(1, "Default Room", 0, "active")}
	if v := buildHome(def, nil, nil, 1); v.Empty != "no-items" {
		t.Errorf("no items: %q", v.Empty)
	}
	if v := buildHome(def, []db.BoardItem{homeItem(1, "Cable", 1)}, nil, 1); v.Empty != "no-places" {
		t.Errorf("only the Default Room: %q", v.Empty)
	}
	if v := buildHome(append(def, homeLoc(2, "Desk", 0, "active")), []db.BoardItem{homeItem(1, "Cable", 1)}, nil, 1); v.Empty != "" {
		t.Errorf("two places: %q", v.Empty)
	}
}

func TestBuildHomeRowsAndLimits(t *testing.T) {
	locs := []db.Location{homeLoc(1, "Default Room", 0, "active")}
	var items []db.BoardItem
	for i := int64(1); i <= 12; i++ { // 12 > limit 8 + 2 rows of slack
		items = append(items, homeItem(i, "Item "+string(rune('a'+i)), 1))
	}
	items[0].ShortSlug = ""
	items[1].Status, items[1].Quantity, items[1].ModelNumber = "Lost", 3, "AF-S 50"
	items[1].TagNames = []string{"Camera"}
	items[1].TagIDs = []int64{7}
	v := buildHome(locs, items, nil, 1)
	p := v.Places[0]
	if p.HiddenRows != 4 || !p.Items[9].Hidden || p.Items[7].Hidden {
		t.Errorf("limit: %d hidden", p.HiddenRows)
	}
	if q := buildHome(locs, items[:10], nil, 1).Places[0]; q.HiddenRows != 0 {
		t.Errorf("10 rows are within the slack: %d hidden", q.HiddenRows)
	}
	if p.Items[0].Href != "/admin?view=1" || p.Items[1].Href != "/default-room/sI" {
		t.Errorf("hrefs %q %q", p.Items[0].Href, p.Items[1].Href)
	}
	if it := p.Items[1]; it.Q != "item c af-s 50  camera" || it.TagIDs != "7" || v.Attention.Lost != 1 || v.Attention.NoLink != 1 {
		t.Errorf("row %+v, attention %+v", it, v.Attention)
	}
}

func TestShortNameAndMonogram(t *testing.T) {
	cases := [][3]string{
		{"Living Room Cabinet - Box", "Living Room Cabinet", "Box"},
		{"Desk", "Office", "Desk"},
		{"Deskmat", "Desk", "Deskmat"},
		{"Desk", "Desk", "Desk"},
		{"desk / drawer", "Desk", "Drawer"},
		{"Attic box 1", "Attic", "Box 1"},
	}
	for _, c := range cases {
		if got := shortName(c[0], c[1]); got != c[2] {
			t.Errorf("shortName(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
	monos := map[string]string{"Nikon Z8": "NZ", "Alienware 27\" 4K display": "AD", "iPhone 17 Pro": "IP", "Leica 50": "L5", "1500": "1", "相机包": "相", "tripod": "T", "": "·", "\"Big\" bag": "BB"}
	for in, want := range monos {
		if got := monogram(in); got != want {
			t.Errorf("monogram(%q) = %q, want %q", in, got, want)
		}
	}
}

// The page itself: the owner sees the board, the old list query redirects, a
// container array renders its grid.
func TestHomePageRenders(t *testing.T) {
	s, mux, cookie, boxSlug, _ := renderEnv(t, "en")
	cab, err := s.db.CreateLocation(1, "Tool cabinet", "", sql.NullInt64{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.SetLocationGrid(1, cab.ID, 2, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.CreateDrawer(1, cab.ID, 0, 1, "A2", "#ffffff"); err != nil {
		t.Fatal(err)
	}
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	rec := get("/admin")
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	for _, want := range []string{`data-board`, `Attic box`, `Tripod`, `href="/` + boxSlug + `"`, `class="home-drawers" data-cols="3"`,
		`data-cell data-place=`, `class="home-cell is-empty"`, `data-filter-status="Lost"`, `/admin/found`, `id="place-dialog"`, `name="next" value="/admin"`} {
		if !strings.Contains(body, want) {
			t.Errorf("home page lacks %q", want)
		}
	}
	if strings.Contains(body, ` style="`) || strings.Contains(body, " onclick=") {
		t.Errorf("inline style or handler on the home page")
	}
	if rec := get("/admin?status=Lost"); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/admin/items?status=Lost" {
		t.Errorf("old list query: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestHomePageEmpty(t *testing.T) {
	s := webTestServer(t, nil)
	mux := s.routes()
	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.AddCookie(sessionCookie(t, s))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "Nothing is recorded yet.") || strings.Contains(body, "data-board") {
		t.Errorf("empty home: %d, board shown %v", rec.Code, strings.Contains(body, "data-board"))
	}
}
