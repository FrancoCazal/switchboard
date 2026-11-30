// Package config reads switchboard's configuration: the providers and their
// models, the profiles that order them, and the clients allowed to call.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Model is one model at one provider: what it can do and what the provider
// lets an account send it. A zero limit means no limit is tracked.
type Model struct {
	RPM int `json:"rpm"` // requests per minute
	RPD int `json:"rpd"` // requests per day, in the provider's day
	TPM int `json:"tpm"` // tokens per minute
	TPD int `json:"tpd"` // tokens per day

	Context    int  `json:"context"`     // tokens the model takes in; 0 = not checked
	Tools      bool `json:"tools"`       // takes `tools`
	JSONSchema bool `json:"json_schema"` // takes response_format of type json_schema
	Vision     bool `json:"vision"`      // takes image parts in messages
}

// Provider is an OpenAI-compatible endpoint.
type Provider struct {
	BaseURL string `json:"base_url"`
	// The environment variable that holds the key; the key itself never goes
	// in the file.
	APIKeyEnv string `json:"api_key_env"`
	// The provider may use requests to train its models. Private routes skip it.
	TrainsOnData bool `json:"trains_on_data"`
	// The time zone the provider's daily limits reset in. Default: UTC.
	DayResetsIn string `json:"day_resets_in"`
	// Ask for token usage at the end of a stream (stream_options.include_usage).
	StreamUsage bool             `json:"stream_usage"`
	Models      map[string]Model `json:"models"`
	// The rate-limit headers the provider sends with each answer, by the
	// limit they speak of (rpm, rpd, tpm, tpd). The names differ between
	// providers, and so does what they mean: Groq's x-ratelimit-limit-requests
	// is per day, OpenAI's per minute.
	LimitHeaders map[string]LimitHeader `json:"limit_headers"`

	APIKey   string         `json:"-"`
	Location *time.Location `json:"-"`
}

// LimitHeader names the headers that carry one limit: its figure, and how
// much of it is left. Either may be empty.
type LimitHeader struct {
	Limit     string `json:"limit"`
	Remaining string `json:"remaining"`
}

// Profile is an ordered list of routes a request can take, best first.
type Profile struct {
	Candidates []string `json:"candidates"`
	// Never route to a provider that may train on the data.
	Private bool `json:"private"`
	// The task whose scores order the candidates, best first. Without scores
	// for it, the candidates keep the order they are written in.
	Task string `json:"task"`

	Routes []Route `json:"-"`
}

// Client is a caller, known by the SHA-256 of its key.
type Client struct {
	Name      string `json:"name"`
	KeySHA256 string `json:"key_sha256"`
}

// Config is the whole file.
type Config struct {
	Listen   string `json:"listen"`
	UsageDir string `json:"usage_dir"`
	// The scores `switchboard eval` writes, which order profiles with a task.
	ScoresFile     string `json:"scores_file"`
	DefaultProfile string `json:"default_profile"`

	// How long to wait for a provider's first byte before trying the next
	// one; during a stream, the longest silence between two chunks.
	FirstByteTimeoutSeconds int `json:"first_byte_timeout_seconds"`
	// The longest a whole answer may take when it is not streamed.
	RequestTimeoutSeconds int `json:"request_timeout_seconds"`
	// Consecutive failures that take a route out, and for how long.
	BreakerFailures        int `json:"breaker_failures"`
	BreakerCooldownSeconds int `json:"breaker_cooldown_seconds"`
	// How long a 429 without Retry-After keeps a route out.
	RateLimitCooldownSeconds int `json:"rate_limit_cooldown_seconds"`
	// How often `serve` asks each provider for its list of models. Default 60;
	// a negative number turns it off.
	CatalogSyncMinutes int `json:"catalog_sync_minutes"`

	Clients   []Client             `json:"clients"`
	Providers map[string]*Provider `json:"providers"`
	Profiles  map[string]*Profile  `json:"profiles"`
}

// Route is a model at a provider, written provider/model. The model part can
// hold slashes and colons: nvidia/mistralai/mistral-large-4-1t-a52b.
type Route struct {
	Provider string
	Model    string
}

func (r Route) String() string { return r.Provider + "/" + r.Model }

// ParseRoute reads provider/model against the configured providers.
func (c *Config) ParseRoute(s string) (Route, bool) {
	provider, model, ok := strings.Cut(s, "/")
	if !ok {
		return Route{}, false
	}
	p, found := c.Providers[provider]
	if !found {
		return Route{}, false
	}
	if _, found := p.Models[model]; !found {
		return Route{}, false
	}
	return Route{Provider: provider, Model: model}, true
}

// ModelOf returns the settings of a route's model.
func (c *Config) ModelOf(r Route) Model { return c.Providers[r.Provider].Models[r.Model] }

// Routes lists every configured route, sorted.
func (c *Config) Routes() []Route {
	var out []Route
	for name, p := range c.Providers {
		for model := range p.Models {
			out = append(out, Route{Provider: name, Model: model})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

// Duration helpers, with the defaults applied by Load.
func (c *Config) FirstByteTimeout() time.Duration {
	return time.Duration(c.FirstByteTimeoutSeconds) * time.Second
}
func (c *Config) RequestTimeout() time.Duration {
	return time.Duration(c.RequestTimeoutSeconds) * time.Second
}
func (c *Config) BreakerCooldown() time.Duration {
	return time.Duration(c.BreakerCooldownSeconds) * time.Second
}
func (c *Config) RateLimitCooldown() time.Duration {
	return time.Duration(c.RateLimitCooldownSeconds) * time.Second
}

// CatalogSync is how often to read the providers' lists of models; 0 is never.
func (c *Config) CatalogSync() time.Duration {
	if c.CatalogSyncMinutes < 0 {
		return 0
	}
	return time.Duration(c.CatalogSyncMinutes) * time.Minute
}

// Problems is every problem found in a file, reported together.
type Problems []string

func (p Problems) Error() string {
	return "the configuration has problems:\n  " + strings.Join(p, "\n  ")
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Load reads and checks a configuration file. With requireKeys, a provider
// whose key variable is unset is a problem; without, `check` can still show
// the rest.
func Load(path string, getenv func(string) string, requireKeys bool) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(raw, getenv, requireKeys)
}

// Parse is Load without the file.
func Parse(raw []byte, getenv func(string) string, requireKeys bool) (*Config, error) {
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("reading the configuration: %w", err)
	}
	// The container image sets these, so one file works locally and in Docker:
	// inside a container, 127.0.0.1 is out of reach of the published port.
	if listen := getenv("SWITCHBOARD_LISTEN"); listen != "" {
		cfg.Listen = listen
	}
	if dir := getenv("SWITCHBOARD_USAGE_DIR"); dir != "" {
		cfg.UsageDir = dir
	}
	if file := getenv("SWITCHBOARD_SCORES_FILE"); file != "" {
		cfg.ScoresFile = file
	}
	defaults(&cfg)

	var problems Problems
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	if _, _, err := net.SplitHostPort(cfg.Listen); err != nil {
		add("listen: %q is not host:port", cfg.Listen)
	}
	if len(cfg.Providers) == 0 {
		add("providers: none configured")
	}
	for name, p := range cfg.Providers {
		if strings.Contains(name, "/") || name == "" {
			add("providers: %q may not be empty or contain a slash", name)
		}
		if u, err := url.Parse(p.BaseURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			add("providers.%s.base_url: %q is not an http(s) URL", name, p.BaseURL)
		}
		p.BaseURL = strings.TrimRight(p.BaseURL, "/")
		if p.APIKeyEnv == "" {
			add("providers.%s.api_key_env: missing", name)
		} else {
			p.APIKey = getenv(p.APIKeyEnv)
			if p.APIKey == "" && requireKeys {
				add("providers.%s: the environment variable %s is not set", name, p.APIKeyEnv)
			}
		}
		zone := p.DayResetsIn
		if zone == "" {
			zone = "UTC"
		}
		loc, err := time.LoadLocation(zone)
		if err != nil {
			add("providers.%s.day_resets_in: %q is not a time zone", name, p.DayResetsIn)
			loc = time.UTC
		}
		p.Location = loc
		if len(p.Models) == 0 {
			add("providers.%s.models: none configured", name)
		}
		for model, m := range p.Models {
			if m.RPM < 0 || m.RPD < 0 || m.TPM < 0 || m.TPD < 0 || m.Context < 0 {
				add("providers.%s.models.%s: limits may not be negative", name, model)
			}
		}
		for limit, h := range p.LimitHeaders {
			switch limit {
			case "rpm", "rpd", "tpm", "tpd":
			default:
				add("providers.%s.limit_headers: %q is not rpm, rpd, tpm or tpd", name, limit)
			}
			if h.Limit == "" && h.Remaining == "" {
				add("providers.%s.limit_headers.%s: name a limit or a remaining header", name, limit)
			}
		}
	}
	if len(cfg.Profiles) == 0 {
		add("profiles: none configured")
	}
	for name, profile := range cfg.Profiles {
		if strings.Contains(name, "/") || name == "" {
			add("profiles: %q may not be empty or contain a slash", name)
		}
		if len(profile.Candidates) == 0 {
			add("profiles.%s.candidates: empty", name)
		}
		seen := map[string]bool{}
		for _, candidate := range profile.Candidates {
			route, ok := cfg.ParseRoute(candidate)
			if !ok {
				add("profiles.%s: %q is not a configured provider/model", name, candidate)
				continue
			}
			if seen[candidate] {
				add("profiles.%s: %q appears twice", name, candidate)
			}
			seen[candidate] = true
			if profile.Private && cfg.Providers[route.Provider].TrainsOnData {
				add("profiles.%s is private, but %q may train on the data", name, candidate)
			}
			profile.Routes = append(profile.Routes, route)
		}
		if profile.Task != "" && cfg.ScoresFile == "" {
			add("profiles.%s.task: set scores_file, where its scores are", name)
		}
	}
	if _, ok := cfg.Profiles[cfg.DefaultProfile]; !ok {
		add("default_profile: %q is not a profile", cfg.DefaultProfile)
	}
	names := map[string]bool{}
	for i, client := range cfg.Clients {
		if client.Name == "" {
			add("clients[%d].name: missing", i)
		}
		if names[client.Name] {
			add("clients: %q appears twice", client.Name)
		}
		names[client.Name] = true
		if !sha256Hex.MatchString(client.KeySHA256) {
			add("clients.%s.key_sha256: not 64 lowercase hex characters (switchboard key %s prints one)", client.Name, client.Name)
		}
	}
	if len(cfg.Clients) == 0 && !Loopback(cfg.Listen) {
		add("clients: none configured, so anyone could call; add one, or listen on 127.0.0.1")
	}

	if len(problems) > 0 {
		sort.Strings(problems)
		return &cfg, problems
	}
	return &cfg, nil
}

func defaults(cfg *Config) {
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:4350"
	}
	if cfg.UsageDir == "" {
		cfg.UsageDir = "data"
	}
	if cfg.FirstByteTimeoutSeconds <= 0 {
		cfg.FirstByteTimeoutSeconds = 30
	}
	if cfg.RequestTimeoutSeconds <= 0 {
		cfg.RequestTimeoutSeconds = 120
	}
	if cfg.BreakerFailures <= 0 {
		cfg.BreakerFailures = 3
	}
	if cfg.BreakerCooldownSeconds <= 0 {
		cfg.BreakerCooldownSeconds = 60
	}
	if cfg.CatalogSyncMinutes == 0 {
		cfg.CatalogSyncMinutes = 60
	}
	if cfg.RateLimitCooldownSeconds <= 0 {
		cfg.RateLimitCooldownSeconds = 60
	}
}

// Loopback reports whether a listen address only takes local connections.
func Loopback(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// IsProblems tells a configuration's problems from a read error.
func IsProblems(err error) bool {
	var p Problems
	return errors.As(err, &p)
}
