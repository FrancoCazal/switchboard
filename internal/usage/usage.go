// Package usage keeps one line of JSON per attempt, in a file per UTC day.
// The log is the record of what was sent where, the source of `switchboard
// usage`, and what a restart reads back so the day's quotas are not handed out
// twice.
package usage

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Outcomes of an attempt.
const (
	OK          = "ok"
	RateLimited = "rate_limited" // the provider answered 429
	Failed      = "failed"       // 5xx, 401, 403 or 404: the next route is tried
	Timeout     = "timeout"      // no first byte in time, or the connection failed
	ClientError = "client_error" // another 4xx: the request itself is wrong
	Broken      = "broken"       // the stream stopped after it had started
	Canceled    = "canceled"     // the client went away
	Invalid     = "invalid"      // the answer did not fit the JSON schema asked for: the next route is tried
)

// Event is one attempt at one route.
type Event struct {
	At        time.Time `json:"at"`
	Client    string    `json:"client,omitempty"`
	Profile   string    `json:"profile,omitempty"`
	Route     string    `json:"route"`
	Attempt   int       `json:"attempt"`
	Outcome   string    `json:"outcome"`
	Status    int       `json:"status,omitempty"`
	TokensIn  int       `json:"tokens_in,omitempty"`
	TokensOut int       `json:"tokens_out,omitempty"`
	LatencyMS int64     `json:"latency_ms"`
	Stream    bool      `json:"stream,omitempty"`
}

// Reached reports whether the attempt reached the provider and so counts
// against its quota. A 429 and a failed connection did not.
func (e Event) Reached() bool {
	return e.Status != 0 && e.Outcome != RateLimited
}

// Log appends events to usage-YYYY-MM-DD.jsonl in its folder.
type Log struct {
	dir  string
	now  func() time.Time
	mu   sync.Mutex
	day  string
	file *os.File
}

// Open makes the folder if needed. The clock is replaceable in tests.
func Open(dir string, now func() time.Time) (*Log, error) {
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Log{dir: dir, now: now}, nil
}

func fileFor(dir string, day string) string {
	return filepath.Join(dir, "usage-"+day+".jsonl")
}

// Write appends one event, starting a new file when the UTC day changes.
func (l *Log) Write(e Event) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	day := l.now().UTC().Format(time.DateOnly)
	if l.file == nil || day != l.day {
		if l.file != nil {
			_ = l.file.Close()
		}
		f, err := os.OpenFile(fileFor(l.dir, day), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		l.file, l.day = f, day
	}
	_, err = l.file.Write(append(line, '\n'))
	return err
}

// Close closes the current file.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}

// Read returns the events at or after since, oldest first, from the files of
// the days in between. A line that does not parse, as after a crash mid-write,
// is skipped.
func Read(dir string, since, until time.Time) ([]Event, error) {
	var out []Event
	for day := since.UTC().Truncate(24 * time.Hour); !day.After(until.UTC()); day = day.Add(24 * time.Hour) {
		f, err := os.Open(fileFor(dir, day.Format(time.DateOnly)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			var e Event
			if json.Unmarshal(scanner.Bytes(), &e) != nil {
				continue
			}
			if !e.At.Before(since) && !e.At.After(until) {
				out = append(out, e)
			}
		}
		err = scanner.Err()
		_ = f.Close()
		if err != nil {
			return nil, err
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out, nil
}

// Row sums one route's events.
type Row struct {
	Route                         string
	Attempts, OK, RateLimited     int
	Failed, Timeouts, ClientError int
	Invalid                       int // answers that did not fit the schema
	TokensIn, TokensOut           int
	P50, P95                      time.Duration // latency of successful attempts
}

// Summarize sums events per route, sorted by attempts, most first.
func Summarize(events []Event) []Row {
	rows := map[string]*Row{}
	latencies := map[string][]int64{}
	for _, e := range events {
		r := rows[e.Route]
		if r == nil {
			r = &Row{Route: e.Route}
			rows[e.Route] = r
		}
		r.Attempts++
		switch e.Outcome {
		case OK:
			r.OK++
			latencies[e.Route] = append(latencies[e.Route], e.LatencyMS)
		case RateLimited:
			r.RateLimited++
		case Timeout:
			r.Timeouts++
		case ClientError:
			r.ClientError++
		case Invalid:
			r.Invalid++
		case Canceled:
		default:
			r.Failed++
		}
		r.TokensIn += e.TokensIn
		r.TokensOut += e.TokensOut
	}
	out := make([]Row, 0, len(rows))
	for name, r := range rows {
		l := latencies[name]
		sort.Slice(l, func(i, j int) bool { return l[i] < l[j] })
		r.P50, r.P95 = percentile(l, 0.50), percentile(l, 0.95)
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Attempts != out[j].Attempts {
			return out[i].Attempts > out[j].Attempts
		}
		return out[i].Route < out[j].Route
	})
	return out
}

func percentile(sorted []int64, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := int(p*float64(len(sorted)-1) + 0.5)
	return time.Duration(sorted[i]) * time.Millisecond
}

// Format renders rows as a plain table.
func Format(rows []Row) string {
	if len(rows) == 0 {
		return "No attempts in that period.\n"
	}
	out := fmt.Sprintf("%-48s %8s %6s %6s %6s %8s %7s %10s %10s %8s %8s\n",
		"route", "attempts", "ok", "429", "failed", "timeouts", "invalid", "tokens in", "tokens out", "p50", "p95")
	for _, r := range rows {
		out += fmt.Sprintf("%-48s %8d %6d %6d %6d %8d %7d %10d %10d %8s %8s\n",
			r.Route, r.Attempts, r.OK, r.RateLimited, r.Failed+r.ClientError, r.Timeouts, r.Invalid,
			r.TokensIn, r.TokensOut, r.P50.Round(time.Millisecond), r.P95.Round(time.Millisecond))
	}
	return out
}
