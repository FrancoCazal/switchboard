# 0006. Each provider's day, in its own time zone

> **TL;DR:** Daily limits reset at midnight in the provider's zone, set per provider with
> `day_resets_in`, UTC by default.

Accepted · November 2026

## Context

"Requests per day" means the provider's day. Gemini's free tier resets at midnight in
California, others in UTC. Counting in the gateway's own zone would make a route look available
for hours after its provider stopped answering, or blocked for hours after it reset.

## Decision

Each provider has `day_resets_in`, an IANA zone. The day window rolls when the date in that zone
changes, and a route refused for its daily limit reports the provider's next midnight as when it
frees up. The zone database is embedded in the binary.

## Consequences

- A wrong zone shows up as 429s from a route switchboard thinks is available; the usage log and
  `switchboard_attempts_total{outcome="rate_limited"}` show it.
- Reading the usage log back covers 48 hours, so a day starting at another hour is counted whole
  ([0002](0002-a-usage-log-not-a-database.md)).
