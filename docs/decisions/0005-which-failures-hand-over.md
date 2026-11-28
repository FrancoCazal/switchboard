# 0005. Which failures hand over, and which are the client's

> **TL;DR:** A 429 pauses the route for its `Retry-After`. Server errors, a refused key, a missing
> model and silence count toward the route's breaker. Any other 4xx is the request's fault and
> goes back to the client as the provider sent it.

Accepted · November 2026

## Context

Handing over on every error would send a malformed request to every provider in turn, collect
the same 400 from each and spend quota for nothing. Handing over on too little would leave a
client with a provider's outage.

## Decision

| Provider answer | What switchboard does |
|---|---|
| 429 | Pause the route until `Retry-After` (seconds or a date, at most a day), or for `rate_limit_cooldown_seconds`; try the next route |
| 5xx | Count a failure; try the next route |
| 401, 403 | Count a failure: this provider refuses this key; try the next route |
| 404 | Count a failure: the provider no longer has the model; try the next route |
| No first byte in time, or a connection error | Count a failure; try the next route |
| Any other 4xx | Return it to the client, unchanged |

`breaker_failures` consecutive failures take the route out for `breaker_cooldown_seconds`.

## Alternatives considered

- **Treating 404 as the client's error.** For a gateway it usually means a model left a
  catalog, as NVIDIA's Llama 3.3 did in November 2026. `switchboard check -online` finds those
  before a request does.
- **Handing over on 400.** Sometimes a 400 is model-specific (a parameter one model does not
  take). Usually it is the request, and every provider would refuse it.

## Consequences

- When every route was only at its limits, the client gets a 429 with the earliest
  `Retry-After`; when something failed, a 503. Both list every route and what happened to it.
