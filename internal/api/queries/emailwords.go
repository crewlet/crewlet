package queries

import (
	"context"
	"errors"
	"sync"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/store"
)

// THE WORDS OF A TURN THAT HELD EMAILS. Such a turn repeats them: in what woke it, what it was told, what it said,
// and what it asked its tools and was answered. So beside the right to a seat's trail its words ask the right to
// the emails themselves ([Sources.mayReadEmailOf]), whose own rule lets the agent's leads and administrators
// through and never Ask Crewlet: nothing here knows the assistant.
//
// REFUSED, THE ANSWER STANDS WITHOUT THEM: how the turn ended and why, which tools ran, when and at what cost, are
// still the trail's to say, and the answer says once why the words are missing ([emailWords.note]). Each shape has
// one form without them, beside its own definition ([store.EventRecord.WithoutEmailWords] and the others).

// emailWords is the decision for one answer, asked once per agent however many of its turns the answer holds.
type emailWords struct {
	s Sources

	mu      sync.Mutex
	decided map[string]error // by the agent's handle, "" for nobody's in particular
	refused bool             // words of an agent's were left out as not the reader's to read
	unknown bool             // and as nobody could tell
}

func (s Sources) emailWords() *emailWords { return &emailWords{s: s, decided: map[string]error{}} }

// What an answer says of the words it left out.
const (
	emailWordsRefused = "A turn in this answer held emails of its agent, and its words can repeat them. You may not " +
		"read those emails, so what the turn was told, what it said and what it wrote is left out. How it ended, " +
		"its tools, its times and its cost are here, and whoever may read the agent's emails is shown the rest."
	emailWordsUnknown = "A turn in this answer held emails of its agent, and its words can repeat them. Whether you may " +
		"read those emails can't be told right now, so what the turn was told, said and wrote is left out. Ask again shortly."
)

// note is what the answer has to say of what it left out, "" for nothing.
func (w *emailWords) note() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.unknown:
		return emailWordsUnknown
	case w.refused:
		return emailWordsRefused
	}
	return ""
}

// may is whether the reader may read the emails of the agent with handle, and of all of them where it is "".
func (w *emailWords) may(ctx context.Context, handle string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	err, asked := w.decided[handle]
	if !asked {
		err = w.s.mayReadEmailOf(ctx, "the words of a turn that held emails", handle)
		w.decided[handle] = err
	}
	return err
}

// shown reports whether the words of a turn of the agent with handle are the reader's, where the turn holds held.
func (w *emailWords) shown(ctx context.Context, handle string, held executorkeep.EmailHeld) bool {
	if held == executorkeep.EmailNone {
		return true
	}
	err := w.may(ctx, handle)
	if err == nil {
		return true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if errors.Is(err, ErrUnauthorized) {
		w.refused = true
	} else {
		w.unknown = true
	}
	return false
}

// handleOf is the handle of the agent with id. AN AGENT NO SEAT ANSWERS FOR ANY MORE has none: nobody leads it, and
// what is left of it is asked of nobody's in particular, which an administrator reads.
func (w *emailWords) handleOf(id string) string {
	organization := w.s.organization()
	parsed, err := uuid.Parse(id)
	if organization == nil || err != nil {
		return ""
	}
	seat := organization.AgentSeatByID(parsed)
	if seat == nil {
		return ""
	}
	return seat.Handle()
}

// row is one event as the reader is shown it.
func (w *emailWords) row(ctx context.Context, rec store.EventRecord) store.EventRecord {
	held := rec.EmailsHeld()
	if held == executorkeep.EmailNone || w.shown(ctx, w.handleOf(rec.AgentID), held) {
		return rec
	}
	return rec.WithoutEmailWords()
}

// rows is a list of events as the reader is shown it, a copy.
func (w *emailWords) rows(ctx context.Context, recs []store.EventRecord) []store.EventRecord {
	if recs == nil {
		return nil
	}
	out := make([]store.EventRecord, len(recs))
	for i, rec := range recs {
		out[i] = w.row(ctx, rec)
	}
	return out
}

// turns is a list of turns as the reader is shown it, a copy.
func (w *emailWords) turns(ctx context.Context, turns []store.Turn) []store.Turn {
	if turns == nil {
		return nil
	}
	out := make([]store.Turn, len(turns))
	for i, turn := range turns {
		if turn.Emails && !w.shown(ctx, w.handleOf(turn.AgentID), executorkeep.EmailOfMany) {
			turn = turn.WithoutEmailWords()
		}
		out[i] = turn
	}
	return out
}

// live has the answer say that calls of a seat's live state are in it without their words: the state is masked where
// it is read ([livestate.Reach.Reads]), so nothing here leaves them out.
func (w *emailWords) live(ctx context.Context, handle string, calls []*livestate.LiveCall) {
	for _, call := range calls {
		w.shown(ctx, handle, call.Emails)
	}
}

// noted is answer with what it says of the words it left out, where it left any.
func (w *emailWords) noted(answer map[string]any) map[string]any {
	if note := w.note(); note != "" {
		answer["emails_withheld"] = note
	}
	return answer
}
