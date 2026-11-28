package metrics

import (
	"strings"
	"testing"
)

func TestTheTextFormat(t *testing.T) {
	r := New()
	r.Counter("x_total", "Things.")
	r.Histogram("x_seconds", "Time.", []float64{0.5, 1})
	r.Gauge("x_up", "Up.")
	r.Add("x_total", Labels{"route": "nvidia/mistralai/m", "outcome": "ok"}, 2)
	r.Observe("x_seconds", Labels{"route": "a/m"}, 0.7)
	r.GaugeFunc(func(set func(string, Labels, float64)) { set("x_up", Labels{"route": "a/m"}, 1) })

	var b strings.Builder
	_, _ = r.WriteTo(&b)
	out := b.String()
	for _, want := range []string{
		"# TYPE x_total counter",
		`x_total{outcome="ok",route="nvidia/mistralai/m"} 2`,
		`x_seconds_bucket{le="0.5",route="a/m"} 0`,
		`x_seconds_bucket{le="1",route="a/m"} 1`,
		`x_seconds_bucket{le="+Inf",route="a/m"} 1`,
		`x_seconds_sum{route="a/m"} 0.7`,
		`x_seconds_count{route="a/m"} 1`,
		`x_up{route="a/m"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
}
