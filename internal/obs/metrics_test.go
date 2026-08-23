package obs

import (
	"regexp"
	"strings"
	"testing"
)

// sampleLine matches a valid exposition sample: name, optional label set, value.
var sampleLine = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*(\{[^}]*\})? -?[0-9.eE+]+$`)

// checkFormat asserts every line is either a comment or a well-formed sample, and
// that each metric declares HELP and TYPE before its first sample.
//
// This matters more than it looks: a Prometheus collector rejects a whole scrape
// on a malformed line, so a single formatting slip silently takes out all
// monitoring rather than one metric.
func checkFormat(t *testing.T, out string) {
	t.Helper()
	declared := map[string]bool{}
	typed := map[string]bool{}
	for i, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		switch {
		case line == "":
			t.Errorf("line %d: blank line in exposition output", i+1)
		case strings.HasPrefix(line, "# HELP "):
			declared[strings.Fields(line)[2]] = true
		case strings.HasPrefix(line, "# TYPE "):
			f := strings.Fields(line)
			typed[f[2]] = true
			if k := f[3]; k != "counter" && k != "gauge" && k != "histogram" {
				t.Errorf("line %d: unknown metric type %q", i+1, k)
			}
		default:
			if !sampleLine.MatchString(line) {
				t.Errorf("line %d: malformed sample %q", i+1, line)
				continue
			}
			name := line
			if i := strings.IndexAny(name, "{ "); i >= 0 {
				name = name[:i]
			}
			if !declared[name] {
				t.Errorf("line %d: sample for %q appears before its HELP line", i+1, name)
			}
			if !typed[name] {
				t.Errorf("line %d: sample for %q appears before its TYPE line", i+1, name)
			}
		}
	}
}

func TestRegistryRendersValidCounters(t *testing.T) {
	r := NewRegistry()
	r.Counter("orders_total", "Orders placed.", nil)
	r.Counter("orders_total", "Orders placed.", nil)
	r.Add("drops_total", "Orders dropped.", map[string]string{"reason": "timeout"}, 3)
	r.Counter("drops_total", "Orders dropped.", map[string]string{"reason": "unservable"})

	out := r.Render()
	t.Log("\n" + out)
	checkFormat(t, out)

	for _, want := range []string{
		"orders_total 2",
		`drops_total{reason="timeout"} 3`,
		`drops_total{reason="unservable"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestRegistryRendersGaugesFromCollectors(t *testing.T) {
	r := NewRegistry()
	r.AddCollector(func() []Sample {
		return []Sample{
			{Name: "queue_depth", Help: "Baskets queued.", Labels: map[string]string{"branch": "BR-01"}, Value: 4},
			{Name: "queue_depth", Help: "Baskets queued.", Labels: map[string]string{"branch": "BR-02"}, Value: 0},
			{Name: "on_time_ratio", Help: "On-time share.", Value: 0.761},
		}
	})
	out := r.Render()
	t.Log("\n" + out)
	checkFormat(t, out)

	// HELP must appear once per metric, not once per series.
	if n := strings.Count(out, "# HELP queue_depth"); n != 1 {
		t.Errorf("want 1 HELP line for queue_depth, got %d", n)
	}
	for _, want := range []string{`queue_depth{branch="BR-01"} 4`, "on_time_ratio 0.761"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
}

// TestCollectorsAreReadAtScrapeTime pins why gauges are functions rather than
// stored values: a scrape must reflect the simulation now, not whenever a value
// was last pushed.
func TestCollectorsAreReadAtScrapeTime(t *testing.T) {
	r := NewRegistry()
	live := 1.0
	r.AddCollector(func() []Sample {
		return []Sample{{Name: "live_value", Help: "Reads live state.", Value: live}}
	})
	if !strings.Contains(r.Render(), "live_value 1") {
		t.Fatal("first scrape should see 1")
	}
	live = 99
	if !strings.Contains(r.Render(), "live_value 99") {
		t.Error("second scrape should see the updated value, not a cached 1")
	}
}

// TestLabelValuesAreEscaped guards against one branch name breaking every metric.
func TestLabelValuesAreEscaped(t *testing.T) {
	r := NewRegistry()
	r.Counter("thing_total", "Thing.", map[string]string{"name": `A"B\C`})
	out := r.Render()
	t.Log("\n" + out)
	checkFormat(t, out)
	if !strings.Contains(out, `name="A\"B\\C"`) {
		t.Errorf("label value not escaped in:\n%s", out)
	}
}

func TestRenderIsStableAcrossCalls(t *testing.T) {
	r := NewRegistry()
	for _, br := range []string{"BR-03", "BR-01", "BR-02"} {
		r.Counter("assigned_total", "Assignments.", map[string]string{"branch": br})
	}
	r.AddCollector(func() []Sample {
		return []Sample{
			{Name: "util", Help: "Utilisation.", Labels: map[string]string{"branch": "BR-02"}, Value: 0.5},
			{Name: "util", Help: "Utilisation.", Labels: map[string]string{"branch": "BR-01"}, Value: 0.9},
		}
	})
	first := r.Render()
	for i := 0; i < 20; i++ {
		if r.Render() != first {
			t.Fatalf("render %d differs; map iteration order is leaking into the output", i)
		}
	}
	t.Log("\n" + first)
}

func TestEmptyRegistryRendersNothing(t *testing.T) {
	if out := NewRegistry().Render(); out != "" {
		t.Errorf("empty registry should render empty, got %q", out)
	}
}

// TestTurkishBranchNamesSurviveIntact is not incidental: every branch in this
// project has a Turkish name, so a label renderer that escapes non-ASCII would
// mangle the label on every single branch metric. Prometheus label values are
// plain UTF-8 and must be passed through as-is.
func TestTurkishBranchNamesSurviveIntact(t *testing.T) {
	names := []string{
		"Bursa Merkez AVM (Soğanlı)",
		"Kaplıkaya Hipermarket",
		"Nilüfer Hipermarket (ÖzdilekPark)",
		"Özlüce Hipermarket",
		"Geçit Hipermarket",
	}
	r := NewRegistry()
	for _, n := range names {
		r.Counter("branch_assigned_total", "Assignments per branch.", map[string]string{"branch": n})
	}
	out := r.Render()
	t.Log("\n" + out)
	checkFormat(t, out)
	for _, n := range names {
		if !strings.Contains(out, `branch="`+n+`"`) {
			t.Errorf("branch name %q was altered in output:\n%s", n, out)
		}
	}
}
