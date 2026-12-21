package server

import (
	"log"
	"net/http"
	"strconv"
	"strings"
)

// "Last printed" (items.label_printed_at): set by a print on the label
// printer (recordLabelPrint in labels.go), shown on the Labels page and the
// item page, and cleared here.

// labelPrintedClearMax bounds the ids of one clear request.
const labelPrintedClearMax = 500

// handleLabelPrintedClear: POST /admin/items/label-printed/clear, one or more
// form fields id and an optional next (a path on this site). Clears "Last
// printed" on the user's items among the ids; an id that is missing or not
// the user's changes nothing and is answered like an item without a value.
// Answers 303 to next (else the Labels page) with a toast; with Accept:
// application/json, {"ok":true,"cleared":n} and no toast.
func (s *Server) handleLabelPrintedClear(w http.ResponseWriter, r *http.Request) {
	wantJSON := strings.Contains(r.Header.Get("Accept"), "application/json")
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var ids []int64
	seen := map[int64]bool{}
	for _, raw := range r.PostForm["id"] {
		n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil || n <= 0 || seen[n] {
			continue
		}
		seen[n] = true
		ids = append(ids, n)
	}
	if len(ids) > labelPrintedClearMax {
		ids = ids[:labelPrintedClearMax]
	}
	u := uid(r)
	cleared, err := s.db.ClearLabelPrinted(u, ids)
	if err != nil {
		log.Printf("clearing last printed for user %d: %v", u, err)
		if wantJSON {
			s.jsonError(w, http.StatusInternalServerError, "api.status_failed")
			return
		}
		http.Error(w, s.i18n.T("api.status_failed"), http.StatusInternalServerError)
		return
	}
	if wantJSON {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cleared": cleared})
		return
	}
	switch {
	case cleared == 0:
		s.flash(w, flashInfo, "toast.item.label_printed_none")
	case cleared == 1:
		s.flash(w, flashSuccess, "toast.item.label_printed_cleared_one")
	default:
		s.flash(w, flashSuccess, "toast.item.label_printed_cleared", strconv.FormatInt(cleared, 10))
	}
	next := safeNext(r.PostFormValue("next"))
	if next == "" {
		next = "/admin/print"
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}
