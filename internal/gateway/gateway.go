// Package gateway serves an OpenAI-compatible chat completions endpoint and
// sends each request to the first route that can take it: one whose model can
// do what the request asks, whose provider may see the data, and whose limits
// and health allow a request now. A route that fails before its first byte
// hands the request to the next one; once an answer has started, it is that
// route's to finish.
package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/FrancoCazal/switchboard/internal/catalog"
	"github.com/FrancoCazal/switchboard/internal/config"
	"github.com/FrancoCazal/switchboard/internal/limits"
	"github.com/FrancoCazal/switchboard/internal/metrics"
	"github.com/FrancoCazal/switchboard/internal/usage"
)

const maxBody = 10 << 20 // a request larger than this is refused
const maxAnswer = 32 << 20

// Server is the gateway.
type Server struct {
	cfg     *config.Config
	limits  *limits.Tracker
	log     *usage.Log
	metrics *metrics.Registry
	client  *http.Client
	now     func() time.Time
	logger  *slog.Logger
	clients map[string]string // key SHA-256 → client name
}

// Options replace parts of the server in tests.
type Options struct {
	Now        func() time.Time
	HTTPClient *http.Client
	Logger     *slog.Logger
}

// NewTracker registers every configured route with its limits.
func NewTracker(cfg *config.Config, now func() time.Time) *limits.Tracker {
	t := limits.New(now, limits.Breaker{Failures: cfg.BreakerFailures, Cooldown: cfg.BreakerCooldown()})
	for _, route := range cfg.Routes() {
		m := cfg.ModelOf(route)
		t.Register(route.String(), limits.Limits{RPM: m.RPM, RPD: m.RPD, TPM: m.TPM, TPD: m.TPD}, cfg.Providers[route.Provider].Location)
	}
	return t
}

// Rehydrate counts the attempts of the last two days that reached a provider,
// so that a restart does not hand out the same quota again. Two days cover a
// provider whose day starts in another time zone.
func Rehydrate(t *limits.Tracker, dir string, now time.Time) (int, error) {
	events, err := usage.Read(dir, now.Add(-48*time.Hour), now)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range events {
		if e.Reached() {
			t.Seed(e.Route, e.At, e.TokensIn+e.TokensOut)
			n++
		}
	}
	return n, nil
}

// New makes a server.
func New(cfg *config.Config, tracker *limits.Tracker, log *usage.Log, opts Options) *Server {
	s := &Server{
		cfg: cfg, limits: tracker, log: log,
		metrics: metrics.New(),
		client:  opts.HTTPClient,
		now:     opts.Now,
		logger:  opts.Logger,
		clients: map[string]string{},
	}
	if s.client == nil {
		s.client = &http.Client{Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 0, // the first-byte watchdog decides
		}}
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.logger == nil {
		s.logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	for _, c := range cfg.Clients {
		s.clients[c.KeySHA256] = c.Name
	}
	s.declareMetrics()
	return s
}

func (s *Server) declareMetrics() {
	m := s.metrics
	m.Counter("switchboard_requests_total", "Requests by profile and how they ended.")
	m.Counter("switchboard_attempts_total", "Attempts by route and outcome.")
	m.Counter("switchboard_skips_total", "Routes passed over before an attempt, by reason.")
	m.Counter("switchboard_fallbacks_total", "Requests answered by a route other than their first candidate.")
	m.Counter("switchboard_tokens_total", "Tokens by route and direction, as providers report them.")
	m.Histogram("switchboard_first_byte_seconds", "Time to a route's first byte, for answered attempts.",
		[]float64{0.25, 0.5, 1, 2, 5, 10, 20, 30, 60})
	m.Counter("switchboard_catalog_checks_total", "Reads of a provider's list of models, by outcome.")
	m.Counter("switchboard_catalog_changes_total", "Routes that left or came back to their provider's list of models.")
	m.Gauge("switchboard_route_listed", "1 when a route's model was in its provider's list at the last read.")
	m.Gauge("switchboard_route_available", "1 when a route can take a request now.")
	m.Gauge("switchboard_route_requests_today", "Requests a route has taken in its provider's day.")
	m.Gauge("switchboard_route_requests_per_day", "A route's daily request limit, when one is set.")
	m.Gauge("switchboard_route_limit", "A route's limits in use: configured, or learned from its provider's headers.")
	m.GaugeFunc(func(set func(string, metrics.Labels, float64)) {
		for _, st := range s.limits.Snapshot() {
			l := metrics.Labels{"route": st.Route}
			available := 1.0
			if st.Refusal != nil {
				available = 0
			}
			set("switchboard_route_available", l, available)
			listed := 1.0
			if !st.Listed {
				listed = 0
			}
			set("switchboard_route_listed", l, listed)
			set("switchboard_route_requests_today", l, float64(st.DayReq))
			if st.Limits.RPD > 0 {
				set("switchboard_route_requests_per_day", l, float64(st.Limits.RPD))
			}
			for _, lim := range []struct {
				name  string
				value int
			}{{"rpm", st.Limits.RPM}, {"rpd", st.Limits.RPD}, {"tpm", st.Limits.TPM}, {"tpd", st.Limits.TPD}} {
				if lim.value > 0 {
					set("switchboard_route_limit", metrics.Labels{"route": st.Route, "limit": lim.name}, float64(lim.value))
				}
			}
		}
	})
}

// SyncCatalog asks every provider with a key for its models, once. A route
// whose model is not listed takes no requests until it is listed again, and
// each change is logged and counted. A provider that cannot be asked keeps its
// routes as they were.
func (s *Server) SyncCatalog(ctx context.Context) {
	names := make([]string, 0, len(s.cfg.Providers))
	for name := range s.cfg.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		p := s.cfg.Providers[name]
		if p.APIKey == "" {
			continue
		}
		asking, cancel := context.WithTimeout(ctx, 20*time.Second)
		have, err := catalog.Fetch(asking, s.client, p)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.metrics.Add("switchboard_catalog_checks_total", metrics.Labels{"provider": name, "outcome": "error"}, 1)
			s.logger.Warn("catalog not read; routes left as they were", "provider", name, "error", err.Error())
			continue
		}
		s.metrics.Add("switchboard_catalog_checks_total", metrics.Labels{"provider": name, "outcome": "ok"}, 1)
		models := make([]string, 0, len(p.Models))
		for model := range p.Models {
			models = append(models, model)
		}
		sort.Strings(models)
		for _, model := range models {
			route := name + "/" + model
			listed := have[model]
			if !s.limits.SetListed(route, listed) {
				continue
			}
			s.metrics.Add("switchboard_catalog_changes_total", metrics.Labels{"route": route, "listed": strconv.FormatBool(listed)}, 1)
			if listed {
				s.logger.Info("route listed again; back in the routes", "route", route)
			} else {
				s.logger.Warn("route not in its provider's list of models; out of the routes", "route", route)
			}
		}
	}
}

// WatchCatalog syncs the catalog at once and then every interval, until ctx
// ends.
func (s *Server) WatchCatalog(ctx context.Context, every time.Duration) {
	s.SyncCatalog(ctx)
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.SyncCatalog(ctx)
		}
	}
}

// Handler routes the gateway's endpoints.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /metrics", s.authed(func(w http.ResponseWriter, _ *http.Request, _ string) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = s.metrics.WriteTo(w)
	}))
	mux.HandleFunc("GET /v1/models", s.authed(s.models))
	mux.HandleFunc("POST /v1/chat/completions", s.authed(s.chat))
	return mux
}

// authed checks the bearer key. With no clients configured, switchboard only
// listens on a loopback address (config refuses otherwise) and lets local
// callers in.
func (s *Server) authed(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if len(s.clients) == 0 {
			next(w, r, "local")
			return
		}
		key, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		sum := sha256.Sum256([]byte(strings.TrimSpace(key)))
		name, ok := s.clients[hex.EncodeToString(sum[:])]
		if !found || !ok {
			writeError(w, http.StatusUnauthorized, "invalid_api_key", "A valid switchboard key is required: Authorization: Bearer sb_...", nil)
			return
		}
		next(w, r, name)
	}
}

type modelEntry struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	OwnedBy string `json:"owned_by"`
}

// models lists the profiles first, then every route, as OpenAI's list does.
func (s *Server) models(w http.ResponseWriter, _ *http.Request, _ string) {
	var data []modelEntry
	profiles := make([]string, 0, len(s.cfg.Profiles))
	for name := range s.cfg.Profiles {
		profiles = append(profiles, name)
	}
	sort.Strings(profiles)
	for _, name := range profiles {
		data = append(data, modelEntry{ID: name, Object: "model", OwnedBy: "switchboard"})
	}
	for _, route := range s.cfg.Routes() {
		data = append(data, modelEntry{ID: route.String(), Object: "model", OwnedBy: route.Provider})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// step is what happened at one route, for the error a client gets when no
// route answered.
type step struct {
	Route   string `json:"route"`
	Outcome string `json:"outcome"`
	Detail  string `json:"detail,omitempty"`

	retryAt time.Time
	quota   bool // the provider's limits, not a failure
	unfit   bool // the model cannot take this request at all
}

type plan struct {
	profile string
	routes  []config.Route
	private bool
}

func (s *Server) resolve(model string, private bool) (*plan, bool) {
	if model == "" || model == "auto" {
		model = s.cfg.DefaultProfile
	}
	if p, ok := s.cfg.Profiles[model]; ok {
		return &plan{profile: model, routes: p.Routes, private: p.Private || private}, true
	}
	if route, ok := s.cfg.ParseRoute(model); ok {
		return &plan{routes: []config.Route{route}, private: private}, true
	}
	return nil, false
}

// unfit says why a route's model cannot take a request, or "".
func (s *Server) unfit(route config.Route, req *request, private bool) string {
	m := s.cfg.ModelOf(route)
	switch {
	case private && s.cfg.Providers[route.Provider].TrainsOnData:
		return "trains_on_data"
	case req.needsTools && !m.Tools:
		return "no_tools"
	case req.schema != nil && req.stream && !m.JSONSchema:
		// A stream reaches the client as it comes, so its JSON cannot be
		// checked first: only a model that holds to the schema itself can
		// take it.
		return "no_json_schema"
	case req.needsVision && !m.Vision:
		return "no_vision"
	case m.Context > 0 && req.tokens > m.Context:
		return "context_too_small"
	}
	return ""
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request, client string) {
	started := s.now()
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "The request is larger than 10 MB.", nil)
		return
	}
	req, err := parseRequest(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error(), nil)
		return
	}
	private := r.Header.Get("X-Switchboard-Private") == "true" || r.Header.Get("X-Switchboard-Private") == "1"
	p, ok := s.resolve(req.model, private)
	if !ok {
		writeError(w, http.StatusNotFound, "model_not_found",
			fmt.Sprintf("%q is neither a profile nor a configured provider/model. GET /v1/models lists both.", req.model), nil)
		return
	}
	profileLabel := p.profile
	if profileLabel == "" {
		profileLabel = "(route)"
	}

	var steps []step
	attempt := 0
	fit := 0
	for i, route := range p.routes {
		name := route.String()
		if reason := s.unfit(route, req, p.private); reason != "" {
			steps = append(steps, step{Route: name, Outcome: "skipped", Detail: reason, unfit: true})
			s.metrics.Add("switchboard_skips_total", metrics.Labels{"route": name, "reason": reason}, 1)
			continue
		}
		fit++
		// A model without structured outputs gets the schema in its instructions.
		adapt := req.schema != nil && !s.cfg.ModelOf(route).JSONSchema
		ticket, refusal := s.limits.Take(name, req.estimate(adapt))
		if refusal != nil {
			steps = append(steps, step{Route: name, Outcome: "skipped", Detail: refusal.Reason, retryAt: refusal.RetryAt, quota: refusal.Quota()})
			s.metrics.Add("switchboard_skips_total", metrics.Labels{"route": name, "reason": refusal.Reason}, 1)
			continue
		}
		attempt++
		res := s.try(w, r, route, req, attempt, adapt)
		switch {
		case res.in+res.out > 0:
			s.limits.Settle(ticket, res.in+res.out)
		case res.firstByte > 0 && res.outcome != usage.ClientError:
			// The provider answered without a count: the estimate stays.
		default:
			// Refused, failed or never answered: nothing to count.
			s.limits.Settle(ticket, 0)
		}
		s.learn(name, res.observed)
		s.record(usage.Event{
			At: res.at, Client: client, Profile: p.profile, Route: name, Attempt: attempt,
			Outcome: res.outcome, Status: res.status, TokensIn: res.in, TokensOut: res.out,
			LatencyMS: res.latency.Milliseconds(), Stream: req.stream,
		})
		if res.outcome == usage.OK && res.firstByte > 0 {
			s.metrics.Observe("switchboard_first_byte_seconds", metrics.Labels{"route": name}, res.firstByte.Seconds())
		}
		if res.done {
			outcome := res.outcome
			if outcome == usage.OK && i > 0 {
				s.metrics.Add("switchboard_fallbacks_total", metrics.Labels{"profile": profileLabel}, 1)
			}
			s.metrics.Add("switchboard_requests_total", metrics.Labels{"profile": profileLabel, "outcome": outcome}, 1)
			s.logger.Info("request", "client", client, "profile", p.profile, "route", name, "attempts", attempt,
				"outcome", outcome, "status", res.status, "ms", s.now().Sub(started).Milliseconds())
			return
		}
		if res.outcome == usage.Canceled {
			s.metrics.Add("switchboard_requests_total", metrics.Labels{"profile": profileLabel, "outcome": "canceled"}, 1)
			return
		}
		steps = append(steps, step{Route: name, Outcome: res.outcome, Detail: res.detail, retryAt: res.retryAt, quota: res.outcome == usage.RateLimited})
	}

	// No route answered.
	if fit == 0 {
		s.metrics.Add("switchboard_requests_total", metrics.Labels{"profile": profileLabel, "outcome": "no_route"}, 1)
		writeError(w, http.StatusBadRequest, "no_capable_route",
			"No route in "+describe(p)+" can take this request: "+needs(req, p.private)+".", steps)
		return
	}
	// 429 when only the providers' limits stood in the way, with the earliest
	// time one frees up; 503 when something failed.
	allQuota := true
	var earliest time.Time
	for _, st := range steps {
		if st.unfit {
			continue
		}
		if !st.quota {
			allQuota = false
		}
		if !st.retryAt.IsZero() && (earliest.IsZero() || st.retryAt.Before(earliest)) {
			earliest = st.retryAt
		}
	}
	if allQuota {
		if !earliest.IsZero() {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(earliest.Sub(s.now()).Seconds()))))
		}
		s.metrics.Add("switchboard_requests_total", metrics.Labels{"profile": profileLabel, "outcome": "rate_limited"}, 1)
		writeError(w, http.StatusTooManyRequests, "quota_exhausted",
			"Every route in "+describe(p)+" is at its limits for now.", steps)
		return
	}
	s.metrics.Add("switchboard_requests_total", metrics.Labels{"profile": profileLabel, "outcome": "unavailable"}, 1)
	writeError(w, http.StatusServiceUnavailable, "no_route_answered",
		"No route in "+describe(p)+" answered. The attempts say why.", steps)
}

// Complete answers one chat completion as POST /v1/chat/completions would, for
// a caller in the same process, such as `switchboard eval`: the same routing,
// limits, checks and usage log, under the client name given, with no key and
// no port.
func (s *Server) Complete(ctx context.Context, client string, body []byte, header http.Header) (int, http.Header, []byte) {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return http.StatusInternalServerError, nil, []byte(err.Error())
	}
	for k, v := range header {
		r.Header[k] = v
	}
	w := &recorder{header: http.Header{}, status: http.StatusOK}
	s.chat(w, r, client)
	return w.status, w.header, w.body.Bytes()
}

// recorder keeps an answer in memory, for Complete.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
	wrote  bool
}

func (w *recorder) Header() http.Header { return w.header }
func (w *recorder) WriteHeader(status int) {
	if !w.wrote {
		w.status, w.wrote = status, true
	}
}
func (w *recorder) Write(p []byte) (int, error) {
	w.wrote = true
	return w.body.Write(p)
}

func describe(p *plan) string {
	if p.profile != "" {
		return "profile " + strconv.Quote(p.profile)
	}
	return strconv.Quote(p.routes[0].String())
}

func needs(req *request, private bool) string {
	var parts []string
	if req.needsTools {
		parts = append(parts, "tools")
	}
	if req.schema != nil && req.stream {
		parts = append(parts, "structured outputs, to stream an answer with a JSON schema")
	}
	if req.needsVision {
		parts = append(parts, "images")
	}
	if private {
		parts = append(parts, "a provider that does not train on the data")
	}
	parts = append(parts, fmt.Sprintf("about %d tokens of context", req.tokens))
	return "it needs " + strings.Join(parts, ", ")
}

func (s *Server) record(e usage.Event) {
	s.metrics.Add("switchboard_attempts_total", metrics.Labels{"route": e.Route, "outcome": e.Outcome}, 1)
	if e.TokensIn > 0 {
		s.metrics.Add("switchboard_tokens_total", metrics.Labels{"route": e.Route, "direction": "in"}, float64(e.TokensIn))
	}
	if e.TokensOut > 0 {
		s.metrics.Add("switchboard_tokens_total", metrics.Labels{"route": e.Route, "direction": "out"}, float64(e.TokensOut))
	}
	if s.log != nil {
		if err := s.log.Write(e); err != nil {
			s.logger.Error("usage log", "error", err)
		}
	}
}

type result struct {
	done      bool // the client got an answer (or a client error) from this route
	outcome   string
	status    int
	detail    string
	retryAt   time.Time
	in, out   int
	at        time.Time
	latency   time.Duration
	firstByte time.Duration
	observed  []limits.Observation // what the provider's rate-limit headers said
}

// observe reads the rate-limit headers a provider is configured to send.
func observe(names map[string]config.LimitHeader, h http.Header) []limits.Observation {
	var out []limits.Observation
	for limit, n := range names {
		o := limits.Observation{Name: limit}
		if v, ok := headerInt(h, n.Limit); ok && v > 0 {
			o.Limit = v
		}
		if v, ok := headerInt(h, n.Remaining); ok {
			o.Remaining, o.HasRemaining = v, true
		}
		if o.Limit > 0 || o.HasRemaining {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func headerInt(h http.Header, name string) (int, bool) {
	if name == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(h.Get(name)), 64)
	if err != nil || v < 0 || v > math.MaxInt32 {
		return 0, false
	}
	return int(v), true
}

// learn corrects a route's limits from its provider's headers, after the
// attempt's tokens are settled, and logs a figure that changed.
func (s *Server) learn(route string, observed []limits.Observation) {
	if len(observed) == 0 {
		return
	}
	for _, c := range s.limits.Learn(route, observed) {
		s.logger.Info("limit learned from the provider's headers", "route", route, "limit", c.Name, "was", c.From, "now", c.To)
	}
}

// try sends the request to one route. Until the first byte of an answer, any
// failure leaves the client untouched so the next route can answer instead.
// With adapt, a request for a JSON schema goes as plain JSON mode with the
// schema in the instructions.
func (s *Server) try(w http.ResponseWriter, r *http.Request, route config.Route, req *request, attempt int, adapt bool) result {
	name := route.String()
	provider := s.cfg.Providers[route.Provider]
	res := result{at: s.now()}
	start := time.Now()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	watchdog := time.AfterFunc(s.cfg.FirstByteTimeout(), cancel)
	defer watchdog.Stop()

	upstream, err := http.NewRequestWithContext(ctx, http.MethodPost, provider.BaseURL+"/chat/completions",
		bytes.NewReader(req.bodyFor(route.Model, provider.StreamUsage, adapt)))
	if err != nil {
		res.outcome, res.detail = usage.Failed, err.Error()
		s.limits.Failure(name)
		return res
	}
	upstream.Header.Set("Content-Type", "application/json")
	upstream.Header.Set("Authorization", "Bearer "+provider.APIKey)
	if req.stream {
		upstream.Header.Set("Accept", "text/event-stream")
	}

	resp, err := s.client.Do(upstream)
	if err != nil {
		res.latency = time.Since(start)
		return s.lost(res, r, name, err)
	}
	defer resp.Body.Close()
	res.status = resp.StatusCode
	res.observed = observe(provider.LimitHeaders, resp.Header)

	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		res.latency = time.Since(start)
		until := retryAfter(resp.Header.Get("Retry-After"), s.now(), s.cfg.RateLimitCooldown())
		s.limits.Pause(name, until)
		res.outcome, res.retryAt, res.detail = usage.RateLimited, until, "429 from the provider"
		return res
	case resp.StatusCode >= 500, resp.StatusCode == http.StatusUnauthorized,
		resp.StatusCode == http.StatusForbidden, resp.StatusCode == http.StatusNotFound:
		// A server error, a key the provider refuses, or a model it no longer
		// has: another route can still answer.
		res.latency = time.Since(start)
		s.limits.Failure(name)
		res.outcome, res.detail = usage.Failed, fmt.Sprintf("%d from the provider: %s", resp.StatusCode, snippet(resp.Body))
		return res
	case resp.StatusCode >= 400:
		// The request itself is wrong; another route would refuse it too.
		watchdog.Stop()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
		res.latency, res.firstByte = time.Since(start), time.Since(start)
		s.headers(w, name, attempt, resp.Header.Get("Content-Type"))
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(data)
		res.done, res.outcome = true, usage.ClientError
		return res
	}

	if !req.stream {
		watchdog.Reset(s.cfg.RequestTimeout())
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
		res.latency = time.Since(start)
		if err != nil {
			return s.lost(res, r, name, err)
		}
		res.firstByte = res.latency
		res.in, res.out, _ = usageOf(data)
		s.limits.Success(name)
		if req.schema != nil {
			// The answer is whole and the client has nothing yet: one that
			// does not fit the schema hands over like a failure, but the
			// route answered, so its breaker does not count it.
			checked, problem := req.checkAnswer(data)
			if problem != "" {
				res.outcome, res.detail = usage.Invalid, problem
				return res
			}
			data = checked
			how := "provider"
			if adapt {
				how = "instructions"
			}
			w.Header().Set("X-Switchboard-Schema", how)
		}
		s.headers(w, name, attempt, resp.Header.Get("Content-Type"))
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(data)
		res.done, res.outcome = true, usage.OK
		return res
	}

	// A stream: wait for its first line before answering the client, so a
	// provider that sends headers and then nothing still hands over.
	reader := bufio.NewReaderSize(resp.Body, 64*1024)
	first, err := reader.ReadBytes('\n')
	if err != nil && len(first) == 0 {
		res.latency = time.Since(start)
		return s.lost(res, r, name, err)
	}
	res.firstByte = time.Since(start)
	watchdog.Reset(s.cfg.FirstByteTimeout())
	s.headers(w, name, attempt, "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	res.done = true
	line := first
	for {
		if len(line) > 0 {
			if in, out, ok := usageInSSE(line); ok {
				res.in, res.out = in, out
			}
			if _, werr := w.Write(line); werr != nil {
				res.outcome, res.detail = usage.Canceled, "the client went away"
				break
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err == io.EOF {
			res.outcome = usage.OK
			break
		}
		if err != nil {
			// Past the first byte there is no handing over: the client has
			// part of an answer. The stream ends here, and the route is marked.
			if r.Context().Err() != nil {
				res.outcome, res.detail = usage.Canceled, "the client went away"
			} else {
				res.outcome, res.detail = usage.Broken, err.Error()
			}
			break
		}
		watchdog.Reset(s.cfg.FirstByteTimeout())
		line, err = reader.ReadBytes('\n')
	}
	res.latency = time.Since(start)
	switch res.outcome {
	case usage.OK:
		s.limits.Success(name)
	case usage.Broken:
		s.limits.Failure(name)
	}
	return res
}

// lost handles an attempt that got no answer: the client left, the watchdog
// fired, or the connection failed.
func (s *Server) lost(res result, r *http.Request, name string, err error) result {
	if r.Context().Err() != nil {
		res.outcome, res.detail = usage.Canceled, "the client went away"
		return res
	}
	s.limits.Failure(name)
	res.outcome = usage.Timeout
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		res.detail = "no answer in time"
	} else {
		res.detail = err.Error()
	}
	return res
}

func (s *Server) headers(w http.ResponseWriter, route string, attempt int, contentType string) {
	if contentType == "" {
		contentType = "application/json"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Switchboard-Route", route)
	w.Header().Set("X-Switchboard-Attempts", strconv.Itoa(attempt))
}

// retryAfter reads Retry-After as seconds or as an HTTP date, within a day.
func retryAfter(value string, now time.Time, fallback time.Duration) time.Time {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.Atoi(value); err == nil && seconds >= 0 {
		return now.Add(min(time.Duration(seconds)*time.Second, 24*time.Hour))
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return minTime(at, now.Add(24*time.Hour))
	}
	return now.Add(fallback)
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func snippet(r io.Reader) string {
	data, _ := io.ReadAll(io.LimitReader(r, 300))
	return strings.TrimSpace(string(bytes.ToValidUTF8(data, nil)))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError answers in OpenAI's error shape, with the attempts when there were any.
func writeError(w http.ResponseWriter, status int, code, message string, steps []step) {
	body := map[string]any{"message": message, "type": "switchboard", "code": code}
	if len(steps) > 0 {
		body["attempts"] = steps
	}
	writeJSON(w, status, map[string]any{"error": body})
}
