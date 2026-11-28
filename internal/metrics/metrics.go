// Package metrics writes counters, gauges and histograms in Prometheus's text
// format. It is small on purpose: switchboard has no dependencies, and these
// three kinds are all it needs.
package metrics

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"sync"
)

// Labels are a metric's label pairs.
type Labels map[string]string

func (l Labels) key() string {
	if len(l) == 0 {
		return ""
	}
	names := make([]string, 0, len(l))
	for name := range l {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = fmt.Sprintf("%s=%q", name, escape(l[name]))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func escape(v string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`).Replace(v)
}

type family struct {
	kind    string // counter, gauge, histogram
	help    string
	buckets []float64
	values  map[string]float64
	hist    map[string]*histogram
}

type histogram struct {
	labels Labels
	counts []uint64
	sum    float64
	count  uint64
}

// Registry holds metric families. It is safe for concurrent use.
type Registry struct {
	mu       sync.Mutex
	families map[string]*family
	gauges   []func(set func(name string, labels Labels, value float64))
}

// New makes an empty registry.
func New() *Registry { return &Registry{families: map[string]*family{}} }

// Counter declares a counter.
func (r *Registry) Counter(name, help string) {
	r.declare(name, &family{kind: "counter", help: help, values: map[string]float64{}})
}

// Gauge declares a gauge, set at scrape time by a GaugeFunc.
func (r *Registry) Gauge(name, help string) {
	r.declare(name, &family{kind: "gauge", help: help, values: map[string]float64{}})
}

// Histogram declares a histogram with upper bounds in seconds.
func (r *Registry) Histogram(name, help string, buckets []float64) {
	r.declare(name, &family{kind: "histogram", help: help, buckets: buckets, hist: map[string]*histogram{}})
}

func (r *Registry) declare(name string, f *family) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.families[name] = f
}

// Add adds to a counter.
func (r *Registry) Add(name string, labels Labels, v float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if f := r.families[name]; f != nil && f.kind == "counter" {
		f.values[labels.key()] += v
	}
}

// Observe records a value in a histogram.
func (r *Registry) Observe(name string, labels Labels, v float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f := r.families[name]
	if f == nil || f.kind != "histogram" {
		return
	}
	key := labels.key()
	h := f.hist[key]
	if h == nil {
		h = &histogram{labels: labels, counts: make([]uint64, len(f.buckets))}
		f.hist[key] = h
	}
	for i, bound := range f.buckets {
		if v <= bound {
			h.counts[i]++
		}
	}
	h.sum += v
	h.count++
}

// GaugeFunc runs at every scrape and sets gauges from current state.
func (r *Registry) GaugeFunc(fn func(set func(name string, labels Labels, value float64))) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gauges = append(r.gauges, fn)
}

// WriteTo writes every family in the text format, sorted by name.
func (r *Registry) WriteTo(w io.Writer) (int64, error) {
	r.mu.Lock()
	for _, f := range r.families {
		if f.kind == "gauge" {
			f.values = map[string]float64{}
		}
	}
	gauges := r.gauges
	r.mu.Unlock()
	for _, fn := range gauges {
		fn(func(name string, labels Labels, value float64) {
			r.mu.Lock()
			defer r.mu.Unlock()
			if f := r.families[name]; f != nil && f.kind == "gauge" {
				f.values[labels.key()] = value
			}
		})
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	names := make([]string, 0, len(r.families))
	for name := range r.families {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		f := r.families[name]
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, f.help, name, f.kind)
		if f.kind == "histogram" {
			keys := make([]string, 0, len(f.hist))
			for key := range f.hist {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				h := f.hist[key]
				for i, bound := range f.buckets {
					fmt.Fprintf(&b, "%s_bucket%s %d\n", name, with(h.labels, "le", number(bound)), h.counts[i])
				}
				fmt.Fprintf(&b, "%s_bucket%s %d\n", name, with(h.labels, "le", "+Inf"), h.count)
				fmt.Fprintf(&b, "%s_sum%s %s\n", name, key, number(h.sum))
				fmt.Fprintf(&b, "%s_count%s %d\n", name, key, h.count)
			}
			continue
		}
		keys := make([]string, 0, len(f.values))
		for key := range f.values {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Fprintf(&b, "%s%s %s\n", name, key, number(f.values[key]))
		}
	}
	n, err := io.WriteString(w, b.String())
	return int64(n), err
}

func with(l Labels, name, value string) string {
	out := Labels{name: value}
	for k, v := range l {
		out[k] = v
	}
	return out.key()
}

func number(v float64) string {
	if math.IsInf(v, 1) {
		return "+Inf"
	}
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return fmt.Sprintf("%d", int64(v))
	}
	return fmt.Sprintf("%g", v)
}
