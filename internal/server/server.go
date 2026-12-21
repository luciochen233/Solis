package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"Solis/internal/config"
	"Solis/internal/db"
	"Solis/internal/httpguard"
	"Solis/internal/i18n"
	"Solis/internal/notify"
	"Solis/internal/shortlink"
)

type Server struct {
	cfg      *config.Config
	db       *db.DB
	sessions *sessionStore
	// access checks Access tokens on /admin; nil when not configured.
	access accessChecker
	// mcpAccess checks Access tokens on /mcp; nil when not configured.
	mcpAccess accessChecker
	// authLimiter throttles credential attempts (admin login, MCP basic auth)
	// per client IP; pwGate bounds concurrent bcrypt work.
	authLimiter *httpguard.RateLimiter
	pwGate      *httpguard.PasswordGate
	// Found-item reports are public: these bound how many one address and
	// everyone together can store, and how many emails one item can trigger.
	foundIPLimiter  *httpguard.RateLimiter
	foundAllLimiter *httpguard.RateLimiter
	// foundMoreLimiter paces the details a finder adds to a report (step 2
	// of the finder's page); nil means unpaced.
	foundMoreLimiter *httpguard.RateLimiter
	// Notification pacing (see found_mail.go); zero values mean the defaults.
	foundMailEvery    time.Duration
	foundMailDailyCap int
	// foundMailGrace holds a new report back from mail this long, so the
	// details its finder adds next go out in the same mail; 0 = none.
	foundMailGrace time.Duration
	foundMail      foundMailState
	mailer         notify.Mailer
	// glimmer is set when item QR codes should use Glimmer short links
	// ([shortlinks] provider = "glimmer"); nil means the built-in /s/ links.
	glimmer *shortlink.Glimmer
	// labels are the label services item labels can be printed on
	// ([[labels.targets]]); empty means label printing is off.
	labels []*labelTarget
	// How long print_item_label watches its jobs and how often it looks;
	// zero values mean the defaults (see mcp_labels.go).
	labelJobWait time.Duration
	labelJobPoll time.Duration
	// labelJobs remembers who started which print job (labels.go).
	labelJobs labelJobOwners
	catalog   []config.CatalogCategory
	i18n      *i18n.Translator
}

func New(cfg *config.Config, database *db.DB) *Server {
	ttl := time.Duration(cfg.Admin.SessionHours) * time.Hour
	cat, err := config.LoadCatalog("catalog.json")
	if err != nil {
		log.Printf("Warning: failed to load catalog.json: %v. Using empty catalog.", err)
		cat = []config.CatalogCategory{}
	}

	translator, err := i18n.New(cfg.Server.Language)
	if err != nil {
		log.Printf("Warning: failed to load locale %q: %v. Falling back to English.", cfg.Server.Language, err)
		translator, _ = i18n.New("en")
	}

	var glimmer *shortlink.Glimmer
	if cfg.Shortlinks.Provider == "glimmer" {
		glimmer = shortlink.NewGlimmer(cfg.Shortlinks.GlimmerURL, cfg.Shortlinks.GlimmerAPIKey)
	}

	return &Server{
		glimmer:     glimmer,
		labels:      newLabelTargets(cfg.Labels),
		cfg:         cfg,
		access:      newAccessChecker(cfg.Admin.CloudflareAccess),
		mcpAccess:   newAccessChecker(cfg.MCP.CloudflareAccess),
		db:          database,
		sessions:    newSessionStore(ttl),
		authLimiter: httpguard.NewRateLimiter(2 * time.Second),
		pwGate:      httpguard.NewPasswordGate(runtime.NumCPU()),

		foundIPLimiter:   httpguard.NewRateLimiter(time.Minute),
		foundAllLimiter:  httpguard.NewRateLimiter(3 * time.Second),
		foundMoreLimiter: httpguard.NewRateLimiter(10 * time.Second),
		foundMailGrace:   defaultFoundMailGrace,
		mailer: notify.Mailer{
			Host:     cfg.SMTP.Host,
			Port:     cfg.SMTP.Port,
			Username: cfg.SMTP.Username,
			Password: cfg.SMTP.Password,
			From:     cfg.SMTP.From,
		},
		catalog: cat,
		i18n:    translator,
	}
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		if s.isHTTPS() {
			w.Header().Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		}

		w.Header().Set("Content-Security-Policy", cspCurrent)
		// The strict policy the redesign moves to, reported (browser console)
		// but not enforced until every page is migrated (DECISIONS.md).
		w.Header().Set("Content-Security-Policy-Report-Only", cspStrict)

		next.ServeHTTP(w, r)
	})
}

// cspCurrent is the enforced policy: it still allows inline script and style
// for the pages that are not migrated yet.
const cspCurrent = "default-src 'self'; " +
	"script-src 'self' 'unsafe-inline'; " +
	"style-src 'self' 'unsafe-inline'; " +
	"font-src 'self'; " +
	"img-src 'self' data:; " +
	"connect-src 'self'; " +
	"object-src 'none'; " +
	"base-uri 'none'; " +
	"form-action 'self'; " +
	"frame-ancestors 'none'"

// cspStrict is the target: no inline code at all. data: images stay for the
// item page's label picture (labelface.js); blob: is not allowed.
const cspStrict = "default-src 'none'; " +
	"script-src 'self'; " +
	"style-src 'self'; " +
	"font-src 'self'; " +
	"img-src 'self' data:; " +
	"connect-src 'self'; " +
	"manifest-src 'self'; " +
	"form-action 'self'; " +
	"base-uri 'none'; " +
	"frame-ancestors 'none'; " +
	"object-src 'none'"

func (s *Server) isHTTPS() bool {
	return strings.HasPrefix(s.cfg.Server.BaseURL, "https")
}

// lowercasePath normalises URL paths to lowercase so that short links (and the
// upper-case URLs encoded in QR labels) are case-insensitive. Admin, uploads,
// and static routes are excluded to preserve asset names.
func lowercasePath(next http.Handler) http.Handler {
	return httpguard.LowercasePath(next, "/static/", "/admin", "/uploads/")
}

func (s *Server) Start() error {
	initTemplates(s.i18n)

	// Deliver any found-item reports that were stored but not emailed yet
	// (for example because the server restarted in between).
	s.kickFoundMail()

	// Ensure upload directory exists
	if err := os.MkdirAll(s.cfg.Upload.Dir, 0755); err != nil {
		return fmt.Errorf("creating upload directory: %w", err)
	}

	mux := s.routes()

	// Middleware chain (outermost first):
	//   LimitConcurrency — cap in-flight requests
	//   LimitBody        — 1 MB cap on ordinary POST bodies (uploads: limitUpload)
	//   lowercasePath    — normalise case for QR URLs
	//   securityHeaders  — CSP + hardening headers
	//   CrossOriginGuard — reject cross-origin state-changing browser requests
	const maxBodyBytes = 1 << 20
	handler := httpguard.LimitConcurrency(s.cfg.Server.MaxConcurrent,
		httpguard.LimitBody(maxBodyBytes, isUploadRoute,
			lowercasePath(s.securityHeaders(
				httpguard.CrossOriginGuard(s.cfg.Server.BaseURL, mux)))))

	// Empty host = all interfaces. Behind a reverse proxy set server.host to
	// 127.0.0.1 so the app (and its trust in X-Forwarded-For) is only
	// reachable through the proxy.
	addr := net.JoinHostPort(s.cfg.Server.Host, strconv.Itoa(s.cfg.Server.Port))
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadTimeout:       s.cfg.Server.ReadTimeoutDuration(),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      s.cfg.Server.WriteTimeoutDuration(),
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 16, // 64 KB
	}

	log.Printf("Solis listening on %s (Base URL: %s)", addr, s.cfg.Server.BaseURL)

	// Graceful shutdown: on SIGINT/SIGTERM stop accepting connections and let
	// in-flight requests drain, so the deferred database close in main runs
	// instead of the process being killed mid-write.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		log.Printf("Shutting down...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return nil
	}
}

// routeMux is an http.ServeMux that remembers its patterns, so a test can
// go through every route (multiuser_test.go checks each one keeps users
// apart, and fails for a route it has no case for).
type routeMux struct {
	*http.ServeMux
	patterns []string
}

func (m *routeMux) Handle(pattern string, handler http.Handler) {
	m.patterns = append(m.patterns, pattern)
	m.ServeMux.Handle(pattern, handler)
}

func (m *routeMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	m.patterns = append(m.patterns, pattern)
	m.ServeMux.HandleFunc(pattern, handler)
}

// routes registers every route of the app.
func (s *Server) routes() *routeMux {
	mux := &routeMux{ServeMux: http.NewServeMux()}

	// 1. Embedded static files (cache headers by content hash: assets.go)
	mux.Handle("GET /static/", staticHandler())

	// 2. Safe Uploads Serving
	mux.HandleFunc("GET /uploads/", s.handleServeUploads)

	// 3. Root redirect to Admin panel
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin", http.StatusSeeOther)
	})

	// 4. Short Slug Redirect Handler
	mux.HandleFunc("GET /s/{slug}", s.handleShortRedirect)
	mux.HandleFunc("GET /S/{slug}", s.handleShortRedirect)

	// 5. Authentication handlers
	mux.HandleFunc("GET /admin/login", s.handleLoginPage)
	mux.HandleFunc("POST /admin/login", s.handleLogin)
	mux.HandleFunc("POST /admin/logout", s.requireAuth(s.requireCSRF(s.handleLogout)))

	// 6. Home and the items (assets) list
	mux.HandleFunc("GET /admin", s.requireAuth(s.handleAdminHome))
	mux.HandleFunc("GET /admin/items", s.requireAuth(s.handleAdminItems))
	mux.HandleFunc("GET /admin/items/new", s.requireAuth(s.handleItemNew))
	mux.HandleFunc("POST /admin/items/new", s.requireAuth(s.limitUpload(s.requireCSRF(s.handleItemCreate))))
	mux.HandleFunc("GET /admin/items/edit/{id}", s.requireAuth(s.handleItemEdit))
	mux.HandleFunc("POST /admin/items/edit/{id}", s.requireAuth(s.limitUpload(s.requireCSRF(s.handleItemSave))))
	mux.HandleFunc("POST /admin/items/delete/{id}", s.requireAuth(s.requireCSRF(s.handleItemRemove)))
	mux.HandleFunc("POST /admin/items/remove/{id}", s.requireAuth(s.requireCSRF(s.handleItemRemove)))
	mux.HandleFunc("POST /admin/items/archive/{id}", s.requireAuth(s.requireCSRF(s.handleItemArchive)))
	mux.HandleFunc("POST /admin/items/restore/{id}", s.requireAuth(s.requireCSRF(s.handleItemRestore)))
	mux.HandleFunc("POST /admin/items/permanent-delete/{id}", s.requireAuth(s.requireCSRF(s.handleItemPermanentDelete)))

	// 7. Admin locations management
	mux.HandleFunc("GET /admin/locations", s.requireAuth(s.handleAdminLocations))
	mux.HandleFunc("GET /admin/locations/edit/{id}", s.requireAuth(s.handleLocationEditPage))
	mux.HandleFunc("POST /admin/locations/new", s.requireAuth(s.requireCSRF(s.handleLocationCreate)))
	mux.HandleFunc("POST /admin/locations/edit/{id}", s.requireAuth(s.requireCSRF(s.handleLocationEdit)))
	mux.HandleFunc("POST /admin/locations/delete/{id}", s.requireAuth(s.requireCSRF(s.handleLocationRemove)))
	mux.HandleFunc("POST /admin/locations/remove/{id}", s.requireAuth(s.requireCSRF(s.handleLocationRemove)))
	mux.HandleFunc("POST /admin/locations/archive/{id}", s.requireAuth(s.requireCSRF(s.handleLocationArchive)))
	mux.HandleFunc("POST /admin/locations/restore/{id}", s.requireAuth(s.requireCSRF(s.handleLocationRestore)))
	mux.HandleFunc("POST /admin/locations/permanent-delete/{id}", s.requireAuth(s.requireCSRF(s.handleLocationPermanentDelete)))

	// 7b. Container array drawer management
	mux.HandleFunc("POST /admin/drawers/new", s.requireAuth(s.requireCSRF(s.handleDrawerCreate)))
	mux.HandleFunc("POST /admin/drawers/edit/{id}", s.requireAuth(s.requireCSRF(s.handleDrawerEdit)))
	mux.HandleFunc("POST /admin/drawers/remove/{id}", s.requireAuth(s.requireCSRF(s.handleDrawerRemove)))
	mux.HandleFunc("POST /admin/drawers/move", s.requireAuth(s.requireCSRF(s.handleDrawerMove)))
	mux.HandleFunc("POST /admin/drawers/place", s.requireAuth(s.requireCSRF(s.handleDrawerPlace)))

	// 8. Admin tags management
	mux.HandleFunc("GET /admin/tags", s.requireAuth(s.handleAdminTags))
	mux.HandleFunc("POST /admin/tags/new", s.requireAuth(s.requireCSRF(s.handleTagCreate)))
	mux.HandleFunc("POST /admin/tags/edit/{id}", s.requireAuth(s.requireCSRF(s.handleTagEdit)))
	mux.HandleFunc("POST /admin/tags/delete/{id}", s.requireAuth(s.requireCSRF(s.handleTagRemove)))
	mux.HandleFunc("POST /admin/tags/remove/{id}", s.requireAuth(s.requireCSRF(s.handleTagRemove)))
	mux.HandleFunc("POST /admin/tags/archive/{id}", s.requireAuth(s.requireCSRF(s.handleTagArchive)))
	mux.HandleFunc("POST /admin/tags/restore/{id}", s.requireAuth(s.requireCSRF(s.handleTagRestore)))
	mux.HandleFunc("POST /admin/tags/permanent-delete/{id}", s.requireAuth(s.requireCSRF(s.handleTagPermanentDelete)))

	// 9. Admin custom shortlinks manager
	s.loadStoredSettings() // the stored slug length (labels_page.go)
	mux.HandleFunc("GET /admin/shortener", s.requireAuth(s.handleAdminShortener))
	mux.HandleFunc("POST /admin/shortener/new", s.requireAuth(s.requireCSRF(s.handleLinkCreate)))
	mux.HandleFunc("POST /admin/shortener/edit/{id}", s.requireAuth(s.requireCSRF(s.handleLinkSave)))
	mux.HandleFunc("POST /admin/shortener/delete/{id}", s.requireAuth(s.requireCSRF(s.handleLinkRemove)))
	mux.HandleFunc("POST /admin/shortener/remove/{id}", s.requireAuth(s.requireCSRF(s.handleLinkRemove)))
	mux.HandleFunc("POST /admin/shortener/archive/{id}", s.requireAuth(s.requireCSRF(s.handleLinkArchive)))
	mux.HandleFunc("POST /admin/shortener/restore/{id}", s.requireAuth(s.requireCSRF(s.handleLinkRestore)))
	mux.HandleFunc("POST /admin/shortener/permanent-delete/{id}", s.requireAuth(s.requireCSRF(s.handleLinkPermanentDelete)))
	// A global setting: the owner's alone.
	mux.HandleFunc("POST /admin/shortener/slug-length", s.requireAuth(s.requireOwner(s.requireCSRF(s.handleSlugLengthUpdate))))

	// 10. QR & Labels
	mux.HandleFunc("GET /admin/qr/{slug}", s.requireAuth(s.handleQR))
	mux.HandleFunc("GET /admin/print", s.requireAuth(s.handlePrintLabels))

	// 10a. Label printing on a label service (the dialog in labels.js)
	if len(s.labels) > 0 {
		mux.HandleFunc("GET /admin/labels/describe", s.requireAuth(s.labelDeadline(s.handleLabelDescribe)))
		mux.HandleFunc("POST /admin/labels/preview", s.requireAuth(s.requireCSRF(s.labelDeadline(s.handleLabelPreview))))
		mux.HandleFunc("POST /admin/labels/print", s.requireAuth(s.requireCSRF(s.labelDeadline(s.handleLabelPrint))))
		mux.HandleFunc("GET /admin/labels/job", s.requireAuth(s.labelDeadline(s.handleLabelJob)))
	}

	// 10b. Found-item reports: public submit, admin list
	// The public submit checks its CSRF token itself (a stale page gets the
	// finder's page back with a note, not a bare 403; found.go).
	mux.HandleFunc("POST /found/{slug}", s.handleFoundReport)
	mux.HandleFunc("GET /admin/found", s.requireAuth(s.handleAdminFound))
	mux.HandleFunc("POST /admin/found/delete/{id}", s.requireAuth(s.requireCSRF(s.handleAdminFoundDelete)))
	mux.HandleFunc("POST /admin/found/handled/{id}", s.requireAuth(s.requireCSRF(s.handleAdminFoundHandled)))

	// 11. MCP endpoint
	if s.cfg.MCP.Enabled {
		mux.HandleFunc("POST /mcp", s.handleMCP)
		mux.HandleFunc("GET /mcp", s.handleMCPMethodNotAllowed)
		mux.HandleFunc("DELETE /mcp", s.handleMCPMethodNotAllowed)
	}

	// 12. Folder & Public Item Views (Wildcards)
	mux.HandleFunc("GET /{path...}", s.handlePublicFallback)

	// 13. Asynchronous move endpoints
	mux.HandleFunc("POST /admin/items/move", s.requireAuth(s.requireCSRF(s.handleItemMove)))
	mux.HandleFunc("POST /admin/items/status/{id}", s.requireAuth(s.requireCSRF(s.handleItemStatus)))
	mux.HandleFunc("POST /admin/locations/move", s.requireAuth(s.requireCSRF(s.handleLocationMove)))

	// 14. Shared bulk endpoints (items_bulk.go): the Move-to dialog and status changes
	mux.HandleFunc("POST /admin/items/move-many", s.requireAuth(s.requireCSRF(s.handleItemsMoveMany)))
	mux.HandleFunc("POST /admin/items/status-many", s.requireAuth(s.requireCSRF(s.handleItemsStatusMany)))
	mux.HandleFunc("GET /admin/locations/tree.json", s.requireAuth(s.handleLocationsTree))

	return mux
}

// handleServeUploads serving local photos/receipts safely
func (s *Server) handleServeUploads(w http.ResponseWriter, r *http.Request) {
	// Extract clean filename to prevent directory traversal
	filename := filepath.Base(r.URL.Path)
	filePath := filepath.Join(s.cfg.Upload.Dir, filename)

	// Validate path is strictly inside s.cfg.Upload.Dir (the trailing
	// separator prevents sibling-directory matches like "uploads-evil")
	uploadRoot := filepath.Clean(s.cfg.Upload.Dir) + string(filepath.Separator)
	if !strings.HasPrefix(filepath.Clean(filePath), uploadRoot) {
		http.Error(w, "Access Denied", http.StatusForbidden)
		return
	}

	file, err := os.Open(filePath)
	if err != nil {
		http.Error(w, "File not found", http.StatusNotFound)
		return
	}
	defer file.Close()

	// Sniff MIME type to prevent same-origin executable execution (e.g. SVG/HTML uploads running JS)
	buffer := make([]byte, 512)
	n, _ := file.Read(buffer)
	mimeType := http.DetectContentType(buffer[:n])
	file.Seek(0, io.SeekStart)

	// Direct rendering is allowed for safe image MIME types only
	switch mimeType {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
		w.Header().Set("Content-Type", mimeType)
		w.Header().Set("Cache-Control", "public, max-age=31536000") // Cache heavily
	default:
		// Force download/attachment for all other mime types (e.g. PDF/TXT receipts or arbitrary files)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	}

	io.Copy(w, file)
}
