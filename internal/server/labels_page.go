package server

import (
	"database/sql"
	"html/template"
	"log"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"Solis/internal/db"
)

// View models and helpers for the Shortlinks page (/admin/shortener) and the
// Labels page (/admin/print). The handlers themselves are in handlers.go.

// ---------------------------------------------------------------------------
// Slug length: a setting the owner changes on the Shortlinks page
// ---------------------------------------------------------------------------

// slugLengthMu guards s.cfg.Slugs.Length while the owner changes it.
var slugLengthMu sync.Mutex

// loadStoredSettings applies what the owner set in the UI over the config
// file's values, and lower-cases free links' slugs that still have capitals
// (/s/ looks slugs up in lower case). Called once when the routes are built.
func (s *Server) loadStoredSettings() {
	if s.db == nil {
		return
	}
	if n, ok, err := s.db.SlugLength(); err != nil {
		log.Printf("settings: slug length not read: %v", err)
	} else if ok {
		slugLengthMu.Lock()
		s.cfg.Slugs.Length = n
		slugLengthMu.Unlock()
	}
	if changed, skipped, err := s.db.LowercaseSlugs(); err != nil {
		log.Printf("links: lower-casing slugs: %v", err)
	} else {
		if changed > 0 {
			log.Printf("links: %d slug(s) lower-cased", changed)
		}
		for _, sl := range skipped {
			log.Printf("links: slug %q has capitals but its lower-case form is taken; it cannot be reached at /s/", sl)
		}
	}
}

// setSlugLength stores the owner's choice and uses it from now on.
func (s *Server) setSlugLength(n int) error {
	if err := s.db.SetSlugLength(n); err != nil {
		return err
	}
	slugLengthMu.Lock()
	s.cfg.Slugs.Length = n
	slugLengthMu.Unlock()
	return nil
}

func (s *Server) slugLength() int {
	slugLengthMu.Lock()
	defer slugLengthMu.Unlock()
	return s.cfg.Slugs.Length
}

// ---------------------------------------------------------------------------
// Shortlinks page
// ---------------------------------------------------------------------------

// shortlinksView is the Shortlinks page's View.
type shortlinksView struct {
	ShortBase  string // base URL without a trailing slash, e.g. "https://solis.luci.ooo"
	ShortHost  string // the same without the scheme, for the slug prefix
	Rows       []shortlinkRow
	All        int
	Items      int
	Redirects  int
	SlugLength int
	Editing    *db.Link // ?edit=<id>: the dialog opens on load with this link
	OpenNew    bool     // ?new=1: the dialog opens on load, empty
	Archived   bool     // a row is archived (the page says archived links still redirect)
}

// shortlinkRow is one row of the table.
type shortlinkRow struct {
	db.LinkRow
	Kind string // "item" or "redirect"
	// State is the row's state word: the link's own, or for an item link
	// whose item is archived or removed, the item's.
	State      string // active | archived | removed
	ItemState  string // "" unless the item (not the link) is archived/removed
	ItemName   string
	ItemPlace  string
	QRName     string // the QR download's file name stem
	IsRedirect bool
}

func (s *Server) shortlinksView(rows []db.LinkRow, editing *db.Link, openNew bool) shortlinksView {
	base := strings.TrimRight(s.cfg.Server.BaseURL, "/")
	host := base
	if u, err := url.Parse(base); err == nil && u.Host != "" {
		host = u.Host + strings.TrimRight(u.Path, "/")
	}
	v := shortlinksView{ShortBase: base, ShortHost: host, SlugLength: s.slugLength(), Editing: editing, OpenNew: openNew}
	for _, r := range rows {
		row := shortlinkRow{LinkRow: r, State: r.LifecycleState, QRName: r.Slug}
		if r.ItemID.Valid {
			row.Kind = "item"
			row.ItemName = r.ItemName.String
			row.ItemPlace = r.ItemLocation.String
			if row.ItemName != "" {
				row.QRName = row.ItemName
			}
			if st := r.ItemState.String; st == "archived" || st == "removed" {
				row.ItemState = st
			}
			v.Items++
		} else {
			row.Kind = "redirect"
			row.IsRedirect = true
			v.Redirects++
		}
		if row.State == "archived" {
			v.Archived = true
		}
		v.All++
		v.Rows = append(v.Rows, row)
	}
	return v
}

// ---------------------------------------------------------------------------
// Labels page
// ---------------------------------------------------------------------------

// labelsView is the Labels page's View (list and sheet).
type labelsView struct {
	Rows     []labelRow // the items that pass the filters
	Total    int        // items before filtering
	Places   []labelPlace
	Tags     []db.Tag
	Query    string
	Location int64
	Tag      int64
	// Unprinted: ?unprinted=1, only items whose label was never printed (or
	// whose "Last printed" was cleared).
	Unprinted bool
	Filtered  bool // a filter is set

	Sheet    bool         // ?view=sheet
	Labels   []labelRow   // the sheet's labels
	BackHref template.URL // the list with the same filters, for "Back to labels"
}

type labelRow struct {
	ID       int64
	Name     string
	Archived bool
	Path     string // "Office / Desk"
	Slug     string // "" when the item has no link yet
	Href     string // the owner's item page
	Places   string // the location and its ancestors' ids, space-separated (client filter)
	TagIDs   string // space-separated (client filter)
	Search   string // lower-cased name for the client filter
	Printed  labelPrinted
}

// labelPrinted is an item's "Last printed", ready to show: the server's local
// date, the full time for a tooltip and the RFC 3339 value for <time datetime>
// and the client filter. All empty when the label was never printed.
type labelPrinted struct {
	Date string // 2026-12-20
	Full string // 2026-12-20 14:03 CET
	ISO  string // 2026-12-20T13:03:00Z
}

func labelPrintedOf(v sql.NullString) labelPrinted {
	t := db.LabelPrintedTime(v)
	if t.IsZero() {
		return labelPrinted{}
	}
	local := t.In(time.Local)
	return labelPrinted{Date: local.Format("2006-01-02"), Full: local.Format("2006-01-02 15:04 MST"), ISO: t.Format(time.RFC3339)}
}

type labelPlace struct {
	ID    int64
	Path  string
	Depth int
}

// labelsPageData builds the Labels page from the request's filters
// (q, location incl. its sub-locations, tag, repeated id, view=sheet).
func (s *Server) labelsPageData(uid int64, q url.Values) (labelsView, error) {
	items, err := s.db.ListItems(uid, false)
	if err != nil {
		return labelsView{}, err
	}
	locs, _ := s.db.ListLocations(uid, false)
	tags, _ := s.db.ListTags(uid, false)

	v := labelsView{Total: len(items)}
	for _, t := range tags {
		if t.LifecycleState == "active" {
			v.Tags = append(v.Tags, t)
		}
	}

	// Paths and ancestor chains of every (non-removed) location.
	parent := map[int64]int64{}
	names := map[int64]string{}
	for _, l := range locs {
		names[l.ID] = l.Name
		if l.ParentID.Valid && l.ParentID.Int64 != l.ID {
			parent[l.ID] = l.ParentID.Int64
		}
	}
	chain := func(id int64) []int64 {
		var out []int64
		seen := map[int64]bool{}
		for id != 0 && !seen[id] {
			if _, ok := names[id]; !ok {
				break
			}
			seen[id] = true
			out = append(out, id)
			id = parent[id]
		}
		return out
	}
	pathOf := func(id int64) string {
		c := chain(id)
		parts := make([]string, len(c))
		for i, pid := range c {
			parts[len(c)-1-i] = names[pid]
		}
		return strings.Join(parts, " / ")
	}
	for _, row := range buildLocationTree(locs) {
		v.Places = append(v.Places, labelPlace{ID: row.ID, Path: pathOf(row.ID), Depth: row.Depth})
	}

	v.Query = strings.TrimSpace(q.Get("q"))
	v.Location, _ = strconv.ParseInt(q.Get("location"), 10, 64)
	v.Tag, _ = strconv.ParseInt(q.Get("tag"), 10, 64)
	v.Unprinted = q.Get("unprinted") == "1"
	v.Filtered = v.Query != "" || v.Location > 0 || v.Tag > 0 || v.Unprinted
	needle := strings.ToLower(v.Query)

	for _, it := range items {
		row := labelRow{ID: it.ID, Name: it.Name, Archived: it.LifecycleState == "archived", Slug: it.ShortSlug, Search: strings.ToLower(it.Name), Printed: labelPrintedOf(it.LabelPrintedAt)}
		var ids []string
		if it.LocationID.Valid {
			row.Path = pathOf(it.LocationID.Int64)
			if row.Path == "" {
				row.Path = it.LocationName.String
			}
			for _, pid := range chain(it.LocationID.Int64) {
				ids = append(ids, strconv.FormatInt(pid, 10))
			}
		}
		row.Places = strings.Join(ids, " ")
		var tagIDs []string
		hasTag := false
		for _, t := range it.Tags {
			tagIDs = append(tagIDs, strconv.FormatInt(t.ID, 10))
			if t.ID == v.Tag {
				hasTag = true
			}
		}
		row.TagIDs = strings.Join(tagIDs, " ")
		if it.ShortSlug != "" && it.LocationSlug.Valid && it.LocationSlug.String != "" {
			row.Href = "/" + it.LocationSlug.String + "/" + it.ShortSlug
		} else if it.ShortSlug != "" {
			row.Href = "/s/" + it.ShortSlug
		}

		if needle != "" && !strings.Contains(row.Search, needle) {
			continue
		}
		if v.Location > 0 && !strings.Contains(" "+row.Places+" ", " "+strconv.FormatInt(v.Location, 10)+" ") {
			continue
		}
		if v.Tag > 0 && !hasTag {
			continue
		}
		if v.Unprinted && row.Printed.ISO != "" {
			continue
		}
		v.Rows = append(v.Rows, row)
	}

	list := url.Values{}
	if v.Query != "" {
		list.Set("q", v.Query)
	}
	if v.Location > 0 {
		list.Set("location", strconv.FormatInt(v.Location, 10))
	}
	if v.Tag > 0 {
		list.Set("tag", strconv.FormatInt(v.Tag, 10))
	}
	if v.Unprinted {
		list.Set("unprinted", "1")
	}
	v.BackHref = template.URL("/admin/print")
	if enc := list.Encode(); enc != "" {
		// Built from url.Values: safe as a URL.
		v.BackHref = template.URL("/admin/print?" + enc)
	}

	if q.Get("view") != "sheet" {
		return v, nil
	}
	v.Sheet = true
	// The ticked items, in list order; none ticked means the whole filtered list.
	want := map[int64]bool{}
	for _, raw := range q["id"] {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			want[n] = true
		}
	}
	for _, row := range v.Rows {
		if len(want) == 0 || want[row.ID] {
			v.Labels = append(v.Labels, row)
		}
	}
	// Every label on the sheet needs a code: an item without a link gets one now.
	for i := range v.Labels {
		if v.Labels[i].Slug != "" {
			continue
		}
		it, err := s.db.GetItem(uid, v.Labels[i].ID)
		if err != nil {
			continue
		}
		s.syncItemShortlink(uid, it.ID, it.LocationID.Int64)
		if link, err := s.db.GetLinkByItemID(uid, it.ID); err == nil {
			v.Labels[i].Slug = link.Slug
		}
	}
	return v, nil
}
