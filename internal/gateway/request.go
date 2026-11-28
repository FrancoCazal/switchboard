package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// request is a chat completion request, read once: what it asks for decides
// which routes can take it. The body is kept as raw fields so that everything
// switchboard does not touch reaches the provider as the client sent it.
type request struct {
	fields map[string]json.RawMessage
	model  string
	stream bool

	needsTools      bool
	needsJSONSchema bool
	needsVision     bool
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
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &format) == nil && format.Type == "json_schema" {
			req.needsJSONSchema = true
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

// bodyFor writes the request for one model. With usage, a stream asks the
// provider to report its token count in the last chunk.
func (r *request) bodyFor(model string, usage bool) []byte {
	fields := make(map[string]json.RawMessage, len(r.fields)+1)
	for k, v := range r.fields {
		fields[k] = v
	}
	fields["model"], _ = json.Marshal(model)
	if usage && r.stream {
		if _, set := fields["stream_options"]; !set {
			fields["stream_options"] = json.RawMessage(`{"include_usage":true}`)
		}
	}
	out, _ := json.Marshal(fields)
	return out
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
