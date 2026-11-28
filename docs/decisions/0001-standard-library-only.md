# 0001. Go's standard library only

> **TL;DR:** switchboard has no dependencies: `net/http`, `encoding/json`, `log/slog` and
> `crypto` cover a gateway. Configuration is JSON, the usage log is JSONL, and metrics are
> written in Prometheus's text format by hand.

Accepted · November 2026

## Context

A gateway sits in front of every model call, holds every provider key, and should be easy to
run anywhere and to audit. The usual choices each bring a dependency tree: a YAML parser, a
SQLite driver, Prometheus's client library. The environment switchboard was first built in
could not download Go modules at all, which forced the question early.

## Decision

- Configuration in JSON, read with `DisallowUnknownFields`, so a misspelled key is an error.
- Usage in JSON lines, one file per day ([0002](0002-a-usage-log-not-a-database.md)).
- Metrics: counters, gauges and histograms in about 200 lines, in Prometheus's text format.
- Time zone data embedded with `time/tzdata`, so day limits work in a container without zone
  files.

## Alternatives considered

- **YAML.** Friendlier to write and allows comments. It needs a parser module, and JSON's
  strictness catches typos YAML would read as new keys.
- **Prometheus's client library.** The standard, with process metrics for free; a dependency
  tree for what fits in one file here.
- **SQLite.** A real query language over usage, at the cost of a driver: cgo, or a large pure-Go
  port.

## Consequences

- `go build` makes one static binary; the container image is the binary on distroless.
- Nothing to update for security advisories outside Go itself.
- The configuration has no comments; the documentation carries them.
