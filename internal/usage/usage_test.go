package usage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOnlyAttemptsThatReachedTheProviderCountAgainstItsQuota(t *testing.T) {
	cases := []struct {
		event Event
		want  bool
	}{
		{Event{Outcome: OK, Status: 200}, true},
		{Event{Outcome: Failed, Status: 500}, true},
		{Event{Outcome: ClientError, Status: 400}, true},
		{Event{Outcome: RateLimited, Status: 429}, false},
		{Event{Outcome: Timeout}, false},
		{Event{Outcome: Invalid, Status: 200}, true},
	}
	for _, c := range cases {
		if got := c.event.Reached(); got != c.want {
			t.Errorf("%s %d: got %v", c.event.Outcome, c.event.Status, got)
		}
	}
}

func TestTheLogStartsAFilePerUTCDayAndReadsAcrossThem(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 28, 23, 59, 0, 0, time.UTC)
	log, err := Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	_ = log.Write(Event{At: now, Route: "a/m", Outcome: OK, Status: 200})
	now = now.Add(2 * time.Minute)
	_ = log.Write(Event{At: now, Route: "b/m", Outcome: RateLimited, Status: 429})
	_ = log.Close()

	for _, name := range []string{"usage-2026-11-28.jsonl", "usage-2026-11-29.jsonl"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("missing %s", name)
		}
	}
	// A crash mid-write leaves half a line; reading skips it.
	f, _ := os.OpenFile(filepath.Join(dir, "usage-2026-11-29.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(`{"at":"2026-11-29T00:02:00Z","route":"c/`)
	_ = f.Close()

	events, err := Read(dir, now.Add(-time.Hour), now)
	if err != nil || len(events) != 2 || events[0].Route != "a/m" || events[1].Route != "b/m" {
		t.Fatalf("got %+v, %v", events, err)
	}
	if events, _ := Read(dir, now.Add(-time.Minute), now); len(events) != 1 {
		t.Fatalf("since a minute ago: %+v", events)
	}
}

func TestSummarizeSumsPerRoute(t *testing.T) {
	events := []Event{
		{Route: "a/m", Outcome: OK, TokensIn: 10, TokensOut: 5, LatencyMS: 100},
		{Route: "a/m", Outcome: OK, TokensIn: 20, TokensOut: 5, LatencyMS: 300},
		{Route: "a/m", Outcome: RateLimited},
		{Route: "b/m", Outcome: Timeout},
		{Route: "b/m", Outcome: Invalid, Status: 200},
	}
	rows := Summarize(events)
	if len(rows) != 2 || rows[0].Route != "a/m" || rows[0].OK != 2 || rows[0].RateLimited != 1 || rows[0].TokensIn != 30 {
		t.Fatalf("got %+v", rows)
	}
	if rows[0].P50 != 300*time.Millisecond && rows[0].P50 != 100*time.Millisecond {
		t.Fatalf("p50 %s", rows[0].P50)
	}
	if rows[1].Timeouts != 1 || rows[1].Invalid != 1 || rows[1].Failed != 0 {
		t.Fatalf("got %+v", rows[1])
	}
	if out := Format(rows); !strings.Contains(out, "a/m") || !strings.Contains(out, "tokens in") {
		t.Fatalf("format:\n%s", out)
	}
}
