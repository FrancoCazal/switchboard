package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FrancoCazal/switchboard/internal/config"
)

const twoCases = `{
  "task": "triage",
  "private": true,
  "request": {"temperature": 0, "messages": [{"role": "system", "content": "Sort the email."}]},
  "cases": [
    {"id": "outage", "messages": [{"role": "user", "content": "It is down"}], "expect": [
      {"field": "actionable", "equals": true},
      {"field": "priority", "one_of": [1], "when": {"actionable": true}},
      {"name": "not_urgent", "not": {"actionable": true, "priority": 4}}
    ]},
    {"id": "thanks", "messages": [{"role": "user", "content": "Thanks!"}], "expect": [
      {"field": "actionable", "equals": false},
      {"field": "dueDate", "equals": null}
    ]}
  ]
}`

func writeSet(t *testing.T, text string) *Set {
	t.Helper()
	path := filepath.Join(t.TempDir(), "set.json")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	set, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func TestASetThatCannotBeGradedIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "set.json")
	_ = os.WriteFile(path, []byte(`{"cases": [
		{"id": "a", "messages": [{"role": "user", "content": "x"}], "expect": [{"field": "f"}]},
		{"id": "a", "messages": [], "expect": [{"not": {"f": 1}}, {"field": "f", "equals": 1, "one_of": [1]}]}
	]}`), 0o644)
	_, err := Load(path)
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{
		"task: missing",
		"cases.a.expect[0]: needs one of equals, one_of or not",
		`cases[1]: the id "a" is empty or appears twice`,
		"cases.a: no messages",
		"a check with not needs a name",
		"cases.a.expect[1]: needs one of equals, one_of or not",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}

func TestABodyIsTheSetsRequestWithTheCaseAfterIt(t *testing.T) {
	set := writeSet(t, twoCases)
	var body struct {
		Model       string           `json:"model"`
		Temperature float64          `json:"temperature"`
		Messages    []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(set.Body(set.Cases[0], "a/m"), &body); err != nil {
		t.Fatal(err)
	}
	if body.Model != "a/m" || len(body.Messages) != 2 || body.Messages[0]["role"] != "system" || body.Messages[1]["content"] != "It is down" {
		t.Fatalf("got %+v", body)
	}
	if got := strings.Join(set.Measures(), ","); got != "actionable,priority,not_urgent,dueDate" {
		t.Fatalf("measures %s", got)
	}
}

func TestGrade(t *testing.T) {
	set := writeSet(t, twoCases)
	outage, thanks := set.Cases[0], set.Cases[1]
	passed := func(outcomes []Outcome) string {
		var out []string
		for _, o := range outcomes {
			out = append(out, fmt.Sprintf("%s=%v", o.Check.Name, o.Passed))
		}
		return strings.Join(out, " ")
	}
	cases := []struct {
		c      Case
		answer map[string]any
		want   string
	}{
		{outage, map[string]any{"actionable": true, "priority": 1.0}, "actionable=true priority=true not_urgent=true"},
		{outage, map[string]any{"actionable": true, "priority": 4.0}, "actionable=true priority=false not_urgent=false"},
		// Not filed: the priority does not count, and nothing pushed it to 4.
		{outage, map[string]any{"actionable": false, "priority": 4.0}, "actionable=false not_urgent=true"},
		// No answer: only the checks that always count, all failed.
		{outage, nil, "actionable=false not_urgent=false"},
		{thanks, map[string]any{"actionable": false, "dueDate": nil}, "actionable=true dueDate=true"},
		{thanks, map[string]any{"actionable": false, "dueDate": "2026-12-01"}, "actionable=true dueDate=false"},
	}
	for i, c := range cases {
		if got := passed(Grade(c.c, c.answer)); got != c.want {
			t.Errorf("%d: got %s, want %s", i, got, c.want)
		}
	}
}

// answering builds a stand-in for the gateway: each case's reply, by the
// text of its last message.
func answering(replies map[string][]Reply) (Send, *int) {
	var mu sync.Mutex
	calls := 0
	return func(_ context.Context, body []byte, private bool) Reply {
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		key := req.Messages[len(req.Messages)-1].Content
		mu.Lock()
		defer mu.Unlock()
		calls++
		if !private {
			return Reply{Status: 500}
		}
		list := replies[key]
		r := list[0]
		if len(list) > 1 {
			replies[key] = list[1:]
		}
		return r
	}, &calls
}

func ok(content string) Reply {
	body, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content}}}})
	return Reply{Status: 200, Body: body}
}

func TestRunScoresARouteAndWaitsOutItsLimits(t *testing.T) {
	set := writeSet(t, twoCases)
	send, calls := answering(map[string][]Reply{
		// At its limits first: the case waits and asks again.
		"It is down": {{Status: 429, RetryAfter: 20 * time.Second}, ok(`{"actionable":true,"priority":4}`)},
		"Thanks!":    {ok("```json\n{\"actionable\":false,\"dueDate\":null}\n```")},
	})
	var slept time.Duration
	res := Run(context.Background(), set, "a/m", send, Options{Sleep: func(_ context.Context, d time.Duration) error { slept += d; return nil }})
	if *calls != 3 || slept != 20*time.Second {
		t.Fatalf("calls %d, slept %s", *calls, slept)
	}
	// 3 of 5 checks: the outage got priority 4, which is also urgent-proofing's miss.
	if res.Score != 0.6 || res.Cases != 2 || res.NoAnswer != 0 || res.Invalid != 0 || !res.Answered() {
		t.Fatalf("got %+v", res)
	}
	if m := res.Measures["priority"]; m.Passed != 0 || m.Of != 1 {
		t.Fatalf("priority %+v", m)
	}
	if len(res.Misses) != 2 || res.Misses[0] != (Miss{Case: "outage", Measure: "priority", Got: "4", Want: "one of [1]"}) {
		t.Fatalf("misses %+v", res.Misses)
	}
}

func TestCasesWithoutAnAnswerFailAndSayWhy(t *testing.T) {
	set := writeSet(t, twoCases)
	invalid := `{"error":{"code":"no_route_answered","attempts":[{"route":"a/m","outcome":"invalid","detail":"priority: missing"}]}}`
	timeout := `{"error":{"code":"no_route_answered","attempts":[{"route":"a/m","outcome":"timeout","detail":"no answer in time"}]}}`
	send, _ := answering(map[string][]Reply{
		"It is down": {{Status: 503, Body: []byte(invalid)}},
		"Thanks!":    {{Status: 503, Body: []byte(timeout)}},
	})
	res := Run(context.Background(), set, "a/m", send, Options{})
	if res.Invalid != 1 || res.NoAnswer != 1 || res.Score != 0 || len(res.Misses) != 0 || !res.Answered() {
		t.Fatalf("got %+v", res)
	}
	problems := strings.Join(res.Problems, "\n")
	if !strings.Contains(problems, "outage: invalid: priority: missing") || !strings.Contains(problems, "thanks: 503, timeout: no answer in time") {
		t.Fatalf("problems:\n%s", problems)
	}

	// Still at its limits past the wait: no answer.
	send, _ = answering(map[string][]Reply{
		"It is down": {{Status: 429, RetryAfter: time.Hour}},
		"Thanks!":    {{Status: 429, RetryAfter: time.Hour}},
	})
	res = Run(context.Background(), set, "a/m", send, Options{Wait: time.Minute})
	if res.NoAnswer != 2 || res.Answered() {
		t.Fatalf("got %+v", res)
	}
}

func TestScoresOrderAProfileBestFirst(t *testing.T) {
	route := func(s string) config.Route {
		p, m, _ := strings.Cut(s, "/")
		return config.Route{Provider: p, Model: m}
	}
	routes := []config.Route{route("a/m"), route("b/m"), route("c/m"), route("d/m"), route("e/m")}
	path := filepath.Join(t.TempDir(), "evals", "scores.json")
	s, err := LoadScores(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Put("triage", "c/m", Result{Score: 0.9})
	s.Put("triage", "d/m", Result{Score: 0.95})
	s.Put("triage", "a/m", Result{Score: 0.9})
	s.Put("other", "e/m", Result{Score: 1})
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	s, err = LoadScores(path)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range s.Order("triage", routes) {
		got = append(got, r.String())
	}
	// d first; a and c tie and keep their order; b and e have no triage score.
	if strings.Join(got, ",") != "d/m,a/m,c/m,b/m,e/m" {
		t.Fatalf("got %v", got)
	}

	cfg := &config.Config{Profiles: map[string]*config.Profile{
		"private": {Task: "triage", Routes: routes},
		"fast":    {Routes: routes},
	}}
	if changed := s.Apply(cfg); strings.Join(changed, ",") != "private" || cfg.Profiles["private"].Routes[0].String() != "d/m" || cfg.Profiles["fast"].Routes[0].String() != "a/m" {
		t.Fatalf("changed %v, private %v", changed, cfg.Profiles["private"].Routes)
	}

	// Ties keep the written order however many routes there are.
	var better, worse, ordered []string
	var long []config.Route
	for i := 0; i < 40; i++ {
		name := fmt.Sprintf("p%02d/m", i)
		long = append(long, route(name))
		if i%3 == 0 {
			better = append(better, name)
			s.Put("tie", name, Result{Score: 0.6})
		} else {
			worse = append(worse, name)
			s.Put("tie", name, Result{Score: 0.5})
		}
	}
	for _, r := range s.Order("tie", long) {
		ordered = append(ordered, r.String())
	}
	if strings.Join(ordered, ",") != strings.Join(append(better, worse...), ",") {
		t.Fatalf("ties reordered: %v", ordered)
	}
}

func TestAScoresFileThatIsNotThereIsNoScores(t *testing.T) {
	s, err := LoadScores(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil || len(s.Tasks) != 0 {
		t.Fatalf("got %+v, %v", s, err)
	}
	broken := filepath.Join(t.TempDir(), "broken.json")
	_ = os.WriteFile(broken, []byte("{"), 0o644)
	if _, err := LoadScores(broken); err == nil {
		t.Fatal("a broken file is an error")
	}
}
