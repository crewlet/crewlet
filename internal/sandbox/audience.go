package sandbox

import (
	"context"
	"slices"
)

// MaxAudienceHandles bounds the seats a question's announcements name
// ([Audience.Announced]). TWO HUNDRED AND FIFTY-SIX: a `team` is every person
// in the asking seat's unit, which nothing else bounds, and the log needs no
// more of them to say whom a question was put to. Who is asked, and who may
// answer, is never held to it.
const MaxAudienceHandles = 256

// Audience is whom a run's question is for, worked out from the chart as it
// stands whenever somebody asks ([AudienceResolver.AudienceOf]) and never kept
// on the run: a seat's new lead finds the questions that waited for the one
// before, who no longer does.
type Audience struct {
	// Handles are the seats it is put to, the nearest first.
	Handles []string

	// Administrators puts it to every administrator beside Handles. A FLAG AND
	// NEVER THEIR NAMES: whoever reads a run reads whom it waits for, and who
	// administers the company is not theirs to learn from that.
	Administrators bool

	// Fallback says that they are not whom the run named. A question to
	// "manager" on a seat with none, or to a name nobody in the chart has,
	// still waits for the seat's leads, and a person must be able to tell one
	// put to them from one that reached them because nobody else could be named.
	Fallback bool
}

// Includes reports whether the question is put to whoever holds seat, an
// administrator or not. An empty seat is put nothing.
func (a Audience) Includes(seat string, administrator bool) bool {
	return seat != "" && (slices.Contains(a.Handles, seat) || a.Administrators && administrator)
}

// Announced is Handles as an event names them: the first [MaxAudienceHandles].
func (a Audience) Announced() []string {
	return slices.Clone(a.Handles[:min(len(a.Handles), MaxAudienceHandles)])
}

// AudienceResolver says whom a run's question is for. Implemented by the
// engine, which holds the chart; this package knows what the run asked and
// whom it named, not who leads whom.
type AudienceResolver interface {
	// AudienceOf is whom run's question is for NOW: what the run named, a held
	// call's approvers, or the people a label nobody answers to falls back to.
	// The zero value for an ask the engine answers ([PendingRun.EngineAnswers]).
	// A walk over the chart in memory, so a label that names nobody is part of
	// the answer ([Audience.Fallback]). The error is UNKNOWN, a node that holds
	// no chart yet, and never "nobody".
	AudienceOf(run PendingRun) (Audience, error)

	// Administers reports whether whoever holds seat is an administrator who
	// may act now: asked only of a question put to them
	// ([Audience.Administrators]), since it reads the identity directory.
	Administers(ctx context.Context, seat string) (bool, error)

	// MayAnswer reports whether whoever holds seat may answer run's question NOW,
	// read when the reply arrives: a human seat whose person may act, or an agent
	// seat the chart holds, except of a question that asks for an approval
	// ([PendingRun.AsksApproval]), which no agent gives. Nobody else answers, and
	// the reply runs as an ordinary message. An error is UNKNOWN, which keeps the
	// reply's place.
	MayAnswer(ctx context.Context, run PendingRun, seat string) (bool, error)
}
