# Roadmap

0.1 routes requests across free OpenAI-compatible providers by fit, limits and a fixed order,
with fallback until the first byte. It has run against stand-ins, including mailroom's own
triage through it, and `check -online` has run against the real providers.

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

## To check

- **A day of real mail through `private`,** comparing the configured limits with the 429s that
  actually arrive.
- **The free tiers' real limits.** The example's figures are published ones; the usage log will
  show the real ones.

## 0.2: quality per task

- **Scores from evaluations.** A command that runs an evaluation set against every route and
  writes a score per route and task. Profiles order their routes by score instead of by hand.
  mailroom's 30 emails are the first set.
- **Catalog sync.** `check -online` on a schedule while serving: a model that leaves its
  provider's list leaves the routes, with a log line and a metric.
- **JSON output, adapted.** Clients always ask with a JSON schema; for a route without structured
  outputs, switchboard sends plain JSON mode with the schema in the instructions and checks the
  answer, as mailroom does today ([mailroom's note](https://github.com/FrancoCazal/mailroom/blob/main/docs/decisions/0007-the-schema-in-the-prompt.md)).
- **Limits learned from headers.** Use the rate-limit headers providers send, where they send
  them, to correct the configured figures.
- **Tokens reserved before sending.** Tokens are counted when an answer arrives, so four
  requests in flight can overshoot a route's tokens per minute: Groq's one 429 in the
  evaluation came that way, with 7,716 of its 8,000 counted. An estimate of each request's
  tokens, reserved when it is sent and settled when it answers, would pass the route over
  before the provider refuses.

## 0.3: an experiment

- **A classifier.** A small model reads each request and picks the profile. It stays only if the
  evaluations show it picks better than a fixed profile, net of the call and quota it spends
  ([0004](decisions/0004-routing-in-layers.md)).

## Later

- **Paid routes next to free ones,** with a budget per client: what Focal Point would need.
- **Several instances** sharing limits, which a per-process log cannot do
  ([0002](decisions/0002-a-usage-log-not-a-database.md)).
- **Embeddings and other endpoints** beyond chat completions.
