package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/meet"
)

// WHAT A PERSON SAYS IN A MEET (`steer_meet`) is numbered on the meet's record by the
// node they reached ([meet.Meet.Steer]), then sent as a member's message is: its row,
// which the meet's page shows, and a wake for each member in it, decided on that member's
// node as every message of the meet is (meetroute.go). No turn wrote it, so nobody is at
// work to say again what a publish lost: THE SAME REQUEST SENT AGAIN IS THE SAME MESSAGE,
// known by the record ([meet.Person.Request]), its row and wakes under the ids they had.

// meetSteers is the engine's [builtin.MeetSteers].
type meetSteers struct{ engine *Engine }

var _ builtin.MeetSteers = meetSteers{}

// MeetSteers is where what people say in meets is sent ([builtin.SteerMeetDeps.Meets]);
// nil on an engine assembled without meets.
func (e *Engine) MeetSteers() builtin.MeetSteers {
	if e.meets == nil || e.runSteers == nil {
		return nil
	}
	return meetSteers{engine: e}
}

// Seats implements [builtin.MeetSteers].
func (s meetSteers) Seats(ctx context.Context, id uuid.UUID) ([]string, error) {
	m, err := s.engine.meets.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	var in, called []string
	for _, p := range m.Participants {
		if !slices.Contains(called, p.Seat) {
			called = append(called, p.Seat)
		}
		here := m.Open() && (p.State == meet.StateCalled || p.State == meet.StateJoined)
		if here && !slices.Contains(in, p.Seat) {
			in = append(in, p.Seat)
		}
	}
	if len(in) == 0 {
		return called, nil
	}
	return in, nil
}

// meetSteerSends is how long the sends of one person's message may take together: the
// term one request to the broker has. Past it the broker is not answering, and whoever
// sent the message is told so, to send it again.
const meetSteerSends = jsapi.RequestTerm

// Steer implements [builtin.MeetSteers].
func (s meetSteers) Steer(ctx context.Context, id uuid.UUID, said builtin.MeetSteer) (int, error) {
	at := s.engine.runSteers.now().UTC()
	m, err := s.engine.changeMeet(ctx, id, func(cur meet.Meet) (meet.Meet, error) {
		next, _, err := cur.Steer(said.ByKind, said.By, said.Request, at)
		return next, err
	}, func(cur meet.Meet) bool {
		p, spoke := cur.Person(said.By)
		return spoke && p.Request == said.Request
	})
	s.engine.sayOwed(ctx, m, wordSaid{})
	if err != nil && !errors.Is(err, meet.ErrNoChange) {
		return 0, err
	}
	// NUMBERED, IT IS SENT, whether or not the person still waits for this answer.
	ctx, done := context.WithTimeout(context.WithoutCancel(ctx), meetSteerSends)
	defer done()
	p, _ := m.Person(said.By)
	by := meetWriter{Person: true, Seat: m.Caller.Seat, Depth: m.Depth}
	row := m.PersonMessageSent(p, said.OperatorID, said.Text)
	unrecorded := s.engine.sendMeetRow(ctx, by, &row, meetRowID(m, p.Spoke, &row), p.At)
	_, undelivered := s.engine.deliverMeet(ctx, m, m.PersonMessage(p, said.Text), by, meetAddressees(m, p.Name, nil).To)
	if err := errors.Join(unrecorded, undelivered); err != nil {
		return p.Spoke, fmt.Errorf("engine: message %d is in meet %s, and may not have reached its page and "+
			"everyone in it: %w", p.Spoke, id, err)
	}
	return p.Spoke, nil
}
