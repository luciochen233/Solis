package server

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"Solis/internal/i18n"
)

// ---------------------------------------------------------------------------
// Rendering a page
// ---------------------------------------------------------------------------

// render renders a page with status 200. See renderStatus.
func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, data PageData) {
	s.renderStatus(w, r, http.StatusOK, name, data)
}

// renderStatus fills the shell fields of data (language, the signed-in user,
// the found-report count, a pending toast), then renders the page with status.
// Never call w.WriteHeader before it: the toast's cookie is cleared here, and
// a header after WriteHeader would be lost.
func (s *Server) renderStatus(w http.ResponseWriter, r *http.Request, status int, name string, data PageData) {
	if !data.GuestView {
		data.CurrentUser = s.sessionUser(r)
	}
	data.IsAuthenticated = data.CurrentUser != nil
	data.IsOwner = data.CurrentUser.IsOwner()
	data.GuestLocations = s.cfg.Server.PublicLocations
	data.LabelPrinting = data.IsAuthenticated && len(s.labels) > 0

	// Signed-in pages speak the configured language; guest pages (a finder
	// who scanned a label, the sign-in page, a guest 404) speak the visitor's.
	lang := s.i18n.Lang()
	if !data.IsAuthenticated {
		lang = s.langFor(r)
		w.Header().Add("Vary", "Accept-Language")
	}
	data.Lang = lang
	tr := translatorFor(lang)

	if data.IsAuthenticated {
		if n, err := s.db.CountOpenFoundReports(data.CurrentUser.ID); err == nil {
			data.FoundCount = n
		}
	}
	if data.Toast == "" {
		if f, ok := s.takeFlash(w, r); ok {
			data.Toast = tr.TF(f.key, f.args...)
			data.ToastClass = "s-" + f.kind
		}
	}
	if data.Toast != "" && data.ToastClass == "" {
		data.ToastClass = "s-success"
	}

	var buf bytes.Buffer
	if err := renderTemplate(&buf, lang, name, data); err != nil {
		log.Printf("Template execution error for %s: %v", name, err)
		http.Error(w, "Template execution error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// render404 serves the 404 page: inside the sidebar shell for a signed-in
// visitor, in the guest shell (in the visitor's language) for everyone else.
func (s *Server) render404(w http.ResponseWriter, r *http.Request) {
	csrf := s.csrfToken(w, r)
	s.renderStatus(w, r, http.StatusNotFound, "404.html", PageData{CSRFToken: csrf})
}

// ---------------------------------------------------------------------------
// Language of a request
// ---------------------------------------------------------------------------

// langFor picks the language for a guest page: ?lang=, then a posted lang
// field (already parsed; carried as &lang= in a POST's redirect), then the
// first en or zh in Accept-Language (by q), then [server] language.
func (s *Server) langFor(r *http.Request) string {
	if l := knownLang(r.URL.Query().Get("lang")); l != "" {
		return l
	}
	if r.PostForm != nil {
		if l := knownLang(r.PostForm.Get("lang")); l != "" {
			return l
		}
	}
	if l := acceptLanguage(r.Header.Get("Accept-Language")); l != "" {
		return l
	}
	return s.i18n.Lang()
}

// knownLang returns the language code if Solis has it ("zh-CN" → "zh"), else "".
func knownLang(tag string) string {
	tag = strings.ToLower(strings.TrimSpace(tag))
	if tag == "" {
		return ""
	}
	base := strings.SplitN(strings.SplitN(tag, "-", 2)[0], "_", 2)[0]
	for _, l := range i18n.Languages() {
		if l == base {
			return l
		}
	}
	return ""
}

// acceptLanguage returns the known language with the highest q in an
// Accept-Language header (the first one on a tie), or "".
func acceptLanguage(header string) string {
	best, bestQ := "", -1.0
	for _, part := range strings.Split(header, ",") {
		fields := strings.Split(strings.TrimSpace(part), ";")
		lang := knownLang(fields[0])
		if lang == "" {
			continue
		}
		q := 1.0
		for _, f := range fields[1:] {
			f = strings.TrimSpace(f)
			if strings.HasPrefix(f, "q=") {
				if v, err := strconv.ParseFloat(f[2:], 64); err == nil {
					q = v
				}
			}
		}
		if q > bestQ && q > 0 {
			best, bestQ = lang, q
		}
	}
	return best
}

// ---------------------------------------------------------------------------
// Toasts after a redirect: the flash cookie
// ---------------------------------------------------------------------------

const flashCookie = "solis_flash"

// Toast kinds, as s.flash takes them (the toast gets class "s-<kind>").
const (
	flashSuccess = "success"
	flashDanger  = "danger"
	flashInfo    = "info"
	flashWarning = "warning"
)

type flashMsg struct {
	kind, key string
	args      []string
}

// flash queues a toast for the next page this browser renders, usually the
// target of the redirect that follows:
//
//	s.flash(w, flashSuccess, "toast.item.saved")
//	s.flash(w, flashDanger, "toast.location.grid_shrink", "3")
//	http.Redirect(w, r, "/admin/items", http.StatusSeeOther)
//
// key is an i18n key under toast.* (every language must have it); args fill
// its %s in order. The text never travels in the URL, so a link cannot make
// the admin pages say something, and a reload does not repeat it.
func (s *Server) flash(w http.ResponseWriter, kind, key string, args ...string) {
	switch kind {
	case flashSuccess, flashDanger, flashInfo, flashWarning:
	default:
		kind = flashInfo
	}
	parts := []string{kind, key}
	parts = append(parts, args...)
	for i := range parts {
		parts[i] = url.QueryEscape(parts[i])
	}
	http.SetCookie(w, &http.Cookie{
		Name:     flashCookie,
		Value:    strings.Join(parts, "|"),
		Path:     "/",
		HttpOnly: true,
		Secure:   s.isHTTPS(),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   60,
	})
}

// takeFlash reads the pending toast, if any, and clears the cookie. Only keys
// under toast.* are honoured, so the cookie cannot make a page say anything
// the app does not already say.
func (s *Server) takeFlash(w http.ResponseWriter, r *http.Request) (flashMsg, bool) {
	c, err := r.Cookie(flashCookie)
	if err != nil || c.Value == "" {
		return flashMsg{}, false
	}
	http.SetCookie(w, &http.Cookie{Name: flashCookie, Value: "", Path: "/", HttpOnly: true, Secure: s.isHTTPS(), SameSite: http.SameSiteLaxMode, MaxAge: -1})
	parts := strings.Split(c.Value, "|")
	for i := range parts {
		v, err := url.QueryUnescape(parts[i])
		if err != nil {
			return flashMsg{}, false
		}
		parts[i] = v
	}
	if len(parts) < 2 || !strings.HasPrefix(parts[1], "toast.") || len(parts) > 6 {
		return flashMsg{}, false
	}
	switch parts[0] {
	case flashSuccess, flashDanger, flashInfo, flashWarning:
	default:
		return flashMsg{}, false
	}
	if !translatorFor(defaultLang).Has(parts[1]) {
		return flashMsg{}, false
	}
	for i, a := range parts[2:] {
		parts[2+i] = cleanText(a, 200)
	}
	return flashMsg{kind: parts[0], key: parts[1], args: parts[2:]}, true
}

// The database and slug packages answer with English errors. These turn the
// ones a person can act on into toast keys; anything else gets a generic key
// and the detail goes to the log.

// gridErrorToast is for SetLocationGrid.
func gridErrorToast(err error) (string, []string) {
	var n int
	if _, scanErr := fmt.Sscanf(err.Error(), "cannot shrink container array: %d drawer(s)", &n); scanErr == nil {
		return "toast.location.grid_shrink", []string{strconv.Itoa(n)}
	}
	log.Printf("drawer grid: %v", err)
	return "toast.location.grid_failed", nil
}

// drawerErrorToast is for CreateDrawer.
func drawerErrorToast(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "not a container array"):
		return "toast.drawer.not_array"
	case strings.Contains(msg, "out of bounds"):
		return "toast.drawer.out_of_bounds"
	case strings.Contains(msg, "already occupied"):
		return "toast.drawer.occupied"
	}
	log.Printf("drawer: %v", err)
	return "toast.drawer.failed"
}

// slugErrorToast is for slug.Validate.
func slugErrorToast(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "empty"):
		return "toast.link.slug_empty"
	case strings.Contains(msg, "too long"):
		return "toast.link.slug_too_long"
	case strings.Contains(msg, "can only contain"):
		return "toast.link.slug_chars"
	case strings.Contains(msg, "reserved"):
		return "toast.link.slug_reserved"
	}
	log.Printf("slug: %v", err)
	return "toast.link.slug_invalid"
}
