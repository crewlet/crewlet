package queries

import (
	"context"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/executorread"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A SESSION'S PLANS AND TASK LISTS, read by a person: `executor_session_plans`
// reads them from the session's archive by the one reader of a kept session
// (internal/executorread, [executorread.Ask.Plans]), decided per seat by
// [authz.ActionSeatTrailRead] through [Sources.trailSeat] as the transcript is,
// since they are the harness's model's words, in the transcript's slots and
// held to executorkeep.SessionPlansMaxBytes, the answer saying what it cut.

// A runner keeping them in its record shows its newest plan call, read-only
// ([executor.PlanInRecordWhy]); one keeping none says why. The answer says
// whether a person reset the conversation's plans, who and when, and whether
// this session's next launch drops them; and the row's `shed_note` names the
// plan files its pack left out. Ask Crewlet reads it as it reads the
// transcript: fenced as outside text (assistant/catalog's outsideRoutes), a
// step held to exec.MaxResponseBytes, the model to cards.ModelBytes.

// SessionPlansAnswer is one turn's executor session and its plans.
type SessionPlansAnswer struct {
	Handle  string     `json:"handle"`
	Session SessionRow `json:"session"`

	// State is what reading the session's object came to, and Why says it
	// in the engine's words wherever it is not `read`, as [SessionAnswer]'s.
	State executorread.TranscriptState `json:"state"`
	Why   string                       `json:"why,omitempty" untrusted:"fence"`

	// Plans is what the session's harness keeps them as, whether a person may
	// reset them, and the files read where State is `read`.
	Plans executor.Plans `json:"plans"`

	// EmailsWithheld says why the plans are missing, absent where they are not
	// ([emailWords]).
	EmailsWithheld string `json:"emails_withheld,omitempty"`

	// Reset is the conversation's newest plan reset, null where none is kept.
	Reset *PlansResetShown `json:"reset"`

	// Bounds are what every read of a session's plans is held to.
	Bounds PlansBounds `json:"bounds"`

	ReadLevel statelog.ReadLevel `json:"read_level"`
	Position  statelog.Position  `json:"position"`
	Complete  bool               `json:"complete"`
}

// PlansResetShown is a conversation's newest plan reset as a person is told it.
type PlansResetShown struct {
	// ByKind and By are who reset them, as iam.ActorFor records a principal,
	// and At the broker's instant of it.
	ByKind string    `json:"by_kind"`
	By     string    `json:"by" untrusted:"name"`
	At     time.Time `json:"at"`

	// Pending says the reset landed after this session's turn read its
	// conversation, so the next launch continuing this session starts without
	// its plans; false, it came before, and these plans were written since.
	Pending bool `json:"pending"`

	// Applies is when a reset takes effect, in the engine's words.
	Applies string `json:"applies"`
}

// PlansBounds are a person's read of a session's plans' bounds.
type PlansBounds struct {
	Bytes int `json:"bytes"`
	Files int `json:"files"`
}

// plansContinuity is what a plans read says of whether a session would be
// continued: nothing, which the transcript's first page decides.
const plansContinuity = "said on the transcript's first page, which a read of the plans does not ask"

// executorSessionPlans answers one turn's session — the turn `turn_id` — and its
// plans and task lists.
func (s Sources) executorSessionPlans(ctx context.Context, p Params) (any, error) {
	seat, err := s.trailSeat(ctx, strings.TrimSpace(p.String("handle")))
	if err != nil {
		return nil, err
	}
	turn := strings.TrimSpace(p.String("turn_id"))
	if turn == "" {
		return nil, badParams("turn_id", "", nil)
	}
	fresh, err := Freshness(p)
	if err != nil {
		return nil, err
	}
	page, err := executorread.Read(ctx,
		executorread.Ask{Handle: seat.Handle, Turn: turn, Fresh: fresh, By: executor.ReadByPerson, Plans: true},
		executorread.Source{Rows: s.ExecutorSessions, Objects: s.SessionObjects})
	if err != nil {
		return nil, sessionRefusal(err)
	}
	read, level := page.Read, fresh
	if page.Reread {
		level = executorread.ReadAgain()
	}
	words := s.emailWords()
	shown, whole := words.session(ctx, read.Session, read.Session.Emails)
	shown.NotContinuable = plansContinuity
	if !whole {
		page.Why, page.Plans.Files = types.ReasonLine(page.Why), []executor.PlanFile{}
	}
	return SessionPlansAnswer{
		Handle: seat.Handle, Session: shown, State: page.State, Why: page.Why, Plans: page.Plans,
		Reset: resetShown(read.Session), EmailsWithheld: words.note(),
		Bounds:    PlansBounds{Bytes: executorkeep.SessionPlansMaxBytes, Files: executor.PlansMaxFiles},
		ReadLevel: level.Level, Position: read.Position, Complete: read.Complete,
	}, nil
}

// resetShown is the row's conversation's newest plan reset, nil for none.
func resetShown(row executordomain.Session) *PlansResetShown {
	r := row.PlansReset
	if r.Position.Packed() == 0 {
		return nil
	}
	return &PlansResetShown{ByKind: r.ByKind, By: r.By, At: r.At.UTC(), Pending: row.PlansResetBeforeRead(),
		Applies: executordomain.PlansResetApplies}
}
