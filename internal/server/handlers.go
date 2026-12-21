package server

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"Solis/internal/config"
	"Solis/internal/db"
	"Solis/internal/slug"

	"github.com/google/uuid"
)

// PageData is what every page template gets. The shell fields at the top are
// filled by render (Lang, CurrentUser, IsAuthenticated, IsOwner, FoundCount,
// LabelPrinting, Toast/ToastClass from the flash cookie);
// handlers set CSRFToken, ActiveNav and their page's own fields.
type PageData struct {
	Lang       string
	CSRFToken  string
	ActiveNav  string // home | assets | locations | tags | shortener | print | found ("" for none)
	Toast      string // set by render from s.flash; a handler may set it directly
	ToastClass string // s-success | s-danger | s-info | s-warning
	Error      string // login: the alert's title
	ErrorBody  string // login: the alert's body
	Next       string // post-login return path (validated by safeNext)
	FoundCount int    // open found reports of the signed-in user (nav count)
	// AccessLogin offers "Continue with Cloudflare Access" on the sign-in page
	// (off until lucio decides, DECISIONS.md); AccessLoginURL is its target.
	AccessLogin    bool
	AccessLoginURL string
	// View is a page's own view model (a struct of the page agent's choosing),
	// so a new page does not have to add fields here.
	View any
	// Page fields still read by templates outside View.
	Item             *db.Item // item_view.html
	SearchQuery      string   // items_list.html: the filters as asked
	SelectedStatus   string
	SelectedLocation int64
	SelectedTag      int64
	ShowRemoved      bool // list pages: the "Show removed" switch
	IsAuthenticated  bool
	// GuestView makes a public page render as a guest sees it even for a
	// signed-in visitor: someone looking at another user's item or location.
	GuestView       bool
	CurrentUser     *db.User // the signed-in user (nil for guests and guest views)
	IsOwner         bool     // the signed-in user is the owner (global settings)
	LabelPrinting   bool     // a label service is configured and the visitor is signed in
	CurrentLocation *db.Location
}

// LocationTreeRow is a location flattened from the hierarchy in pre-order,
// carrying its nesting depth for the collapsible Locations table.
type LocationTreeRow struct {
	db.Location
	Depth       int
	Indent      int // indentation in px for the name cell
	HasChildren bool
}

// buildLocationTree flattens locations into pre-order rows. Locations whose
// parent is absent from the list (e.g. hidden removed parents) surface at the
// top level so they stay reachable.
func buildLocationTree(locations []db.Location) []LocationTreeRow {
	inList := make(map[int64]bool, len(locations))
	for _, l := range locations {
		inList[l.ID] = true
	}

	childrenOf := map[int64][]db.Location{}
	var roots []db.Location
	for _, l := range locations {
		if l.ParentID.Valid && l.ParentID.Int64 != l.ID && inList[l.ParentID.Int64] {
			childrenOf[l.ParentID.Int64] = append(childrenOf[l.ParentID.Int64], l)
		} else {
			roots = append(roots, l)
		}
	}

	rows := make([]LocationTreeRow, 0, len(locations))
	visited := map[int64]bool{}
	var walk func(l db.Location, depth int)
	walk = func(l db.Location, depth int) {
		if visited[l.ID] {
			return
		}
		visited[l.ID] = true
		kids := childrenOf[l.ID]
		rows = append(rows, LocationTreeRow{Location: l, Depth: depth, Indent: depth * 22, HasChildren: len(kids) > 0})
		for _, k := range kids {
			walk(k, depth+1)
		}
	}
	for _, r := range roots {
		walk(r, 0)
	}
	return rows
}

// ==========================================
// 1. PUBLIC SHORT URL REDIRECT HANDLER
// ==========================================

func (s *Server) handleShortRedirect(w http.ResponseWriter, r *http.Request) {
	slugVal := r.PathValue("slug")
	if slugVal == "" {
		s.render404(w, r)
		return
	}
	slugVal = strings.ToLower(slugVal)

	// Fetch redirect target by slug
	link, err := s.db.PublicLinkBySlug(slugVal)
	if err != nil {
		if err == sql.ErrNoRows {
			s.render404(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	// A removed (soft-deleted) link must stop working for the outside world,
	// and for every user but its owner.
	if link.LifecycleState == "removed" && !s.viewerOwns(r, link.UserID) {
		s.render404(w, r)
		return
	}
	if link.ItemID.Valid {
		// Item links lead to item pages; when those require a login, ask for
		// it here rather than revealing the item's location in the redirect.
		if s.gateGuest(w, r, s.cfg.Server.PublicItems) {
			return
		}
		if owner := s.viewerOwns(r, link.UserID); !owner || wantsGuestPreview(r) {
			// A guest (or another user) gets the item's card right here: the
			// link's target names the item's location, so it is never sent.
			// The owner gets the same card with ?as=guest (a preview, found.go).
			item, err := s.db.GetItem(link.UserID, link.ItemID.Int64)
			if err != nil || item.LifecycleState == "removed" || (!s.cfg.Server.PublicItems && !owner) {
				s.render404(w, r)
				return
			}
			if !owner {
				_ = s.db.IncrementLinkClicks(link.Slug)
			}
			s.renderItemGuest(w, r, item, link.Slug)
			return
		}
		// The owner goes on to the item's page. Not a permanent redirect: the
		// same URL renders in place for a guest, and a browser that cached a
		// 301 would bounce between the two after signing out.
		_ = s.db.IncrementLinkClicks(link.Slug)
		http.Redirect(w, r, link.URL, http.StatusFound)
		return
	}

	// Increment analytics click counter
	_ = s.db.IncrementLinkClicks(link.Slug)

	// Perform redirect
	http.Redirect(w, r, link.URL, http.StatusMovedPermanently)
}

// ==========================================
// 2. AUTHENTICATION & LOGIN HANDLERS
// ==========================================

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.URL.Query().Get("next"))

	// If already authenticated, or Cloudflare Access vouches for the visitor,
	// go straight to the destination
	accessUser, refused := s.accessSignIn(w, r)
	if refused {
		return
	}
	if accessUser != nil || s.isAuthenticated(r) {
		http.Redirect(w, r, nextOrAdmin(next), http.StatusSeeOther)
		return
	}

	s.render(w, r, "login.html", s.loginPage(w, r, next))
}

// safeNext validates a post-login return path. Only a same-site absolute path
// is accepted; anything else yields "". "//host" and "/\host" are
// scheme-relative URLs, and browsers strip tabs and newlines from URLs, so
// both backslashes and control characters are refused outright.
func safeNext(next string) string {
	if next == "" || next[0] != '/' || strings.HasPrefix(next, "//") {
		return ""
	}
	for _, c := range next {
		if c < 0x20 || c == 0x7f || c == '\\' {
			return ""
		}
	}
	if u, err := url.Parse(next); err != nil || u.Scheme != "" || u.Host != "" {
		return ""
	}
	return next
}

func nextOrAdmin(next string) string {
	if next == "" {
		return "/admin"
	}
	return next
}

// gateGuest handles item and location pages for visitors who are not logged
// in. public is the config switch for that kind of page (server.public_items
// or server.public_locations); when it is off the visitor is sent to the login
// page (and back to the same URL afterwards) and gateGuest reports true. It
// runs before any database lookup so the response does not reveal whether the
// page exists.
func (s *Server) gateGuest(w http.ResponseWriter, r *http.Request, public bool) bool {
	if public || s.isAuthenticated(r) {
		return false
	}
	http.Redirect(w, r, "/admin/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
	return true
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	if !s.authLimiter.Allow(ip) {
		data := s.loginPage(w, r, safeNext(r.FormValue("next")))
		data.Error, data.ErrorBody = "login.error.throttled", "login.error.throttled_body"
		s.renderStatus(w, r, http.StatusTooManyRequests, "login.html", data)
		return
	}

	// Validate CSRF
	if !verifyCSRF(r) {
		http.Error(w, "Invalid CSRF token", http.StatusForbidden)
		return
	}

	username := r.FormValue("username")
	password := r.FormValue("password")
	next := safeNext(r.FormValue("next"))

	// Verify Admin Credentials using Bcrypt. Compare the username in constant
	// time and always run the bcrypt check so response timing does not reveal
	// whether the username was valid. bcrypt runs through the concurrency gate.
	usernameOK := subtle.ConstantTimeCompare([]byte(username), []byte(s.cfg.Admin.Username)) == 1
	passwordOK, available := s.pwGate.Check(s.cfg.Admin.PasswordHash, password)
	if !available {
		w.Header().Set("Retry-After", "1")
		data := s.loginPage(w, r, next)
		data.Error, data.ErrorBody = "login.error.busy", "login.error.busy_body"
		s.renderStatus(w, r, http.StatusServiceUnavailable, "login.html", data)
		return
	}
	if usernameOK && passwordOK {
		// The password is the owner's: it signs in user 1.
		token, err := s.sessions.Create(db.OwnerID)
		if err != nil {
			http.Error(w, "Session creation failed", http.StatusInternalServerError)
			return
		}

		http.SetCookie(w, &http.Cookie{
			Name:     "session",
			Value:    token,
			Path:     "/",
			HttpOnly: true,
			Secure:   s.isHTTPS(),
			SameSite: http.SameSiteLaxMode,
			MaxAge:   int(time.Duration(s.cfg.Admin.SessionHours) * time.Hour / time.Second),
		})

		s.authLimiter.Forget(ip) // only failed attempts should throttle an IP
		log.Printf("admin login ok from %s", ip)
		http.Redirect(w, r, nextOrAdmin(next), http.StatusSeeOther)
		return
	}

	// IP only — the submitted username may be a mistyped password.
	log.Printf("admin login FAILED from %s", ip)
	data := s.loginPage(w, r, next)
	data.Error, data.ErrorBody = "login.error.mismatch", "login.error.mismatch_body"
	s.renderStatus(w, r, http.StatusUnauthorized, "login.html", data)
}

// loginPage is the sign-in page's data. Error and ErrorBody, when set, are
// i18n keys (login.error.*): the template translates them.
func (s *Server) loginPage(w http.ResponseWriter, r *http.Request, next string) PageData {
	return PageData{
		CSRFToken: s.csrfToken(w, r),
		Next:      next,
		// The Access button stays off until lucio decides (DECISIONS.md).
		AccessLogin:    false,
		AccessLoginURL: nextOrAdmin(next),
	}
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie("session")
	if err == nil {
		s.sessions.Delete(cookie.Value)
	}

	// Expire session cookie
	http.SetCookie(w, &http.Cookie{
		Name:     "session",
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})

	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}

// ==========================================
// 3. ASSET INVENTORY ITEMS CRUD HANDLERS
// ==========================================

func (s *Server) handleAdminItems(w http.ResponseWriter, r *http.Request) {
	csrf := s.csrfToken(w, r)
	uid := uid(r)
	q := r.URL.Query()
	showRemoved := q.Get("show_removed") == "1"
	locations, _ := s.db.ListLocations(uid, showRemoved)
	tags, _ := s.db.ListTags(uid, showRemoved)

	// 1. DETAIL VIEW MODE (Upgrade / Redirect to clean URL format)
	if s.redirectItemView(w, r, uid) {
		return
	}

	// 2. LIST ALL ITEMS MODE (With filter / search criteria)
	searchQuery := strings.TrimSpace(q.Get("search"))
	statusQuery := q.Get("status")
	locationQuery := q.Get("location")
	tagQuery := q.Get("tag")

	allItems, err := s.db.ListItems(uid, showRemoved)
	if err != nil {
		http.Error(w, "Failed to load assets", http.StatusInternalServerError)
		return
	}

	// Apply filtering in memory (simple and extremely fast on SQLite dataset)
	var filteredItems []db.Item
	var locFilterID int64
	if locationQuery != "" {
		locFilterID, _ = strconv.ParseInt(locationQuery, 10, 64)
	}

	var tagFilterID int64
	if tagQuery != "" {
		tagFilterID, _ = strconv.ParseInt(tagQuery, 10, 64)
	}

	needle := strings.ToLower(searchQuery)
	for _, item := range allItems {
		matchesSearch := needle == "" ||
			strings.Contains(strings.ToLower(item.Name), needle) ||
			strings.Contains(strings.ToLower(item.ModelNumber), needle) ||
			strings.Contains(strings.ToLower(item.SerialNumber), needle)

		matchesStatus := statusQuery == "" || item.Status == statusQuery

		matchesLocation := locationQuery == "" || (item.LocationID.Valid && item.LocationID.Int64 == locFilterID)

		matchesTag := true
		if tagFilterID > 0 {
			matchesTag = false
			for _, t := range item.Tags {
				if t.ID == tagFilterID {
					matchesTag = true
					break
				}
			}
		}

		if matchesSearch && matchesStatus && matchesLocation && matchesTag {
			filteredItems = append(filteredItems, item)
		}
	}

	view := itemsListView{Total: len(allItems), Locations: locationOptions(locations), Tags: tags, HasAnyItems: len(allItems) > 0}
	paths := map[int64]string{}
	for _, o := range view.Locations {
		paths[o.ID] = o.Path
	}
	for _, it := range filteredItems {
		row := itemRow{Item: it, URL: itemURL(it)}
		if it.LocationID.Valid {
			row.LocationPath = paths[it.LocationID.Int64]
			if row.LocationPath == "" && it.LocationName.Valid {
				row.LocationPath = it.LocationName.String
			}
		}
		if len(it.Tags) > 0 {
			row.FirstTag = it.Tags[0].Name
		}
		view.Rows = append(view.Rows, row)
	}
	view.Sort = sortItemRows(view.Rows, q)
	// Chips for the filters that are set, each linking to the list without it.
	if searchQuery != "" {
		view.Filters = append(view.Filters, activeFilter{Label: s.i18n.T("assets.filter.search"), Value: searchQuery, Clear: listURLWithout(q, "search")})
	}
	if statusQuery != "" {
		v := statusQuery
		if validStatus(statusQuery) {
			v = s.i18n.T(statusKey(statusQuery))
		}
		view.Filters = append(view.Filters, activeFilter{Label: s.i18n.T("assets.filter.status"), Value: v, Clear: listURLWithout(q, "status")})
		view.MoreCount++
	}
	if locationQuery != "" {
		v := paths[locFilterID]
		if v == "" {
			v = locationQuery
		}
		view.Filters = append(view.Filters, activeFilter{Label: s.i18n.T("assets.filter.location"), Value: v, Clear: listURLWithout(q, "location")})
		view.MoreCount++
	}
	if tagQuery != "" {
		v := tagQuery
		for _, t := range tags {
			if t.ID == tagFilterID {
				v = t.Name
			}
		}
		view.Filters = append(view.Filters, activeFilter{Label: s.i18n.T("assets.filter.tag"), Value: v, Clear: listURLWithout(q, "tag")})
		view.MoreCount++
	}
	if showRemoved {
		view.Filters = append(view.Filters, activeFilter{Label: s.i18n.T("common.show_removed"), Clear: listURLWithout(q, "show_removed")})
		view.MoreCount++
	}
	view.Filtered = searchQuery != "" || statusQuery != "" || locationQuery != "" || tagQuery != ""
	view.ListURL = "/admin/items"
	if e := q.Encode(); e != "" {
		view.ListURL += "?" + e
	}

	data := PageData{
		CSRFToken:        csrf,
		ActiveNav:        "assets",
		SearchQuery:      searchQuery,
		SelectedStatus:   statusQuery,
		SelectedLocation: locFilterID,
		SelectedTag:      tagFilterID,
		ShowRemoved:      showRemoved,
		View:             view,
	}

	s.render(w, r, "items_list.html", data)
}

// redirectItemView answers the old ?view=<id> URLs (on /admin and
// /admin/items) with a temporary redirect to the item's page, and reports
// whether it did. An id that is not the user's is ignored like a missing one.
// The redirect is 302, not 301: the item's URL changes when it moves, so a
// browser must not cache it. An item has a page only through its short link;
// one that has none (an item from before links existed) gets it here, which
// is the one write this GET can make and the same one saving the item makes.
func (s *Server) redirectItemView(w http.ResponseWriter, r *http.Request, uid int64) bool {
	q := r.URL.Query()
	id, err := strconv.ParseInt(q.Get("view"), 10, 64)
	if err != nil {
		return false
	}
	item, err := s.db.GetItem(uid, id)
	if err != nil {
		return false
	}
	if _, err := s.db.GetLinkByItemID(uid, item.ID); errors.Is(err, sql.ErrNoRows) {
		s.syncItemShortlink(uid, item.ID, item.LocationID.Int64)
	}
	if _, err := s.db.GetLinkByItemID(uid, item.ID); err != nil {
		return false
	}
	q.Del("view")
	target := s.itemPageURL(uid, item)
	if e := q.Encode(); e != "" {
		target += "?" + e
	}
	http.Redirect(w, r, target, http.StatusFound)
	return true
}

func (s *Server) handleItemNew(w http.ResponseWriter, r *http.Request) {
	u := uid(r)
	// "Add item here" on a location page sends ?location_id= (P-F3).
	locID := s.ownedLocation(u, r.URL.Query().Get("location_id"))
	if locID == 0 {
		var err error
		if locID, err = s.db.GetLastUsedLocationID(u); err != nil {
			locID = s.db.DefaultLocationID(u)
		}
	}
	item := &db.Item{Quantity: 1, Status: "In Use", LocationID: sql.NullInt64{Int64: locID, Valid: true}}
	data := PageData{
		CSRFToken: s.csrfToken(w, r),
		ActiveNav: "assets",
		View:      s.itemForm(r, item, "", nil),
	}
	s.render(w, r, "item_form.html", data)
}

func (s *Server) localizedCatalog() []config.CatalogCategory {
	result := make([]config.CatalogCategory, len(s.catalog))
	for i, cat := range s.catalog {
		result[i] = config.CatalogCategory{
			ID:    cat.ID,
			Name:  s.i18n.T(cat.Name),
			Color: cat.Color,
			Items: make([]config.CatalogItem, len(cat.Items)),
		}
		for j, item := range cat.Items {
			result[i].Items[j] = config.CatalogItem{
				Name:   s.i18n.T(item.Name),
				Brands: item.Brands,
			}
		}
	}
	return result
}

// flashFileRejected queues the warning for an upload that was refused (P-F8);
// the rest of the record was saved.
func (s *Server) flashFileRejected(w http.ResponseWriter, photo, receipt bool) bool {
	switch {
	case photo && receipt:
		s.flash(w, flashWarning, "toast.item.files_rejected")
	case photo:
		s.flash(w, flashWarning, "toast.item.photo_rejected")
	case receipt:
		s.flash(w, flashWarning, "toast.item.receipt_rejected")
	default:
		return false
	}
	return true
}

func (s *Server) handleItemCreate(w http.ResponseWriter, r *http.Request) {
	// Limit file uploads to prevent resource exhaustion attacks
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.Upload.MaxSize*1024*1024)
	if err := r.ParseMultipartForm(s.cfg.Upload.MaxSize * 1024 * 1024); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			s.uploadTooBig(w, r)
			return
		}
		http.Error(w, "Invalid upload", http.StatusBadRequest)
		return
	}

	uid := uid(r)
	if r.FormValue("wizard_flow") == "true" {
		// Quick add: a record from the catalog picks alone, finished on the edit page.
		category := r.FormValue("category")
		itemVal := r.FormValue("item")
		brand := r.FormValue("brand")

		// 1. The posted location when it is the user's (P-F3), else the last used one.
		lastLocID := s.ownedLocation(uid, r.FormValue("location_id"))
		if lastLocID == 0 {
			var err error
			if lastLocID, err = s.db.GetLastUsedLocationID(uid); err != nil {
				lastLocID = s.db.DefaultLocationID(uid)
			}
		}
		locID := sql.NullInt64{Int64: lastLocID, Valid: true}

		// 2. The name from the picks
		var name string
		if brand != "" && brand != "Other" && itemVal != "" && itemVal != "Other" {
			name = brand + " " + itemVal
		} else if itemVal != "" && itemVal != "Other" {
			name = itemVal
		} else if category != "" && category != "Other" {
			catName := category
			for _, cat := range s.catalog {
				if cat.ID == category {
					catName = s.i18n.T(cat.Name)
					break
				}
			}
			name = catName + " " + s.i18n.T("wizard.asset_suffix")
		} else {
			name = s.i18n.T("wizard.new_asset")
		}

		// 3. Auto-tag with the selected catalog category
		var tagIDs []int64
		if tid, ok := s.catalogTag(uid, category); ok {
			tagIDs = append(tagIDs, tid)
		}

		// No description is written (P-F5): it would end up on labels.
		item := &db.Item{
			Name:       name,
			Quantity:   1,
			Status:     "In Storage",
			LocationID: locID,
		}

		createdItem, err := s.db.CreateItem(uid, item, tagIDs)
		if errors.Is(err, sql.ErrNoRows) {
			s.render404(w, r)
			return
		}
		if err != nil {
			log.Printf("Error creating wizard item: %v", err)
			http.Error(w, "Failed to create item", http.StatusInternalServerError)
			return
		}

		s.syncItemShortlink(uid, createdItem.ID, lastLocID)

		// Straight to the edit page so the rest can be filled in
		s.flash(w, flashSuccess, "toast.item.created_refine")
		http.Redirect(w, r, fmt.Sprintf("/admin/items/edit/%d", createdItem.ID), http.StatusSeeOther)
		return
	}

	item := &db.Item{}
	tagIDs, errs := itemFormFields(r, item, s.db.DefaultLocationID(uid))
	if tid, ok := s.catalogTag(uid, r.FormValue("catalog_category")); ok {
		tagIDs = append(tagIDs, tid)
	}
	tagIDs = dedupeIDs(tagIDs)
	if len(errs) > 0 {
		// Nothing is stored; the form comes back with what was typed (files must be chosen again).
		for _, id := range tagIDs {
			item.Tags = append(item.Tags, db.Tag{ID: id})
		}
		s.renderItemFormErrors(w, r, item, r.FormValue("custom_fields"), errs)
		return
	}

	// Handle secure file uploads (photo and receipt)
	imagePath, _, imgRejected := s.saveUpload(r, "image", true)
	receiptPath, _, recRejected := s.saveUpload(r, "receipt", false)
	item.ImagePath = imagePath
	item.ReceiptPath = receiptPath

	createdItem, err := s.db.CreateItem(uid, item, tagIDs)
	if errors.Is(err, sql.ErrNoRows) {
		// A location or tag that is not this user's (or does not exist).
		s.removeUploads(imagePath, receiptPath)
		s.render404(w, r)
		return
	}
	if err != nil {
		s.removeUploads(imagePath, receiptPath)
		log.Printf("Error creating item: %v", err)
		http.Error(w, "Failed to create item", http.StatusInternalServerError)
		return
	}

	// AUTOMATICALLY GENERATE & SYNC A SHORT LINK
	s.syncItemShortlink(uid, createdItem.ID, item.LocationID.Int64)

	if !s.flashFileRejected(w, imgRejected, recRejected) {
		s.flash(w, flashSuccess, "toast.item.created")
	}
	http.Redirect(w, r, s.itemPageURL(uid, createdItem), http.StatusSeeOther)
}

// removeUploads deletes files stored for a record that was not saved.
func (s *Server) removeUploads(names ...string) {
	for _, n := range names {
		if n != "" {
			_ = os.Remove(filepath.Join(s.cfg.Upload.Dir, n))
		}
	}
}

// renderItemFormErrors shows the form again with the posted values and an error per field (P-F9).
func (s *Server) renderItemFormErrors(w http.ResponseWriter, r *http.Request, item *db.Item, customRaw string, errs map[string]string) {
	data := PageData{
		CSRFToken:  s.csrfToken(w, r),
		ActiveNav:  "assets",
		View:       s.itemForm(r, item, customRaw, errs),
		Toast:      s.i18n.T("assets.form.err_toast"),
		ToastClass: "s-danger",
	}
	s.renderStatus(w, r, http.StatusUnprocessableEntity, "item_form.html", data)
}

func (s *Server) handleItemEdit(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	item, err := s.db.GetItem(uid(r), id)
	if err != nil {
		s.render404(w, r)
		return
	}

	data := PageData{
		CSRFToken: s.csrfToken(w, r),
		ActiveNav: "assets",
		View:      s.itemForm(r, item, formatCustomFields(item.CustomFields), nil),
	}
	s.render(w, r, "item_form.html", data)
}

func (s *Server) handleItemSave(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	uid := uid(r)
	item, err := s.db.GetItem(uid, id)
	if err != nil {
		s.render404(w, r)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.Upload.MaxSize*1024*1024)
	if err := r.ParseMultipartForm(s.cfg.Upload.MaxSize * 1024 * 1024); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			s.uploadTooBig(w, r)
			return
		}
		http.Error(w, "Invalid upload", http.StatusBadRequest)
		return
	}

	tagIDs, errs := itemFormFields(r, item, s.db.DefaultLocationID(uid))
	tagIDs = dedupeIDs(tagIDs)
	if len(errs) > 0 {
		item.Tags = nil
		for _, tid := range tagIDs {
			item.Tags = append(item.Tags, db.Tag{ID: tid})
		}
		s.renderItemFormErrors(w, r, item, r.FormValue("custom_fields"), errs)
		return
	}

	// New files replace the old ones; "Remove" clears them. Old files go only
	// once the record is saved.
	var drop []string
	newImage, hasNewImg, imgRejected := s.saveUpload(r, "image", true)
	if hasNewImg {
		drop = append(drop, item.ImagePath)
		item.ImagePath = newImage
	} else if r.FormValue("remove_image") == "1" && item.ImagePath != "" {
		drop = append(drop, item.ImagePath)
		item.ImagePath = ""
	}
	newReceipt, hasNewRec, recRejected := s.saveUpload(r, "receipt", false)
	if hasNewRec {
		drop = append(drop, item.ReceiptPath)
		item.ReceiptPath = newReceipt
	} else if r.FormValue("remove_receipt") == "1" && item.ReceiptPath != "" {
		drop = append(drop, item.ReceiptPath)
		item.ReceiptPath = ""
	}

	err = s.db.UpdateItem(uid, item, tagIDs)
	if errors.Is(err, sql.ErrNoRows) {
		s.removeUploads(newImage, newReceipt)
		s.render404(w, r)
		return
	}
	if err != nil {
		s.removeUploads(newImage, newReceipt)
		http.Error(w, "Failed to update item", http.StatusInternalServerError)
		return
	}
	s.removeUploads(drop...)

	s.syncItemShortlink(uid, item.ID, item.LocationID.Int64)

	if !s.flashFileRejected(w, imgRejected, recRejected) {
		s.flash(w, flashSuccess, "toast.item.saved")
	}
	http.Redirect(w, r, s.itemPageURL(uid, item), http.StatusSeeOther)
}

func (s *Server) handleItemRemove(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	if !s.itemLifecycleDone(w, r, s.db.SoftRemoveItem(uid(r), id)) {
		return
	}
	s.flash(w, flashSuccess, "toast.item.removed")
	http.Redirect(w, r, lifecycleNext(r, "/admin/items"), http.StatusSeeOther)
}

func (s *Server) handleItemArchive(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	if !s.itemLifecycleDone(w, r, s.db.ArchiveItem(uid(r), id)) {
		return
	}
	s.flash(w, flashSuccess, "toast.item.archived")
	http.Redirect(w, r, lifecycleNext(r, "/admin/items"), http.StatusSeeOther)
}

func (s *Server) handleItemRestore(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	if !s.itemLifecycleDone(w, r, s.db.RestoreItem(uid(r), id)) {
		return
	}
	s.flash(w, flashSuccess, "toast.item.restored")
	http.Redirect(w, r, lifecycleNext(r, "/admin/items?show_removed=1"), http.StatusSeeOther)
}

func (s *Server) handleItemPermanentDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	// Only a removed item can be deleted forever (the two-step the pages
	// offer: Remove, then Delete forever). An item that is not this user's is
	// "not found": nothing is touched, and the answer is the same as for a
	// missing one.
	u := uid(r)
	item, err := s.db.GetItem(u, id)
	if err == nil && item.LifecycleState != "removed" {
		s.flash(w, flashDanger, "toast.item.delete_not_removed")
		back := safeNext(r.FormValue("next"))
		if back == "" {
			back = s.itemPageURL(u, item)
		}
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if err == nil {
		if item.ImagePath != "" {
			_ = os.Remove(filepath.Join(s.cfg.Upload.Dir, item.ImagePath))
		}
		if item.ReceiptPath != "" {
			_ = os.Remove(filepath.Join(s.cfg.Upload.Dir, item.ReceiptPath))
		}
		s.dropExternalShortLink(u, id)
		_ = s.db.DeleteItem(u, id)
	}
	s.flash(w, flashSuccess, "toast.item.deleted")
	http.Redirect(w, r, lifecycleNext(r, "/admin/items?show_removed=1"), http.StatusSeeOther)
}

// itemLifecycleDone reports whether an item's Remove, Archive or Restore
// went through; if not it has answered: a missing item, or another user's,
// is the not-found page (nothing changed, no success toast).
func (s *Server) itemLifecycleDone(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return true
	}
	if errors.Is(err, sql.ErrNoRows) {
		s.render404(w, r)
		return false
	}
	log.Printf("item lifecycle %s for user %d: %v", r.URL.Path, uid(r), err)
	http.Error(w, s.i18n.T("api.status_failed"), http.StatusInternalServerError)
	return false
}

// lifecycleNext is where an item's Remove, Archive, Restore or Delete
// forever goes back to: the posted next (any same-site path, e.g. the item's
// own page or a location page; the list's own URL is cleaned by listNext),
// else fallback.
func lifecycleNext(r *http.Request, fallback string) string {
	next := safeNext(r.FormValue("next"))
	if next == "" {
		return fallback
	}
	if strings.HasPrefix(next, "/admin/items?") || next == "/admin/items" {
		return listNext(r, fallback)
	}
	return next
}

// ==========================================
// 4. LOCATIONS MANAGEMENT HANDLERS
// ==========================================

func (s *Server) handleAdminLocations(w http.ResponseWriter, r *http.Request) {
	csrf := s.csrfToken(w, r)
	u := uid(r)
	showRemoved := r.URL.Query().Get("show_removed") == "1"
	tree, err := s.userTree(u, showRemoved)
	if err != nil {
		log.Printf("locations for user %d: %v", u, err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	v := &locationsView{Tree: tree, Options: tree.options(), ShowRemoved: showRemoved, Next: "/admin/locations", MaxGrid: db.MaxGridSize}
	if showRemoved {
		v.Next = "/admin/locations?show_removed=1"
	}
	defaults := 0
	for _, n := range tree.Order {
		if n.LifecycleState != "removed" {
			v.LocCount++
			if n.IsDefault {
				defaults++
			}
		}
		v.ItemCount += n.Direct
	}
	v.OnlyDefault = v.LocCount == defaults
	if editIDStr := r.URL.Query().Get("edit"); editIDStr != "" {
		if id, err := strconv.ParseInt(editIDStr, 10, 64); err == nil {
			if n := tree.ByID[id]; n != nil && n.LifecycleState != "removed" {
				v.Editing = n
			}
		}
	}

	s.render(w, r, "locations.html", PageData{CSRFToken: csrf, ActiveNav: "locations", ShowRemoved: showRemoved, View: v})
}

func (s *Server) handleLocationCreate(w http.ResponseWriter, r *http.Request) {
	u := uid(r)
	next := formNext(r, "/admin/locations")
	name := strings.TrimSpace(r.FormValue("name"))
	desc := strings.TrimSpace(r.FormValue("description"))
	parentID, ok := parentFromForm(r)
	if !ok {
		s.render404(w, r)
		return
	}
	if name == "" {
		s.flash(w, flashDanger, "toast.location.name_required")
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	rows, cols, gridOK := gridFromForm(r)
	if !gridOK {
		s.flash(w, flashDanger, "toast.location.grid_invalid", strconv.Itoa(db.MaxGridSize))
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}

	loc, err := s.db.CreateLocation(u, name, desc, parentID, "")
	if errors.Is(err, sql.ErrNoRows) {
		// The parent is not this user's (or does not exist).
		s.render404(w, r)
		return
	}
	if err != nil {
		log.Printf("create location for user %d: %v", u, err)
		s.flash(w, flashDanger, "toast.location.failed")
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}

	if rows > 0 && cols > 0 {
		if err := s.db.SetLocationGrid(u, loc.ID, rows, cols); err != nil {
			key, args := gridErrorToast(err)
			s.flash(w, flashDanger, key, args...)
			http.Redirect(w, r, next, http.StatusSeeOther)
			return
		}
	}

	s.flash(w, flashSuccess, "toast.location.created")
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// parseGridSize reads the container array dimensions from the location form.
// Returns 0,0 when the container array option is unchecked or values are invalid.
func parseGridSize(r *http.Request) (int64, int64) {
	if r.FormValue("is_array") == "" {
		return 0, 0
	}
	rows, _ := strconv.ParseInt(r.FormValue("grid_rows"), 10, 64)
	cols, _ := strconv.ParseInt(r.FormValue("grid_cols"), 10, 64)
	if rows < 1 || cols < 1 || rows > db.MaxGridSize || cols > db.MaxGridSize {
		return 0, 0
	}
	return rows, cols
}

// handleLocationEditPage serves the GET links used around the app (e.g. the
// folder view's "Edit Location" button) by opening the edit form on the
// Locations page.
func (s *Server) handleLocationEditPage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	http.Redirect(w, r, "/admin/locations?edit="+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

func (s *Server) handleLocationEdit(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	u := uid(r)
	cur, err := s.db.GetLocation(u, id)
	if err != nil {
		s.render404(w, r)
		return
	}
	next := formNext(r, "/admin/locations")
	back := func(kind, key string, args ...string) {
		s.flash(w, kind, key, args...)
		http.Redirect(w, r, next, http.StatusSeeOther)
	}

	name := strings.TrimSpace(r.FormValue("name"))
	desc := strings.TrimSpace(r.FormValue("description"))
	parentID, ok := parentFromForm(r)
	if !ok {
		s.render404(w, r)
		return
	}
	if id == s.db.DefaultLocationID(u) {
		// The Default Room keeps its name and stays at the top; its
		// description and drawer grid may change.
		if name == "" {
			name = cur.Name
		}
		if parentID.Valid {
			back(flashDanger, "toast.location.default_locked")
			return
		}
	}
	if name == "" {
		back(flashDanger, "toast.location.name_required")
		return
	}
	if parentID.Valid && s.isDescendantOf(u, id, parentID.Int64) {
		back(flashDanger, "toast.location.cycle")
		return
	}
	rows, cols, gridOK := gridFromForm(r)
	if !gridOK {
		back(flashDanger, "toast.location.grid_invalid", strconv.Itoa(db.MaxGridSize))
		return
	}
	// Check the grid before anything is saved, so a refused resize changes nothing.
	if n, err := s.db.DrawersOutside(u, id, rows, cols); err != nil {
		log.Printf("edit location %d: %v", id, err)
		back(flashDanger, "toast.location.failed")
		return
	} else if n > 0 {
		back(flashDanger, "toast.location.grid_shrink", strconv.Itoa(n))
		return
	}

	if err := s.db.UpdateLocation(u, id, name, desc, parentID, cur.ImagePath); errors.Is(err, sql.ErrNoRows) {
		s.render404(w, r)
		return
	} else if isDefaultRoomErr(err) {
		back(flashDanger, "toast.location.default_locked")
		return
	} else if err != nil {
		log.Printf("edit location %d: %v", id, err)
		back(flashDanger, "toast.location.failed")
		return
	}
	if err := s.db.SetLocationGrid(u, id, rows, cols); err != nil {
		key, args := gridErrorToast(err)
		back(flashDanger, key, args...)
		return
	}

	// The location's own page follows a rename (its address is the name).
	if next == "/"+cur.Slug {
		if after, err := s.db.GetLocation(u, id); err == nil {
			next = "/" + after.Slug
		}
	}
	back(flashSuccess, "toast.location.saved")
}

func (s *Server) handleLocationRemove(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	err = s.db.SoftRemoveLocation(uid(r), id)
	s.lifecycleDone(w, r, err, "toast.location.removed", "toast.location.default_locked", "toast.location.failed", formNext(r, "/admin/locations"))
}

func (s *Server) handleLocationArchive(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	err = s.db.ArchiveLocation(uid(r), id)
	s.lifecycleDone(w, r, err, "toast.location.archived", "toast.location.default_locked", "toast.location.failed", formNext(r, "/admin/locations"))
}

func (s *Server) handleLocationRestore(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	err = s.db.RestoreLocation(uid(r), id)
	s.lifecycleDone(w, r, err, "toast.location.restored", "toast.location.default_locked", "toast.location.failed", formNext(r, "/admin/locations?show_removed=1"))
}

func (s *Server) handleLocationPermanentDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	err = s.db.DeleteLocation(uid(r), id)
	s.lifecycleDone(w, r, err, "toast.location.deleted", "toast.location.default_locked", "toast.location.failed", formNext(r, "/admin/locations?show_removed=1"))
}

// ==========================================
// 4b. CONTAINER ARRAY DRAWER HANDLERS
// ==========================================

// redirectToArray sends the user back to the container array folder view,
// with a success toast (an i18n key under toast.*).
func (s *Server) redirectToArray(w http.ResponseWriter, r *http.Request, arrayID int64, toastKey string) {
	target := "/admin/locations"
	if array, err := s.db.GetLocation(uid(r), arrayID); err == nil && array.Slug != "" {
		target = "/" + array.Slug
	}
	s.flash(w, flashSuccess, toastKey)
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) handleDrawerCreate(w http.ResponseWriter, r *http.Request) {
	arrayID, err := strconv.ParseInt(r.FormValue("array_id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	row, err1 := strconv.ParseInt(r.FormValue("row"), 10, 64)
	col, err2 := strconv.ParseInt(r.FormValue("col"), 10, 64)
	if err1 != nil || err2 != nil || row < 0 || col < 0 || row >= db.MaxGridSize || col >= db.MaxGridSize {
		s.backToArray(w, r, arrayID, flashDanger, "toast.drawer.out_of_bounds")
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = s.i18n.TF("drawer.default_name", cellCode(row, col))
	}
	color := cleanHex(r.FormValue("color"))

	if _, err := s.db.CreateDrawer(uid(r), arrayID, row, col, name, color); errors.Is(err, sql.ErrNoRows) {
		s.render404(w, r)
		return
	} else if err != nil {
		s.backToArray(w, r, arrayID, flashDanger, drawerErrKey(err))
		return
	}

	s.backToArray(w, r, arrayID, flashSuccess, "toast.drawer.created")
}

func (s *Server) handleDrawerEdit(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	u := uid(r)
	drawer, err := s.db.GetLocation(u, id)
	if err != nil {
		s.render404(w, r)
		return
	}
	backID := drawer.ParentID.Int64 // the grid it was in; 0: the Locations page

	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = drawer.Name
	}
	// A form without a colour keeps the stored one (an old form must not blank it).
	color := drawer.Color
	if r.Form.Has("color") {
		if c := strings.TrimSpace(r.FormValue("color")); c == "" {
			color = ""
		} else if c = cleanHex(c); c != "" {
			color = c
		}
	}

	parentID := drawer.ParentID
	if parentVal := strings.TrimSpace(r.FormValue("parent_id")); parentVal != "" {
		pid, perr := strconv.ParseInt(parentVal, 10, 64)
		if perr == nil && pid != id {
			parentID = sql.NullInt64{Int64: pid, Valid: true}
		}
	}

	if parentID.Valid && parentID != drawer.ParentID && s.isDescendantOf(u, id, parentID.Int64) {
		s.backToArray(w, r, backID, flashDanger, "toast.location.cycle")
		return
	}
	if err := s.db.UpdateDrawer(u, id, name, color, parentID); errors.Is(err, sql.ErrNoRows) {
		s.render404(w, r)
		return
	} else if err != nil {
		log.Printf("edit drawer %d: %v", id, err)
		s.backToArray(w, r, backID, flashDanger, "toast.drawer.save_failed")
		return
	}

	if parentID != drawer.ParentID {
		s.backToArray(w, r, backID, flashSuccess, "toast.drawer.moved_out", s.pathOf(u, parentID.Int64))
		return
	}
	s.backToArray(w, r, backID, flashSuccess, "toast.drawer.saved")
}

func (s *Server) handleDrawerRemove(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	u := uid(r)
	drawer, err := s.db.GetLocation(u, id)
	if err != nil {
		s.render404(w, r)
		return
	}
	if err := s.db.SoftRemoveLocation(u, id); errors.Is(err, sql.ErrNoRows) {
		s.render404(w, r)
		return
	} else if err != nil {
		log.Printf("remove drawer %d: %v", id, err)
		s.backToArray(w, r, drawer.ParentID.Int64, flashDanger, "toast.location.failed")
		return
	}
	s.backToArray(w, r, drawer.ParentID.Int64, flashSuccess, "toast.drawer.removed")
}

// handleDrawerMove: POST /admin/drawers/move (drawer_id, row, col) moves a
// drawer to another cell of its grid, swapping with a drawer already there.
//
//	200 {"status":"success","drawer":{"id","row","col","cell"},"swapped":{…}|null}
//	400 {"error","code":"bad_request"|"refused"}, 404 {"error","code":"not_found"}
func (s *Server) handleDrawerMove(w http.ResponseWriter, r *http.Request) {
	drawerID, err := strconv.ParseInt(r.FormValue("drawer_id"), 10, 64)
	row, err1 := strconv.ParseInt(r.FormValue("row"), 10, 64)
	col, err2 := strconv.ParseInt(r.FormValue("col"), 10, 64)
	if err != nil || err1 != nil || err2 != nil {
		s.moveJSONError(w, http.StatusBadRequest, "toast.drawer.out_of_bounds", "bad_request")
		return
	}

	swap, err := s.db.MoveDrawer(uid(r), drawerID, row, col)
	if errors.Is(err, sql.ErrNoRows) {
		s.moveJSONError(w, http.StatusNotFound, "api.gone", "not_found")
		return
	}
	if err != nil {
		s.moveJSONError(w, http.StatusBadRequest, drawerErrKey(err), "refused")
		return
	}

	answer := map[string]any{
		"status":  "success",
		"message": "Drawer moved successfully",
		"drawer":  cellJSON{ID: swap.DrawerID, Row: swap.Row, Col: swap.Col, Cell: cellCode(swap.Row, swap.Col)},
		"swapped": nil,
	}
	if swap.SwappedID != 0 {
		answer["swapped"] = cellJSON{ID: swap.SwappedID, Row: swap.FromRow, Col: swap.FromCol, Cell: cellCode(swap.FromRow, swap.FromCol)}
	}
	writeJSON(w, http.StatusOK, answer)
}

// ==========================================
// 5. TAGS MANAGEMENT HANDLERS
// ==========================================

func (s *Server) handleAdminTags(w http.ResponseWriter, r *http.Request) {
	csrf := s.csrfToken(w, r)
	u := uid(r)
	showRemoved := r.URL.Query().Get("show_removed") == "1"
	tags, err := s.db.ListTags(u, showRemoved)
	if err != nil {
		log.Printf("tags for user %d: %v", u, err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	counts, _ := s.db.ItemCountsByTag(u)

	v := &tagsView{ShowRemoved: showRemoved, Colors: tagColors}
	editID, _ := strconv.ParseInt(r.URL.Query().Get("edit"), 10, 64)
	for _, t := range tags {
		v.Rows = append(v.Rows, tagRow{Tag: t, Count: counts[t.ID], IsDefault: isDefaultTag(t)})
	}
	for i := range v.Rows {
		if editID != 0 && v.Rows[i].ID == editID && v.Rows[i].LifecycleState != "removed" {
			v.Editing = &v.Rows[i]
		}
	}

	s.render(w, r, "tags.html", PageData{CSRFToken: csrf, ActiveNav: "tags", ShowRemoved: showRemoved, View: v})
}

func (s *Server) handleTagCreate(w http.ResponseWriter, r *http.Request) {
	next := formNext(r, "/admin/tags")
	name := strings.TrimSpace(r.FormValue("name"))
	desc := strings.TrimSpace(r.FormValue("description"))
	if name == "" {
		s.flash(w, flashDanger, "toast.tag.name_required")
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	// No colour on the form: the database's default applies.
	color := cleanHex(r.FormValue("color"))
	if other, taken := s.db.TagNameTaken(uid(r), name, 0); taken {
		s.flash(w, flashDanger, "toast.tag.duplicate", other)
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}

	if _, err := s.db.CreateTag(uid(r), name, color, desc); db.IsDuplicateTag(err) {
		s.flash(w, flashDanger, "toast.tag.duplicate", name)
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	} else if err != nil {
		log.Printf("create tag: %v", err)
		s.flash(w, flashDanger, "toast.tag.failed")
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}

	s.flash(w, flashSuccess, "toast.tag.created")
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (s *Server) handleTagEdit(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	u := uid(r)
	tag, err := s.db.GetTag(u, id)
	if err != nil {
		s.render404(w, r)
		return
	}
	next := formNext(r, "/admin/tags")
	back := func(kind, key string, args ...string) {
		s.flash(w, kind, key, args...)
		http.Redirect(w, r, next, http.StatusSeeOther)
	}

	name := strings.TrimSpace(r.FormValue("name"))
	desc := strings.TrimSpace(r.FormValue("description"))
	if name == "" {
		back(flashDanger, "toast.tag.name_required")
		return
	}
	// A form without a colour keeps the stored one.
	color := tag.Color
	if c := cleanHex(r.FormValue("color")); c != "" {
		color = c
	}
	if other, taken := s.db.TagNameTaken(u, name, id); taken {
		back(flashDanger, "toast.tag.duplicate", other)
		return
	}

	if err := s.db.UpdateTag(u, id, name, color, desc); errors.Is(err, sql.ErrNoRows) {
		s.render404(w, r)
		return
	} else if isDefaultRoomErr(err) {
		back(flashDanger, "toast.tag.default_locked")
		return
	} else if db.IsDuplicateTag(err) {
		back(flashDanger, "toast.tag.duplicate", name)
		return
	} else if err != nil {
		log.Printf("edit tag %d: %v", id, err)
		back(flashDanger, "toast.tag.failed")
		return
	}
	back(flashSuccess, "toast.tag.saved")
}

func (s *Server) handleTagRemove(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	err = s.db.SoftRemoveTag(uid(r), id)
	s.lifecycleDone(w, r, err, "toast.tag.removed", "toast.tag.default_locked", "toast.tag.failed", formNext(r, "/admin/tags"))
}

func (s *Server) handleTagArchive(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	err = s.db.ArchiveTag(uid(r), id)
	s.lifecycleDone(w, r, err, "toast.tag.archived", "toast.tag.default_locked", "toast.tag.failed", formNext(r, "/admin/tags"))
}

func (s *Server) handleTagRestore(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	err = s.db.RestoreTag(uid(r), id)
	s.lifecycleDone(w, r, err, "toast.tag.restored", "toast.tag.default_locked", "toast.tag.failed", formNext(r, "/admin/tags?show_removed=1"))
}

func (s *Server) handleTagPermanentDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	err = s.db.DeleteTag(uid(r), id)
	s.lifecycleDone(w, r, err, "toast.tag.deleted", "toast.tag.default_locked", "toast.tag.failed", formNext(r, "/admin/tags?show_removed=1"))
}

// ==========================================
// 6. SHORTENER / LINK REDIRECT HANDLERS
// ==========================================

func (s *Server) handleAdminShortener(w http.ResponseWriter, r *http.Request) {
	csrf := s.csrfToken(w, r)
	showRemoved := r.URL.Query().Get("show_removed") == "1"
	rows, err := s.db.ListLinkRows(uid(r), showRemoved)
	if err != nil {
		http.Error(w, "Failed to load short links", http.StatusInternalServerError)
		return
	}

	// ?edit=<id> opens the edit dialog on load (deep link, and the way back
	// after a refused edit); only the user's own free links can be edited.
	var editLink *db.Link
	if editIDStr := r.URL.Query().Get("edit"); editIDStr != "" {
		id, err := strconv.ParseInt(editIDStr, 10, 64)
		if err == nil {
			if l, err := s.db.GetLink(uid(r), id); err == nil && !l.ItemID.Valid {
				editLink = l
			}
		}
	}

	data := PageData{
		CSRFToken:   csrf,
		ActiveNav:   "shortener",
		ShowRemoved: showRemoved,
		View:        s.shortlinksView(rows, editLink, editLink == nil && r.URL.Query().Get("new") == "1"),
	}
	s.render(w, r, "shortener.html", data)
}

func (s *Server) handleLinkCreate(w http.ResponseWriter, r *http.Request) {
	// Slugs are looked up in lower case (/s/Warranty1 finds "warranty1"), so
	// they are stored that way.
	slugVal := strings.ToLower(strings.TrimSpace(r.FormValue("slug")))
	urlVal := strings.TrimSpace(r.FormValue("url"))
	// A refused form goes back with the dialog open.
	back := "/admin/shortener?new=1"

	if urlVal == "" {
		s.flash(w, flashDanger, "toast.link.url_required")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}

	if !isValidRedirectURL(urlVal) {
		s.flash(w, flashDanger, "toast.link.url_invalid")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}

	// Auto generate slug if left blank
	if slugVal == "" {
		length := s.slugLength()
		for i := 0; i < 10; i++ {
			temp := slug.Generate(length)
			exists, _ := s.db.SlugExists(temp)
			if !exists {
				slugVal = temp
				break
			}
		}
	}

	// Validate slug syntax using glimmer validator
	if err := slug.Validate(slugVal); err != nil {
		s.flash(w, flashDanger, slugErrorToast(err))
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}

	// Validate duplicate slug
	exists, _ := s.db.SlugExists(slugVal)
	if exists {
		s.flash(w, flashDanger, "toast.link.slug_exists")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}

	_, err := s.db.CreateLink(uid(r), slugVal, urlVal, "admin", sql.NullInt64{Valid: false})
	if err != nil {
		http.Error(w, "Failed to create short link", http.StatusInternalServerError)
		return
	}

	s.flash(w, flashSuccess, "toast.link.created")
	http.Redirect(w, r, "/admin/shortener", http.StatusSeeOther)
}

func (s *Server) handleLinkSave(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	if _, err := s.db.GetLink(uid(r), id); err != nil {
		s.render404(w, r)
		return
	}

	slugVal := strings.ToLower(strings.TrimSpace(r.FormValue("slug")))
	urlVal := strings.TrimSpace(r.FormValue("url"))
	back := "/admin/shortener?edit=" + strconv.FormatInt(id, 10)

	// Validate slug
	if err := slug.Validate(slugVal); err != nil {
		s.flash(w, flashDanger, slugErrorToast(err))
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}

	if !isValidRedirectURL(urlVal) {
		s.flash(w, flashDanger, "toast.link.url_invalid")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}

	// Check if this slug is taken by ANOTHER link ID (of any user: slugs
	// are public URLs, one namespace for everyone)
	if taken, _ := s.db.SlugTakenByOther(slugVal, id); taken {
		s.flash(w, flashDanger, "toast.link.slug_exists")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}

	_ = s.db.UpdateLink(uid(r), id, slugVal, urlVal)
	s.flash(w, flashSuccess, "toast.link.saved")
	http.Redirect(w, r, "/admin/shortener", http.StatusSeeOther)
}

func (s *Server) handleLinkRemove(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	_ = s.db.SoftRemoveLink(uid(r), id)
	s.flash(w, flashSuccess, "toast.link.removed")
	http.Redirect(w, r, "/admin/shortener", http.StatusSeeOther)
}

func (s *Server) handleLinkArchive(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	_ = s.db.ArchiveLink(uid(r), id)
	s.flash(w, flashSuccess, "toast.link.archived")
	http.Redirect(w, r, "/admin/shortener", http.StatusSeeOther)
}

func (s *Server) handleLinkRestore(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	// Restore also brings an archived link back (Unarchive); go back to the
	// view the request came from.
	back := "/admin/shortener"
	if link, err := s.db.GetLink(uid(r), id); err == nil && link.LifecycleState == "removed" {
		back = "/admin/shortener?show_removed=1"
	}
	_ = s.db.RestoreLink(uid(r), id)
	s.flash(w, flashSuccess, "toast.link.restored")
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (s *Server) handleLinkPermanentDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	_ = s.db.DeleteLink(uid(r), id)
	s.flash(w, flashSuccess, "toast.link.deleted")
	http.Redirect(w, r, "/admin/shortener?show_removed=1", http.StatusSeeOther)
}

func (s *Server) handleSlugLengthUpdate(w http.ResponseWriter, r *http.Request) {
	lengthStr := strings.TrimSpace(r.FormValue("slug_length"))
	length, err := strconv.Atoi(lengthStr)
	if err != nil || length < 3 || length > 16 {
		s.flash(w, flashDanger, "toast.link.length_range")
		http.Redirect(w, r, "/admin/shortener", http.StatusSeeOther)
		return
	}

	// Stored, so a restart keeps it (labels_page.go).
	if err := s.setSlugLength(length); err != nil {
		log.Printf("slug length: %v", err)
		http.Error(w, "Failed to save the slug length", http.StatusInternalServerError)
		return
	}

	s.flash(w, flashSuccess, "toast.link.length_set", strconv.Itoa(length))
	http.Redirect(w, r, "/admin/shortener", http.StatusSeeOther)
}

// ==========================================
// 7. LABELS & PRINT ENGINE HANDLER
// ==========================================

func (s *Server) handlePrintLabels(w http.ResponseWriter, r *http.Request) {
	csrf := s.csrfToken(w, r)
	view, err := s.labelsPageData(uid(r), r.URL.Query())
	if err != nil {
		http.Error(w, "Failed to load labels", http.StatusInternalServerError)
		return
	}

	data := PageData{
		CSRFToken: csrf,
		ActiveNav: "print",
		View:      view,
	}
	s.render(w, r, "print_labels.html", data)
}

// ==========================================
// 8. SECURITY PRIVATE MEDIA UPLOAD HELPERS
// ==========================================

func (s *Server) saveUploadedFile(r *http.Request, fieldName string, isImage bool) (string, bool) {
	name, saved, _ := s.saveUpload(r, fieldName, isImage)
	return name, saved
}

// saveUpload stores the uploaded file of fieldName. saved: a file was stored
// under name; rejected: a file was sent but its type is not accepted (or it
// could not be written), so the caller can say so (P-F8).
func (s *Server) saveUpload(r *http.Request, fieldName string, isImage bool) (name string, saved, rejected bool) {
	file, hdr, err := r.FormFile(fieldName)
	if err != nil {
		return "", false, false // No file uploaded or empty
	}
	defer file.Close()
	if hdr != nil && hdr.Size == 0 {
		return "", false, false
	}

	// Sniff MIME type using standard 512-byte detection
	buffer := make([]byte, 512)
	n, _ := file.Read(buffer)
	mimeType := http.DetectContentType(buffer[:n])
	file.Seek(0, io.SeekStart)

	// Validate content types
	if isImage {
		switch mimeType {
		case "image/jpeg", "image/png", "image/webp":
			// Allow
		default:
			log.Printf("Rejected image upload. Invalid MIME type: %s", mimeType)
			return "", false, true
		}
	} else {
		switch mimeType {
		case "image/jpeg", "image/png", "image/webp", "application/pdf":
			// Allow
		default:
			log.Printf("Rejected receipt document. Invalid MIME type: %s", mimeType)
			return "", false, true
		}
	}

	// Name the file by a random UUID plus an extension derived from the sniffed
	// content type — never from the client-supplied filename.
	ext := map[string]string{
		"image/jpeg":      ".jpg",
		"image/png":       ".png",
		"image/webp":      ".webp",
		"application/pdf": ".pdf",
	}[mimeType]

	uniqueFilename := fmt.Sprintf("%s%s", uuid.New().String(), ext)
	outPath := filepath.Join(s.cfg.Upload.Dir, uniqueFilename)

	outFile, err := os.Create(outPath)
	if err != nil {
		log.Printf("Error creating upload output file: %v", err)
		return "", false, true
	}
	defer outFile.Close()

	_, err = io.Copy(outFile, file)
	if err != nil {
		log.Printf("Error writing file contents: %v", err)
		outFile.Close()
		_ = os.Remove(outPath)
		return "", false, true
	}

	return uniqueFilename, true, false
}

// Custom Fields Textarea parser: translates key: value lines to SQLite JSON
func parseCustomFields(raw string) string {
	lines := strings.Split(raw, "\n")
	m := make(map[string]string)
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) == 2 {
			key := strings.TrimSpace(parts[0])
			val := strings.TrimSpace(parts[1])
			if key != "" && val != "" {
				m[key] = val
			}
		}
	}

	b, _ := json.Marshal(m)
	return string(b)
}

// Translates SQLite JSON string back to Key: Value lines for easy text form editing
func formatCustomFields(jsonStr string) string {
	if jsonStr == "" || jsonStr == "{}" {
		return ""
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(jsonStr), &m); err != nil {
		return ""
	}
	var sb strings.Builder
	for _, k := range sortedKeys(m) {
		sb.WriteString(fmt.Sprintf("%s: %s\n", k, m[k]))
	}
	return sb.String()
}

func isValidRedirectURL(u string) bool {
	return strings.HasPrefix(u, "/") || strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://")
}

func (s *Server) resolveRoomTag(locationID int64, tagIDs []int64) []int64 {
	return tagIDs
}

// syncItemShortlink automatically synchronizes the shortlink URL target as
// /{location_slug}/{item_slug} for one of the user's items.
func (s *Server) syncItemShortlink(uid, itemID int64, locID int64) {
	var locSlug string
	loc, err := s.db.GetLocation(uid, locID)
	if err == nil {
		locSlug = loc.Slug
	} else {
		locSlug = "default-room"
	}

	link, err := s.db.GetLinkByItemID(uid, itemID)
	if err != nil {
		if err == sql.ErrNoRows {
			// Generate clean, collision-resistant slug
			slugVal, err := slug.GenerateItemSlug(itemID, s.cfg.Slugs.Length, s.db.Conn)
			if err == nil && slugVal != "" {
				newURL := fmt.Sprintf("/%s/%s", locSlug, slugVal)
				_, _ = s.db.CreateLink(uid, slugVal, newURL, "admin", sql.NullInt64{Int64: itemID, Valid: true})
			}
		}
		return
	}

	newURL := fmt.Sprintf("/%s/%s", locSlug, link.Slug)
	_ = s.db.UpdateLink(uid, link.ID, link.Slug, newURL)
}

// isDescendantOf recursively checks if a location is a child/descendant of another to prevent cyclic nesting loops
func (s *Server) isDescendantOf(uid, parentID, childID int64) bool {
	for depth := 0; depth < 64; depth++ {
		if parentID == childID {
			return true
		}
		child, err := s.db.GetLocation(uid, childID)
		if err != nil || !child.ParentID.Valid {
			return false
		}
		childID = child.ParentID.Int64
	}
	return true // a loop already: refuse to make it worse
}

func (s *Server) handlePublicFallback(w http.ResponseWriter, r *http.Request) {
	path := r.PathValue("path")
	path = strings.Trim(path, "/")
	if path == "" {
		http.Redirect(w, r, "/admin", http.StatusSeeOther)
		return
	}

	parts := strings.Split(path, "/")
	if len(parts) == 1 {
		r.SetPathValue("location_slug", parts[0])
		s.handleFolderView(w, r)
		return
	} else if len(parts) == 2 {
		r.SetPathValue("location_slug", parts[0])
		r.SetPathValue("item_slug", parts[1])
		s.handlePublicItemView(w, r)
		return
	}

	s.render404(w, r)
}

func (s *Server) handleFolderView(w http.ResponseWriter, r *http.Request) {
	if s.gateGuest(w, r, s.cfg.Server.PublicLocations) {
		return
	}
	slugVal := r.PathValue("location_slug")
	if slugVal == "" {
		s.render404(w, r)
		return
	}
	slugVal = strings.ToLower(slugVal)

	loc, err := s.db.PublicLocationBySlug(slugVal)
	if err != nil {
		if err == sql.ErrNoRows {
			s.render404(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	// Only the location's own user gets the admin view; any other user is a
	// guest here, and sees what a guest may see: the name and the
	// description, never what is kept there.
	isAuth := s.viewerOwns(r, loc.UserID)
	if !isAuth && (loc.LifecycleState == "removed" || !s.cfg.Server.PublicLocations) {
		s.render404(w, r)
		return
	}
	if !isAuth {
		s.render(w, r, "location_public.html", PageData{CSRFToken: s.csrfToken(w, r), CurrentLocation: loc, GuestView: true})
		return
	}

	showRemoved := r.URL.Query().Get("show_removed") == "1"
	v, err := s.folderViewFor(loc.UserID, loc, showRemoved)
	if err != nil {
		log.Printf("location page %s: %v", loc.Slug, err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	s.render(w, r, "location_folder.html", PageData{
		CSRFToken:       s.csrfToken(w, r),
		ActiveNav:       "locations",
		CurrentLocation: loc,
		ShowRemoved:     showRemoved,
		View:            v,
	})
}

// handlePublicItemView serves /<location>/<slug>. The item's owner gets the
// item page at its canonical URL (renderItemOwner, item_view.go); anyone else
// is sent to /s/<slug> whatever the location part says, so a guest never
// learns where the item is kept from a URL (renderItemGuest, found.go).
func (s *Server) handlePublicItemView(w http.ResponseWriter, r *http.Request) {
	if s.gateGuest(w, r, s.cfg.Server.PublicItems) {
		return
	}
	locationSlug := r.PathValue("location_slug")
	itemSlug := r.PathValue("item_slug")

	link, err := s.db.PublicLinkBySlug(itemSlug)
	if err != nil {
		if err == sql.ErrNoRows {
			s.render404(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	if !link.ItemID.Valid {
		s.render404(w, r)
		return
	}

	// The link's user owns the item; everything below reads that user's
	// rows only, and only that user, signed in, gets the admin view.
	owner := link.UserID
	isOwner := s.viewerOwns(r, owner)
	item, err := s.db.GetItem(owner, link.ItemID.Int64)
	if err != nil {
		s.render404(w, r)
		return
	}
	// A removed (soft-deleted) item is gone as far as visitors (and other
	// users) are concerned; so is every item when items are not public.
	if !isOwner && (item.LifecycleState == "removed" || !s.cfg.Server.PublicItems || link.LifecycleState == "removed") {
		s.render404(w, r)
		return
	}

	if !isOwner {
		target := "/s/" + link.Slug
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusFound)
		return
	}

	var correctLocationSlug string
	if item.LocationID.Valid {
		loc, err := s.db.GetLocation(owner, item.LocationID.Int64)
		if err == nil {
			correctLocationSlug = loc.Slug
		}
	}
	if correctLocationSlug == "" {
		correctLocationSlug = "default-room"
	}
	if correctLocationSlug != locationSlug {
		// Not permanent: the canonical URL changes whenever the item moves.
		target := fmt.Sprintf("/%s/%s", correctLocationSlug, itemSlug)
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusFound)
		return
	}

	s.renderItemOwner(w, r, item, link.Slug)
}

func (s *Server) handleItemMove(w http.ResponseWriter, r *http.Request) {
	itemIDStr := r.FormValue("item_id")
	locIDStr := r.FormValue("location_id")

	itemID, err1 := strconv.ParseInt(itemIDStr, 10, 64)
	locID, err2 := strconv.ParseInt(locIDStr, 10, 64)
	if err1 != nil || err2 != nil {
		http.Error(w, "Invalid item_id or location_id", http.StatusBadRequest)
		return
	}

	// MoveItems refuses a removed item and a target that is not one of the
	// user's active locations, exactly like a missing one (item.md §5.4).
	_, err := s.db.MoveItems(uid(r), []db.ItemMove{{ID: itemID, LocationID: locID}})
	if errors.Is(err, sql.ErrNoRows) {
		if r.FormValue("next") == "item" {
			s.render404(w, r) // a form post from a page: answer with a page
			return
		}
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if err != nil {
		log.Printf("move item %d for user %d: %v", itemID, uid(r), err)
		http.Error(w, "Failed to move item", http.StatusInternalServerError)
		return
	}

	s.syncItemShortlink(uid(r), itemID, locID)

	itemURL := s.itemURLFor(uid(r), itemID)
	if r.FormValue("next") == "item" {
		s.flash(w, flashSuccess, "toast.item.moved", s.locationPathText(uid(r), locID))
		http.Redirect(w, r, itemURL, http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "message": "Item moved successfully", "url": itemURL})
}

// handleLocationMove: POST /admin/locations/move (location_id, parent_id; 0 or
// missing = top level).
//
//	200 {"status":"success","location":{"id","parent_id","path"},"from":<old parent id or 0>}
//	400 {"error","code":"bad_request"|"cycle"|"default"}, 404 {"error","code":"not_found"}
func (s *Server) handleLocationMove(w http.ResponseWriter, r *http.Request) {
	locID, err1 := strconv.ParseInt(r.FormValue("location_id"), 10, 64)
	parentID, err2 := strconv.ParseInt(r.FormValue("parent_id"), 10, 64)
	if err1 != nil {
		s.moveJSONError(w, http.StatusBadRequest, "api.gone", "bad_request")
		return
	}
	if err2 != nil || parentID < 0 {
		parentID = 0
	}
	u := uid(r)
	loc, err := s.db.GetLocation(u, locID)
	if err != nil {
		s.moveJSONError(w, http.StatusNotFound, "api.gone", "not_found")
		return
	}
	if locID == s.db.DefaultLocationID(u) {
		s.moveJSONError(w, http.StatusBadRequest, "toast.location.default_locked", "default")
		return
	}
	if locID == parentID || (parentID > 0 && s.isDescendantOf(u, locID, parentID)) {
		s.moveJSONError(w, http.StatusBadRequest, "toast.location.cycle", "cycle")
		return
	}

	if err := s.db.MoveLocationParent(u, locID, parentID); errors.Is(err, sql.ErrNoRows) {
		s.moveJSONError(w, http.StatusNotFound, "api.gone", "not_found")
		return
	} else if err != nil {
		log.Printf("move location %d: %v", locID, err)
		s.moveJSONError(w, http.StatusInternalServerError, "toast.location.failed", "failed")
		return
	}

	var parent any
	if parentID > 0 {
		parent = parentID
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"message":  "Location moved successfully",
		"location": map[string]any{"id": locID, "parent_id": parent, "path": s.pathOf(u, locID)},
		"from":     loc.ParentID.Int64,
	})
}

// birthdayFromForm reads the item form's birthday. Anything that is not a
// real YYYY-MM-DD date is dropped: the value is printed on labels and shown
// to guests as it is stored.
func birthdayFromForm(r *http.Request) sql.NullString {
	value := strings.TrimSpace(r.FormValue("birthday"))
	if _, err := time.Parse("2006-01-02", value); err != nil {
		return sql.NullString{}
	}
	return sql.NullString{String: value, Valid: true}
}
