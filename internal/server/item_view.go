package server

import (
	"encoding/json"
	"net/http"

	"Solis/internal/db"
)

// renderItemOwner renders an item's page for its owner, at the item's
// canonical URL /<location-slug>/<item-slug> (handlePublicItemView has
// checked that the signed-in user owns it). The item page agent owns this
// file; the foundation left today's behaviour in it.
func (s *Server) renderItemOwner(w http.ResponseWriter, r *http.Request, item *db.Item, slug string) {
	owner := item.UserID

	// Resolve the parent location details if available for breadcrumb fallback
	var currentLoc *db.Location
	if item.LocationID.Valid {
		currentLoc, _ = s.db.GetLocation(owner, item.LocationID.Int64)
	}

	var cfMap map[string]string
	_ = json.Unmarshal([]byte(item.CustomFields), &cfMap)

	locations, _ := s.db.ListLocations(owner, false)
	tags, _ := s.db.ListTags(owner, false)

	data := PageData{
		CSRFToken:       s.csrfToken(w, r),
		ActiveNav:       "assets",
		Item:            item,
		ViewMode:        true,
		CustomFieldsMap: cfMap,
		Locations:       locations,
		Tags:            tags,
		CurrentLocation: currentLoc,
	}

	s.render(w, r, "items.html", data)
}
