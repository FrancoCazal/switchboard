# 0002. A usage log, not a database

> **TL;DR:** Every attempt is a JSON line in a file per UTC day. At startup switchboard reads the
> last 48 hours back into its counters, so a restart does not hand out the day's quota twice.

Accepted · November 2026

## Context

Free tiers have daily limits. Counters only in memory would reset on every restart, and a
gateway restarted at noon would spend the day's quota a second time and start collecting 429s.
The same data answers "where did my requests go?".

## Decision

- `usage_dir/usage-YYYY-MM-DD.jsonl`, appended one line per attempt: time, client, profile,
  route, attempt number, outcome, status, tokens, latency.
- At startup, the attempts of the last 48 hours that reached a provider are counted back into
  the routes' minute and day windows. Forty-eight hours cover a provider whose day starts in
  another time zone ([0006](0006-the-providers-own-day.md)).
- A 429 and a failed connection did not reach the provider's quota and are not counted back.
- `switchboard usage -since 24h|today|month` sums the log per route.

## Alternatives considered

- **SQLite or Postgres.** Queries and indexes, and a dependency or a service
  ([0001](0001-standard-library-only.md)). A day of a personal gateway is thousands of lines,
  read once at startup.
- **Counters only in memory.** Simple, and wrong after every restart.
- **The providers' own rate-limit headers.** Not every provider sends them, and the names
  differ. They can refine the counters later; they cannot replace them.

## Consequences

- The log grows by a file a day; deleting old files is safe at any time.
- A half-written last line after a crash is skipped when read.
- One process owns the log. Several switchboard instances would each count only their own
  traffic.
