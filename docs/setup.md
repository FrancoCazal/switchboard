# Setup

From keys to the first routed request, then Docker and pointing mailroom at it.

## 1. Keys

Get a key from each provider you want in the pool. All four below have a free tier and speak
OpenAI's API; leave out any you do not want.

| Provider | Where | Environment variable | Base URL | May train on requests? |
|---|---|---|---|---|
| Cerebras | cloud.cerebras.ai | `CEREBRAS_API_KEY` | `https://api.cerebras.ai/v1` | No |
| Gemini | aistudio.google.com | `GEMINI_API_KEY` | `https://generativelanguage.googleapis.com/v1beta/openai` | Yes, on the free tier outside the EU, UK and EEA |
| Groq | console.groq.com | `GROQ_API_KEY` | `https://api.groq.com/openai/v1` | No |
| NVIDIA | build.nvidia.com | `NVIDIA_API_KEY` | `https://integrate.api.nvidia.com/v1` | No |

The last column is from [OpenRouter's comparison of free LLM APIs](https://openrouter.ai/blog/tutorials/free-llm-apis-compared/),
updated September 2026; check each provider's terms for your account. OpenRouter itself
(`https://openrouter.ai/api/v1`, models ending in `:free`) works the same way. Free tiers have no
service guarantee, and several are for development, not for serving other people.

## 2. Configure

```bash
cp switchboard.example.json switchboard.json
cp .env.example .env        # fill in the keys
```

The example has three profiles: `fast`, `smart`, and `private`, which never uses a provider that
may train on the data. Its limits are the published free-tier figures as of November 2026;
**check your own** in each provider's console, and set them per model:

```json
"providers": {
  "nvidia": {
    "base_url": "https://integrate.api.nvidia.com/v1",
    "api_key_env": "NVIDIA_API_KEY",
    "models": {
      "mistralai/mistral-large-4-1t-a52b": { "rpm": 40, "context": 128000 }
    }
  }
}
```

Groq and Cerebras also state their limits in each answer's headers, and the example's
`limit_headers` lets switchboard take the figures from there; NVIDIA sends none.

| Setting | Where | Default | What it is |
|---|---|---|---|
| `listen` | top | `127.0.0.1:4350` | Address to listen on; `SWITCHBOARD_LISTEN` overrides it |
| `usage_dir` | top | `data` | Folder for the daily usage files; `SWITCHBOARD_USAGE_DIR` overrides it |
| `scores_file` | top | none | The file `switchboard eval` writes, and profiles with a `task` are ordered from; `SWITCHBOARD_SCORES_FILE` overrides it |
| `default_profile` | top | | The profile for an empty `model` or `auto` |
| `first_byte_timeout_seconds` | top | `30` | Wait for a route's first byte; during a stream, the longest silence |
| `request_timeout_seconds` | top | `120` | A whole non-streamed answer |
| `breaker_failures`, `breaker_cooldown_seconds` | top | `3`, `60` | Consecutive failures that take a route out, and for how long |
| `rate_limit_cooldown_seconds` | top | `60` | Pause after a 429 without `Retry-After` |
| `catalog_sync_minutes` | top | `60` | How often `serve` asks each provider for its list of models; a negative number turns it off |
| `clients` | top | none | Keys allowed to call, by SHA-256; none means local callers only |
| `base_url`, `api_key_env` | provider | | Where it is, and the variable with its key |
| `trains_on_data` | provider | `false` | Private routes skip it |
| `day_resets_in` | provider | `UTC` | The zone its daily limits reset in; Gemini's is `America/Los_Angeles` |
| `stream_usage` | provider | `false` | Ask for token usage at the end of streams |
| `limit_headers` | provider | none | Which response headers carry `rpm`, `rpd`, `tpm` and `tpd`: `{"limit": "...", "remaining": "..."}` for each. The provider's figures replace the model's; the example has Groq's and Cerebras's |
| `rpm`, `rpd`, `tpm`, `tpd` | model | `0` | Requests and tokens per minute and per day; `0` is not tracked |
| `context` | model | `0` | Tokens the model takes; `0` is not checked |
| `tools`, `vision` | model | `false` | What the model takes; requests that need it skip models without it |
| `json_schema` | model | `false` | The model takes a JSON schema in `response_format`. Without it, switchboard puts the schema in the instructions and checks the answer; a stream with a schema skips the model |
| `candidates`, `private` | profile | | Routes as `provider/model`, best first; never a provider that trains |
| `task` | profile | none | Order the routes by their scores for this task, from `scores_file`; the written order breaks ties |

Then check it, and ask each provider whether it still has the models you listed:

```bash
go build -o switchboard ./cmd/switchboard
set -a; . ./.env; set +a
./switchboard check -online
```

A model a provider dropped shows as `NOT LISTED`, before it fails a request. While serving,
switchboard asks the same at startup and every `catalog_sync_minutes`, and takes such a route out
by itself until the provider lists it again.

## 3. Run

```bash
./switchboard serve
```

```bash
curl -s http://127.0.0.1:4350/v1/chat/completions -H 'Content-Type: application/json' \
  -d '{"model":"fast","messages":[{"role":"user","content":"Say hi"}]}' -D - | grep -i x-switchboard
```

`X-Switchboard-Route` says which route answered and `X-Switchboard-Attempts` how many it took.
`./switchboard usage -since today` sums the day per route.

## Evaluations

A profile with a `task`, like the example's `private`, is ordered by the scores in
`scores_file`. The repository carries the scores measured for mailroom's triage in
[`evals/scores.json`](../evals/scores.json). To measure your own routes:

```bash
./switchboard eval -set evals/mailroom-triage.json
```

It runs the set against every route of the profiles with the set's task, prints each route's
score with its misses, and writes the scores. Restart `serve` to pick up the new order;
`./switchboard check` shows it.

| Flag | Default | What it does |
|---|---|---|
| `-routes` | the profiles with the set's task | Routes or profiles to run, separated by commas |
| `-concurrency` | `4` | Cases in flight at once on each route |
| `-first-byte` | `first_byte_timeout_seconds` | The wait for a route's first byte; a slow model needs more than serving allows |
| `-wait` | `10m` | The longest one case waits for a route's limits |
| `-write` | `true` | `-write=false` prints the scores without writing them |

The run spends the routes' quota and is counted against it like any request, with `eval` as
the client in the usage log. A set's format is in [`evals/README.md`](../evals/README.md).

## Keys for clients

On loopback with no `clients`, local callers need no key. To let anything else call, or in
Docker:

```bash
./switchboard key mailroom
```

It prints the key once, and the entry for `clients`. Clients send it as
`Authorization: Bearer sb_...`.

## Docker

The image sets `SWITCHBOARD_LISTEN=0.0.0.0:4350` and `SWITCHBOARD_USAGE_DIR=/data`, which take
precedence over the file: inside a container, `127.0.0.1` cannot be reached through the
published port. The same `switchboard.json` works locally and in Docker, with one addition: at
least one client, because off loopback switchboard refuses anonymous callers.

```bash
docker compose run --rm switchboard key mailroom   # put the entry in "clients"
docker compose up -d --build
docker compose run --rm switchboard usage -since today
```

The port is published on `127.0.0.1` only. The usage log lives in the `usage` volume, so it
survives rebuilds. `./evals` is mounted read-only at `/evals`, where the image looks for
`scores.json`: run `switchboard eval` from a checkout, then restart the container to pick up
the new order.

## Using it

Any OpenAI-compatible client works with the base URL `http://127.0.0.1:4350/v1`, a profile or a
`provider/model` as the model, and the client key. For mailroom, in its `.env`:

```
MODEL_BASE_URL=http://127.0.0.1:4350/v1
MODEL_API_KEY=sb_...
MODEL_NAME=private
MODEL_JSON_SCHEMA=false
```

`private` keeps the text of emails away from providers that may train on it. From mailroom's
Docker container, the host is `host.docker.internal` instead of `127.0.0.1`.

With `MODEL_JSON_SCHEMA=false`, mailroom asks for plain JSON and puts its schema in its own
prompt. With `true`, it sends the schema in `response_format` and switchboard adapts it to each
route and checks every answer ([0010](decisions/0010-the-schema-adapted-to-each-route.md));
mailroom's prompt still carries its own copy, so a route without structured outputs would read
the schema twice.

## When something goes wrong

| What you see | Why | What to do |
|---|---|---|
| `the environment variable X is not set` at start | A provider's key is missing | Set it, or remove the provider |
| `clients: none configured, so anyone could call` | Listening off loopback without keys | `switchboard key <name>` and add the entry |
| `400 no_capable_route` | No route in the profile can take the request | The error says what it needs: tools, a JSON schema, images, privacy or context |
| `429 quota_exhausted` with `Retry-After` | Every route is at its limits | Wait, add routes, or check the limits against your accounts |
| `503 no_route_answered` | Every route failed | The `attempts` in the error say what each answered |
| Attempts with outcome `invalid` | The answer did not fit the request's JSON schema | The `detail` names the fields; the `X-Switchboard-Schema` of a good answer says whether the provider or the instructions held the model to it |
| A route keeps getting 429s while switchboard thinks it is available | The configured limits are higher than the account's, or the day zone is wrong | Set `limit_headers` if the provider sends them; otherwise lower `rpm`/`rpd`; check `day_resets_in` |
| The log says `limit learned from the provider's headers` | The provider's figure differs from the one configured; `was` and `now` show both | Nothing to do; copy `now` into the configuration to start from it after a restart |
| `providers.X.limit_headers: "rph" is not rpm, rpd, tpm or tpd` | Only those four are tracked | Leave the others out: hourly limits are not tracked |
| `check -online` shows `NOT LISTED` | The provider dropped or renamed the model | Replace it in the provider's models and the profiles |
| The log says `route not in its provider's list of models; out of the routes` | The same, found while serving; the route takes no requests | Replace the model; if the provider serves it without listing it, set `catalog_sync_minutes` to `-1` |
| The log says `catalog not read; routes left as they were` | The provider's `GET /models` failed or came back empty | Nothing changed; check the key and `base_url` if it keeps happening |
| `profiles.X.task: set scores_file` | A profile names a task with nowhere to read its scores | Set `scores_file`, or remove `task` |
| `eval` ends with `Not written, since they answered no case` | Those routes failed, timed out or stayed at their limits for every case | The misses list why; a slow model may need a longer `-first-byte` |
| The profile's order did not change after `eval` | Profiles are ordered at startup | Restart `serve` |
| From Docker, "the response ended prematurely" or a reset connection, and `usage` shows no attempts | switchboard listens on `127.0.0.1` inside the container, out of the published port's reach; images built before the `SWITCHBOARD_LISTEN` default did | `git pull` and `docker compose up -d --build` |
| The container exits at start with `clients: none configured` | It listens on `0.0.0.0` without client keys | `docker compose run --rm switchboard key <name>` and add the entry |
