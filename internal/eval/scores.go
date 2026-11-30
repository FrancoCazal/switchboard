package eval

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"

	"github.com/FrancoCazal/switchboard/internal/config"
)

// Scores are the results of evaluations, by task and then by route.
type Scores struct {
	Tasks map[string]map[string]Result `json:"tasks"`
}

// LoadScores reads a scores file. A file that does not exist is no scores.
func LoadScores(path string) (*Scores, error) {
	s := &Scores{Tasks: map[string]map[string]Result{}}
	if path == "" {
		return s, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if s.Tasks == nil {
		s.Tasks = map[string]map[string]Result{}
	}
	return s, nil
}

// Score is a route's score for a task, if it has one.
func (s *Scores) Score(task, route string) (float64, bool) {
	r, ok := s.Tasks[task][route]
	return r.Score, ok
}

// Put records a route's result for a task, in place of the one before.
func (s *Scores) Put(task, route string, r Result) {
	if s.Tasks[task] == nil {
		s.Tasks[task] = map[string]Result{}
	}
	r.Score = math.Round(r.Score*10000) / 10000
	r.Seconds = math.Round(r.Seconds*10) / 10
	s.Tasks[task][route] = r
}

// Save writes the scores, replacing the file in one step.
func (s *Scores) Save(path string) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Order sorts routes by their score for a task, best first. Routes with the
// same score keep their configured order, and routes without a score follow
// the scored ones, in their configured order.
func (s *Scores) Order(task string, routes []config.Route) []config.Route {
	out := append([]config.Route(nil), routes...)
	sort.SliceStable(out, func(i, j int) bool {
		a, aok := s.Score(task, out[i].String())
		b, bok := s.Score(task, out[j].String())
		if aok != bok {
			return aok
		}
		return aok && a > b
	})
	return out
}

// Apply orders every profile that names a task by the scores for that task.
// It returns the profiles it reordered.
func (s *Scores) Apply(cfg *config.Config) []string {
	var changed []string
	for name, p := range cfg.Profiles {
		if p.Task == "" {
			continue
		}
		ordered := s.Order(p.Task, p.Routes)
		for i := range ordered {
			if ordered[i] != p.Routes[i] {
				changed = append(changed, name)
				break
			}
		}
		p.Routes = ordered
	}
	sort.Strings(changed)
	return changed
}
