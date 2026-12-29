package connection

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// unhookWithin is how long of a pass may go by on webhooks that are to go and don't. The agents
// have their turns one after the other, and a disconnect of many has to come to its end.
const unhookWithin = time.Minute

// unhook has the module's program take away the webhook that it set at an agent's own address.
//
// IT HOLDS NOTHING UP: the agent signs in nowhere from now on, whatever the vendor says. One
// that is still there is told of ([seataccess.Leftover]), but for an agent that never got in,
// which had none.
func (s *session) unhook(ctx context.Context, in seataccess.ApplyInput) (seataccess.StepResult, error) {
	app := s.Module.Title
	none := seataccess.StepResult{Did: "Had no webhook to take away at " + app}
	if s.forgotten(in.Seat.Handle) {
		return none, nil // an earlier try at this came further
	}
	if s.asker == nil {
		return seataccess.StepResult{}, s.noProgram()
	}
	no, err := s.unhooks(ctx, in.Seat)
	switch {
	case err != nil:
		return seataccess.StepResult{}, err
	case no == nil:
		return seataccess.StepResult{Did: "Took its webhook away at " + app, Leftover: &seataccess.Leftover{Title: webhookLeft}}, nil
	case !gotIn(in.Record, in.Lane):
		return none, nil
	}
	return seataccess.StepResult{
		Did: "Its webhook at " + app + " may still be there, so delete it there",
		Leftover: &seataccess.Leftover{
			Title: webhookLeft, Said: "Its webhook at " + app + " may still be there: " + unstopped(no.Said),
			Remedy: cmp.Or(unstopped(no.Remedy), "Delete it at "+app), ActionURL: no.URL,
		},
	}, nil
}

// unhooks asks the program for it, and is why the webhook may still be there, nil once it is
// gone. An error is the pass's own end: nothing is forgotten then, and the next one asks again.
func (s *session) unhooks(ctx context.Context, seat seataccess.SeatRef) (*ask.Refused, error) {
	half, err := s.unfinished(ctx, s.read, s.sender)
	switch {
	case err != nil:
		return nil, err
	case half:
		return &ask.Refused{Said: "the company's own setup is not finished"}, nil
	case !s.signsIn(seat.Handle, s.read):
		return &ask.Refused{Said: "nothing is left that it signed in with"}, nil
	case s.fruitless >= unhookWithin:
		return &ask.Refused{Said: "this pass had no time left to ask for it"}, nil
	}
	address := ""
	if s.base != "" {
		address = s.base + s.Inbound(seat.Handle)
	}
	began := time.Now()
	answer, err := s.asker.RemoveWebhook(ctx, ask.Agent{Handle: seat.Handle, Name: seat.Name}, address)
	switch {
	case err == nil && answer.Refused == nil:
		return nil, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	}
	s.fruitless += time.Since(began)
	if err == nil {
		return answer.Refused, nil
	}
	if run, ok := errors.AsType[*host.RunError](err); ok {
		return &ask.Refused{Said: s.why(err, run)}, nil
	}
	return &ask.Refused{Said: err.Error()}, nil
}

// forgotten reports that nothing is sealed for agent any more but what the vendor has to end.
func (s *session) forgotten(agent string) bool {
	for _, field := range s.sealed(agent) {
		if field != module.RetiredField {
			return false
		}
	}
	return true
}

// gotIn reports whether the agent of a ledger record ever got in at the vendor: somebody said
// who it is there, or a pass left nothing to do for it.
func gotIn(rec *seataccess.Record, lane seataccess.Lane) bool {
	if rec == nil {
		return false
	}
	applied := rec.Lanes[lane].Applied
	return Known(*rec) || applied != nil && applied.Enabled
}
