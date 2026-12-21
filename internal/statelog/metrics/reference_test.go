package metrics_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// THE REFERENCE IS THE CATALOGUE: each instrument has one row, under its own
// kind's section, saying what it shows, and no other row stands beside them, so
// no series an operator meets is one the page cannot explain.
//
// Mutation: skip an instrument, or render it under every kind, and this goes red.
func TestTheMetricsReferenceIsGenerated(t *testing.T) {
	t.Parallel()
	sections := map[metrics.Kind]string{
		metrics.KindHistogram: "## Histograms",
		metrics.KindGauge:     "## Gauges",
		metrics.KindCounter:   "## Counters",
	}
	under := map[string][]string{} // a row's instrument, to the sections it is in
	rows := map[string]string{}
	section := ""
	for line := range strings.SplitSeq(metrics.Reference(), "\n") {
		if strings.HasPrefix(line, "#") {
			section = line
		}
		name, row := strings.CutPrefix(line, "| `")
		if !row {
			continue
		}
		name, _, _ = strings.Cut(name, "`")
		under[name] = append(under[name], section)
		rows[name] = line
	}
	catalogue := metrics.Catalogue()
	for _, in := range catalogue {
		switch at := under[in.Name]; {
		case len(at) != 1 || at[0] != sections[in.Kind]:
			t.Errorf("%s, a %s, has its row under %q, want one row under %q",
				in.Name, in.Kind, at, sections[in.Kind])
		case !strings.HasSuffix(rows[in.Name], "| "+in.Shows+" |"):
			t.Errorf("%s's row does not end with what it shows: %s", in.Name, rows[in.Name])
		}
	}
	if len(under) != len(catalogue) {
		t.Errorf("the reference has rows for %d instruments and the catalogue holds %d",
			len(under), len(catalogue))
	}
}
