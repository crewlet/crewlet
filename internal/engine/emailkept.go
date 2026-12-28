package engine

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/trashreap"
)

// WHAT THE ENGINE DELETES OF THE COMPANY'S EMAILS BY ITSELF: each once it is over, and an
// agent's a day after it has left the company. Both go on with email off, as does the object
// collector, which deletes a file once no email names it. Nothing goes to make room: before
// that is used up an alarm says so, and once it is, a new email has to come again.

// emailTrash is the emails that are over, as the trash reaper reaches them. Each goes by a
// record of its own, so that a pass's report says how many went.
type emailTrash struct {
	name string
	kept time.Duration
	// states are those of the emails that are kept for so long, and all where it names none.
	states []email.State
	rows   *emaildomain.Log
}

var _ trashreap.Termed = emailTrash{}

func (t emailTrash) Name() string { return t.name }

// Term is how long they are kept, whatever the reaper's own is.
func (t emailTrash) Term(context.Context) (time.Duration, error) { return t.kept, nil }

// TrashedBefore nominates the emails that came or were written before cutoff.
func (t emailTrash) TrashedBefore(ctx context.Context, cutoff time.Time, limit int) ([]string, error) {
	ids, err := t.rows.Over(ctx, cutoff, limit, t.states...)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out, nil
}

// PurgeTrashed deletes one of them, if it is still over: one that nobody was to get may have
// gone on since it was listed.
//
// NOT UNDER THE REAPER'S OPERATION, which the book has no need of: deleted twice, an email is
// not there the second time. On the rows that it was listed from, so they hold it.
func (t emailTrash) PurgeTrashed(ctx context.Context, id string, cutoff time.Time, _ string) error {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return fmt.Errorf("%w: the reaper listed %q: %w", trashreap.ErrNotEligible, id, err)
	}
	done, err := t.rows.Delete(ctx, email.Filter{ID: parsed, Before: cutoff, States: t.states}, true)
	if err == nil && done.Gone == 0 {
		err = fmt.Errorf("%w: email %s", trashreap.ErrNotEligible, id)
	}
	return err
}

// emailTrash is the emails' two sources for the trash reaper, none where this node writes
// nothing: all of them on their year, and those that reached nobody on their thirty days.
func (e *Engine) emailTrash() []trashreap.Source {
	rows, err := e.emailRows()
	if err != nil || !e.mode.Publishes() {
		return nil
	}
	return []trashreap.Source{
		emailTrash{name: emaildomain.Domain{}.Name(), kept: emaildomain.KeptFor, rows: rows},
		emailTrash{name: emaildomain.Domain{}.Name() + "-stopped", kept: emaildomain.UnreachedKeptFor,
			states: emaildomain.Unreached, rows: rows},
	}
}

// retireSeatEmails deletes what the book has of an agent that left the company a day ago, for
// the retirement of its mailbox ([maintenance.SeatEmailEraser]).
//
// ONLY A HANDLE THE BOOK KNOWS is deleted by, so an agent that never had an email costs the
// company no key for them.
func (e *Engine) retireSeatEmails(ctx context.Context, seat uuid.UUID, handle string) error {
	rows, err := e.emailRows()
	if err != nil {
		return fmt.Errorf("engine: this node has no emails, so it can't delete those of retired seat %s: %w", seat, err)
	}
	company, err := e.servedFleetRevision(ctx)
	if err != nil {
		return fmt.Errorf("engine: the emails of retired seat %s are kept until this node applies the "+
			"revision the fleet runs: %w", seat, err)
	}
	known, err := rows.Agents(ctx)
	if err != nil {
		return err
	}
	for _, agent := range emailsOf(known, company.Org.Name, company.Seats(), seat, handle) {
		book, err := e.EmailBook()
		if err != nil {
			return err
		}
		gone, err := book.Delete(ctx, email.Filter{Agent: agent})
		if gone > 0 {
			log.InfoContext(ctx, "agent_emails_deleted", "handle", agent, "emails", gone,
				"detail", "the agent left the company a day ago; what is still on its way to somebody "+
					"goes on, and is deleted once it has arrived")
		}
		if err != nil {
			return fmt.Errorf("engine: delete the emails of %s: %w", agent, err)
		}
	}
	return nil
}

// emailsOf is which of the handles that the book knows are the retired seat's: the one its
// record names, or for a record without one that whose agent id is the seat's. A handle that
// the company still gives an agent is left out: the seat's id changes with the company's name,
// and the agent has not.
func emailsOf(known []string, orgName string, seats []placement.Seat, seat uuid.UUID, handle string) []string {
	return slices.DeleteFunc(slices.Clone(known), func(agent string) bool {
		its := agent == handle
		if handle == "" {
			id, _ := org.DeriveAgentID(orgName, agent)
			its = id == seat
		}
		return !its || slices.ContainsFunc(seats, func(s placement.Seat) bool { return s.Handle == agent })
	})
}

// sampleEmailSpace reads how much of their room the files of emails take, on every turn of the
// object collector's holder: the `email_space_near_limit` alarm reads it. What can't be read
// keeps the last reading, and the log says why ([Engine.roomForEmail] of the room).
func (e *Engine) sampleEmailSpace(ctx context.Context, duty *collectorDuty) {
	now := emailSpaceTaken{}
	if c := e.Company(); c != nil && c.Config.EmailOn() {
		rows, err := e.emailRows()
		if err != nil {
			return
		}
		if now.Space, err = rows.Space(ctx); err != nil {
			if ctx.Err() == nil {
				log.WarnContext(ctx, "email_files_uncounted", "error", err,
					"detail", "the alarm about the room of agents' emails keeps the last reading")
			}
			return
		}
		if now.may, err = e.roomForEmail(ctx); err != nil {
			return
		}
	}
	duty.mu.Lock()
	defer duty.mu.Unlock()
	duty.email = now
}

// emailSpaceTaken is one reading of how much of their room the files of emails take. It is zero
// where no agent has email, since nobody has to wait for room then.
type emailSpaceTaken struct {
	emaildomain.Space
	may int64
}

func (s emailSpaceTaken) into(out *statelog.Reading) {
	out.EmailSpaceBytes, out.EmailSpaceNewBytes, out.EmailSpaceMaxBytes = s.All, s.New, s.may
	out.EmailSpaceLargestBytes, out.EmailSpaceLargestOf = s.Largest, s.LargestOf
}
