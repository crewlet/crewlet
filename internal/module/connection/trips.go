package connection

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// A TRIP TAKES A PERSON to the vendor and back for an agent's account. Here the module's
// program is asked as they leave and as they are back. Who may go, and that nobody lands
// in another's place, is the API's to see to (internal/api/trips).

// Trip is one person's, for one agent, under the definition's name for it.
type Trip struct {
	Name   string
	Agent  seataccess.SeatRef
	Record *seataccess.Record // what the ledger has of the agent there, nil for nothing
	Fleet  fleettime.Clock    // judges which of its grants still run
}

// Unsealer is a [Sealer] that can take back what it sealed.
type Unsealer interface {
	Sealer
	Forget(ctx context.Context, names ...string) error
}

// Landed is what came of a trip.
type Landed struct {
	// Then is the trip they take next, empty for none.
	Then string

	// Brought says that what the agent signs in with came with them.
	Brought bool
}

// traveller is what the program is told of the agent that t is for.
func (c *Connection) traveller(ctx context.Context, reads Reads, t Trip) (ask.Member, error) {
	if reads.Asker == nil {
		return ask.Member{}, c.noProgram()
	}
	beside, err := c.besides(ctx, reads.Records, []string{t.Agent.Handle})
	if err != nil {
		return ask.Member{}, err
	}
	m := c.member(t.Agent, c.wanted(t.Agent.Handle, t.Fleet), t.Record)
	m.Beside = beside[t.Agent.Handle]
	return m, nil
}

// SetOut has the module's program say where somebody who leaves on t goes, with state to
// come back with. That nobody can go now is an [*seataccess.Refusal].
func (c *Connection) SetOut(ctx context.Context, reads Reads, t Trip, state string) (*ask.TripAnswer, error) {
	agent, err := c.traveller(ctx, reads, t)
	if err != nil {
		return nil, err
	}
	answer, err := reads.Asker.Trip(ctx, t.Name, agent, state)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.Module.Title, err)
	}
	if answer.Refused != nil {
		return nil, c.refusal(answer.Refused)
	}
	return answer, nil
}

// CameBack has the module's program see to what somebody came back from t with, and seals
// what it brings.
//
// WHAT IS REFUSED CHANGES NOTHING HERE. Which app was approved may show only in the answer
// that brings its token, and by then another agent's is sealed as this one's. So what
// stood there before stands there again, and only then does the engine read any of it.
// Where that fails it is no refusal but a fault, since it did change something. A run that
// ends without an answer leaves what it sealed, which may be all there is of an app that
// was made.
func (c *Connection) CameBack(ctx context.Context, reads Reads, seal Unsealer, t Trip, query url.Values) (Landed, error) {
	agent, err := c.traveller(ctx, reads, t)
	if err != nil {
		return Landed{}, err
	}
	stood := standing{seal: seal, was: map[string]string{}}
	answer, err := reads.Asker.TripBack(ctx, t.Name, agent, query, func(ctx context.Context, agent, name, value string) error {
		return stood.replace(ctx, c.SecretName(name, agent), value)
	})
	if err != nil {
		answer = &ask.TripBackAnswer{}
	}
	ended := context.WithoutCancel(ctx)
	var lost error
	if answer.Refused != nil {
		lost = stood.restore(ended)
	}
	if len(stood.was) > 0 {
		lost = errors.Join(lost, seal.Flush(ended))
	}
	switch {
	case answer.Refused != nil && lost == nil:
		return Landed{}, c.refusal(answer.Refused)
	case answer.Refused != nil:
		err = fmt.Errorf("%s, and %w", unstopped(answer.Refused.Said), lost)
	default:
		err = errors.Join(err, lost)
	}
	if err != nil {
		err = fmt.Errorf("%s: %w", c.Module.Title, err)
	}
	out := Landed{Then: answer.Then}
	if c.Module.Agent.Brings() {
		_, out.Brought = stood.was[c.SecretName(vendor{c}.sealedFields()[0], t.Agent.Handle)]
	}
	return out, err
}

// standing is what was sealed under each name before a trip brought something else.
type standing struct {
	seal Unsealer
	was  map[string]string // empty for a name under which nothing was
}

// replace seals value under name, once it is known what stood there.
func (s *standing) replace(ctx context.Context, name, value string) error {
	if _, known := s.was[name]; !known {
		before, _, err := s.seal.Value(ctx, name)
		if err != nil {
			return fmt.Errorf("reading %s: %w", name, err)
		}
		s.was[name] = before
	}
	if err := s.seal.Record(ctx, name, value); err != nil {
		return fmt.Errorf("keeping %s: %w", name, err)
	}
	return nil
}

// restore puts back what stood there.
func (s *standing) restore(ctx context.Context) error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(s.was)) {
		put := func() error { return s.seal.Forget(ctx, name) }
		if before := s.was[name]; before != "" {
			put = func() error { return s.seal.Record(ctx, name, before) }
		}
		if err := put(); err != nil {
			errs = append(errs, fmt.Errorf("putting back %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}
