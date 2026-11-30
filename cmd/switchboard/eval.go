package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/FrancoCazal/switchboard/internal/config"
	"github.com/FrancoCazal/switchboard/internal/eval"
	"github.com/FrancoCazal/switchboard/internal/gateway"
	"github.com/FrancoCazal/switchboard/internal/usage"
)

// evaluate runs an evaluation set against routes, one route at a time per
// request and all routes at once, through the same gateway `serve` runs: the
// same limits, schema checks and usage log. It prints each route's score and
// misses, and records the scores in scores_file.
func evaluate(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("eval", flag.ContinueOnError)
	path := flags.String("config", defaultConfig(), "configuration file")
	setPath := flags.String("set", "", "the evaluation set, a JSON file")
	names := flags.String("routes", "", "routes or profiles, separated by commas; by default every route of the profiles whose task is the set's")
	concurrency := flags.Int("concurrency", 4, "cases in flight at once on each route")
	firstByte := flags.Duration("first-byte", 0, "how long to wait for a route's first byte; by default the configuration's")
	wait := flags.Duration("wait", 10*time.Minute, "the longest one case waits for a route's limits")
	write := flags.Bool("write", true, "record the scores in scores_file")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *setPath == "" {
		return fmt.Errorf("usage: switchboard eval -set <file> [-routes a,b]")
	}
	cfg, err := config.Load(*path, os.Getenv, false)
	if err != nil {
		return err
	}
	set, err := eval.Load(*setPath)
	if err != nil {
		return err
	}
	routes, err := evalRoutes(cfg, set.Task, *names)
	if err != nil {
		return err
	}
	if *write && cfg.ScoresFile == "" {
		return fmt.Errorf("scores_file is not set in %s; set it, or run with -write=false", *path)
	}

	// A slow or failing route is what the run measures, so its breaker never
	// stops the questions.
	cfg.BreakerFailures = math.MaxInt32
	if *firstByte > 0 {
		cfg.FirstByteTimeoutSeconds = int(math.Ceil(firstByte.Seconds()))
		cfg.RequestTimeoutSeconds = max(cfg.RequestTimeoutSeconds, cfg.FirstByteTimeoutSeconds)
	}
	tracker := gateway.NewTracker(cfg, nil)
	if _, err := gateway.Rehydrate(tracker, cfg.UsageDir, time.Now()); err != nil {
		return fmt.Errorf("reading the usage log: %w", err)
	}
	log, err := usage.Open(cfg.UsageDir, nil)
	if err != nil {
		return err
	}
	defer log.Close()
	server := gateway.New(cfg, tracker, log, gateway.Options{})
	send := func(ctx context.Context, body []byte, private bool) eval.Reply {
		header := http.Header{}
		if private {
			header.Set("X-Switchboard-Private", "true")
		}
		status, h, data := server.Complete(ctx, "eval", body, header)
		reply := eval.Reply{Status: status, Body: data}
		if seconds, err := strconv.Atoi(h.Get("Retry-After")); err == nil {
			reply.RetryAfter = time.Duration(seconds) * time.Second
		}
		return reply
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Fprintf(stderr, "%s: task %s, %d cases, %d routes\n", set.Path(), set.Task, len(set.Cases), len(routes))
	results := map[string]eval.Result{}
	skipped := map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, route := range routes {
		provider := cfg.Providers[route.Provider]
		switch {
		case provider.APIKey == "":
			skipped[route.String()] = "no key in " + provider.APIKeyEnv
			continue
		case set.Private && provider.TrainsOnData:
			skipped[route.String()] = "the set is private and " + route.Provider + " may train on the data"
			continue
		}
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			started := time.Now()
			res := eval.Run(ctx, set, name, send, eval.Options{
				Concurrency: *concurrency,
				Wait:        *wait,
				Progress: func(done, total int) {
					if done%10 == 0 || done == total {
						mu.Lock()
						fmt.Fprintf(stderr, "  %s: %d/%d · %.0f s\n", name, done, total, time.Since(started).Seconds())
						mu.Unlock()
					}
				},
			})
			mu.Lock()
			results[name] = res
			mu.Unlock()
		}(route.String())
	}
	wg.Wait()
	if ctx.Err() != nil {
		return fmt.Errorf("stopped before the run ended; nothing written")
	}

	printResults(stdout, set, results, skipped)
	if !*write {
		return nil
	}
	scores, err := eval.LoadScores(cfg.ScoresFile)
	if err != nil {
		return err
	}
	var written, unanswered []string
	for name, res := range results {
		if !res.Answered() {
			unanswered = append(unanswered, name)
			continue
		}
		scores.Put(set.Task, name, res)
		written = append(written, name)
	}
	sort.Strings(unanswered)
	if len(written) > 0 {
		if err := scores.Save(cfg.ScoresFile); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "\nScores for %d routes written to %s.\n", len(written), cfg.ScoresFile)
	}
	if len(unanswered) > 0 {
		fmt.Fprintf(stdout, "Not written, since they answered no case: %s.\n", strings.Join(unanswered, ", "))
	}
	return nil
}

// evalRoutes reads -routes: route names and profiles, whose routes count in
// their written order. Without it, the routes of every profile whose task is
// the set's.
func evalRoutes(cfg *config.Config, task, names string) ([]config.Route, error) {
	var out []config.Route
	seen := map[config.Route]bool{}
	addAll := func(routes []config.Route) {
		for _, r := range routes {
			if !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
	}
	if names == "" {
		for _, name := range sortedProfiles(cfg) {
			if cfg.Profiles[name].Task == task {
				addAll(cfg.Profiles[name].Routes)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("no profile has the task %q; name the routes with -routes", task)
		}
		return out, nil
	}
	for _, name := range strings.Split(names, ",") {
		name = strings.TrimSpace(name)
		if p, ok := cfg.Profiles[name]; ok {
			addAll(p.Routes)
			continue
		}
		route, ok := cfg.ParseRoute(name)
		if !ok {
			return nil, fmt.Errorf("-routes: %q is neither a profile nor a configured provider/model", name)
		}
		addAll([]config.Route{route})
	}
	return out, nil
}

func printResults(w io.Writer, set *eval.Set, results map[string]eval.Result, skipped map[string]string) {
	names := make([]string, 0, len(results))
	for name := range results {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if results[names[i]].Score != results[names[j]].Score {
			return results[names[i]].Score > results[names[j]].Score
		}
		return names[i] < names[j]
	})
	measures := set.Measures()
	fmt.Fprintf(w, "\n%s · task %s · %d cases\n\n", set.Path(), set.Task, len(set.Cases))
	fmt.Fprintf(w, "%-48s %7s", "route", "score")
	for _, m := range measures {
		fmt.Fprintf(w, " %*s", max(len(m), 7), m)
	}
	fmt.Fprintf(w, " %9s %7s %8s\n", "no answer", "invalid", "time")
	for _, name := range names {
		r := results[name]
		fmt.Fprintf(w, "%-48s %6.1f%%", name, r.Score*100)
		for _, m := range measures {
			cell := "-"
			if v, ok := r.Measures[m]; ok && v.Of > 0 {
				cell = fmt.Sprintf("%.1f%%", v.Rate()*100)
			}
			fmt.Fprintf(w, " %*s", max(len(m), 7), cell)
		}
		fmt.Fprintf(w, " %9d %7d %7.0fs\n", r.NoAnswer, r.Invalid, r.Seconds)
	}
	for _, name := range sortedKeys(skipped) {
		fmt.Fprintf(w, "%-48s skipped: %s\n", name, skipped[name])
	}
	for _, name := range names {
		r := results[name]
		if len(r.Misses) == 0 && len(r.Problems) == 0 {
			continue
		}
		fmt.Fprintf(w, "\n%s\n", name)
		for _, m := range r.Misses {
			fmt.Fprintf(w, "  %s: %s is %s, expected %s\n", m.Case, m.Measure, m.Got, m.Want)
		}
		for _, p := range r.Problems {
			fmt.Fprintf(w, "  %s\n", p)
		}
	}
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedProfiles(cfg *config.Config) []string {
	names := make([]string, 0, len(cfg.Profiles))
	for name := range cfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func routeNames(routes []config.Route) []string {
	out := make([]string, len(routes))
	for i, r := range routes {
		out[i] = r.String()
	}
	return out
}
