package server

import (
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"Solis/internal/db"
)

// The home page, /admin: every place of the signed-in user as a card listing
// what is in it, sub-locations nested inside their parent's card (home.md).
// The board is built in Go from five queries (locations, items, item tags,
// tags, the Default Room); render adds the found-report count.

// Rows a list shows before "Show all": desktop (server and script) and
// phone (script only).
const (
	homeLimitDesktop = 8
	homeLimitPhone   = 5
	homeMaxDepth     = 32
)

// HomeView is the home page's view model (PageData.View).
type HomeView struct {
	Unplaced      *HomePlace   // "Not in a place": items with no active location; nil when there are none
	Places        []*HomePlace // top-level cards in board order: the Default Room, then by name
	ItemCount     int          // active items on the board (archived ones are not)
	PlaceCount    int          // active locations
	TagCount      int          // active tags
	ArchivedItems int
	DefaultID     int64
	Attention     HomeAttention
	Tags          []db.Tag     // active tags, for the tag filter
	Options       []HomeOption // every place in board order, for the "New location" parent select
	Empty         string       // "", "no-items" (nothing recorded, no places), "no-places" (all in the Default Room)
	LimitDesktop  int
	LimitPhone    int
}

// HomeOption is a location in the "New location" dialog's parent select.
type HomeOption struct {
	ID    int64
	Label string // the path, "Living Room Cabinet / Box"
}

// HomePlace is a location card (Depth 0) or a nested section.
type HomePlace struct {
	ID           int64
	Name         string // full name
	Short        string // the name with the parent's name stripped ("Box" under "Living Room Cabinet")
	Slug         string
	Path         string // "Living Room Cabinet / Living Room Cabinet - Box"
	Depth        int
	ParentID     int64 // 0 at the top of the board
	IsDefault    bool
	IsArray      bool
	IsDrawer     bool
	IsUnplaced   bool // the "Not in a place" card (not a location, not a drop target)
	Items        []HomeItem
	Children     []*HomePlace // non-drawer children, by name
	DrawerList   []*HomePlace // the drawers of an array, by grid position
	Drawers      [][]HomeCell // GridRows × GridCols for an array
	Cols         int64
	Direct       int
	Below        int
	ParentHidden string // name of a parent that is not on the board (archived, removed), else ""
	FoldedLine   string // "Mac Studio, Sony INZONE H9, +23"
	HiddenRows   int    // rows past the desktop limit
}

// HomeCell is one slot of a container array; Place is nil for an empty slot.
type HomeCell struct {
	Row, Col int64
	Place    *HomePlace
}

// HomeItem is one row on the board.
type HomeItem struct {
	ID          int64
	PlaceID     int64 // 0 for the "Not in a place" card
	Name        string
	Status      string
	Href        string
	Image       string // upload file name, "" for none
	Mono        string // monogram for a row without a photo
	Q           string // lowercased search text: name, model, serial, tags
	TagIDs      string // "2 4"
	Quantity    int
	HasBirthday bool
	HasLink     bool
	Hidden      bool // past the desktop limit
}

// HomeAttention holds the counts of the "Needs a look" chips.
type HomeAttention struct {
	Lost, Borrowed, InDefault, Unplaced, NoLink int
}

func (s *Server) handleAdminHome(w http.ResponseWriter, r *http.Request) {
	// Old item links: /admin?view=<id>
	if s.redirectItemView(w, r, uid(r)) {
		return
	}
	// Old bookmarks of the list, which used to live at /admin.
	q := r.URL.Query()
	if q.Has("search") || q.Has("status") || q.Has("location") || q.Has("tag") || q.Has("show_removed") {
		http.Redirect(w, r, "/admin/items?"+r.URL.RawQuery, http.StatusFound)
		return
	}
	u := uid(r)
	locs, err := s.db.ListLocations(u, false)
	if err != nil {
		log.Printf("home: locations: %v", err)
		http.Error(w, "Could not load the places", http.StatusInternalServerError)
		return
	}
	items, err := s.db.BoardItems(u)
	if err != nil {
		log.Printf("home: items: %v", err)
		http.Error(w, "Could not load the items", http.StatusInternalServerError)
		return
	}
	tags, err := s.db.ListTags(u, false)
	if err != nil {
		log.Printf("home: tags: %v", err)
		http.Error(w, "Could not load the tags", http.StatusInternalServerError)
		return
	}
	s.render(w, r, "home.html", PageData{
		CSRFToken: s.csrfToken(w, r),
		ActiveNav: "home",
		View:      buildHome(locs, items, tags, s.db.DefaultLocationID(u)),
	})
}

// buildHome arranges locations and items into the board. Pure: no database.
func buildHome(locs []db.Location, items []db.BoardItem, tags []db.Tag, defaultID int64) *HomeView {
	v := &HomeView{DefaultID: defaultID, LimitDesktop: homeLimitDesktop, LimitPhone: homeLimitPhone}

	for _, t := range tags {
		if t.LifecycleState == "" || t.LifecycleState == "active" {
			v.Tags = append(v.Tags, t)
		}
	}
	v.TagCount = len(v.Tags)

	// Active locations are places on the board; archived ones are not.
	active := map[int64]*db.Location{}
	var order []*db.Location
	for i := range locs {
		l := &locs[i]
		if l.LifecycleState != "active" {
			continue
		}
		active[l.ID] = l
		order = append(order, l)
	}
	v.PlaceCount = len(order)
	sort.SliceStable(order, func(i, j int) bool { return lessName(order[i].Name, order[j].Name, order[i].ID, order[j].ID) })

	hasParent := func(l *db.Location) bool {
		return l.ParentID.Valid && l.ParentID.Int64 != l.ID && active[l.ParentID.Int64] != nil
	}
	children := map[int64][]*db.Location{}
	for _, l := range order {
		if hasParent(l) {
			children[l.ParentID.Int64] = append(children[l.ParentID.Int64], l)
		}
	}

	places := map[int64]*HomePlace{}
	visited := map[int64]bool{}
	var build func(l *db.Location, parent *HomePlace, depth int) *HomePlace
	build = func(l *db.Location, parent *HomePlace, depth int) *HomePlace {
		visited[l.ID] = true
		p := &HomePlace{ID: l.ID, Name: l.Name, Short: l.Name, Slug: l.Slug, Path: l.Name, Depth: depth,
			IsDefault: l.ID == defaultID, IsArray: l.GridRows > 0 && l.GridCols > 0}
		if parent != nil {
			p.ParentID = parent.ID
			p.Path = parent.Path + " / " + l.Name
			p.Short = shortName(l.Name, parent.Name)
		}
		places[l.ID] = p
		var drawers []*HomePlace
		for _, c := range children[l.ID] {
			if visited[c.ID] {
				continue // a cycle: the child is on the board already
			}
			if depth+1 >= homeMaxDepth {
				continue // reached as a card of its own below
			}
			cp := build(c, p, depth+1)
			if p.IsArray && c.GridRow.Valid && c.GridCol.Valid && c.GridRow.Int64 >= 0 && c.GridCol.Int64 >= 0 &&
				c.GridRow.Int64 < l.GridRows && c.GridCol.Int64 < l.GridCols {
				drawers = append(drawers, cp)
				continue
			}
			p.Children = append(p.Children, cp)
		}
		if p.IsArray {
			p.Cols = l.GridCols
			grid := make([][]HomeCell, l.GridRows)
			for r := range grid {
				grid[r] = make([]HomeCell, l.GridCols)
				for c := range grid[r] {
					grid[r][c] = HomeCell{Row: int64(r), Col: int64(c)}
				}
			}
			for _, d := range drawers {
				loc := active[d.ID]
				cell := &grid[loc.GridRow.Int64][loc.GridCol.Int64]
				if cell.Place != nil {
					p.Children = append(p.Children, d) // two drawers in one slot: the second is a section
					continue
				}
				d.IsDrawer = true
				cell.Place = d
			}
			for r := range grid {
				for c := range grid[r] {
					if grid[r][c].Place != nil {
						p.DrawerList = append(p.DrawerList, grid[r][c].Place)
					}
				}
			}
			p.Drawers = grid
		}
		return p
	}

	// Roots: no parent, or a parent that is not on the board.
	var roots []*HomePlace
	for _, l := range order {
		if hasParent(l) {
			continue
		}
		hp := build(l, nil, 0)
		if l.ParentID.Valid && l.ParentID.Int64 != l.ID && l.ParentName.Valid {
			hp.ParentHidden = l.ParentName.String
		}
		roots = append(roots, hp)
	}
	// Locations caught in a parent cycle (or nested deeper than the cap) are
	// never reached from a root: each one becomes a card of its own, so nothing
	// goes missing from the board.
	for _, l := range order {
		if !visited[l.ID] {
			hp := build(l, nil, 0)
			if l.ParentName.Valid {
				hp.ParentHidden = l.ParentName.String
			}
			roots = append(roots, hp)
		}
	}
	sort.SliceStable(roots, func(i, j int) bool {
		if roots[i].IsDefault != roots[j].IsDefault {
			return roots[i].IsDefault
		}
		return lessName(roots[i].Name, roots[j].Name, roots[i].ID, roots[j].ID)
	})
	v.Places = roots

	// Items into their places.
	unplaced := &HomePlace{IsUnplaced: true}
	for _, it := range items {
		if it.LifecycleState == "archived" {
			v.ArchivedItems++
			continue
		}
		if it.LifecycleState != "" && it.LifecycleState != "active" {
			continue
		}
		v.ItemCount++
		row := HomeItem{ID: it.ID, Name: it.Name, Status: it.Status, Image: it.ImagePath, Mono: monogram(it.Name),
			Quantity: it.Quantity, HasBirthday: it.Birthday.Valid && it.Birthday.String != "", HasLink: it.ShortSlug != ""}
		ids := make([]string, len(it.TagIDs))
		for i, id := range it.TagIDs {
			ids[i] = strconv.FormatInt(id, 10)
		}
		row.TagIDs = strings.Join(ids, " ")
		row.Q = strings.ToLower(strings.Join(append([]string{it.Name, it.ModelNumber, it.SerialNumber}, it.TagNames...), " "))
		switch it.Status {
		case "Lost":
			v.Attention.Lost++
		case "Borrowed":
			v.Attention.Borrowed++
		}
		if !row.HasLink {
			v.Attention.NoLink++
		}

		var place *HomePlace
		if it.LocationID.Valid {
			place = places[it.LocationID.Int64]
		}
		viewHref := "/admin?view=" + strconv.FormatInt(it.ID, 10)
		if place == nil {
			v.Attention.Unplaced++
			row.Href = viewHref
			if row.HasLink {
				row.Href = "/s/" + it.ShortSlug
			}
			unplaced.Items = append(unplaced.Items, row)
			continue
		}
		row.PlaceID = place.ID
		row.Href = viewHref
		if row.HasLink {
			row.Href = "/" + place.Slug + "/" + it.ShortSlug
		}
		if place.ID == defaultID {
			v.Attention.InDefault++
		}
		place.Items = append(place.Items, row)
	}
	if len(unplaced.Items) > 0 {
		v.Unplaced = unplaced
		finishPlace(unplaced)
	}
	for _, p := range v.Places {
		finishPlace(p)
	}

	// The parent select of the "New location" dialog: every place in board order.
	var walk func(p *HomePlace)
	walk = func(p *HomePlace) {
		v.Options = append(v.Options, HomeOption{ID: p.ID, Label: p.Path})
		for _, c := range p.DrawerList {
			walk(c)
		}
		for _, c := range p.Children {
			walk(c)
		}
	}
	for _, p := range v.Places {
		walk(p)
	}

	switch {
	case v.ItemCount == 0 && v.PlaceCount <= 1:
		v.Empty = "no-items"
	case v.ItemCount > 0 && v.PlaceCount <= 1 && v.Unplaced == nil:
		v.Empty = "no-places"
	}
	return v
}

// finishPlace counts a place bottom-up, marks the rows past the desktop limit
// and writes the folded line. Items arrive sorted by name.
func finishPlace(p *HomePlace) int {
	p.Direct = len(p.Items)
	p.Below = p.Direct
	for _, c := range p.DrawerList {
		p.Below += finishPlace(c)
	}
	for _, c := range p.Children {
		p.Below += finishPlace(c)
	}
	if len(p.Items) > homeLimitDesktop+2 { // two rows of slack, as home.js applyLimit
		for i := homeLimitDesktop; i < len(p.Items); i++ {
			p.Items[i].Hidden = true
			p.HiddenRows++
		}
	}
	p.FoldedLine = foldedLine(p)
	return p.Below
}

// foldedLine is the one data line a folded card shows: the first three names
// in it or below it, then "+N".
func foldedLine(p *HomePlace) string {
	var names []string
	var collect func(q *HomePlace)
	collect = func(q *HomePlace) {
		for _, it := range q.Items {
			if len(names) == 3 {
				return
			}
			names = append(names, it.Name)
		}
		for _, c := range q.DrawerList {
			collect(c)
		}
		for _, c := range q.Children {
			collect(c)
		}
	}
	collect(p)
	line := strings.Join(names, ", ")
	if rest := p.Below - len(names); rest > 0 {
		line += ", +" + strconv.Itoa(rest)
	}
	return line
}

func lessName(a, b string, ida, idb int64) bool {
	la, lb := strings.ToLower(a), strings.ToLower(b)
	if la != lb {
		return la < lb
	}
	return ida < idb
}

// shortName strips the parent's name from the start of a child's name:
// "Living Room Cabinet - Box" under "Living Room Cabinet" is "Box". A name the
// parent's name is only the start of a word of ("Deskmat" under "Desk") stays.
func shortName(name, parent string) string {
	if parent == "" || len(name) <= len(parent) || !strings.EqualFold(name[:len(parent)], parent) {
		return name
	}
	tail := name[len(parent):]
	first, _ := utf8.DecodeRuneInString(tail)
	if unicode.IsLetter(first) || unicode.IsDigit(first) {
		return name
	}
	rest := strings.TrimSpace(strings.TrimLeft(tail, " -–—/:·|,>"))
	if rest == "" {
		return name
	}
	// What is left starts a name of its own: sentence case ("Attic box 1" → "Box 1").
	r, size := utf8.DecodeRuneInString(rest)
	return string(unicode.ToUpper(r)) + rest[size:]
}

// monogram is the tile of a row without a photo: the first letters of the
// first two words ("Nikon Z8" → "NZ"), one character for a CJK name.
func monogram(name string) string {
	// Words that start with a letter come first ("iPhone 17 Pro" → "IP"); a
	// number is used only when there are not two such words.
	var words, numbers []string
	for _, w := range strings.Fields(name) {
		w = strings.TrimLeftFunc(w, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		if r, _ := utf8.DecodeRuneInString(w); unicode.IsLetter(r) {
			words = append(words, w)
		} else if w != "" {
			numbers = append(numbers, w)
		}
	}
	if len(words) < 2 && len(words) > 0 && len(numbers) > 0 {
		if r, _ := utf8.DecodeRuneInString(words[0]); !unicode.Is(unicode.Han, r) {
			words = append(words, numbers[0])
		}
	} else if len(words) == 0 {
		words = numbers
	}
	var out []rune
	for _, w := range words {
		w = strings.TrimLeftFunc(w, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		if w == "" {
			continue
		}
		r, _ := utf8.DecodeRuneInString(w)
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			if len(out) == 0 {
				return string(r)
			}
			break
		}
		out = append(out, unicode.ToUpper(r))
		if len(out) == 2 {
			break
		}
	}
	if len(out) == 0 {
		return "·"
	}
	return string(out)
}
