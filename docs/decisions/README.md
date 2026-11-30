# Decisions

One note per design decision: the context, what was decided, the alternatives and what it
costs. Each starts with a one-line summary.

| Note | Decision |
|---|---|
| [0001](0001-standard-library-only.md) | Go's standard library only |
| [0002](0002-a-usage-log-not-a-database.md) | A usage log, not a database |
| [0003](0003-hand-over-before-the-first-byte.md) | Hand over only before the first byte |
| [0004](0004-routing-in-layers.md) | Routing in layers: fit, limits, then order |
| [0005](0005-which-failures-hand-over.md) | Which failures hand over, and which are the client's |
| [0006](0006-the-providers-own-day.md) | Each provider's day, in its own time zone |
| [0007](0007-privacy-belongs-to-the-provider-and-the-route.md) | Privacy belongs to the provider and the route |
| [0008](0008-keys-stored-as-hashes.md) | Client keys stored as hashes; anonymous only on loopback |
| [0009](0009-tokens-reserved-when-sent.md) | Tokens reserved when a request is sent |
| [0010](0010-the-schema-adapted-to-each-route.md) | A JSON schema adapted to each route, and every answer checked |
| [0011](0011-scores-from-evaluations.md) | Profiles ordered by scores from evaluations |
| [0012](0012-the-catalog-read-while-serving.md) | The providers' catalogs read while serving |
| [0013](0013-limits-learned-from-headers.md) | Limits learned from the providers' headers |
