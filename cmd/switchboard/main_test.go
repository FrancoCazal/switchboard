package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestKeyPrintsAKeyAndTheHashThatMatchesIt(t *testing.T) {
	var out strings.Builder
	if err := run([]string{"key", "mailroom"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(out.String(), "\n")
	secret := strings.TrimSpace(lines[1])
	if !strings.HasPrefix(secret, "sb_") || len(secret) != 46 {
		t.Fatalf("key %q", secret)
	}
	var entry struct {
		Name      string `json:"name"`
		KeySHA256 string `json:"key_sha256"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(lines[4])), &entry); err != nil {
		t.Fatalf("entry %q: %v", lines[4], err)
	}
	sum := sha256.Sum256([]byte(secret))
	if entry.Name != "mailroom" || entry.KeySHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("entry %+v", entry)
	}
}

func TestCheckReadsTheExampleConfiguration(t *testing.T) {
	var out strings.Builder
	if err := run([]string{"check", "-config", "../../switchboard.example.json"}, &out, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "is valid") || !strings.Contains(out.String(), "No key in the environment for") {
		t.Fatalf("got\n%s", out.String())
	}
}

func TestUsageWithAnEmptyLog(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "switchboard.json")
	raw, _ := os.ReadFile("../../switchboard.example.json")
	var cfg map[string]any
	_ = json.Unmarshal(raw, &cfg)
	cfg["usage_dir"] = dir
	data, _ := json.Marshal(cfg)
	_ = os.WriteFile(path, data, 0o644)
	var out strings.Builder
	if err := run([]string{"usage", "-config", path, "-since", "today"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "No attempts in that period.") {
		t.Fatalf("got\n%s", out.String())
	}
}

// TestEvalScoresEachRouteAndCheckOrdersTheProfileByThem runs a set against two
// stand-in providers: a files everything as urgent in a code fence, b gets the
// set right. eval writes their scores, and check puts b first in private.
func TestEvalScoresEachRouteAndCheckOrdersTheProfileByThem(t *testing.T) {
	provider := func(reply func(email string) string) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
				ResponseFormat map[string]any `json:"response_format"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.ResponseFormat["type"] != "json_object" || !strings.Contains(req.Messages[0].Content, "matching this JSON Schema") {
				http.Error(w, `{"error":"expected json mode with the schema in the instructions"}`, http.StatusBadRequest)
				return
			}
			body, _ := json.Marshal(map[string]any{
				"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": reply(req.Messages[len(req.Messages)-1].Content)}}},
				"usage":   map[string]any{"prompt_tokens": 40, "completion_tokens": 10},
			})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		}))
		t.Cleanup(s.Close)
		return s
	}
	a := provider(func(string) string { return "```json\n{\"actionable\":true,\"priority\":1}\n```" })
	b := provider(func(email string) string {
		if strings.Contains(email, "down") {
			return `{"actionable":true,"priority":1}`
		}
		return `{"actionable":false,"priority":0}`
	})

	dir := t.TempDir()
	t.Setenv("KEY_A", "a")
	t.Setenv("KEY_B", "b")
	cfg := map[string]any{
		"usage_dir":       filepath.Join(dir, "data"),
		"scores_file":     filepath.Join(dir, "scores.json"),
		"default_profile": "private",
		"providers": map[string]any{
			"a": map[string]any{"base_url": a.URL, "api_key_env": "KEY_A", "models": map[string]any{"m": map[string]any{}}},
			"b": map[string]any{"base_url": b.URL, "api_key_env": "KEY_B", "models": map[string]any{"m": map[string]any{}}},
		},
		"profiles": map[string]any{"private": map[string]any{"private": true, "task": "triage", "candidates": []string{"a/m", "b/m"}}},
	}
	data, _ := json.Marshal(cfg)
	configPath := filepath.Join(dir, "switchboard.json")
	_ = os.WriteFile(configPath, data, 0o644)
	set := `{"task": "triage", "private": true,
	  "request": {"messages": [{"role": "system", "content": "Sort the email."}],
	    "response_format": {"type": "json_schema", "json_schema": {"name": "t", "schema": {"type": "object",
	      "properties": {"actionable": {"type": "boolean"}, "priority": {"type": "integer"}}, "required": ["actionable", "priority"]}}}},
	  "cases": [
	    {"id": "outage", "messages": [{"role": "user", "content": "the site is down"}], "expect": [{"field": "actionable", "equals": true}]},
	    {"id": "thanks", "messages": [{"role": "user", "content": "thanks!"}], "expect": [{"field": "actionable", "equals": false},
	      {"name": "not_urgent", "not": {"actionable": true, "priority": 1}}]}
	  ]}`
	setPath := filepath.Join(dir, "set.json")
	_ = os.WriteFile(setPath, []byte(set), 0o644)

	var out, progress strings.Builder
	if err := run([]string{"eval", "-config", configPath, "-set", setPath}, &out, &progress); err != nil {
		t.Fatalf("%v\n%s\n%s", err, out.String(), progress.String())
	}
	text := out.String()
	for _, want := range []string{
		"b/m                                               100.0%",
		"a/m                                                33.3%",
		"thanks: actionable is true, expected false",
		`thanks: not_urgent is {"actionable":true,"priority":1}, expected not {"actionable":true,"priority":1}`,
		"Scores for 2 routes written to",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}

	out.Reset()
	if err := run([]string{"check", "-config", configPath}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "private (private, ordered by its triage scores)\n  1. b/m") || !strings.Contains(out.String(), "score 33.3%") {
		t.Fatalf("check:\n%s", out.String())
	}

	// The attempts went through the gateway and are in its usage log.
	entries, _ := os.ReadDir(filepath.Join(dir, "data"))
	if len(entries) != 1 {
		t.Fatalf("usage log: %v", entries)
	}
	log, _ := os.ReadFile(filepath.Join(dir, "data", entries[0].Name()))
	if strings.Count(string(log), `"client":"eval"`) != 4 {
		t.Fatalf("usage log:\n%s", log)
	}
}

// TestEvalKeepsAskingARouteThatFails runs a private set with a breaker that
// would open at the first failure: a's first three answers are 500s, and the
// last two cases still reach it. t may train on the data and is not asked.
func TestEvalKeepsAskingARouteThatFails(t *testing.T) {
	var calls atomic.Int32
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= 3 {
			http.Error(w, `{"error":"overloaded"}`, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"actionable\":true}"}}]}`))
	}))
	t.Cleanup(a.Close)
	trains := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("a private set reached a provider that trains on the data")
	}))
	t.Cleanup(trains.Close)

	dir := t.TempDir()
	t.Setenv("KEY_A", "a")
	t.Setenv("KEY_T", "t")
	cfg := map[string]any{
		"usage_dir":                filepath.Join(dir, "data"),
		"default_profile":          "fast",
		"breaker_failures":         1,
		"breaker_cooldown_seconds": 600,
		"providers": map[string]any{
			"a": map[string]any{"base_url": a.URL, "api_key_env": "KEY_A", "models": map[string]any{"m": map[string]any{}}},
			"t": map[string]any{"base_url": trains.URL, "api_key_env": "KEY_T", "trains_on_data": true, "models": map[string]any{"m": map[string]any{}}},
		},
		"profiles": map[string]any{"fast": map[string]any{"candidates": []string{"a/m"}}},
	}
	data, _ := json.Marshal(cfg)
	configPath := filepath.Join(dir, "switchboard.json")
	_ = os.WriteFile(configPath, data, 0o644)
	var cases []string
	for i := 0; i < 5; i++ {
		cases = append(cases, fmt.Sprintf(`{"id": "c%d", "messages": [{"role": "user", "content": "the site is down"}], "expect": [{"field": "actionable", "equals": true}]}`, i))
	}
	set := `{"task": "triage", "private": true, "request": {"messages": [{"role": "system", "content": "Sort the email."}]},
	  "cases": [` + strings.Join(cases, ",") + `]}`
	setPath := filepath.Join(dir, "set.json")
	_ = os.WriteFile(setPath, []byte(set), 0o644)

	var out, progress strings.Builder
	args := []string{"eval", "-config", configPath, "-set", setPath, "-routes", "a/m,t/m", "-concurrency", "1", "-wait", "1s", "-write=false"}
	if err := run(args, &out, &progress); err != nil {
		t.Fatalf("%v\n%s\n%s", err, out.String(), progress.String())
	}
	for _, want := range []string{
		"a/m                                                40.0%",
		"t/m                                              skipped: the set is private and t may train on the data",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in\n%s", want, out.String())
		}
	}
}

func TestAnUnknownCommand(t *testing.T) {
	var out strings.Builder
	if err := run([]string{"route"}, &out, &out); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("got %v", err)
	}
}
