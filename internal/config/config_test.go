package config

import (
	"strings"
	"testing"
	"time"
)

func env(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

const valid = `{
  "listen": "127.0.0.1:4350",
  "default_profile": "fast",
  "providers": {
    "nvidia": {
      "base_url": "https://integrate.api.nvidia.com/v1/",
      "api_key_env": "NVIDIA_API_KEY",
      "models": {"mistralai/mistral-large-4-1t-a52b": {"rpm": 40}}
    },
    "gemini": {
      "base_url": "https://generativelanguage.googleapis.com/v1beta/openai",
      "api_key_env": "GEMINI_API_KEY",
      "trains_on_data": true,
      "day_resets_in": "America/Los_Angeles",
      "models": {"gemini-3.8-flash": {"rpd": 250}}
    }
  },
  "profiles": {
    "fast": {"candidates": ["gemini/gemini-3.8-flash", "nvidia/mistralai/mistral-large-4-1t-a52b"]}
  }
}`

func TestAValidFileLoadsWithItsDefaults(t *testing.T) {
	cfg, err := Parse([]byte(valid), env(map[string]string{"NVIDIA_API_KEY": "n", "GEMINI_API_KEY": "g"}), true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Providers["nvidia"].BaseURL != "https://integrate.api.nvidia.com/v1" {
		t.Fatalf("the trailing slash goes: %q", cfg.Providers["nvidia"].BaseURL)
	}
	if cfg.Providers["gemini"].Location.String() != "America/Los_Angeles" || cfg.Providers["nvidia"].Location.String() != "UTC" {
		t.Fatal("time zones")
	}
	routes := cfg.Profiles["fast"].Routes
	if len(routes) != 2 || routes[1].Model != "mistralai/mistral-large-4-1t-a52b" || routes[1].Provider != "nvidia" {
		t.Fatalf("routes: %+v", routes)
	}
	if cfg.FirstByteTimeoutSeconds != 30 || cfg.BreakerFailures != 3 || cfg.UsageDir != "data" || cfg.CatalogSync() != time.Hour {
		t.Fatalf("defaults: %+v", cfg)
	}

	off := strings.Replace(valid, `"listen": "127.0.0.1:4350",`, `"listen": "127.0.0.1:4350", "catalog_sync_minutes": -1,`, 1)
	cfg, err = Parse([]byte(off), env(map[string]string{"NVIDIA_API_KEY": "n", "GEMINI_API_KEY": "g"}), true)
	if err != nil || cfg.CatalogSync() != 0 {
		t.Fatalf("a negative number turns the catalog reads off: %v %v", cfg.CatalogSync(), err)
	}
}

func TestEveryProblemIsReportedTogether(t *testing.T) {
	broken := strings.NewReplacer(
		`"fast": {"candidates"`, `"fast": {"private": true, "task": "triage", "candidates"`,
		`"nvidia/mistralai/mistral-large-4-1t-a52b"]`, `"nvidia/llama-3.3-70b-instruct"]`,
		`"listen": "127.0.0.1:4350"`, `"listen": "0.0.0.0:4350"`,
	).Replace(valid)
	_, err := Parse([]byte(broken), env(nil), true)
	if !IsProblems(err) {
		t.Fatalf("got %v", err)
	}
	text := err.Error()
	for _, want := range []string{
		`profiles.fast: "nvidia/llama-3.3-70b-instruct" is not a configured provider/model`,
		`profiles.fast is private, but "gemini/gemini-3.8-flash" may train on the data`,
		`the environment variable NVIDIA_API_KEY is not set`,
		`clients: none configured, so anyone could call`,
		`profiles.fast.task: set scores_file, where its scores are`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
}

func TestLimitHeadersNameALimitAndAHeader(t *testing.T) {
	headers := `"api_key_env": "NVIDIA_API_KEY",
      "limit_headers": {
        "rpd": {"limit": "x-ratelimit-limit-requests", "remaining": "x-ratelimit-remaining-requests"},
        "tpm": {"remaining": "x-ratelimit-remaining-tokens"},
        "rph": {"limit": "x-ratelimit-limit-requests-hour"},
        "tpd": {}
      },`
	_, err := Parse([]byte(strings.Replace(valid, `"api_key_env": "NVIDIA_API_KEY",`, headers, 1)), env(nil), false)
	if err == nil {
		t.Fatal("expected problems")
	}
	for _, want := range []string{
		`providers.nvidia.limit_headers: "rph" is not rpm, rpd, tpm or tpd`,
		`providers.nvidia.limit_headers.tpd: name a limit or a remaining header`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
	if strings.Count(err.Error(), "limit_headers") != 2 {
		t.Fatalf("rpd and tpm are fine: %v", err)
	}
}

func TestMissingKeysAreFineForCheck(t *testing.T) {
	if _, err := Parse([]byte(valid), env(nil), false); err != nil {
		t.Fatalf("check runs without keys: %v", err)
	}
}

func TestUnknownFieldsAreRefused(t *testing.T) {
	_, err := Parse([]byte(strings.Replace(valid, `"listen"`, `"lisen"`, 1)), env(nil), false)
	if err == nil || !strings.Contains(err.Error(), "lisen") {
		t.Fatalf("got %v", err)
	}
}

func TestRoutesKeepSlashesAndColonsInTheModel(t *testing.T) {
	cfg := &Config{Providers: map[string]*Provider{"openrouter": {Models: map[string]Model{"meta-llama/llama-3.3-70b-instruct:free": {}}}}}
	route, ok := cfg.ParseRoute("openrouter/meta-llama/llama-3.3-70b-instruct:free")
	if !ok || route.Model != "meta-llama/llama-3.3-70b-instruct:free" || route.String() != "openrouter/meta-llama/llama-3.3-70b-instruct:free" {
		t.Fatalf("got %+v %v", route, ok)
	}
	if _, ok := cfg.ParseRoute("meta-llama/llama-3.3-70b-instruct:free"); ok {
		t.Fatal("a model without its provider is not a route")
	}
}

func TestTheContainerSetsWhereItListens(t *testing.T) {
	keys := map[string]string{"NVIDIA_API_KEY": "n", "GEMINI_API_KEY": "g"}
	inContainer := map[string]string{"SWITCHBOARD_LISTEN": "0.0.0.0:4350", "SWITCHBOARD_USAGE_DIR": "/data", "SWITCHBOARD_SCORES_FILE": "/evals/scores.json"}
	for k, v := range keys {
		inContainer[k] = v
	}

	// The file says 127.0.0.1 and has no clients: off loopback, that is refused.
	_, err := Parse([]byte(valid), env(inContainer), true)
	if err == nil || !strings.Contains(err.Error(), "clients: none configured") {
		t.Fatalf("anonymous callers on 0.0.0.0 should be refused, got %v", err)
	}

	withClient := strings.Replace(valid, `"listen": "127.0.0.1:4350",`,
		`"listen": "127.0.0.1:4350", "usage_dir": "here", "scores_file": "scores.json", "clients": [{"name": "a", "key_sha256": "`+strings.Repeat("0", 64)+`"}],`, 1)
	cfg, err := Parse([]byte(withClient), env(inContainer), true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "0.0.0.0:4350" || cfg.UsageDir != "/data" || cfg.ScoresFile != "/evals/scores.json" {
		t.Fatalf("the environment should win over the file: listen %q, usage_dir %q, scores_file %q", cfg.Listen, cfg.UsageDir, cfg.ScoresFile)
	}

	// Outside a container, the file decides.
	cfg, err = Parse([]byte(withClient), env(keys), true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:4350" || cfg.UsageDir != "here" || cfg.ScoresFile != "scores.json" {
		t.Fatalf("without the variables the file should decide: listen %q, usage_dir %q, scores_file %q", cfg.Listen, cfg.UsageDir, cfg.ScoresFile)
	}
}
