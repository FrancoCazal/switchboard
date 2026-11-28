package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

func TestAnUnknownCommand(t *testing.T) {
	var out strings.Builder
	if err := run([]string{"route"}, &out, &out); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("got %v", err)
	}
}
