package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"Solis/internal/cfaccess"
	"Solis/internal/labelprint"
	"golang.org/x/crypto/bcrypt"
)

type Config struct {
	Server     ServerConfig     `toml:"server"`
	Admin      AdminConfig      `toml:"admin"`
	MCP        MCPConfig        `toml:"mcp"`
	Database   DatabaseConfig   `toml:"database"`
	Slugs      SlugConfig       `toml:"slugs"`
	Upload     UploadConfig     `toml:"upload"`
	Found      FoundConfig      `toml:"found"`
	SMTP       SMTPConfig       `toml:"smtp"`
	Shortlinks ShortlinksConfig `toml:"shortlinks"`
	Labels     LabelsConfig     `toml:"labels"`
	// Users are the people with an inventory of their own ([[users]]). The
	// first entry is the owner, who holds everything from before there were
	// users. Without any entry Solis has one implicit owner, as it always had.
	Users []UserConfig `toml:"users"`
}

// UserConfig is one [[users]] entry.
type UserConfig struct {
	// Email is how the user is recognised: their Cloudflare Access email.
	Email string `toml:"email"`
	// Name is shown in the admin pages (the email when empty).
	Name string `toml:"name"`
	// FoundContact and FoundNotifyTo replace [found] contact and notify_to
	// for this user's items; empty means the [found] value.
	FoundContact  string `toml:"found_contact"`
	FoundNotifyTo string `toml:"found_notify_to"`
	// MCPAPIKey is an MCP key of this user's own (optional). The shared
	// [mcp] api_key always acts as the owner.
	MCPAPIKey string `toml:"mcp_api_key"`
}

// MinUserMCPKeyLength is the shortest per-user MCP key accepted.
const MinUserMCPKeyLength = 32

var userEmailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

// validateUsers checks [[users]] and, where Cloudflare Access sign-in is set
// up without its own email list, lets the users' emails be that list.
func (c *Config) validateUsers() error {
	seen := map[string]bool{}
	keys := map[string]bool{}
	for i := range c.Users {
		u := &c.Users[i]
		u.Email = strings.TrimSpace(u.Email)
		where := fmt.Sprintf("users[%d]", i)
		if !userEmailRe.MatchString(u.Email) {
			return fmt.Errorf("%s: email must be an email address", where)
		}
		lower := strings.ToLower(u.Email)
		if seen[lower] {
			return fmt.Errorf("%s: %s is listed twice", where, u.Email)
		}
		seen[lower] = true
		if u.FoundNotifyTo != "" && !userEmailRe.MatchString(strings.TrimSpace(u.FoundNotifyTo)) {
			return fmt.Errorf("%s: found_notify_to must be an email address", where)
		}
		// Never echo a key, not even a wrong one.
		if u.MCPAPIKey != "" {
			if len(u.MCPAPIKey) < MinUserMCPKeyLength {
				return fmt.Errorf("%s: mcp_api_key must be at least %d characters", where, MinUserMCPKeyLength)
			}
			if keys[u.MCPAPIKey] || u.MCPAPIKey == c.MCP.APIKey {
				return fmt.Errorf("%s: mcp_api_key is used twice (each user needs a key of their own, different from [mcp] api_key)", where)
			}
			keys[u.MCPAPIKey] = true
		}
	}
	if len(c.Users) > 0 {
		emails := make([]string, len(c.Users))
		for i, u := range c.Users {
			emails[i] = u.Email
		}
		for _, access := range []*cfaccess.Config{&c.Admin.CloudflareAccess, &c.MCP.CloudflareAccess} {
			if access.TeamDomain != "" && access.AUD != "" && len(access.Emails) == 0 {
				access.Emails = emails
			}
		}
	}
	return nil
}

// LabelsConfig lists the label services Solis can print item labels on.
// Without a target the feature is off everywhere.
type LabelsConfig struct {
	Targets []LabelTarget `toml:"targets"`
}

// LabelTarget is one label service (and so one printer and paper) reached
// with niimbot's "apps" protocol. Solis sends it an item's name, QR link and
// a note; the service owns the label's layout.
type LabelTarget struct {
	// Name is shown in the print dialog; ID is the short handle used in URLs
	// and MCP arguments.
	Name string `toml:"name"`
	ID   string `toml:"id"`
	// URL is the service's apps address, e.g. http://100.64.0.5:8768.
	URL string `toml:"url"`
	// App and Key are this application's id and pre-shared key there.
	App string `toml:"app"`
	Key string `toml:"key"`
	// Default marks the target the dialog and the MCP tools start with;
	// without one it is the first in the list.
	Default bool `toml:"default"`
	// NoteFrom says which item field fills the label's note unless a print
	// overrides it: public_note (the default), model_number, location,
	// description or none.
	NoteFrom string `toml:"note_from"`
}

// Values of LabelTarget.NoteFrom.
const (
	NoteFromPublicNote  = "public_note"
	NoteFromModelNumber = "model_number"
	NoteFromLocation    = "location"
	NoteFromDescription = "description"
	NoteFromNone        = "none"
)

var labelTargetID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// validate checks the targets and fills in their defaults.
func (c *LabelsConfig) validate() error {
	seen := map[string]bool{}
	defaults := 0
	for i := range c.Targets {
		t := &c.Targets[i]
		where := fmt.Sprintf("labels.targets[%d]", i)
		if !labelTargetID.MatchString(t.ID) {
			return fmt.Errorf("%s: id must be 1 to 32 lower-case letters, digits or dashes, not %q", where, t.ID)
		}
		where = fmt.Sprintf("labels target %q", t.ID)
		if seen[t.ID] {
			return fmt.Errorf("%s: the id is used twice", where)
		}
		seen[t.ID] = true
		if t.Name == "" {
			t.Name = t.ID
		}
		u, err := url.Parse(t.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("%s: url must be an http(s) URL", where)
		}
		if t.App == "" {
			return fmt.Errorf("%s: app is required (this application's id at the label service)", where)
		}
		// Never echo the key, not even a wrong one.
		if _, err := labelprint.ParseKey(t.Key); err != nil {
			return fmt.Errorf("%s: %v", where, err)
		}
		switch t.NoteFrom {
		case "":
			t.NoteFrom = NoteFromPublicNote
		case NoteFromPublicNote, NoteFromModelNumber, NoteFromLocation, NoteFromDescription, NoteFromNone:
		default:
			return fmt.Errorf("%s: note_from must be public_note, model_number, location, description or none, not %q", where, t.NoteFrom)
		}
		if t.Default {
			defaults++
		}
	}
	if defaults > 1 {
		return fmt.Errorf("labels: only one target may be the default")
	}
	if defaults == 0 && len(c.Targets) > 0 {
		c.Targets[0].Default = true
	}
	return nil
}

// ShortlinksConfig chooses what the QR codes on item labels point to.
//
// With provider "builtin" (the default) a QR code encodes this server's own
// <base_url>/s/<slug>. With provider "glimmer", Solis asks a Glimmer instance
// for a short link to that address and encodes Glimmer's URL instead, which is
// shorter and so gives a smaller QR code. The built-in link keeps working
// either way, so labels printed earlier stay valid.
type ShortlinksConfig struct {
	Provider string `toml:"provider"` // "builtin" or "glimmer"
	// GlimmerURL is where Glimmer's API is reached: its public URL, or
	// http://127.0.0.1:<port> when it runs on the same machine.
	GlimmerURL string `toml:"glimmer_url"`
	// GlimmerAPIKey is this application's key from Glimmer's [[api.keys]].
	GlimmerAPIKey string `toml:"glimmer_api_key"`
}

// FoundConfig controls the public "found item" page and its reports.
type FoundConfig struct {
	// Contact is shown to anyone who opens an item's public page, e.g.
	// "If found, please email lost@example.com". Publish only a contact you
	// are comfortable making public.
	Contact string `toml:"contact"`
	// NotifyTo receives an email for each found-item report (needs [smtp]).
	NotifyTo string `toml:"notify_to"`
}

// SMTPConfig is the outgoing mail server used for found-item notifications.
// Port 465 uses implicit TLS; any other port must offer STARTTLS (mail is
// never sent in the clear, except to a server on localhost).
type SMTPConfig struct {
	Host     string `toml:"host"`
	Port     int    `toml:"port"`
	Username string `toml:"username"`
	Password string `toml:"password"`
	From     string `toml:"from"`
}

type ServerConfig struct {
	// Host is the address to listen on. Empty (the default) listens on all
	// interfaces; set it to 127.0.0.1 when a reverse proxy on the same machine
	// is the only thing that should reach the app.
	Host         string `toml:"host"`
	Port         int    `toml:"port"`
	BaseURL      string `toml:"base_url"`
	ReadTimeout  string `toml:"read_timeout"`
	WriteTimeout string `toml:"write_timeout"`
	Language     string `toml:"language"`
	// TrustProxy controls whether X-Forwarded-For / X-Real-Ip are honoured for
	// client IP detection. Only enable behind a trusted reverse proxy;
	// otherwise a client can spoof them to bypass rate limiting.
	TrustProxy bool `toml:"trust_proxy"`
	// ProxyHops is how many trusted proxies sit in front of the server when
	// TrustProxy is on (default 1). The client IP is taken that many entries
	// from the right of X-Forwarded-For. Use 2 for Cloudflare -> nginx -> app.
	ProxyHops int `toml:"proxy_hops"`
	// MaxConcurrent caps the number of in-flight requests (503 beyond it).
	MaxConcurrent int `toml:"max_concurrent"`
	// PublicItems controls whether visitors who are not logged in can open an
	// item's page — e.g. someone who finds a lost item and scans its QR label.
	// They get the finder's page at /s/<slug>, which stays the URL they see
	// (a guest on /<location>/<slug> is sent to /s/<slug>, so the location is
	// never shown): the item's name, its public note, the date it came to its
	// owner, whether it is missing, the owner's [found] contact and the
	// "I found this" report. Nothing else. Item slugs are short and derived
	// from the item ID, so these pages can be enumerated: keep anything
	// sensitive out of names and public notes, or set this to false to
	// require a login.
	PublicItems bool `toml:"public_items"`
	// PublicLocations controls whether visitors who are not logged in can
	// open a location page (its name and description; never its contents).
	PublicLocations bool `toml:"public_locations"`
}

type AdminConfig struct {
	Username     string `toml:"username"`
	PasswordHash string `toml:"password_hash"`
	SessionHours int    `toml:"session_hours"`
	// CloudflareAccess, when set, signs a visitor in to /admin without the
	// password form if Cloudflare Access sent a valid token for an allowed
	// email. The password login keeps working.
	CloudflareAccess cfaccess.Config `toml:"cloudflare_access"`
}

type MCPConfig struct {
	Enabled bool   `toml:"enabled"`
	APIKey  string `toml:"api_key"`
	// CloudflareAccess, when set, also lets in a request that Cloudflare
	// Access has authenticated for the MCP application: this is how OAuth
	// clients (Access "Managed OAuth") sign in, without the API key. Use an
	// Access application of its own here, not the one that protects /admin.
	CloudflareAccess cfaccess.Config `toml:"cloudflare_access"`
}

type DatabaseConfig struct {
	Path string `toml:"path"`
}

type SlugConfig struct {
	Length int `toml:"length"`
}

type UploadConfig struct {
	Dir     string `toml:"dir"`
	MaxSize int64  `toml:"max_size_mb"`
}

func (c *ServerConfig) ReadTimeoutDuration() time.Duration {
	d, err := time.ParseDuration(c.ReadTimeout)
	if err != nil {
		return 5 * time.Second
	}
	return d
}

func (c *ServerConfig) WriteTimeoutDuration() time.Duration {
	d, err := time.ParseDuration(c.WriteTimeout)
	if err != nil {
		return 10 * time.Second
	}
	return d
}

// UsesDefaultPassword reports whether the admin password is still the
// well-known default ("admin") that ships in config.toml.example.
func (c *Config) UsesDefaultPassword() bool {
	return bcrypt.CompareHashAndPassword([]byte(c.Admin.PasswordHash), []byte("admin")) == nil
}

// LocalOnly reports whether base_url points at this machine (localhost or a
// loopback address), i.e. the instance is not meant to be reached by others.
func (c *Config) LocalOnly() bool {
	u, err := url.Parse(c.Server.BaseURL)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func Load(path string) (*Config, error) {
	cfg := &Config{
		Server: ServerConfig{
			Port:            8889,
			BaseURL:         "http://localhost:8889",
			ReadTimeout:     "5s",
			WriteTimeout:    "10s",
			Language:        "en",
			TrustProxy:      false,
			ProxyHops:       1,
			MaxConcurrent:   64,
			PublicItems:     true,
			PublicLocations: true,
		},
		Admin: AdminConfig{
			Username:     "admin",
			SessionHours: 24,
		},
		Database: DatabaseConfig{
			Path: "./data/solis.db",
		},
		Slugs: SlugConfig{
			Length: 4, // 4 characters gives plenty of short URL combinations (1.6M+) for home inventories
		},
		Upload: UploadConfig{
			Dir:     "./data/uploads",
			MaxSize: 10, // 10MB is plenty for home receipts and item photos
		},
		SMTP: SMTPConfig{Port: 587},
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config: %w", err)
	}

	if err := toml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}

	if cfg.Admin.PasswordHash == "" {
		return nil, fmt.Errorf("admin.password_hash is required in config")
	}

	switch cfg.Shortlinks.Provider {
	case "", "builtin":
		cfg.Shortlinks.Provider = "builtin"
	case "glimmer":
		u, err := url.Parse(cfg.Shortlinks.GlimmerURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("shortlinks.glimmer_url must be an http(s) URL when provider is \"glimmer\"")
		}
		if cfg.Shortlinks.GlimmerAPIKey == "" {
			return nil, fmt.Errorf("shortlinks.glimmer_api_key is required when provider is \"glimmer\"")
		}
	default:
		return nil, fmt.Errorf("shortlinks.provider must be \"builtin\" or \"glimmer\", not %q", cfg.Shortlinks.Provider)
	}

	if err := cfg.Labels.validate(); err != nil {
		return nil, err
	}
	if err := cfg.validateUsers(); err != nil {
		return nil, err
	}

	if cfg.Server.ProxyHops < 1 {
		cfg.Server.ProxyHops = 1
	}
	if cfg.Server.MaxConcurrent <= 0 {
		cfg.Server.MaxConcurrent = 64
	}
	if cfg.Upload.MaxSize <= 0 {
		cfg.Upload.MaxSize = 10
	}

	return cfg, nil
}
