package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"Solis/internal/cfaccess"
	"Solis/internal/db"
	"Solis/internal/httpguard"
)

// sessionStore keeps admin sessions in memory: each token belongs to one
// user until it expires. A restart signs everyone out.
type sessionStore struct {
	mu       sync.RWMutex
	sessions map[string]session
	ttl      time.Duration
}

type session struct {
	userID int64
	expiry time.Time
}

func newSessionStore(ttl time.Duration) *sessionStore {
	s := &sessionStore{
		sessions: make(map[string]session),
		ttl:      ttl,
	}
	go s.cleanup()
	return s
}

func (s *sessionStore) cleanup() {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for range ticker.C {
		s.mu.Lock()
		now := time.Now()
		for token, sess := range s.sessions {
			if now.After(sess.expiry) {
				delete(s.sessions, token)
			}
		}
		s.mu.Unlock()
	}
}

// Create starts a session for the user and returns its token.
func (s *sessionStore) Create(userID int64) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := hex.EncodeToString(b)
	s.mu.Lock()
	s.sessions[token] = session{userID: userID, expiry: time.Now().Add(s.ttl)}
	s.mu.Unlock()
	return token, nil
}

// User returns the user a live session belongs to.
func (s *sessionStore) User(token string) (int64, bool) {
	s.mu.RLock()
	sess, ok := s.sessions[token]
	s.mu.RUnlock()
	if !ok {
		return 0, false
	}
	if time.Now().After(sess.expiry) {
		s.mu.Lock()
		delete(s.sessions, token)
		s.mu.Unlock()
		return 0, false
	}
	return sess.userID, true
}

func (s *sessionStore) Valid(token string) bool {
	_, ok := s.User(token)
	return ok
}

func (s *sessionStore) Delete(token string) {
	s.mu.Lock()
	delete(s.sessions, token)
	s.mu.Unlock()
}

type userContextKey struct{}

// currentUser is the signed-in user of a request that went through
// requireAuth. Handlers behind requireAuth can rely on it being set.
func currentUser(r *http.Request) *db.User {
	u, _ := r.Context().Value(userContextKey{}).(*db.User)
	return u
}

// uid is the signed-in user's id; every database call of an admin handler
// passes it, so nothing of another user is ever read or written.
func uid(r *http.Request) int64 {
	if u := currentUser(r); u != nil {
		return u.ID
	}
	// requireAuth always sets the user; an id no row has keeps a mistake
	// from ever reaching anybody's data.
	return -1
}

func withUser(r *http.Request, u *db.User) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), userContextKey{}, u))
}

// sessionUser returns the user of the request's session cookie, or nil.
func (srv *Server) sessionUser(r *http.Request) *db.User {
	cookie, err := r.Cookie("session")
	if err != nil {
		return nil
	}
	id, ok := srv.sessions.User(cookie.Value)
	if !ok {
		return nil
	}
	u, err := srv.db.GetUser(id)
	if err != nil {
		return nil
	}
	return u
}

// requireAuth lets a request through only for a signed-in user, and puts
// that user in its context (currentUser, uid).
func (srv *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, refused := srv.accessSignIn(w, r)
		if refused {
			return
		}
		if u == nil {
			u = srv.sessionUser(r)
		}
		if u == nil {
			// A script asking for JSON gets a JSON refusal it can show.
			if strings.Contains(r.Header.Get("Accept"), "application/json") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": translatorFor(defaultLang).T("api.signed_out"), "code": "session"})
				return
			}
			// A page asks for the sign-in and comes back to itself after it.
			target := "/admin/login"
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				if next := safeNext(r.URL.RequestURI()); next != "" && next != "/admin" {
					target += "?next=" + url.QueryEscape(next)
				}
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
		next(w, withUser(r, u))
	}
}

// requireOwner refuses everyone but the owner: for settings that are
// global, such as the short-link length.
func (srv *Server) requireOwner(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !currentUser(r).IsOwner() {
			http.Error(w, "Only the owner can change this setting.", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func (s *Server) csrfToken(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie("csrf"); err == nil && len(c.Value) == 64 {
		return c.Value
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		// Never issue a predictable token; fail closed with an empty token
		// that can never match a submitted value.
		return ""
	}
	token := hex.EncodeToString(b)
	// HttpOnly is safe here: the frontend reads the token from the page's
	// <meta name="csrf-token"> tag, never from the cookie itself.
	http.SetCookie(w, &http.Cookie{
		Name:     "csrf",
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.isHTTPS(),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   86400,
	})
	return token
}

func verifyCSRF(r *http.Request) bool {
	cookie, err := r.Cookie("csrf")
	// Require a full-length token: an empty or truncated cookie must never
	// "match" an empty/missing form field.
	if err != nil || len(cookie.Value) != 64 {
		return false
	}

	// 1. Verify via form value
	formToken := r.FormValue("csrf_token")
	if subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(formToken)) == 1 {
		return true
	}

	// 2. Verify via the X-CSRF-Token header (fetch calls: Lucio.api, Solis.post)
	headerToken := r.Header.Get("X-CSRF-Token")
	return subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(headerToken)) == 1
}

func (srv *Server) requireCSRF(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !verifyCSRF(r) {
			http.Error(w, "Invalid CSRF token", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

// clientIP returns the client IP for rate limiting and logs, using the
// server's proxy settings (see httpguard.ClientIP).
func (srv *Server) clientIP(r *http.Request) string {
	hops := 0
	if srv.cfg.Server.TrustProxy {
		hops = srv.cfg.Server.ProxyHops
		if hops < 1 {
			hops = 1
		}
	}
	return httpguard.ClientIP(r, hops)
}

// isAuthenticated reports whether the request carries a valid session of
// any user. Whether that user may see a given thing is a separate question
// (viewerOwns).
func (srv *Server) isAuthenticated(r *http.Request) bool {
	return srv.sessionUser(r) != nil
}

// viewerOwns reports whether the request's signed-in user is ownerID. A
// public page shows its admin view only then; anyone else, signed in or
// not, gets the guest view.
func (srv *Server) viewerOwns(r *http.Request, ownerID int64) bool {
	u := srv.sessionUser(r)
	return u != nil && u.ID == ownerID
}

// limitUpload prepares a multipart upload request: it caps the body at the
// configured upload size, extends the short global timeouts, and parses the
// form with a small in-memory budget so large files spill to temp files.
//
// It must wrap requireCSRF, not the other way round: requireCSRF reads a form
// value, which would otherwise parse the whole body first with no size cap at
// all and with Go's default 32 MB in-memory budget.
func (srv *Server) limitUpload(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		maxBytes := srv.cfg.Upload.MaxSize*1024*1024 + 1<<20 // files + form fields
		r.Body = http.MaxBytesReader(w, r.Body, maxBytes)

		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now().Add(120 * time.Second))
		_ = rc.SetWriteDeadline(time.Now().Add(120 * time.Second))

		if err := r.ParseMultipartForm(4 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				srv.uploadTooBig(w, r)
			} else {
				http.Error(w, "Invalid upload", http.StatusBadRequest)
			}
			return
		}
		next(w, r)
	}
}

// uploadTooBig sends an item form whose files are over [upload] max_size_mb
// back to the form (a GET of the same path) with a toast, instead of a bare
// 413 page. What was typed is lost; the toast says why.
func (srv *Server) uploadTooBig(w http.ResponseWriter, r *http.Request) {
	srv.flash(w, flashDanger, "toast.item.upload_too_big", strconv.FormatInt(srv.cfg.Upload.MaxSize, 10))
	http.Redirect(w, r, r.URL.Path, http.StatusSeeOther)
}

// isUploadRoute matches the item forms, which carry file uploads and get
// their (larger) body cap from limitUpload instead of the global one.
func isUploadRoute(r *http.Request) bool {
	return r.URL.Path == "/admin/items/new" || strings.HasPrefix(r.URL.Path, "/admin/items/edit/")
}

// userForAccessEmail maps an email Cloudflare Access has verified to a
// user. With [[users]] in the config the email must be one of them (case
// does not matter); without, there is only the owner, as before users.
// nil means the email is not a user here.
func (srv *Server) userForAccessEmail(email string) *db.User {
	if len(srv.cfg.Users) == 0 {
		u, err := srv.db.GetUser(db.OwnerID)
		if err != nil {
			return nil
		}
		return u
	}
	listed := false
	for _, entry := range srv.cfg.Users {
		if strings.EqualFold(strings.TrimSpace(entry.Email), strings.TrimSpace(email)) {
			listed = true
			break
		}
	}
	if !listed {
		return nil
	}
	u, err := srv.db.GetUserByEmail(email)
	if err != nil {
		return nil
	}
	return u
}

// accessSignIn signs the visitor in when Cloudflare Access sent a valid
// token for an allowed email (see [admin.cloudflare_access]) that belongs to
// a user. A valid token is authoritative: if the browser's session belongs
// to someone else, it is replaced. It returns the signed-in user, or nil
// when Access said nothing usable (no token, a bad one, not configured). An
// email that passes Access but is no user here is refused with a 403
// (refused = true, the response is written).
func (srv *Server) accessSignIn(w http.ResponseWriter, r *http.Request) (u *db.User, refused bool) {
	if srv.access == nil || r.Header.Get(cfaccess.Header) == "" {
		return nil, false
	}
	email, err := srv.access.Email(r)
	if err != nil {
		log.Printf("cloudflare access sign-in refused from %s: %v", srv.clientIP(r), err)
		return nil, false
	}
	u = srv.userForAccessEmail(email)
	if u == nil {
		log.Printf("cloudflare access sign-in refused from %s: %s is not a user of this Solis", srv.clientIP(r), email)
		http.Error(w, "Your account is not set up on this Solis. Ask its owner to add you.", http.StatusForbidden)
		return nil, true
	}
	if current := srv.sessionUser(r); current != nil && current.ID == u.ID {
		return u, false
	}
	token, err := srv.sessions.Create(u.ID)
	if err != nil {
		return nil, false
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "session",
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   srv.isHTTPS(),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(time.Duration(srv.cfg.Admin.SessionHours) * time.Hour / time.Second),
	})
	replaceSessionCookie(r, token)
	log.Printf("admin login ok via cloudflare access (%s, user %d) from %s", email, u.ID, srv.clientIP(r))
	return u, false
}

// replaceSessionCookie makes the rest of this request see the new session.
func replaceSessionCookie(r *http.Request, token string) {
	var kept []string
	for _, c := range r.Cookies() {
		if c.Name != "session" {
			kept = append(kept, c.String())
		}
	}
	kept = append(kept, (&http.Cookie{Name: "session", Value: token}).String())
	r.Header.Set("Cookie", strings.Join(kept, "; "))
}
