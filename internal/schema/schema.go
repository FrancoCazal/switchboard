// Package schema checks a JSON answer against the JSON Schema a request asked
// for, and finds the JSON object in an answer that wraps it in a code fence or
// a sentence.
//
// It covers the keywords structured outputs use: type, enum, const,
// properties, required, additionalProperties, items, the bounds on numbers,
// strings and arrays, pattern, anyOf, oneOf, allOf, and $ref within the same
// schema. Other keywords are not checked. A pattern Go's regexp cannot compile,
// such as one with a lookahead, is not checked either.
package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// Schema is a parsed JSON Schema.
type Schema struct {
	root map[string]any
	text string // the schema as compact JSON, keys in their original order

	mu       sync.Mutex
	patterns map[string]*regexp.Regexp // nil when the pattern does not compile
}

// Parse reads a schema, which must be a JSON object.
func Parse(raw []byte) (*Schema, error) {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil || root == nil {
		return nil, errors.New("the schema is not a JSON object")
	}
	text, err := Compact(raw)
	if err != nil {
		return nil, err
	}
	return &Schema{root: root, text: text, patterns: map[string]*regexp.Regexp{}}, nil
}

// Text is the schema as one line of JSON, with its keys in the order they
// came in, as JavaScript's JSON.stringify writes it.
func (s *Schema) Text() string { return s.text }

// Check returns what is wrong with a value, as "path: problem", sorted; none
// when it fits. The value is what encoding/json decodes into an any.
func (s *Schema) Check(value any) []string {
	var problems []string
	s.check(s.root, value, "answer", &problems, 0)
	sort.Strings(problems)
	return problems
}

const maxDepth = 64

func (s *Schema) check(node map[string]any, v any, path string, out *[]string, depth int) {
	if depth > maxDepth {
		*out = append(*out, path+": the schema nests too deep")
		return
	}
	add := func(format string, args ...any) {
		*out = append(*out, path+": "+fmt.Sprintf(format, args...))
	}
	if ref, ok := node["$ref"].(string); ok {
		target, err := s.resolve(ref)
		if err != nil {
			add("%v", err)
			return
		}
		s.check(target, v, path, out, depth+1)
	}
	if t, ok := node["type"]; ok && !typeMatches(t, v) {
		add("expected %s, got %s", describeType(t), kind(v))
		return
	}
	if values, ok := node["enum"].([]any); ok {
		found := false
		for _, e := range values {
			if equal(e, v) {
				found = true
				break
			}
		}
		if !found {
			add("%s is not one of %s", short(v), short(values))
		}
	}
	if c, ok := node["const"]; ok && !equal(c, v) {
		add("%s is not %s", short(v), short(c))
	}
	for _, key := range []string{"allOf", "anyOf", "oneOf"} {
		branches, ok := node[key].([]any)
		if !ok {
			continue
		}
		passed := 0
		var first []string
		for _, b := range branches {
			branch, ok := b.(map[string]any)
			if !ok {
				continue
			}
			var problems []string
			s.check(branch, v, path, &problems, depth+1)
			if len(problems) == 0 {
				passed++
			} else if first == nil {
				first = problems
			}
		}
		switch {
		case key == "allOf" && passed < len(branches):
			*out = append(*out, first...)
		case key == "anyOf" && passed == 0:
			add("matches none of anyOf (%s)", strings.Join(first, "; "))
		case key == "oneOf" && passed != 1:
			add("matches %d of oneOf, not exactly one", passed)
		}
	}

	switch x := v.(type) {
	case map[string]any:
		s.object(node, x, path, out, depth)
	case []any:
		if n, ok := number(node["minItems"]); ok && float64(len(x)) < n {
			add("%d items, fewer than %v", len(x), n)
		}
		if n, ok := number(node["maxItems"]); ok && float64(len(x)) > n {
			add("%d items, more than %v", len(x), n)
		}
		if items, ok := node["items"].(map[string]any); ok {
			for i, item := range x {
				s.check(items, item, path+"["+strconv.Itoa(i)+"]", out, depth+1)
			}
		}
	case string:
		length := float64(utf8.RuneCountInString(x))
		if n, ok := number(node["minLength"]); ok && length < n {
			add("%v characters, fewer than %v", length, n)
		}
		if n, ok := number(node["maxLength"]); ok && length > n {
			add("%v characters, more than %v", length, n)
		}
		if p, ok := node["pattern"].(string); ok {
			if re := s.pattern(p); re != nil && !re.MatchString(x) {
				add("%s does not match %s", short(x), p)
			}
		}
	case float64:
		if n, ok := number(node["minimum"]); ok && x < n {
			add("%v is below the minimum %v", x, n)
		}
		if n, ok := number(node["maximum"]); ok && x > n {
			add("%v is above the maximum %v", x, n)
		}
		if n, ok := number(node["exclusiveMinimum"]); ok && x <= n {
			add("%v is not above %v", x, n)
		}
		if n, ok := number(node["exclusiveMaximum"]); ok && x >= n {
			add("%v is not below %v", x, n)
		}
	}
}

func (s *Schema) object(node map[string]any, x map[string]any, path string, out *[]string, depth int) {
	if required, ok := node["required"].([]any); ok {
		for _, r := range required {
			if name, ok := r.(string); ok {
				if _, present := x[name]; !present {
					*out = append(*out, join(path, name)+": missing")
				}
			}
		}
	}
	properties, _ := node["properties"].(map[string]any)
	names := make([]string, 0, len(x))
	for name := range x {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if p, ok := properties[name].(map[string]any); ok {
			s.check(p, x[name], join(path, name), out, depth+1)
			continue
		}
		switch extra := node["additionalProperties"].(type) {
		case bool:
			if !extra {
				*out = append(*out, join(path, name)+": not in the schema")
			}
		case map[string]any:
			s.check(extra, x[name], join(path, name), out, depth+1)
		}
	}
	if n, ok := number(node["minProperties"]); ok && float64(len(x)) < n {
		*out = append(*out, fmt.Sprintf("%s: %d properties, fewer than %v", path, len(x), n))
	}
	if n, ok := number(node["maxProperties"]); ok && float64(len(x)) > n {
		*out = append(*out, fmt.Sprintf("%s: %d properties, more than %v", path, len(x), n))
	}
}

func join(path, name string) string {
	if path == "answer" {
		return name
	}
	return path + "." + name
}

// resolve follows a $ref inside the same schema: "#", "#/$defs/x",
// "#/definitions/x" or any JSON pointer from the root.
func (s *Schema) resolve(ref string) (map[string]any, error) {
	pointer, ok := strings.CutPrefix(ref, "#")
	if !ok {
		return nil, fmt.Errorf("$ref %q points outside the schema", ref)
	}
	var node any = s.root
	for _, part := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		if part == "" {
			continue
		}
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		m, ok := node.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("$ref %q does not resolve", ref)
		}
		node = m[part]
	}
	m, ok := node.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("$ref %q does not resolve", ref)
	}
	return m, nil
}

func (s *Schema) pattern(p string) *regexp.Regexp {
	s.mu.Lock()
	defer s.mu.Unlock()
	re, seen := s.patterns[p]
	if !seen {
		re, _ = regexp.Compile(p)
		s.patterns[p] = re
	}
	return re
}

func typeMatches(t any, v any) bool {
	switch t := t.(type) {
	case string:
		return isType(t, v)
	case []any:
		for _, one := range t {
			if name, ok := one.(string); ok && isType(name, v) {
				return true
			}
		}
		return false
	}
	return true
}

func isType(name string, v any) bool {
	switch name {
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "null":
		return v == nil
	case "number":
		_, ok := v.(float64)
		return ok
	case "integer":
		f, ok := v.(float64)
		return ok && f == math.Trunc(f)
	}
	return true
}

func describeType(t any) string {
	if list, ok := t.([]any); ok {
		names := make([]string, 0, len(list))
		for _, one := range list {
			names = append(names, fmt.Sprint(one))
		}
		return strings.Join(names, " or ")
	}
	return fmt.Sprint(t)
}

func kind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case bool:
		return "boolean"
	case float64:
		return "number"
	}
	return fmt.Sprintf("%T", v)
}

func number(v any) (float64, bool) {
	f, ok := v.(float64)
	return f, ok
}

// equal compares two decoded JSON values.
func equal(a, b any) bool {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			if w, ok := y[k]; !ok || !equal(v, w) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !equal(x[i], y[i]) {
				return false
			}
		}
		return true
	}
	return a == b
}

// Equal compares two values as encoding/json decodes them into an any.
func Equal(a, b any) bool { return equal(a, b) }

func short(v any) string {
	data, _ := json.Marshal(v)
	if len(data) > 60 {
		return string(data[:57]) + "..."
	}
	return string(data)
}

// Extract finds the JSON object in an answer: the whole text, or, when the
// model wrapped it in a code fence or a sentence, what lies between the first
// "{" and the last "}". It returns the object's text and its decoded value.
func Extract(text string) (string, map[string]any, bool) {
	candidates := []string{strings.TrimSpace(text)}
	if start, end := strings.Index(text, "{"), strings.LastIndex(text, "}"); start >= 0 && end > start {
		candidates = append(candidates, text[start:end+1])
	}
	for _, c := range candidates {
		var v map[string]any
		if json.Unmarshal([]byte(c), &v) == nil && v != nil {
			return c, v, true
		}
	}
	return "", nil, false
}

// Compact writes JSON on one line, keeping the order of keys and writing
// strings without escaping <, > and &, as JavaScript's JSON.stringify does.
func Compact(raw []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var b strings.Builder
	type frame struct {
		object bool
		n      int
	}
	var stack []frame
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", fmt.Errorf("not valid JSON: %w", err)
		}
		if d, ok := tok.(json.Delim); ok && (d == '}' || d == ']') {
			stack = stack[:len(stack)-1]
			b.WriteRune(rune(d))
			if len(stack) == 0 {
				break
			}
			continue
		}
		if len(stack) > 0 {
			top := &stack[len(stack)-1]
			switch {
			case top.object && top.n%2 == 1:
				b.WriteByte(':')
			case top.n > 0:
				b.WriteByte(',')
			}
			top.n++
		}
		switch t := tok.(type) {
		case json.Delim:
			b.WriteRune(rune(t))
			stack = append(stack, frame{object: t == '{'})
		case string:
			b.WriteString(quote(t))
		case json.Number:
			b.WriteString(t.String())
		case bool:
			b.WriteString(strconv.FormatBool(t))
		case nil:
			b.WriteString("null")
		}
		if len(stack) == 0 {
			break
		}
	}
	return b.String(), nil
}

func quote(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(buf.String(), "\n")
}
