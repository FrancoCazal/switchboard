# 0009. Tokens reserved when a request is sent

> **TL;DR:** A request reserves its estimated tokens against the route when it is sent, and the
> answer's `usage` replaces the reservation. Requests in flight count, so several at once cannot
> push a route past its tokens per minute.

Accepted · November 2026

## Context

0.1 counted tokens when an answer arrived. In mailroom's evaluation through `private`, four
emails were in flight at once; Groq had 7,716 of its 8,000 tokens per minute counted when one
more request went out, and Groq answered 429. The hand-over worked, but a provider's 429 pauses
the whole route for its `Retry-After`, and some providers count repeated 429s against the key.

## Decision

- `Take` reserves the request's estimate: its messages at about four characters a token, plus the
  `max_tokens` it asks for, the same figure the context check uses.
- After the attempt, `Settle` puts the real count in the reservation's place. A provider that
  refused the request, failed, or never sent a first byte releases it; an answer that reports no
  usage keeps the estimate.
- A request that would take the minute or the day past `tpm` or `tpd` is skipped for the next
  route, and the refusal says when enough of the minute ages out.
- A request bigger than the whole limit still gets its try when nothing else is counted on the
  route: waiting would never make room for it.

## Alternatives considered

- **Count on arrival and rely on the 429.** What 0.1 did; it works, at the cost of a paused route.
- **Ask the provider's tokenizer.** Exact, but one tokenizer per model family, which the standard
  library does not have ([0001](0001-standard-library-only.md)).
- **Read the provider's rate-limit headers.** Groq and others send remaining tokens; that is on
  the roadmap, as a correction to the configured figures, not a replacement for counting.

## Consequences

- The estimate is rough: four characters a token undercounts code and some languages, and
  `max_tokens` overcounts short answers. It errs toward passing a route over early, which costs
  a hand-over, not a 429.
- A request without `max_tokens` reserves only its messages; the answer's tokens arrive with it.
- The test sends four overlapping requests to a route with room for three: the fourth goes to
  the next route, and the provider never sees more than its limit at once.
