package server

import (
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"Solis/internal/db"
)

// The item page as its owner sees it (/<location-slug>/<item-slug>), and the
// status change it posts. Spec: item.md; the guest view of the same URL is
// renderItemGuest in found.go.

// itemView is the owner page's own view model (PageData.View).
type itemView struct {
	URL          string        // the item's canonical page, /<location-slug>/<item-slug>
	Path         []itemCrumb   // the location path, root first; empty when unassigned
	LocationID   int64         // 0 when unassigned
	LocationGone bool          // its location is removed (the item keeps pointing at it)
	Ref          string        // the short slug as printed on the label, upper case
	Removed      bool          // lifecycle states
	Archived     bool          //
	Statuses     []itemStatus  // the status menu
	ShowQty      bool          // quantity is not 1
	Created      string        // YYYY-MM-DD
	Updated      string        //
	Fields       []itemField   // custom fields, sorted by key
	Warranty     *itemWarranty // nil without a warranty
	Purchase     bool          // any purchase fact to show
	Price        string        // formatted, "" when none
	Receipt      itemReceipt   //
	ShortURL     string        // what the label's QR code encodes ("" without a link)
	ShortText    string        // the same without its scheme, for reading
	Clicks       int           // /s/ opens
	QRPath       string        // /admin/qr/<slug>
	LabelNote    string        // the note the printer would print
	LabelFile    string        // download name of the label picture
	QRFile       string        // download name of the bare QR code
	Contact      string        // the finder page's contact line
	Public       bool          // item pages are open to guests (public_items)
	LostHint     bool          // marked lost and no note for finders
	Reports      []itemReport  // newest first, at most itemReportsShown
	ReportCount  int           // all of this item's reports
	OpenReports  int           // reports not marked handled yet
	FoundAlert   *itemReport   // the newest open report; nil when every report is handled
	PhotoW       int           // the photo's size in pixels, so the page keeps its place
	PhotoH       int           // while it loads; 0 when unknown
	BirthdayHint string        // the purchase date, a hint for logging the birthday
	Printed      labelPrinted  // when the label was last sent to the label printer (labels_page.go)
}

// itemCrumb is one location on the item's path.
type itemCrumb struct {
	Name string
	Href string
	Cell string // a drawer's cell in its container array, e.g. "B2"
}

// itemStatus is one entry of the status menu.
type itemStatus struct {
	Value   string
	Class   string
	Current bool
}

// itemField is one custom field, with a readable label.
type itemField struct {
	Key   string
	Label string
	Value string
	Mono  bool
}

// itemWarranty is the warranty as of today. State: active, soon, ended or
// nodate (months known, purchase date not).
type itemWarranty struct {
	Months   int
	End      string
	State    string
	DaysLeft int
}

type itemReceipt struct {
	Path  string // under /uploads/
	PDF   bool
	Image bool
}

// itemReport is one found report as the item page lists it.
type itemReport struct {
	ID      int64
	When    string // 2026-11-21 22:02 UTC
	ISO     string // for <time datetime>
	Place   string // coarse place from the IP address
	MapURL  string // GPS when shared, else the IP's place; "" when neither
	GPS     bool
	Phone   string
	Email   string
	Message string
	Handled bool
}

const itemReportsShown = 5

// renderItemOwner renders an item's page for its owner, at the item's
// canonical URL /<location-slug>/<item-slug> (handlePublicItemView has
// checked that the signed-in user owns it).
func (s *Server) renderItemOwner(w http.ResponseWriter, r *http.Request, item *db.Item, slug string) {
	if wantsGuestPreview(r) {
		// "View as finder": the finder's page, which renderItemGuest marks as
		// the owner's preview (its buttons send nothing).
		s.renderItemGuest(w, r, item, slug)
		return
	}

	owner := item.UserID
	locations, _ := s.db.ListLocations(owner, true)

	v := &itemView{
		URL:       itemPagePath(item, slug),
		Ref:       strings.ToUpper(slug),
		Removed:   item.LifecycleState == "removed",
		Archived:  item.LifecycleState == "archived",
		ShowQty:   item.Quantity != 1,
		Created:   isoDate(item.CreatedAt),
		Updated:   isoDate(item.UpdatedAt),
		Fields:    customFields(item.CustomFields),
		Warranty:  warrantyOf(item, time.Now()),
		Price:     priceText(item.PurchasePrice),
		Contact:   strings.TrimSpace(s.foundContact(owner)),
		Public:    s.cfg.Server.PublicItems,
		QRFile:    slug + "-qr.png",
		LabelFile: slug + "-label.png",
		Printed:   labelPrintedOf(item.LabelPrintedAt),
	}
	if item.LocationID.Valid {
		v.LocationID = item.LocationID.Int64
		v.Path = locationPath(locations, item.LocationID.Int64)
		for _, l := range locations {
			if l.ID == item.LocationID.Int64 {
				v.LocationGone = l.LifecycleState == "removed"
			}
		}
	}
	if item.ImagePath != "" {
		v.PhotoW, v.PhotoH = imageSize(filepath.Join(s.cfg.Upload.Dir, filepath.Base(item.ImagePath)))
	}
	for _, st := range itemStatuses {
		v.Statuses = append(v.Statuses, itemStatus{Value: st, Class: statusClass(st), Current: st == item.Status})
	}
	if item.ReceiptPath != "" {
		pdf := strings.HasSuffix(strings.ToLower(item.ReceiptPath), ".pdf")
		v.Receipt = itemReceipt{Path: item.ReceiptPath, PDF: pdf, Image: !pdf}
	}
	v.Purchase = v.Price != "" || item.PurchaseDate.Valid || item.Supplier != "" || v.Warranty != nil || item.ReceiptPath != ""
	if !item.Birthday.Valid && item.PurchaseDate.Valid {
		v.BirthdayHint = item.PurchaseDate.String
	}
	v.LostHint = item.Status == "Lost" && strings.TrimSpace(item.PublicNote) == "" && !v.Removed

	// The item's link: the QR code and the short address it carries. Never
	// ask Glimmer from here (qrTarget may wait seconds): the cached short
	// link, else this server's own /s/ address.
	if link, err := s.db.GetLinkByItemID(owner, item.ID); err == nil {
		v.Clicks = int(link.Clicks)
		v.QRPath = "/admin/qr/" + link.Slug
		v.ShortURL = s.builtinShortURL(link.Slug)
		if known, err := s.db.GetItemShortURL(owner, item.ID); err == nil && known.TargetURL == v.ShortURL && known.ShortURL != "" {
			v.ShortURL = known.ShortURL
		}
		v.ShortText = strings.TrimPrefix(strings.TrimPrefix(v.ShortURL, "https://"), "http://")
	}

	// The note the printer would print: the first target's note_from.
	if len(s.labels) > 0 {
		v.LabelNote = defaultLabelNote(item, s.labels[0].NoteFrom)
	} else {
		v.LabelNote = oneLine(item.PublicNote)
	}

	// Found reports for this item (the user's list is short: filter it).
	if reports, err := s.db.ListFoundReports(owner, 1000); err == nil {
		var mine []db.FoundReport
		for _, rep := range reports {
			if rep.ItemID.Valid && rep.ItemID.Int64 == item.ID {
				mine = append(mine, rep)
			}
		}
		v.ReportCount = len(mine)
		for i, rep := range mine {
			if i == itemReportsShown {
				break
			}
			v.Reports = append(v.Reports, reportRow(rep))
		}
		// The alert under the head: reports nobody has marked handled yet (the
		// same "open" the sidebar counts), newest first.
		for _, rep := range mine {
			if rep.Handled() {
				continue
			}
			if v.OpenReports == 0 && !v.Removed {
				open := reportRow(rep)
				v.FoundAlert = &open
			}
			v.OpenReports++
		}
	}

	s.render(w, r, "item_view.html", PageData{
		CSRFToken: s.csrfToken(w, r),
		ActiveNav: "assets",
		Item:      item,
		View:      v,
	})
}

// itemPagePath is an item's canonical page: its location's slug (or the
// default room's) and its link slug.
func itemPagePath(item *db.Item, slug string) string {
	loc := "default-room"
	if item.LocationSlug.Valid && item.LocationSlug.String != "" {
		loc = item.LocationSlug.String
	}
	return "/" + loc + "/" + slug
}

// itemURLFor is the canonical page of one of the user's items, read fresh
// (after a move its location slug differs).
func (s *Server) itemURLFor(uid, itemID int64) string {
	item, err := s.db.GetItem(uid, itemID)
	if err != nil {
		return "/admin/items"
	}
	link, err := s.db.GetLinkByItemID(uid, item.ID)
	if err != nil {
		return "/admin?view=" + strconv.FormatInt(item.ID, 10)
	}
	return itemPagePath(item, link.Slug)
}

// locationPath walks from a location up to its root through the user's
// locations (removed ones included, so a path never breaks off).
func locationPath(locations []db.Location, id int64) []itemCrumb {
	byID := make(map[int64]db.Location, len(locations))
	for _, l := range locations {
		byID[l.ID] = l
	}
	var path []itemCrumb
	for depth := 0; depth < 64; depth++ {
		l, ok := byID[id]
		if !ok {
			break
		}
		c := itemCrumb{Name: l.Name, Href: "/" + l.Slug}
		if l.GridRow.Valid && l.GridCol.Valid {
			c.Cell = cellName(l.GridRow.Int64, l.GridCol.Int64)
		}
		path = append([]itemCrumb{c}, path...)
		if !l.ParentID.Valid {
			break
		}
		id = l.ParentID.Int64
	}
	return path
}

// locationPathText is a location's path as words, "Living Room Cabinet / Box".
func (s *Server) locationPathText(uid, locID int64) string {
	locations, err := s.db.ListLocations(uid, true)
	if err != nil {
		return ""
	}
	var names []string
	for _, c := range locationPath(locations, locID) {
		names = append(names, c.Name)
	}
	return strings.Join(names, " / ")
}

// cellName names a container array's cell (0-based row and column): the row
// as a letter, the column as a number from 1, e.g. B2.
func cellName(row, col int64) string {
	letters := ""
	for n := row; n >= 0; n = n/26 - 1 {
		letters = string(rune('A'+n%26)) + letters
	}
	return fmt.Sprintf("%s%d", letters, col+1)
}

func isoDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(time.Local).Format("2006-01-02")
}

// priceText is a price with thousands separators: $2,272.00.
func priceText(p sql.NullFloat64) string {
	if !p.Valid {
		return ""
	}
	s := strconv.FormatFloat(p.Float64, 'f', 2, 64)
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	whole, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return sign + "$" + b.String() + "." + frac
}

// warrantyOf works out where an item's warranty stands on the day of now
// (the server's local date). nil when the item has no warranty.
func warrantyOf(item *db.Item, now time.Time) *itemWarranty {
	if !item.WarrantyMonths.Valid || item.WarrantyMonths.Int64 <= 0 {
		return nil
	}
	w := &itemWarranty{Months: int(item.WarrantyMonths.Int64), State: "nodate"}
	if !item.PurchaseDate.Valid {
		return w
	}
	bought, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(item.PurchaseDate.String), time.Local)
	if err != nil {
		return w
	}
	end := bought.AddDate(0, w.Months, 0)
	now = now.In(time.Local)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	w.End = end.Format("2006-01-02")
	days := int(end.Sub(today).Hours()/24 + 0.5)
	switch {
	case days < 0:
		w.State = "ended"
	case days <= 30:
		w.State = "soon"
		w.DaysLeft = days
	default:
		w.State = "active"
	}
	return w
}

// customFields lists an item's custom fields in key order, each with a
// readable label ("converted_purchase_price" → "Converted purchase price").
func customFields(raw string) []itemField {
	var m map[string]string
	if err := json.Unmarshal([]byte(raw), &m); err != nil || len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]itemField, 0, len(keys))
	for _, k := range keys {
		out = append(out, itemField{Key: k, Label: fieldLabel(k), Value: m[k], Mono: looksLikeID(m[k])})
	}
	return out
}

func fieldLabel(key string) string {
	s := strings.Join(strings.Fields(strings.NewReplacer("_", " ", "-", " ").Replace(key)), " ")
	if s == "" {
		return key
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// looksLikeID: one word with a digit in it (a serial, a part number).
func looksLikeID(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || strings.ContainsAny(v, " \t\n") {
		return false
	}
	return strings.IndexFunc(v, unicode.IsDigit) >= 0
}

// reportRow is a found report as the item page lists it.
func reportRow(rep db.FoundReport) itemReport {
	row := itemReport{
		ID:      rep.ID,
		When:    rep.CreatedAt.UTC().Format("2006-01-02 15:04") + " UTC",
		ISO:     rep.CreatedAt.UTC().Format(time.RFC3339),
		Phone:   strings.TrimSpace(rep.Phone),
		Email:   strings.TrimSpace(rep.Email),
		Message: strings.TrimSpace(rep.Message),
		Handled: rep.Handled(),
	}
	var parts []string
	for _, p := range []string{rep.IPCity, rep.IPRegion, rep.IPCountry} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	row.Place = strings.Join(parts, ", ")
	switch {
	case rep.GPSLat.Valid && rep.GPSLon.Valid:
		row.GPS = true
		row.MapURL = fmt.Sprintf("https://www.google.com/maps?q=%.6f,%.6f", rep.GPSLat.Float64, rep.GPSLon.Float64)
	case rep.IPLat.Valid && rep.IPLon.Valid:
		row.MapURL = fmt.Sprintf("https://www.google.com/maps?q=%.6f,%.6f", rep.IPLat.Float64, rep.IPLon.Float64)
	}
	return row
}

// handleItemStatus: POST /admin/items/status/{id}, form field status (one of
// the five stored values). Answers 303 back to the item's page with a toast;
// with Accept: application/json, {"ok":true,"from":…,"status":…,"url":…}.
// A removed, missing or foreign item is 404; an unknown status 400.
func (s *Server) handleItemStatus(w http.ResponseWriter, r *http.Request) {
	wantJSON := strings.Contains(r.Header.Get("Accept"), "application/json")
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.itemStatusFail(w, r, wantJSON, http.StatusNotFound, "api.gone")
		return
	}
	status := r.FormValue("status")
	if !validStatus(status) {
		s.itemStatusFail(w, r, wantJSON, http.StatusBadRequest, "api.unknown_status")
		return
	}
	u := uid(r)
	changed, err := s.db.SetItemStatuses(u, []db.StatusChange{{ID: id, Status: status}})
	if errors.Is(err, sql.ErrNoRows) || (err == nil && len(changed) != 1) {
		s.itemStatusFail(w, r, wantJSON, http.StatusNotFound, "api.gone")
		return
	}
	if err != nil {
		log.Printf("status of item %d for user %d: %v", id, u, err)
		s.itemStatusFail(w, r, wantJSON, http.StatusInternalServerError, "api.status_failed")
		return
	}
	target := s.itemURLFor(u, id)
	if wantJSON {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "from": changed[0].From, "status": status, "url": target})
		return
	}
	s.flash(w, flashSuccess, "toast.item.status_set", translatorFor(s.i18n.Lang()).T(statusKey(status)))
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) itemStatusFail(w http.ResponseWriter, r *http.Request, wantJSON bool, code int, key string) {
	if wantJSON {
		s.jsonError(w, code, key)
		return
	}
	if code == http.StatusNotFound {
		s.render404(w, r)
		return
	}
	http.Error(w, s.i18n.T(key), code)
}

// imageSize reads an uploaded picture's width and height from its header
// (JPEG, PNG, GIF, WebP); 0, 0 when it cannot tell.
func imageSize(path string) (int, int) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	head := make([]byte, 30)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	if w, h, ok := webpSize(head); ok {
		return w, h
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, 0
	}
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}

// webpSize reads the canvas size from the first 30 bytes of a WebP file
// (lossy VP8, lossless VP8L or extended VP8X).
func webpSize(b []byte) (int, int, bool) {
	if len(b) < 30 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WEBP" {
		return 0, 0, false
	}
	switch string(b[12:16]) {
	case "VP8X":
		w := int(b[24]) | int(b[25])<<8 | int(b[26])<<16
		h := int(b[27]) | int(b[28])<<8 | int(b[29])<<16
		return w + 1, h + 1, true
	case "VP8L":
		if b[20] != 0x2f {
			return 0, 0, false
		}
		bits := binary.LittleEndian.Uint32(b[21:25])
		return int(bits&0x3fff) + 1, int(bits>>14&0x3fff) + 1, true
	case "VP8 ":
		if b[23] != 0x9d || b[24] != 0x01 || b[25] != 0x2a {
			return 0, 0, false
		}
		return int(binary.LittleEndian.Uint16(b[26:28]) & 0x3fff), int(binary.LittleEndian.Uint16(b[28:30]) & 0x3fff), true
	}
	return 0, 0, false
}
