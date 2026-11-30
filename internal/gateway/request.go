package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/FrancoCazal/switchboard/internal/schema"
)

// request is a chat completion request, read once: what it asks for decides
// which routes can take it. The body is kept as raw fields so that everything
// switchboard does not touch reaches the provider as the client sent it.
type request struct {
	fields map[string]json.RawMessage
	model  string
	stream bool

	needsTools  bool
	needsVision bool
	// The JSON Schema in response_format, when the request asks for one. Every
	// answer that is not streamed is checked against it.
	schema *schema.Schema
	// A rough count of the tokens the request needs: its messages at about
	// four characters a token, plus the room it asks for in the answer.
	tokens int
}

func parseRequest(body []byte) (*request, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, fmt.Errorf("the body is not a JSON object: %w", err)
	}
	req := &request{fields: fields}
	if raw, ok := fields["model"]; ok {
		if err := json.Unmarshal(raw, &req.model); err != nil {
			return nil, errors.New("model must be a string")
		}
	}
	if raw, ok := fields["stream"]; ok {
		if err := json.Unmarshal(raw, &req.stream); err != nil {
			return nil, errors.New("stream must be true or false")
		}
	}
	messages, ok := fields["messages"]
	if !ok {
		return nil, errors.New("messages is missing")
	}
	var list []struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(messages, &list); err != nil {
		return nil, errors.New("messages must be a list")
	}
	for _, m := range list {
		if len(m.Content) > 0 && m.Content[0] == '[' {
			var parts []struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(m.Content, &parts) == nil {
				for _, part := range parts {
					if part.Type == "image_url" || part.Type == "input_image" {
						req.needsVision = true
					}
				}
			}
		}
	}
	if raw, ok := fields["tools"]; ok {
		var tools []json.RawMessage
		if json.Unmarshal(raw, &tools) == nil && len(tools) > 0 {
			req.needsTools = true
		}
	}
	if raw, ok := fields["response_format"]; ok {
		var format struct {
			Type       string `json:"type"`
			JSONSchema struct {
				Schema json.RawMessage `json:"schema"`
			} `json:"json_schema"`
		}
		if json.Unmarshal(raw, &format) == nil && format.Type == "json_schema" {
			s, err := schema.Parse(format.JSONSchema.Schema)
			if err != nil {
				return nil, errors.New("response_format.json_schema.schema must be a JSON object")
			}
			req.schema = s
		}
	}
	answer := 0
	for _, name := range []string{"max_completion_tokens", "max_tokens"} {
		if raw, ok := fields[name]; ok {
			var n int
			if json.Unmarshal(raw, &n) == nil && n > answer {
				answer = n
			}
		}
	}
	req.tokens = len(messages)/4 + answer
	return req, nil
}

// instructionsFor is what a route without structured outputs gets in place of
// the schema in response_format: the sentence mailroom ends its prompt with,
// and the schema on one line.
func instructionsFor(s *schema.Schema) string {
	return "Answer with one JSON object and nothing else, matching this JSON Schema:\n" + s.Text()
}

// estimate is the request's tokens at one route: an adapted request carries
// the schema in its messages too.
func (r *request) estimate(adapt bool) int {
	if adapt && r.schema != nil {
		return r.tokens + len(instructionsFor(r.schema))/4
	}
	return r.tokens
}

// bodyFor writes the request for one model. With usage, a stream asks the
// provider to report its token count in the last chunk. With adapt, a request
// for a JSON schema becomes plain JSON mode, and the schema goes at the end of
// the system message.
func (r *request) bodyFor(model string, usage, adapt bool) []byte {
	fields := make(map[string]json.RawMessage, len(r.fields)+1)
	for k, v := range r.fields {
		fields[k] = v
	}
	fields["model"] = encode(model)
	if usage && r.stream {
		if _, set := fields["stream_options"]; !set {
			fields["stream_options"] = json.RawMessage(`{"include_usage":true}`)
		}
	}
	if adapt && r.schema != nil {
		fields["response_format"] = json.RawMessage(`{"type":"json_object"}`)
		if messages, err := withInstructions(fields["messages"], instructionsFor(r.schema)); err == nil {
			fields["messages"] = messages
		}
	}
	return encode(fields)
}

// withInstructions appends text to the first system or developer message, or
// puts a system message first when there is none.
func withInstructions(raw json.RawMessage, text string) (json.RawMessage, error) {
	var messages []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &messages); err != nil {
		return nil, err
	}
	for _, m := range messages {
		var role string
		_ = json.Unmarshal(m["role"], &role)
		if role != "system" && role != "developer" {
			continue
		}
		var content string
		if json.Unmarshal(m["content"], &content) == nil {
			m["content"] = encode(content + "\n\n" + text)
			return encode(messages), nil
		}
		var parts []json.RawMessage
		if json.Unmarshal(m["content"], &parts) == nil {
			parts = append(parts, encode(map[string]string{"type": "text", "text": text}))
			m["content"] = encode(parts)
			return encode(messages), nil
		}
	}
	system := map[string]json.RawMessage{"role": json.RawMessage(`"system"`), "content": encode(text)}
	return encode(append([]map[string]json.RawMessage{system}, messages...)), nil
}

// encode writes JSON without escaping <, > and &, so the text a provider gets
// reads as the client wrote it.
func encode(v any) json.RawMessage {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// checkAnswer holds an answer to the request's schema. Each choice's content
// must hold a JSON object that fits; one wrapped in a code fence or a sentence
// is taken out of it, and the content becomes the object alone, as structured
// outputs would have given it. It returns the answer to pass on, or what is
// wrong with it.
func (r *request) checkAnswer(data []byte) ([]byte, string) {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, "the answer is not JSON"
	}
	var choices []map[string]json.RawMessage
	if err := json.Unmarshal(body["choices"], &choices); err != nil || len(choices) == 0 {
		return nil, "the answer has no choices"
	}
	changed := false
	for i, choice := range choices {
		var message map[string]json.RawMessage
		if err := json.Unmarshal(choice["message"], &message); err != nil {
			return nil, fmt.Sprintf("choice %d has no message", i)
		}
		var content string
		if json.Unmarshal(message["content"], &content) != nil || strings.TrimSpace(content) == "" {
			return nil, "the answer has no content"
		}
		text, value, ok := schema.Extract(content)
		if !ok {
			return nil, "no JSON object in the answer"
		}
		if problems := r.schema.Check(value); len(problems) > 0 {
			if len(problems) > 3 {
				problems = append(problems[:3], fmt.Sprintf("and %d more", len(problems)-3))
			}
			return nil, "the answer does not match the schema: " + strings.Join(problems, "; ")
		}
		if text != content {
			message["content"] = encode(text)
			choice["message"] = encode(message)
			changed = true
		}
	}
	if !changed {
		return data, ""
	}
	body["choices"] = encode(choices)
	return encode(body), ""
}

// usageOf reads the token counts in an answer or in a stream's chunk.
func usageOf(data []byte) (in, out int, ok bool) {
	var body struct {
		Usage *struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(data, &body) != nil || body.Usage == nil {
		return 0, 0, false
	}
	return body.Usage.PromptTokens, body.Usage.CompletionTokens, true
}

// usageInSSE reads the usage from one line of a server-sent event stream.
func usageInSSE(line []byte) (in, out int, ok bool) {
	data, found := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:"))
	if !found {
		return 0, 0, false
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return 0, 0, false
	}
	return usageOf(data)
}
