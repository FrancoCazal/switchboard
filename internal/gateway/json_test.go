package gateway

import (
	"strings"
	"testing"
	"time"

	"github.com/FrancoCazal/switchboard/internal/usage"
)

const triageSchema = `{"type":"object","properties":{"actionable":{"type":"boolean"},"priority":{"type":"integer","minimum":0,"maximum":4}},"required":["actionable","priority"],"additionalProperties":false}`

func schemaRequest(stream bool, messages string) string {
	s := "false"
	if stream {
		s = "true"
	}
	return `{"model":"main","stream":` + s + `,"messages":` + messages + `,"response_format":{"type":"json_schema","json_schema":{"name":"triage","strict":true,"schema":` + triageSchema + `}}}`
}

const withSystem = `[{"role":"system","content":"You sort email."},{"role":"user","content":"<email>Fix the checkout</email>"}]`

func TestARouteWithoutStructuredOutputsGetsTheSchemaInItsInstructions(t *testing.T) {
	// a answers the way models in JSON mode often do: in a code fence.
	a := newProvider(t, answer("```json\n{\"actionable\":true,\"priority\":2}\n```"))
	h := setup(t, map[string]*provider{"a": a}, []string{"a/m"}, setModel("a", map[string]any{"json_schema": false}))

	r := h.post(schemaRequest(false, withSystem))
	if r.status != 200 || r.header.Get("X-Switchboard-Schema") != "instructions" {
		t.Fatalf("got %d %q %s", r.status, r.header.Get("X-Switchboard-Schema"), r.body)
	}
	content := r.payload["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"]
	if content != `{"actionable":true,"priority":2}` {
		t.Fatalf("the client gets the object alone, as structured outputs give it: %q", content)
	}
	sent := a.calls[0]
	if format := sent["response_format"].(map[string]any); format["type"] != "json_object" || format["json_schema"] != nil {
		t.Fatalf("a gets plain JSON mode: %v", format)
	}
	messages := sent["messages"].([]any)
	system := messages[0].(map[string]any)["content"].(string)
	want := "You sort email.\n\nAnswer with one JSON object and nothing else, matching this JSON Schema:\n" + triageSchema
	if len(messages) != 2 || system != want {
		t.Fatalf("the schema goes at the end of the system message:\n%q\nwant\n%q", system, want)
	}
	if user := messages[1].(map[string]any)["content"]; user != "<email>Fix the checkout</email>" {
		t.Fatalf("the rest reaches the provider as sent: %q", user)
	}
}

func TestWithoutASystemMessageTheInstructionsComeFirst(t *testing.T) {
	a := newProvider(t, answer(`{"actionable":false,"priority":0}`))
	h := setup(t, map[string]*provider{"a": a}, []string{"a/m"}, setModel("a", map[string]any{"json_schema": false}))
	if r := h.post(schemaRequest(false, `[{"role":"user","content":"hi"}]`)); r.status != 200 {
		t.Fatalf("got %d %s", r.status, r.body)
	}
	messages := a.calls[0]["messages"].([]any)
	first := messages[0].(map[string]any)
	if len(messages) != 2 || first["role"] != "system" || !strings.HasPrefix(first["content"].(string), "Answer with one JSON object") {
		t.Fatalf("got %v", messages)
	}
}

func TestARouteWithStructuredOutputsGetsTheSchemaAsSentAndItsAnswerIsStillChecked(t *testing.T) {
	a := newProvider(t, answer(`{"actionable":true,"priority":1}`))
	h := setup(t, map[string]*provider{"a": a}, []string{"a/m"}, nil)
	r := h.post(schemaRequest(false, withSystem))
	if r.status != 200 || r.header.Get("X-Switchboard-Schema") != "provider" {
		t.Fatalf("got %d %q %s", r.status, r.header.Get("X-Switchboard-Schema"), r.body)
	}
	sent := a.calls[0]
	if sent["response_format"].(map[string]any)["type"] != "json_schema" {
		t.Fatalf("the provider holds the model to the schema: %v", sent["response_format"])
	}
	if system := sent["messages"].([]any)[0].(map[string]any)["content"]; system != "You sort email." {
		t.Fatalf("no instructions added: %q", system)
	}
}

func TestAnAnswerThatDoesNotFitHandsOver(t *testing.T) {
	a := newProvider(t, answer(`{"actionable":"yes","priority":9}`))
	b := newProvider(t, answer(`{"actionable":true,"priority":3}`))
	// One failure would open a's breaker.
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, chain(
		setModel("a", map[string]any{"json_schema": false}),
		func(cfg map[string]any) { cfg["breaker_failures"] = 1 },
	))

	r := h.post(schemaRequest(false, withSystem))
	if r.status != 200 || r.header.Get("X-Switchboard-Route") != "b/m" {
		t.Fatalf("got %d %q %s", r.status, r.header.Get("X-Switchboard-Route"), r.body)
	}
	events, _ := usage.Read(h.dir, h.clock.Now().Add(-time.Hour), h.clock.Now())
	if len(events) != 2 || events[0].Outcome != usage.Invalid || events[0].TokensIn != 11 || events[1].Outcome != usage.OK {
		t.Fatalf("usage log: %+v", events)
	}

	// With a request without a schema, a's answer goes through as it is.
	if r := h.post(hello); r.header.Get("X-Switchboard-Route") != "a/m" {
		t.Fatalf("an invalid answer does not count toward a's breaker: %q", r.header.Get("X-Switchboard-Route"))
	}
}

func TestWhenNoAnswerFitsTheClientGetsA503ThatSaysWhy(t *testing.T) {
	a := newProvider(t, answer("I would file this as urgent."))
	h := setup(t, map[string]*provider{"a": a}, []string{"a/m"}, setModel("a", map[string]any{"json_schema": false}))
	r := h.post(schemaRequest(false, withSystem))
	if r.status != 503 {
		t.Fatalf("got %d %s", r.status, r.body)
	}
	attempt := r.payload["error"].(map[string]any)["attempts"].([]any)[0].(map[string]any)
	if attempt["outcome"] != usage.Invalid || attempt["detail"] != "no JSON object in the answer" {
		t.Fatalf("attempt %v", attempt)
	}

	b := newProvider(t, answer(`{"actionable":true}`))
	h = setup(t, map[string]*provider{"b": b}, []string{"b/m"}, setModel("b", map[string]any{"json_schema": false}))
	r = h.post(schemaRequest(false, withSystem))
	attempt = r.payload["error"].(map[string]any)["attempts"].([]any)[0].(map[string]any)
	if r.status != 503 || !strings.Contains(attempt["detail"].(string), "priority: missing") {
		t.Fatalf("got %d %v", r.status, attempt)
	}
}

func TestAStreamWithASchemaOnlyGoesToARouteWithStructuredOutputs(t *testing.T) {
	a := newProvider(t, stream(`data: {"choices":[{"delta":{"content":"from a"}}]}`, `data: [DONE]`))
	b := newProvider(t, stream(`data: {"choices":[{"delta":{"content":"from b"}}]}`, `data: [DONE]`))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, setModel("a", map[string]any{"json_schema": false}))
	r := h.post(schemaRequest(true, withSystem))
	if r.header.Get("X-Switchboard-Route") != "b/m" || a.Calls() != 0 {
		t.Fatalf("a cannot be checked before the client sees it: %q, a calls %d", r.header.Get("X-Switchboard-Route"), a.Calls())
	}

	h = setup(t, map[string]*provider{"a": a}, []string{"a/m"}, setModel("a", map[string]any{"json_schema": false}))
	r = h.post(schemaRequest(true, withSystem))
	if r.status != 400 || !strings.Contains(r.body, "structured outputs") {
		t.Fatalf("got %d %s", r.status, r.body)
	}
}

func TestASchemaThatIsNotAnObjectIsRefused(t *testing.T) {
	a := newProvider(t, answer("x"))
	h := setup(t, map[string]*provider{"a": a}, []string{"a/m"}, nil)
	r := h.post(`{"model":"main","messages":[{"role":"user","content":"hi"}],"response_format":{"type":"json_schema","json_schema":{"name":"x"}}}`)
	if r.status != 400 || a.Calls() != 0 {
		t.Fatalf("got %d %s", r.status, r.body)
	}
}
