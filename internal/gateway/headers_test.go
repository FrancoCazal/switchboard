package gateway

import (
	"net/http"
	"strings"
	"testing"
)

// groqLike answers with Groq's rate-limit headers: requests per day and
// tokens per minute.
func groqLike(limitRequests, remainingRequests, limitTokens, remainingTokens string) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-ratelimit-limit-requests", limitRequests)
		w.Header().Set("x-ratelimit-remaining-requests", remainingRequests)
		w.Header().Set("x-ratelimit-limit-tokens", limitTokens)
		w.Header().Set("x-ratelimit-remaining-tokens", remainingTokens)
		answer("from a")(w, r)
	}
}

func withGroqHeaders(cfg map[string]any) {
	cfg["providers"].(map[string]any)["a"].(map[string]any)["limit_headers"] = map[string]any{
		"rpd": map[string]any{"limit": "x-ratelimit-limit-requests", "remaining": "x-ratelimit-remaining-requests"},
		"tpm": map[string]any{"limit": "x-ratelimit-limit-tokens", "remaining": "x-ratelimit-remaining-tokens"},
	}
}

func TestLimitsAreLearnedFromTheProvidersHeaders(t *testing.T) {
	// The first answer says the day allows 1000 requests and 2 are left:
	// other clients share the key.
	a := newProvider(t, groqLike("1000", "2", "8000", "7900"))
	b := newProvider(t, answer("from b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, chain(
		setModel("a", map[string]any{"rpd": 14400}), withGroqHeaders))

	var routes []string
	for i := 0; i < 4; i++ {
		routes = append(routes, h.post(hello).header.Get("X-Switchboard-Route"))
	}
	if strings.Join(routes, ",") != "a/m,a/m,a/m,b/m" {
		t.Fatalf("998 of a's 1000 requests are used, and a counts its own: %v", routes)
	}
	if !strings.Contains(h.logs.String(), `"msg":"limit learned from the provider's headers","route":"a/m","limit":"rpd","was":14400,"now":1000`) {
		t.Fatalf("log:\n%s", h.logs.String())
	}
	h.wantMetrics(
		`switchboard_route_limit{limit="rpd",route="a/m"} 1000`,
		`switchboard_route_limit{limit="tpm",route="a/m"} 8000`,
		`switchboard_route_requests_today{route="a/m"} 1000`,
	)
}

func TestTokensLeftInTheProvidersMinuteHandOverBeforeA429(t *testing.T) {
	// a's provider has 300 tokens left this minute, from traffic switchboard
	// did not see.
	a := newProvider(t, groqLike("1000", "990", "8000", "300"))
	b := newProvider(t, answer("from b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, withGroqHeaders)
	if r := h.post(hello); r.header.Get("X-Switchboard-Route") != "a/m" {
		t.Fatalf("first: %q", r.header.Get("X-Switchboard-Route"))
	}
	big := `{"model":"main","max_tokens":500,"messages":[{"role":"user","content":"hello"}]}`
	if r := h.post(big); r.header.Get("X-Switchboard-Route") != "b/m" {
		t.Fatalf("500 tokens do not fit in the 300 left: %q", r.header.Get("X-Switchboard-Route"))
	}
	if r := h.post(hello); r.header.Get("X-Switchboard-Route") != "a/m" {
		t.Fatalf("a small one still does: %q", r.header.Get("X-Switchboard-Route"))
	}
}

func TestAProviderWithoutHeadersKeepsTheConfiguredLimits(t *testing.T) {
	a := newProvider(t, answer("from a"))
	h := setup(t, map[string]*provider{"a": a}, []string{"a/m"}, chain(setModel("a", map[string]any{"rpm": 40}), withGroqHeaders))
	h.post(hello)
	h.wantMetrics(`switchboard_route_limit{limit="rpm",route="a/m"} 40`)
	if strings.Contains(h.logs.String(), "limit learned") {
		t.Fatalf("log:\n%s", h.logs.String())
	}
}
