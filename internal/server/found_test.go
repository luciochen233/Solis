package server

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"Solis/internal/config"
	"Solis/internal/db"
	"Solis/internal/httpguard"
	"Solis/internal/notify"
	"Solis/internal/notify/smtptest"
)

const testCSRF = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func foundMux(s *Server) *http.ServeMux {
	mux := publicMux(s)
	mux.HandleFunc("POST /found/{slug}", s.handleFoundReport)
	return mux
}

// foundAdminMux is the owner's side: the list and its two actions.
func foundAdminMux(s *Server) *http.ServeMux {
	mux := foundMux(s)
	mux.HandleFunc("GET /admin/found", s.requireAuth(s.handleAdminFound))
	mux.HandleFunc("POST /admin/found/delete/{id}", s.requireAuth(s.requireCSRF(s.handleAdminFoundDelete)))
	mux.HandleFunc("POST /admin/found/handled/{id}", s.requireAuth(s.requireCSRF(s.handleAdminFoundHandled)))
	return mux
}

func postFound(h http.Handler, slug, ip string, form url.Values, headers map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	if _, set := form["csrf_token"]; !set {
		form.Set("csrf_token", testCSRF)
	}
	req := httptest.NewRequest(http.MethodPost, "/found/"+slug, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "csrf", Value: testCSRF})
	for _, c := range cookies {
		req.AddCookie(c)
	}
	req.RemoteAddr = ip + ":4321"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func getWith(h http.Handler, path string, header map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// followupCookie returns the finder's follow-up cookie a step-1 answer set.
func followupCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == foundCookie && c.MaxAge > 0 {
			return c
		}
	}
	t.Fatalf("no follow-up cookie in %v", rec.Header()["Set-Cookie"])
	return nil
}

func location(rec *httptest.ResponseRecorder) string { return rec.Header().Get("Location") }

// A guest sees what the owner chose to show (name, birthday, public note, the
// contact line) and the report button, and nothing else from the record: no
// location name or slug, description, serial or model number, purchase data,
// tags, photo or receipt, status word.
func TestGuestSeesFoundCardOnly(t *testing.T) {
	s := webTestServer(t, func(c *config.Config) { c.Found.Contact = "If found, call the front desk" })
	attic, err := s.db.CreateLocation(1, "Quiet attic", "under the roof", sql.NullInt64{}, "")
	if err != nil {
		t.Fatal(err)
	}
	tag, _ := s.db.CreateTag(1, "Camera gear", "#000000", "")
	item, err := s.db.CreateItem(1, &db.Item{
		Name:          "Trail camera",
		Description:   "Bought for 480 at the outlet",
		ModelNumber:   "MODEL-TC9",
		SerialNumber:  "SN-SECRET-1",
		Supplier:      "Outlet Co",
		PurchasePrice: sql.NullFloat64{Float64: 479.99, Valid: true},
		PurchaseDate:  sql.NullString{String: "2021-03-04", Valid: true},
		Birthday:      sql.NullString{String: "2021-03-05", Valid: true},
		Quantity:      1,
		Status:        "In Storage",
		LocationID:    sql.NullInt64{Int64: attic.ID, Valid: true},
		PublicNote:    "Reward if returned",
		ImagePath:     "photo-uuid-123.jpg",
		ReceiptPath:   "receipt-uuid-456.pdf",
		CustomFields:  `{"Lens":"CUSTOM-SECRET"}`,
	}, []int64{tag.ID})
	if err != nil {
		t.Fatal(err)
	}
	s.syncItemShortlink(1, item.ID, attic.ID)
	link, _ := s.db.GetLinkByItemID(1, item.ID)

	rec := get(publicMux(s), "/s/"+link.Slug)
	body := withoutScripts(rec.Body.String())
	if rec.Code != http.StatusOK {
		t.Fatalf("guest card: %d", rec.Code)
	}
	for _, want := range []string{"Trail camera", "Reward if returned", "If found, call the front desk", `action="/found/` + link.Slug + `"`,
		strings.ToUpper(link.Slug), "2021-03-05", "This belongs to someone", "Let the owner know", `name="website"`, "Owner sign-in"} {
		if !strings.Contains(body, want) {
			t.Errorf("guest card lacks %q", want)
		}
	}
	for _, secret := range []string{"Quiet attic", attic.Slug, "under the roof", "Bought for 480", "MODEL-TC9", "SN-SECRET-1", "Outlet Co",
		"479", "2021-03-04", "Camera gear", "photo-uuid", "receipt-uuid", "CUSTOM-SECRET", "In Storage", "In storage", "/admin/items/edit", "Missing"} {
		if strings.Contains(body, secret) {
			t.Errorf("guest card leaks %q", secret)
		}
	}
	if rec.Header().Get("X-Robots-Tag") != "noindex, nofollow" || !strings.Contains(body, `content="noindex, nofollow"`) {
		t.Error("the finder's page must not be indexed")
	}
	// The first step is one button: no fields to fill before it.
	for _, field := range []string{`name="message"`, `name="phone"`, `name="email"`, " required"} {
		if strings.Contains(body, field) {
			t.Errorf("step 1 has %s", field)
		}
	}

	// The owner still gets the full detail page.
	if full := get(publicMux(s), "/"+attic.Slug+"/"+link.Slug, sessionCookie(t, s)).Body.String(); !strings.Contains(full, "SN-SECRET-1") {
		t.Error("logged-in view lost the item details")
	}
}

// Lost items tell the finder the owner is looking; other statuses say nothing.
// Disposed items keep the report button.
func TestGuestCardStatuses(t *testing.T) {
	s := webTestServer(t, nil)
	for status, wantMissing := range map[string]bool{"Lost": true, "In Use": false, "Disposed": false, "Borrowed": false} {
		item, _ := s.db.CreateItem(1, &db.Item{Name: "Thing", Quantity: 1, Status: status, LocationID: sql.NullInt64{Int64: 1, Valid: true}}, nil)
		s.syncItemShortlink(1, item.ID, 1)
		link, _ := s.db.GetLinkByItemID(1, item.ID)
		body := withoutScripts(get(publicMux(s), "/s/"+link.Slug).Body.String())
		if got := strings.Contains(body, "Its owner has been looking for it."); got != wantMissing {
			t.Errorf("%s: missing line shown = %v", status, got)
		}
		if !strings.Contains(body, "Let the owner know") {
			t.Errorf("%s: no report button", status)
		}
		for _, word := range []string{"In use", "Disposed", "Borrowed", `data-status=`} {
			if strings.Contains(body, word) {
				t.Errorf("%s: the card shows the status %q", status, word)
			}
		}
	}
}

// The finder's language: Accept-Language, then ?lang= (kept by the switch
// and carried through a post).
func TestGuestCardLanguage(t *testing.T) {
	s := webTestServer(t, nil)
	_, slug := addItem(t, s, "Umbrella")
	mux := foundMux(s)
	zh := getWith(mux, "/s/"+slug, map[string]string{"Accept-Language": "zh-CN,zh;q=0.9,en;q=0.8"}).Body.String()
	for _, want := range []string{`<html lang="zh">`, "这件物品有主人", "告诉物主", `aria-current="true">中文`} {
		if !strings.Contains(zh, want) {
			t.Errorf("zh card lacks %q", want)
		}
	}
	en := get(mux, "/s/"+slug+"?lang=en&reported=wait").Body.String()
	if !strings.Contains(en, "Too many reports just now") || !strings.Contains(en, `href="/s/`+slug+`?lang=zh&amp;reported=wait"`) {
		t.Errorf("the language switch should keep the state: %s", en[strings.Index(en, "lang-switch"):][:300])
	}
	// A page opened with ?lang=zh posts lang=zh, and the answer keeps it.
	page := get(mux, "/s/"+slug+"?lang=zh").Body.String()
	if !strings.Contains(page, `name="lang" value="zh"`) {
		t.Fatal("the form does not carry the chosen language")
	}
	rec := postFound(mux, slug, "10.0.0.1", url.Values{"lang": {"zh"}}, nil)
	if location(rec) != "/s/"+slug+"?reported=1&lang=zh" {
		t.Errorf("redirect %q", location(rec))
	}
}

// Step 1 stores a report and comes back to step 2, which adds the finder's
// details to the same report (not a second one).
func TestFoundTwoSteps(t *testing.T) {
	s := webTestServer(t, func(c *config.Config) { c.Found.Contact = "lost@example.com or +1 555 010 0199" })
	s.foundIPLimiter = httpguard.NewRateLimiter(time.Minute)
	s.foundMoreLimiter = httpguard.NewRateLimiter(10 * time.Second)
	_, slug := addItem(t, s, "Field recorder")
	mux := foundMux(s)

	rec := postFound(mux, slug, "10.0.0.9", url.Values{}, map[string]string{"User-Agent": "Phone/1"})
	if rec.Code != http.StatusSeeOther || location(rec) != "/s/"+slug+"?reported=1" {
		t.Fatalf("step 1: %d %q", rec.Code, location(rec))
	}
	cookie := followupCookie(t, rec)
	if cookie.Path != "/s/"+slug || !cookie.HttpOnly || strings.Contains(location(rec), cookie.Value) {
		t.Errorf("follow-up cookie: %+v", cookie)
	}
	reports, _ := s.db.ListFoundReports(1, 10)
	if len(reports) != 1 || reports[0].Message != "" || reports[0].UserAgent != "Phone/1" {
		t.Fatalf("after step 1: %+v", reports)
	}

	step2 := get(mux, "/s/"+slug+"?reported=1", cookie).Body.String()
	for _, want := range []string{"Thank you. The owner has your report.", `name="report" value="` + cookie.Value + `"`, `name="message"`, `name="phone"`,
		`name="email"`, `data-found-locate`, "Send details", `href="mailto:lost@example.com"`, `href="tel:&#43;15550100199"`} {
		if !strings.Contains(step2, want) {
			t.Errorf("step 2 lacks %q", want)
		}
	}
	// Without the cookie (someone typed ?reported=1): thanks, no form.
	if bare := get(mux, "/s/"+slug+"?reported=1").Body.String(); strings.Contains(bare, `name="report"`) || strings.Contains(bare, `name="message"`) || !strings.Contains(bare, "nothing more to do") {
		t.Error("?reported=1 without the finder's cookie should only thank")
	}

	// Sending nothing changes nothing.
	rec = postFound(mux, slug, "10.0.0.9", url.Values{"report": {cookie.Value}}, nil)
	if location(rec) != "/s/"+slug+"?reported=1" {
		t.Errorf("empty step 2: %q", location(rec))
	}

	rec = postFound(mux, slug, "10.0.0.9", url.Values{"report": {cookie.Value}, "message": {"At the library desk"}, "phone": {"555 0100"},
		"email": {"finder@example.test"}, "gps_lat": {"48.8584"}, "gps_lon": {"2.2945"}, "gps_accuracy": {"12"}}, nil)
	if rec.Code != http.StatusSeeOther || location(rec) != "/s/"+slug+"?reported=more" {
		t.Fatalf("step 2: %d %q", rec.Code, location(rec))
	}
	reports, _ = s.db.ListFoundReports(1, 10)
	if len(reports) != 1 {
		t.Fatalf("step 2 stored a second report: %d", len(reports))
	}
	r := reports[0]
	if r.Message != "At the library desk" || r.Phone != "555 0100" || r.Email != "finder@example.test" || !r.GPSLat.Valid || r.GPSAccuracy.Float64 != 12 || r.Followups != 1 || r.Emailed {
		t.Errorf("details not added: %+v", r)
	}
	if done := get(mux, "/s/"+slug+"?reported=more").Body.String(); !strings.Contains(done, "Details added. Thank you.") || strings.Contains(done, `<form`) {
		t.Error("after step 2 the page should thank and offer no form")
	}

	// A token for another item, or a made-up one, adds nothing to this report.
	_, other := addItem(t, s, "Kettle")
	postFound(mux, other, "10.0.0.50", url.Values{"report": {cookie.Value}, "message": {"wrong item"}}, nil)
	postFound(mux, slug, "10.0.0.51", url.Values{"report": {"ffffffffffffffffffffffffffffffff"}, "message": {"forged"}}, nil)
	reports, _ = s.db.ListFoundReports(1, 10)
	for _, rep := range reports {
		if rep.ID == r.ID && rep.Message != "At the library desk" {
			t.Errorf("a foreign token changed the report: %q", rep.Message)
		}
	}
}

// Old pages and scripts may still post everything in one go: the report is
// stored with its details and the finder sees the final thanks.
func TestFoundReportIsStoredWithCleanedInput(t *testing.T) {
	s := webTestServer(t, func(c *config.Config) { c.Server.TrustProxy = true })
	id, slug := addItem(t, s, "Blue umbrella")
	mux := foundMux(s)

	rec := postFound(mux, slug, "10.0.0.9", url.Values{
		"phone":        {"+1 (555) 123-4567<script>alert(1)</script>"},
		"email":        {"  finder@example.test "},
		"message":      {"Left it at the front desk.\r\nAsk for Sam.\x00\x1b[31m\n\n\n\nThanks"},
		"gps_lat":      {"37.774900"},
		"gps_lon":      {"-122.419400"},
		"gps_accuracy": {"12.5"},
	}, map[string]string{
		"X-Forwarded-For": "6.6.6.6, 203.0.113.9",
		"CF-IPCountry":    "US",
		"CF-IPCity":       "San Francisco",
		"CF-Region":       "California",
		"CF-IPLatitude":   "37.7",
		"CF-IPLongitude":  "-122.4",
		"User-Agent":      "TestBrowser/1.0",
	})
	if rec.Code != http.StatusSeeOther || location(rec) != "/s/"+slug+"?reported=more" {
		t.Fatalf("report: got %d %q", rec.Code, location(rec))
	}

	reports, err := s.db.ListFoundReports(1, 10)
	if err != nil || len(reports) != 1 {
		t.Fatalf("stored reports: %d (err %v), want 1", len(reports), err)
	}
	r := reports[0]
	if r.ItemID.Int64 != id || r.ItemName != "Blue umbrella" || r.Slug != slug {
		t.Errorf("item fields: %+v", r)
	}
	if r.IP != "203.0.113.9" {
		t.Errorf("IP = %q, want the proxy-reported client, not the forged prefix", r.IP)
	}
	if r.Phone != "+1 (555) 123-4567(1)" {
		t.Errorf("phone = %q, want only phone characters kept", r.Phone)
	}
	if r.Email != "finder@example.test" {
		t.Errorf("email = %q", r.Email)
	}
	if r.Message != "Left it at the front desk.\nAsk for Sam.[31m\n\nThanks" {
		t.Errorf("message = %q, want line breaks kept and control characters dropped", r.Message)
	}
	if !r.GPSLat.Valid || r.GPSLat.Float64 != 37.7749 || r.GPSLon.Float64 != -122.4194 || r.GPSAccuracy.Float64 != 12.5 {
		t.Errorf("gps: %+v %+v %+v", r.GPSLat, r.GPSLon, r.GPSAccuracy)
	}
	if IPPlace(&r) != "San Francisco, California, US" || !r.IPLat.Valid {
		t.Errorf("ip geo: %q %+v", IPPlace(&r), r.IPLat)
	}
	if r.UserAgent != "TestBrowser/1.0" || r.Emailed || r.FollowupToken == "" {
		t.Errorf("ua %q emailed %v token %q", r.UserAgent, r.Emailed, r.FollowupToken)
	}
}

func TestFoundReportDropsImpossibleCoordinatesAndUntrustedGeoHeaders(t *testing.T) {
	s := webTestServer(t, nil) // TrustProxy off
	_, slug := addItem(t, s, "Key ring")
	postFound(foundMux(s), slug, "10.0.0.9", url.Values{"gps_lat": {"123.0"}, "gps_lon": {"10"}}, map[string]string{
		"CF-IPCountry": "ZZ", "X-Forwarded-For": "6.6.6.6",
	})
	reports, _ := s.db.ListFoundReports(1, 10)
	if len(reports) != 1 {
		t.Fatalf("reports: %d", len(reports))
	}
	if r := reports[0]; r.GPSLat.Valid || r.IPCountry != "" || r.IP != "10.0.0.9" || r.Phone != "" {
		t.Errorf("stored unvalidated data: %+v", r)
	}
}

// A second tap from the same address on the same item is the same report,
// not a second one and not a "wait". Another item from that address within
// the minute is throttled; another address is not.
func TestFoundReportThrottledPerIP(t *testing.T) {
	s := webTestServer(t, nil)
	s.foundIPLimiter = httpguard.NewRateLimiter(time.Minute)
	_, slug := addItem(t, s, "Backpack")
	_, slug2 := addItem(t, s, "Scarf")
	mux := foundMux(s)

	first := postFound(mux, slug, "10.0.0.9", url.Values{}, nil)
	if location(first) != "/s/"+slug+"?reported=1" {
		t.Fatalf("first report: %q", location(first))
	}
	again := postFound(mux, slug, "10.0.0.9", url.Values{}, nil)
	if location(again) != "/s/"+slug+"?reported=1" || followupCookie(t, again).Value != followupCookie(t, first).Value {
		t.Errorf("second tap: %q, want step 2 of the same report", location(again))
	}
	if rec := postFound(mux, slug2, "10.0.0.9", url.Values{}, nil); location(rec) != "/s/"+slug2+"?reported=wait" {
		t.Errorf("another item from the same address: %q, want the wait notice", location(rec))
	}
	if rec := postFound(mux, slug, "10.0.0.10", url.Values{}, nil); location(rec) != "/s/"+slug+"?reported=1" {
		t.Errorf("another address should not be throttled: %q", location(rec))
	}
	if reports, _ := s.db.ListFoundReports(1, 10); len(reports) != 2 {
		t.Errorf("stored %d reports, want 2", len(reports))
	}
	if body := get(mux, "/s/"+slug2+"?reported=wait").Body.String(); !strings.Contains(body, "Too many reports just now") || !strings.Contains(body, "Let the owner know") {
		t.Error("the wait state should explain and offer the button again")
	}

	// Typed details are never thrown away by a limiter: the form comes back.
	rec := postFound(mux, slug2, "10.0.0.9", url.Values{"message": {"under the bench"}}, nil)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "under the bench") || !strings.Contains(rec.Body.String(), "Too many reports just now") {
		t.Errorf("limited with details: %d", rec.Code)
	}
}

// A page left open too long (stale CSRF token): nothing is stored, the
// finder gets the page back with a note instead of a bare 403, and step 2
// keeps what was typed.
func TestFoundReportStaleToken(t *testing.T) {
	s := webTestServer(t, nil)
	_, slug := addItem(t, s, "Bike light")
	mux := foundMux(s)

	rec := postFound(mux, slug, "10.0.0.1", url.Values{"csrf_token": {"stale"}}, nil)
	if rec.Code != http.StatusSeeOther || location(rec) != "/s/"+slug+"?reported=retry" {
		t.Errorf("stale step 1: %d %q", rec.Code, location(rec))
	}
	if body := get(mux, "/s/"+slug+"?reported=retry").Body.String(); !strings.Contains(body, "This page was open for a while") {
		t.Error("retry state lacks its note")
	}
	rec = postFound(mux, slug, "10.0.0.1", url.Values{"csrf_token": {"stale"}, "message": {"by the gate"}, "email": {"me@example.test"}}, nil)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "by the gate") || !strings.Contains(rec.Body.String(), `value="me@example.test"`) || !strings.Contains(rec.Body.String(), `name="csrf_token" value="`+testCSRF+`"`) {
		t.Errorf("stale step 2: %d, want the form back with the values and a fresh token", rec.Code)
	}
	if reports, _ := s.db.ListFoundReports(1, 10); len(reports) != 0 {
		t.Errorf("stored %d reports with a stale token", len(reports))
	}
}

// An address that is not one is reported, not dropped; nothing is stored.
func TestFoundReportBadEmail(t *testing.T) {
	s := webTestServer(t, nil)
	_, slug := addItem(t, s, "Glasses")
	mux := foundMux(s)
	step1 := postFound(mux, slug, "10.0.0.1", url.Values{}, nil)
	cookie := followupCookie(t, step1)

	rec := postFound(mux, slug, "10.0.0.1", url.Values{"report": {cookie.Value}, "message": {"at the cafe"}, "email": {"me at example"}}, nil)
	body := rec.Body.String()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad email: %d", rec.Code)
	}
	for _, want := range []string{"That does not look like an email address.", `aria-invalid="true"`, `value="me at example"`, "at the cafe", `name="report" value="` + cookie.Value + `"`} {
		if !strings.Contains(body, want) {
			t.Errorf("bad email page lacks %q", want)
		}
	}
	if reports, _ := s.db.ListFoundReports(1, 10); len(reports) != 1 || reports[0].Message != "" || reports[0].Followups != 0 {
		t.Errorf("a bad email changed the report: %+v", reports)
	}
}

// The honeypot field: a bot that fills it is told "thanks" and stores nothing.
func TestFoundReportHoneypot(t *testing.T) {
	s := webTestServer(t, nil)
	_, slug := addItem(t, s, "Wallet")
	rec := postFound(foundMux(s), slug, "10.0.0.1", url.Values{"website": {"http://spam.example"}, "message": {"buy now"}}, nil)
	if rec.Code != http.StatusSeeOther || location(rec) != "/s/"+slug+"?reported=1" {
		t.Errorf("honeypot: %d %q", rec.Code, location(rec))
	}
	if reports, _ := s.db.ListFoundReports(1, 10); len(reports) != 0 {
		t.Errorf("honeypot stored %d reports", len(reports))
	}
}

// The owner sees their own item as a finder does with ?as=guest: same card,
// a preview note, buttons that send nothing, no click counted.
func TestOwnerPreviewsTheFinderPage(t *testing.T) {
	s := webTestServer(t, nil)
	attic, _ := s.db.CreateLocation(1, "Hidden attic", "", sql.NullInt64{}, "")
	item, _ := s.db.CreateItem(1, &db.Item{Name: "Drone", SerialNumber: "SN-DRONE", Quantity: 1, Status: "Lost", LocationID: sql.NullInt64{Int64: attic.ID, Valid: true}}, nil)
	s.syncItemShortlink(1, item.ID, attic.ID)
	link, _ := s.db.GetLinkByItemID(1, item.ID)
	cookie := sessionCookie(t, s)

	rec := get(publicMux(s), "/s/"+link.Slug+"?as=guest", cookie)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("preview: %d %q", rec.Code, location(rec))
	}
	for _, want := range []string{"You are viewing this as a finder", "Drone", "Its owner has been looking for it.", "disabled>Let the owner know", `href="/s/` + link.Slug + `"`} {
		if !strings.Contains(body, want) {
			t.Errorf("preview lacks %q", want)
		}
	}
	for _, secret := range []string{"SN-DRONE", attic.Slug, "Hidden attic", "/admin/logout"} {
		if strings.Contains(body, secret) {
			t.Errorf("preview shows %q", secret)
		}
	}
	if step2 := get(publicMux(s), "/s/"+link.Slug+"?as=guest&reported=1", cookie).Body.String(); !strings.Contains(step2, "disabled>Send details") {
		t.Error("the preview of step 2 should show the details form, disabled")
	}
	if l, _ := s.db.GetLinkByItemID(1, item.ID); l.Clicks != link.Clicks {
		t.Errorf("the preview counted a click: %d → %d", link.Clicks, l.Clicks)
	}
	// Without ?as=guest the owner still goes to the item page.
	if rec := get(publicMux(s), "/s/"+link.Slug, cookie); rec.Code != http.StatusFound {
		t.Errorf("owner without ?as=guest: %d", rec.Code)
	}
	// A guest asking for ?as=guest gets the plain guest card.
	if guest := get(publicMux(s), "/s/"+link.Slug+"?as=guest").Body.String(); strings.Contains(guest, "You are viewing this as a finder") {
		t.Error("a guest got the owner's preview note")
	}
}

func TestFoundReportRejectsWhatIsNotAnActiveItem(t *testing.T) {
	s := webTestServer(t, nil)
	id, slug := addItem(t, s, "Old lamp")
	if _, err := s.db.CreateLink(1, "docs", "https://example.org/", "admin", sql.NullInt64{}); err != nil {
		t.Fatal(err)
	}
	mux := foundMux(s)

	if rec := postFound(mux, "nope00", "10.0.0.1", url.Values{}, nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown slug: %d, want 404", rec.Code)
	}
	if rec := postFound(mux, "docs", "10.0.0.2", url.Values{}, nil); rec.Code != http.StatusNotFound {
		t.Errorf("custom short link: %d, want 404", rec.Code)
	}
	_ = s.db.SoftRemoveItem(1, id)
	if rec := postFound(mux, slug, "10.0.0.3", url.Values{}, nil); rec.Code != http.StatusNotFound {
		t.Errorf("removed item: %d, want 404", rec.Code)
	}
	_ = s.db.RestoreItem(1, id)

	// No CSRF token at all: refused before anything is stored.
	req := httptest.NewRequest(http.MethodPost, "/found/"+slug, strings.NewReader("phone=1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden && rec.Code != http.StatusSeeOther {
		t.Errorf("missing CSRF token: %d", rec.Code)
	}
	if reports, _ := s.db.ListFoundReports(1, 10); len(reports) != 0 {
		t.Errorf("stored %d reports, want none", len(reports))
	}

	// With item pages private, guests cannot file reports either.
	s.cfg.Server.PublicItems = false
	_, slug2 := addItem(t, s, "New lamp")
	if rec := postFound(mux, slug2, "10.0.0.4", url.Values{}, nil); rec.Code != http.StatusNotFound {
		t.Errorf("public_items off: %d, want 404", rec.Code)
	}
}

// ---- the owner's page

func adminPost(h http.Handler, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	form.Set("csrf_token", testCSRF)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "csrf", Value: testCSRF})
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestFoundReportsPage(t *testing.T) {
	s := webTestServer(t, nil)
	mux := foundAdminMux(s)
	cookie := sessionCookie(t, s)

	// Empty: say what is missing and what to do.
	body := get(mux, "/admin/found", cookie).Body.String()
	for _, want := range []string{"No reports. One shows up here", `href="/admin/print"`, "Email is off"} {
		if !strings.Contains(body, want) {
			t.Errorf("empty page lacks %q", want)
		}
	}

	_, slugA := addItem(t, s, "Camera bag")
	_, slugB := addItem(t, s, "Tripod")
	postFound(mux, slugA, "10.0.0.1", url.Values{"message": {"at the station"}, "phone": {"+44 (20) 7946-0958"}, "email": {"finder@example.test"}}, map[string]string{"User-Agent": "UA-Phone/2"})
	postFound(mux, slugB, "10.0.0.2", url.Values{}, nil)
	reports, _ := s.db.ListFoundReports(1, 10)
	if len(reports) != 2 {
		t.Fatalf("setup: %d reports", len(reports))
	}
	tripod, bag := reports[0], reports[1]

	body = get(mux, "/admin/found", cookie).Body.String()
	for _, want := range []string{"Needs a look · 2", "Camera bag", "at the station", `href="tel:&#43;442079460958"`, `href="sms:&#43;442079460958"`,
		`href="mailto:finder@example.test?subject=About%20the%20Camera%20bag%20you%20found"`, "UA-Phone/2", "No message", "Not shared",
		`action="/admin/found/handled/`, `data-confirm="Delete for good?"`, `datetime="`} {
		if !strings.Contains(body, want) {
			t.Errorf("list lacks %q", want)
		}
	}

	// Mark the tripod handled: it moves under Handled, the bag stays first.
	rec := adminPost(mux, "/admin/found/handled/"+foundID(tripod.ID), url.Values{"handled": {"1"}}, cookie)
	if rec.Code != http.StatusSeeOther || flashOf(rec) != "success|toast.found.handled" {
		t.Errorf("mark handled: %d %q", rec.Code, flashOf(rec))
	}
	if n, _ := s.db.CountOpenFoundReports(1); n != 1 {
		t.Errorf("open reports after marking one: %d", n)
	}
	body = get(mux, "/admin/found", cookie).Body.String()
	if !strings.Contains(body, "Needs a look · 1") || !strings.Contains(body, "Handled · 1") || strings.Index(body, "Camera bag") > strings.Index(body, "Tripod") {
		t.Error("the handled report should move below the open one")
	}
	rec = adminPost(mux, "/admin/found/handled/"+foundID(tripod.ID), url.Values{"handled": {"0"}}, cookie)
	if flashOf(rec) != "info|toast.found.reopened" {
		t.Errorf("reopen: %q", flashOf(rec))
	}
	if n, _ := s.db.CountOpenFoundReports(1); n != 2 {
		t.Errorf("open reports after reopening: %d", n)
	}

	// Delete, and a report that is not there.
	if rec := adminPost(mux, "/admin/found/delete/"+foundID(bag.ID), url.Values{}, cookie); flashOf(rec) != "success|toast.found.deleted" {
		t.Errorf("delete: %q", flashOf(rec))
	}
	if rec := adminPost(mux, "/admin/found/delete/"+foundID(bag.ID), url.Values{}, cookie); flashOf(rec) != "warning|toast.found.gone" {
		t.Errorf("delete again: %q", flashOf(rec))
	}
	if rec := adminPost(mux, "/admin/found/handled/999999", url.Values{}, cookie); flashOf(rec) != "warning|toast.found.gone" {
		t.Errorf("handled on a missing report: %q", flashOf(rec))
	}

	// Finders cannot report while item pages are private: the page says so.
	s.cfg.Server.PublicItems = false
	if body := get(mux, "/admin/found", cookie).Body.String(); !strings.Contains(body, "Finders cannot report") {
		t.Error("private items: no warning")
	}
}

func foundID(n int64) string { return strconv.FormatInt(n, 10) }

// withoutScripts drops <script> blocks (the shared JSON strings every page
// carries, status words included) so a test can look at the page's own text.
func withoutScripts(body string) string {
	return scriptRe.ReplaceAllString(body, "")
}

var scriptRe = regexp.MustCompile(`(?s)<script\b.*?</script>`)

// ---- mail

func waitMail(t *testing.T, got <-chan smtptest.Message, within time.Duration) smtptest.Message {
	t.Helper()
	select {
	case msg := <-got:
		return msg
	case <-time.After(within):
		t.Fatal("no email arrived")
		return smtptest.Message{}
	}
}

func waitAllEmailed(t *testing.T, s *Server, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		reports, _ := s.db.ListFoundReports(1, 50)
		emailed := 0
		for _, r := range reports {
			if r.Emailed {
				emailed++
			}
		}
		if len(reports) == want && emailed == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d reports marked as emailed, want all %d", emailed, len(reports), want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The first report for an item is emailed at once. Reports that follow inside
// the pacing window are not dropped: one further email carries all of them as
// soon as the window ends.
func TestFoundReportEmailsAreBundledNeverDropped(t *testing.T) {
	host, port, got := smtptest.Start(t)
	s := webTestServer(t, func(c *config.Config) {
		c.Found.NotifyTo = "owner@example.test"
		c.Server.BaseURL = "https://solis.example"
	})
	s.mailer = notify.Mailer{Host: host, Port: port, From: "solis@example.test"}
	s.foundMailEvery = 500 * time.Millisecond
	_, slug := addItem(t, s, "Field recorder")
	mux := foundMux(s)

	postFound(mux, slug, "10.0.0.9", url.Values{"phone": {"555 0100"}, "email": {"finder@example.test"}, "message": {"Meet at the cafe on Main St\nafter 6 pm"}, "gps_lat": {"48.8584"}, "gps_lon": {"2.2945"}}, nil)
	msg := waitMail(t, got, 5*time.Second)
	for _, want := range []string{"Field recorder", strings.ToUpper(slug), "555 0100", "Reply-To: finder@example.test\r\n", "Email:        finder@example.test", "    Meet at the cafe on Main St\r\n    after 6 pm", "48.858400, 2.294500", "10.0.0.9", "Item page:    https://solis.example/s/" + slug, "Edit item:    https://solis.example/admin/items/edit/", "https://solis.example/admin/found"} {
		if !strings.Contains(msg.Data, want) {
			t.Errorf("email lacks %q:\n%s", want, msg.Data)
		}
	}
	if msg.To != "owner@example.test" {
		t.Errorf("recipient %q", msg.To)
	}
	waitAllEmailed(t, s, 1)

	// Two more for the same item right away: nothing is sent yet...
	postFound(mux, slug, "10.0.0.10", url.Values{"message": {"second finder here"}}, nil)
	postFound(mux, slug, "10.0.0.11", url.Values{"message": {"third finder here"}, "email": {"third@example.test"}}, nil)
	select {
	case early := <-got:
		t.Fatalf("email sent inside the pacing window: %s", early.Data)
	case <-time.After(150 * time.Millisecond):
	}
	// ...and then both arrive together.
	bundle := waitMail(t, got, 5*time.Second)
	for _, want := range []string{"2 reports about", "Report 1 of 2", "Report 2 of 2", "second finder here", "third finder here", "10.0.0.10", "10.0.0.11", "Reply-To: third@example.test\r\n"} {
		if !strings.Contains(bundle.Data, want) {
			t.Errorf("bundled email lacks %q:\n%s", want, bundle.Data)
		}
	}
	waitAllEmailed(t, s, 3)
	select {
	case extra := <-got:
		t.Fatalf("unexpected extra email: %s", extra.Data)
	case <-time.After(700 * time.Millisecond):
	}
}

// A one-tap report waits out the grace period, so the details its finder
// adds next go out in the same (single) mail. Details added after the mail
// went out are mailed as "more details".
func TestFoundMailWaitsForDetails(t *testing.T) {
	host, port, got := smtptest.Start(t)
	s := webTestServer(t, func(c *config.Config) { c.Found.NotifyTo = "owner@example.test" })
	s.mailer = notify.Mailer{Host: host, Port: port, From: "solis@example.test"}
	s.foundMailGrace = time.Hour
	s.foundMailEvery = 200 * time.Millisecond
	_, slug := addItem(t, s, "Sunglasses")
	mux := foundMux(s)

	cookie := followupCookie(t, postFound(mux, slug, "10.0.0.9", url.Values{}, nil))
	select {
	case early := <-got:
		t.Fatalf("mailed inside the grace period: %s", early.Data)
	case <-time.After(300 * time.Millisecond):
	}
	postFound(mux, slug, "10.0.0.9", url.Values{"report": {cookie.Value}, "message": {"left them at reception"}}, nil)
	msg := waitMail(t, got, 5*time.Second)
	if !strings.Contains(msg.Data, "Subject: Found: Sunglasses ("+strings.ToUpper(slug)+")\r\n") || !strings.Contains(msg.Data, "left them at reception") {
		t.Errorf("one mail with the details expected:\n%s", msg.Data)
	}
	waitAllEmailed(t, s, 1)

	// A second follow-up after the mail: "more details".
	reports, _ := s.db.ListFoundReports(1, 1)
	postFound(mux, slug, "10.0.0.9", url.Values{"report": {reports[0].FollowupToken}, "phone": {"555 0199"}}, nil)
	more := waitMail(t, got, 5*time.Second)
	if !strings.Contains(more.Data, "more details") || !strings.Contains(more.Data, "555 0199") {
		t.Errorf("follow-up mail:\n%s", more.Data)
	}
}

// Reports stored while email could not be sent (not configured yet, server
// restarted) go out on the next kick; different items get separate emails.
func TestPendingFoundReportsAreSentLater(t *testing.T) {
	s := webTestServer(t, func(c *config.Config) { c.Server.BaseURL = "https://solis.example" })
	_, slugA := addItem(t, s, "Tent")
	_, slugB := addItem(t, s, "Lantern")
	mux := foundMux(s)
	postFound(mux, slugA, "10.0.0.1", url.Values{"message": {"about the tent"}}, nil)
	postFound(mux, slugB, "10.0.0.2", url.Values{"message": {"about the lantern"}}, nil)
	if reports, _ := s.db.ListFoundReports(1, 10); len(reports) != 2 || reports[0].Emailed || reports[1].Emailed {
		t.Fatalf("setup: %+v", reports)
	}

	host, port, got := smtptest.Start(t)
	s.cfg.Found.NotifyTo = "owner@example.test"
	s.mailer = notify.Mailer{Host: host, Port: port, From: "solis@example.test"}
	s.kickFoundMail() // what Start() does

	first, second := waitMail(t, got, 5*time.Second), waitMail(t, got, 5*time.Second)
	both := first.Data + second.Data
	if !strings.Contains(both, "about the tent") || !strings.Contains(both, "about the lantern") {
		t.Errorf("pending reports were not all delivered:\n%s", both)
	}
	if strings.Contains(first.Data, "about the tent") == strings.Contains(first.Data, "about the lantern") {
		t.Errorf("each item should get its own email:\n%s", first.Data)
	}
	waitAllEmailed(t, s, 2)
}

// The daily limit stops emails, not reports.
func TestFoundMailDailyCap(t *testing.T) {
	host, port, got := smtptest.Start(t)
	s := webTestServer(t, func(c *config.Config) { c.Found.NotifyTo = "owner@example.test" })
	s.mailer = notify.Mailer{Host: host, Port: port, From: "solis@example.test"}
	s.foundMailDailyCap = 1
	_, slugA := addItem(t, s, "Kettle")
	_, slugB := addItem(t, s, "Toaster")
	mux := foundMux(s)

	postFound(mux, slugA, "10.0.0.1", url.Values{}, nil)
	waitMail(t, got, 5*time.Second)
	postFound(mux, slugB, "10.0.0.2", url.Values{}, nil)
	select {
	case msg := <-got:
		t.Fatalf("email sent beyond the daily limit: %s", msg.Data)
	case <-time.After(400 * time.Millisecond):
	}
	if reports, _ := s.db.ListFoundReports(1, 10); len(reports) != 2 {
		t.Errorf("stored %d reports, want 2", len(reports))
	}
}

// ---- helpers

// Only a single plain address is accepted: it is stored, shown and used as
// the Reply-To header of the notification.
func TestCleanEmailAndMessage(t *testing.T) {
	for in, want := range map[string]string{
		"finder@example.test":                   "finder@example.test",
		" a.b+tag@mail.example.co ":             "a.b+tag@mail.example.co",
		"":                                      "",
		"not-an-email":                          "",
		"a@b":                                   "",
		"a@example.test, b@example.test":        "",
		"Name <a@example.test>":                 "",
		"a@example.test\r\nBcc: x@example.test": "",
		"a@example.test\nBcc: x@example.test":   "",
		"a b@example.test":                      "",
		strings.Repeat("a", 65) + "@example.test": "",
	} {
		if got := cleanEmail(in); got != want {
			t.Errorf("cleanEmail(%q) = %q, want %q", in, got, want)
		}
	}
	if got := cleanMessage(strings.Repeat("x", 700), 600); len(got) != 600 {
		t.Errorf("message not capped: %d characters", len(got))
	}
	if got := cleanMessage("  \n\n hello \n", 600); got != "hello" {
		t.Errorf("message not trimmed: %q", got)
	}
}

func TestContactPartsAndTelHref(t *testing.T) {
	parts := contactParts("Mail lost@example.com or call +1 (555) 010-0199, ask for Sam")
	var got []string
	for _, p := range parts {
		got = append(got, p.Text+"|"+string(p.Href))
	}
	want := []string{"Mail |", "lost@example.com|mailto:lost@example.com", " or call |", "+1 (555) 010-0199|tel:+15550100199", ", ask for Sam|"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("contactParts:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if parts := contactParts("Front desk, room 12"); len(parts) != 1 || parts[0].Href != "" {
		t.Errorf("plain text: %+v", parts)
	}
	if contactParts("  ") != nil {
		t.Error("empty contact should give no parts")
	}
	for in, want := range map[string]string{"+1 (555) 123-4567": "+15551234567", "0044 20 7946": "0044207946", "12": "", "abc": "", "5+5+5": "555"} {
		if got := telHref(in); got != want {
			t.Errorf("telHref(%q) = %q, want %q", in, got, want)
		}
	}
}
