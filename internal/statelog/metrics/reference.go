package metrics

import (
	"fmt"
	"strings"
)

// Reference renders the catalogue as the generated part of
// docs/reference/metrics.md, a section per instrument kind. The page commits its
// prose around a marker (internal/reference; package doc, "The catalogue is
// written once").
func Reference() string {
	var b strings.Builder
	for i, kind := range []Kind{KindHistogram, KindGauge, KindCounter} {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString("## " + sectionTitle(kind) + "\n\n")
		b.WriteString(sectionBlurb(kind))
		b.WriteString("\n| Metric | Unit | Attributes | What it makes visible |\n")
		b.WriteString("|---|---|---|---|\n")
		for _, inst := range Catalogue() {
			if inst.Kind != kind {
				continue
			}
			attrs := "—"
			if len(inst.Attributes) > 0 {
				attrs = "`" + strings.Join(inst.Attributes, "`, `") + "`"
			}
			fmt.Fprintf(&b, "| `%s` | `%s` | %s | %s |\n",
				inst.Name, inst.Unit, attrs, inst.Shows)
		}
	}
	return b.String()
}

func sectionTitle(k Kind) string {
	switch k {
	case KindHistogram:
		return "Histograms"
	case KindGauge:
		return "Gauges"
	default:
		return "Counters"
	}
}

func sectionBlurb(k Kind) string {
	switch k {
	case KindHistogram:
		return "A distribution, exported with the engine's own bucket " +
			"boundaries, which are its unit's: in `ms`, 1, 2 and 5 times every " +
			"power of ten from 10 µs to 5·10⁷ ms (nearly fourteen hours), so " +
			"every budget an alarm holds a percentile to is a boundary and the " +
			"alarm fires exactly past it; in `1`, the same series from 1 to " +
			"500 000; in `By`, every power of two from 1 KiB to 2 GiB. Each " +
			"resolves a percentile to within a factor of two and a half at " +
			"every scale its unit is recorded at, from a 40 µs index probe to " +
			"a backup of hours and a push's bundle of a gibibyte. The SDK's " +
			"default boundaries stop at 10 s, so a slow apply would land in " +
			"an overflow bucket and read as \"at least 10 s\" for ever.\n"
	case KindGauge:
		return "A value that goes both ways, sampled at each export.\n"
	default:
		return "Only ever rises. Rates and totals are your collector's " +
			"arithmetic, never this engine's.\n"
	}
}
