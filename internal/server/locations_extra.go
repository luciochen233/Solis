package server

import (
	"database/sql"
	"errors"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"Solis/internal/db"
)

// Locations, the location page and tags: view models and the handlers that
// are new with the redesign (locations-tags.md). The older handlers stay in
// handlers.go.

// LocationNode is one location of the user's tree with its counts. Direct is
// the items in the location itself, Total adds every location below it (items
// that are not removed, the app's one counting rule).
type LocationNode struct {
	db.Location
	Children    []*LocationNode
	Parent      *LocationNode
	Path        string // "Living room cabinet / Box"
	Depth       int
	Direct      int
	Total       int
	IsDefault   bool
	Descendants []int64
}

// IsArray: the location is a drawer grid.
func (n *LocationNode) IsArray() bool { return n.GridRows > 0 && n.GridCols > 0 }

// IsDrawer: the location sits in a cell of its parent's grid.
func (n *LocationNode) IsDrawer() bool { return n.GridRow.Valid && n.GridCol.Valid }

// DescendantIDs is Descendants as "5 6 7", for a data- attribute.
func (n *LocationNode) DescendantIDs() string {
	parts := make([]string, len(n.Descendants))
	for i, id := range n.Descendants {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, " ")
}

// ParentIDValue is the parent's id, or 0 at the top.
func (n *LocationNode) ParentIDValue() int64 {
	if n.Parent != nil {
		return n.Parent.ID
	}
	return 0
}

// Cell is the drawer's position code: "A1" (row letter, column number).
func (n *LocationNode) Cell() string {
	if !n.IsDrawer() {
		return ""
	}
	return cellCode(n.GridRow.Int64, n.GridCol.Int64)
}

// cellCode names a cell the way it is printed on a cabinet: rows A to T,
// columns from 1.
func cellCode(row, col int64) string {
	return string(rune('A'+row)) + strconv.FormatInt(col+1, 10)
}

// locationTree is the user's locations as nodes, in display order.
type locationTree struct {
	Roots []*LocationNode
	ByID  map[int64]*LocationNode
	Order []*LocationNode // pre-order: every parent before its children
}

// buildLocationNodes nests the locations (a location whose parent is not in
// the list surfaces at the top, so it stays reachable), rolls the item counts
// up, and puts the user's Default Room first. Siblings keep the order of the
// list (ListLocations: active, archived, removed; then by name).
func buildLocationNodes(locs []db.Location, counts map[int64]int, defaultID int64) *locationTree {
	t := &locationTree{ByID: make(map[int64]*LocationNode, len(locs))}
	for _, l := range locs {
		t.ByID[l.ID] = &LocationNode{Location: l, Direct: counts[l.ID], IsDefault: l.ID == defaultID}
	}
	for _, l := range locs {
		n := t.ByID[l.ID]
		if l.ParentID.Valid && l.ParentID.Int64 != l.ID {
			if p, ok := t.ByID[l.ParentID.Int64]; ok {
				n.Parent = p
				p.Children = append(p.Children, n)
				continue
			}
		}
		t.Roots = append(t.Roots, n)
	}
	sort.SliceStable(t.Roots, func(i, j int) bool { return t.Roots[i].IsDefault && !t.Roots[j].IsDefault })

	seen := map[int64]bool{}
	var walk func(n *LocationNode, depth int, trail []string) []int64
	walk = func(n *LocationNode, depth int, trail []string) []int64 {
		if seen[n.ID] { // a loop in the data: show it once
			return nil
		}
		seen[n.ID] = true
		names := append(append([]string{}, trail...), n.Name)
		n.Depth, n.Path, n.Total = depth, strings.Join(names, " / "), n.Direct
		t.Order = append(t.Order, n)
		var below []int64
		if n.IsArray() {
			// A grid's drawers in reading order (A1, A2, … B1), then what has no cell.
			sort.SliceStable(n.Children, func(i, j int) bool {
				a, b := n.Children[i], n.Children[j]
				if a.GridRow.Valid != b.GridRow.Valid {
					return a.GridRow.Valid
				}
				if !a.GridRow.Valid {
					return false
				}
				if a.GridRow.Int64 != b.GridRow.Int64 {
					return a.GridRow.Int64 < b.GridRow.Int64
				}
				return a.GridCol.Int64 < b.GridCol.Int64
			})
		}
		kids := n.Children[:0]
		for _, c := range n.Children {
			if seen[c.ID] {
				continue
			}
			kids = append(kids, c)
			below = append(below, c.ID)
			below = append(below, walk(c, depth+1, names)...)
			n.Total += c.Total
		}
		n.Children = kids
		n.Descendants = below
		return below
	}
	for _, r := range t.Roots {
		walk(r, 0, nil)
	}
	return t
}

// placeOption is one entry of a location select: the full path, so two
// "Box"es can be told apart.
type placeOption struct {
	ID       int64
	Path     string
	Archived bool
	Default  bool
}

// options lists every location that is not removed, as select options, in
// tree order.
func (t *locationTree) options() []placeOption {
	out := make([]placeOption, 0, len(t.Order))
	for _, n := range t.Order {
		if n.LifecycleState == "removed" {
			continue
		}
		out = append(out, placeOption{ID: n.ID, Path: n.Path, Archived: n.LifecycleState == "archived", Default: n.IsDefault})
	}
	return out
}

// userTree loads the signed-in user's locations as a tree.
func (s *Server) userTree(uid int64, showRemoved bool) (*locationTree, error) {
	locs, err := s.db.ListLocations(uid, showRemoved)
	if err != nil {
		return nil, err
	}
	counts, err := s.db.CountItemsByLocation(uid)
	if err != nil {
		return nil, err
	}
	return buildLocationNodes(locs, counts, s.db.DefaultLocationID(uid)), nil
}

// locationsView is the Locations page.
type locationsView struct {
	Tree        *locationTree
	Options     []placeOption
	LocCount    int
	ItemCount   int
	OnlyDefault bool
	ShowRemoved bool
	Editing     *LocationNode // ?edit=<id>: the dialog opens on load
	Next        string        // where the dialog and the row forms come back to
	MaxGrid     int
}

// ---------------------------------------------------------------------------
// The location page (owner view)
// ---------------------------------------------------------------------------

// drawerCell is one cell of a drawer grid.
type drawerCell struct {
	Row, Col int64
	Code     string
	Drawer   *LocationNode
	Names    string // the first item names, for the drawer's menu
}

// folderView is the owner's view of /<location-slug>.
type folderView struct {
	Node        *LocationNode
	Crumbs      []*LocationNode // ancestors, top first
	Children    []*LocationNode // sub-locations that are not in a cell
	Grid        [][]drawerCell
	DrawerCount int
	Items       []db.Item
	ItemCount   int // items shown
	HiddenCount int // removed items not shown
	ShowRemoved bool
	Options     []placeOption
	Next        string // this page
	UpNext      string // where to go once this location is removed: its parent, or the list
	MaxGrid     int
}

// ColsClass is the grid's column class ("cols-4").
func (v *folderView) ColsClass() string { return "cols-" + strconv.FormatInt(v.Node.GridCols, 10) }

func (s *Server) folderViewFor(uid int64, loc *db.Location, showRemoved bool) (*folderView, error) {
	tree, err := s.userTree(uid, true)
	if err != nil {
		return nil, err
	}
	node := tree.ByID[loc.ID]
	if node == nil {
		return nil, sql.ErrNoRows
	}
	v := &folderView{Node: node, ShowRemoved: showRemoved, Next: "/" + loc.Slug, UpNext: "/admin/locations", MaxGrid: db.MaxGridSize}
	for p := node.Parent; p != nil; p = p.Parent {
		v.Crumbs = append([]*LocationNode{p}, v.Crumbs...)
	}
	if node.Parent != nil && node.Parent.LifecycleState != "removed" {
		v.UpNext = "/" + node.Parent.Slug
	}

	// Options come from the tree without removed rows (and their counts).
	active, err := s.userTree(uid, false)
	if err != nil {
		return nil, err
	}
	v.Options = active.options()

	var drawers []db.Drawer
	if node.IsArray() {
		drawers, err = s.db.ListDrawers(uid, loc.ID)
		if err != nil {
			return nil, err
		}
	}
	names := map[int64]string{}
	for _, d := range drawers {
		names[d.ID] = d.ItemNames
	}
	inCell := map[[2]int64]*LocationNode{}
	for _, c := range node.Children {
		if c.LifecycleState == "removed" && !showRemoved {
			continue
		}
		if node.IsArray() && c.IsDrawer() && c.LifecycleState == "active" &&
			c.GridRow.Int64 < node.GridRows && c.GridCol.Int64 < node.GridCols {
			inCell[[2]int64{c.GridRow.Int64, c.GridCol.Int64}] = c
			continue
		}
		v.Children = append(v.Children, c)
	}
	if node.IsArray() {
		v.Grid = make([][]drawerCell, node.GridRows)
		for r := int64(0); r < node.GridRows; r++ {
			row := make([]drawerCell, node.GridCols)
			for c := int64(0); c < node.GridCols; c++ {
				cell := drawerCell{Row: r, Col: c, Code: cellCode(r, c), Drawer: inCell[[2]int64{r, c}]}
				if cell.Drawer != nil {
					cell.Names = names[cell.Drawer.ID]
					v.DrawerCount++
				}
				row[c] = cell
			}
			v.Grid[r] = row
		}
	}

	all, err := s.db.ListItemsByLocation(uid, loc.ID, true)
	if err != nil {
		return nil, err
	}
	for _, it := range all {
		if it.LifecycleState == "removed" && !showRemoved {
			v.HiddenCount++
			continue
		}
		v.Items = append(v.Items, it)
	}
	v.ItemCount = len(v.Items)
	return v, nil
}

// ---------------------------------------------------------------------------
// Tags page
// ---------------------------------------------------------------------------

type tagRow struct {
	db.Tag
	Count     int
	IsDefault bool
}

type tagsView struct {
	Rows        []tagRow
	ShowRemoved bool
	Editing     *tagRow
	Colors      []BrandColor
}

// isDefaultTag: the tag the Default Room comes with (the database refuses to
// rename or remove it, by name).
func isDefaultTag(t db.Tag) bool { return t.Name == "Default Room" }

// ---------------------------------------------------------------------------
// Shared bits of the handlers
// ---------------------------------------------------------------------------

// formNext is the page a location or tag form returns to: its "next" field
// when it is a same-site path, else fallback.
func formNext(r *http.Request, fallback string) string {
	if n := safeNext(r.FormValue("next")); n != "" && !strings.HasPrefix(n, "/admin/login") {
		return n
	}
	return fallback
}

// wantsJSON: the request came from script (Accept: application/json).
func wantsJSON(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json")
}

// isDefaultRoomErr: the database refused to change the Default Room.
func isDefaultRoomErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "the Default Room")
}

// lifecycleDone answers a location or tag lifecycle POST: 404 for a row that
// is not the user's (exactly as for one that does not exist), a danger toast
// when the database refused, else the success toast. Returns to next.
func (s *Server) lifecycleDone(w http.ResponseWriter, r *http.Request, err error, okKey, lockedKey, failKey, next string) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		s.render404(w, r)
		return
	case isDefaultRoomErr(err):
		s.flash(w, flashDanger, lockedKey)
	case err != nil:
		log.Printf("lifecycle %s: %v", r.URL.Path, err)
		s.flash(w, flashDanger, failKey)
	default:
		s.flash(w, flashSuccess, okKey)
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// drawerErrKey turns a drawer-grid error into a toast key.
func drawerErrKey(err error) string {
	switch {
	case errors.Is(err, db.ErrNotAnArray):
		return "toast.drawer.not_array"
	case errors.Is(err, db.ErrOutOfBounds):
		return "toast.drawer.out_of_bounds"
	case errors.Is(err, db.ErrOccupied):
		return "toast.drawer.occupied"
	case errors.Is(err, db.ErrNotADrawer):
		return "toast.drawer.not_drawer"
	case errors.Is(err, db.ErrNotActive):
		return "toast.drawer.not_active"
	}
	log.Printf("drawer: %v", err)
	return "toast.drawer.failed"
}

// cellJSON is a drawer's place in a JSON answer.
type cellJSON struct {
	ID   int64  `json:"id"`
	Row  int64  `json:"row"`
	Col  int64  `json:"col"`
	Cell string `json:"cell"`
}

// handleDrawerPlace: POST /admin/drawers/place (location_id, row, col) puts
// an existing sub-location of a drawer grid into a free cell of it: the way
// back for a drawer that lost its cell. Answers JSON to script
// ({"status":"success","drawer":{id,row,col,cell}}; 404/400 {"error","code"}),
// else returns to the grid's page with a toast.
func (s *Server) handleDrawerPlace(w http.ResponseWriter, r *http.Request) {
	locID, err := strconv.ParseInt(r.FormValue("location_id"), 10, 64)
	row, err1 := strconv.ParseInt(r.FormValue("row"), 10, 64)
	col, err2 := strconv.ParseInt(r.FormValue("col"), 10, 64)
	asJSON := wantsJSON(r)
	if err != nil || err1 != nil || err2 != nil {
		if asJSON {
			s.moveJSONError(w, http.StatusBadRequest, "toast.drawer.out_of_bounds", "bad_request")
			return
		}
		s.render404(w, r)
		return
	}
	u := uid(r)
	loc, err := s.db.PlaceDrawer(u, locID, row, col)
	if errors.Is(err, sql.ErrNoRows) {
		if asJSON {
			s.moveJSONError(w, http.StatusNotFound, "api.gone", "not_found")
			return
		}
		s.render404(w, r)
		return
	}
	if err != nil {
		key := drawerErrKey(err)
		if asJSON {
			s.moveJSONError(w, http.StatusBadRequest, key, "refused")
			return
		}
		s.flash(w, flashDanger, key)
		http.Redirect(w, r, s.arrayPage(u, loc, locID), http.StatusSeeOther)
		return
	}
	if asJSON {
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "drawer": cellJSON{ID: loc.ID, Row: row, Col: col, Cell: cellCode(row, col)}})
		return
	}
	s.flash(w, flashSuccess, "toast.drawer.placed", cellCode(row, col))
	http.Redirect(w, r, s.arrayPage(u, loc, locID), http.StatusSeeOther)
}

// arrayPage is the page of the grid a sub-location belongs to (the Locations
// page when it cannot be found).
func (s *Server) arrayPage(u int64, loc *db.Location, locID int64) string {
	if loc == nil {
		loc, _ = s.db.GetLocation(u, locID)
	}
	if loc != nil && loc.ParentID.Valid {
		if p, err := s.db.GetLocation(u, loc.ParentID.Int64); err == nil && p.Slug != "" {
			return "/" + p.Slug
		}
	}
	return "/admin/locations"
}

// pathOf is a location's full path ("Cabinet / Box"), or its name.
func (s *Server) pathOf(u int64, id int64) string {
	tree, err := s.userTree(u, false)
	if err != nil {
		return ""
	}
	if n := tree.ByID[id]; n != nil {
		return n.Path
	}
	return ""
}

var hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// cleanHex keeps a colour only when it is "#rrggbb"; anything else is "".
func cleanHex(c string) string {
	c = strings.TrimSpace(c)
	if hexColor.MatchString(c) {
		return c
	}
	return ""
}

// gridFromForm reads the drawer grid of the location form. ok is false when
// "Drawer grid" is ticked with a size outside 1..20; 0, 0 is no grid.
func gridFromForm(r *http.Request) (rows, cols int64, ok bool) {
	if r.FormValue("is_array") == "" {
		return 0, 0, true
	}
	rows, err1 := strconv.ParseInt(strings.TrimSpace(r.FormValue("grid_rows")), 10, 64)
	cols, err2 := strconv.ParseInt(strings.TrimSpace(r.FormValue("grid_cols")), 10, 64)
	if err1 != nil || err2 != nil || rows < 1 || cols < 1 || rows > db.MaxGridSize || cols > db.MaxGridSize {
		return 0, 0, false
	}
	return rows, cols, true
}

// parentFromForm reads parent_id: "" or "0" is the top level.
func parentFromForm(r *http.Request) (sql.NullInt64, bool) {
	v := strings.TrimSpace(r.FormValue("parent_id"))
	if v == "" || v == "0" {
		return sql.NullInt64{}, true
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id < 1 {
		return sql.NullInt64{}, false
	}
	return sql.NullInt64{Int64: id, Valid: true}, true
}

// backToArray returns to a drawer grid's page with a toast.
func (s *Server) backToArray(w http.ResponseWriter, r *http.Request, arrayID int64, kind, key string, args ...string) {
	target := "/admin/locations"
	if array, err := s.db.GetLocation(uid(r), arrayID); err == nil && array.Slug != "" {
		target = "/" + array.Slug
	}
	s.flash(w, kind, key, args...)
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// moveJSONError answers a script's move with {"error", "code"} (and the old
// "status" key the first version of this API had).
func (s *Server) moveJSONError(w http.ResponseWriter, status int, key, code string) {
	writeJSON(w, status, map[string]any{"status": "error", "error": s.i18n.T(key), "code": code})
}
