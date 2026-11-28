# 0003. Hand over only before the first byte

> **TL;DR:** A route that fails before sending anything hands the request to the next one. Once
> a route has sent the first line of an answer, the answer is its own: if it stops, the client
> keeps what it got.

Accepted · November 2026

## Context

Fallback is the point of a gateway, but a streamed answer cannot be restarted elsewhere without
the client seeing a second beginning. Some providers send HTTP headers at once and the first
token much later, or never; the first real run of mailroom met a free endpoint that took minutes
to answer.

## Decision

- Any failure before the first byte hands over: a connection error, a 429, a 5xx, a 401, 403 or
  404, or nothing within `first_byte_timeout_seconds`.
- For a stream, the first byte is the first line of the body, not the headers. switchboard reads
  it before answering the client, so a provider that sends headers and then silence still hands
  over.
- After the first line, the same timeout is the longest silence between lines. A stream that
  stops is ended, logged as `broken`, and counted toward the route's breaker.
- A non-streamed answer is read whole within `request_timeout_seconds` before anything reaches
  the client, so a failure while reading it still hands over.

## Alternatives considered

- **Retrying a broken stream elsewhere and splicing.** The second model would start a different
  answer; the client would get two halves of two answers.
- **Handing over on headers.** Quicker to commit, and exposed to the providers that answer
  headers first and tokens much later.

## Consequences

- A broken stream reaches the client as a short answer; the client decides whether to ask again.
- The time to first byte includes the wait for the first line, which the
  `switchboard_first_byte_seconds` histogram measures per route.
