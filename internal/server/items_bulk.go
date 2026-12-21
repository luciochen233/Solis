package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"Solis/internal/db"
)

// Shared JSON endpoints for moving items and changing their status in bulk
// (the Move-to dialog and Solis.setStatus in solis.js), and the location
// tree the dialog lists. All are per user: a foreign id answers exactly like
// a missing one, and nothing is changed unless everything can be.

const (
	bulkMaxBody  = 64 << 10
	bulkMaxItems = 500
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) jsonError(w http.ResponseWriter, status int, key string) {
	writeJSON(w, status, map[string]any{"ok": false, "error": s.i18n.T(key)})
}

// movedJSON is one entry of move-many's answer. From is null for an item that
// had no location; Href is the item's page at its new place.
type movedJSON struct {
	ID   int64  `json:"id"`
	From *int64 `json:"from"`
	To   int64  `json:"to"`
	Href string `json:"href"`
}

// handleItemsMoveMany: POST /admin/items/move-many
//
//	{"moves": [{"id": 12, "location_id": 5}, …]}   (at most 500)
//	200 {"ok": true, "moved": [{"id": 12, "from": 3, "to": 5, "href": "/box/a1b2"}]}
//	400 {"ok": false, "error": "Nothing to move."}  empty list or bad JSON; also "Too many items at once."
//	404 {"ok": false, "error": "Some of these items or places no longer exist. Reload the page."}
//	500 {"ok": false, "error": "Could not move them."}
func (s *Server) handleItemsMoveMany(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Moves []db.ItemMove `json:"moves"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, bulkMaxBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Moves) == 0 {
		s.jsonError(w, http.StatusBadRequest, "api.nothing_to_move")
		return
	}
	if len(req.Moves) > bulkMaxItems {
		s.jsonError(w, http.StatusBadRequest, "api.too_many")
		return
	}
	u := uid(r)
	moved, err := s.db.MoveItems(u, req.Moves)
	if errors.Is(err, sql.ErrNoRows) {
		s.jsonError(w, http.StatusNotFound, "api.gone")
		return
	}
	if err != nil {
		log.Printf("move-many for user %d: %v", u, err)
		s.jsonError(w, http.StatusInternalServerError, "api.move_failed")
		return
	}

	// Each item's short link follows it to its new place (as a single move does).
	ids := make([]int64, len(moved))
	locSlug := map[int64]string{}
	for i, m := range moved {
		ids[i] = m.ID
		s.syncItemShortlink(u, m.ID, m.To)
		if _, ok := locSlug[m.To]; !ok {
			slug := "default-room"
			if loc, err := s.db.GetLocation(u, m.To); err == nil && loc.Slug != "" {
				slug = loc.Slug
			}
			locSlug[m.To] = slug
		}
	}
	slugs, _ := s.db.ItemLinkSlugs(u, ids)
	out := make([]movedJSON, len(moved))
	for i, m := range moved {
		e := movedJSON{ID: m.ID, To: m.To}
		if m.From.Valid {
			from := m.From.Int64
			e.From = &from
		}
		if slug, ok := slugs[m.ID]; ok {
			e.Href = "/" + locSlug[m.To] + "/" + slug
		}
		out[i] = e
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "moved": out})
}

type statusChangedJSON struct {
	ID   int64  `json:"id"`
	From string `json:"from"`
	To   string `json:"to"`
}

func validStatus(status string) bool {
	for _, s := range itemStatuses {
		if s == status {
			return true
		}
	}
	return false
}

// handleItemsStatusMany: POST /admin/items/status-many
//
//	{"changes": [{"id": 12, "status": "Lost"}, …]}   status: In Use | In Storage | Borrowed | Lost | Disposed
//	200 {"ok": true, "changed": [{"id": 12, "from": "In Use", "to": "Lost"}]}
//	400 "Nothing to change." / "Too many items at once." / "Unknown status."
//	404 / 500 as move-many
func (s *Server) handleItemsStatusMany(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Changes []db.StatusChange `json:"changes"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, bulkMaxBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Changes) == 0 {
		s.jsonError(w, http.StatusBadRequest, "api.nothing_to_change")
		return
	}
	if len(req.Changes) > bulkMaxItems {
		s.jsonError(w, http.StatusBadRequest, "api.too_many")
		return
	}
	for _, c := range req.Changes {
		if !validStatus(c.Status) {
			s.jsonError(w, http.StatusBadRequest, "api.unknown_status")
			return
		}
	}
	u := uid(r)
	changed, err := s.db.SetItemStatuses(u, req.Changes)
	if errors.Is(err, sql.ErrNoRows) {
		s.jsonError(w, http.StatusNotFound, "api.gone")
		return
	}
	if err != nil {
		log.Printf("status-many for user %d: %v", u, err)
		s.jsonError(w, http.StatusInternalServerError, "api.status_failed")
		return
	}
	out := make([]statusChangedJSON, len(changed))
	for i, c := range changed {
		out[i] = statusChangedJSON{ID: c.ID, From: c.From, To: c.To}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "changed": out})
}

// treePlace is one location of tree.json.
type treePlace struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	ParentID *int64 `json:"parent_id"` // null at the top, and when the parent is not active
	Depth    int    `json:"depth"`
	Path     string `json:"path"`  // "Office / Desk shelf"
	Items    int    `json:"items"` // items directly in it (not removed)
	Default  bool   `json:"default,omitempty"`
	Array    bool   `json:"array,omitempty"`  // a drawer array (grid)
	Drawer   bool   `json:"drawer,omitempty"` // a drawer in an array
}

// handleLocationsTree: GET /admin/locations/tree.json
//
// The signed-in user's active locations as a flat list in tree order (each
// parent before its children, siblings by name, the Default Room first):
//
//	{"ok": true, "default_id": 1, "locations": [{"id": 1, "name": "Default Room", "parent_id": null,
//	 "depth": 0, "path": "Default Room", "items": 4, "default": true}, …]}
func (s *Server) handleLocationsTree(w http.ResponseWriter, r *http.Request) {
	u := uid(r)
	all, err := s.db.ListLocations(u, false)
	if err != nil {
		log.Printf("tree.json for user %d: %v", u, err)
		s.jsonError(w, http.StatusInternalServerError, "move.load_failed")
		return
	}
	counts, _ := s.db.CountItemsByLocation(u)
	defID := s.db.DefaultLocationID(u)

	var active []db.Location
	for _, l := range all {
		if l.LifecycleState == "active" {
			active = append(active, l)
		}
	}
	// The Default Room leads the top level.
	for i, l := range active {
		if l.ID == defID && i > 0 {
			active = append([]db.Location{l}, append(active[:i:i], active[i+1:]...)...)
			break
		}
	}

	rows := buildLocationTree(active)
	byID := make(map[int64]db.Location, len(active))
	for _, l := range active {
		byID[l.ID] = l
	}
	out := make([]treePlace, 0, len(rows))
	var trail []string // names from the top to the current row's parent
	for _, row := range rows {
		if row.Depth < len(trail) {
			trail = trail[:row.Depth]
		}
		names := append(append([]string{}, trail...), row.Name)
		p := treePlace{
			ID:      row.ID,
			Name:    row.Name,
			Depth:   row.Depth,
			Path:    strings.Join(names, " / "),
			Items:   counts[row.ID],
			Default: row.ID == defID,
			Array:   row.GridRows > 0 && row.GridCols > 0,
			Drawer:  row.GridRow.Valid,
		}
		if row.ParentID.Valid {
			if _, ok := byID[row.ParentID.Int64]; ok && row.Depth > 0 {
				pid := row.ParentID.Int64
				p.ParentID = &pid
			}
		}
		out = append(out, p)
		trail = names
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "default_id": defID, "locations": out})
}
