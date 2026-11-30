// Package limits keeps, for every route, what its provider still allows: the
// requests and tokens of the last minute and of the provider's day, a pause a
// 429 asked for, and a breaker that takes a failing route out for a while.
//
// Tokens are reserved when a request is sent, from an estimate, and settled
// when its answer says how many it used. Counting them only on arrival let
// several requests in flight overshoot a provider's tokens per minute.
package limits

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// Limits are a model's quotas; zero means not tracked.
type Limits struct {
	RPM, RPD, TPM, TPD int
}

// Breaker takes a route out after Failures consecutive failures, for Cooldown.
type Breaker struct {
	Failures int
	Cooldown time.Duration
}

type stamp struct {
	at     time.Time
	tokens int
	id     uint64 // the ticket that reserved it; 0 for tokens already known
}

type route struct {
	limits Limits
	loc    *time.Location

	reqs   []time.Time // requests of the last minute, oldest first
	toks   []stamp     // tokens of the last minute, oldest first
	day    string      // the provider's current day
	dayReq int
	dayTok int

	pausedUntil time.Time // after a 429
	failures    int       // consecutive
	openUntil   time.Time // breaker
	delisted    bool      // the provider's list of models no longer has it
}

// Tracker holds every route's state. It is safe for concurrent use.
type Tracker struct {
	mu      sync.Mutex
	now     func() time.Time
	breaker Breaker
	routes  map[string]*route
	tickets uint64
}

// Ticket is a request counted against a route, with the tokens reserved for
// it until Settle replaces them with the real count.
type Ticket struct {
	route    string
	id       uint64
	reserved int
	day      string
}

// New makes a tracker; now is the clock, replaceable in tests.
func New(now func() time.Time, breaker Breaker) *Tracker {
	if now == nil {
		now = time.Now
	}
	return &Tracker{now: now, breaker: breaker, routes: map[string]*route{}}
}

// Register adds a route with its limits and the zone its day resets in.
func (t *Tracker) Register(name string, limits Limits, loc *time.Location) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if loc == nil {
		loc = time.UTC
	}
	t.routes[name] = &route{limits: limits, loc: loc}
}

// Refusal says why a route cannot take a request now, and when it can.
type Refusal struct {
	Reason  string    // rpm, rpd, tpm, tpd, rate_limited, breaker_open, not_listed
	RetryAt time.Time // the earliest time it may work again
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("%s until %s", r.Reason, r.RetryAt.UTC().Format(time.RFC3339))
}

// Quota reasons are the provider's limits; the others are failures.
func (r *Refusal) Quota() bool {
	switch r.Reason {
	case "rpm", "rpd", "tpm", "tpd", "rate_limited":
		return true
	}
	return false
}

func (rt *route) roll(now time.Time) {
	cut := now.Add(-time.Minute)
	i := 0
	for i < len(rt.reqs) && !rt.reqs[i].After(cut) {
		i++
	}
	rt.reqs = rt.reqs[i:]
	j := 0
	for j < len(rt.toks) && !rt.toks[j].at.After(cut) {
		j++
	}
	rt.toks = rt.toks[j:]
	if day := now.In(rt.loc).Format(time.DateOnly); day != rt.day {
		rt.day, rt.dayReq, rt.dayTok = day, 0, 0
	}
}

func (rt *route) minuteTokens() int {
	n := 0
	for _, s := range rt.toks {
		n += s.tokens
	}
	return n
}

func nextDay(now time.Time, loc *time.Location) time.Time {
	local := now.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, loc)
}

// check finds why a route cannot take a request needing about tokens, or nil.
func (rt *route) check(now time.Time, tokens int) *Refusal {
	rt.roll(now)
	if rt.delisted {
		return &Refusal{Reason: "not_listed"}
	}
	if now.Before(rt.openUntil) {
		return &Refusal{Reason: "breaker_open", RetryAt: rt.openUntil}
	}
	if now.Before(rt.pausedUntil) {
		return &Refusal{Reason: "rate_limited", RetryAt: rt.pausedUntil}
	}
	l := rt.limits
	if l.RPD > 0 && rt.dayReq >= l.RPD {
		return &Refusal{Reason: "rpd", RetryAt: nextDay(now, rt.loc)}
	}
	// A request bigger than the whole limit still gets its try when nothing
	// else is counted: waiting would never make room for it.
	if l.TPD > 0 && rt.dayTok > 0 && rt.dayTok+tokens > l.TPD {
		return &Refusal{Reason: "tpd", RetryAt: nextDay(now, rt.loc)}
	}
	if l.RPM > 0 && len(rt.reqs) >= l.RPM {
		return &Refusal{Reason: "rpm", RetryAt: rt.reqs[len(rt.reqs)-l.RPM].Add(time.Minute)}
	}
	if used := rt.minuteTokens(); l.TPM > 0 && used > 0 && used+tokens > l.TPM {
		return &Refusal{Reason: "tpm", RetryAt: rt.tokensFreeAt(l.TPM - tokens)}
	}
	return nil
}

// tokensFreeAt is when the minute's tokens fall to at most room, as the
// oldest stamps age out.
func (rt *route) tokensFreeAt(room int) time.Time {
	used := rt.minuteTokens()
	for _, s := range rt.toks {
		used -= s.tokens
		if used <= room {
			return s.at.Add(time.Minute)
		}
	}
	return rt.toks[len(rt.toks)-1].at.Add(time.Minute)
}

// Take counts a request against a route if its limits allow one now, and
// reserves the tokens it is estimated to need. Check and count happen
// together, so two requests cannot both take the last slot.
func (t *Tracker) Take(name string, estimate int) (*Ticket, *Refusal) {
	t.mu.Lock()
	defer t.mu.Unlock()
	rt, ok := t.routes[name]
	if !ok {
		return nil, &Refusal{Reason: "unknown_route", RetryAt: t.now()}
	}
	now := t.now()
	if estimate < 0 {
		estimate = 0
	}
	if refusal := rt.check(now, estimate); refusal != nil {
		return nil, refusal
	}
	t.tickets++
	ticket := &Ticket{route: name, id: t.tickets, reserved: estimate, day: rt.day}
	rt.reqs = append(rt.reqs, now)
	rt.dayReq++
	// A stamp even for nothing reserved, so Settle finds the minute it belongs to.
	rt.toks = append(rt.toks, stamp{at: now, tokens: estimate, id: ticket.id})
	rt.dayTok += estimate
	return ticket, nil
}

// Settle replaces a ticket's reservation with the tokens its answer used.
// Zero releases it: a request the provider refused or never answered.
func (t *Tracker) Settle(ticket *Ticket, used int) {
	if ticket == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rt, ok := t.routes[ticket.route]
	if !ok {
		return
	}
	if used < 0 {
		used = 0
	}
	rt.roll(t.now())
	for i := range rt.toks {
		if rt.toks[i].id == ticket.id {
			rt.toks[i].tokens = used
			break
		}
	}
	if rt.day == ticket.day {
		rt.dayTok += used - ticket.reserved
		if rt.dayTok < 0 {
			rt.dayTok = 0
		}
	}
}

// Peek reports what Take would answer for a request of about tokens, without
// counting anything.
func (t *Tracker) Peek(name string, tokens int) *Refusal {
	t.mu.Lock()
	defer t.mu.Unlock()
	rt, ok := t.routes[name]
	if !ok {
		return &Refusal{Reason: "unknown_route", RetryAt: t.now()}
	}
	return rt.check(t.now(), tokens)
}

// Pause keeps a route out until a time, as a 429's Retry-After asks.
func (t *Tracker) Pause(name string, until time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if rt, ok := t.routes[name]; ok && until.After(rt.pausedUntil) {
		rt.pausedUntil = until
	}
}

// Failure counts a failed attempt; enough in a row open the breaker.
func (t *Tracker) Failure(name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	rt, ok := t.routes[name]
	if !ok {
		return
	}
	rt.failures++
	if t.breaker.Failures > 0 && rt.failures >= t.breaker.Failures {
		rt.openUntil = t.now().Add(t.breaker.Cooldown)
	}
}

// Observation is what a provider's rate-limit headers said about one limit:
// its figure, and how much of it is left.
type Observation struct {
	Name         string // rpm, rpd, tpm or tpd
	Limit        int    // 0 when the provider did not say
	Remaining    int
	HasRemaining bool
}

// Change is a limit the provider set to a figure other than the one in use.
type Change struct {
	Name     string
	From, To int
}

// Learn corrects a route from what its provider's headers said. A limit the
// provider states replaces the configured one. What it says is left raises
// the route's count to match, when the provider has seen more than
// switchboard counted, as when other clients share the key; it never lowers
// it, since requests in flight may not have reached the provider yet. It
// returns the limits that changed.
func (t *Tracker) Learn(name string, observations []Observation) []Change {
	t.mu.Lock()
	defer t.mu.Unlock()
	rt, ok := t.routes[name]
	if !ok {
		return nil
	}
	now := t.now()
	rt.roll(now)
	var changes []Change
	for _, o := range observations {
		limit := rt.limits.get(o.Name)
		if o.Limit > 0 && o.Limit != limit {
			changes = append(changes, Change{Name: o.Name, From: limit, To: o.Limit})
			rt.limits.set(o.Name, o.Limit)
			limit = o.Limit
		}
		if !o.HasRemaining || o.Remaining < 0 {
			continue
		}
		// A limit not tracked, or more left than the limit, as Cerebras has
		// sent for its hourly tokens, makes used zero or less, which raises
		// nothing below.
		used := limit - o.Remaining
		switch o.Name {
		case "rpm":
			for n := len(rt.reqs); n < used; n++ {
				rt.reqs = append(rt.reqs, now)
			}
		case "tpm":
			if counted := rt.minuteTokens(); counted < used {
				rt.toks = append(rt.toks, stamp{at: now, tokens: used - counted})
			}
		case "rpd":
			rt.dayReq = max(rt.dayReq, used)
		case "tpd":
			rt.dayTok = max(rt.dayTok, used)
		}
	}
	return changes
}

func (l *Limits) get(name string) int {
	switch name {
	case "rpm":
		return l.RPM
	case "rpd":
		return l.RPD
	case "tpm":
		return l.TPM
	case "tpd":
		return l.TPD
	}
	return 0
}

func (l *Limits) set(name string, v int) {
	switch name {
	case "rpm":
		l.RPM = v
	case "rpd":
		l.RPD = v
	case "tpm":
		l.TPM = v
	case "tpd":
		l.TPD = v
	}
}

// SetListed records whether the route's model is in its provider's list of
// models. A route that is not takes no requests until it is listed again. It
// reports whether that changed.
func (t *Tracker) SetListed(name string, listed bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	rt, ok := t.routes[name]
	if !ok || rt.delisted == !listed {
		return false
	}
	rt.delisted = !listed
	return true
}

// Success closes the breaker and resets the count of failures.
func (t *Tracker) Success(name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if rt, ok := t.routes[name]; ok {
		rt.failures = 0
		rt.openUntil = time.Time{}
	}
}

// Seed counts a past request, read back from the usage log at startup, so a
// restart does not hand out the day's quota twice.
func (t *Tracker) Seed(name string, at time.Time, tokens int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	rt, ok := t.routes[name]
	if !ok {
		return
	}
	now := t.now()
	rt.roll(now)
	if at.In(rt.loc).Format(time.DateOnly) == rt.day {
		rt.dayReq++
		rt.dayTok += tokens
	}
	if at.After(now.Add(-time.Minute)) {
		rt.reqs = append(rt.reqs, at)
		sort.Slice(rt.reqs, func(i, j int) bool { return rt.reqs[i].Before(rt.reqs[j]) })
		if tokens > 0 {
			rt.toks = append(rt.toks, stamp{at: at, tokens: tokens})
			sort.Slice(rt.toks, func(i, j int) bool { return rt.toks[i].at.Before(rt.toks[j].at) })
		}
	}
}

// Status is a route's use against its limits, for metrics and `check`.
type Status struct {
	Route                string
	Limits               Limits
	MinuteReq, MinuteTok int
	DayReq, DayTok       int
	Listed               bool
	Refusal              *Refusal
}

// Snapshot returns every route's status, sorted by name.
func (t *Tracker) Snapshot() []Status {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	out := make([]Status, 0, len(t.routes))
	for name, rt := range t.routes {
		refusal := rt.check(now, 0)
		out = append(out, Status{
			Route: name, Limits: rt.limits,
			MinuteReq: len(rt.reqs), MinuteTok: rt.minuteTokens(),
			DayReq: rt.dayReq, DayTok: rt.dayTok,
			Listed:  !rt.delisted,
			Refusal: refusal,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Route < out[j].Route })
	return out
}
