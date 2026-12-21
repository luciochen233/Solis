package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"Solis/internal/db"
)

// The MCP tools. The design goal is that a model can do the common jobs in one
// call without first looking up ids: locations and tags are accepted by name,
// lists come back as short summaries with a total, and every error says what to
// do next.

var mcpStatuses = []string{"In Use", "In Storage", "Borrowed", "Lost", "Disposed"}

const (
	mcpDefaultLimit = 50
	mcpMaxLimit     = 500
)

// mcpToolHandler runs one tool for one user: uid is the caller, and the
// tool reads and writes that user's data only.
type mcpToolHandler func(uid int64, args map[string]any) (any, error)

// mcpHandlers maps every tool name to its handler.
func (s *Server) mcpHandlers() map[string]mcpToolHandler {
	return map[string]mcpToolHandler{
		"overview":        s.mcpOverview,
		"list_items":      s.mcpListItems,
		"get_item":        s.mcpGetItem,
		"create_item":     s.mcpCreateItem,
		"update_item":     s.mcpUpdateItem,
		"move_items":      s.mcpMoveItems,
		"delete_item":     s.mcpDeleteItem,
		"list_locations":  s.mcpListLocations,
		"create_location": s.mcpCreateLocation,
		"update_location": s.mcpUpdateLocation,
		"delete_location": s.mcpDeleteLocation,
		"list_tags":       s.mcpListTags,
		"create_tag":      s.mcpCreateTag,
		"update_tag":      s.mcpUpdateTag,
		"delete_tag":      s.mcpDeleteTag,

		"list_label_printers": s.mcpListLabelPrinters,
		"preview_item_label":  s.mcpPreviewItemLabel,
		"print_item_label":    s.mcpPrintItemLabel,
	}
}

func (s *Server) handleMCPToolCall(w http.ResponseWriter, req mcpRequest, user *db.User) {
	var params mcpToolCallParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		writeMCPError(w, req.ID, -32602, "Invalid tool call parameters")
		return
	}
	if params.Arguments == nil {
		params.Arguments = map[string]any{}
	}

	handler, ok := s.mcpHandlers()[params.Name]
	if !ok {
		writeMCPError(w, req.ID, -32602, "Unknown tool: "+params.Name+". Call tools/list for the available tools.")
		return
	}

	if mcpLabelTools[params.Name] {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(labelCallTimeout + 5*time.Second))
	}

	result, err := mcpCheckArguments(params.Name, params.Arguments)
	if err == nil {
		result, err = handler(user.ID, params.Arguments)
	}
	if err != nil {
		writeMCPResult(w, req.ID, map[string]any{
			"content": []map[string]string{{"type": "text", "text": err.Error()}},
			"isError": true,
		})
		return
	}

	// A result is one block of JSON text; a tool that also has pictures to
	// show (a label preview) returns them as image blocks after it.
	var images []string
	if rich, ok := result.(*mcpRich); ok {
		result, images = rich.Value, rich.PNGs
	}
	payload, err := json.Marshal(result)
	if err != nil {
		writeMCPError(w, req.ID, -32603, "Failed to encode tool result")
		return
	}
	content := []map[string]string{{"type": "text", "text": string(payload)}}
	for _, png := range images {
		content = append(content, map[string]string{"type": "image", "data": png, "mimeType": "image/png"})
	}
	writeMCPResult(w, req.ID, map[string]any{"content": content, "isError": false})
}

// mcpCheckArguments rejects argument names the tool does not have. A silently
// ignored "location_name" looks like success to a model; an error naming the
// valid arguments lets it correct itself.
func mcpCheckArguments(tool string, args map[string]any) (any, error) {
	for _, def := range mcpTools() {
		if def["name"] != tool {
			continue
		}
		schema, _ := def["inputSchema"].(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		var unknown []string
		for key := range args {
			if _, ok := props[key]; !ok {
				unknown = append(unknown, key)
			}
		}
		if len(unknown) == 0 {
			return nil, nil
		}
		sort.Strings(unknown)
		valid := make([]string, 0, len(props))
		for key := range props {
			valid = append(valid, key)
		}
		sort.Strings(valid)
		return nil, fmt.Errorf("unknown argument(s) for %s: %s. Valid arguments: %s", tool, strings.Join(unknown, ", "), strings.Join(valid, ", "))
	}
	return nil, nil
}

// ---------------------------------------------------------------------------
// Locations as paths
// ---------------------------------------------------------------------------

type mcpLocIndex struct {
	byID  map[int64]db.Location
	paths map[int64]string
}

func (s *Server) mcpLocations(uid int64) (*mcpLocIndex, error) {
	locations, err := s.db.ListLocations(uid, true)
	if err != nil {
		return nil, fmt.Errorf("failed to list locations: %w", err)
	}
	idx := &mcpLocIndex{byID: make(map[int64]db.Location, len(locations)), paths: make(map[int64]string, len(locations))}
	for _, loc := range locations {
		idx.byID[loc.ID] = loc
	}
	for id := range idx.byID {
		idx.paths[id] = idx.buildPath(id, 0)
	}
	return idx, nil
}

func (idx *mcpLocIndex) buildPath(id int64, depth int) string {
	loc, ok := idx.byID[id]
	if !ok {
		return ""
	}
	if !loc.ParentID.Valid || depth > 32 {
		return loc.Name
	}
	parent := idx.buildPath(loc.ParentID.Int64, depth+1)
	if parent == "" {
		return loc.Name
	}
	return parent + " / " + loc.Name
}

// within reports whether id is root or lies somewhere below it.
func (idx *mcpLocIndex) within(id, root int64) bool {
	for depth := 0; depth <= 32; depth++ {
		if id == root {
			return true
		}
		loc, ok := idx.byID[id]
		if !ok || !loc.ParentID.Valid {
			return false
		}
		id = loc.ParentID.Int64
	}
	return false
}

func normalizeLocationPath(ref string) string {
	parts := strings.FieldsFunc(ref, func(r rune) bool { return r == '/' || r == '>' })
	for i := range parts {
		parts[i] = strings.ToLower(strings.TrimSpace(parts[i]))
	}
	return strings.Join(parts, " / ")
}

// resolve turns an id, a path ("Office / Desk shelf"), a slug or a plain name
// into a location id. Removed locations are found by id only.
func (idx *mcpLocIndex) resolve(ref any) (int64, error) {
	switch typed := ref.(type) {
	case float64:
		return idx.byIDOrError(int64(typed))
	case int64:
		return idx.byIDOrError(typed)
	case int:
		return idx.byIDOrError(int64(typed))
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return 0, fmt.Errorf("location is empty")
		}
		if id, err := strconv.ParseInt(text, 10, 64); err == nil {
			return idx.byIDOrError(id)
		}
		want := normalizeLocationPath(text)
		var byPath, byName, bySlug, partial []int64
		for id, loc := range idx.byID {
			if loc.LifecycleState == "removed" {
				continue
			}
			path := strings.ToLower(idx.paths[id])
			switch {
			case path == want:
				byPath = append(byPath, id)
			case strings.EqualFold(loc.Name, text):
				byName = append(byName, id)
			case strings.EqualFold(loc.Slug, text):
				bySlug = append(bySlug, id)
			case strings.Contains(path, want):
				partial = append(partial, id)
			}
		}
		for _, matches := range [][]int64{byPath, byName, bySlug} {
			if len(matches) == 1 {
				return matches[0], nil
			}
			if len(matches) > 1 {
				return 0, fmt.Errorf("location %q is ambiguous: %s. Use the full path or the id", text, idx.describe(matches))
			}
		}
		if len(partial) == 1 {
			return partial[0], nil
		}
		if len(partial) > 1 {
			return 0, fmt.Errorf("location %q not found. Did you mean: %s?", text, idx.describe(partial))
		}
		return 0, fmt.Errorf("location %q not found. Existing locations: %s. Use create_location to add a new one", text, idx.describe(idx.activeIDs()))
	default:
		return 0, fmt.Errorf("location must be a name, a path or an id")
	}
}

func (idx *mcpLocIndex) byIDOrError(id int64) (int64, error) {
	if _, ok := idx.byID[id]; !ok {
		return 0, fmt.Errorf("location id %d not found. Use list_locations to see the locations", id)
	}
	return id, nil
}

func (idx *mcpLocIndex) activeIDs() []int64 {
	ids := make([]int64, 0, len(idx.byID))
	for id, loc := range idx.byID {
		if loc.LifecycleState != "removed" {
			ids = append(ids, id)
		}
	}
	return ids
}

func (idx *mcpLocIndex) describe(ids []int64) string {
	sort.Slice(ids, func(a, b int) bool { return idx.paths[ids[a]] < idx.paths[ids[b]] })
	const max = 25
	parts := make([]string, 0, len(ids))
	for i, id := range ids {
		if i == max {
			parts = append(parts, fmt.Sprintf("and %d more", len(ids)-max))
			break
		}
		parts = append(parts, fmt.Sprintf("%q (id %d)", idx.paths[id], id))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

// locationArg reads a location from `nameKey` (name, path or id) or `idKey`.
// found is false when neither argument was sent; a null clears the location.
func (s *Server) locationArg(uid int64, args map[string]any, nameKey, idKey string) (value sql.NullInt64, found bool, err error) {
	raw, ok := args[nameKey]
	if !ok {
		raw, ok = args[idKey]
	}
	if !ok {
		return sql.NullInt64{}, false, nil
	}
	if raw == nil {
		return sql.NullInt64{}, true, nil
	}
	idx, err := s.mcpLocations(uid)
	if err != nil {
		return sql.NullInt64{}, true, err
	}
	id, err := idx.resolve(raw)
	if err != nil {
		return sql.NullInt64{}, true, err
	}
	return sql.NullInt64{Int64: id, Valid: true}, true, nil
}

// ---------------------------------------------------------------------------
// Tags and statuses by name
// ---------------------------------------------------------------------------

// tagIDsFromNames resolves tag names (or ids) to ids.
func (s *Server) tagIDsFromNames(uid int64, raw any, key string) ([]int64, error) {
	values, ok := raw.([]any)
	if !ok {
		if single, isString := raw.(string); isString {
			values = []any{single}
		} else {
			return nil, fmt.Errorf("%s must be an array of tag names", key)
		}
	}
	tags, err := s.db.ListTags(uid, false)
	if err != nil {
		return nil, fmt.Errorf("failed to list tags: %w", err)
	}
	ids := make([]int64, 0, len(values))
	for _, value := range values {
		id, err := matchTag(tags, value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func matchTag(tags []db.Tag, ref any) (int64, error) {
	var name string
	switch typed := ref.(type) {
	case float64:
		for _, tag := range tags {
			if tag.ID == int64(typed) {
				return tag.ID, nil
			}
		}
		return 0, fmt.Errorf("tag id %d not found", int64(typed))
	case string:
		name = strings.TrimSpace(typed)
	default:
		return 0, fmt.Errorf("a tag must be a name or an id")
	}
	for _, tag := range tags {
		if strings.EqualFold(tag.Name, name) {
			return tag.ID, nil
		}
	}
	if id, err := strconv.ParseInt(name, 10, 64); err == nil {
		for _, tag := range tags {
			if tag.ID == id {
				return tag.ID, nil
			}
		}
	}
	names := make([]string, 0, len(tags))
	for _, tag := range tags {
		names = append(names, strconv.Quote(tag.Name))
	}
	existing := "none"
	if len(names) > 0 {
		existing = strings.Join(names, ", ")
	}
	return 0, fmt.Errorf("tag %q not found. Existing tags: %s. Use create_tag to add a new one", name, existing)
}

func normalizeStatus(value string) (string, error) {
	want := strings.NewReplacer("_", " ", "-", " ").Replace(strings.ToLower(strings.TrimSpace(value)))
	for _, status := range mcpStatuses {
		if strings.ToLower(status) == want {
			return status, nil
		}
	}
	return "", fmt.Errorf("status %q is not valid. Use one of: %s", value, strings.Join(mcpStatuses, ", "))
}

// ---------------------------------------------------------------------------
// Items
// ---------------------------------------------------------------------------

func (s *Server) mcpOverview(uid int64, args map[string]any) (any, error) {
	idx, err := s.mcpLocations(uid)
	if err != nil {
		return nil, err
	}
	items, err := s.db.ListItems(uid, false)
	if err != nil {
		return nil, fmt.Errorf("failed to list items: %w", err)
	}
	tags, err := s.db.ListTags(uid, false)
	if err != nil {
		return nil, fmt.Errorf("failed to list tags: %w", err)
	}

	byStatus := map[string]int{}
	direct := map[int64]int{}
	perTag := map[int64]int{}
	archived := 0
	for _, item := range items {
		byStatus[item.Status]++
		if item.LifecycleState == "archived" {
			archived++
		}
		if item.LocationID.Valid {
			direct[item.LocationID.Int64]++
		}
		for _, tag := range item.Tags {
			perTag[tag.ID]++
		}
	}

	type locationRow struct {
		ID         int64  `json:"id"`
		Path       string `json:"path"`
		Items      int    `json:"items"`
		ItemsBelow int    `json:"items_including_sublocations"`
	}
	locations := []locationRow{}
	for _, id := range idx.activeIDs() {
		row := locationRow{ID: id, Path: idx.paths[id], Items: direct[id]}
		for other, count := range direct {
			if idx.within(other, id) {
				row.ItemsBelow += count
			}
		}
		locations = append(locations, row)
	}
	sort.Slice(locations, func(a, b int) bool { return locations[a].Path < locations[b].Path })

	type tagRow struct {
		ID    int64  `json:"id"`
		Name  string `json:"name"`
		Items int    `json:"items"`
	}
	tagRows := []tagRow{}
	for _, tag := range tags {
		tagRows = append(tagRows, tagRow{ID: tag.ID, Name: tag.Name, Items: perTag[tag.ID]})
	}

	return map[string]any{
		"items": map[string]any{
			"total":     len(items),
			"archived":  archived,
			"by_status": byStatus,
		},
		"locations": locations,
		"tags":      tagRows,
		"statuses":  mcpStatuses,
	}, nil
}

func (s *Server) mcpListItems(uid int64, args map[string]any) (any, error) {
	items, err := s.db.ListItems(uid, boolArg(args, "show_removed", false))
	if err != nil {
		return nil, fmt.Errorf("failed to list items: %w", err)
	}
	idx, err := s.mcpLocations(uid)
	if err != nil {
		return nil, err
	}

	location, filterLocation, err := s.locationArg(uid, args, "location", "location_id")
	if err != nil {
		return nil, err
	}
	if filterLocation && !location.Valid {
		filterLocation = false
	}
	withChildren := boolArg(args, "include_sublocations", true)

	status := ""
	if raw := strings.TrimSpace(stringArg(args, "status", "")); raw != "" {
		if status, err = normalizeStatus(raw); err != nil {
			return nil, err
		}
	}
	var tagID int64
	filterTag := false
	if raw, ok := args["tag"]; ok && raw != nil {
		ids, err := s.tagIDsFromNames(uid, []any{raw}, "tag")
		if err != nil {
			return nil, err
		}
		tagID, filterTag = ids[0], true
	}
	terms := strings.Fields(strings.ToLower(stringArg(args, "query", "")))

	limit := mcpDefaultLimit
	if value, ok := int64Arg(args, "limit"); ok && value > 0 {
		limit = int(min(value, mcpMaxLimit))
	}
	offset := 0
	if value, ok := int64Arg(args, "offset"); ok && value > 0 {
		offset = int(value)
	}
	detail := boolArg(args, "detail", false)

	matched := make([]db.Item, 0, len(items))
	for _, item := range items {
		if filterLocation {
			if !item.LocationID.Valid {
				continue
			}
			if withChildren {
				if !idx.within(item.LocationID.Int64, location.Int64) {
					continue
				}
			} else if item.LocationID.Int64 != location.Int64 {
				continue
			}
		}
		if status != "" && item.Status != status {
			continue
		}
		if filterTag && !itemHasTag(item, tagID) {
			continue
		}
		if len(terms) > 0 && !mcpItemMatches(item, idx, terms) {
			continue
		}
		matched = append(matched, item)
	}

	total := len(matched)
	if offset > total {
		offset = total
	}
	page := matched[offset:min(offset+limit, total)]

	result := map[string]any{"total": total, "returned": len(page)}
	if offset > 0 {
		result["offset"] = offset
	}
	if offset+len(page) < total {
		result["next_offset"] = offset + len(page)
	}
	if detail {
		full := make([]mcpItem, 0, len(page))
		for _, item := range page {
			full = append(full, s.toMCPItem(item, idx))
		}
		result["items"] = full
	} else {
		short := make([]mcpItemSummary, 0, len(page))
		for _, item := range page {
			short = append(short, toMCPItemSummary(item, idx))
		}
		result["items"] = short
	}
	return result, nil
}

func itemHasTag(item db.Item, tagID int64) bool {
	for _, tag := range item.Tags {
		if tag.ID == tagID {
			return true
		}
	}
	return false
}

// mcpItemMatches reports whether every search term occurs somewhere in the item.
func mcpItemMatches(item db.Item, idx *mcpLocIndex, terms []string) bool {
	fields := []string{
		item.Name, item.Description, item.ModelNumber, item.SerialNumber, item.Status,
		item.Supplier, item.CustomFields, item.PublicNote, item.ShortSlug, item.LifecycleState,
	}
	if item.LocationID.Valid {
		fields = append(fields, idx.paths[item.LocationID.Int64])
	}
	for _, tag := range item.Tags {
		fields = append(fields, tag.Name)
	}
	haystack := strings.ToLower(strings.Join(fields, " "))
	for _, term := range terms {
		if !strings.Contains(haystack, term) {
			return false
		}
	}
	return true
}

func (s *Server) mcpGetItem(uid int64, args map[string]any) (any, error) {
	item, err := s.findItem(uid, args)
	if err != nil {
		return nil, err
	}
	idx, err := s.mcpLocations(uid)
	if err != nil {
		return nil, err
	}
	return s.toMCPItem(*item, idx), nil
}

// findItem looks an item up by id, by the short slug printed on its label, or
// by name (exact first, then a unique partial match).
func (s *Server) findItem(uid int64, args map[string]any) (*db.Item, error) {
	if id, ok := int64Arg(args, "id"); ok {
		if id <= 0 {
			return nil, fmt.Errorf("id must be a positive integer")
		}
		item, err := s.db.GetItem(uid, id)
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("item id %d not found. Use list_items to search", id)
		}
		if err != nil {
			return nil, fmt.Errorf("failed to get item: %w", err)
		}
		return item, nil
	}
	slugRef := strings.TrimSpace(stringArg(args, "slug", ""))
	name := strings.TrimSpace(stringArg(args, "name", ""))
	if slugRef == "" && name == "" {
		return nil, fmt.Errorf("give the item's id, slug or name")
	}
	items, err := s.db.ListItems(uid, true)
	if err != nil {
		return nil, fmt.Errorf("failed to list items: %w", err)
	}
	if slugRef != "" {
		slugRef = slugRef[strings.LastIndex(slugRef, "/")+1:] // accept a pasted short URL
		for i := range items {
			if strings.EqualFold(items[i].ShortSlug, slugRef) {
				return &items[i], nil
			}
		}
		return nil, fmt.Errorf("no item has the slug %q", slugRef)
	}
	var exact, partial []int
	for i := range items {
		if items[i].LifecycleState == "removed" {
			continue
		}
		switch lower := strings.ToLower(items[i].Name); {
		case lower == strings.ToLower(name):
			exact = append(exact, i)
		case strings.Contains(lower, strings.ToLower(name)):
			partial = append(partial, i)
		}
	}
	matches := exact
	if len(matches) == 0 {
		matches = partial
	}
	switch len(matches) {
	case 0:
		return nil, fmt.Errorf("no item named %q. Use list_items with a query to search", name)
	case 1:
		return &items[matches[0]], nil
	}
	options := make([]string, 0, len(matches))
	for i, index := range matches {
		if i == 10 {
			options = append(options, fmt.Sprintf("and %d more", len(matches)-10))
			break
		}
		options = append(options, fmt.Sprintf("%q (id %d)", items[index].Name, items[index].ID))
	}
	return nil, fmt.Errorf("%d items match %q: %s. Call again with the id", len(matches), name, strings.Join(options, ", "))
}

func (s *Server) mcpCreateItem(uid int64, args map[string]any) (any, error) {
	item, tagIDs, err := s.itemFromArgs(uid, args, nil)
	if err != nil {
		return nil, err
	}
	created, err := s.db.CreateItem(uid, item, tagIDs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errMCPRefNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create item: %w", err)
	}
	if created.LocationID.Valid {
		s.syncItemShortlink(uid, created.ID, created.LocationID.Int64)
	}
	return s.mcpGetItem(uid, map[string]any{"id": created.ID})
}

func (s *Server) mcpUpdateItem(uid int64, args map[string]any) (any, error) {
	id, ok := int64Arg(args, "id")
	if !ok || id <= 0 {
		return nil, fmt.Errorf("id is required. Find it with list_items or get_item")
	}
	existing, err := s.db.GetItem(uid, id)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("item id %d not found. Use list_items to search", id)
		}
		return nil, fmt.Errorf("failed to get item: %w", err)
	}

	item, tagIDs, err := s.itemFromArgs(uid, args, existing)
	if err != nil {
		return nil, err
	}
	item.ID = id
	if err := s.db.UpdateItem(uid, item, tagIDs); errors.Is(err, sql.ErrNoRows) {
		return nil, errMCPRefNotFound
	} else if err != nil {
		return nil, fmt.Errorf("failed to update item: %w", err)
	}
	if item.LocationID.Valid {
		s.syncItemShortlink(uid, item.ID, item.LocationID.Int64)
	}
	return s.mcpGetItem(uid, map[string]any{"id": id})
}

func (s *Server) mcpMoveItems(uid int64, args map[string]any) (any, error) {
	raw, ok := args["ids"]
	if !ok {
		return nil, fmt.Errorf("ids is required: the ids of the items to move")
	}
	ids, err := int64SliceArg(raw)
	if err != nil || len(ids) == 0 {
		return nil, fmt.Errorf("ids must be a non-empty array of item ids")
	}
	location, found, err := s.locationArg(uid, args, "location", "location_id")
	if err != nil {
		return nil, err
	}
	if !found || !location.Valid {
		return nil, fmt.Errorf("location is required: the name, path or id of the destination")
	}

	moved := []int64{}
	missing := []int64{}
	for _, id := range ids {
		if _, err := s.db.GetItem(uid, id); err != nil {
			missing = append(missing, id)
			continue
		}
		if err := s.db.MoveItemLocation(uid, id, location.Int64); err != nil {
			return nil, fmt.Errorf("failed to move item %d: %w", id, err)
		}
		s.syncItemShortlink(uid, id, location.Int64)
		moved = append(moved, id)
	}
	idx, err := s.mcpLocations(uid)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"moved": moved, "location": idx.paths[location.Int64], "location_id": location.Int64}
	if len(missing) > 0 {
		result["not_found"] = missing
	}
	return result, nil
}

func (s *Server) mcpDeleteItem(uid int64, args map[string]any) (any, error) {
	id, ok := int64Arg(args, "id")
	if !ok || id <= 0 {
		return nil, fmt.Errorf("id is required")
	}
	item, err := s.db.GetItem(uid, id)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("item id %d not found", id)
		}
		return nil, fmt.Errorf("failed to get item: %w", err)
	}
	return runLifecycle(uid, args, id, item.Name, "item", s.db.SoftRemoveItem, s.db.ArchiveItem, s.db.RestoreItem, s.db.DeleteItem)
}

// errMCPRefNotFound is the answer when a location or tag id given to an item
// does not exist (or is not the caller's, which is the same thing).
var errMCPRefNotFound = errors.New("a location or tag given was not found. Use list_locations and list_tags to see them")

// runLifecycle performs remove / archive / restore / permanent for any entity.
func runLifecycle(uid int64, args map[string]any, id int64, name, kind string, remove, archive, restore, permanent func(uid, id int64) error) (any, error) {
	action := strings.ToLower(strings.TrimSpace(stringArg(args, "action", "remove")))
	var err error
	var state string
	switch action {
	case "remove", "soft_remove":
		action, state, err = "remove", "removed", remove(uid, id)
	case "archive":
		state, err = "archived", archive(uid, id)
	case "restore":
		state, err = "active", restore(uid, id)
	case "permanent", "delete":
		action, state, err = "permanent", "deleted", permanent(uid, id)
	default:
		return nil, fmt.Errorf("unsupported action %q. Use remove (reversible), archive, restore or permanent (cannot be undone)", action)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to %s %s: %w", action, kind, err)
	}
	result := map[string]any{"id": id, "name": name, "action": action, "lifecycle_state": state, "ok": true}
	if state == "removed" {
		result["undo"] = fmt.Sprintf(`delete_%s with action "restore"`, kind)
	}
	return result, nil
}

func (s *Server) itemFromArgs(uid int64, args map[string]any, existing *db.Item) (*db.Item, []int64, error) {
	item := &db.Item{
		Quantity:   1,
		Status:     "In Storage",
		LocationID: sql.NullInt64{Int64: s.db.DefaultLocationID(uid), Valid: true},
	}
	tagIDs := []int64{}
	if existing != nil {
		copied := *existing
		item = &copied
		for _, tag := range existing.Tags {
			tagIDs = append(tagIDs, tag.ID)
		}
	}

	if value, ok := args["name"]; ok {
		item.Name = strings.TrimSpace(fmt.Sprint(value))
	}
	if item.Name == "" {
		return nil, nil, fmt.Errorf("name is required")
	}
	item.Description = stringArg(args, "description", item.Description)
	item.ModelNumber = stringArg(args, "model_number", item.ModelNumber)
	item.SerialNumber = stringArg(args, "serial_number", item.SerialNumber)
	item.Supplier = stringArg(args, "supplier", item.Supplier)
	item.PublicNote = stringArg(args, "public_note", item.PublicNote)
	item.ImagePath = stringArg(args, "image_path", item.ImagePath)
	item.ReceiptPath = stringArg(args, "receipt_path", item.ReceiptPath)

	var err error
	if raw, ok := args["status"]; ok {
		text, isString := raw.(string)
		if !isString {
			return nil, nil, fmt.Errorf("status must be one of: %s", strings.Join(mcpStatuses, ", "))
		}
		if item.Status, err = normalizeStatus(text); err != nil {
			return nil, nil, err
		}
	}

	if quantity, ok := int64Arg(args, "quantity"); ok {
		if quantity < 0 {
			return nil, nil, fmt.Errorf("quantity cannot be negative")
		}
		item.Quantity = int(quantity)
	}

	if location, found, err := s.locationArg(uid, args, "location", "location_id"); err != nil {
		return nil, nil, err
	} else if found {
		item.LocationID = location
	}
	item.PurchasePrice, err = nullableFloat64FromArg(args, "purchase_price", item.PurchasePrice)
	if err != nil {
		return nil, nil, err
	}
	item.PurchaseDate, err = nullableStringFromArg(args, "purchase_date", item.PurchaseDate)
	if err != nil {
		return nil, nil, err
	}
	if _, sent := args["purchase_date"]; sent && item.PurchaseDate.Valid {
		if _, err := time.Parse("2006-01-02", item.PurchaseDate.String); err != nil {
			return nil, nil, fmt.Errorf("purchase_date must be YYYY-MM-DD, for example 2026-03-02")
		}
	}
	item.Birthday, err = nullableStringFromArg(args, "birthday", item.Birthday)
	if err != nil {
		return nil, nil, err
	}
	if _, sent := args["birthday"]; sent && item.Birthday.Valid {
		if _, err := time.Parse("2006-01-02", item.Birthday.String); err != nil {
			return nil, nil, fmt.Errorf("birthday must be YYYY-MM-DD, for example 2026-03-02")
		}
	}
	item.WarrantyMonths, err = nullableInt64FromArg(args, "warranty_months", item.WarrantyMonths)
	if err != nil {
		return nil, nil, err
	}
	if customFields, ok, err := customFieldsArg(args, "custom_fields"); err != nil {
		return nil, nil, err
	} else if ok {
		item.CustomFields = customFields
	}

	// Tags: "tags" (names) or "tag_ids" replace the set; add_tags / remove_tags adjust it.
	if raw, ok := args["tags"]; ok {
		if tagIDs, err = s.tagIDsFromNames(uid, raw, "tags"); err != nil {
			return nil, nil, err
		}
	} else if raw, ok := args["tag_ids"]; ok {
		if tagIDs, err = int64SliceArg(raw); err != nil {
			return nil, nil, fmt.Errorf("tag_ids: %w", err)
		}
	}
	if raw, ok := args["add_tags"]; ok {
		added, err := s.tagIDsFromNames(uid, raw, "add_tags")
		if err != nil {
			return nil, nil, err
		}
		tagIDs = append(tagIDs, added...)
	}
	if raw, ok := args["remove_tags"]; ok {
		removed, err := s.tagIDsFromNames(uid, raw, "remove_tags")
		if err != nil {
			return nil, nil, err
		}
		kept := tagIDs[:0]
		for _, id := range tagIDs {
			drop := false
			for _, gone := range removed {
				drop = drop || id == gone
			}
			if !drop {
				kept = append(kept, id)
			}
		}
		tagIDs = kept
	}
	tagIDs = uniqueInt64(tagIDs)

	if item.LocationID.Valid {
		tagIDs = s.resolveRoomTag(item.LocationID.Int64, tagIDs)
	}
	return item, tagIDs, nil
}

func uniqueInt64(values []int64) []int64 {
	seen := make(map[int64]bool, len(values))
	result := make([]int64, 0, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			result = append(result, value)
		}
	}
	return result
}

// ---------------------------------------------------------------------------
// Locations
// ---------------------------------------------------------------------------

func (s *Server) mcpListLocations(uid int64, args map[string]any) (any, error) {
	showRemoved := boolArg(args, "show_removed", false)
	idx, err := s.mcpLocations(uid)
	if err != nil {
		return nil, err
	}
	items, err := s.db.ListItems(uid, false)
	if err != nil {
		return nil, fmt.Errorf("failed to list items: %w", err)
	}
	counts := map[int64]int{}
	for _, item := range items {
		if item.LocationID.Valid {
			counts[item.LocationID.Int64]++
		}
	}
	query := strings.ToLower(strings.TrimSpace(stringArg(args, "query", "")))

	response := make([]mcpLocation, 0, len(idx.byID))
	for id, loc := range idx.byID {
		if loc.LifecycleState == "removed" && !showRemoved {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(idx.paths[id]+" "+loc.Description), query) {
			continue
		}
		converted := toMCPLocation(loc, idx)
		count := counts[id]
		converted.ItemCount = &count
		response = append(response, converted)
	}
	sort.Slice(response, func(a, b int) bool { return response[a].Path < response[b].Path })
	return response, nil
}

func (s *Server) mcpCreateLocation(uid int64, args map[string]any) (any, error) {
	name := strings.TrimSpace(stringArg(args, "name", ""))
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}
	parentID, _, err := s.locationArg(uid, args, "parent", "parent_id")
	if err != nil {
		return nil, fmt.Errorf("parent: %w", err)
	}
	loc, err := s.db.CreateLocation(uid, name, stringArg(args, "description", ""), parentID, stringArg(args, "image_path", ""))
	if err != nil {
		return nil, fmt.Errorf("failed to create location: %w", err)
	}
	return s.reloadMCPLocation(uid, loc.ID)
}

func (s *Server) mcpUpdateLocation(uid int64, args map[string]any) (any, error) {
	id, ok := int64Arg(args, "id")
	if !ok || id <= 0 {
		return nil, fmt.Errorf("id is required. Find it with list_locations")
	}
	loc, err := s.db.GetLocation(uid, id)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("location id %d not found. Use list_locations to see the locations", id)
		}
		return nil, fmt.Errorf("failed to get location: %w", err)
	}
	name := strings.TrimSpace(stringArg(args, "name", loc.Name))
	if name == "" {
		return nil, fmt.Errorf("name cannot be empty")
	}
	description := stringArg(args, "description", loc.Description)
	imagePath := stringArg(args, "image_path", loc.ImagePath)
	parentID := loc.ParentID
	if value, found, err := s.locationArg(uid, args, "parent", "parent_id"); err != nil {
		return nil, fmt.Errorf("parent: %w", err)
	} else if found {
		parentID = value
	}
	if parentID.Valid && s.isDescendantOf(uid, id, parentID.Int64) {
		return nil, fmt.Errorf("a location cannot be moved inside itself or one of its own sub-locations")
	}
	if err := s.db.UpdateLocation(uid, id, name, description, parentID, imagePath); err != nil {
		return nil, fmt.Errorf("failed to update location: %w", err)
	}
	return s.reloadMCPLocation(uid, id)
}

func (s *Server) reloadMCPLocation(uid, id int64) (any, error) {
	idx, err := s.mcpLocations(uid)
	if err != nil {
		return nil, err
	}
	loc, ok := idx.byID[id]
	if !ok {
		return nil, fmt.Errorf("failed to reload location %d", id)
	}
	return toMCPLocation(loc, idx), nil
}

func (s *Server) mcpDeleteLocation(uid int64, args map[string]any) (any, error) {
	id, ok := int64Arg(args, "id")
	if !ok || id <= 0 {
		return nil, fmt.Errorf("id is required")
	}
	loc, err := s.db.GetLocation(uid, id)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("location id %d not found", id)
		}
		return nil, fmt.Errorf("failed to get location: %w", err)
	}
	return runLifecycle(uid, args, id, loc.Name, "location", s.db.SoftRemoveLocation, s.db.ArchiveLocation, s.db.RestoreLocation, s.db.DeleteLocation)
}

// ---------------------------------------------------------------------------
// Tags
// ---------------------------------------------------------------------------

func (s *Server) mcpListTags(uid int64, args map[string]any) (any, error) {
	tags, err := s.db.ListTags(uid, boolArg(args, "show_removed", false))
	if err != nil {
		return nil, fmt.Errorf("failed to list tags: %w", err)
	}
	response := make([]mcpTag, 0, len(tags))
	for _, tag := range tags {
		response = append(response, toMCPTag(tag))
	}
	return response, nil
}

func (s *Server) mcpCreateTag(uid int64, args map[string]any) (any, error) {
	name := strings.TrimSpace(stringArg(args, "name", ""))
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}
	if existing, err := s.db.ListTags(uid, true); err == nil {
		for _, tag := range existing {
			if strings.EqualFold(tag.Name, name) {
				return nil, fmt.Errorf("a tag named %q already exists (id %d, %s)", tag.Name, tag.ID, tag.LifecycleState)
			}
		}
	}
	tag, err := s.db.CreateTag(uid, name, stringArg(args, "color", ""), stringArg(args, "description", ""))
	if err != nil {
		return nil, fmt.Errorf("failed to create tag: %w", err)
	}
	return toMCPTag(*tag), nil
}

func (s *Server) mcpUpdateTag(uid int64, args map[string]any) (any, error) {
	id, ok := int64Arg(args, "id")
	if !ok || id <= 0 {
		return nil, fmt.Errorf("id is required. Find it with list_tags")
	}
	tag, err := s.db.GetTag(uid, id)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("tag id %d not found. Use list_tags to see the tags", id)
		}
		return nil, fmt.Errorf("failed to get tag: %w", err)
	}
	name := stringArg(args, "name", tag.Name)
	color := stringArg(args, "color", tag.Color)
	description := stringArg(args, "description", tag.Description)
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("name cannot be empty")
	}
	if err := s.db.UpdateTag(uid, id, name, color, description); err != nil {
		return nil, fmt.Errorf("failed to update tag: %w", err)
	}
	updated, err := s.db.GetTag(uid, id)
	if err != nil {
		return nil, fmt.Errorf("failed to reload tag: %w", err)
	}
	return toMCPTag(*updated), nil
}

func (s *Server) mcpDeleteTag(uid int64, args map[string]any) (any, error) {
	id, ok := int64Arg(args, "id")
	if !ok || id <= 0 {
		return nil, fmt.Errorf("id is required")
	}
	tag, err := s.db.GetTag(uid, id)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("tag id %d not found", id)
		}
		return nil, fmt.Errorf("failed to get tag: %w", err)
	}
	return runLifecycle(uid, args, id, tag.Name, "tag", s.db.SoftRemoveTag, s.db.ArchiveTag, s.db.RestoreTag, s.db.DeleteTag)
}

// ---------------------------------------------------------------------------
// Result shapes
// ---------------------------------------------------------------------------

type mcpTagRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// mcpItemSummary is one row of list_items: enough to answer "what and where".
type mcpItemSummary struct {
	ID             int64    `json:"id"`
	Name           string   `json:"name"`
	Quantity       int      `json:"quantity"`
	Status         string   `json:"status,omitempty"`
	Location       string   `json:"location,omitempty"`
	LocationID     *int64   `json:"location_id,omitempty"`
	Tags           []string `json:"tags,omitempty"`
	ModelNumber    string   `json:"model_number,omitempty"`
	Birthday       string   `json:"birthday,omitempty"`
	LabelPrinted   string   `json:"label_printed_at,omitempty"` // UTC, when the label was last sent to the label printer
	LifecycleState string   `json:"lifecycle_state,omitempty"`  // only when not active
}

type mcpItem struct {
	ID             int64           `json:"id"`
	Name           string          `json:"name"`
	Description    string          `json:"description,omitempty"`
	Quantity       int             `json:"quantity"`
	ModelNumber    string          `json:"model_number,omitempty"`
	SerialNumber   string          `json:"serial_number,omitempty"`
	Status         string          `json:"status,omitempty"`
	Location       string          `json:"location,omitempty"` // full path
	LocationID     *int64          `json:"location_id,omitempty"`
	LocationName   string          `json:"location_name,omitempty"`
	PurchasePrice  *float64        `json:"purchase_price,omitempty"`
	PurchaseDate   string          `json:"purchase_date,omitempty"`
	Birthday       string          `json:"birthday,omitempty"`
	LabelPrinted   string          `json:"label_printed_at,omitempty"` // UTC, when the label was last sent to the label printer
	WarrantyMonths *int64          `json:"warranty_months,omitempty"`
	Supplier       string          `json:"supplier,omitempty"`
	CustomFields   json.RawMessage `json:"custom_fields,omitempty"`
	PublicNote     string          `json:"public_note,omitempty"`
	Tags           []mcpTagRef     `json:"tags"`
	ShortSlug      string          `json:"short_slug,omitempty"`
	PublicURL      string          `json:"public_url,omitempty"`
	ShortURL       string          `json:"short_url,omitempty"`
	LifecycleState string          `json:"lifecycle_state"`
	CreatedAt      string          `json:"created_at,omitempty"`
	UpdatedAt      string          `json:"updated_at,omitempty"`
}

type mcpLocation struct {
	ID             int64  `json:"id"`
	Name           string `json:"name"`
	Path           string `json:"path"`
	Slug           string `json:"slug"`
	Description    string `json:"description,omitempty"`
	ParentID       *int64 `json:"parent_id,omitempty"`
	ItemCount      *int   `json:"item_count,omitempty"`
	LifecycleState string `json:"lifecycle_state,omitempty"` // only when not active
}

type mcpTag struct {
	ID             int64  `json:"id"`
	Name           string `json:"name"`
	Color          string `json:"color,omitempty"`
	Description    string `json:"description,omitempty"`
	LifecycleState string `json:"lifecycle_state,omitempty"` // only when not active
}

// mcpLabelPrinted is an item's "Last printed" as RFC 3339 UTC ("" when never).
func mcpLabelPrinted(item db.Item) string {
	if t := db.LabelPrintedTime(item.LabelPrintedAt); !t.IsZero() {
		return t.Format(time.RFC3339)
	}
	return ""
}

func hideActive(state string) string {
	if state == "active" {
		return ""
	}
	return state
}

func toMCPItemSummary(item db.Item, idx *mcpLocIndex) mcpItemSummary {
	summary := mcpItemSummary{
		ID:             item.ID,
		Name:           item.Name,
		Quantity:       item.Quantity,
		Status:         item.Status,
		ModelNumber:    item.ModelNumber,
		Birthday:       item.Birthday.String,
		LabelPrinted:   mcpLabelPrinted(item),
		LifecycleState: hideActive(item.LifecycleState),
	}
	if item.LocationID.Valid {
		id := item.LocationID.Int64
		summary.LocationID = &id
		summary.Location = idx.paths[id]
	}
	for _, tag := range item.Tags {
		summary.Tags = append(summary.Tags, tag.Name)
	}
	return summary
}

func (s *Server) toMCPItem(item db.Item, idx *mcpLocIndex) mcpItem {
	response := mcpItem{
		ID:             item.ID,
		Name:           item.Name,
		Description:    item.Description,
		Quantity:       item.Quantity,
		ModelNumber:    item.ModelNumber,
		SerialNumber:   item.SerialNumber,
		Status:         item.Status,
		Supplier:       item.Supplier,
		PublicNote:     item.PublicNote,
		ShortSlug:      item.ShortSlug,
		LifecycleState: item.LifecycleState,
		CreatedAt:      formatTime(item.CreatedAt),
		UpdatedAt:      formatTime(item.UpdatedAt),
		Tags:           make([]mcpTagRef, 0, len(item.Tags)),
	}
	if fields := strings.TrimSpace(item.CustomFields); fields != "" && fields != "{}" && json.Valid([]byte(fields)) {
		response.CustomFields = json.RawMessage(fields)
	}
	if item.LocationID.Valid {
		id := item.LocationID.Int64
		response.LocationID = &id
		response.Location = idx.paths[id]
	}
	if item.LocationName.Valid {
		response.LocationName = item.LocationName.String
	}
	if item.PurchasePrice.Valid {
		response.PurchasePrice = &item.PurchasePrice.Float64
	}
	if item.PurchaseDate.Valid {
		response.PurchaseDate = item.PurchaseDate.String
	}
	if item.Birthday.Valid {
		response.Birthday = item.Birthday.String
	}
	response.LabelPrinted = mcpLabelPrinted(item)
	if item.WarrantyMonths.Valid {
		response.WarrantyMonths = &item.WarrantyMonths.Int64
	}
	if item.ShortSlug != "" {
		response.ShortURL = joinBaseURL(s.cfg.Server.BaseURL, "/s/"+item.ShortSlug)
	}
	if item.LocationSlug.Valid && item.LocationSlug.String != "" && item.ShortSlug != "" {
		response.PublicURL = joinBaseURL(s.cfg.Server.BaseURL, "/"+item.LocationSlug.String+"/"+item.ShortSlug)
	}
	for _, tag := range item.Tags {
		response.Tags = append(response.Tags, mcpTagRef{ID: tag.ID, Name: tag.Name})
	}
	return response
}

func toMCPLocation(loc db.Location, idx *mcpLocIndex) mcpLocation {
	response := mcpLocation{
		ID:             loc.ID,
		Name:           loc.Name,
		Path:           idx.paths[loc.ID],
		Slug:           loc.Slug,
		Description:    loc.Description,
		LifecycleState: hideActive(loc.LifecycleState),
	}
	if loc.ParentID.Valid {
		response.ParentID = &loc.ParentID.Int64
	}
	return response
}

func toMCPTag(tag db.Tag) mcpTag {
	return mcpTag{
		ID:             tag.ID,
		Name:           tag.Name,
		Color:          tag.Color,
		Description:    tag.Description,
		LifecycleState: hideActive(tag.LifecycleState),
	}
}
