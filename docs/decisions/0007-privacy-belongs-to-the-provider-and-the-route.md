# 0007. Privacy belongs to the provider and the route

> **TL;DR:** A provider is marked when it may train on what it receives; a private profile, or a
> request with `X-Switchboard-Private: true`, never goes there. A private profile that lists such
> a provider is a configuration error.

Accepted · November 2026

## Context

Free tiers pay with data. According to OpenRouter's September 2026 comparison, Google AI Studio's
free tier may use requests to train outside the EU, UK and EEA, and Mistral's Experiment tier may
too. Some traffic must never go there: mailroom sends the text of people's emails.

## Decision

- `trains_on_data: true` on a provider.
- `private: true` on a profile; `X-Switchboard-Private: true` (or `1`) on a request makes any
  profile private for that request.
- A private request passes over those providers. A private profile that lists one fails the
  configuration check, so the mistake surfaces at startup rather than in a request.

## Consequences

- The mark is what the configuration says, from each provider's terms; switchboard cannot verify
  it. The setup guide lists where each provider says it.
- A private request with no private route left gets a 400 that says so.
