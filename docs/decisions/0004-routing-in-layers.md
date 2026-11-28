# 0004. Routing in layers: fit, limits, then order

> **TL;DR:** A route must first be able to take the request, then have quota left now; among
> those, the profile's order decides. Choosing by measured quality per task comes next, and a
> model that picks the profile only if it beats a fixed one.

Accepted · November 2026

## Context

Three ways to choose a model came up: by quota and availability, by a person choosing as in a
code editor, or by a model that reads each request first. They are not alternatives: each
answers a different question, in order.

## Decision

1. **Fit.** Pass over a route whose model cannot take the request: it lacks `tools`, a JSON
   schema, image input or enough context, or the request is private and the provider may train
   on the data ([0007](0007-privacy-belongs-to-the-provider-and-the-route.md)).
2. **Limits.** Pass over a route out of quota, paused by a 429, or with its breaker open.
3. **Order.** A request names a profile (`fast`, `smart`, `private`) and gets its routes in the
   configured order, or names one route, `provider/model`, and gets only that one.

## Alternatives considered

- **A classifier first.** A small model picks the profile for each request. It spends a call and
  quota on every request, and it is only worth it if it picks better than a fixed profile. It
  stays an experiment for 0.3, to be measured.
- **Random or round-robin among routes.** Spreads load, and ignores that some routes answer
  better than others.

## Consequences

- 0.1's order is a person's judgment in the configuration. 0.2 replaces it with scores from
  evaluations run per task, such as mailroom's 30 emails ([roadmap](../roadmap.md)).
- A request for one route is a person's choice and has no fallback.
