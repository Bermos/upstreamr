// Package config loads the upstreamr configuration file. Secrets come from
// environment variables so the file can be checked in or exported.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/Bermos/upstreamr/internal/domain"
)

// Config is the whole configuration.
type Config struct {
	// Listen is the HTTP listen address.
	Listen string `yaml:"listen"`
	// PublicURL is the externally reachable base URL (OAuth callbacks, MCP).
	PublicURL string `yaml:"public_url"`
	// DataDir holds the database, git cache and generated keys.
	DataDir string `yaml:"data_dir"`
	// Database is the store DSN. Only "sqlite:<path>" is supported for now.
	Database string `yaml:"database"`
	// SecretKey (base64, 32 bytes) encrypts tokens at rest. Prefer the
	// UPSTREAMR_SECRET_KEY environment variable.
	SecretKey string `yaml:"secret_key"`
	// DeployToken authenticates POST /api/deployments. Env: UPSTREAMR_DEPLOY_TOKEN.
	DeployToken string `yaml:"deploy_token"`

	GitHub GitHub `yaml:"github"`
	Sync   Sync   `yaml:"sync"`

	// Workspace seeding. These are applied on start; the UI can change them later.
	Workspace   string              `yaml:"workspace"`
	Repos       []RepoConfig        `yaml:"repos"`
	Integration []IntegrationConfig `yaml:"integration"`
	Categories  []domain.Category   `yaml:"categories"`
	Schedule    *domain.Schedule    `yaml:"schedule"`
	Policies    *domain.Policies    `yaml:"policies"`
	Agents      []AgentConfig       `yaml:"agents"`

	// Dev relaxes cookie security for http://localhost.
	Dev bool `yaml:"dev"`
}

// GitHub holds the OAuth App and webhook settings.
type GitHub struct {
	ClientID     string `yaml:"client_id"`
	ClientSecret string `yaml:"client_secret"` // env UPSTREAMR_GITHUB_CLIENT_SECRET
	// WebhookSecret verifies fork webhooks (GitHub App or repo webhooks).
	// Env UPSTREAMR_GITHUB_WEBHOOK_SECRET.
	WebhookSecret string `yaml:"webhook_secret"`
	// AllowedLogins may sign in to the dashboard. The first login becomes owner.
	AllowedLogins []string `yaml:"allowed_logins"`
	// Scopes requested on sign-in. Default "read:user public_repo".
	Scopes string `yaml:"scopes"`
	APIURL string `yaml:"api_url"`
	WebURL string `yaml:"web_url"`
}

// Sync configures polling.
type Sync struct {
	// NotificationsInterval is the minimum interval for the notifications
	// doorbell (GitHub may ask for more with X-Poll-Interval).
	NotificationsInterval time.Duration `yaml:"notifications_interval"`
	// RepoInterval is the safety-net sweep of every watched repo.
	RepoInterval time.Duration `yaml:"repo_interval"`
	// GitInterval is how often git mirrors are fetched.
	GitInterval time.Duration `yaml:"git_interval"`
	// Disabled turns off all background polling (tests, read-only demos).
	Disabled bool `yaml:"disabled"`
}

// RepoConfig declares a repo by its full name. The forge id is resolved on
// first sync and used from then on, so renames do not break anything.
type RepoConfig struct {
	Name     string `yaml:"name"`
	Role     string `yaml:"role"`
	Upstream string `yaml:"upstream"`
}

// IntegrationConfig declares an integration target.
type IntegrationConfig struct {
	Repo        string `yaml:"repo"`
	Branch      string `yaml:"branch"`
	Base        string `yaml:"base"`
	Environment string `yaml:"environment"`
	Build       string `yaml:"build"`
	Reconcile   bool   `yaml:"reconcile"`
}

// AgentConfig seeds an agent (tokens are always created in the UI or CLI).
type AgentConfig struct {
	Name       string `yaml:"name"`
	ClientKind string `yaml:"client_kind"`
	Delivery   string `yaml:"delivery"`
	Default    bool   `yaml:"default"`
}

// Load reads a config file (optional) and applies env overrides and defaults.
func Load(path string) (*Config, error) {
	c := &Config{}
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		dec := yaml.NewDecoder(strings.NewReader(os.ExpandEnv(string(b))))
		dec.KnownFields(true)
		if err := dec.Decode(c); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	c.applyEnv()
	c.applyDefaults()
	return c, c.Validate()
}

func (c *Config) applyEnv() {
	set := func(dst *string, env string) {
		if v := os.Getenv(env); v != "" {
			*dst = v
		}
	}
	set(&c.Listen, "UPSTREAMR_LISTEN")
	set(&c.PublicURL, "UPSTREAMR_PUBLIC_URL")
	set(&c.DataDir, "UPSTREAMR_DATA_DIR")
	set(&c.Database, "UPSTREAMR_DATABASE")
	set(&c.SecretKey, "UPSTREAMR_SECRET_KEY")
	set(&c.DeployToken, "UPSTREAMR_DEPLOY_TOKEN")
	set(&c.GitHub.ClientID, "UPSTREAMR_GITHUB_CLIENT_ID")
	set(&c.GitHub.ClientSecret, "UPSTREAMR_GITHUB_CLIENT_SECRET")
	set(&c.GitHub.WebhookSecret, "UPSTREAMR_GITHUB_WEBHOOK_SECRET")
	if v := os.Getenv("UPSTREAMR_ALLOWED_LOGINS"); v != "" {
		c.GitHub.AllowedLogins = strings.Split(v, ",")
	}
	if os.Getenv("UPSTREAMR_DEV") == "1" {
		c.Dev = true
	}
}

func (c *Config) applyDefaults() {
	if c.Listen == "" {
		c.Listen = ":8080"
	}
	if c.DataDir == "" {
		c.DataDir = "./data"
	}
	if c.Database == "" {
		c.Database = "sqlite:" + filepath.Join(c.DataDir, "upstreamr.db")
	}
	if c.PublicURL == "" {
		port := c.Listen
		if strings.HasPrefix(port, ":") {
			port = "localhost" + port
		}
		c.PublicURL = "http://" + port
	}
	c.PublicURL = strings.TrimRight(c.PublicURL, "/")
	if c.GitHub.APIURL == "" {
		c.GitHub.APIURL = "https://api.github.com"
	}
	if c.GitHub.WebURL == "" {
		c.GitHub.WebURL = "https://github.com"
	}
	if c.GitHub.Scopes == "" {
		c.GitHub.Scopes = "read:user public_repo"
	}
	if c.Sync.NotificationsInterval == 0 {
		c.Sync.NotificationsInterval = 60 * time.Second
	}
	if c.Sync.RepoInterval == 0 {
		c.Sync.RepoInterval = 5 * time.Minute
	}
	if c.Sync.GitInterval == 0 {
		c.Sync.GitInterval = 10 * time.Minute
	}
	if c.Workspace == "" {
		c.Workspace = "default"
	}
}

// Validate checks the configuration.
func (c *Config) Validate() error {
	if !strings.HasPrefix(c.Database, "sqlite:") {
		return fmt.Errorf("database %q: only sqlite:<path> is supported", c.Database)
	}
	for _, r := range c.Repos {
		if strings.Count(r.Name, "/") != 1 {
			return fmt.Errorf("repo %q: want owner/name", r.Name)
		}
		if r.Role != string(domain.RoleFork) && r.Role != string(domain.RoleUpstream) {
			return fmt.Errorf("repo %q: role must be fork or upstream", r.Name)
		}
		if r.Role == string(domain.RoleFork) && r.Upstream == "" {
			return fmt.Errorf("repo %q: a fork needs upstream", r.Name)
		}
	}
	for _, i := range c.Integration {
		if i.Repo == "" || i.Branch == "" {
			return fmt.Errorf("integration target needs repo and branch")
		}
		if i.Build != "" && i.Build != string(domain.BuildMerge) && i.Build != string(domain.BuildReplay) {
			return fmt.Errorf("integration %s: build must be merge or replay", i.Repo)
		}
	}
	return nil
}

// SQLitePath returns the database path for a sqlite DSN.
func (c *Config) SQLitePath() string { return strings.TrimPrefix(c.Database, "sqlite:") }

// GitHubConfigured reports whether OAuth is set up.
func (c *Config) GitHubConfigured() bool {
	return c.GitHub.ClientID != "" && c.GitHub.ClientSecret != ""
}

// Normalize strips a "gh:" prefix used in the design doc examples.
func Normalize(name string) string { return strings.TrimPrefix(name, "gh:") }
