# 0013. Limits learned from the providers' headers

> **TL;DR:** A provider can be told which of its response headers carry which limit. The figure
> it states replaces the configured one, and what it says is left raises switchboard's count when
> the provider has seen more. Names and meanings differ between providers, so the mapping is
> configuration, not guesswork.

Accepted · November 2026

## Context

The configured limits are published figures, and the roadmap kept "the free tiers' real limits"
to check. A request to each provider on November 30 showed what they send:

| Provider | Headers | What they speak of |
|---|---|---|
| Groq | `x-ratelimit-limit-requests`, `x-ratelimit-remaining-requests`, `x-ratelimit-limit-tokens`, `x-ratelimit-remaining-tokens` | Requests per day, tokens per minute |
| Cerebras | `x-ratelimit-limit-requests-minute`, `-hour`, `-day`, the same for tokens, and a `remaining` for each | Minute, hour and day, for requests and tokens |
| NVIDIA | none | |

For `qwen-3.8-27b`, Cerebras stated 450 requests and 150,000 tokens per minute, where the example
configures 300 requests. Groq's unsuffixed names mean per day for requests, while OpenAI uses the
same names per minute. And a key shared with another client, such as mailroom calling a provider
directly, uses quota switchboard never sees: only the provider's `remaining` knows.

## Decision

- `limit_headers` on a provider maps `rpm`, `rpd`, `tpm` and `tpd` to the header with the
  figure (`limit`) and the header with what is left (`remaining`). The example carries Groq's and
  Cerebras's.
- After each attempt, once its tokens are settled ([0009](0009-tokens-reserved-when-sent.md)),
  a stated figure replaces the one in use, with a log line when it changes.
  `switchboard_route_limit` shows the figures in use.
- What is left raises the count for that window to `limit - remaining` when that is more than
  switchboard counted: the minute gets the difference at the time of the answer, the day takes
  the higher count. It never lowers the count, since requests in flight may not have reached the
  provider yet. A remainder above the limit raises nothing; Cerebras has sent 44,999,979 tokens
  left in an hour of 9,000,000.
- A provider that sends nothing, as NVIDIA, keeps the configured figures.

## Alternatives considered

- **Recognize the headers by name.** Cerebras's names say their window; Groq's and OpenAI's are
  the same names with different windows. A wrong guess turns a daily limit into a minute's.
- **Trust the configuration only.** The figures differ between accounts and change; the provider
  states its own with every answer.
- **Lower the count when the provider says more is left.** After a provider's day resets in
  another zone than configured, it would help; with requests in flight, it would let a burst past
  the limit ([0006](0006-the-providers-own-day.md) covers the zone).

## Consequences

- The provider's figure wins even when the configured one was set lower on purpose; leaving
  `limit` out of the mapping keeps the configured figure and still reads what is left.
- Hourly limits are not tracked; Cerebras's are far above its minute and day limits.
- Learned figures live in memory; after a restart the first answer from each route teaches them
  again.
