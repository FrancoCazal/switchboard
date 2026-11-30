// Package eval runs an evaluation set against a route and scores its answers,
// and keeps the scores per task and route that order a profile's routes.
//
// A set is one task: a request every case shares, the messages each case adds,
// and the checks its answer must pass. A route's score for the task is the
// share of checks its answers passed.
package eval

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/FrancoCazal/switchboard/internal/schema"
)

// Set is an evaluation set, read from a JSON file.
type Set struct {
	Task  string `json:"task"`
	About string `json:"about"`
	// The cases hold data that must stay with providers that do not train on
	// it; routes at other providers are not run.
	Private bool `json:"private"`
	// The fields every case's request starts from; a case's messages go after
	// the request's own.
	Request map[string]json.RawMessage `json:"request"`
	Cases   []Case                     `json:"cases"`

	path string
}

// Case is one input and what its answer must say.
type Case struct {
	ID       string            `json:"id"`
	Messages []json.RawMessage `json:"messages"`
	Expect   []Check           `json:"expect"`
}

// Check is one thing an answer must say. It holds one of Equals, OneOf or
// Not; with When, it counts only for answers that have those values.
type Check struct {
	// The measure the check counts toward; by default its field.
	Name  string `json:"name"`
	Field string `json:"field"`
	// The field's value must be this one.
	Equals json.RawMessage `json:"equals"`
	// The field's value must be one of these.
	OneOf []any `json:"one_of"`
	// The answer must not have all of these values at once.
	Not map[string]any `json:"not"`
	// The check counts only when the answer has all of these values.
	When map[string]any `json:"when"`

	equals any
}

// Load reads a set and checks that every case can be graded.
func Load(path string) (*Set, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var set Set
	if err := json.Unmarshal(raw, &set); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	set.path = path
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if set.Task == "" {
		add("task: missing")
	}
	if _, ok := set.Request["messages"]; ok {
		var list []json.RawMessage
		if json.Unmarshal(set.Request["messages"], &list) != nil {
			add("request.messages: not a list")
		}
	}
	if len(set.Cases) == 0 {
		add("cases: none")
	}
	seen := map[string]bool{}
	for i := range set.Cases {
		c := &set.Cases[i]
		if c.ID == "" || seen[c.ID] {
			add("cases[%d]: the id %q is empty or appears twice", i, c.ID)
		}
		seen[c.ID] = true
		if len(c.Messages) == 0 {
			add("cases.%s: no messages", c.ID)
		}
		if len(c.Expect) == 0 {
			add("cases.%s: nothing to expect", c.ID)
		}
		for j := range c.Expect {
			check := &c.Expect[j]
			kinds := 0
			if len(check.Equals) > 0 {
				kinds++
				if err := json.Unmarshal(check.Equals, &check.equals); err != nil {
					add("cases.%s.expect[%d].equals: %v", c.ID, j, err)
				}
			}
			if check.OneOf != nil {
				kinds++
			}
			if check.Not != nil {
				kinds++
			}
			if kinds != 1 {
				add("cases.%s.expect[%d]: needs one of equals, one_of or not", c.ID, j)
			}
			if check.Not == nil && check.Field == "" {
				add("cases.%s.expect[%d]: field missing", c.ID, j)
			}
			if check.Name == "" {
				check.Name = check.Field
			}
			if check.Name == "" {
				add("cases.%s.expect[%d]: a check with not needs a name", c.ID, j)
			}
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("%s: %s", path, strings.Join(problems, "; "))
	}
	return &set, nil
}

// Path is the file the set was read from.
func (s *Set) Path() string { return s.path }

// Measures are the names checks count toward, in the order the set first
// uses them.
func (s *Set) Measures() []string {
	var out []string
	seen := map[string]bool{}
	for _, c := range s.Cases {
		for _, check := range c.Expect {
			if !seen[check.Name] {
				seen[check.Name] = true
				out = append(out, check.Name)
			}
		}
	}
	return out
}

// Body is a case's request for one route: the set's request, the case's
// messages after its own, and the route as the model.
func (s *Set) Body(c Case, route string) []byte {
	fields := make(map[string]json.RawMessage, len(s.Request)+1)
	for k, v := range s.Request {
		fields[k] = v
	}
	var messages []json.RawMessage
	_ = json.Unmarshal(s.Request["messages"], &messages)
	messages = append(messages, c.Messages...)
	fields["messages"], _ = json.Marshal(messages)
	fields["model"], _ = json.Marshal(route)
	body, _ := json.Marshal(fields)
	return body
}

// Outcome is how one check went for one answer.
type Outcome struct {
	Check  Check
	Passed bool
	Got    any // the answer's value for the check's field
}

// Grade runs a case's checks on an answer. With no answer, a check without
// When fails, and one with When does not count: there is nothing to say
// whether it applies.
func Grade(c Case, answer map[string]any) []Outcome {
	var out []Outcome
	for _, check := range c.Expect {
		if answer == nil {
			if check.When == nil {
				out = append(out, Outcome{Check: check})
			}
			continue
		}
		if check.When != nil && !hasAll(answer, check.When) {
			continue
		}
		got := field(answer, check.Field)
		passed := false
		switch {
		case check.Not != nil:
			passed = !hasAll(answer, check.Not)
			got = pick(answer, check.Not)
		case check.OneOf != nil:
			for _, v := range check.OneOf {
				if schema.Equal(v, got) {
					passed = true
					break
				}
			}
		default:
			passed = schema.Equal(check.equals, got)
		}
		out = append(out, Outcome{Check: check, Passed: passed, Got: got})
	}
	return out
}

// Want describes what a check expects, for a list of misses.
func (c Check) Want() string {
	switch {
	case c.Not != nil:
		return "not " + compact(c.Not)
	case c.OneOf != nil:
		return "one of " + compact(c.OneOf)
	default:
		return compact(c.equals)
	}
}

func compact(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

// pick is the answer's values for the fields named in values.
func pick(answer map[string]any, values map[string]any) map[string]any {
	out := map[string]any{}
	for name := range values {
		out[name] = field(answer, name)
	}
	return out
}

func hasAll(answer map[string]any, values map[string]any) bool {
	for name, want := range values {
		if !schema.Equal(want, field(answer, name)) {
			return false
		}
	}
	return true
}

// field reads a value by name; a dotted name reaches into objects.
func field(answer map[string]any, name string) any {
	var v any = answer
	for _, part := range strings.Split(name, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[part]
	}
	return v
}

// errNoContent is an answer with nothing to grade.
var errNoContent = errors.New("the answer has no JSON object")

// content reads the JSON object in an answer's first choice.
func content(body []byte) (map[string]any, error) {
	var answer struct {
		Choices []struct {
			Message struct {
				Content *string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || len(answer.Choices) == 0 || answer.Choices[0].Message.Content == nil {
		return nil, errNoContent
	}
	_, value, ok := schema.Extract(*answer.Choices[0].Message.Content)
	if !ok {
		return nil, errNoContent
	}
	return value, nil
}
