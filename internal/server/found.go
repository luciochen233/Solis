package server

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"Solis/internal/db"
)

// The public "found item" flow. A visitor who is not the item's owner and
// opens /s/<slug> (typically by scanning the QR label on a lost item) gets the
// finder's page: the item's name, the few things the owner chose to show
// (birthday, public note, "missing" when its status is Lost), the owner's
// public contact line and one button that reports the find.
//
// Two steps, both plain form posts, so it works without JavaScript:
//
//  1. "Let the owner know" stores a report (time, rough place, browser) and
//     comes back to /s/<slug>?reported=1 with a follow-up token in a cookie
//     (on the item's path only; the token never travels in a URL).
//  2. That page thanks the finder and offers a message, a phone number, an
//     email address and the current location; "Send details" adds them to
//     the same report (?reported=more).
//
// Nothing else from the item record ever reaches this page: the template gets
// a guestItem, never the db.Item.

const (
	// foundFollowupFor is how long a finder may add details to a report.
	foundFollowupFor = 30 * time.Minute
	// foundFollowupMax is how many times details may be added to one report.
	foundFollowupMax = 3
	// foundDuplicateFor: a second tap from the same address on the same item
	// within this window shows the report already stored.
	foundDuplicateFor = 2 * time.Minute
	// foundCookie carries the follow-up token of the report just sent.
	foundCookie = "solis_found"
)

// guestItem is everything about an item the finder's page may show.
type guestItem struct {
	Name    string
	Since   string // birthday, YYYY-MM-DD, or ""
	Note    string // the owner's public note
	Missing bool   // status is Lost: the owner is looking for it
}

// foundForm holds what a finder typed, to show it again after an error.
// Lat, Lon and Accuracy carry a location the finder already shared, so a
// form that comes back (bad email, rate limit, stale page) does not lose it.
type foundForm struct {
	Message, Phone, Email string
	EmailBad              bool
	Lat, Lon, Accuracy    string
}

// contactPart is a piece of the owner's public contact line: plain text, or
// a mailto:/tel: link. Href is built here from a validated address or from
// digits only (html/template would refuse a tel: URL given as a string).
type contactPart struct {
	Text string
	Href template.URL
}

// langLink is one entry of the language switch.
type langLink struct {
	Code, Label, Href string
	Current           bool
}

// foundPage is the finder's page view model (PageData.View).
type foundPage struct {
	Item   guestItem
	Slug   string
	Ref    string // the slug as printed on the label (upper case)
	Action string // the form's target, /found/<slug>
	// Step: "ask" (one button), "more" (add details), "done" (details
	// added), "thanks" (report stored, nothing more to add here).
	Step string
	// Alert above the card: "" | "wait" (rate limited) | "retry" (the page
	// was open too long) | "wait_more" (details sent too fast).
	Alert string
	// Token is the follow-up token of the report, for step 2's hidden field
	// ("" when step 2 files a new report).
	Token    string
	Form     foundForm
	Contact  []contactPart
	Langs    []langLink
	LangPost string // the explicitly chosen language, carried through the post
	// Preview: the owner is looking at their own item as a finder sees it
	// (?as=guest): the page is the same, the buttons do not send.
	Preview  bool
	OwnerURL string // preview: back to the owner's item page
	// SignIn is the owner's sign-in link, back to this item afterwards. A
	// signed-in user who is not the owner sees exactly the guest's page
	// (multi-user isolation test), so there is no "back to my things".
	SignIn string
}

// wantsGuestPreview reports whether the owner asked to see their item as a
// finder does (/s/<slug>?as=guest).
func wantsGuestPreview(r *http.Request) bool {
	return r.URL.Query().Get("as") == "guest"
}

// renderItemGuest renders the guest view of an item (the finder's page). It
// is always the guest view, also for a signed-in user who is not the item's
// owner, and for the owner with ?as=guest. It is served at /s/<slug> only: a
// guest is never sent to a URL that carries the item's location (see
// handlePublicItemView), so nothing here may link to or name the location.
func (s *Server) renderItemGuest(w http.ResponseWriter, r *http.Request, item *db.Item, slug string) {
	page := s.foundPageFor(r, item, slug)
	switch r.URL.Query().Get("reported") {
	case "1":
		page.Step = "thanks"
		if page.Preview {
			page.Step = "more"
		} else if rep := s.followupReport(r, slug); rep != nil {
			page.Step, page.Token = "more", rep.FollowupToken
		}
	case "more":
		page.Step = "done"
	case "wait":
		page.Alert = "wait"
	case "retry":
		page.Alert = "retry"
	}
	s.renderFoundPage(w, r, http.StatusOK, page)
}

// foundPageFor fills the parts of the finder's page every state shares.
func (s *Server) foundPageFor(r *http.Request, item *db.Item, slug string) *foundPage {
	gi := guestItem{Name: item.Name, Note: item.PublicNote, Missing: item.Status == "Lost"}
	if item.Birthday.Valid {
		gi.Since = item.Birthday.String
	}
	page := &foundPage{
		Item:    gi,
		Slug:    slug,
		Ref:     strings.ToUpper(slug),
		Action:  "/found/" + slug,
		Step:    "ask",
		Contact: contactParts(s.foundContact(item.UserID)),
		SignIn:  "/admin/login?next=" + url.QueryEscape("/s/"+slug),
	}
	if l := knownLang(r.URL.Query().Get("lang")); l != "" {
		page.LangPost = l
	} else if r.PostForm != nil {
		page.LangPost = knownLang(r.PostForm.Get("lang"))
	}
	if u := s.sessionUser(r); u != nil && u.ID == item.UserID {
		page.Preview = r.Method == http.MethodGet && wantsGuestPreview(r)
		page.OwnerURL = "/s/" + slug
	}
	page.Langs = langLinks(r, slug, s.langFor(r))
	return page
}

// langLinks builds the language switch: the same page with ?lang= set, every
// other query parameter kept, so a step or a preview survives the switch.
func langLinks(r *http.Request, slug, current string) []langLink {
	var out []langLink
	for _, l := range []struct{ code, label string }{{"en", "English"}, {"zh", "中文"}} {
		q := url.Values{}
		if r.Method == http.MethodGet {
			q = r.URL.Query()
		}
		q.Set("lang", l.code)
		out = append(out, langLink{Code: l.code, Label: l.label, Href: "/s/" + slug + "?" + q.Encode(), Current: current == l.code})
	}
	return out
}

// renderFoundPage renders the finder's page in a state, with status.
func (s *Server) renderFoundPage(w http.ResponseWriter, r *http.Request, status int, page *foundPage) {
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Cache-Control", "no-store")
	s.renderStatus(w, r, status, "item_public.html", PageData{
		CSRFToken: s.csrfToken(w, r),
		GuestView: true,
		View:      page,
	})
}

// followupReport returns the report the finder's cookie may still add
// details to, or nil.
func (s *Server) followupReport(r *http.Request, slug string) *db.FoundReport {
	c, err := r.Cookie(foundCookie)
	if err != nil {
		return nil
	}
	return s.followupByToken(slug, c.Value)
}

func (s *Server) followupByToken(slug, token string) *db.FoundReport {
	if token == "" {
		return nil
	}
	rep, err := s.db.FoundReportByToken(slug, token, time.Now().Add(-foundFollowupFor))
	if err != nil || rep.Followups >= foundFollowupMax {
		return nil
	}
	return rep
}

func (s *Server) setFoundCookie(w http.ResponseWriter, slug, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     foundCookie,
		Value:    token,
		Path:     "/s/" + slug,
		HttpOnly: true,
		Secure:   s.isHTTPS(),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(foundFollowupFor / time.Second),
	})
}

func (s *Server) clearFoundCookie(w http.ResponseWriter, slug string) {
	http.SetCookie(w, &http.Cookie{Name: foundCookie, Value: "", Path: "/s/" + slug, HttpOnly: true, Secure: s.isHTTPS(), SameSite: http.SameSiteLaxMode, MaxAge: -1})
}

func newFollowupToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "" // no token: the finder simply cannot add details
	}
	return hex.EncodeToString(b)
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

// handleFoundReport records an "I found this" report (step 1) or adds the
// finder's details to it (step 2), and notifies the owner.
//
// It is public by design, so everything about it is bounded: the CSRF token
// and cross-origin guard keep other sites from submitting it, a honeypot
// keeps simple form bots out, a second tap from one address is folded into
// the report already stored, per-IP and global windows cap how many reports
// can be stored, follow-ups have their own window and cap, and a per-item
// window caps how many emails one item can generate (found_mail.go).
// The route is not wrapped in requireCSRF: a stale token gets the finder's
// page back with a note instead of a bare 403 (checked below, before anything
// is stored).
func (s *Server) handleFoundReport(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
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
	slug := link.Slug
	form := foundForm{
		Message: cleanMessage(r.PostForm.Get("message"), 600),
		Phone:   cleanPhone(r.PostForm.Get("phone")),
	}
	rawEmail := strings.TrimSpace(r.PostForm.Get("email"))
	form.Email = cleanEmail(rawEmail)
	gps := foundGPS(r)
	if gps.GPSLat.Valid {
		form.Lat = strconv.FormatFloat(gps.GPSLat.Float64, 'f', -1, 64)
		form.Lon = strconv.FormatFloat(gps.GPSLon.Float64, 'f', -1, 64)
		if gps.GPSAccuracy.Valid {
			form.Accuracy = strconv.FormatFloat(gps.GPSAccuracy.Float64, 'f', -1, 64)
		}
	}
	hasDetails := form.Message != "" || form.Phone != "" || form.Email != "" || gps.GPSLat.Valid
	followup := s.followupByToken(slug, strings.TrimSpace(r.PostForm.Get("report")))

	// back re-renders step 2 with what was typed, in a state.
	back := func(status int, alert string) {
		page := s.foundPageFor(r, item, slug)
		page.Step, page.Alert = "more", alert
		if followup != nil {
			page.Token = followup.FollowupToken
		}
		page.Form = form
		if rawEmail != "" && form.Email == "" {
			page.Form.Email, page.Form.EmailBad = cleanText(rawEmail, 254), true
		}
		s.renderFoundPage(w, r, status, page)
	}
	// to answers with a redirect to the finder's page in a state.
	to := func(state string) {
		target := "/s/" + slug + "?reported=" + state
		if l := knownLang(r.PostForm.Get("lang")); l != "" {
			target += "&lang=" + l
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	}

	// A page left open over a day (or a browser that dropped the cookie)
	// has no valid CSRF token: nothing is stored, the finder is asked to
	// tap again on a fresh page, and step 2 keeps what was typed.
	if !verifyCSRF(r) {
		if followup != nil || hasDetails || rawEmail != "" {
			back(http.StatusForbidden, "retry")
			return
		}
		to("retry")
		return
	}
	// Honeypot: a person never sees or fills the "website" field.
	if r.PostForm.Get("website") != "" {
		log.Printf("found report for %s: honeypot filled, not stored", slug)
		to("1")
		return
	}
	if rawEmail != "" && form.Email == "" {
		back(http.StatusUnprocessableEntity, "")
		return
	}

	ip := s.clientIP(r)

	// Step 2: details for the report this finder just sent.
	if followup != nil {
		if !hasDetails {
			s.clearFoundCookie(w, slug)
			to("1")
			return
		}
		if s.foundMoreLimiter != nil && !s.foundMoreLimiter.Allow(ip) {
			back(http.StatusTooManyRequests, "wait_more")
			return
		}
		if err := s.addFoundDetails(followup.ID, form, gps); err != nil {
			log.Printf("found report #%d: adding details failed: %v", followup.ID, err)
			http.Error(w, "Could not record the details", http.StatusInternalServerError)
			return
		}
		log.Printf("found report #%d: details added (gps shared: %v, phone: %v, email: %v, message: %v)",
			followup.ID, gps.GPSLat.Valid, form.Phone != "", form.Email != "", form.Message != "")
		s.clearFoundCookie(w, slug)
		s.kickFoundMail()
		to("more")
		return
	}

	// The same finder tapping again (or a page sent twice): show the
	// report already stored rather than a second one or a "wait".
	// Details sent this way (a browser that lost the follow-up cookie) are
	// added to that report; if it can take no more, they are filed as a new
	// report below, under the usual limits, never dropped.
	if prev, err := s.db.RecentFoundReportFrom(slug, ip, time.Now().Add(-foundDuplicateFor)); err == nil {
		canAdd := prev.Followups < foundFollowupMax
		if !hasDetails {
			if prev.FollowupToken != "" && canAdd {
				s.setFoundCookie(w, slug, prev.FollowupToken)
			}
			to("1")
			return
		}
		if canAdd {
			if s.foundMoreLimiter != nil && !s.foundMoreLimiter.Allow(ip) {
				back(http.StatusTooManyRequests, "wait_more")
				return
			}
			if err := s.addFoundDetails(prev.ID, form, gps); err != nil {
				log.Printf("found report #%d: adding details failed: %v", prev.ID, err)
				http.Error(w, "Could not record the details", http.StatusInternalServerError)
				return
			}
			log.Printf("found report #%d: details added to the same address's report", prev.ID)
			s.clearFoundCookie(w, slug)
			s.kickFoundMail()
			to("more")
			return
		}
	}

	// The global window first, so a global refusal does not use up this
	// address's minute.
	if !s.foundAllLimiter.Allow("all") || !s.foundIPLimiter.Allow(ip) {
		if hasDetails {
			back(http.StatusTooManyRequests, "wait")
			return
		}
		to("wait")
		return
	}

	report := &db.FoundReport{
		UserID:        item.UserID, // the owner gets the report, and only the owner sees it
		ItemID:        sql.NullInt64{Int64: item.ID, Valid: true},
		ItemName:      item.Name,
		Slug:          slug,
		IP:            ip,
		Phone:         form.Phone,
		Email:         form.Email,
		Message:       form.Message,
		UserAgent:     cleanText(r.UserAgent(), 300),
		GPSLat:        gps.GPSLat,
		GPSLon:        gps.GPSLon,
		GPSAccuracy:   gps.GPSAccuracy,
		FollowupToken: newFollowupToken(),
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
	log.Printf("found report #%d: item %d (%s) from %s (gps shared: %v, phone: %v, email: %v, message: %v)",
		id, item.ID, slug, ip, report.GPSLat.Valid, report.Phone != "", report.Email != "", report.Message != "")

	// Email the owner (after a short grace period, so details the finder
	// adds next usually travel in the same mail; see found_mail.go).
	s.kickFoundMail()

	if hasDetails {
		to("more")
		return
	}
	if report.FollowupToken != "" {
		s.setFoundCookie(w, slug, report.FollowupToken)
	}
	to("1")
}

// foundGPS reads the location the finder's browser shared, if any.
func foundGPS(r *http.Request) db.FoundDetails {
	var d db.FoundDetails
	if lat, lon, ok := parseLatLon(r.PostForm.Get("gps_lat"), r.PostForm.Get("gps_lon")); ok {
		d.GPSLat = sql.NullFloat64{Float64: lat, Valid: true}
		d.GPSLon = sql.NullFloat64{Float64: lon, Valid: true}
		if acc, err := strconv.ParseFloat(r.PostForm.Get("gps_accuracy"), 64); err == nil && acc >= 0 && acc < 1e7 {
			d.GPSAccuracy = sql.NullFloat64{Float64: acc, Valid: true}
		}
	}
	return d
}

func (s *Server) addFoundDetails(id int64, form foundForm, gps db.FoundDetails) error {
	gps.Message, gps.Phone, gps.Email = form.Message, form.Phone, form.Email
	return s.db.AddFoundReportDetails(id, gps)
}

// ---- Admin ----

// foundReportRow is one report on the owner's page.
type foundReportRow struct {
	db.FoundReport
	ISO      string       // created_at, RFC 3339 (found-reports.js shows it in local time)
	UTC      string       // created_at as text, the no-JavaScript fallback
	Place    string       // "City, Region, Country" from the IP address
	Ref      string       // the label's code, as printed (upper case)
	MailWord string       // i18n key: emailed, not emailed yet, or not emailed (and will not be)
	TelHref  template.URL // tel:/sms: built from + and digits only (telHref)
	SMSHref  template.URL
	MailHref string
}

// foundAdminPage is the owner's page view model (PageData.View).
type foundAdminPage struct {
	Open        []foundReportRow
	Handled     []foundReportRow
	MailReady   bool
	PublicItems bool
}

func (s *Server) handleAdminFound(w http.ResponseWriter, r *http.Request) {
	reports, err := s.db.ListFoundReportsOpenFirst(uid(r), 200)
	if err != nil {
		http.Error(w, "Failed to load reports", http.StatusInternalServerError)
		return
	}
	tr := translatorFor(s.i18n.Lang())
	page := &foundAdminPage{
		MailReady:   s.foundNotifyTo(uid(r)) != "" && s.mailer.Configured(),
		PublicItems: s.cfg.Server.PublicItems,
	}
	for _, rep := range reports {
		row := foundReportRow{
			FoundReport: rep,
			ISO:         rep.CreatedAt.UTC().Format(time.RFC3339),
			UTC:         rep.CreatedAt.UTC().Format("2006-01-02 15:04") + " UTC",
			Place:       IPPlace(&rep),
			Ref:         strings.ToUpper(rep.Slug),
			MailWord:    "foundadmin.emailed",
		}
		if !rep.Emailed {
			// "yet" only while the mail pump would still send it.
			row.MailWord = "foundadmin.not_emailed"
			if !page.MailReady || rep.CreatedAt.Before(time.Now().Add(-foundMailWindow)) {
				row.MailWord = "foundadmin.never_emailed"
			}
		}
		if tel := telHref(rep.Phone); tel != "" {
			row.TelHref, row.SMSHref = template.URL("tel:"+tel), template.URL("sms:"+tel)
		}
		if rep.Email != "" {
			subject := tr.Tf("foundadmin.reply_subject", rep.ItemName)
			row.MailHref = "mailto:" + rep.Email + "?subject=" + strings.ReplaceAll(url.QueryEscape(subject), "+", "%20")
		}
		if rep.Handled() {
			page.Handled = append(page.Handled, row)
		} else {
			page.Open = append(page.Open, row)
		}
	}
	s.render(w, r, "found_reports.html", PageData{
		CSRFToken: s.csrfToken(w, r),
		ActiveNav: "found",
		View:      page,
	})
}

func (s *Server) handleAdminFoundDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	if err := s.db.DeleteFoundReport(uid(r), id); err != nil {
		s.foundGone(w, err)
	} else {
		s.flash(w, flashSuccess, "toast.found.deleted")
	}
	http.Redirect(w, r, "/admin/found", http.StatusSeeOther)
}

// handleAdminFoundHandled marks a report handled (handled=1, the default) or
// open again (handled=0).
func (s *Server) handleAdminFoundHandled(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render404(w, r)
		return
	}
	handled := r.FormValue("handled") != "0"
	if err := s.db.SetFoundReportHandled(uid(r), id, handled); err != nil {
		s.foundGone(w, err)
	} else if handled {
		s.flash(w, flashSuccess, "toast.found.handled")
	} else {
		s.flash(w, flashInfo, "toast.found.reopened")
	}
	http.Redirect(w, r, "/admin/found", http.StatusSeeOther)
}

// foundGone answers an action on a report that is not (or no longer) the
// user's: the same toast whether it never existed or is someone else's.
func (s *Server) foundGone(w http.ResponseWriter, err error) {
	if !errors.Is(err, sql.ErrNoRows) {
		log.Printf("found report: %v", err)
	}
	s.flash(w, flashWarning, "toast.found.gone")
}

// ---- Helpers ----

// telHref keeps a leading + and the digits of a phone number, for tel: and
// sms: links; "" when fewer than 3 digits remain.
func telHref(phone string) string {
	phone = strings.TrimSpace(phone)
	// "+44 (0) 20 …": the (0) is the trunk prefix for calls from inside the
	// country; with the country code it must not be dialled.
	if strings.HasPrefix(phone, "+") {
		phone = strings.ReplaceAll(phone, "(0)", "")
	}
	var b strings.Builder
	digits := 0
	for _, c := range phone {
		switch {
		case c == '+' && b.Len() == 0:
			b.WriteRune(c)
		case c >= '0' && c <= '9':
			b.WriteRune(c)
			digits++
		}
	}
	if digits < 3 {
		return ""
	}
	return b.String()
}

var (
	contactEmailRe = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,24}`)
	contactPhoneRe = regexp.MustCompile(`\+?[0-9][0-9 ().-]{5,}[0-9]`)
)

// contactParts splits the owner's free-text contact line into plain text and
// mailto:/tel: links, so an address or a number in it can be tapped. The
// parts are escaped by the template like any other text.
func contactParts(contact string) []contactPart {
	contact = strings.TrimSpace(contact)
	if contact == "" {
		return nil
	}
	type span struct {
		start, end int
		href       template.URL
	}
	var spans []span
	for _, m := range contactEmailRe.FindAllStringIndex(contact, -1) {
		if addr := cleanEmail(contact[m[0]:m[1]]); addr != "" {
			spans = append(spans, span{m[0], m[1], template.URL("mailto:" + addr)})
		}
	}
	for _, m := range contactPhoneRe.FindAllStringIndex(contact, -1) {
		overlaps := false
		for _, e := range spans {
			if m[0] < e.end && e.start < m[1] {
				overlaps = true
			}
		}
		if tel := telHref(contact[m[0]:m[1]]); !overlaps && len(strings.TrimPrefix(tel, "+")) >= 7 {
			spans = append(spans, span{m[0], m[1], template.URL("tel:" + tel)})
		}
	}
	for i := 1; i < len(spans); i++ { // in order of position
		for j := i; j > 0 && spans[j].start < spans[j-1].start; j-- {
			spans[j], spans[j-1] = spans[j-1], spans[j]
		}
	}
	var parts []contactPart
	pos := 0
	for _, sp := range spans {
		if sp.start > pos {
			parts = append(parts, contactPart{Text: contact[pos:sp.start]})
		}
		parts = append(parts, contactPart{Text: contact[sp.start:sp.end], Href: sp.href})
		pos = sp.end
	}
	if pos < len(contact) {
		parts = append(parts, contactPart{Text: contact[pos:]})
	}
	return parts
}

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
