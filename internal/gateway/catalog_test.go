package gateway

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func (p *provider) setCatalog(status int, models ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.catalogStatus, p.catalog = status, models
}

func (h *harness) metricsText() string {
	h.t.Helper()
	resp, err := http.Get(h.server.URL + "/metrics")
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return string(data)
}

func (h *harness) wantMetrics(lines ...string) {
	h.t.Helper()
	text := h.metricsText()
	for _, want := range lines {
		if !strings.Contains(text, want+"\n") {
			h.t.Errorf("missing %s", want)
		}
	}
}

func TestAModelThatLeavesItsProvidersListLeavesTheRoutes(t *testing.T) {
	a, b := newProvider(t, answer("from a")), newProvider(t, answer("from b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, nil)

	a.setCatalog(0, "another-model")
	h.gw.SyncCatalog(context.Background())
	h.gw.SyncCatalog(context.Background()) // the same list again changes nothing
	if r := h.post(hello); r.header.Get("X-Switchboard-Route") != "b/m" || a.Calls() != 0 {
		t.Fatalf("a's model is gone: %q, a calls %d", r.header.Get("X-Switchboard-Route"), a.Calls())
	}
	r := h.post(`{"model":"a/m","messages":[{"role":"user","content":"hi"}]}`)
	attempt := r.payload["error"].(map[string]any)["attempts"].([]any)[0].(map[string]any)
	if r.status != 503 || attempt["detail"] != "not_listed" {
		t.Fatalf("asked by name: %d %s", r.status, r.body)
	}
	if !strings.Contains(h.logs.String(), `"msg":"route not in its provider's list of models; out of the routes","route":"a/m"`) {
		t.Fatalf("log:\n%s", h.logs.String())
	}
	h.wantMetrics(
		`switchboard_route_listed{route="a/m"} 0`,
		`switchboard_route_listed{route="b/m"} 1`,
		`switchboard_route_available{route="a/m"} 0`,
		`switchboard_catalog_changes_total{listed="false",route="a/m"} 1`,
		`switchboard_catalog_checks_total{outcome="ok",provider="a"} 2`,
		`switchboard_skips_total{reason="not_listed",route="a/m"} 2`,
	)
	if strings.Count(h.logs.String(), "out of the routes") != 1 || strings.Contains(h.metricsText(), `listed="true"`) {
		t.Fatalf("one change, logged and counted once:\n%s", h.logs.String())
	}

	// A list that cannot be read changes nothing.
	a.setCatalog(500)
	h.gw.SyncCatalog(context.Background())
	if r := h.post(hello); r.header.Get("X-Switchboard-Route") != "b/m" {
		t.Fatalf("still out: %q", r.header.Get("X-Switchboard-Route"))
	}
	h.wantMetrics(`switchboard_catalog_checks_total{outcome="error",provider="a"} 1`)

	// Listed again, it is back.
	a.setCatalog(0, "m", "another-model")
	h.gw.SyncCatalog(context.Background())
	if r := h.post(hello); r.header.Get("X-Switchboard-Route") != "a/m" {
		t.Fatalf("a is listed again: %q", r.header.Get("X-Switchboard-Route"))
	}
	if !strings.Contains(h.logs.String(), `"msg":"route listed again; back in the routes","route":"a/m"`) {
		t.Fatalf("log:\n%s", h.logs.String())
	}
	h.wantMetrics(`switchboard_catalog_changes_total{listed="true",route="a/m"} 1`)
}

func TestAnEmptyListOfModelsIsNotTrusted(t *testing.T) {
	a, b := newProvider(t, answer("from a")), newProvider(t, answer("from b"))
	h := setup(t, map[string]*provider{"a": a, "b": b}, []string{"a/m", "b/m"}, nil)
	a.setCatalog(0)
	h.gw.SyncCatalog(context.Background())
	if r := h.post(hello); r.header.Get("X-Switchboard-Route") != "a/m" {
		t.Fatalf("got %q", r.header.Get("X-Switchboard-Route"))
	}
	if !strings.Contains(h.logs.String(), "listed no models") {
		t.Fatalf("log:\n%s", h.logs.String())
	}
}
