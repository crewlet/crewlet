package ask

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/module"
)

// atlasWithin bounds one part of a read for the atlas, which has to fit into a visit
// with the others ([collect.VisitDeadline]): some three hundred requests for the
// largest a built-in integration makes, at well under a second each.
const atlasWithin = 10 * time.Minute

// AtlasQuestion asks for one part of what the company has at the vendor.
type AtlasQuestion struct {
	Question
	Part string `json:"part"`
}

// AtlasAnswer is the whole part, every time: the engine finds out what is new and
// what is gone.
type AtlasAnswer struct {
	Entries []AtlasEntry `json:"entries"`

	// Over stands in place of the entries where there are more than that many, and
	// more than the program reads. It is an [*Over].
	Over int `json:"over,omitempty"`

	// Refused says that the vendor does not let the company's credential read the
	// part.
	Refused *Refused `json:"refused,omitempty"`

	// Calls is how many requests the program sent for it.
	Calls int `json:"-"`
}

// Over is a part with more entries than its program reads. NONE OF THEM IS TOLD: a
// listing cut short would retire what it did not reach.
type Over struct{ Than int }

func (o *Over) Error() string { return fmt.Sprintf("there are more than %d", o.Than) }

// AtlasEntry is what the program says of one entry. The atlas's own vocabulary holds
// every word of it as it is recorded ([collect.Builder]), and so it is here as it was
// sent.
type AtlasEntry struct {
	// At is where the vendor's answer has it, for whoever asks why one is not on the
	// atlas.
	At string `json:"at,omitempty" untrusted:"name"`

	Kind atlas.Kind `json:"kind"`

	// Key is empty for one entry only: the account that the connection is to.
	Key string `json:"key" untrusted:"name"`

	// Named says that the vendor does not hold the entry itself and only tells
	// something of it: no claim that it exists.
	Named bool `json:"named,omitempty"`

	Says    map[string]string `json:"says,omitempty" untrusted:"name"`
	Relates []AtlasRelation   `json:"relates,omitempty"`
}

// AtlasRelation is a line from an entry to another.
type AtlasRelation struct {
	As atlas.Relation `json:"as"`
	To AtlasTarget    `json:"to"`
}

// AtlasTarget is the entry a line goes to, whose key is as [AtlasEntry.Key] is.
type AtlasTarget struct {
	Kind atlas.Kind `json:"kind"`
	Key  string     `json:"key" untrusted:"name"`
}

// Atlas has the program read part p.
func (a *Asker) Atlas(ctx context.Context, p *module.AtlasPart) (*AtlasAnswer, error) {
	asked, err := a.question(ctx, DoAtlas, atlasWithin)
	if err != nil {
		return nil, err
	}
	answer, sent := &AtlasAnswer{}, atomic.Int64{}
	if err := a.ask(ctx, DoAtlas, allowed{within: atlasWithin, sent: &sent}, AtlasQuestion{Question: asked, Part: p.Name}, answer); err != nil {
		return nil, err
	}
	if answer.Refused != nil {
		return nil, answer.Refused
	}
	if answer.Over > 0 {
		return nil, &Over{Than: answer.Over}
	}
	answer.Calls = int(sent.Load())
	return answer, nil
}

func (a *AtlasAnswer) judge(*module.Definition) error {
	if a.Refused != nil {
		return a.Refused.judge()
	}
	if a.Over < 0 || a.Over > 0 && a.Entries != nil {
		return fmt.Errorf("is over %d, which stands in place of the entries and is how many the program reads", a.Over)
	}
	if a.Over > 0 {
		return nil
	}
	if a.Entries == nil {
		// NOTHING AT ALL IS NO EMPTY PART: it would retire all the part ever held.
		return fmt.Errorf("has no entries: a part that holds none is an empty list")
	}
	for i := range a.Entries {
		e := &a.Entries[i]
		e.At = said(e.At, maxTitle)
		if !e.Kind.Valid() {
			return fmt.Errorf("has an entry of the kind %q, which the atlas does not know", Said(string(e.Kind)))
		}
		for f := range e.Says {
			if !atlas.Fact(f).Valid() {
				return fmt.Errorf("says %q of an entry, which is no fact of the atlas's", Said(f))
			}
		}
		for _, r := range e.Relates {
			if !r.As.Valid() || !r.To.Kind.Valid() {
				return fmt.Errorf("relates an entry as %q to a %q, which the atlas does not know", Said(string(r.As)), Said(string(r.To.Kind)))
			}
		}
	}
	return nil
}
