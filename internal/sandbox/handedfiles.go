package sandbox

import (
	"maps"
	"strings"
	"time"
)

// HandedFiles is where in a box a credential issued at use was written, by a launch's
// setup or a refresh: a later job in the box has the files its launch hands nothing for
// emptied ([Coordinator.emptyWithdrawn]). IT HOLDS NO VALUE, so it is kept whatever the
// company keeps of sessions, and where the values are too many to keep or cannot be
// sealed ([Coordinator.sealHanded]); it goes with the run's record.
type HandedFiles struct {
	// Whole is whether Digests names every such file of the box, false once a job's
	// record there was lost, which no later job's makes good.
	Whole bool `json:"whole,omitempty"`

	// Digests is each file, relative to the box's home, to the [expiryKey] of every
	// value written there and when it lapses, zero for never. ONLY OF WHAT AN
	// INTEGRATION ISSUED ([Given.Minted]): the record is not sealed, and a digest of
	// something a person chose can be guessed.
	Digests map[string]map[string]time.Time `json:"digests,omitempty"`
}

// none reports whether f says nothing, not even that there is nothing.
func (f HandedFiles) none() bool { return !f.Whole && len(f.Digests) == 0 }

// wrote adds that value, lapsing at expires, is written in the file p.
func (f *HandedFiles) wrote(p, value string, expires time.Time) {
	if value = strings.TrimSpace(value); value != "" {
		*f = f.with(HandedFiles{Digests: map[string]map[string]time.Time{homeRel(p): {expiryKey(value): expires.UTC()}}})
	}
}

// names reports whether content is a value written in p.
func (f HandedFiles) names(p, content string) bool {
	_, ok := f.Digests[p][expiryKey(strings.TrimSpace(content))]
	return ok
}

// with is f and what other names, a value in both lapsing at the later of the two. It
// is whole where either is, two halves of one box's record.
func (f HandedFiles) with(other HandedFiles) HandedFiles {
	out := HandedFiles{Whole: f.Whole || other.Whole}
	for _, from := range []HandedFiles{f, other} {
		for p, digests := range from.Digests {
			if out.Digests == nil {
				out.Digests = map[string]map[string]time.Time{}
			}
			if out.Digests[p] == nil {
				out.Digests[p] = map[string]time.Time{}
			}
			for digest, at := range digests {
				if was, held := out.Digests[p][digest]; held && (was.IsZero() || !at.IsZero() && was.After(at)) {
					at = was
				}
				out.Digests[p][digest] = at
			}
		}
	}
	return out
}

// drop removes what lapsed more than [handedLapse] before now, which opens nothing.
func (f *HandedFiles) drop(now time.Time) {
	for p, digests := range f.Digests {
		maps.DeleteFunc(digests, func(_ string, at time.Time) bool {
			return !at.IsZero() && now.After(at.Add(handedLapse))
		})
		if len(digests) == 0 {
			delete(f.Digests, p)
		}
	}
}

// equal reports whether f and other say the same.
func (f HandedFiles) equal(other HandedFiles) bool {
	return f.Whole == other.Whole && maps.EqualFunc(f.Digests, other.Digests, func(a, b map[string]time.Time) bool {
		return maps.EqualFunc(a, b, time.Time.Equal)
	})
}
