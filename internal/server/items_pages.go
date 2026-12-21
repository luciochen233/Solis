package server

// View models and helpers for the assets list (items_list.html) and the item
// form (item_form.html). The handlers themselves stay in handlers.go.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"Solis/internal/db"
)

// locOption is a location as a list or form choice: its full path ("Cabinet / Box").
type locOption struct {
	ID       int64
	Name     string
	Path     string
	Slug     string
	Depth    int
	Archived bool
	Removed  bool
}

// locationOptions orders locations as a tree (parents first) and names each by its path.
func locationOptions(locs []db.Location) []locOption {
	byID := make(map[int64]db.Location, len(locs))
	for _, l := range locs {
		byID[l.ID] = l
	}
	path := func(l db.Location) string {
		parts := []string{l.Name}
		seen := map[int64]bool{l.ID: true}
		cur := l
		for depth := 0; depth < 32 && cur.ParentID.Valid; depth++ {
			p, ok := byID[cur.ParentID.Int64]
			if !ok || seen[p.ID] {
				break
			}
			seen[p.ID] = true
			parts = append([]string{p.Name}, parts...)
			cur = p
		}
		return strings.Join(parts, " / ")
	}
	rows := buildLocationTree(locs)
	out := make([]locOption, 0, len(rows))
	for _, r := range rows {
		out = append(out, locOption{
			ID: r.ID, Name: r.Name, Path: path(r.Location), Slug: r.Slug, Depth: r.Depth,
			Archived: r.LifecycleState == "archived", Removed: r.LifecycleState == "removed",
		})
	}
	return out
}

// itemRow is one row of the assets list.
type itemRow struct {
	db.Item
	URL          string // the item's page
	LocationPath string // full path, "" when unassigned
	FirstTag     string
}

// activeFilter is one chip above the list: what is filtered and the list without it.
type activeFilter struct {
	Label string
	Value string
	Clear string
}

type itemsListView struct {
	Rows        []itemRow
	Total       int // items before filtering (respecting show_removed)
	Filtered    bool
	Filters     []activeFilter
	MoreCount   int // filters hidden behind "Filters" on phones
	Locations   []locOption
	Tags        []db.Tag
	ListURL     string // this list with its query: where lifecycle posts come back to
	HasAnyItems bool
}

// itemURL is the item's own page: /<location>/<slug> when both are known
// (no redirect, no write on GET), else the old ?view= address.
func itemURL(it db.Item) string {
	if it.LocationSlug.Valid && it.LocationSlug.String != "" && it.ShortSlug != "" {
		return "/" + it.LocationSlug.String + "/" + it.ShortSlug
	}
	return fmt.Sprintf("/admin/items?view=%d", it.ID)
}

// listURLWithout is the list URL with one query parameter dropped.
func listURLWithout(q url.Values, drop string) string {
	c := url.Values{}
	for k, v := range q {
		if k != drop {
			c[k] = v
		}
	}
	if e := c.Encode(); e != "" {
		return "/admin/items?" + e
	}
	return "/admin/items"
}

// listNext is where a lifecycle POST from the list returns: the posted "next"
// when it is a list URL, else fallback.
func listNext(r *http.Request, fallback string) string {
	next := r.FormValue("next")
	if next == "" {
		return fallback
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Path != "/admin/items" || strings.Contains(next, "\\") {
		return fallback
	}
	q := u.Query()
	q.Del("view")
	if e := q.Encode(); e != "" {
		return "/admin/items?" + e
	}
	return "/admin/items"
}

// itemFormView is the item form's view model (new and edit).
type itemFormView struct {
	Item        *db.Item
	IsNew       bool
	Action      string
	CancelURL   string
	ItemURL     string
	Title       string
	Locations   []locOption
	Tags        []db.Tag
	Checked     map[int64]bool
	CustomRaw   string
	CatalogJSON template.JS
	MaxMB       int64
	MoreOpen    bool
	Errors      map[string]string // field name → i18n key
	Price       string
	Warranty    string
	ReceiptPDF  bool
}

func (v itemFormView) Err(field string) string { return v.Errors[field] }

// itemFormFields is what the form posted, validated (P-F9). errs maps a field
// to the i18n key of its error.
func itemFormFields(r *http.Request, item *db.Item, defaultLoc int64) (tagIDs []int64, errs map[string]string) {
	errs = map[string]string{}
	item.Name = strings.TrimSpace(r.FormValue("name"))
	if item.Name == "" {
		errs["name"] = "assets.form.err_name"
	} else if len([]rune(item.Name)) > 200 {
		errs["name"] = "assets.form.err_name_long"
	}
	qty, err := strconv.Atoi(strings.TrimSpace(r.FormValue("quantity")))
	if err != nil || qty < 1 {
		errs["quantity"] = "assets.form.err_quantity"
		if err == nil {
			item.Quantity = qty
		}
	} else {
		item.Quantity = qty
	}
	item.Status = r.FormValue("status")
	if !validStatus(item.Status) {
		errs["status"] = "assets.form.err_status"
	}
	item.Description = r.FormValue("description")
	item.ModelNumber = strings.TrimSpace(r.FormValue("model_number"))
	item.SerialNumber = strings.TrimSpace(r.FormValue("serial_number"))
	item.Supplier = strings.TrimSpace(r.FormValue("supplier"))

	if locVal := r.FormValue("location_id"); locVal != "" {
		lid, _ := strconv.ParseInt(locVal, 10, 64)
		item.LocationID = sql.NullInt64{Int64: lid, Valid: true}
	} else {
		item.LocationID = sql.NullInt64{Int64: defaultLoc, Valid: true}
	}

	item.PurchasePrice = sql.NullFloat64{}
	if v := strings.TrimSpace(r.FormValue("purchase_price")); v != "" {
		p, err := strconv.ParseFloat(v, 64)
		if err != nil || p < 0 {
			errs["purchase_price"] = "assets.form.err_price"
		} else {
			item.PurchasePrice = sql.NullFloat64{Float64: p, Valid: true}
		}
	}
	item.PurchaseDate = sql.NullString{}
	if v := strings.TrimSpace(r.FormValue("purchase_date")); v != "" {
		item.PurchaseDate = sql.NullString{String: v, Valid: true}
	}
	item.WarrantyMonths = sql.NullInt64{}
	if v := strings.TrimSpace(r.FormValue("warranty_months")); v != "" {
		wm, err := strconv.ParseInt(v, 10, 64)
		if err != nil || wm < 0 {
			errs["warranty_months"] = "assets.form.err_warranty"
		} else {
			item.WarrantyMonths = sql.NullInt64{Int64: wm, Valid: true}
		}
	}
	item.Birthday = birthdayFromForm(r)
	item.CustomFields = parseCustomFields(r.FormValue("custom_fields"))
	item.PublicNote = cleanText(r.FormValue("public_note"), 300)

	var form map[string][]string
	if r.MultipartForm != nil {
		form = r.MultipartForm.Value
	} else {
		form = r.PostForm
	}
	for _, idStr := range form["tag_ids"] {
		tid, err := strconv.ParseInt(idStr, 10, 64)
		if err == nil {
			tagIDs = append(tagIDs, tid)
		}
	}
	return tagIDs, errs
}

// itemForm builds the form's view model for item (ID 0 = new).
func (s *Server) itemForm(r *http.Request, item *db.Item, customRaw string, errs map[string]string) itemFormView {
	u := uid(r)
	locs, _ := s.db.ListLocations(u, false)
	tags, _ := s.db.ListTags(u, false)
	v := itemFormView{
		Item: item, IsNew: item.ID == 0, Locations: locationOptions(locs), Tags: tags,
		Checked: map[int64]bool{}, CustomRaw: customRaw, MaxMB: s.cfg.Upload.MaxSize, Errors: errs,
	}
	// An item in a removed location, or with a removed tag, keeps it on save.
	if item.LocationID.Valid {
		found := false
		for _, o := range v.Locations {
			if o.ID == item.LocationID.Int64 {
				found = true
				break
			}
		}
		if !found {
			if l, err := s.db.GetLocation(u, item.LocationID.Int64); err == nil {
				v.Locations = append(v.Locations, locOption{ID: l.ID, Name: l.Name, Path: l.Name, Slug: l.Slug, Removed: l.LifecycleState == "removed", Archived: l.LifecycleState == "archived"})
			}
		}
	}
	listed := map[int64]bool{}
	for _, t := range tags {
		listed[t.ID] = true
	}
	for _, t := range item.Tags {
		v.Checked[t.ID] = true
		if !listed[t.ID] {
			v.Tags = append(v.Tags, t)
		}
	}
	if item.PurchasePrice.Valid {
		v.Price = strconv.FormatFloat(item.PurchasePrice.Float64, 'f', -1, 64)
	}
	if item.WarrantyMonths.Valid {
		v.Warranty = strconv.FormatInt(item.WarrantyMonths.Int64, 10)
	}
	v.ReceiptPDF = strings.HasSuffix(strings.ToLower(item.ReceiptPath), ".pdf")
	v.MoreOpen = item.ModelNumber != "" || item.SerialNumber != "" || item.PurchasePrice.Valid || item.PurchaseDate.Valid ||
		item.WarrantyMonths.Valid || item.Supplier != "" || strings.TrimSpace(customRaw) != "" ||
		errs["purchase_price"] != "" || errs["warranty_months"] != ""
	if v.IsNew {
		v.Action = "/admin/items/new"
		v.CancelURL = "/admin/items"
		if item.LocationID.Valid && r.URL.Query().Get("location_id") != "" {
			if l, err := s.db.GetLocation(u, item.LocationID.Int64); err == nil && l.Slug != "" {
				v.CancelURL = "/" + l.Slug
			}
		}
		if b, err := json.Marshal(s.localizedCatalog()); err == nil {
			v.CatalogJSON = template.JS(b)
		} else {
			v.CatalogJSON = "[]"
		}
	} else {
		v.Action = fmt.Sprintf("/admin/items/edit/%d", item.ID)
		v.ItemURL = s.itemPageURL(u, item)
		v.CancelURL = v.ItemURL
	}
	return v
}

// itemPageURL is the owner's canonical page of an item: /<location-slug>/<item-slug>.
func (s *Server) itemPageURL(uid int64, item *db.Item) string {
	locSlug := ""
	if item.LocationID.Valid {
		if loc, err := s.db.GetLocation(uid, item.LocationID.Int64); err == nil {
			locSlug = loc.Slug
		}
	}
	if locSlug == "" {
		locSlug = "default-room"
	}
	itemSlug := fmt.Sprintf("%d", item.ID)
	if link, err := s.db.GetLinkByItemID(uid, item.ID); err == nil {
		itemSlug = link.Slug
	}
	return fmt.Sprintf("/%s/%s", locSlug, itemSlug)
}

// catalogTag finds or creates the tag named after a catalog category and
// reports its id (false when the category is unknown or the tag cannot be made).
func (s *Server) catalogTag(uid int64, categoryID string) (int64, bool) {
	if categoryID == "" {
		return 0, false
	}
	for _, cat := range s.catalog {
		if cat.ID != categoryID {
			continue
		}
		name := s.i18n.T(cat.Name)
		tag, err := s.db.GetTagByName(uid, name)
		if err != nil {
			tag, err = s.db.CreateTag(uid, name, cat.Color, s.i18n.T("wizard.auto_tag_desc"))
		}
		if err != nil {
			return 0, false
		}
		return tag.ID, true
	}
	return 0, false
}

// ownedLocation returns the id from a form or query value when it is one of the
// user's locations that is not removed, else 0.
func (s *Server) ownedLocation(uid int64, raw string) int64 {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	l, err := s.db.GetLocation(uid, id)
	if err != nil || l.LifecycleState == "removed" {
		return 0
	}
	return l.ID
}

// dedupeIDs drops repeated ids, keeping their order.
func dedupeIDs(ids []int64) []int64 {
	seen := map[int64]bool{}
	out := ids[:0]
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// sortedKeys returns a map's keys in order (custom fields are written back sorted, P-F2).
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
