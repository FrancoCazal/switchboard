# 0008. Client keys stored as hashes; anonymous only on loopback

> **TL;DR:** Clients send `Authorization: Bearer sb_...`; the configuration holds only the key's
> SHA-256. With no clients configured, switchboard serves anyone, so it refuses to start unless it
> listens on a loopback address.

Accepted · November 2026

## Context

switchboard holds every provider's key. Anyone who can call it spends those keys' quotas and
reads the answers. The configuration file is often committed or copied; the keys in it should not
be usable if it leaks.

## Decision

- `switchboard key <name>` prints a new key (`sb_` and 32 random bytes in base64url) once, and the
  entry with its SHA-256 for the configuration.
- Every endpoint but `/healthz` checks the key, `/metrics` included.
- The client's name goes into the usage log with each attempt.
- No clients and a non-loopback `listen` is a configuration error.

## Consequences

- A lost key cannot be recovered, only replaced.
- In Docker, listening on `0.0.0.0` inside the container, at least one client is required.
