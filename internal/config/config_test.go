package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultPasswordAndLocalOnly(t *testing.T) {
	// The hash shipped in config.toml.example (password "admin").
	const exampleHash = "$2a$10$WXBoF7ZB7fIRl5smdGH9seqlNbXWiCS7ZbGNk0ONb9xjS8499gBpu"
	c := &Config{Admin: AdminConfig{PasswordHash: exampleHash}}
	if !c.UsesDefaultPassword() {
		t.Error("the example hash should be detected as the default password")
	}
	c.Admin.PasswordHash = "$2a$04$abcdefghijklmnopqrstuuJ0J8V0e0zY0Y0Y0Y0Y0Y0Y0Y0Y0Y0Y0" // not a hash of "admin"
	if c.UsesDefaultPassword() {
		t.Error("a different hash must not be reported as the default password")
	}

	for baseURL, want := range map[string]bool{
		"http://localhost:8889":    true,
		"http://127.0.0.1:8889":    true,
		"http://[::1]:8889":        true,
		"https://solis.example":    false,
		"http://192.168.1.20:8889": false,
		"":                         false,
	} {
		c.Server.BaseURL = baseURL
		if got := c.LocalOnly(); got != want {
			t.Errorf("LocalOnly(%q) = %v, want %v", baseURL, got, want)
		}
	}
}

func TestShortlinksProviderIsValidated(t *testing.T) {
	load := func(body string) (*Config, error) {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte("[admin]\npassword_hash = \"x\"\n"+body), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	if cfg, err := load(""); err != nil || cfg.Shortlinks.Provider != "builtin" {
		t.Errorf("default provider: %v %+v", err, cfg)
	}
	if _, err := load("[shortlinks]\nprovider = \"glimmer\"\nglimmer_url = \"http://127.0.0.1:8888\"\nglimmer_api_key = \"k\"\n"); err != nil {
		t.Errorf("valid glimmer config rejected: %v", err)
	}
	for name, body := range map[string]string{
		"unknown provider": "[shortlinks]\nprovider = \"bitly\"\n",
		"missing url":      "[shortlinks]\nprovider = \"glimmer\"\nglimmer_api_key = \"k\"\n",
		"missing key":      "[shortlinks]\nprovider = \"glimmer\"\nglimmer_url = \"http://127.0.0.1:8888\"\n",
		"non-http url":     "[shortlinks]\nprovider = \"glimmer\"\nglimmer_url = \"ftp://x\"\nglimmer_api_key = \"k\"\n",
	} {
		if _, err := load(body); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestLabelTargetsAreValidated(t *testing.T) {
	const key = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
	load := func(body string) (*Config, error) {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte("[admin]\npassword_hash = \"x\"\n"+body), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	target := func(id, extra string) string {
		return "[[labels.targets]]\nid = \"" + id + "\"\nurl = \"http://100.64.0.5:8768\"\napp = \"solis\"\nkey = \"" + key + "\"\n" + extra
	}

	if cfg, err := load(""); err != nil || len(cfg.Labels.Targets) != 0 {
		t.Errorf("no section: %v %+v", err, cfg)
	}

	// Defaults: the name falls back to the id, the note to the public note,
	// and the first target is the default when none is marked.
	cfg, err := load(target("home", "") + target("office", "name = \"Office\"\nnote_from = \"location\"\n"))
	if err != nil {
		t.Fatalf("valid targets rejected: %v", err)
	}
	home, office := cfg.Labels.Targets[0], cfg.Labels.Targets[1]
	if home.Name != "home" || home.NoteFrom != NoteFromPublicNote || !home.Default {
		t.Errorf("first target: %+v", home)
	}
	if office.Name != "Office" || office.NoteFrom != NoteFromLocation || office.Default {
		t.Errorf("second target: %+v", office)
	}
	if cfg, err := load(target("home", "") + target("office", "default = true\n")); err != nil || cfg.Labels.Targets[0].Default || !cfg.Labels.Targets[1].Default {
		t.Errorf("explicit default: %v %+v", err, cfg)
	}

	for name, body := range map[string]string{
		"duplicate id":  target("home", "") + target("home", ""),
		"bad id":        target("Home Printer", ""),
		"missing id":    "[[labels.targets]]\nurl = \"http://100.64.0.5:8768\"\napp = \"solis\"\nkey = \"" + key + "\"\n",
		"two defaults":  target("a", "default = true\n") + target("b", "default = true\n"),
		"bad note_from": target("home", "note_from = \"serial_number\"\n"),
		"non-http url":  "[[labels.targets]]\nid = \"home\"\nurl = \"tcp://100.64.0.5:8768\"\napp = \"solis\"\nkey = \"" + key + "\"\n",
		"missing app":   "[[labels.targets]]\nid = \"home\"\nurl = \"http://100.64.0.5:8768\"\nkey = \"" + key + "\"\n",
		"short key":     "[[labels.targets]]\nid = \"home\"\nurl = \"http://100.64.0.5:8768\"\napp = \"solis\"\nkey = \"c2VjcmV0\"\n",
		"missing key":   "[[labels.targets]]\nid = \"home\"\nurl = \"http://100.64.0.5:8768\"\napp = \"solis\"\n",
	} {
		_, err := load(body)
		if err == nil {
			t.Errorf("%s: expected an error", name)
		} else if strings.Contains(err.Error(), "c2VjcmV0") {
			t.Errorf("%s: the error repeats the key: %v", name, err)
		}
	}
}

func TestUsersAreValidated(t *testing.T) {
	load := func(body string) (*Config, error) {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte("[admin]\npassword_hash = \"x\"\n[mcp]\napi_key = \"shared-key-shared-key-shared-key-1\"\n"+body), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	keyA := strings.Repeat("a", MinUserMCPKeyLength)
	keyB := strings.Repeat("b", MinUserMCPKeyLength)

	cfg, err := load(`
[[users]]
email = " owner@example.com "
name = "Owner"
[[users]]
email = "second@example.com"
found_contact = "Call the second user"
found_notify_to = "second@example.com"
mcp_api_key = "` + keyB + `"
`)
	if err != nil {
		t.Fatalf("valid users rejected: %v", err)
	}
	if len(cfg.Users) != 2 || cfg.Users[0].Email != "owner@example.com" || cfg.Users[1].MCPAPIKey != keyB {
		t.Errorf("users: %+v", cfg.Users)
	}
	if cfg, err := load(""); err != nil || len(cfg.Users) != 0 {
		t.Errorf("no users: %v %+v", err, cfg)
	}

	for name, body := range map[string]string{
		"not an email":      "[[users]]\nemail = \"owner\"\n",
		"no email":          "[[users]]\nname = \"x\"\n",
		"twice":             "[[users]]\nemail = \"a@example.com\"\n[[users]]\nemail = \"A@example.com\"\n",
		"bad notify":        "[[users]]\nemail = \"a@example.com\"\nfound_notify_to = \"nobody\"\n",
		"short key":         "[[users]]\nemail = \"a@example.com\"\nmcp_api_key = \"short\"\n",
		"shared key":        "[[users]]\nemail = \"a@example.com\"\nmcp_api_key = \"" + keyA + "\"\n[[users]]\nemail = \"b@example.com\"\nmcp_api_key = \"" + keyA + "\"\n",
		"same as [mcp] key": "[[users]]\nemail = \"a@example.com\"\nmcp_api_key = \"shared-key-shared-key-shared-key-1\"\n",
	} {
		_, err := load(body)
		if err == nil {
			t.Errorf("%s: expected an error", name)
			continue
		}
		if strings.Contains(err.Error(), keyA) || strings.Contains(err.Error(), "shared-key") || strings.Contains(err.Error(), "short\"") {
			t.Errorf("%s: the error shows a key: %v", name, err)
		}
	}
}

// With users and an Access application that names no emails, the users'
// emails are the allowlist; a list given in the config is kept as it is.
func TestUsersFillEmptyAccessAllowlists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	body := `
[admin]
password_hash = "x"
[admin.cloudflare_access]
team_domain = "team.cloudflareaccess.com"
aud = "aud-admin"
[mcp.cloudflare_access]
team_domain = "team.cloudflareaccess.com"
aud = "aud-mcp"
emails = ["only@example.com"]
[[users]]
email = "owner@example.com"
[[users]]
email = "second@example.com"
`
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cfg.Admin.CloudflareAccess.Emails, ","); got != "owner@example.com,second@example.com" {
		t.Errorf("admin allowlist = %q", got)
	}
	if got := strings.Join(cfg.MCP.CloudflareAccess.Emails, ","); got != "only@example.com" {
		t.Errorf("mcp allowlist = %q, want the configured one kept", got)
	}
}
