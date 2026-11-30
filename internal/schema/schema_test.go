package schema

import (
	"encoding/json"
	"strings"
	"testing"
)

// The schema mailroom's triage asks for, as zod writes it.
const triage = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "properties": {
    "actionable": {"type": "boolean"},
    "category": {"type": "string", "enum": ["bug", "request", "other"]},
    "title": {"type": "string", "maxLength": 12},
    "priority": {"type": "integer", "minimum": 0, "maximum": 4},
    "dueDate": {"anyOf": [{"type": "string", "pattern": "^\\d{4}-\\d{2}-\\d{2}$"}, {"type": "null"}]},
    "confidence": {"type": "number", "minimum": 0, "maximum": 1}
  },
  "required": ["actionable", "category", "title", "priority", "dueDate", "confidence"],
  "additionalProperties": false
}`

func decode(t *testing.T, text string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestAnAnswerThatFitsHasNoProblems(t *testing.T) {
	s, err := Parse([]byte(triage))
	if err != nil {
		t.Fatal(err)
	}
	for _, answer := range []string{
		`{"actionable":true,"category":"bug","title":"Fix it","priority":2,"dueDate":"2026-12-15","confidence":0.9}`,
		`{"actionable":false,"category":"other","title":"","priority":0,"dueDate":null,"confidence":1}`,
		`{"actionable":false,"category":"other","title":"","priority":2.0,"dueDate":null,"confidence":0}`,
	} {
		if problems := s.Check(decode(t, answer)); len(problems) > 0 {
			t.Errorf("%s: %v", answer, problems)
		}
	}
}

func TestEachKindOfProblemIsReported(t *testing.T) {
	s, _ := Parse([]byte(triage))
	cases := map[string]string{
		`{"actionable":"yes","category":"bug","title":"","priority":1,"dueDate":null,"confidence":1}`:                "actionable: expected boolean, got string",
		`{"actionable":true,"category":"feature","title":"","priority":1,"dueDate":null,"confidence":1}`:             `category: "feature" is not one of`,
		`{"actionable":true,"category":"bug","title":"Fix the checkout","priority":1,"dueDate":null,"confidence":1}`: "title: 16 characters, more than 12",
		`{"actionable":true,"category":"bug","title":"","priority":5,"dueDate":null,"confidence":1}`:                 "priority: 5 is above the maximum 4",
		`{"actionable":true,"category":"bug","title":"","priority":1.5,"dueDate":null,"confidence":1}`:               "priority: expected integer, got number",
		`{"actionable":true,"category":"bug","title":"","priority":1,"dueDate":"15/12/2026","confidence":1}`:         "dueDate: matches none of anyOf",
		`{"actionable":true,"category":"bug","title":"","priority":1,"confidence":1}`:                                "dueDate: missing",
		`{"actionable":true,"category":"bug","title":"","priority":1,"dueDate":null,"confidence":1,"urgent":true}`:   "urgent: not in the schema",
		`{"actionable":true,"category":"bug","title":"","priority":1,"dueDate":null,"confidence":-0.5}`:              "confidence: -0.5 is below the minimum 0",
		`["not", "an", "object"]`: "answer: expected object, got array",
	}
	for answer, want := range cases {
		problems := s.Check(decode(t, answer))
		if !strings.Contains(strings.Join(problems, "\n"), want) {
			t.Errorf("%s: want %q, got %v", answer, want, problems)
		}
	}
}

func TestRefsArraysAndTypeLists(t *testing.T) {
	s, err := Parse([]byte(`{
		"type": "object",
		"properties": {
			"tags": {"type": "array", "items": {"$ref": "#/$defs/tag"}, "minItems": 1, "maxItems": 2},
			"note": {"type": ["string", "null"]},
			"kind": {"const": "issue"},
			"score": {"oneOf": [{"type": "integer"}, {"type": "number", "exclusiveMinimum": 10}]}
		},
		"$defs": {"tag": {"type": "string", "minLength": 2}}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if p := s.Check(decode(t, `{"tags":["ok","go"],"note":null,"kind":"issue","score":3}`)); len(p) > 0 {
		t.Fatalf("fits: %v", p)
	}
	problems := strings.Join(s.Check(decode(t, `{"tags":["ok","x","z"],"note":3,"kind":"pr","score":12}`)), "\n")
	for _, want := range []string{
		"tags: 3 items, more than 2",
		"tags[1]: 1 characters, fewer than 2",
		"note: expected string or null, got number",
		`kind: "pr" is not "issue"`,
		"score: matches 2 of oneOf, not exactly one",
	} {
		if !strings.Contains(problems, want) {
			t.Errorf("want %q in\n%s", want, problems)
		}
	}
}

func TestAPatternGoCannotCompileIsNotChecked(t *testing.T) {
	s, _ := Parse([]byte(`{"type":"string","pattern":"^(?=a)a$"}`))
	if p := s.Check("b"); len(p) > 0 {
		t.Fatalf("got %v", p)
	}
}

func TestParseRefusesWhatIsNotAnObject(t *testing.T) {
	for _, raw := range []string{`[]`, `"x"`, `{`, `null`} {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Errorf("%s: no error", raw)
		}
	}
}

func TestExtractFindsTheObjectInsideAFenceOrASentence(t *testing.T) {
	for text, want := range map[string]string{
		`{"a":1}`:                              `{"a":1}`,
		"  {\"a\":1}\n":                        `{"a":1}`,
		"```json\n{\"a\":{\"b\":2}}\n```":      `{"a":{"b":2}}`,
		"Here is the answer: {\"a\":1}. Done.": `{"a":1}`,
	} {
		got, v, ok := Extract(text)
		if !ok || got != want || v == nil {
			t.Errorf("%q: got %q %v", text, got, ok)
		}
	}
	for _, text := range []string{"", "no json here", "{not json}", "[1,2]"} {
		if _, _, ok := Extract(text); ok {
			t.Errorf("%q: found an object", text)
		}
	}
}

func TestCompactKeepsTheOrderOfKeysAndWritesLikeJavaScript(t *testing.T) {
	got, err := Compact([]byte("{\n  \"z\": 1,\n  \"a\": [true, null, 2.50, \"\\u003cb\\u003e \\\\d\"],\n  \"m\": {}\n}"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"z":1,"a":[true,null,2.50,"<b> \\d"],"m":{}}`; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	s, _ := Parse([]byte(triage))
	if !strings.HasPrefix(s.Text(), `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","properties":{"actionable"`) {
		t.Fatalf("text %s", s.Text())
	}
}
