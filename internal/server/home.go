package server

import "net/http"

// handleAdminHome is the signed-in start page, /admin. The home page agent
// replaces the placeholder (this function and templates/home.html).
func (s *Server) handleAdminHome(w http.ResponseWriter, r *http.Request) {
	// Old item links: /admin?view=<id>
	if s.redirectItemView(w, r, uid(r)) {
		return
	}
	// Old bookmarks of the list, which used to live at /admin.
	q := r.URL.Query()
	if q.Has("search") || q.Has("status") || q.Has("location") || q.Has("tag") || q.Has("show_removed") {
		http.Redirect(w, r, "/admin/items?"+r.URL.RawQuery, http.StatusFound)
		return
	}
	s.render(w, r, "home.html", PageData{
		CSRFToken: s.csrfToken(w, r),
		ActiveNav: "home",
	})
}
