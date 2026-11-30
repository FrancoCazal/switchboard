// switchboard puts free and paid model endpoints behind one OpenAI-compatible
// URL and sends each request to the best route that can take it now.
//
//	switchboard serve [-config switchboard.json]
//	switchboard check [-config switchboard.json] [-online]
//	switchboard eval -set evals/mailroom-triage.json [-routes private]
//	switchboard key <client name>
//	switchboard usage [-config switchboard.json] [-since 24h|today|month]
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // providers' day zones work in a container without zone files

	"github.com/FrancoCazal/switchboard/internal/config"
	"github.com/FrancoCazal/switchboard/internal/eval"
	"github.com/FrancoCazal/switchboard/internal/gateway"
	"github.com/FrancoCazal/switchboard/internal/usage"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "switchboard:", err)
		os.Exit(1)
	}
}

func defaultConfig() string {
	if path := os.Getenv("SWITCHBOARD_CONFIG"); path != "" {
		return path
	}
	return "switchboard.json"
}

func run(args []string, stdout, stderr io.Writer) error {
	command := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	switch command {
	case "serve":
		return serve(args, stderr)
	case "check":
		return check(args, stdout)
	case "eval":
		return evaluate(args, stdout, stderr)
	case "key":
		return key(args, stdout)
	case "usage":
		return report(args, stdout)
	default:
		return fmt.Errorf("unknown command %q; use serve, check, eval, key or usage", command)
	}
}

// loadScores reads the scores file and orders the profiles that name a task.
func loadScores(cfg *config.Config) (*eval.Scores, error) {
	scores, err := eval.LoadScores(cfg.ScoresFile)
	if err != nil {
		return nil, fmt.Errorf("reading the scores: %w", err)
	}
	scores.Apply(cfg)
	return scores, nil
}

func serve(args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	path := flags.String("config", defaultConfig(), "configuration file")
	if err := flags.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*path, os.Getenv, true)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	scores, err := loadScores(cfg)
	if err != nil {
		return err
	}
	for _, name := range sortedProfiles(cfg) {
		if p := cfg.Profiles[name]; p.Task != "" {
			scored := 0
			for _, route := range p.Routes {
				if _, ok := scores.Score(p.Task, route.String()); ok {
					scored++
				}
			}
			logger.Info("profile order", "profile", name, "task", p.Task, "routes", routeNames(p.Routes), "scored", scored)
		}
	}

	tracker := gateway.NewTracker(cfg, nil)
	seeded, err := gateway.Rehydrate(tracker, cfg.UsageDir, time.Now())
	if err != nil {
		return fmt.Errorf("reading the usage log: %w", err)
	}
	log, err := usage.Open(cfg.UsageDir, nil)
	if err != nil {
		return err
	}
	defer log.Close()

	server := gateway.New(cfg, tracker, log, gateway.Options{Logger: logger})
	httpServer := &http.Server{
		Addr:              cfg.Listen,
		Handler:           server.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errs := make(chan error, 1)
	go func() { errs <- httpServer.ListenAndServe() }()
	logger.Info("listening", "address", cfg.Listen, "routes", len(cfg.Routes()), "profiles", len(cfg.Profiles),
		"default_profile", cfg.DefaultProfile, "attempts_read_back", seeded, "anonymous", len(cfg.Clients) == 0)

	select {
	case err := <-errs:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		logger.Info("stopping")
		shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdown)
	}
	return nil
}

// check reads the configuration and prints the profiles with their routes'
// limits. With -online it asks each provider which models it has now: a model
// that left a catalog shows up here before it fails a request.
func check(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	path := flags.String("config", defaultConfig(), "configuration file")
	online := flags.Bool("online", false, "ask each provider for its list of models")
	if err := flags.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*path, os.Getenv, false)
	if err != nil {
		return err
	}
	scores, err := loadScores(cfg)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s is valid. Default profile: %s.\n\n", *path, cfg.DefaultProfile)
	for _, name := range sortedProfiles(cfg) {
		p := cfg.Profiles[name]
		var notes []string
		if p.Private {
			notes = append(notes, "private")
		}
		if p.Task != "" {
			notes = append(notes, "ordered by its "+p.Task+" scores")
		}
		note := ""
		if len(notes) > 0 {
			note = " (" + strings.Join(notes, ", ") + ")"
		}
		fmt.Fprintf(stdout, "%s%s\n", name, note)
		for i, route := range p.Routes {
			m := cfg.ModelOf(route)
			score := ""
			if p.Task != "" {
				score = "score -"
				if s, ok := scores.Score(p.Task, route.String()); ok {
					score = fmt.Sprintf("score %.1f%%", s*100)
				}
			}
			line := fmt.Sprintf("  %d. %-52s rpm %-5s rpd %-6s tools %-5v schema %-5v %s",
				i+1, route.String(), limit(m.RPM), limit(m.RPD), m.Tools, m.JSONSchema, score)
			fmt.Fprintln(stdout, strings.TrimRight(line, " "))
		}
	}
	var missing []string
	for name, p := range cfg.Providers {
		if p.APIKey == "" {
			missing = append(missing, fmt.Sprintf("%s (%s)", name, p.APIKeyEnv))
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		fmt.Fprintf(stdout, "\nNo key in the environment for: %s. serve refuses to start without them.\n", strings.Join(missing, ", "))
	}
	if !*online {
		return nil
	}

	fmt.Fprintln(stdout, "\nAsking each provider for its models:")
	providers := make([]string, 0, len(cfg.Providers))
	for name := range cfg.Providers {
		providers = append(providers, name)
	}
	sort.Strings(providers)
	gone := 0
	client := &http.Client{Timeout: 20 * time.Second}
	for _, name := range providers {
		p := cfg.Providers[name]
		if p.APIKey == "" {
			fmt.Fprintf(stdout, "  %s: skipped, no key\n", name)
			continue
		}
		have, err := catalog(client, p)
		if err != nil {
			fmt.Fprintf(stdout, "  %s: %v\n", name, err)
			continue
		}
		models := make([]string, 0, len(p.Models))
		for model := range p.Models {
			models = append(models, model)
		}
		sort.Strings(models)
		for _, model := range models {
			state := "listed"
			if !have[model] {
				state = "NOT LISTED: the provider may have dropped it"
				gone++
			}
			fmt.Fprintf(stdout, "  %s/%s: %s\n", name, model, state)
		}
	}
	if gone == 1 {
		return errors.New("1 configured model is not in its provider's list")
	}
	if gone > 1 {
		return fmt.Errorf("%d configured models are not in their providers' lists", gone)
	}
	return nil
}

func catalog(client *http.Client, p *config.Provider) (map[string]bool, error) {
	req, err := http.NewRequest(http.MethodGet, p.BaseURL+"/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+p.APIKey)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET /models answered %d", resp.StatusCode)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&list); err != nil {
		return nil, fmt.Errorf("reading GET /models: %w", err)
	}
	have := map[string]bool{}
	for _, m := range list.Data {
		// Gemini lists its models as models/<name>.
		have[strings.TrimPrefix(m.ID, "models/")] = true
	}
	return have, nil
}

func limit(n int) string {
	if n == 0 {
		return "-"
	}
	return fmt.Sprint(n)
}

// key prints a new client key and the hash that goes in the configuration.
func key(args []string, stdout io.Writer) error {
	if len(args) != 1 || args[0] == "" {
		return errors.New("usage: switchboard key <client name>")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	secret := "sb_" + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(secret))
	entry, _ := json.Marshal(config.Client{Name: args[0], KeySHA256: hex.EncodeToString(sum[:])})
	fmt.Fprintf(stdout, "Key for %s (shown once; switchboard keeps only its hash):\n  %s\n\nAdd to \"clients\" in the configuration:\n  %s\n", args[0], secret, entry)
	return nil
}

// report sums the usage log per route.
func report(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("usage", flag.ContinueOnError)
	path := flags.String("config", defaultConfig(), "configuration file")
	since := flags.String("since", "24h", "a duration such as 24h, or today or month (UTC)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*path, os.Getenv, false)
	if err != nil && !config.IsProblems(err) {
		return err
	}
	now := time.Now().UTC()
	var from time.Time
	switch *since {
	case "today":
		from = now.Truncate(24 * time.Hour)
	case "month":
		from = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	default:
		d, err := time.ParseDuration(*since)
		if err != nil {
			return fmt.Errorf("-since: %q is not 24h, today or month", *since)
		}
		from = now.Add(-d)
	}
	events, err := usage.Read(cfg.UsageDir, from, now)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Since %s, %d attempts:\n\n", from.Format(time.RFC3339), len(events))
	fmt.Fprint(stdout, usage.Format(usage.Summarize(events)))
	return nil
}
