# 0011. Profiles ordered by scores from evaluations

> **TL;DR:** `switchboard eval` runs an evaluation set against each route through the same
> gateway `serve` runs, and writes each route's score for the set's task to a file. A profile
> that names a task orders its routes by those scores, best first; without a score, a route
> keeps its written place, after the scored ones.

Accepted · November 2026

## Context

In 0.1 a profile's order was a person's judgment ([0004](0004-routing-in-layers.md)). On
November 29 `private` was reordered by hand from mailroom's set, run against each route one at
a time from mailroom's own script. That measurement belongs in switchboard: the routes, keys and
limits are there, and the next model a provider adds should be measured the same way, with the
order following from the numbers.

## Decision

- **A set is one task,** in a JSON file: a request every case shares, the messages each case
  adds, and the checks its answer must pass. A check says a field equals a value, is one of
  several, or that the answer must not have some values at once; `when` makes it count only
  for answers with given values, as mailroom counts a priority only for an email filed as a
  task. mailroom's 30 emails are the first set, [`evals/mailroom-triage.json`](../../evals/mailroom-triage.json),
  with its prompt as mailroom sends it and the 18 emails mailroom has in Spanish translated to
  English.
- **The score** is the share of checks passed, over all cases. A case with no answer, or an
  answer that does not fit the set's schema, fails every check that has no `when`.
- **The run goes through the gateway,** in the same process: the same JSON schema handling
  ([0010](0010-the-schema-adapted-to-each-route.md)), the same limits, read back from the usage
  log, and the same log, with `eval` as the client. A case that meets the route's limits waits
  for them, up to `-wait`. The breaker is off for the run: a slow route's timeouts are part of
  its score. A private set does not run on providers that may train on the data.
- **The scores file** (`scores_file`) keeps the last result per task and route: the score, each
  check's tally, the cases with no answer or an invalid one, the time it took, and when. A route
  that answered no case is not written, since the run says nothing about its quality.
- **A profile with `task`** is ordered by the scores at startup, and `check` shows the order and
  each score. Ties keep the written order. Without a scores file, nothing changes.

## Alternatives considered

- **Run the evaluation from the client,** as mailroom's script did. Each client would need the
  routes, and the results would stay out of switchboard's reach.
- **Order by speed or by a mix of quality and speed.** Speed and quota already decide at request
  time, in the limits layer; the score answers which route gives the better answer.
- **A mean of each check's rate.** It weighs a check that applies to four emails like one that
  applies to thirty. The share of all checks follows how many cases each one covers.
- **Reorder while serving.** The file changes when someone runs an evaluation; a restart reads
  it, and the order cannot change under a request.

## Consequences

- Thirty cases is a small set: in mailroom's, one check is worth about 1.1 points and an email
  has two to four, and a route runs once per evaluation. Close scores are a guess; only a tie
  falls back to the written order.
- An evaluation spends the free tiers' quota, and is counted against it like any request.
- The committed [`evals/scores.json`](../../evals/scores.json) holds the measured scores, so a
  new checkout orders `private` from them.
