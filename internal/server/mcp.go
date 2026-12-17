package server

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"Solis/internal/cfaccess"
)

const (
	mcpProtocolVersion = "2025-06-18"
	mcpServerVersion   = "0.3.0"
)

var mcpSupportedVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// mcpInstructions is sent once at initialize; clients hand it to the model.
const mcpInstructions = `Solis is a home inventory. Items live in locations and carry tags and a status.
- Locations form a tree and are written as paths, e.g. "Office / Desk shelf".
- Status is one of: In Use, In Storage, Borrowed, Lost, Disposed.
- Start with "overview" to see every location, tag and the item counts.
- Find things with "list_items" (query, location, tag, status). It returns short summaries; "get_item" returns everything about one item.
- Wherever an id is accepted you can give a name instead: location "Garage" or "Office / Desk shelf", tags ["Tools", "Fragile"], get_item name "torque wrench".
- update_* tools change only the fields you send. "move_items" moves many items at once.
- delete_* tools default to "remove", a soft delete that "restore" undoes. "permanent" cannot be undone: ask the user first.
- "print_item_label" prints an item's label (name, QR code, a short note) on the label printer; how the label looks is decided by the printer's own service, not here. Print only when the user asks for it. "preview_item_label" shows the same label as an image and prints nothing.
- If a print ends "unconfirmed" the label has very likely printed: never print it again on your own, ask the user to look at the paper.`

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

type mcpToolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if !s.validMCPOrigin(r) {
		writeMCPHTTPError(w, nil, http.StatusForbidden, -32000, "Forbidden origin")
		return
	}
	// Fast path: API key (constant-time, no bcrypt). Basic auth with the admin
	// password is expensive and guessable, so each attempt first reserves the
	// IP's rate-limit window — concurrent guesses from one IP cannot race past
	// it — and only a successful login releases it again. Failures therefore
	// throttle the IP; successful clients are not slowed down.
	ip := s.clientIP(r)
	authorized := s.mcpAPIKeyAuth(r) || s.mcpAccessAuth(r)
	if !authorized {
		if username, password, hasBasic := r.BasicAuth(); hasBasic {
			if !s.authLimiter.Allow(ip) {
				w.Header().Set("Retry-After", "2")
				writeMCPHTTPError(w, nil, http.StatusTooManyRequests, -32000, "Too many failed authentication attempts. Please wait.")
				return
			}
			usernameOK := constantTimeEqual(username, s.cfg.Admin.Username)
			passwordOK, available := s.pwGate.Check(s.cfg.Admin.PasswordHash, password)
			if !available {
				s.authLimiter.Forget(ip)
				w.Header().Set("Retry-After", "1")
				writeMCPHTTPError(w, nil, http.StatusServiceUnavailable, -32000, "Server busy")
				return
			}
			if usernameOK && passwordOK {
				s.authLimiter.Forget(ip)
				authorized = true
			}
		}
	}
	if !authorized {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-API-Key") != "" {
			log.Printf("mcp auth FAILED from %s", ip)
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="Solis MCP", Basic realm="Solis MCP"`)
		writeMCPHTTPError(w, nil, http.StatusUnauthorized, -32000, "Unauthorized")
		return
	}

	var req mcpRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeMCPHTTPError(w, nil, http.StatusBadRequest, -32700, "Parse error")
		return
	}

	if req.JSONRPC != "2.0" {
		writeMCPJSON(w, http.StatusBadRequest, mcpResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &mcpError{Code: -32600, Message: "Invalid Request"},
		})
		return
	}

	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	switch req.Method {
	case "initialize":
		writeMCPResult(w, req.ID, map[string]any{
			"protocolVersion": negotiateMCPVersion(req.Params),
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    "solis",
				"title":   "Solis home inventory",
				"version": mcpServerVersion,
			},
			"instructions": mcpInstructions,
		})
	case "ping":
		writeMCPResult(w, req.ID, map[string]any{})
	case "tools/list":
		writeMCPResult(w, req.ID, map[string]any{"tools": mcpTools()})
	case "tools/call":
		s.handleMCPToolCall(w, req)
	default:
		// A JSON-RPC error on HTTP 200: an unknown method is a protocol-level
		// answer, and some clients treat a non-2xx status as a dead transport.
		writeMCPError(w, req.ID, -32601, "Method not found: "+req.Method)
	}
}

// handleMCPMethodNotAllowed answers GET/DELETE on /mcp. Solis speaks plain
// request/response JSON over POST and offers no server-sent event stream, which
// the Streamable HTTP transport signals with 405.
func (s *Server) handleMCPMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Allow", "POST")
	writeMCPHTTPError(w, nil, http.StatusMethodNotAllowed, -32000, "Use POST for MCP requests")
}

// negotiateMCPVersion answers with the client's protocol version when Solis
// supports it, and with the newest supported one otherwise.
func negotiateMCPVersion(params json.RawMessage) string {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if len(params) > 0 && json.Unmarshal(params, &p) == nil {
		for _, v := range mcpSupportedVersions {
			if p.ProtocolVersion == v {
				return v
			}
		}
	}
	return mcpProtocolVersion
}

// mcpAPIKeyAuth checks the configured API key via constant-time comparison.
// Returns false (rather than matching) when no API key is configured.
func (s *Server) mcpAPIKeyAuth(r *http.Request) bool {
	if s.cfg.MCP.APIKey == "" {
		return false
	}
	if token := bearerToken(r.Header.Get("Authorization")); token != "" && constantTimeEqual(token, s.cfg.MCP.APIKey) {
		return true
	}
	if token := r.Header.Get("X-API-Key"); token != "" && constantTimeEqual(token, s.cfg.MCP.APIKey) {
		return true
	}
	return false
}

// mcpAccessAuth reports whether Cloudflare Access vouches for the caller: the
// request carries an Access token for the MCP application and an allowed
// email (see [mcp.cloudflare_access]). OAuth clients sign in this way; the
// token is verified here, so reaching this server without passing through
// Access gains nothing.
func (s *Server) mcpAccessAuth(r *http.Request) bool {
	if s.mcpAccess == nil || r.Header.Get(cfaccess.Header) == "" {
		return false
	}
	if _, err := s.mcpAccess.Email(r); err != nil {
		log.Printf("mcp cloudflare access sign-in refused from %s: %v", s.clientIP(r), err)
		return false
	}
	return true
}

func (s *Server) validMCPOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}

	baseURL, err := url.Parse(s.cfg.Server.BaseURL)
	if err != nil || baseURL.Scheme == "" || baseURL.Host == "" {
		return false
	}
	originURL, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(originURL.Scheme, baseURL.Scheme) && strings.EqualFold(originURL.Host, baseURL.Host)
}

func writeMCPResult(w http.ResponseWriter, id json.RawMessage, result any) {
	writeMCPJSON(w, http.StatusOK, mcpResponse{JSONRPC: "2.0", ID: id, Result: result})
}

func writeMCPError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	writeMCPJSON(w, http.StatusOK, mcpResponse{JSONRPC: "2.0", ID: id, Error: &mcpError{Code: code, Message: message}})
}

func writeMCPHTTPError(w http.ResponseWriter, id json.RawMessage, status int, code int, message string) {
	writeMCPJSON(w, status, mcpResponse{JSONRPC: "2.0", ID: id, Error: &mcpError{Code: code, Message: message}})
}

func writeMCPJSON(w http.ResponseWriter, status int, response mcpResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(response)
}

func bearerToken(header string) string {
	const prefix = "Bearer "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(header[len(prefix):])
}

func constantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func boolArg(args map[string]any, key string, fallback bool) bool {
	value, ok := args[key]
	if !ok {
		return fallback
	}
	if boolValue, ok := value.(bool); ok {
		return boolValue
	}
	if stringValue, ok := value.(string); ok {
		parsed, err := strconv.ParseBool(stringValue)
		if err == nil {
			return parsed
		}
	}
	return fallback
}

func stringArg(args map[string]any, key string, fallback string) string {
	value, ok := args[key]
	if !ok {
		return fallback
	}
	if stringValue, ok := value.(string); ok {
		return stringValue
	}
	return fallback
}

func int64Arg(args map[string]any, key string) (int64, bool) {
	value, ok := args[key]
	if !ok {
		return 0, false
	}
	switch typed := value.(type) {
	case float64:
		return int64(typed), true
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	case string:
		parsed, err := strconv.ParseInt(typed, 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func nullableInt64FromArg(args map[string]any, key string, fallback sql.NullInt64) (sql.NullInt64, error) {
	value, ok := args[key]
	if !ok {
		return fallback, nil
	}
	if value == nil {
		return sql.NullInt64{}, nil
	}
	parsed, ok := int64Arg(args, key)
	if !ok {
		return fallback, fmt.Errorf("%s must be an integer or null", key)
	}
	return sql.NullInt64{Int64: parsed, Valid: true}, nil
}

func nullableFloat64FromArg(args map[string]any, key string, fallback sql.NullFloat64) (sql.NullFloat64, error) {
	value, ok := args[key]
	if !ok {
		return fallback, nil
	}
	if value == nil {
		return sql.NullFloat64{}, nil
	}
	switch typed := value.(type) {
	case float64:
		return sql.NullFloat64{Float64: typed, Valid: true}, nil
	case int:
		return sql.NullFloat64{Float64: float64(typed), Valid: true}, nil
	case int64:
		return sql.NullFloat64{Float64: float64(typed), Valid: true}, nil
	case string:
		parsed, err := strconv.ParseFloat(typed, 64)
		if err == nil {
			return sql.NullFloat64{Float64: parsed, Valid: true}, nil
		}
	}
	return fallback, fmt.Errorf("%s must be a number or null", key)
}

func nullableStringFromArg(args map[string]any, key string, fallback sql.NullString) (sql.NullString, error) {
	value, ok := args[key]
	if !ok {
		return fallback, nil
	}
	if value == nil {
		return sql.NullString{}, nil
	}
	stringValue, ok := value.(string)
	if !ok {
		return fallback, fmt.Errorf("%s must be a string or null", key)
	}
	if stringValue == "" {
		return sql.NullString{}, nil
	}
	return sql.NullString{String: stringValue, Valid: true}, nil
}

func int64SliceArg(value any) ([]int64, error) {
	values, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("must be an array")
	}
	result := make([]int64, 0, len(values))
	for _, raw := range values {
		switch typed := raw.(type) {
		case float64:
			result = append(result, int64(typed))
		case int64:
			result = append(result, typed)
		case int:
			result = append(result, int64(typed))
		case string:
			parsed, err := strconv.ParseInt(typed, 10, 64)
			if err != nil {
				return nil, err
			}
			result = append(result, parsed)
		default:
			return nil, fmt.Errorf("contains a non-integer value")
		}
	}
	return result, nil
}

func customFieldsArg(args map[string]any, key string) (string, bool, error) {
	value, ok := args[key]
	if !ok {
		return "", false, nil
	}
	if value == nil {
		return "", true, nil
	}
	if stringValue, ok := value.(string); ok {
		if strings.TrimSpace(stringValue) == "" {
			return "", true, nil
		}
		if json.Valid([]byte(stringValue)) {
			return stringValue, true, nil
		}
		return parseCustomFields(stringValue), true, nil
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return "", false, fmt.Errorf("custom_fields must be a JSON object, string, or null")
	}
	return string(payload), true, nil
}

func formatTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

func joinBaseURL(baseURL, path string) string {
	trimmed := strings.TrimRight(baseURL, "/")
	if trimmed == "" {
		return path
	}
	return trimmed + path
}
