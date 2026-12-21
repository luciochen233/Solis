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
// LabelPrinting, GuestLocations, Toast/ToastClass from the flash cookie);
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
	View           any
	GuestLocations bool // location pages are open to guests (show links to them)
	// Public "found item" card and its admin list
	FoundSlug        string
	FoundRef         string // slug as printed on the label (upper case)
	FoundContact     string
	FoundReported    bool
	FoundLimited     bool
	FoundReports     []db.FoundReport
	MailReady        bool
	Items            []db.Item
	Item             *db.Item
	Locations        []db.Location
	Tags             []db.Tag
	Links            []db.Link
	EditingLocation  *db.Location
	EditingTag       *db.Tag
	EditingLink      *db.Link
	EditingItem      *db.Item
	FormMode         bool
	ViewMode         bool
	CustomFieldsRaw  string
	CustomFieldsMap  map[string]string
	SearchQuery      string
	SelectedStatus   string
	SelectedLocation int64
	SelectedTag      int64
	CatalogJSON      string
	SlugLength       int
	ShowRemoved      bool
	IsAuthenticated  bool
	// GuestView makes a public page render as a guest sees it even for a
	// signed-in visitor: someone looking at another user's item or location.
	GuestView       bool
	CurrentUser     *db.User // the signed-in user (nil for guests and guest views)
	IsOwner         bool     // the signed-in user is the owner (global settings)
	LabelPrinting   bool     // a label service is configured and the visitor is signed in
	CurrentLocation *db.Location
	Breadcrumbs     []db.Location
	ChildLocations  []db.Location
	DrawerGrid      [][]DrawerCell
	LocationTree    []LocationTreeRow
}

// DrawerCell is one slot of a container array grid; Drawer is nil for empty slots.
type DrawerCell struct {
	Row    int64
	Col    int64
	Drawer *db.Drawer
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
		if !s.viewerOwns(r, link.UserID) {
			// A guest (or another user) gets the item's card right here: the
			// link's target names the item's location, so it is never sent.
			item, err := s.db.GetItem(link.UserID, link.ItemID.Int64)
			if err != nil || item.LifecycleState == "removed" || !s.cfg.Server.PublicItems {
				s.render404(w, r)
				return
			}
			_ = s.db.IncrementLinkClicks(link.Slug)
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
	showRemoved := r.URL.Query().Get("show_removed") == "1"
	locations, _ := s.db.ListLocations(uid, showRemoved)
	tags, _ := s.db.ListTags(uid, showRemoved)

	// 1. DETAIL VIEW MODE (Upgrade / Redirect to clean URL format)
	if s.redirectItemView(w, r, uid) {
		return
	}

	// 2. LIST ALL ITEMS MODE (With filter / search criteria)
	searchQuery := r.URL.Query().Get("search")
	statusQuery := r.URL.Query().Get("status")
	locationQuery := r.URL.Query().Get("location")
	tagQuery := r.URL.Query().Get("tag")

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

	for _, item := range allItems {
		matchesSearch := searchQuery == "" ||
			strings.Contains(strings.ToLower(item.Name), strings.ToLower(searchQuery)) ||
			strings.Contains(strings.ToLower(item.ModelNumber), strings.ToLower(searchQuery)) ||
			strings.Contains(strings.ToLower(item.SerialNumber), strings.ToLower(searchQuery))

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

	data := PageData{
		CSRFToken:        csrf,
		ActiveNav:        "assets",
		Items:            filteredItems,
		Locations:        locations,
		Tags:             tags,
		SearchQuery:      searchQuery,
		SelectedStatus:   statusQuery,
		SelectedLocation: locFilterID,
		SelectedTag:      tagFilterID,
		ShowRemoved:      showRemoved,
	}

	s.render(w, r, "items.html", data)
}

// redirectItemView answers the old ?view=<id> URLs (on /admin and
// /admin/items) with a redirect to the item's page, and reports whether it
// did. An id that is not the user's is ignored like a missing one.
func (s *Server) redirectItemView(w http.ResponseWriter, r *http.Request, uid int64) bool {
	viewIDStr := r.URL.Query().Get("view")
	if viewIDStr == "" {
		return false
	}
	id, err := strconv.ParseInt(viewIDStr, 10, 64)
	if err != nil {
		return false
	}
	item, err := s.db.GetItem(uid, id)
	if err != nil {
		return false
	}
	var locSlug string
	if item.LocationID.Valid {
		loc, err := s.db.GetLocation(uid, item.LocationID.Int64)
		if err == nil {
			locSlug = loc.Slug
		}
	}
	if locSlug == "" {
		locSlug = "default-room"
	}

	var itemSlug string
	link, err := s.db.GetLinkByItemID(uid, item.ID)
	if err == nil {
		itemSlug = link.Slug
	} else {
		itemSlug, _ = slug.GenerateItemSlug(item.ID, s.cfg.Slugs.Length, s.db.Conn)
		if itemSlug != "" {
			newURL := fmt.Sprintf("/%s/%s", locSlug, itemSlug)
			_, _ = s.db.CreateLink(uid, itemSlug, newURL, "admin", sql.NullInt64{Int64: item.ID, Valid: true})
		}
	}
	if itemSlug == "" {
		return false
	}
	http.Redirect(w, r, fmt.Sprintf("/%s/%s?%s", locSlug, itemSlug, r.URL.RawQuery), http.StatusMovedPermanently)
	return true
}

func (s *Server) handleItemNew(w http.ResponseWriter, r *http.Request) {
	locations, _ := s.db.ListLocations(uid(r), false)
	tags, _ := s.db.ListTags(uid(r), false)

	catalogJSON, err := json.Marshal(s.localizedCatalog())
	if err != nil {
		catalogJSON = []byte("[]")
	}

	data := PageData{
		CSRFToken:   s.csrfToken(w, r),
		ActiveNav:   "assets",
		Locations:   locations,
		Tags:        tags,
		FormMode:    true,
		CatalogJSON: string(catalogJSON),
	}
	s.render(w, r, "items.html", data)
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

func (s *Server) handleItemCreate(w http.ResponseWriter, r *http.Request) {
	// Limit file uploads to prevent resource exhaustion attacks
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.Upload.MaxSize*1024*1024)
	if err := r.ParseMultipartForm(s.cfg.Upload.MaxSize * 1024 * 1024); err != nil {
		http.Error(w, "Upload exceeds maximum limit", http.StatusBadRequest)
		return
	}

	uid := uid(r)
	if r.FormValue("wizard_flow") == "true" {
		category := r.FormValue("category")
		itemVal := r.FormValue("item")
		brand := r.FormValue("brand")

		// 1. Determine the last used location ID
		lastLocID, err := s.db.GetLastUsedLocationID(uid)
		if err != nil {
			lastLocID = s.db.DefaultLocationID(uid)
		}
		locID := sql.NullInt64{Int64: lastLocID, Valid: true}

		// 2. Format a beautiful name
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
		for _, cat := range s.catalog {
			if cat.ID == category {
				tagName := s.i18n.T(cat.Name)
				tag, err := s.db.GetTagByName(uid, tagName)
				if err != nil {
					tag, err = s.db.CreateTag(uid, tagName, cat.Color, s.i18n.T("wizard.auto_tag_desc"))
				}
				if err == nil {
					tagIDs = append(tagIDs, tag.ID)
				}
				break
			}
		}
		tagIDs = s.resolveRoomTag(lastLocID, tagIDs)

		// 4. Construct category description
		var desc string
		catLabel := category
		for _, cat := range s.catalog {
			if cat.ID == category {
				catLabel = s.i18n.T(cat.Name)
				break
			}
		}
		desc = s.i18n.TF("wizard.auto_desc", catLabel, itemVal, brand)

		item := &db.Item{
			Name:        name,
			Description: desc,
			Quantity:    1,
			Status:      "In Storage",
			LocationID:  locID,
		}

		// 5. Create the item record
		createdItem, err := s.db.CreateItem(uid, item, tagIDs)
		if err != nil {
			log.Printf("Error creating wizard item: %v", err)
			http.Error(w, "Failed to create item", http.StatusInternalServerError)
			return
		}

		// 6. Automatically generate and sync short link target as /{location_slug}/{item_slug}
		s.syncItemShortlink(uid, createdItem.ID, lastLocID)

		// 7. Redirect straight to the Edit page so the user can modify any further details
		s.flash(w, flashSuccess, "toast.item.created_refine")
		http.Redirect(w, r, fmt.Sprintf("/admin/items/edit/%d", createdItem.ID), http.StatusSeeOther)
		return
	}

	name := r.FormValue("name")
	qty, _ := strconv.Atoi(r.FormValue("quantity"))
	desc := r.FormValue("description")
	model := r.FormValue("model_number")
	serial := r.FormValue("serial_number")
	status := r.FormValue("status")
	supplier := r.FormValue("supplier")

	var locID sql.NullInt64
	if locVal := r.FormValue("location_id"); locVal != "" {
		id, _ := strconv.ParseInt(locVal, 10, 64)
		locID = sql.NullInt64{Int64: id, Valid: true}
	} else {
		locID = sql.NullInt64{Int64: s.db.DefaultLocationID(uid), Valid: true}
	}

	var price sql.NullFloat64
	if priceVal := r.FormValue("purchase_price"); priceVal != "" {
		p, _ := strconv.ParseFloat(priceVal, 64)
		price = sql.NullFloat64{Float64: p, Valid: true}
	}

	var date sql.NullString
	if dateVal := r.FormValue("purchase_date"); dateVal != "" {
		date = sql.NullString{String: dateVal, Valid: true}
	}

	var warranty sql.NullInt64
	if warrVal := r.FormValue("warranty_months"); warrVal != "" {
		w, _ := strconv.ParseInt(warrVal, 10, 64)
		warranty = sql.NullInt64{Int64: w, Valid: true}
	}

	// Parse tags checkboxes
	var tagIDs []int64
	for _, idStr := range r.MultipartForm.Value["tag_ids"] {
		id, _ := strconv.ParseInt(idStr, 10, 64)
		tagIDs = append(tagIDs, id)
	}

	// Resolve the room tag, prepend it, and deduplicate
	tagIDs = s.resolveRoomTag(locID.Int64, tagIDs)

	// Handle secure file uploads (photo and receipt)
	imagePath, _ := s.saveUploadedFile(r, "image", true)
	receiptPath, _ := s.saveUploadedFile(r, "receipt", false)

	// Format custom fields input to SQLite JSON string
	customFieldsJSON := parseCustomFields(r.FormValue("custom_fields"))

	item := &db.Item{
		Name:           name,
		Description:    desc,
		Quantity:       qty,
		ModelNumber:    model,
		SerialNumber:   serial,
		Status:         status,
		LocationID:     locID,
		PurchasePrice:  price,
		PurchaseDate:   date,
		Birthday:       birthdayFromForm(r),
		WarrantyMonths: warranty,
		Supplier:       supplier,
		CustomFields:   customFieldsJSON,
		ImagePath:      imagePath,
		ReceiptPath:    receiptPath,
		PublicNote:     cleanText(r.FormValue("public_note"), 300),
	}

	// Insert item into database
	createdItem, err := s.db.CreateItem(uid, item, tagIDs)
	if errors.Is(err, sql.ErrNoRows) {
		// A location or tag that is not this user's (or does not exist).
		s.render404(w, r)
		return
	}
	if err != nil {
		log.Printf("Error creating item: %v", err)
		http.Error(w, "Failed to create item", http.StatusInternalServerError)
		return
	}

	// AUTOMATICALLY GENERATE & SYNC A SHORT LINK
	s.syncItemShortlink(uid, createdItem.ID, locID.Int64)

	s.flash(w, flashSuccess, "toast.item.created")
	http.Redirect(w, r, "/admin/items", http.StatusSeeOther)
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

	locations, _ := s.db.ListLocations(uid(r), false)
	tags, _ := s.db.ListTags(uid(r), false)

	// Translate custom JSON string back to raw lines for edit comfort
	customFieldsRaw := formatCustomFields(item.CustomFields)

	data := PageData{
		CSRFToken:       s.csrfToken(w, r),
		ActiveNav:       "assets",
		Locations:       locations,
		Tags:            tags,
		EditingItem:     item,
		CustomFieldsRaw: customFieldsRaw,
		FormMode:        true,
	}
	s.render(w, r, "items.html", data)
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
		http.Error(w, "Upload size exceeded", http.StatusBadRequest)
		return
	}

	name := r.FormValue("name")
	qty, _ := strconv.Atoi(r.FormValue("quantity"))
	desc := r.FormValue("description")
	model := r.FormValue("model_number")
	serial := r.FormValue("serial_number")
	status := r.FormValue("status")
	supplier := r.FormValue("supplier")

	var locID sql.NullInt64
	if locVal := r.FormValue("location_id"); locVal != "" {
		lid, _ := strconv.ParseInt(locVal, 10, 64)
		locID = sql.NullInt64{Int64: lid, Valid: true}
	} else {
		locID = sql.NullInt64{Int64: s.db.DefaultLocationID(uid), Valid: true}
	}

	var price sql.NullFloat64
	if priceVal := r.FormValue("purchase_price"); priceVal != "" {
		p, _ := strconv.ParseFloat(priceVal, 64)
		price = sql.NullFloat64{Float64: p, Valid: true}
	}

	var date sql.NullString
	if dateVal := r.FormValue("purchase_date"); dateVal != "" {
		date = sql.NullString{String: dateVal, Valid: true}
	}

	var warranty sql.NullInt64
	if warrVal := r.FormValue("warranty_months"); warrVal != "" {
		w, _ := strconv.ParseInt(warrVal, 10, 64)
		warranty = sql.NullInt64{Int64: w, Valid: true}
	}

	// Parse tags checkboxes
	var tagIDs []int64
	for _, idStr := range r.MultipartForm.Value["tag_ids"] {
		tid, _ := strconv.ParseInt(idStr, 10, 64)
		tagIDs = append(tagIDs, tid)
	}

	// Resolve the room tag, prepend it, and deduplicate
	tagIDs = s.resolveRoomTag(locID.Int64, tagIDs)

	// Securely upload new files and purge old replaced files
	newImage, hasNewImg := s.saveUploadedFile(r, "image", true)
	if hasNewImg && item.ImagePath != "" {
		_ = os.Remove(filepath.Join(s.cfg.Upload.Dir, item.ImagePath))
	}
	if hasNewImg {
		item.ImagePath = newImage
	}

	newReceipt, hasNewRec := s.saveUploadedFile(r, "receipt", false)
	if hasNewRec && item.ReceiptPath != "" {
		_ = os.Remove(filepath.Join(s.cfg.Upload.Dir, item.ReceiptPath))
	}
	if hasNewRec {
		item.ReceiptPath = newReceipt
	}

	customFieldsJSON := parseCustomFields(r.FormValue("custom_fields"))

	// Update record
	item.Name = name
	item.Description = desc
	item.Quantity = qty
	item.ModelNumber = model
	item.SerialNumber = serial
	item.Status = status
	item.LocationID = locID
	item.PurchasePrice = price
	item.PurchaseDate = date
	item.Birthday = birthdayFromForm(r)
	item.WarrantyMonths = warranty
	item.Supplier = supplier
	item.CustomFields = customFieldsJSON
	item.PublicNote = cleanText(r.FormValue("public_note"), 300)

	err = s.db.UpdateItem(uid, item, tagIDs)
	if errors.Is(err, sql.ErrNoRows) {
		s.render404(w, r)
		return
	}
	if err != nil {
		http.Error(w, "Failed to update item", http.StatusInternalServerError)
		return
	}

	s.syncItemShortlink(uid, item.ID, item.LocationID.Int64)

	var locSlug string
	if item.LocationID.Valid {
		loc, err := s.db.GetLocation(uid, item.LocationID.Int64)
		if err == nil {
			locSlug = loc.Slug
		}
	}
	if locSlug == "" {
		locSlug = "default-room"
	}
	var itemSlug string
	link, err := s.db.GetLinkByItemID(uid, item.ID)
	if err == nil {
		itemSlug = link.Slug
	} else {
		itemSlug = fmt.Sprintf("%d", item.ID)
	}

	s.flash(w, flashSuccess, "toast.item.saved")
	http.Redirect(w, r, fmt.Sprintf("/%s/%s", locSlug, itemSlug), http.StatusSeeOther)
}

func (s *Server) handleItemRemove(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	_ = s.db.SoftRemoveItem(uid(r), id)
	s.flash(w, flashSuccess, "toast.item.removed")
	http.Redirect(w, r, "/admin/items", http.StatusSeeOther)
}

func (s *Server) handleItemArchive(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	_ = s.db.ArchiveItem(uid(r), id)
	s.flash(w, flashSuccess, "toast.item.archived")
	http.Redirect(w, r, "/admin/items", http.StatusSeeOther)
}

func (s *Server) handleItemRestore(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	_ = s.db.RestoreItem(uid(r), id)
	s.flash(w, flashSuccess, "toast.item.restored")
	http.Redirect(w, r, "/admin/items?show_removed=1", http.StatusSeeOther)
}

func (s *Server) handleItemPermanentDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	// Load item details first to delete uploaded file media from disk. An
	// item that is not this user's is "not found": nothing is touched.
	item, err := s.db.GetItem(uid(r), id)
	if err == nil {
		if item.ImagePath != "" {
			_ = os.Remove(filepath.Join(s.cfg.Upload.Dir, item.ImagePath))
		}
		if item.ReceiptPath != "" {
			_ = os.Remove(filepath.Join(s.cfg.Upload.Dir, item.ReceiptPath))
		}
	}

	if err == nil {
		s.dropExternalShortLink(uid(r), id)
		_ = s.db.DeleteItem(uid(r), id)
	}
	s.flash(w, flashSuccess, "toast.item.deleted")
	http.Redirect(w, r, "/admin/items?show_removed=1", http.StatusSeeOther)
}

// ==========================================
// 4. LOCATIONS MANAGEMENT HANDLERS
// ==========================================

func (s *Server) handleAdminLocations(w http.ResponseWriter, r *http.Request) {
	csrf := s.csrfToken(w, r)
	showRemoved := r.URL.Query().Get("show_removed") == "1"
	locations, _ := s.db.ListLocations(uid(r), showRemoved)

	var editLoc *db.Location
	if editIDStr := r.URL.Query().Get("edit"); editIDStr != "" {
		id, err := strconv.ParseInt(editIDStr, 10, 64)
		if err == nil {
			editLoc, _ = s.db.GetLocation(uid(r), id)
		}
	}

	data := PageData{
		CSRFToken:       csrf,
		ActiveNav:       "locations",
		Locations:       locations,
		LocationTree:    buildLocationTree(locations),
		EditingLocation: editLoc,
		ShowRemoved:     showRemoved,
	}
	s.render(w, r, "locations.html", data)
}

func (s *Server) handleLocationCreate(w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("name")
	desc := r.FormValue("description")

	var parentID sql.NullInt64
	if parentVal := r.FormValue("parent_id"); parentVal != "" {
		id, _ := strconv.ParseInt(parentVal, 10, 64)
		parentID = sql.NullInt64{Int64: id, Valid: true}
	}

	loc, err := s.db.CreateLocation(uid(r), name, desc, parentID, "")
	if errors.Is(err, sql.ErrNoRows) {
		// The parent is not this user's (or does not exist).
		s.render404(w, r)
		return
	}
	if err != nil {
		http.Error(w, "Failed to create location", http.StatusInternalServerError)
		return
	}

	if rows, cols := parseGridSize(r); rows > 0 && cols > 0 {
		_ = s.db.SetLocationGrid(uid(r), loc.ID, rows, cols)
	}

	s.flash(w, flashSuccess, "toast.location.created")
	http.Redirect(w, r, "/admin/locations", http.StatusSeeOther)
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

	name := r.FormValue("name")
	desc := r.FormValue("description")

	var parentID sql.NullInt64
	if parentVal := r.FormValue("parent_id"); parentVal != "" {
		pid, _ := strconv.ParseInt(parentVal, 10, 64)
		parentID = sql.NullInt64{Int64: pid, Valid: true}
	}

	if _, err := s.db.GetLocation(uid(r), id); err != nil {
		s.render404(w, r)
		return
	}
	if parentID.Valid && s.isDescendantOf(uid(r), id, parentID.Int64) {
		s.flash(w, flashDanger, "toast.location.cycle")
		http.Redirect(w, r, "/admin/locations", http.StatusSeeOther)
		return
	}
	if err := s.db.UpdateLocation(uid(r), id, name, desc, parentID, ""); errors.Is(err, sql.ErrNoRows) {
		s.render404(w, r)
		return
	}

	rows, cols := parseGridSize(r)
	if err := s.db.SetLocationGrid(uid(r), id, rows, cols); err != nil {
		key, args := gridErrorToast(err)
		s.flash(w, flashDanger, key, args...)
		http.Redirect(w, r, "/admin/locations", http.StatusSeeOther)
		return
	}

	s.flash(w, flashSuccess, "toast.location.saved")
	http.Redirect(w, r, "/admin/locations", http.StatusSeeOther)
}

func (s *Server) handleLocationRemove(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	_ = s.db.SoftRemoveLocation(uid(r), id)
	s.flash(w, flashSuccess, "toast.location.removed")
	http.Redirect(w, r, "/admin/locations", http.StatusSeeOther)
}

func (s *Server) handleLocationArchive(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	_ = s.db.ArchiveLocation(uid(r), id)
	s.flash(w, flashSuccess, "toast.location.archived")
	http.Redirect(w, r, "/admin/locations", http.StatusSeeOther)
}

func (s *Server) handleLocationRestore(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	_ = s.db.RestoreLocation(uid(r), id)
	s.flash(w, flashSuccess, "toast.location.restored")
	http.Redirect(w, r, "/admin/locations?show_removed=1", http.StatusSeeOther)
}

func (s *Server) handleLocationPermanentDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	_ = s.db.DeleteLocation(uid(r), id)
	s.flash(w, flashSuccess, "toast.location.deleted")
	http.Redirect(w, r, "/admin/locations?show_removed=1", http.StatusSeeOther)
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
		http.Error(w, "Invalid array_id", http.StatusBadRequest)
		return
	}
	row, err1 := strconv.ParseInt(r.FormValue("row"), 10, 64)
	col, err2 := strconv.ParseInt(r.FormValue("col"), 10, 64)
	if err1 != nil || err2 != nil {
		http.Error(w, "Invalid drawer position", http.StatusBadRequest)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = fmt.Sprintf("Drawer %c%d", 'A'+rune(row), col+1)
	}
	color := r.FormValue("color")

	if _, err := s.db.CreateDrawer(uid(r), arrayID, row, col, name, color); errors.Is(err, sql.ErrNoRows) {
		s.render404(w, r)
		return
	} else if err != nil {
		s.flash(w, flashDanger, drawerErrorToast(err))
		http.Redirect(w, r, "/admin/locations", http.StatusSeeOther)
		return
	}

	s.redirectToArray(w, r, arrayID, "toast.drawer.created")
}

func (s *Server) handleDrawerEdit(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	drawer, err := s.db.GetLocation(uid(r), id)
	if err != nil {
		s.render404(w, r)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = drawer.Name
	}
	color := r.FormValue("color")

	parentID := drawer.ParentID
	if parentVal := r.FormValue("parent_id"); parentVal != "" {
		pid, perr := strconv.ParseInt(parentVal, 10, 64)
		if perr == nil && pid != id {
			parentID = sql.NullInt64{Int64: pid, Valid: true}
		}
	}

	if parentID.Valid && parentID != drawer.ParentID && s.isDescendantOf(uid(r), id, parentID.Int64) {
		http.Error(w, "Cycle detected: cannot move a location inside its own sub-folder", http.StatusBadRequest)
		return
	}
	if err := s.db.UpdateDrawer(uid(r), id, name, color, parentID); errors.Is(err, sql.ErrNoRows) {
		s.render404(w, r)
		return
	} else if err != nil {
		http.Error(w, "Failed to update drawer: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Return to the array the drawer lived in before any reparenting
	if drawer.ParentID.Valid {
		s.redirectToArray(w, r, drawer.ParentID.Int64, "toast.drawer.saved")
		return
	}
	s.flash(w, flashSuccess, "toast.drawer.saved")
	http.Redirect(w, r, "/admin/locations", http.StatusSeeOther)
}

func (s *Server) handleDrawerRemove(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	drawer, err := s.db.GetLocation(uid(r), id)
	if err != nil {
		s.render404(w, r)
		return
	}

	_ = s.db.SoftRemoveLocation(uid(r), id)

	if drawer.ParentID.Valid {
		s.redirectToArray(w, r, drawer.ParentID.Int64, "toast.drawer.removed")
		return
	}
	s.flash(w, flashSuccess, "toast.drawer.removed")
	http.Redirect(w, r, "/admin/locations", http.StatusSeeOther)
}

func (s *Server) handleDrawerMove(w http.ResponseWriter, r *http.Request) {
	drawerID, err := strconv.ParseInt(r.FormValue("drawer_id"), 10, 64)
	row, err1 := strconv.ParseInt(r.FormValue("row"), 10, 64)
	col, err2 := strconv.ParseInt(r.FormValue("col"), 10, 64)
	if err != nil || err1 != nil || err2 != nil {
		http.Error(w, "Invalid drawer_id or position", http.StatusBadRequest)
		return
	}

	if err := s.db.MoveDrawer(uid(r), drawerID, row, col); err != nil {
		http.Error(w, "Failed to move drawer: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"status":"success","message":"Drawer moved successfully"}`))
}

// ==========================================
// 5. TAGS MANAGEMENT HANDLERS
// ==========================================

func (s *Server) handleAdminTags(w http.ResponseWriter, r *http.Request) {
	csrf := s.csrfToken(w, r)
	showRemoved := r.URL.Query().Get("show_removed") == "1"
	tags, _ := s.db.ListTags(uid(r), showRemoved)

	var editTag *db.Tag
	if editIDStr := r.URL.Query().Get("edit"); editIDStr != "" {
		id, err := strconv.ParseInt(editIDStr, 10, 64)
		if err == nil {
			editTag, _ = s.db.GetTag(uid(r), id)
		}
	}

	data := PageData{
		CSRFToken:   csrf,
		ActiveNav:   "tags",
		Tags:        tags,
		EditingTag:  editTag,
		ShowRemoved: showRemoved,
	}
	s.render(w, r, "tags.html", data)
}

func (s *Server) handleTagCreate(w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("name")
	color := r.FormValue("color")
	desc := r.FormValue("description")

	_, err := s.db.CreateTag(uid(r), name, color, desc)
	if err != nil {
		http.Error(w, "Failed to create tag", http.StatusInternalServerError)
		return
	}

	s.flash(w, flashSuccess, "toast.tag.created")
	http.Redirect(w, r, "/admin/tags", http.StatusSeeOther)
}

func (s *Server) handleTagEdit(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	name := r.FormValue("name")
	color := r.FormValue("color")
	desc := r.FormValue("description")

	_ = s.db.UpdateTag(uid(r), id, name, color, desc)
	s.flash(w, flashSuccess, "toast.tag.saved")
	http.Redirect(w, r, "/admin/tags", http.StatusSeeOther)
}

func (s *Server) handleTagRemove(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	_ = s.db.SoftRemoveTag(uid(r), id)
	s.flash(w, flashSuccess, "toast.tag.removed")
	http.Redirect(w, r, "/admin/tags", http.StatusSeeOther)
}

func (s *Server) handleTagArchive(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	_ = s.db.ArchiveTag(uid(r), id)
	s.flash(w, flashSuccess, "toast.tag.archived")
	http.Redirect(w, r, "/admin/tags", http.StatusSeeOther)
}

func (s *Server) handleTagRestore(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	_ = s.db.RestoreTag(uid(r), id)
	s.flash(w, flashSuccess, "toast.tag.restored")
	http.Redirect(w, r, "/admin/tags?show_removed=1", http.StatusSeeOther)
}

func (s *Server) handleTagPermanentDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}

	_ = s.db.DeleteTag(uid(r), id)
	s.flash(w, flashSuccess, "toast.tag.deleted")
	http.Redirect(w, r, "/admin/tags?show_removed=1", http.StatusSeeOther)
}

// ==========================================
// 6. SHORTENER / LINK REDIRECT HANDLERS
// ==========================================

func (s *Server) handleAdminShortener(w http.ResponseWriter, r *http.Request) {
	csrf := s.csrfToken(w, r)
	showRemoved := r.URL.Query().Get("show_removed") == "1"
	links, _ := s.db.ListLinks(uid(r), showRemoved)

	var editLink *db.Link
	if editIDStr := r.URL.Query().Get("edit"); editIDStr != "" {
		id, err := strconv.ParseInt(editIDStr, 10, 64)
		if err == nil {
			editLink, _ = s.db.GetLink(uid(r), id)
		}
	}

	data := PageData{
		CSRFToken:   csrf,
		ActiveNav:   "shortener",
		Links:       links,
		EditingLink: editLink,
		SlugLength:  s.cfg.Slugs.Length,
		ShowRemoved: showRemoved,
	}
	s.render(w, r, "shortener.html", data)
}

func (s *Server) handleLinkCreate(w http.ResponseWriter, r *http.Request) {
	slugVal := strings.TrimSpace(r.FormValue("slug"))
	urlVal := strings.TrimSpace(r.FormValue("url"))

	if urlVal == "" {
		s.flash(w, flashDanger, "toast.link.url_required")
		http.Redirect(w, r, "/admin/shortener", http.StatusSeeOther)
		return
	}

	if !isValidRedirectURL(urlVal) {
		s.flash(w, flashDanger, "toast.link.url_invalid")
		http.Redirect(w, r, "/admin/shortener", http.StatusSeeOther)
		return
	}

	// Auto generate slug if left blank
	if slugVal == "" {
		for i := 0; i < 10; i++ {
			temp := slug.Generate(s.cfg.Slugs.Length)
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
		http.Redirect(w, r, "/admin/shortener", http.StatusSeeOther)
		return
	}

	// Validate duplicate slug
	exists, _ := s.db.SlugExists(slugVal)
	if exists {
		s.flash(w, flashDanger, "toast.link.slug_exists")
		http.Redirect(w, r, "/admin/shortener", http.StatusSeeOther)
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

	slugVal := strings.TrimSpace(r.FormValue("slug"))
	urlVal := strings.TrimSpace(r.FormValue("url"))

	// Validate slug
	if err := slug.Validate(slugVal); err != nil {
		s.flash(w, flashDanger, slugErrorToast(err))
		http.Redirect(w, r, "/admin/shortener", http.StatusSeeOther)
		return
	}

	if !isValidRedirectURL(urlVal) {
		s.flash(w, flashDanger, "toast.link.url_invalid")
		http.Redirect(w, r, "/admin/shortener", http.StatusSeeOther)
		return
	}

	// Check if this slug is taken by ANOTHER link ID (of any user: slugs
	// are public URLs, one namespace for everyone)
	if taken, _ := s.db.SlugTakenByOther(slugVal, id); taken {
		s.flash(w, flashDanger, "toast.link.slug_exists")
		http.Redirect(w, r, "/admin/shortener", http.StatusSeeOther)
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

	_ = s.db.RestoreLink(uid(r), id)
	s.flash(w, flashSuccess, "toast.link.restored")
	http.Redirect(w, r, "/admin/shortener?show_removed=1", http.StatusSeeOther)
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

	s.cfg.Slugs.Length = length

	s.flash(w, flashSuccess, "toast.link.length_set", strconv.Itoa(length))
	http.Redirect(w, r, "/admin/shortener", http.StatusSeeOther)
}

// ==========================================
// 7. LABELS & PRINT ENGINE HANDLER
// ==========================================

func (s *Server) handlePrintLabels(w http.ResponseWriter, r *http.Request) {
	csrf := s.csrfToken(w, r)
	items, err := s.db.ListItems(uid(r), false)
	if err != nil {
		http.Error(w, "Failed to load labels", http.StatusInternalServerError)
		return
	}

	data := PageData{
		CSRFToken: csrf,
		ActiveNav: "print",
		Items:     items,
	}
	s.render(w, r, "print_labels.html", data)
}

// ==========================================
// 8. SECURITY PRIVATE MEDIA UPLOAD HELPERS
// ==========================================

func (s *Server) saveUploadedFile(r *http.Request, fieldName string, isImage bool) (string, bool) {
	file, _, err := r.FormFile(fieldName)
	if err != nil {
		return "", false // No file uploaded or empty
	}
	defer file.Close()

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
			return "", false
		}
	} else {
		switch mimeType {
		case "image/jpeg", "image/png", "image/webp", "application/pdf":
			// Allow
		default:
			log.Printf("Rejected receipt document. Invalid MIME type: %s", mimeType)
			return "", false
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
		return "", false
	}
	defer outFile.Close()

	_, err = io.Copy(outFile, file)
	if err != nil {
		log.Printf("Error writing file contents: %v", err)
		return "", false
	}

	return uniqueFilename, true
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
	for k, v := range m {
		sb.WriteString(fmt.Sprintf("%s: %s\n", k, v))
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
	// guest here, and sees what a guest may see.
	isAuth := s.viewerOwns(r, loc.UserID)
	owner := loc.UserID
	if !isAuth && (loc.LifecycleState == "removed" || !s.cfg.Server.PublicLocations) {
		s.render404(w, r)
		return
	}

	var childLocs []db.Location
	var items []db.Item
	var breadcrumbs []db.Location
	var showRemoved bool
	var allLocations []db.Location

	var drawerGrid [][]DrawerCell

	if isAuth {
		showRemoved = r.URL.Query().Get("show_removed") == "1"

		childLocs, err = s.db.ListChildLocations(owner, loc.ID, showRemoved)
		if err != nil {
			childLocs = []db.Location{}
		}

		// Container array: build the drawer grid and keep drawers out of the folder list
		if loc.GridRows > 0 && loc.GridCols > 0 {
			drawers, derr := s.db.ListDrawers(owner, loc.ID)
			if derr != nil {
				drawers = []db.Drawer{}
			}
			byCell := make(map[[2]int64]*db.Drawer, len(drawers))
			for i := range drawers {
				byCell[[2]int64{drawers[i].Row, drawers[i].Col}] = &drawers[i]
			}
			drawerGrid = make([][]DrawerCell, loc.GridRows)
			for row := int64(0); row < loc.GridRows; row++ {
				cells := make([]DrawerCell, loc.GridCols)
				for col := int64(0); col < loc.GridCols; col++ {
					cells[col] = DrawerCell{Row: row, Col: col, Drawer: byCell[[2]int64{row, col}]}
				}
				drawerGrid[row] = cells
			}

			filtered := childLocs[:0]
			for _, c := range childLocs {
				if !c.GridRow.Valid {
					filtered = append(filtered, c)
				}
			}
			childLocs = filtered
		}

		items, err = s.db.ListItemsByLocation(owner, loc.ID, showRemoved)
		if err != nil {
			items = []db.Item{}
		}

		// Build breadcrumbs recursively to the root (parentID = null)
		current := loc
		for {
			breadcrumbs = append([]db.Location{*current}, breadcrumbs...)
			if !current.ParentID.Valid {
				break
			}
			parent, err := s.db.GetLocation(owner, current.ParentID.Int64)
			if err != nil {
				break
			}
			current = parent
		}

		allLocations, _ = s.db.ListLocations(owner, false)
	} else {
		// Guest user: return empty lists, hide folder structures and breadcrumbs
		childLocs = []db.Location{}
		items = []db.Item{}
		breadcrumbs = []db.Location{}
		allLocations = []db.Location{}
		showRemoved = false
	}

	data := PageData{
		CSRFToken:       s.csrfToken(w, r),
		ActiveNav:       "locations",
		CurrentLocation: loc,
		ChildLocations:  childLocs,
		Items:           items,
		Breadcrumbs:     breadcrumbs,
		Locations:       allLocations,
		ShowRemoved:     showRemoved,
		DrawerGrid:      drawerGrid,
		GuestView:       !isAuth,
	}

	s.render(w, r, "location_folder.html", data)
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
		http.Redirect(w, r, fmt.Sprintf("/%s/%s", correctLocationSlug, itemSlug), http.StatusMovedPermanently)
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

	err := s.db.MoveItemLocation(uid(r), itemID, locID)
	if err != nil {
		http.Error(w, "Failed to move item: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.syncItemShortlink(uid(r), itemID, locID)

	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"status":"success","message":"Item moved successfully"}`))
}

func (s *Server) handleLocationMove(w http.ResponseWriter, r *http.Request) {
	locIDStr := r.FormValue("location_id")
	parentIDStr := r.FormValue("parent_id")

	locID, err1 := strconv.ParseInt(locIDStr, 10, 64)
	parentID, err2 := strconv.ParseInt(parentIDStr, 10, 64)
	if err1 != nil {
		http.Error(w, "Invalid location_id", http.StatusBadRequest)
		return
	}

	if err2 != nil {
		parentID = 0
	}

	if locID == parentID {
		http.Error(w, "A location cannot be a parent of itself", http.StatusBadRequest)
		return
	}

	if parentID > 0 {
		if s.isDescendantOf(uid(r), locID, parentID) {
			http.Error(w, "Cycle detected: cannot move a location inside its own sub-folder", http.StatusBadRequest)
			return
		}
	}

	err := s.db.MoveLocationParent(uid(r), locID, parentID)
	if err != nil {
		http.Error(w, "Failed to move location: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"status":"success","message":"Location moved successfully"}`))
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
