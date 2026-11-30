# Architecture

switchboard is one Go binary with no dependencies outside the standard library. It speaks
OpenAI's chat completions API on one side and forwards each request to one of several
OpenAI-compatible providers on the other, choosing the route per request.

## Components

```mermaid
flowchart LR
  clients["Clients<br/>mailroom · scripts · SDKs"]

  subgraph sb["switchboard"]
    auth["Keys"]
    router["Router<br/>profile → routes"]
    tracker["Limits<br/>quotas · pauses · breaker"]
    log["Usage log<br/>JSONL per day"]
    scores["Scores<br/>per task and route"]
    catalog["Catalog sync<br/>each provider's models"]
    metrics["/metrics"]
  end

  cerebras["Cerebras"]
  groq["Groq"]
  gemini["Gemini"]
  nvidia["NVIDIA"]

  clients -- "POST /v1/chat/completions" --> auth
  auth --> router
  router <--> tracker
  router -- "one attempt per route" --> cerebras
  router --> groq
  router --> gemini
  router --> nvidia
  router -- "every attempt" --> log
  log -. "read back at startup" .-> tracker
  scores -. "profile order at startup" .-> router
  catalog -. "GET /models, hourly" .-> cerebras
  catalog -.-> groq
  catalog -.-> gemini
  catalog -.-> nvidia
  catalog -. "routes listed or not" .-> tracker
  tracker -. "route gauges" .-> metrics
```

| Part | Where | What it does |
|---|---|---|
| Configuration | `internal/config` | Providers, their models' limits and abilities, profiles, client keys; every problem reported at once |
| Limits | `internal/limits` | Per route: requests and tokens in the last minute and the provider's day, a pause after a 429, a breaker after failures, and whether its provider lists it |
| Catalog | `internal/catalog` | Asks a provider for its list of models; `check -online` and `serve` both use it |
| Usage log | `internal/usage` | One JSON line per attempt in `usage-YYYY-MM-DD.jsonl`; read back at startup and by `switchboard usage` |
| Gateway | `internal/gateway` | Keys, routing, forwarding, streaming, OpenAI-shaped errors, `/v1/models` |
| Schema | `internal/schema` | Checks an answer against the JSON schema its request asked for, and finds the object in an answer wrapped in a code fence |
| Evaluations | `internal/eval` | Reads an evaluation set, grades each answer against its checks, and keeps the scores per task and route |
| Metrics | `internal/metrics` | Counters, gauges and histograms in Prometheus's text format |
| Command | `cmd/switchboard` | `serve`, `check [-online]`, `eval`, `key`, `usage` |

## A request's path

```mermaid
flowchart TD
  req["Request"] --> resolve{"Profile, route,<br/>or unknown?"}
  resolve -- "unknown" --> e404["404 model_not_found"]
  resolve -- "profile or route" --> fit

  subgraph each["For each route, in order"]
    fit{"Can its model<br/>take the request?"} -- "yes" --> take{"Do its limits<br/>allow one now?"}
    take -- "yes" --> send["Send it"]
  end

  send -- "answer" --> ok["Answer the client"]
  send -- "other 4xx" --> passthrough["Return it as it is"]
  send -- "an answer that does not<br/>fit the JSON schema" --> next
  fit -- "no" --> next["Next route"]
  take -- "no" --> next
  send -- "429: pause the route" --> next
  send -- "5xx, 401, 403, 404,<br/>no first byte: count a failure" --> next
  next -. "another route" .-> fit
  next -- "none left" --> final["400 no_capable_route,<br/>429 with Retry-After,<br/>or 503 with every attempt"]
```

When no route is left: 400 if no route could take the request at all, 429 with `Retry-After`
when only the providers' limits stood in the way, and 503 when something failed.

1. **Resolve.** An empty model or `auto` is the default profile. A profile name gives its routes
   in order: as written, or, for a profile with a `task`, by score (see
   [Evaluations](#evaluations)). `provider/model` gives that single route, with no fallback.
2. **Fit.** A route is passed over when its model cannot take the request: the request has
   `tools` or image parts and the model is not marked as able; the request streams an answer
   with a JSON schema and the model has no structured outputs; the request is larger than the
   model's context (messages at about four characters a token, plus the answer's
   `max_tokens`); or the route is private and the provider may train on the data.
3. **Take.** The route's limits are checked and counted in one step, so two requests cannot
   both take the last slot of a minute.
4. **Send.** The body goes to the provider as the client sent it, with only `model` replaced,
   and `stream_options.include_usage` added for providers marked `stream_usage`. A request with
   a JSON schema, for a model without structured outputs, goes as plain JSON mode with the
   schema at the end of the system message ([0010](decisions/0010-the-schema-adapted-to-each-route.md)).
5. **Hand over or answer.** Until the first byte of an answer, a failure leaves the client
   untouched and the next route is tried. After it, the answer belongs to that route
   ([why](decisions/0003-hand-over-before-the-first-byte.md)). An answer to a request with a
   JSON schema is checked before it is passed on, and one that does not fit hands over.

The answer carries `X-Switchboard-Route` and `X-Switchboard-Attempts`, and, for a request with a
JSON schema, `X-Switchboard-Schema`: `provider` when the provider held the model to it,
`instructions` when switchboard put it in the prompt. When no route answered, the error lists
every route with what happened to it.

## JSON schemas

A client asks with a JSON schema in `response_format`, whatever routes its profile has.

| Route | What the provider gets | The answer |
|---|---|---|
| Marked `json_schema` | The request as sent | Checked against the schema |
| Not marked | `{"type": "json_object"}`, and "Answer with one JSON object and nothing else, matching this JSON Schema:" with the schema on one line, at the end of the system message | Checked against the schema |

The check covers the keywords structured outputs use: type, enum, const, properties, required,
additionalProperties, items, the bounds on numbers, strings and arrays, pattern, anyOf, oneOf,
allOf and `$ref` within the schema. An object inside a code fence or a sentence is taken out, and
the client gets the object alone. An answer that does not fit is logged as `invalid` and the
next route is tried. A stream with a schema goes only to routes marked `json_schema`, since it
reaches the client before it could be checked.

## Evaluations

`switchboard eval -set <file>` measures how well each route does one task
([0011](decisions/0011-scores-from-evaluations.md)).

```mermaid
flowchart LR
  set["Evaluation set<br/>request · cases · checks"] --> eval["switchboard eval"]
  eval -- "each case to one route,<br/>every route at once" --> gw["Gateway<br/>in the same process"]
  gw --> providers["Providers"]
  gw -- "client eval" --> log["Usage log"]
  eval -- "score per route" --> scores["scores_file"]
  scores -. "next start" .-> serve["serve and check:<br/>profiles with a task, by score"]
```

- **A set** is one task: a request every case shares, the messages each case adds, and checks on
  the fields of the answer. [`evals/`](../evals/README.md) has the format and mailroom's set.
- **The run** sends each case to one route through the gateway `serve` uses, without a port or
  a key: the same JSON schema handling, the same limits, read back from the usage log, and the
  same log, with `eval` as the client. Routes run at the same time, four cases at once on each.
  A case that meets the route's limits waits for them, up to `-wait`; the breaker is off, since
  a slow route's timeouts are part of what is measured. A private set skips providers that may
  train on the data, and a provider without its key is skipped.
- **The score** is the share of checks passed over all cases. A case with no answer, or with an
  answer that does not fit the set's schema, fails every check that has no `when`.
- **The scores file** keeps the last result per task and route: the score, each check's tally,
  the cases with no answer and the invalid ones, the seconds the run took and when it ran. A
  route that answered no case is left out.
- **The order.** At startup, `serve` and `check` order each profile with a `task` by its routes'
  scores, best first. Ties keep the written order; routes without a score go after the scored
  ones, in the written order. `serve` logs the order, and `check` prints each route's score.

## Streams

```mermaid
sequenceDiagram
  participant C as Client
  participant S as switchboard
  participant A as Route A
  participant B as Route B

  C->>S: stream: true
  S->>A: request
  A-->>S: headers, then silence
  Note over S: no first line within first_byte_timeout_seconds
  S->>B: same request
  B-->>S: first line
  S-->>C: headers (X-Switchboard-Route: B), first line
  B-->>S: more lines
  S-->>C: each line, flushed
  Note over S,B: If B stops now, C keeps what it got:<br/>the stream ends and B counts a failure.
```

switchboard waits for the first line of the body, not only the headers: some providers send
headers at once and the tokens much later. During the stream, the same timeout is the longest
silence allowed between two lines.

## Limits

Each route tracks what its configuration sets, or what its provider's headers state: requests
per minute (`rpm`) and per day (`rpd`), tokens per minute (`tpm`) and per day (`tpd`). Zero
means not tracked.

- **The minute** is a sliding window of the last 60 seconds.
- **The day** is the provider's: it resets at midnight in `day_resets_in`, UTC by default.
  Gemini's free tier resets at midnight in California.
- **Tokens** are reserved when a request is sent, from the same estimate the context check
  uses, and settled with the `usage` the provider reports: the real count replaces the
  reservation, a request refused or never answered releases it, and an answer without a count
  keeps the estimate. A request that would take the minute or the day past the limit goes to
  the next route, with the time enough of the minute ages out
  ([0009](decisions/0009-tokens-reserved-when-sent.md)).
- **A 429** pauses the route until its `Retry-After` (seconds or a date, at most a day), or for
  `rate_limit_cooldown_seconds` without one.
- **The breaker** takes a route out for `breaker_cooldown_seconds` after `breaker_failures`
  consecutive failures: server errors, a refused key, a model the provider no longer has, or
  no first byte in time. One success closes it.
- **Not listed.** A route whose model is missing from its provider's list takes nothing until it
  is listed again (see [Catalogs](#catalogs)).
- **Learned from headers.** For a provider with `limit_headers`, each answer's rate-limit
  headers correct the route after its tokens are settled: a figure the provider states replaces
  the one in use, with a log line, `limit learned from the provider's headers`, when it changes;
  and what it says is left raises switchboard's count when the provider has seen more, as when
  another client shares the key. It never lowers the count, since requests in flight may not
  have reached the provider yet. `switchboard_route_limit` shows the figures in use
  ([0013](decisions/0013-limits-learned-from-headers.md)).

| Provider | Headers | Mapped to |
|---|---|---|
| Groq | `x-ratelimit-limit-requests`, `x-ratelimit-limit-tokens`, and a `remaining` for each | `rpd`, `tpm` |
| Cerebras | `x-ratelimit-limit-requests-minute`, `-day`, the same for tokens, and a `remaining` for each | `rpm`, `rpd`, `tpm`, `tpd` |
| NVIDIA | none | the configured figures |

## Catalogs

`serve` asks each provider for `GET /models` at startup and then every `catalog_sync_minutes`,
60 by default ([0012](decisions/0012-the-catalog-read-while-serving.md)). `check -online` makes
the same request once.

| The provider's list | What happens |
|---|---|
| Has the model | Nothing, or the route is back if it was out: an info line, `route listed again; back in the routes` |
| Does not have it | The route is out: a warning, `route not in its provider's list of models; out of the routes`. A profile passes it over with `not_listed`; a request for that route alone gets a 503 that says so |
| Cannot be read, or is empty | Nothing changes: a warning, `catalog not read; routes left as they were` |

Each change counts once in `switchboard_catalog_changes_total`, and `switchboard_route_listed` is
0 while a route is out. A negative `catalog_sync_minutes` turns the reads off.

## The usage log

One line per attempt, in `usage_dir/usage-YYYY-MM-DD.jsonl` (the UTC day):

```json
{"at":"2026-11-28T19:50:50Z","client":"mailroom","profile":"private","route":"nvidia/mistralai/mistral-large-4-1t-a52b","attempt":1,"outcome":"ok","status":200,"tokens_in":900,"tokens_out":60,"latency_ms":2140}
```

| Outcome | Meaning | Counts against the quota at restart |
|---|---|---|
| `ok` | Answered | yes |
| `rate_limited` | 429 | no |
| `failed` | 5xx, 401, 403 or 404 | yes |
| `timeout` | No first byte in time, or the connection failed | no |
| `client_error` | Another 4xx, returned to the client | yes |
| `broken` | A stream stopped after it started | yes |
| `canceled` | The client went away | yes, when the provider had answered |
| `invalid` | The answer did not fit the JSON schema asked for | yes |

At startup, switchboard reads the last 48 hours back and counts the attempts that reached a
provider, so a restart does not hand out the day's quota twice
([why a log and not a database](decisions/0002-a-usage-log-not-a-database.md)).

## Endpoints

| Endpoint | Key | What it does |
|---|---|---|
| `POST /v1/chat/completions` | yes | Routes a chat completion, streamed or not |
| `GET /v1/models` | yes | The profiles, then every route, in OpenAI's list shape |
| `GET /metrics` | yes | Prometheus text format |
| `GET /healthz` | no | `ok` |

Keys are `Authorization: Bearer sb_...`; the configuration holds only their SHA-256. With no
clients configured, switchboard serves anyone, and so refuses to start unless it listens on a
loopback address.

| Metric | Labels |
|---|---|
| `switchboard_requests_total` | `profile`, `outcome` |
| `switchboard_attempts_total` | `route`, `outcome` |
| `switchboard_skips_total` | `route`, `reason` |
| `switchboard_fallbacks_total` | `profile` |
| `switchboard_tokens_total` | `route`, `direction` |
| `switchboard_first_byte_seconds` | `route` (histogram) |
| `switchboard_route_available`, `switchboard_route_requests_today`, `switchboard_route_requests_per_day`, `switchboard_route_listed` | `route` |
| `switchboard_route_limit` | `route`, `limit` (`rpm`, `rpd`, `tpm` or `tpd`) |
| `switchboard_catalog_checks_total` | `provider`, `outcome` (`ok` or `error`) |
| `switchboard_catalog_changes_total` | `route`, `listed` |
