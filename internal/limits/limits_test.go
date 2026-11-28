package limits

import (
	"testing"
	"time"
)

func tracker(start time.Time) (*Tracker, *time.Time) {
	now := start
	t := New(func() time.Time { return now }, Breaker{Failures: 2, Cooldown: time.Minute})
	return t, &now
}

func TestRequestsPerMinuteFreeUpAMinuteAfterTheOldest(t *testing.T) {
	start := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	tr, now := tracker(start)
	tr.Register("a/m", Limits{RPM: 2}, nil)
	_ = tr.Take("a/m")
	*now = now.Add(10 * time.Second)
	_ = tr.Take("a/m")
	refusal := tr.Take("a/m")
	if refusal == nil || refusal.Reason != "rpm" || !refusal.RetryAt.Equal(start.Add(time.Minute)) || !refusal.Quota() {
		t.Fatalf("got %+v", refusal)
	}
	*now = start.Add(61 * time.Second)
	if refusal := tr.Take("a/m"); refusal != nil {
		t.Fatalf("the first request left the window: %v", refusal)
	}
}

func TestTokensPerMinuteCountWhatAnswersUsed(t *testing.T) {
	tr, _ := tracker(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	tr.Register("a/m", Limits{TPM: 100, RPM: 10}, nil)
	_ = tr.Take("a/m")
	tr.Tokens("a/m", 120)
	if refusal := tr.Take("a/m"); refusal == nil || refusal.Reason != "tpm" {
		t.Fatalf("got %v", refusal)
	}
}

func TestTheBreakerOpensAfterConsecutiveFailuresOnly(t *testing.T) {
	tr, now := tracker(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	tr.Register("a/m", Limits{}, nil)
	tr.Failure("a/m")
	tr.Success("a/m")
	tr.Failure("a/m")
	if tr.Peek("a/m") != nil {
		t.Fatal("a success in between resets the count")
	}
	tr.Failure("a/m")
	refusal := tr.Peek("a/m")
	if refusal == nil || refusal.Reason != "breaker_open" || refusal.Quota() {
		t.Fatalf("got %+v", refusal)
	}
	*now = now.Add(61 * time.Second)
	if tr.Peek("a/m") != nil {
		t.Fatal("the cooldown is over")
	}
}

func TestTheDayResetsAtMidnightInTheProvidersZone(t *testing.T) {
	la, _ := time.LoadLocation("America/Los_Angeles")
	// 07:30 UTC on the 28th is 23:30 on the 27th in Los Angeles.
	tr, now := tracker(time.Date(2026, 11, 28, 7, 30, 0, 0, time.UTC))
	tr.Register("a/m", Limits{RPD: 1}, la)
	_ = tr.Take("a/m")
	refusal := tr.Take("a/m")
	if refusal == nil || refusal.Reason != "rpd" || !refusal.RetryAt.Equal(time.Date(2026, 11, 28, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("got %+v", refusal)
	}
	*now = time.Date(2026, 11, 28, 8, 0, 1, 0, time.UTC)
	if refusal := tr.Take("a/m"); refusal != nil {
		t.Fatalf("a new day in Los Angeles: %v", refusal)
	}
}

func TestSeedCountsOnlyTodayAndTheLastMinute(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	tr, _ := tracker(now)
	tr.Register("a/m", Limits{RPD: 2, RPM: 1}, nil)
	tr.Seed("a/m", now.Add(-26*time.Hour), 0) // yesterday
	tr.Seed("a/m", now.Add(-2*time.Hour), 50)
	st := tr.Snapshot()[0]
	if st.DayReq != 1 || st.DayTok != 50 || st.MinuteReq != 0 {
		t.Fatalf("got %+v", st)
	}
	tr.Seed("a/m", now.Add(-10*time.Second), 0)
	if refusal := tr.Peek("a/m"); refusal == nil || refusal.Reason != "rpd" {
		t.Fatalf("two today: %v", refusal)
	}
}

func TestAPauseHoldsUntilItsTime(t *testing.T) {
	tr, now := tracker(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	tr.Register("a/m", Limits{}, nil)
	tr.Pause("a/m", now.Add(30*time.Second))
	tr.Pause("a/m", now.Add(10*time.Second)) // a shorter pause does not shorten it
	if refusal := tr.Peek("a/m"); refusal == nil || refusal.Reason != "rate_limited" || !refusal.RetryAt.Equal(now.Add(30*time.Second)) {
		t.Fatalf("got %+v", refusal)
	}
}
