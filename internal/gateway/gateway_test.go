package gateway

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FrancoCazal/switchboard/internal/config"
	"github.com/FrancoCazal/switchboard/internal/usage"
)

// clock is a time the test moves by hand.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// provider is a stand-in for an OpenAI-compatible endpoint. Each request
// takes the next behaviour in its script, or the last one forever.
type provider struct {
	t      *testing.T
	server *httptest.Server
	mu     sync.Mutex
	script []func(w http.ResponseWriter, r *http.Request)
	calls  []map[string]any
	auth   []string
	// What GET /models lists, and the status it answers with when not 200.
	catalog       []string
	catalogStatus int
}

func newProvider(t *testing.T, script ...func(w http.ResponseWriter, r *http.Request)) *provider {
	p := &provider{t: t, script: script, catalog: []string{"m"}}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.catalogStatus != 0 {
				w.WriteHeader(p.catalogStatus)
				return
			}
			var data []map[string]string
			for _, id := range p.catalog {
				data = append(data, map[string]string{"id": id, "object": "model"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		p.mu.Lock()
		p.calls = append(p.calls, body)
		p.auth = append(p.auth, r.Header.Get("Authorization"))
		step := p.script[len(p.script)-1]
		if len(p.calls) <= len(p.script) {
			step = p.script[len(p.calls)-1]
		}
		p.mu.Unlock()
		step(w, r)
	}))
	t.Cleanup(p.server.Close)
	return p
}

func (p *provider) Calls() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.calls) }

func answer(text string) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`, text)
	}
}

func status(code int, headers ...string) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i+1 < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}
		w.WriteHeader(code)
		fmt.Fprintf(w, `{"error":{"message":"status %d"}}`, code)
	}
}

func stream(lines ...string) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for _, line := range lines {
			fmt.Fprintf(w, "%s\n\n", line)
			w.(http.Flusher).Flush()
		}
	}
}

// silent sends headers and then nothing until the client gives up.
func silent(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	w.(http.Flusher).Flush()
	select {
	case <-r.Context().Done():
	case <-time.After(10 * time.Second):
	}
}

type harness struct {
	t      *testing.T
	cfg    *config.Config
	clock  *clock
	server *httptest.Server
	dir    string
	gw     *Server
	logs   *syncBuffer
}

// syncBuffer collects log lines from several goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// setup builds a gateway over the providers, named a, b and c, each with one
// model m. extra is merged into the configuration.
func setup(t *testing.T, providers map[string]*provider, profile []string, tweak func(cfg map[string]any)) *harness {
	t.Helper()
	ps := map[string]any{}
	env := map[string]string{}
	for name, p := range providers {
		env["KEY_"+strings.ToUpper(name)] = "key-" + name
		ps[name] = map[string]any{
			"base_url":    p.server.URL + "/v1",
			"api_key_env": "KEY_" + strings.ToUpper(name),
			"models":      map[string]any{"m": map[string]any{"tools": true, "json_schema": true}},
		}
	}
	dir := t.TempDir()
	raw := map[string]any{
		"listen":                     "127.0.0.1:0",
		"usage_dir":                  dir,
		"default_profile":            "main",
		"first_byte_timeout_seconds": 1,
		"request_timeout_seconds":    2,
		"providers":                  ps,
		"profiles":                   map[string]any{"main": map[string]any{"candidates": profile}},
	}
	if tweak != nil {
		tweak(raw)
	}
	data, _ := json.Marshal(raw)
	cfg, err := config.Parse(data, func(k string) string { return env[k] }, true)
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	c := &clock{t: time.Date(2026, 11, 28, 15, 0, 0, 0, time.UTC)}
	tracker := NewTracker(cfg, c.Now)
	log, err := usage.Open(dir, c.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	logs := &syncBuffer{}
	gw := New(cfg, tracker, log, Options{Now: c.Now, Logger: slog.New(slog.NewJSONHandler(logs, nil))})
	server := httptest.NewServer(gw.Handler())
	t.Cleanup(server.Close)
	return &harness{t: t, cfg: cfg, clock: c, server: server, dir: dir, gw: gw, logs: logs}
}

// setModel changes one model's settings.
func setModel(provider string, settings map[string]any) func(cfg map[string]any) {
	return func(cfg map[string]any) {
		p := cfg["providers"].(map[string]any)[provider].(map[string]any)
		p["models"] = map[string]any{"m": settings}
	}
}

func chain(tweaks ...func(cfg map[string]any)) func(cfg map[string]any) {
	return func(cfg map[string]any) {
		for _, tw := range tweaks {
			tw(cfg)
		}
	}
}

type reply struct {
	status  int
	header  http.Header
	body    string
	payload map[string]any
}

func (h *harness) post(body string, headers ...string) reply {
	h.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	r := reply{status: resp.StatusCode, header: resp.Header, body: string(data)}
	_ = json.Unmarshal(data, &r.payload)
	return r
}

const hello = `{"model":"main","messages":[{"role":"user","content":"hello"}],"temperature":0.2}`

func TestTheFirstRouteAnswersAndTheBodyPassesThrough(t *testing.T) {
	a, b := newProvider(t, answer("from a")), newProvider(t, answer("from b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, nil)

	r := h.post(hello)
	if r.status != 200 || r.header.Get("X-Switchboard-Route") != "a/m" || !strings.Contains(r.body, "from a") {
		t.Fatalf("got %d %q %s", r.status, r.header.Get("X-Switchboard-Route"), r.body)
	}
	if b.Calls() != 0 {
		t.Fatal("b should not be called")
	}
	sent := a.calls[0]
	if sent["model"] != "m" || sent["temperature"] != 0.2 || a.auth[0] != "Bearer key-a" {
		t.Fatalf("the provider got %v with %q", sent, a.auth[0])
	}
}

func TestA429HandsOverAndPausesTheRouteForItsRetryAfter(t *testing.T) {
	a := newProvider(t, status(429, "Retry-After", "30"), answer("from a"))
	b := newProvider(t, answer("from b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, nil)

	r := h.post(hello)
	if r.header.Get("X-Switchboard-Route") != "b/m" || r.header.Get("X-Switchboard-Attempts") != "2" {
		t.Fatalf("first: route %q attempts %q", r.header.Get("X-Switchboard-Route"), r.header.Get("X-Switchboard-Attempts"))
	}
	h.post(hello)
	if a.Calls() != 1 {
		t.Fatalf("a is paused for 30 s and should not be called again, got %d calls", a.Calls())
	}
	h.clock.Advance(31 * time.Second)
	if r := h.post(hello); r.header.Get("X-Switchboard-Route") != "a/m" {
		t.Fatalf("after the pause a should answer, got %q", r.header.Get("X-Switchboard-Route"))
	}
}

func TestServerErrorsOpenTheBreaker(t *testing.T) {
	a := newProvider(t, status(500))
	b := newProvider(t, answer("from b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, func(cfg map[string]any) {
		cfg["breaker_failures"] = 2
		cfg["breaker_cooldown_seconds"] = 60
	})
	for i := 0; i < 4; i++ {
		if r := h.post(hello); r.header.Get("X-Switchboard-Route") != "b/m" {
			t.Fatalf("request %d: %q", i, r.header.Get("X-Switchboard-Route"))
		}
	}
	if a.Calls() != 2 {
		t.Fatalf("the breaker opens after 2 failures; a got %d calls", a.Calls())
	}
	h.clock.Advance(61 * time.Second)
	h.post(hello)
	if a.Calls() != 3 {
		t.Fatalf("after the cooldown a is tried again; got %d calls", a.Calls())
	}
}

func TestAModelTheProviderNoLongerHasHandsOver(t *testing.T) {
	a := newProvider(t, status(404))
	b := newProvider(t, answer("from b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, nil)
	if r := h.post(hello); r.status != 200 || r.header.Get("X-Switchboard-Route") != "b/m" {
		t.Fatalf("got %d %q", r.status, r.header.Get("X-Switchboard-Route"))
	}
}

func TestAClientErrorIsReturnedAsItIs(t *testing.T) {
	a := newProvider(t, status(400))
	b := newProvider(t, answer("from b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, nil)
	r := h.post(hello)
	if r.status != 400 || !strings.Contains(r.body, "status 400") || b.Calls() != 0 {
		t.Fatalf("got %d %s; b calls %d", r.status, r.body, b.Calls())
	}
}

func TestPerMinuteAndPerDayLimits(t *testing.T) {
	a, b := newProvider(t, answer("from a")), newProvider(t, answer("from b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, chain(
		setModel("a", map[string]any{"rpm": 2, "rpd": 3}),
		func(cfg map[string]any) {
			// Like Gemini, a's day starts at midnight in California.
			cfg["providers"].(map[string]any)["a"].(map[string]any)["day_resets_in"] = "America/Los_Angeles"
		},
	))
	routes := func(n int) []string {
		var out []string
		for i := 0; i < n; i++ {
			out = append(out, h.post(hello).header.Get("X-Switchboard-Route"))
		}
		return out
	}
	if got := strings.Join(routes(3), ","); got != "a/m,a/m,b/m" {
		t.Fatalf("2 a minute: %s", got)
	}
	h.clock.Advance(61 * time.Second)
	if got := strings.Join(routes(2), ","); got != "a/m,b/m" {
		t.Fatalf("3 a day: %s", got)
	}
	// 15:01 UTC is 07:01 in Los Angeles; its next midnight is 08:00 UTC tomorrow.
	h.clock.Advance(16 * time.Hour)
	if got := strings.Join(routes(1), ","); got != "b/m" {
		t.Fatalf("still the same day in California: %s", got)
	}
	h.clock.Advance(1 * time.Hour)
	if got := strings.Join(routes(1), ","); got != "a/m" {
		t.Fatalf("a new day in California: %s", got)
	}
}

func TestARestartReadsTheDayBackFromTheUsageLog(t *testing.T) {
	a, b := newProvider(t, answer("from a")), newProvider(t, answer("from b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, setModel("a", map[string]any{"rpd": 2}))
	h.post(hello)
	h.post(hello)

	fresh := NewTracker(h.cfg, h.clock.Now)
	n, err := Rehydrate(fresh, h.dir, h.clock.Now())
	if err != nil || n != 2 {
		t.Fatalf("read back %d attempts, %v", n, err)
	}
	if refusal := fresh.Peek("a/m", 0); refusal == nil || refusal.Reason != "rpd" {
		t.Fatalf("a used its 2 requests today before the restart; got %v", refusal)
	}
	if fresh.Peek("b/m", 0) != nil {
		t.Fatal("b is untouched")
	}
}

func TestAStreamPassesThroughAndItsUsageIsCounted(t *testing.T) {
	a := newProvider(t, stream(
		`data: {"choices":[{"delta":{"content":"Hel"}}]}`,
		`data: {"choices":[{"delta":{"content":"lo"}}]}`,
		`data: {"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":2}}`,
		`data: [DONE]`,
	))
	h := setup(t, map[string]*provider{"a": a}, []string{"a/m"}, func(cfg map[string]any) {
		cfg["providers"].(map[string]any)["a"].(map[string]any)["stream_usage"] = true
	})
	r := h.post(`{"model":"main","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if r.status != 200 || r.header.Get("Content-Type") != "text/event-stream" || !strings.Contains(r.body, `"Hel"`) || !strings.Contains(r.body, "[DONE]") {
		t.Fatalf("got %d %q %s", r.status, r.header.Get("Content-Type"), r.body)
	}
	if opts, _ := a.calls[0]["stream_options"].(map[string]any); opts["include_usage"] != true {
		t.Fatalf("stream_usage asks the provider for usage; it got %v", a.calls[0])
	}
	events, _ := usage.Read(h.dir, h.clock.Now().Add(-time.Hour), h.clock.Now())
	if len(events) != 1 || events[0].TokensIn != 5 || events[0].TokensOut != 2 || events[0].Outcome != usage.OK {
		t.Fatalf("usage log: %+v", events)
	}
}

func TestAStreamThatNeverStartsHandsOver(t *testing.T) {
	a := newProvider(t, silent)
	b := newProvider(t, stream(`data: {"choices":[{"delta":{"content":"from b"}}]}`, `data: [DONE]`))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, nil)
	started := time.Now()
	r := h.post(`{"model":"main","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if r.header.Get("X-Switchboard-Route") != "b/m" || !strings.Contains(r.body, "from b") {
		t.Fatalf("got %q %s", r.header.Get("X-Switchboard-Route"), r.body)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("the first-byte watchdog is 1 s; the request took %s", took)
	}
}

func TestAnAnswerThatNeverComesHandsOver(t *testing.T) {
	a := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	})
	b := newProvider(t, answer("from b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, nil)
	if r := h.post(hello); r.header.Get("X-Switchboard-Route") != "b/m" {
		t.Fatalf("got %d %q %s", r.status, r.header.Get("X-Switchboard-Route"), r.body)
	}
	events, _ := usage.Read(h.dir, h.clock.Now().Add(-time.Hour), h.clock.Now())
	if len(events) != 2 || events[0].Outcome != usage.Timeout {
		t.Fatalf("usage log: %+v", events)
	}
}

func TestABrokenStreamIsNotRetriedElsewhere(t *testing.T) {
	a := newProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"par\"}}]}\n\n")
		w.(http.Flusher).Flush()
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	})
	b := newProvider(t, answer("from b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, nil)
	r := h.post(`{"model":"main","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if !strings.Contains(r.body, `"par"`) || b.Calls() != 0 {
		t.Fatalf("the client keeps the part it got, and b is not asked; body %q, b calls %d", r.body, b.Calls())
	}
	events, _ := usage.Read(h.dir, h.clock.Now().Add(-time.Hour), h.clock.Now())
	if len(events) != 1 || events[0].Outcome != usage.Broken {
		t.Fatalf("usage log: %+v", events)
	}
}

func TestRoutesThatCannotTakeTheRequestArePassedOver(t *testing.T) {
	a, b := newProvider(t, answer("from a")), newProvider(t, answer("from b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, chain(
		setModel("a", map[string]any{"tools": false, "context": 50}),
		func(cfg map[string]any) {
			cfg["providers"].(map[string]any)["b"].(map[string]any)["trains_on_data"] = true
		},
	))
	tools := `{"model":"main","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f"}}]}`
	if r := h.post(tools); r.header.Get("X-Switchboard-Route") != "b/m" {
		t.Fatalf("a has no tools: %q", r.header.Get("X-Switchboard-Route"))
	}
	if r := h.post(hello, "X-Switchboard-Private", "true"); r.header.Get("X-Switchboard-Route") != "a/m" {
		t.Fatalf("b trains on the data: %q", r.header.Get("X-Switchboard-Route"))
	}
	r := h.post(tools, "X-Switchboard-Private", "true")
	if r.status != 400 || r.payload["error"].(map[string]any)["code"] != "no_capable_route" {
		t.Fatalf("no route has tools and keeps data private: %d %s", r.status, r.body)
	}
	long := fmt.Sprintf(`{"model":"main","messages":[{"role":"user","content":%q}]}`, strings.Repeat("x", 400))
	if r := h.post(long); r.header.Get("X-Switchboard-Route") != "b/m" {
		t.Fatalf("a's context is 50 tokens: %q", r.header.Get("X-Switchboard-Route"))
	}
}

func TestARouteCanBeAskedForByName(t *testing.T) {
	a, b := newProvider(t, answer("from a")), newProvider(t, answer("from b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, nil)
	if r := h.post(`{"model":"b/m","messages":[{"role":"user","content":"hi"}]}`); r.header.Get("X-Switchboard-Route") != "b/m" {
		t.Fatalf("got %q", r.header.Get("X-Switchboard-Route"))
	}
	r := h.post(`{"model":"c/m","messages":[{"role":"user","content":"hi"}]}`)
	if r.status != 404 || r.payload["error"].(map[string]any)["code"] != "model_not_found" {
		t.Fatalf("got %d %s", r.status, r.body)
	}
}

func TestWhenEveryRouteIsAtItsLimitsTheClientGetsA429(t *testing.T) {
	a := newProvider(t, status(429, "Retry-After", "20"))
	b := newProvider(t, status(429, "Retry-After", "45"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, nil)
	r := h.post(hello)
	if r.status != 429 || r.header.Get("Retry-After") != "20" {
		t.Fatalf("got %d, Retry-After %q", r.status, r.header.Get("Retry-After"))
	}
	attempts := r.payload["error"].(map[string]any)["attempts"].([]any)
	if len(attempts) != 2 {
		t.Fatalf("attempts: %v", attempts)
	}
}

func TestWhenEveryRouteFailsTheClientGetsA503WithTheAttempts(t *testing.T) {
	a, b := newProvider(t, status(500)), newProvider(t, status(502))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, nil)
	r := h.post(hello)
	if r.status != 503 {
		t.Fatalf("got %d %s", r.status, r.body)
	}
	attempts := r.payload["error"].(map[string]any)["attempts"].([]any)
	first := attempts[0].(map[string]any)
	if len(attempts) != 2 || first["route"] != "a/m" || first["outcome"] != usage.Failed || !strings.Contains(first["detail"].(string), "500") {
		t.Fatalf("attempts: %v", attempts)
	}
}

func TestKeysAreCheckedWhenClientsAreConfigured(t *testing.T) {
	a := newProvider(t, answer("from a"))
	// The SHA-256 of "sb_test".
	h := setup(t, map[string]*provider{"a": a}, []string{"a/m"}, func(cfg map[string]any) {
		cfg["clients"] = []any{map[string]any{"name": "mailroom", "key_sha256": "40ac2e4f485212b6bf369c9d24c98c84453ab279fbc2fb5b3fca92fb03d5731b"}}
	})
	if r := h.post(hello); r.status != 401 {
		t.Fatalf("no key: %d", r.status)
	}
	if r := h.post(hello, "Authorization", "Bearer sb_wrong"); r.status != 401 {
		t.Fatalf("wrong key: %d", r.status)
	}
	if r := h.post(hello, "Authorization", "Bearer sb_test"); r.status != 200 {
		t.Fatalf("right key: %d %s", r.status, r.body)
	}
	events, _ := usage.Read(h.dir, h.clock.Now().Add(-time.Hour), h.clock.Now())
	if len(events) != 1 || events[0].Client != "mailroom" {
		t.Fatalf("the usage log names the client: %+v", events)
	}
}

func TestModelsListsProfilesThenRoutes(t *testing.T) {
	a, b := newProvider(t, answer("a")), newProvider(t, answer("b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, nil)
	resp, err := http.Get(h.server.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var list struct {
		Data []struct{ ID, OwnedBy string } `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&list)
	var ids []string
	for _, m := range list.Data {
		ids = append(ids, m.ID)
	}
	if strings.Join(ids, ",") != "main,a/m,b/m" {
		t.Fatalf("got %v", ids)
	}
}

func TestMetricsCountAttemptsAndFallbacks(t *testing.T) {
	a := newProvider(t, status(500))
	b := newProvider(t, answer("from b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, nil)
	h.post(hello)
	resp, err := http.Get(h.server.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var lines []string
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	text := strings.Join(lines, "\n")
	for _, want := range []string{
		`switchboard_attempts_total{outcome="failed",route="a/m"} 1`,
		`switchboard_attempts_total{outcome="ok",route="b/m"} 1`,
		`switchboard_fallbacks_total{profile="main"} 1`,
		`switchboard_requests_total{outcome="ok",profile="main"} 1`,
		`switchboard_tokens_total{direction="in",route="b/m"} 11`,
		`switchboard_route_available{route="a/m"} 1`,
		`# TYPE switchboard_first_byte_seconds histogram`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s in\n%s", want, text)
		}
	}
}

func TestRequestsInFlightReserveTokensSoTheNextGoesElsewhereBeforeA429(t *testing.T) {
	// a holds every request until the test lets it go, so they overlap, and
	// notes if more than its limit is in flight at once, as a provider would
	// answer 429. It lets go by itself after a while, should a fourth arrive.
	var mu sync.Mutex
	inFlight, overshoot := 0, false
	arrived, release := make(chan struct{}, 4), make(chan struct{})
	slow := func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		inFlight++
		if inFlight > 3 {
			overshoot = true
		}
		mu.Unlock()
		arrived <- struct{}{}
		select {
		case <-release:
		case <-time.After(2 * time.Second):
		}
		mu.Lock()
		inFlight--
		mu.Unlock()
		answer("from a")(w, r)
	}
	a := newProvider(t, slow)
	b := newProvider(t, answer("from b"))
	// Each request is about 250 tokens: its messages and max_tokens 200.
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"},
		setModel("a", map[string]any{"tpm": 800}))
	body := `{"model":"main","max_tokens":200,"messages":[{"role":"user","content":"` + strings.Repeat("x", 150) + `"}]}`

	// Three requests, each sent once the one before has reached a.
	routes := make([]string, 4)
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			routes[i] = h.post(body).header.Get("X-Switchboard-Route")
		}(i)
		<-arrived
	}
	routes[3] = h.post(body).header.Get("X-Switchboard-Route")
	close(release)
	wg.Wait()
	if overshoot {
		t.Fatal("more than a's tokens per minute were in flight at once")
	}
	if strings.Join(routes, ",") != "a/m,a/m,a/m,b/m" {
		t.Fatalf("three fit in a's 800 tokens, the fourth goes to b: %v", routes)
	}
}
