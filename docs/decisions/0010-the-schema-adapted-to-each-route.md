# 0010. A JSON schema adapted to each route, and every answer checked

> **TL;DR:** Clients ask with a JSON schema. A route whose model takes one gets the request as
> sent; a route without structured outputs gets plain JSON mode with the schema at the end of
> its instructions. Either way, an answer that is not streamed is checked against the schema
> before it reaches the client, and one that does not fit hands over to the next route.

Accepted · November 2026

## Context

In 0.1 a request with `response_format` of type `json_schema` skipped every route not marked
`json_schema`. None of the routes in `private` is, so a client that wanted JSON had to ask for
plain JSON mode and put the schema in its own prompt, as mailroom does
([mailroom's 0007](https://github.com/FrancoCazal/mailroom/blob/main/docs/decisions/0007-the-schema-in-the-prompt.md)):
in its first real run, an endpoint dropped the schema from JSON mode and the model answered
with field names of its own. Every client would have to repeat that work, and know which
routes need it.

## Decision

- A request with a JSON schema reaches a route marked `json_schema` as the client sent it.
- For a route without it, switchboard sends `response_format: {"type": "json_object"}` and
  appends to the first system message "Answer with one JSON object and nothing else, matching
  this JSON Schema:" and the schema on one line, keys in the order the client wrote them. With
  no system message, that text becomes one. It is the sentence mailroom ends its prompt with,
  so mailroom's prompt without its last paragraph comes out word for word.
- Every answer that is not streamed is checked against the schema
  ([`internal/schema`](../../internal/schema/schema.go)): type, enum, const, properties,
  required, additionalProperties, items, the bounds on numbers, strings and arrays, pattern,
  anyOf, oneOf, allOf and `$ref` within the schema. An object wrapped in a code fence or a
  sentence is taken out, and the client gets the object alone, as structured outputs would
  have given it.
- An answer that does not fit is logged as `invalid` and the next route is tried; the client
  has seen nothing yet ([0003](0003-hand-over-before-the-first-byte.md)). The route answered,
  so its breaker does not count it, and its tokens count against its limits.
- `X-Switchboard-Schema` says how the schema was held: `provider` or `instructions`.
- A stream with a schema still skips routes without structured outputs: it reaches the client
  as it comes, so it cannot be checked first.

## Alternatives considered

- **Pass the request through and let the client check.** What 0.1 did for JSON mode; every
  client carries mailroom's workaround.
- **Count an invalid answer toward the breaker.** A route that cannot hold to one schema still
  answers other requests. How well a route follows a task's schema is a matter of quality,
  which evaluations measure.
- **Buffer a stream to check it.** It would stop being a stream.
- **A JSON Schema library.** A dependency ([0001](0001-standard-library-only.md)), for the part
  of the standard structured outputs use, which fits in one file.

## Consequences

- A client asks with a schema whatever routes its profile has; mailroom could send its schema
  with `MODEL_JSON_SCHEMA=true` and drop it from its prompt.
- Keywords outside the subset are not checked, and a pattern Go's regexp cannot compile, such
  as one with a lookahead, is not checked either.
- A request with a schema costs more tokens on an adapted route, by the size of the schema; the
  reservation counts them ([0009](0009-tokens-reserved-when-sent.md)).
