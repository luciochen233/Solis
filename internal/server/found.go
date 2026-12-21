package server

import (
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"Solis/internal/db"
)

// The public "found item" flow. A visitor who is not logged in and opens an
// item URL (typically by scanning the QR label on a lost item) gets a card
// with the item's name, the owner's contact line and a button that reports
// the find. Nothing else from the item record is shown.

// renderItemGuest renders the guest view of an item (the "found item" card).
// It is always the guest view, also for a signed-in user who is not the
// item's owner. It is served at /s/<slug> only: a guest is never sent to a
// URL that carries the item's location (see handlePublicItemView), so
// nothing here may link to or name the location.
func (s *Server) renderItemGuest(w http.ResponseWriter, r *http.Request, item *db.Item, slug string) {
	q := r.URL.Query()
	s.render(w, r, "found.html", PageData{
		CSRFToken:     s.csrfToken(w, r),
		Item:          item,
		FoundSlug:     slug,
		FoundRef:      strings.ToUpper(slug),
		FoundContact:  s.foundContact(item.UserID),
		FoundReported: q.Get("reported") == "1",
		FoundLimited:  q.Get("reported") == "wait",
		GuestView:     true,
	})
}

// foundContact is the contact line shown on a user's public item pages:
// theirs ([[users]] found_contact), else the global [found] contact.
func (s *Server) foundContact(userID int64) string {
	if u, err := s.db.GetUser(userID); err == nil && u.FoundContact != "" {
		return u.FoundContact
	}
	return s.cfg.Found.Contact
}

// foundNotifyTo is where a user's found reports are mailed: their own
// address ([[users]] found_notify_to), else the global [found] notify_to.
func (s *Server) foundNotifyTo(userID int64) string {
	if u, err := s.db.GetUser(userID); err == nil && u.FoundNotifyTo != "" {
		return u.FoundNotifyTo
	}
	return s.cfg.Found.NotifyTo
}

// handleFoundReport records an "I found this" report and notifies the owner.
// It is public by design, so everything about it is bounded: the CSRF token
// and cross-origin guard keep other sites from submitting it, per-IP and
// global windows cap how many reports can be stored, and a per-item window
// caps how many emails one item can generate.
func (s *Server) handleFoundReport(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.Server.PublicItems && !s.isAuthenticated(r) {
		s.render404(w, r)
		return
	}
	slugVal := strings.ToLower(r.PathValue("slug"))
	link, err := s.db.PublicLinkBySlug(slugVal)
	if err != nil || !link.ItemID.Valid || link.LifecycleState == "removed" {
		s.render404(w, r)
		return
	}
	if !s.cfg.Server.PublicItems && !s.viewerOwns(r, link.UserID) {
		s.render404(w, r)
		return
	}
	item, err := s.db.GetItem(link.UserID, link.ItemID.Int64)
	if err != nil || item.LifecycleState == "removed" {
		s.render404(w, r)
		return
	}
	// The finder comes back to the card at /s/<slug>, never to a URL that
	// names the item's location.
	itemURL := "/s/" + link.Slug

	ip := s.clientIP(r)
	if !s.foundIPLimiter.Allow(ip) || !s.foundAllLimiter.Allow("all") {
		http.Redirect(w, r, itemURL+"?reported=wait", http.StatusSeeOther)
		return
	}

	report := &db.FoundReport{
		UserID:    item.UserID, // the owner gets the report, and only the owner sees it
		ItemID:    sql.NullInt64{Int64: item.ID, Valid: true},
		ItemName:  item.Name,
		Slug:      link.Slug,
		IP:        ip,
		Phone:     cleanPhone(r.FormValue("phone")),
		Email:     cleanEmail(r.FormValue("email")),
		Message:   cleanMessage(r.FormValue("message"), 600),
		UserAgent: cleanText(r.UserAgent(), 300),
	}
	// Precise location, present only if the finder's browser shared it.
	if lat, lon, ok := parseLatLon(r.FormValue("gps_lat"), r.FormValue("gps_lon")); ok {
		report.GPSLat = sql.NullFloat64{Float64: lat, Valid: true}
		report.GPSLon = sql.NullFloat64{Float64: lon, Valid: true}
		if acc, err := strconv.ParseFloat(r.FormValue("gps_accuracy"), 64); err == nil && acc >= 0 && acc < 1e7 {
			report.GPSAccuracy = sql.NullFloat64{Float64: acc, Valid: true}
		}
	}
	// Coarse location from the IP address. Cloudflare adds these headers at
	// its edge (overwriting anything the client sent), so they are only read
	// when the server is configured to trust its proxies.
	if s.cfg.Server.TrustProxy {
		report.IPCountry = cleanText(r.Header.Get("CF-IPCountry"), 64)
		report.IPRegion = cleanText(r.Header.Get("CF-Region"), 64)
		report.IPCity = cleanText(r.Header.Get("CF-IPCity"), 64)
		if lat, lon, ok := parseLatLon(r.Header.Get("CF-IPLatitude"), r.Header.Get("CF-IPLongitude")); ok {
			report.IPLat = sql.NullFloat64{Float64: lat, Valid: true}
			report.IPLon = sql.NullFloat64{Float64: lon, Valid: true}
		}
	}

	id, err := s.db.CreateFoundReport(report)
	if err != nil {
		log.Printf("found report for item %d: storing failed: %v", item.ID, err)
		http.Error(w, "Could not record the report", http.StatusInternalServerError)
		return
	}
	report.ID = id
	report.CreatedAt = time.Now().UTC()
	log.Printf("found report #%d: item %d (%s) from %s (gps shared: %v, phone: %v, email: %v, message: %v)",
		id, item.ID, link.Slug, ip, report.GPSLat.Valid, report.Phone != "", report.Email != "", report.Message != "")

	// Email the owner (straight away, or bundled with others for this item if
	// one went out moments ago — see found_mail.go). Never dropped.
	s.kickFoundMail()

	http.Redirect(w, r, itemURL+"?reported=1", http.StatusSeeOther)
}

// ---- Admin ----

func (s *Server) handleAdminFound(w http.ResponseWriter, r *http.Request) {
	reports, err := s.db.ListFoundReports(uid(r), 200)
	if err != nil {
		http.Error(w, "Failed to load reports", http.StatusInternalServerError)
		return
	}
	s.render(w, r, "found_reports.html", PageData{
		CSRFToken:    s.csrfToken(w, r),
		ActiveNav:    "found",
		FoundReports: reports,
		MailReady:    s.foundNotifyTo(uid(r)) != "" && s.mailer.Configured(),
	})
}

func (s *Server) handleAdminFoundDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	_ = s.db.DeleteFoundReport(uid(r), id)
	s.flash(w, flashSuccess, "toast.found.deleted")
	http.Redirect(w, r, "/admin/found", http.StatusSeeOther)
}

// ---- Helpers ----

// cleanPhone keeps only what a phone number can contain, so the value is safe
// to store, show and put in an email.
func cleanPhone(s string) string {
	var b strings.Builder
	for _, c := range s {
		if (c >= '0' && c <= '9') || c == '+' || c == '-' || c == ' ' || c == '(' || c == ')' || c == '.' {
			b.WriteRune(c)
		}
		if b.Len() >= 32 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// emailRe is deliberately strict: one address, no display name, nothing that
// could carry a second header or address.
var emailRe = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9.-]{1,180}\.[A-Za-z]{2,24}$`)

// cleanEmail returns the address if it is a plain, single email address and
// "" otherwise — it is stored, shown and used as a Reply-To header.
func cleanEmail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 254 || !emailRe.MatchString(s) {
		return ""
	}
	return s
}

// cleanMessage keeps a short multi-line note: line breaks survive, other
// control characters are dropped, runs of blank lines collapse.
func cleanMessage(s string, max int) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	var b strings.Builder
	n, newlines := 0, 0
	for _, c := range s {
		if c == '\n' {
			if newlines++; newlines > 2 {
				continue
			}
		} else if unicode.IsControl(c) {
			continue
		} else {
			newlines = 0
		}
		b.WriteRune(c)
		if n++; n >= max {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func indent(s, prefix string) string {
	return prefix + strings.ReplaceAll(s, "\n", "\n"+prefix)
}

// cleanText drops control characters and truncates to max runes.
func cleanText(s string, max int) string {
	var b strings.Builder
	n := 0
	for _, c := range s {
		if unicode.IsControl(c) {
			continue
		}
		b.WriteRune(c)
		if n++; n >= max {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func parseLatLon(latStr, lonStr string) (lat, lon float64, ok bool) {
	lat, err1 := strconv.ParseFloat(strings.TrimSpace(latStr), 64)
	lon, err2 := strconv.ParseFloat(strings.TrimSpace(lonStr), 64)
	if err1 != nil || err2 != nil || lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return 0, 0, false
	}
	return lat, lon, true
}

// MapURL links a coordinate pair to a map.
func MapURL(lat, lon float64) string {
	return fmt.Sprintf("https://www.google.com/maps?q=%.6f,%.6f", lat, lon)
}

func formatCoords(lat, lon, acc sql.NullFloat64) string {
	s := fmt.Sprintf("%.6f, %.6f", lat.Float64, lon.Float64)
	if acc.Valid {
		s += fmt.Sprintf(" (±%.0f m)", acc.Float64)
	}
	return s
}

// IPPlace renders the coarse IP location as "City, Region, Country".
func IPPlace(r *db.FoundReport) string {
	var parts []string
	for _, p := range []string{r.IPCity, r.IPRegion, r.IPCountry} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, ", ")
}

func orDash(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
