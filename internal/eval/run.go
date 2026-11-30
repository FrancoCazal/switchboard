package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

// Reply is what a route answered one case, as the gateway gives it.
type Reply struct {
	Status     int
	RetryAfter time.Duration // with a 429
	Body       []byte
}

// Send asks one route one case; private marks the request as data that must
// not reach a provider that trains on it.
type Send func(ctx context.Context, body []byte, private bool) Reply

// Options tune a run.
type Options struct {
	// Cases in flight at once on the route. Default 4.
	Concurrency int
	// The longest one case waits, in all, for the route's limits to allow it.
	// Default 10 minutes.
	Wait time.Duration
	// Progress is called after each case.
	Progress func(done, total int)
	// Replaceable in tests.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
}

// Result is a route's run of a set.
type Result struct {
	Score float64 `json:"score"` // checks passed, of the checks that counted
	Cases int     `json:"cases"`
	// Cases with no answer from the route: it failed, timed out or stayed at
	// its limits. They fail their checks.
	NoAnswer int `json:"no_answer"`
	// Answers that did not fit the set's JSON schema. They fail their checks.
	Invalid  int                `json:"invalid"`
	Measures map[string]Measure `json:"measures"`
	Seconds  float64            `json:"seconds"`
	At       time.Time          `json:"at"`
	Set      string             `json:"set"`

	Misses   []Miss   `json:"-"`
	Problems []string `json:"-"` // why cases got no answer or an invalid one
}

// Measure is one check's tally over a set.
type Measure struct {
	Passed int `json:"passed"`
	Of     int `json:"of"`
}

// Rate is the share passed, or 0 when no check counted.
func (m Measure) Rate() float64 {
	if m.Of == 0 {
		return 0
	}
	return float64(m.Passed) / float64(m.Of)
}

// Miss is a check an answer did not pass.
type Miss struct {
	Case, Measure, Got, Want string
}

// Answered says whether the route answered any case at all, valid or not. A
// route that answered none says nothing about its quality.
func (r Result) Answered() bool { return r.NoAnswer < r.Cases }

type caseResult struct {
	outcomes []Outcome
	noAnswer bool
	invalid  bool
	problem  string
}

// Run sends every case of a set to one route and scores the answers.
func Run(ctx context.Context, set *Set, route string, send Send, opts Options) Result {
	if opts.Concurrency <= 0 {
		opts.Concurrency = 4
	}
	if opts.Wait <= 0 {
		opts.Wait = 10 * time.Minute
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Sleep == nil {
		opts.Sleep = sleep
	}
	started := opts.Now()
	results := make([]caseResult, len(set.Cases))
	var mu sync.Mutex
	done := 0
	next := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < min(opts.Concurrency, len(set.Cases)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				results[i] = runCase(ctx, set, set.Cases[i], route, send, opts)
				mu.Lock()
				done++
				if opts.Progress != nil {
					opts.Progress(done, len(set.Cases))
				}
				mu.Unlock()
			}
		}()
	}
	for i := range set.Cases {
		next <- i
	}
	close(next)
	wg.Wait()

	res := Result{Cases: len(set.Cases), Measures: map[string]Measure{}, At: started.UTC(), Set: set.Path()}
	passed, of := 0, 0
	for i, r := range results {
		id := set.Cases[i].ID
		if r.noAnswer {
			res.NoAnswer++
		}
		if r.invalid {
			res.Invalid++
		}
		if r.problem != "" {
			res.Problems = append(res.Problems, id+": "+r.problem)
		}
		for _, o := range r.outcomes {
			m := res.Measures[o.Check.Name]
			m.Of++
			of++
			if o.Passed {
				m.Passed++
				passed++
			} else if !r.noAnswer && !r.invalid {
				res.Misses = append(res.Misses, Miss{Case: id, Measure: o.Check.Name, Got: compact(o.Got), Want: o.Check.Want()})
			}
			res.Measures[o.Check.Name] = m
		}
	}
	if of > 0 {
		res.Score = float64(passed) / float64(of)
	}
	res.Seconds = opts.Now().Sub(started).Seconds()
	return res
}

func runCase(ctx context.Context, set *Set, c Case, route string, send Send, opts Options) caseResult {
	body := set.Body(c, route)
	waited := time.Duration(0)
	for {
		reply := send(ctx, body, set.Private)
		switch {
		case reply.Status == 200:
			answer, err := content(reply.Body)
			if err != nil {
				return caseResult{outcomes: Grade(c, nil), invalid: true, problem: err.Error()}
			}
			return caseResult{outcomes: Grade(c, answer)}
		case reply.Status == 429 && waited+reply.RetryAfter <= opts.Wait:
			wait := max(reply.RetryAfter, time.Second)
			if err := opts.Sleep(ctx, wait); err != nil {
				return caseResult{outcomes: Grade(c, nil), noAnswer: true, problem: err.Error()}
			}
			waited += wait
		default:
			invalid, problem := failure(reply)
			return caseResult{outcomes: Grade(c, nil), noAnswer: !invalid, invalid: invalid, problem: problem}
		}
	}
}

// failure reads the gateway's error: an answer that did not fit the schema is
// an answer, anything else is none.
func failure(reply Reply) (invalid bool, problem string) {
	var body struct {
		Error struct {
			Message  string `json:"message"`
			Attempts []struct {
				Outcome string `json:"outcome"`
				Detail  string `json:"detail"`
			} `json:"attempts"`
		} `json:"error"`
	}
	if json.Unmarshal(reply.Body, &body) != nil {
		return false, fmt.Sprintf("%d from the gateway", reply.Status)
	}
	for _, a := range body.Error.Attempts {
		if a.Outcome == "invalid" {
			return true, "invalid: " + a.Detail
		}
	}
	if n := len(body.Error.Attempts); n > 0 {
		last := body.Error.Attempts[n-1]
		return false, fmt.Sprintf("%d, %s: %s", reply.Status, last.Outcome, last.Detail)
	}
	return false, fmt.Sprintf("%d: %s", reply.Status, body.Error.Message)
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
