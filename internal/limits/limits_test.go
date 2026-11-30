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
	_, _ = tr.Take("a/m", 0)
	*now = now.Add(10 * time.Second)
	_, _ = tr.Take("a/m", 0)
	_, refusal := tr.Take("a/m", 0)
	if refusal == nil || refusal.Reason != "rpm" || !refusal.RetryAt.Equal(start.Add(time.Minute)) || !refusal.Quota() {
		t.Fatalf("got %+v", refusal)
	}
	*now = start.Add(61 * time.Second)
	if _, refusal := tr.Take("a/m", 0); refusal != nil {
		t.Fatalf("the first request left the window: %v", refusal)
	}
}

func TestTokensPerMinuteCountWhatAnswersUsed(t *testing.T) {
	tr, _ := tracker(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	tr.Register("a/m", Limits{TPM: 100, RPM: 10}, nil)
	ticket, _ := tr.Take("a/m", 0)
	tr.Settle(ticket, 120)
	if _, refusal := tr.Take("a/m", 0); refusal == nil || refusal.Reason != "tpm" {
		t.Fatalf("got %v", refusal)
	}
}

func TestTheBreakerOpensAfterConsecutiveFailuresOnly(t *testing.T) {
	tr, now := tracker(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	tr.Register("a/m", Limits{}, nil)
	tr.Failure("a/m")
	tr.Success("a/m")
	tr.Failure("a/m")
	if tr.Peek("a/m", 0) != nil {
		t.Fatal("a success in between resets the count")
	}
	tr.Failure("a/m")
	refusal := tr.Peek("a/m", 0)
	if refusal == nil || refusal.Reason != "breaker_open" || refusal.Quota() {
		t.Fatalf("got %+v", refusal)
	}
	*now = now.Add(61 * time.Second)
	if tr.Peek("a/m", 0) != nil {
		t.Fatal("the cooldown is over")
	}
}

func TestTheDayResetsAtMidnightInTheProvidersZone(t *testing.T) {
	la, _ := time.LoadLocation("America/Los_Angeles")
	// 07:30 UTC on the 28th is 23:30 on the 27th in Los Angeles.
	tr, now := tracker(time.Date(2026, 11, 28, 7, 30, 0, 0, time.UTC))
	tr.Register("a/m", Limits{RPD: 1}, la)
	_, _ = tr.Take("a/m", 0)
	_, refusal := tr.Take("a/m", 0)
	if refusal == nil || refusal.Reason != "rpd" || !refusal.RetryAt.Equal(time.Date(2026, 11, 28, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("got %+v", refusal)
	}
	*now = time.Date(2026, 11, 28, 8, 0, 1, 0, time.UTC)
	if _, refusal := tr.Take("a/m", 0); refusal != nil {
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
	if refusal := tr.Peek("a/m", 0); refusal == nil || refusal.Reason != "rpd" {
		t.Fatalf("two today: %v", refusal)
	}
}

func TestAPauseHoldsUntilItsTime(t *testing.T) {
	tr, now := tracker(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	tr.Register("a/m", Limits{}, nil)
	tr.Pause("a/m", now.Add(30*time.Second))
	tr.Pause("a/m", now.Add(10*time.Second)) // a shorter pause does not shorten it
	if refusal := tr.Peek("a/m", 0); refusal == nil || refusal.Reason != "rate_limited" || !refusal.RetryAt.Equal(now.Add(30*time.Second)) {
		t.Fatalf("got %+v", refusal)
	}
}

func TestTokensAreReservedWhenARequestIsSentAndSettledWhenItAnswers(t *testing.T) {
	start := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	tr, now := tracker(start)
	tr.Register("a/m", Limits{TPM: 1000, TPD: 5000}, nil)

	first, refusal := tr.Take("a/m", 600)
	if refusal != nil {
		t.Fatal(refusal)
	}
	// The first is still in flight: its 600 count, so another 600 would overshoot.
	if _, refusal := tr.Take("a/m", 600); refusal == nil || refusal.Reason != "tpm" || !refusal.RetryAt.Equal(start.Add(time.Minute)) {
		t.Fatalf("a second request should wait for the first's minute, got %+v", refusal)
	}
	// It answered with 300: the reservation becomes the real count.
	tr.Settle(first, 300)
	*now = start.Add(time.Second)
	second, refusal := tr.Take("a/m", 600)
	if refusal != nil {
		t.Fatalf("300 + 600 fits in 1000: %v", refusal)
	}
	// A request that never got an answer releases what it reserved.
	tr.Settle(second, 0)
	if _, refusal := tr.Take("a/m", 700); refusal != nil {
		t.Fatalf("300 + 700 fits once the second is released: %v", refusal)
	}
	if day := tr.Snapshot()[0].DayTok; day != 1000 {
		t.Fatalf("the day counts what was used and what is still reserved: %d", day)
	}
}

func TestTheTokensRefusalSaysWhenEnoughOfTheMinuteAgesOut(t *testing.T) {
	start := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	tr, now := tracker(start)
	tr.Register("a/m", Limits{TPM: 1000}, nil)
	_, _ = tr.Take("a/m", 400)
	*now = start.Add(20 * time.Second)
	_, _ = tr.Take("a/m", 400)
	*now = start.Add(30 * time.Second)
	// 800 used; 300 more fits once 100 leave, which the first stamp does at 60 s.
	_, refusal := tr.Take("a/m", 300)
	if refusal == nil || !refusal.RetryAt.Equal(start.Add(time.Minute)) {
		t.Fatalf("got %+v", refusal)
	}
	// 700 more needs 500 gone: both stamps, the second at 80 s.
	refusal = tr.Peek("a/m", 700)
	if refusal == nil || !refusal.RetryAt.Equal(start.Add(80*time.Second)) {
		t.Fatalf("got %+v", refusal)
	}
}

func TestARequestBiggerThanTheLimitStillGetsATryOnAnIdleRoute(t *testing.T) {
	tr, _ := tracker(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	tr.Register("a/m", Limits{TPM: 100}, nil)
	if _, refusal := tr.Take("a/m", 500); refusal != nil {
		t.Fatalf("nothing else is counted, so waiting would never make room: %v", refusal)
	}
	if _, refusal := tr.Take("a/m", 10); refusal == nil || refusal.Reason != "tpm" {
		t.Fatalf("but the next one waits: %v", refusal)
	}
}

func TestARouteNotInItsProvidersListTakesNothingUntilItIsBack(t *testing.T) {
	tr, _ := tracker(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	tr.Register("a/m", Limits{}, nil)
	if tr.SetListed("a/m", true) {
		t.Fatal("a route starts listed")
	}
	if !tr.SetListed("a/m", false) || tr.SetListed("a/m", false) {
		t.Fatal("only a change is reported")
	}
	if _, refusal := tr.Take("a/m", 0); refusal == nil || refusal.Reason != "not_listed" || refusal.Quota() {
		t.Fatalf("got %+v", refusal)
	}
	if st := tr.Snapshot()[0]; st.Listed || st.Refusal == nil {
		t.Fatalf("status %+v", st)
	}
	tr.SetListed("a/m", true)
	if _, refusal := tr.Take("a/m", 0); refusal != nil {
		t.Fatalf("listed again: %v", refusal)
	}
}

func TestAProvidersFigureReplacesTheConfiguredOne(t *testing.T) {
	tr, _ := tracker(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	tr.Register("a/m", Limits{RPM: 300}, nil)
	changes := tr.Learn("a/m", []Observation{{Name: "rpm", Limit: 450}, {Name: "tpm", Limit: 150000}})
	if len(changes) != 2 || changes[0] != (Change{Name: "rpm", From: 300, To: 450}) || changes[1] != (Change{Name: "tpm", From: 0, To: 150000}) {
		t.Fatalf("changes %+v", changes)
	}
	if again := tr.Learn("a/m", []Observation{{Name: "rpm", Limit: 450}}); len(again) != 0 {
		t.Fatalf("the same figure is no change: %+v", again)
	}
	if l := tr.Snapshot()[0].Limits; l.RPM != 450 || l.TPM != 150000 {
		t.Fatalf("limits %+v", l)
	}
	// A figure without what is left says nothing of what was used.
	if st := tr.Snapshot()[0]; st.MinuteReq != 0 || st.MinuteTok != 0 {
		t.Fatalf("status %+v", st)
	}
}

func TestWhatIsLeftRaisesTheCountButNeverLowersIt(t *testing.T) {
	tr, now := tracker(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	tr.Register("a/m", Limits{RPD: 1000, TPM: 8000, RPM: 30, TPD: 200000}, nil)
	ticket, _ := tr.Take("a/m", 100)
	tr.Settle(ticket, 100)
	// Another client on the same key used most of the minute's tokens, 900
	// of the day's requests and half the day's tokens.
	tr.Learn("a/m", []Observation{
		{Name: "tpm", Limit: 8000, Remaining: 1000, HasRemaining: true},
		{Name: "rpd", Limit: 1000, Remaining: 100, HasRemaining: true},
		{Name: "rpm", Remaining: 25, HasRemaining: true},
		{Name: "tpd", Remaining: 100000, HasRemaining: true},
	})
	st := tr.Snapshot()[0]
	if st.MinuteTok != 7000 || st.DayReq != 900 || st.MinuteReq != 5 || st.DayTok != 100000 {
		t.Fatalf("status %+v", st)
	}
	if _, refusal := tr.Take("a/m", 1500); refusal == nil || refusal.Reason != "tpm" {
		t.Fatalf("1,500 more tokens do not fit: %v", refusal)
	}
	// The provider says more is left than switchboard counts: the count stays.
	tr.Learn("a/m", []Observation{{Name: "rpd", Remaining: 999, HasRemaining: true}, {Name: "tpm", Remaining: 8000, HasRemaining: true}})
	if st := tr.Snapshot()[0]; st.DayReq != 900 || st.MinuteTok != 7000 {
		t.Fatalf("status %+v", st)
	}
	// A remainder above the limit, as Cerebras has sent for its hourly
	// tokens, says nothing.
	tr.Learn("a/m", []Observation{{Name: "rpd", Limit: 1000, Remaining: 4000, HasRemaining: true}})
	if st := tr.Snapshot()[0]; st.DayReq != 900 {
		t.Fatalf("status %+v", st)
	}
	*now = now.Add(61 * time.Second)
	if _, refusal := tr.Take("a/m", 1500); refusal != nil {
		t.Fatalf("a minute later the tokens are free: %v", refusal)
	}
}
