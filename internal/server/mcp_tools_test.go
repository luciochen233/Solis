package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"Solis/internal/config"
	"Solis/internal/db"
	"Solis/internal/httpguard"
)

func newMCPTestServer(t *testing.T) *Server {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "solis.db"))
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	return &Server{
		cfg: &config.Config{
			Server: config.ServerConfig{BaseURL: "http://localhost:8889"},
			Slugs:  config.SlugConfig{Length: 4},
			MCP:    config.MCPConfig{Enabled: true, APIKey: "test-key"},
		},
		db:          database,
		authLimiter: httpguard.NewRateLimiter(2 * time.Second),
		pwGate:      httpguard.NewPasswordGate(1),
	}
}

// rpc sends one JSON-RPC request through the HTTP handler.
func rpc(t *testing.T, srv *Server, method string, params any) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer test-key")
	rec := httptest.NewRecorder()
	srv.handleMCP(rec, req)
	var decoded map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("%s: response is not JSON: %v (%s)", method, err, rec.Body.String())
	}
	return rec.Code, decoded
}

// call runs a tool and returns its text and whether it reported an error.
func call(t *testing.T, srv *Server, tool string, args map[string]any) (string, bool) {
	t.Helper()
	code, decoded := rpc(t, srv, "tools/call", map[string]any{"name": tool, "arguments": args})
	if code != http.StatusOK {
		t.Fatalf("%s: HTTP %d", tool, code)
	}
	result, ok := decoded["result"].(map[string]any)
	if !ok {
		t.Fatalf("%s: no result: %v", tool, decoded)
	}
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	return text, result["isError"].(bool)
}

func mustCall(t *testing.T, srv *Server, tool string, args map[string]any) map[string]any {
	t.Helper()
	text, isError := call(t, srv, tool, args)
	if isError {
		t.Fatalf("%s failed: %s", tool, text)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("%s: result is not an object: %s", tool, text)
	}
	return decoded
}

func mustFail(t *testing.T, srv *Server, tool string, args map[string]any, wants ...string) {
	t.Helper()
	text, isError := call(t, srv, tool, args)
	if !isError {
		t.Fatalf("%s: expected an error, got %s", tool, text)
	}
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Fatalf("%s: error %q does not mention %q", tool, text, want)
		}
	}
}

func seedMCP(t *testing.T, srv *Server) {
	t.Helper()
	mustCall(t, srv, "create_location", map[string]any{"name": "Office"})
	mustCall(t, srv, "create_location", map[string]any{"name": "Garage"})
	mustCall(t, srv, "create_location", map[string]any{"name": "Shelf", "parent": "Office"})
	mustCall(t, srv, "create_location", map[string]any{"name": "Shelf", "parent": "Garage"})
	mustCall(t, srv, "create_tag", map[string]any{"name": "Tools"})
	mustCall(t, srv, "create_tag", map[string]any{"name": "Cables"})
	mustCall(t, srv, "create_item", map[string]any{"name": "Torque wrench", "location": "Garage", "tags": []any{"tools"}})
	mustCall(t, srv, "create_item", map[string]any{"name": "USB-C cable", "location": "office / shelf", "tags": []any{"Cables"}, "status": "in use", "quantity": 4})
	mustCall(t, srv, "create_item", map[string]any{"name": "HDMI cable", "location": "Office", "tags": []any{"Cables"}, "status": "Borrowed"})
}

func TestMCPInitializeAndTransport(t *testing.T) {
	srv := newMCPTestServer(t)

	_, decoded := rpc(t, srv, "initialize", map[string]any{"protocolVersion": "2025-03-26"})
	result := decoded["result"].(map[string]any)
	if result["protocolVersion"] != "2025-03-26" {
		t.Fatalf("expected the client's supported version back, got %v", result["protocolVersion"])
	}
	if !strings.Contains(result["instructions"].(string), "overview") {
		t.Fatalf("instructions should point at overview: %v", result["instructions"])
	}
	_, decoded = rpc(t, srv, "initialize", map[string]any{"protocolVersion": "1999-01-01"})
	if got := decoded["result"].(map[string]any)["protocolVersion"]; got != mcpProtocolVersion {
		t.Fatalf("unknown version should fall back to %s, got %v", mcpProtocolVersion, got)
	}

	if code, decoded := rpc(t, srv, "ping", nil); code != http.StatusOK || decoded["result"] == nil {
		t.Fatalf("ping: %d %v", code, decoded)
	}
	if code, decoded := rpc(t, srv, "resources/list", nil); code != http.StatusOK || decoded["error"] == nil {
		t.Fatalf("unknown method should be a JSON-RPC error on HTTP 200, got %d %v", code, decoded)
	}

	rec := httptest.NewRecorder()
	srv.handleMCPMethodNotAllowed(rec, httptest.NewRequest(http.MethodGet, "/mcp", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST" {
		t.Fatalf("GET /mcp: %d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
}

// Every listed tool must be callable, and every schema must be closed so that
// a misspelt argument is reported instead of ignored.
func TestMCPEveryListedToolHasAHandler(t *testing.T) {
	srv := newMCPTestServer(t)
	for _, tool := range mcpTools() {
		name := tool["name"].(string)
		_, decoded := rpc(t, srv, "tools/call", map[string]any{"name": name, "arguments": map[string]any{}})
		if decoded["error"] != nil {
			t.Errorf("%s is listed but not handled: %v", name, decoded["error"])
		}
		if tool["description"] == "" || tool["inputSchema"].(map[string]any)["additionalProperties"] != false {
			t.Errorf("%s: needs a description and a closed schema", name)
		}
		mustFail(t, srv, name, map[string]any{"no_such_argument": 1}, "unknown argument", "no_such_argument")
	}
}

func TestMCPNamesInsteadOfIDs(t *testing.T) {
	srv := newMCPTestServer(t)
	seedMCP(t, srv)

	item := mustCall(t, srv, "get_item", map[string]any{"name": "usb-c"})
	if item["location"] != "Office / Shelf" || item["status"] != "In Use" {
		t.Fatalf("expected path and normalised status, got %v / %v", item["location"], item["status"])
	}
	if tags := item["tags"].([]any); len(tags) != 1 || tags[0].(map[string]any)["name"] != "Cables" {
		t.Fatalf("expected the Cables tag, got %v", item["tags"])
	}
	bySlug := mustCall(t, srv, "get_item", map[string]any{"slug": item["short_url"]})
	if bySlug["id"] != item["id"] {
		t.Fatalf("lookup by short URL returned %v", bySlug["id"])
	}

	// "Shelf" exists twice; the error must offer both paths.
	mustFail(t, srv, "create_item", map[string]any{"name": "Box", "location": "Shelf"}, "ambiguous", "Office / Shelf", "Garage / Shelf")
	mustFail(t, srv, "create_item", map[string]any{"name": "Box", "location": "Attic"}, "not found", "Garage", "create_location")
	mustFail(t, srv, "create_item", map[string]any{"name": "Box", "tags": []any{"Nope"}}, "not found", "Tools", "create_tag")
	mustFail(t, srv, "create_item", map[string]any{"name": "Box", "status": "Broken"}, "In Storage")
	mustFail(t, srv, "create_item", map[string]any{"name": "Box", "purchase_date": "March 2"}, "YYYY-MM-DD")
	mustFail(t, srv, "get_item", map[string]any{"name": "cable"}, "2 items match", "USB-C cable", "HDMI cable")
	mustFail(t, srv, "create_tag", map[string]any{"name": "tools"}, "already exists")
}

func TestMCPListItemsFiltersAndPaging(t *testing.T) {
	srv := newMCPTestServer(t)
	seedMCP(t, srv)

	count := func(args map[string]any) int {
		t.Helper()
		return int(mustCall(t, srv, "list_items", args)["total"].(float64))
	}
	if got := count(nil); got != 3 {
		t.Fatalf("all items: %d", got)
	}
	if got := count(map[string]any{"location": "Office"}); got != 2 {
		t.Fatalf("Office with sub-locations: %d", got)
	}
	if got := count(map[string]any{"location": "Office", "include_sublocations": false}); got != 1 {
		t.Fatalf("Office only: %d", got)
	}
	if got := count(map[string]any{"tag": "cables", "status": "borrowed"}); got != 1 {
		t.Fatalf("tag and status: %d", got)
	}
	if got := count(map[string]any{"query": "cable office"}); got != 2 {
		t.Fatalf("all words must match somewhere: %d", got)
	}
	if got := count(map[string]any{"query": "cable garage"}); got != 0 {
		t.Fatalf("no cable is in the garage: %d", got)
	}

	page := mustCall(t, srv, "list_items", map[string]any{"limit": 2})
	if page["returned"].(float64) != 2 || page["next_offset"].(float64) != 2 {
		t.Fatalf("paging: %v", page)
	}
	summary := page["items"].([]any)[0].(map[string]any)
	if _, has := summary["created_at"]; has || summary["location"] == nil {
		t.Fatalf("list rows should be short summaries with a location path: %v", summary)
	}
	last := mustCall(t, srv, "list_items", map[string]any{"limit": 2, "offset": 2})
	if last["returned"].(float64) != 1 || last["next_offset"] != nil {
		t.Fatalf("last page: %v", last)
	}
}

func TestMCPMoveTagsAndLifecycle(t *testing.T) {
	srv := newMCPTestServer(t)
	seedMCP(t, srv)
	wrench := mustCall(t, srv, "get_item", map[string]any{"name": "Torque wrench"})
	id := wrench["id"]

	moved := mustCall(t, srv, "move_items", map[string]any{"ids": []any{id, float64(9999)}, "location": "Garage / Shelf"})
	if len(moved["moved"].([]any)) != 1 || len(moved["not_found"].([]any)) != 1 || moved["location"] != "Garage / Shelf" {
		t.Fatalf("move_items: %v", moved)
	}

	updated := mustCall(t, srv, "update_item", map[string]any{"id": id, "add_tags": []any{"Cables"}, "remove_tags": []any{"Tools"}})
	if tags := updated["tags"].([]any); len(tags) != 1 || tags[0].(map[string]any)["name"] != "Cables" {
		t.Fatalf("add_tags/remove_tags: %v", updated["tags"])
	}
	if updated["location"] != "Garage / Shelf" {
		t.Fatalf("an update that does not mention location must keep it: %v", updated["location"])
	}

	removed := mustCall(t, srv, "delete_item", map[string]any{"id": id})
	if removed["lifecycle_state"] != "removed" || removed["undo"] == nil {
		t.Fatalf("default delete should be a soft remove with an undo hint: %v", removed)
	}
	if got := mustCall(t, srv, "list_items", nil)["total"].(float64); got != 2 {
		t.Fatalf("removed items are hidden by default: %v", got)
	}
	mustCall(t, srv, "delete_item", map[string]any{"id": id, "action": "restore"})

	overview := mustCall(t, srv, "overview", nil)
	if overview["items"].(map[string]any)["total"].(float64) != 3 {
		t.Fatalf("overview: %v", overview["items"])
	}
	for _, row := range overview["locations"].([]any) {
		loc := row.(map[string]any)
		if loc["path"] == "Office" && (loc["items"].(float64) != 1 || loc["items_including_sublocations"].(float64) != 2) {
			t.Fatalf("Office counts: %v", loc)
		}
	}

	office := mustCall(t, srv, "get_item", map[string]any{"name": "HDMI cable"})["location_id"]
	mustFail(t, srv, "update_location", map[string]any{"id": office, "parent": "Office / Shelf"}, "inside itself")
}
