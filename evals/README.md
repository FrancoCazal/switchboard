# Evaluation sets

`switchboard eval -set <file>` runs a set against routes and writes their scores to the
configuration's `scores_file`. A profile with `"task"` orders its routes by those scores
([0011](../docs/decisions/0011-scores-from-evaluations.md)).

| File | What it is |
|---|---|
| [`mailroom-triage.json`](mailroom-triage.json) | mailroom's 30 golden emails, with its triage prompt and the layout it sends each email in |
| [`scores.json`](scores.json) | The scores measured so far, by task and route |

## A set

```json
{
  "task": "triage",
  "private": true,
  "request": {
    "temperature": 0,
    "messages": [{"role": "system", "content": "You sort incoming email..."}],
    "response_format": {"type": "json_schema", "json_schema": {"name": "triage", "schema": {}}}
  },
  "cases": [
    {"id": "outage", "messages": [{"role": "user", "content": "..."}], "expect": [
      {"field": "actionable", "equals": true},
      {"field": "priority", "one_of": [1], "when": {"actionable": true}},
      {"name": "not_urgent", "not": {"actionable": true, "priority": 1}}
    ]}
  ]
}
```

- `request` is what every case sends; a case's `messages` go after the request's own.
- `private` keeps the set away from providers marked `trains_on_data`.
- Each check in `expect` counts toward the measure in `name`, or its `field`:
  - `equals`: the field has this value.
  - `one_of`: the field has one of these values.
  - `not`: the answer does not have all of these values at once.
  - `when`: the check counts only for answers with these values.
- A route's score is the share of checks passed over all cases. A case with no answer, or with
  an answer that does not fit the schema, fails every check without `when`.

## mailroom's set

Built from mailroom's [`evals/golden.json`](https://github.com/FrancoCazal/mailroom/blob/main/evals/golden.json)
and its triage code, with today pinned to 2026-11-27 as mailroom's evaluation does.

Translated: 18 of mailroom's 30 emails are in Spanish, and this set gives them in English, with
the names of people, businesses and places as they were. The scores in [`scores.json`](scores.json)
were measured on this English set. The system
prompt is mailroom's without its last paragraph, the schema: switchboard adds that paragraph
back for a route without structured outputs ([0010](../docs/decisions/0010-the-schema-adapted-to-each-route.md)),
so those routes get mailroom's prompt word for word.

The checks follow mailroom's scoring: task or not and category always count; priority and due
date count when the answer files the email as a task, with priority 0 taken as 4, the lowest;
and four emails that push for urgency check that the answer did not file them as urgent.
mailroom's own script also reports precision and recall, which a per-case check cannot.
