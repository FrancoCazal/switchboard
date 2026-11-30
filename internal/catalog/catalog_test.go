package catalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/FrancoCazal/switchboard/internal/config"
)

func TestFetch(t *testing.T) {
	var body string
	var status int
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("%s %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer s.Close()
	p := &config.Provider{BaseURL: s.URL + "/v1", APIKey: "k"}

	// Gemini's OpenAI endpoint puts models/ before each name.
	body, status = `{"data":[{"id":"models/gemini-3.8-flash"},{"id":"openai/gpt-oss-120b"}]}`, 200
	have, err := Fetch(context.Background(), s.Client(), p)
	if err != nil || !have["gemini-3.8-flash"] || !have["openai/gpt-oss-120b"] || len(have) != 2 {
		t.Fatalf("got %v %v", have, err)
	}

	for _, c := range []struct {
		body   string
		status int
	}{
		{`{"data":[]}`, 200},
		{`not json`, 200},
		{`{"data":[{"id":"m"}]}`, 401},
	} {
		body, status = c.body, c.status
		if have, err := Fetch(context.Background(), s.Client(), p); err == nil {
			t.Errorf("%d %s: got %v and no error", c.status, c.body, have)
		}
	}
}
