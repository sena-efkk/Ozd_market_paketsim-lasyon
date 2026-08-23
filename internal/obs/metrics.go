package obs

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// The Prometheus exposition format is written out directly here rather than
// pulling in a client library. The format is a handful of lines of text, and this
// project has no third-party dependencies at all -- a property worth keeping for
// something an intern has to hand over and someone else has to build.
//
// Format reference: one "# HELP" line, one "# TYPE" line, then samples as
// `name{label="value"} number`.

// Registry collects metrics and renders them.
//
// Counters are held here because they accumulate across scenario resets and
// HTTP calls. Gauges are NOT held: they are read from the live scenario at
// scrape time through a collector func, so a scrape can never show a stale
// snapshot of something the simulation has since moved past.
type Registry struct {
	mu       sync.RWMutex
	counters map[string]*counter
	// collectors produce gauge samples on demand.
	collectors []func() []Sample
}

// Sample is one exported measurement.
type Sample struct {
	Name   string
	Help   string
	Type   string // "counter" or "gauge"
	Labels map[string]string
	Value  float64
}

type counter struct {
	name, help string
	mu         sync.RWMutex
	// series is keyed by the rendered label set, so a counter can carry labels
	// (status codes, drop reasons) without a separate metric per combination.
	series map[string]*labelledCount
}

type labelledCount struct {
	labels map[string]string
	value  atomic.Int64
}

func NewRegistry() *Registry {
	return &Registry{counters: map[string]*counter{}}
}

// Counter registers (or finds) a counter and increments the series matching
// labels by one.
func (r *Registry) Counter(name, help string, labels map[string]string) {
	r.Add(name, help, labels, 1)
}

// Add increments a counter series by delta.
func (r *Registry) Add(name, help string, labels map[string]string, delta int64) {
	r.mu.Lock()
	c, ok := r.counters[name]
	if !ok {
		c = &counter{name: name, help: help, series: map[string]*labelledCount{}}
		r.counters[name] = c
	}
	r.mu.Unlock()

	key := labelKey(labels)
	c.mu.RLock()
	lc, ok := c.series[key]
	c.mu.RUnlock()
	if !ok {
		c.mu.Lock()
		if lc, ok = c.series[key]; !ok {
			lc = &labelledCount{labels: labels}
			c.series[key] = lc
		}
		c.mu.Unlock()
	}
	lc.value.Add(delta)
}

// AddCollector registers a function that produces gauge samples at scrape time.
func (r *Registry) AddCollector(f func() []Sample) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.collectors = append(r.collectors, f)
}

// Handler serves the exposition endpoint.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(r.Render()))
	})
}

// Render produces the exposition text.
func (r *Registry) Render() string {
	var b strings.Builder

	r.mu.RLock()
	names := make([]string, 0, len(r.counters))
	for n := range r.counters {
		names = append(names, n)
	}
	collectors := append([]func() []Sample(nil), r.collectors...)
	r.mu.RUnlock()

	// Sorted so a diff between two scrapes shows real changes rather than map
	// iteration order.
	sort.Strings(names)
	for _, n := range names {
		r.mu.RLock()
		c := r.counters[n]
		r.mu.RUnlock()

		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s counter\n", c.name, c.help, c.name)
		c.mu.RLock()
		keys := make([]string, 0, len(c.series))
		for k := range c.series {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			s := c.series[k]
			fmt.Fprintf(&b, "%s%s %d\n", c.name, renderLabels(s.labels), s.value.Load())
		}
		c.mu.RUnlock()
	}

	// Gauges, grouped by metric name so HELP/TYPE are emitted once each as the
	// format requires.
	var gauges []Sample
	for _, f := range collectors {
		gauges = append(gauges, f()...)
	}
	sort.SliceStable(gauges, func(i, j int) bool {
		if gauges[i].Name != gauges[j].Name {
			return gauges[i].Name < gauges[j].Name
		}
		return labelKey(gauges[i].Labels) < labelKey(gauges[j].Labels)
	})
	lastName := ""
	for _, s := range gauges {
		if s.Name != lastName {
			typ := s.Type
			if typ == "" {
				typ = "gauge"
			}
			fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", s.Name, s.Help, s.Name, typ)
			lastName = s.Name
		}
		fmt.Fprintf(&b, "%s%s %g\n", s.Name, renderLabels(s.Labels), s.Value)
	}
	return b.String()
}

// labelKey is a stable identity for a label set.
func labelKey(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(labels[k])
		b.WriteByte(',')
	}
	return b.String()
}

func renderLabels(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		// "%s" with explicit escaping, not %q. %q would escape the value a second
		// time on top of escapeLabel, and it renders non-ASCII as \u sequences --
		// which would mangle every Turkish branch name, since Prometheus label
		// values are plain UTF-8.
		parts = append(parts, fmt.Sprintf("%s=\"%s\"", k, escapeLabel(labels[k])))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// escapeLabel escapes the three characters the exposition format reserves inside
// a label value. A branch name carrying a quote would otherwise produce a scrape
// the collector rejects outright.
func escapeLabel(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, `"`, `\"`)
	v = strings.ReplaceAll(v, "\n", `\n`)
	return v
}
