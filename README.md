![switchboard](docs/brand/banner-1280x320.png)

# switchboard

Every call finds a free line. switchboard puts several OpenAI-compatible model providers behind
one URL and sends each request to the first route that can take it: a model able to do what the
request asks, at a provider allowed to see the data, with quota left right now. When a route
answers 429, fails, or stays silent, the next one answers instead.

One Go binary, no dependencies outside the standard library.

> **Status: 0.2.** The tests run it against stand-in providers, and mailroom's triage has run
> through it end to end. Each part of 0.2 has run against the real providers, on November 30.
> Three routes without structured outputs answered a request with a JSON schema.
> `switchboard eval` scored the `private` routes on mailroom's 30 emails, translated to English
> (Cerebras's Qwen 97.7%, gpt-oss-120b on Groq 89.8%, Mistral Large 4 on NVIDIA 79.0%, with
> seven emails it did not answer in time), and `private` is ordered by those scores. The catalog read took a model Groq retired out of the routes 2.5 s after
> start, and Cerebras's headers raised Qwen's configured 300 requests a minute to 450. A day of
> real mail through it is still to come. See [What is not done](#what-is-not-done).

## Why

Free tiers are generous and unreliable. Each has its own requests per minute and per day, its
own reset time, its own catalog that changes without notice, and some train on what they
receive. switchboard keeps track of all of that, so a client asks for `fast` or `private` and
gets an answer from whichever route can give one.

## How it chooses

```
request ─▶ profile or route ─▶ for each route, in order:
                                  can its model take it?   tools · JSON schema · images · context · privacy
                                  do its limits allow it?  per minute · per day · paused · breaker · listed
                                  send it ─▶ answer, or hand over if nothing came back
```

- **Profiles** are ordered lists of routes, `provider/model`, best first. A request names a
  profile, or one route to skip the choice. A profile with a `task` is ordered by the scores
  `switchboard eval` measured for that task.
- **Limits** are tracked per route: requests and tokens per minute and per day, in the
  provider's own day. Tokens are reserved when a request is sent, so requests in flight count.
  A 429 pauses the route for its `Retry-After`; repeated failures open a breaker. Where a
  provider states its limits in response headers, as Groq and Cerebras do, its figures replace
  the configured ones.
- **Catalogs** are read while serving: every hour, each provider is asked for its list of
  models, and a model that left it leaves the routes until it is listed again.
- **Hand-over** happens until the first byte of an answer. A stream that stopped halfway is not
  restarted elsewhere: the client keeps what it got.
- **Privacy:** a provider marked `trains_on_data` never gets a request from a private profile,
  or one sent with `X-Switchboard-Private: true`.
- **JSON schemas** work on every route: one without structured outputs gets plain JSON mode with
  the schema in its instructions, and every answer is checked against the schema before it
  reaches the client. One that does not fit hands over to the next route.

Every answer says which route gave it, in `X-Switchboard-Route`. When none could, the error lists
every route and what happened to it.

## Quick start

```bash
cp switchboard.example.json switchboard.json   # profiles fast, smart and private
cp .env.example .env                           # provider keys
go build -o switchboard ./cmd/switchboard
set -a; . ./.env; set +a
./switchboard check -online                    # are the configured models still listed?
./switchboard serve
```

```bash
curl -s http://127.0.0.1:4350/v1/chat/completions -H 'Content-Type: application/json' \
  -d '{"model":"fast","messages":[{"role":"user","content":"Say hi"}]}'
```

Any OpenAI client works with `base_url` set to `http://127.0.0.1:4350/v1`. For mailroom:
`MODEL_BASE_URL=http://127.0.0.1:4350/v1` and `MODEL_NAME=private`. Keys, Docker and every setting
are in [the setup guide](docs/setup.md).

## Commands

| Command | What it does |
|---|---|
| `switchboard serve` | The gateway: `/v1/chat/completions`, `/v1/models`, `/metrics`, `/healthz` |
| `switchboard check [-online]` | Checks the configuration and prints the profiles; `-online` asks each provider for its current models |
| `switchboard eval -set <file> [-routes a,b]` | Runs an evaluation set against routes and writes each route's score for the set's task |
| `switchboard key <name>` | A new client key, and the hash that goes in the configuration |
| `switchboard usage [-since 24h\|today\|month]` | Attempts, outcomes, tokens and latency per route, from the usage log |

## Decisions worth knowing

- **Standard library only:** JSON configuration, a JSONL usage log, metrics written by hand
  ([0001](docs/decisions/0001-standard-library-only.md)).
- **A usage log, not a database:** a restart reads the last 48 hours back, so the day's quota is
  not handed out twice ([0002](docs/decisions/0002-a-usage-log-not-a-database.md)).
- **Hand over only before the first byte,** and for a stream the first byte is the first line,
  not the headers ([0003](docs/decisions/0003-hand-over-before-the-first-byte.md)).
- **Routing in layers:** fit, then limits, then the profile's order, written or from scores
  ([0004](docs/decisions/0004-routing-in-layers.md)).
- **Which failures hand over:** 429 pauses, 5xx, 401, 403, 404 and silence count toward the
  breaker, other 4xx go back to the client ([0005](docs/decisions/0005-which-failures-hand-over.md)).
- **Each provider's day in its own zone,** like Gemini's California midnight
  ([0006](docs/decisions/0006-the-providers-own-day.md)).
- **Privacy per provider and route** ([0007](docs/decisions/0007-privacy-belongs-to-the-provider-and-the-route.md)),
  and **keys stored as hashes** ([0008](docs/decisions/0008-keys-stored-as-hashes.md)).
- **Tokens reserved when a request is sent,** settled with the answer's count, after a real 429
  from Groq with four requests in flight ([0009](docs/decisions/0009-tokens-reserved-when-sent.md)).
- **A JSON schema adapted to each route,** and every answer checked against it, so clients stop
  carrying the schema in their own prompts ([0010](docs/decisions/0010-the-schema-adapted-to-each-route.md)).
- **Profiles ordered by scores from evaluations,** run through the same gateway that serves, so
  the next model is measured the way the last one was ([0011](docs/decisions/0011-scores-from-evaluations.md)).
- **The providers' catalogs read while serving;** an empty or unreadable list changes nothing
  ([0012](docs/decisions/0012-the-catalog-read-while-serving.md)).
- **Limits learned from the providers' headers,** mapped per provider, since the same header
  name means per day at Groq and per minute at OpenAI ([0013](docs/decisions/0013-limits-learned-from-headers.md)).

## Tests

```bash
go test -race ./...
```

The gateway tests run switchboard against `httptest` providers. They cover hand-over on 429,
5xx, 404 and silence; the pause a `Retry-After` asks for; the breaker opening and closing;
limits per minute and per day, with a day that resets in California; a restart reading the day
back; streams passed through with their usage counted; a stream that never starts, handed over
within the first-byte timeout; a stream that breaks halfway, not retried; four overlapping
requests on a route with tokens for three, the fourth handed over before the provider refuses;
routes passed over for tools, context and privacy; a JSON schema moved into the instructions of
a route without structured outputs, the object taken out of a code fence, and an answer that
does not fit handed over without opening the breaker; a client error returned as it is; the 429
and 503 a client gets when no route answers; a model that leaves its provider's list, out of
the routes and back, and an empty list that changes nothing; limits read from Groq's headers,
the day's figure replacing the configured one and the tokens left in the minute handing over
before a 429; keys; and the metrics. An evaluation set runs against two stand-in routes, one
that sorts its emails right and one that files everything as urgent, and `check` shows the
profile ordered by the scores it wrote; a route that fails keeps being asked, since its
failures are part of its score. Mutating each of those rules makes a test fail.

## Documentation

- [Architecture](docs/architecture.md): components, a request's path, JSON schemas,
  evaluations, streams, limits, catalogs, the usage log, endpoints and metrics, with diagrams.
- [Setup](docs/setup.md): provider keys, every setting, evaluations, Docker, using it from
  mailroom, and what to do when something goes wrong.
- [Decisions](docs/decisions/README.md) and the [roadmap](docs/roadmap.md).

## What is not done

- **A classifier** that picks the profile per request, the experiment planned for 0.3
  ([roadmap](docs/roadmap.md)).
- **One instance.** Limits live in one process and its log.
- **Chat completions only.**

## License

MIT
