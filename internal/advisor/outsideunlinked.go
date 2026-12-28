package advisor

import (
	"fmt"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
)

// ClassOutsideUnlinked is the engine's: Ask Crewlet sent people to a vendor's
// page in words, with no link, after its correction round (ADR-0061).
const ClassOutsideUnlinked Class = "assistant.outside_unlinked"

// minUnlinked is three answers a week: one is a page nobody links yet, three
// is a page people keep asking for.
const minUnlinked = 3

// OutsideUnlinked is one Ask Crewlet answer that still sent a person to an
// integration's vendor in words, by the integration's kind. No record is named:
// a person's conversation is theirs alone.
type OutsideUnlinked struct{ Integration string }

// outsideUnlinked is one finding per integration whose vendor Ask Crewlet
// sent people to with no link [minUnlinked] times or more in the week.
func outsideUnlinked(c *config.Company, ev Evidence) []Finding {
	byKind := map[string]int{}
	for _, u := range ev.Unlinked {
		byKind[u.Integration]++
	}
	var out []Finding
	for _, kind := range slices.Sorted(maps.Keys(byKind)) {
		n := byKind[kind]
		if n < minUnlinked {
			continue
		}
		name := SurfaceName(c, integration.Kind(kind))
		out = append(out, Finding{
			Class: ClassOutsideUnlinked, Severity: SeverityNote, Actor: ActorEngine, Source: SourceEvidence,
			Area: AreaIntegrations, Subject: Subject{Kind: SubjectIntegration, Name: name},
			Title: "Ask Crewlet sent people to a vendor's page without a link.",
			Why: "A page named in words is one a person has to find themselves. Ask Crewlet links a page " +
				"only under what the company's settings hold for the vendor.",
			Item:     fmt.Sprintf("%s (%s)", name, countSaid(n, "answer", "answers")),
			Evidence: []Fact{{Key: "answers", Value: int64(n)}},
			Fix: Fix{Kind: FixNone, Options: []Option{}, Sentence: "Nothing for you unless the integration's " +
				"settings lack what its pages are addressed by, such as each Play app's console address."},
		})
	}
	return out
}
