# Roadmap

0.1 routes requests across free OpenAI-compatible providers by fit, limits and a fixed order,
with fallback until the first byte. It has run against stand-ins, including mailroom's own
triage through it, and `check -online` has run against the real providers.

## Done

- **`check -online` against the real providers,** November 28, 2026: six of the seven
  configured models were listed. Groq had retired `llama-3.3-70b-versatile` for free and
  developer accounts on August 16, 2026; the example now uses `openai/gpt-oss-20b` in its place,
  with Groq's token limits per minute and per day.

## To check

- **Real traffic.** A day of mailroom traffic through Cerebras, Groq, Gemini and NVIDIA with
  real keys, comparing the configured limits with the 429s that actually arrive.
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

## 0.3: an experiment

- **A classifier.** A small model reads each request and picks the profile. It stays only if the
  evaluations show it picks better than a fixed profile, net of the call and quota it spends
  ([0004](decisions/0004-routing-in-layers.md)).

## Later

- **Paid routes next to free ones,** with a budget per client: what Focal Point would need.
- **Several instances** sharing limits, which a per-process log cannot do
  ([0002](decisions/0002-a-usage-log-not-a-database.md)).
- **Embeddings and other endpoints** beyond chat completions.
