// Package catalog asks a provider which models it serves now, with
// GET /models, so that a model that left its provider's list can leave the
// routes before it fails a request.
package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/FrancoCazal/switchboard/internal/config"
)

// Fetch returns the IDs of the models a provider lists. An empty list is an
// error: a provider with no models is more likely broken than empty, and
// taking every route out on its word would be worse than waiting.
func Fetch(ctx context.Context, client *http.Client, p *config.Provider) (map[string]bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.BaseURL+"/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+p.APIKey)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET /models answered %d", resp.StatusCode)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&list); err != nil {
		return nil, fmt.Errorf("reading GET /models: %w", err)
	}
	if len(list.Data) == 0 {
		return nil, errors.New("GET /models listed no models")
	}
	have := map[string]bool{}
	for _, m := range list.Data {
		// Gemini's OpenAI endpoint lists its models as models/<name>.
		have[strings.TrimPrefix(m.ID, "models/")] = true
	}
	return have, nil
}
