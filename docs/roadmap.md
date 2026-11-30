# Roadmap

0.1 routes requests across free OpenAI-compatible providers by fit, limits and a fixed order,
with fallback until the first byte. 0.2 adds quality per task: profiles ordered by scores from
evaluations, a JSON schema adapted to each route, the providers' catalogs read while serving,
and limits learned from their headers. Each has run against the real providers (see Done).

## Done

- **`check -online` against the real providers,** November 28, 2026: six of the seven
  configured models were listed. Groq had retired `llama-3.3-70b-versatile` for free and
  developer accounts on August 16, 2026; the example now uses `openai/gpt-oss-20b` in its place,
  with Groq's token limits per minute and per day.
- **First requests through the real providers,** the same day, from Docker: `fast` answered
  from Cerebras (865 ms), `smart` from Groq (732 ms) and `private` from Mistral Large 4 on NVIDIA
  (16.8 s, 512 tokens out for a five-word reply). The first Docker run also showed that the
  image listened on `127.0.0.1`, out of the published port's reach; it now listens on `0.0.0.0`.
- **mailroom's evaluation through `private`,** November 29: 30 of 30 emails answered with no
  errors in 36 s, against 428 s straight to NVIDIA for the last five of an earlier run. Of 35
  attempts, NVIDIA's four ran into the 30-second first-byte limit and opened its breaker; Groq
  answered seven and sent one 429; Cerebras answered 23. The scores matched or beat the
  run straight to Mistral Large 4 (task or not 96.7%, category 96.7% against 90%), but they mix
  two models, so they say nothing yet about either one alone.
- **Each route alone on mailroom's set,** the same night:

  | Route | Task or not | Precision | Category | Priority in range | 30 emails in |
  |---|---|---|---|---|---|
  | `cerebras/qwen-3.8-27b` | 96.7% | 95.0% | 96.7% | 100% | 5 s |
  | `nvidia/mistralai/mistral-large-4-1t-a52b` | 96.7% | 95.0% | 90.0% | 100% | about 46 min, from an earlier run straight to NVIDIA |
  | `groq/openai/gpt-oss-120b` | 90.0% | 86.4% | 93.3% | 89.5% | 192 s, one at a time for its token limit |

  `private` was reordered by these scores: Cerebras, then NVIDIA, then Groq, where it had
  NVIDIA first. Thirty emails is a small set, one email moves a score by three points, and each
  route ran once; the order is the best guess the evidence allows, not a ranking.

- **Tokens reserved when a request is sent,** the same day, after Groq's 429 in the evaluation:
  requests in flight count against a route's tokens per minute, so a fourth overlapping request
  goes to the next route before the provider refuses it
  ([0009](decisions/0009-tokens-reserved-when-sent.md)).
- **JSON output, adapted,** November 30: a request with a JSON schema reaches a route without
  structured outputs as plain JSON mode with the schema in its instructions, and every answer
  that is not streamed is checked before it is passed on
  ([0010](decisions/0010-the-schema-adapted-to-each-route.md)). First real requests, one email
  each to `cerebras/qwen-3.8-27b`, `groq/openai/gpt-oss-120b` and `cerebras/gpt-oss-120b`, none
  marked `json_schema`: all three answered in JSON mode and passed the check, in 1.2 s, 0.6 s
  and 0.5 s.
- **Scores from evaluations,** the same day: `switchboard eval` ran mailroom's set against the
  three `private` routes at once, through the gateway, with 300 seconds for a first byte
  ([0011](decisions/0011-scores-from-evaluations.md)). In the repository's set, the 18 emails
  mailroom has in Spanish are translated to English:

  | Route | Score | Task or not | Category | Priority in range | No answer | 30 emails in |
  |---|---|---|---|---|---|---|
  | `cerebras/qwen-3.8-27b` | 97.7% | 96.7% | 96.7% | 100% | 0 | 6 s |
  | `groq/openai/gpt-oss-120b` | 89.8% | 90.0% | 93.3% | 78.9% | 0 | 184 s |
  | `nvidia/mistralai/mistral-large-4-1t-a52b` | 79.0% | 76.7% | 73.3% | 100% | 7 | 1,524 s |

  `serve` and `check` now order `private` from [`evals/scores.json`](../evals/scores.json):
  Cerebras, Groq, NVIDIA, where the hand order had NVIDIA second. NVIDIA left seven emails
  without an answer in 300 seconds, which count as failed; of the 23 it answered, it got all 23
  right on task or not and 22 on category, so its place comes from its speed more than its
  answers. A run earlier that day on mailroom's original emails gave Qwen 97.7%, Mistral Large
  4 88.1% with three emails unanswered, and gpt-oss-120b 86.4%. Thirty emails is a small set:
  each check is worth about 1.1 points, and an email has two to four.
- **Catalog sync,** the same day: `serve` reads each provider's list of models at startup and
  every hour ([0012](decisions/0012-the-catalog-read-while-serving.md)). With
  `groq/llama-3.3-70b-versatile`, the model Groq retired in August, added to a copy of the
  configuration, all four providers' lists were read and the route was out 2.5 s after `serve`
  started: one warning in the log, one `switchboard_catalog_changes_total`, and
  `switchboard_route_listed` 0 for it and 1 for the other seven routes. A request for that route
  alone got a 503 with `not_listed` and never reached Groq.
- **Limits learned from headers,** the same day: a provider's `limit_headers` say which response
  headers carry which limit, and the figures it states replace the configured ones
  ([0013](decisions/0013-limits-learned-from-headers.md)). One request each, straight to the
  providers, showed Groq's per-day requests and per-minute tokens, Cerebras's minute, hour and
  day for both, and nothing from NVIDIA. Through switchboard, with the example's mapping, one
  request to `cerebras/qwen-3.8-27b` set its limits to 450 requests and 150,000 tokens a minute
  (300 requests configured) and 648,000 requests and 216,000,000 tokens a day (not configured),
  each with a log line. One to `groq/openai/gpt-oss-20b` stated the configured 1,000 requests a
  day and 8,000 tokens a minute, and nothing changed.

## To check

- **A day of real mail through `private`,** comparing the configured limits with the 429s that
  actually arrive.
- **NVIDIA's and Gemini's real limits.** Groq and Cerebras state theirs in headers; NVIDIA sends
  none, and no request has gone to Gemini yet. The usage log will show where the configured
  figures are wrong.
- **Whether Groq's day refills as it goes.** After one request to `openai/gpt-oss-20b`, Groq
  said 999 of 1,000 left and that the requests reset in 1 min 26.4 s, a day divided by 1,000;
  a second request a few minutes later still left 999. If the day refills one request at a
  time, switchboard's count, which waits for the provider's midnight, is stricter than Groq's.
- **A JSON schema sent to a route marked `json_schema`.** In the example only Gemini is, and no
  request with a schema has gone to it yet.

## 0.3: an experiment

- **A classifier.** A small model reads each request and picks the profile. It stays only if the
  evaluations show it picks better than a fixed profile, net of the call and quota it spends
  ([0004](decisions/0004-routing-in-layers.md)).

## Later

- **Paid routes next to free ones,** with a budget per client: what Focal Point would need.
- **Several instances** sharing limits, which a per-process log cannot do
  ([0002](decisions/0002-a-usage-log-not-a-database.md)).
- **Embeddings and other endpoints** beyond chat completions.
