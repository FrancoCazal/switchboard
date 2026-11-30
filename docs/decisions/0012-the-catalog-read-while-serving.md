# 0012. The providers' catalogs read while serving

> **TL;DR:** `serve` asks each provider for its list of models at startup and then every
> `catalog_sync_minutes`. A route whose model is not listed takes no requests until it is listed
> again; each change is a log line and a metric. A list that cannot be read, or comes back
> empty, changes nothing.

Accepted · November 2026

## Context

Free catalogs change without notice. NVIDIA dropped Llama 3.3 in November 2026, and on November
28 `check -online` found that Groq had retired `llama-3.3-70b-versatile` for free accounts in
August. Between a model leaving and someone running `check -online`, every request that reaches
the route gets a 404, counts a failure, and waits for the next route; after enough of them the
breaker opens, closes after its cooldown, and the cycle starts again.

## Decision

- `serve` reads every provider's `GET /models` at startup and every `catalog_sync_minutes`
  (60 by default; a negative number turns it off), with the same code as `check -online`.
- A configured model missing from the list takes its route out: the limits layer refuses it
  with `not_listed`, so a profile passes it over and a request for that route alone gets a 503
  that says why. Listed again, it is back.
- Each change is logged once, as a warning when the route leaves and as information when it
  comes back, and counted in `switchboard_catalog_changes_total`. `switchboard_route_listed` is 0
  while the route is out, and `switchboard_catalog_checks_total` counts every read by outcome.
- A provider whose list cannot be read (a network error, a non-200, a body that is not a list)
  keeps its routes as they were, with a warning. An empty list counts as unreadable: taking every
  route of a provider out on the word of an empty answer would be worse than one more 404.

## Alternatives considered

- **Leave it to `check -online`.** It finds the problem only when someone runs it.
- **Treat a 404 as "not listed".** A 404 can also be a wrong base URL or a passing fault; the
  list is the provider's own statement, and the breaker already handles failures.
- **Rewrite the configuration.** The file is the person's; the routes come back by themselves
  when the model does.

## Consequences

- A model a provider retires costs at most one interval of failed requests, not every request
  until someone notices.
- A model that is served but not listed would be taken out by mistake; turning the sync off
  avoids it.
- The reads cost one request per provider per interval.
