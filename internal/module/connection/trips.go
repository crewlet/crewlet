package connection

import (
	"context"
	"errors"
	"fmt"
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

// Unsealer is a [Sealer] whose writes can be taken back.
type Unsealer interface {
	Sealer

	// Replace is Record, and undo has what stood under name before stand there again,
	// unless somebody else has sealed something there since. It comes back beside an error
	// too where something may be sealed.
	Replace(ctx context.Context, name, value string) (undo func(context.Context) error, err error)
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

// CameBack seals what the module's program makes of what somebody came back from t with.
//
// WHOEVER SET OUT MAY BE SIGNED OUT MEANWHILE, since the program has a minute for it. stands
// says so of each answer that brings something, and its error refuses the trip as the
// program would, whatever else they bring.
//
// WHAT IS REFUSED CHANGES NOTHING HERE: which app was approved may show only in the answer
// that brings its token, sealed by then. So what stood there stands there again, unless
// somebody else has sealed something there since, and only then does the engine read any of
// it. Where that fails it is a fault and no refusal. A run that ends without an answer
// leaves what it sealed, which may be all there is of an app that was made.
func (c *Connection) CameBack(ctx context.Context, reads Reads, seal Unsealer, t Trip, query url.Values,
	stands func(context.Context) error) (Landed, error) {

	agent, err := c.traveller(ctx, reads, t)
	if err != nil {
		return Landed{}, err
	}
	stood := standing{seal: seal}
	var over error // what stands said once it wouldn't have it kept
	answer, err := reads.Asker.TripBack(ctx, t.Name, agent, query, func(ctx context.Context) error {
		if over == nil {
			over = stands(ctx)
		}
		return over
	}, func(ctx context.Context, agent, name, value string) error {
		return stood.replace(ctx, c.SecretName(name, agent), value)
	})
	if err != nil {
		answer = &ask.TripBackAnswer{}
	}
	var refusal *seataccess.Refusal
	switch {
	case over != nil:
		refusal = &seataccess.Refusal{Said: over.Error(), Actor: seataccess.ByYou,
			Remedy: "If you just made an app there, delete it, then press the button on the agent's row again"}
	case answer.Refused != nil:
		refusal = c.refusal(answer.Refused)
	}
	ended := context.WithoutCancel(ctx)
	var lost error
	if refusal != nil {
		lost = stood.restore(ended)
	}
	if len(stood.made) > 0 {
		lost = errors.Join(lost, seal.Flush(ended))
	}
	switch {
	case refusal != nil && lost == nil:
		return Landed{}, refusal
	case refusal != nil:
		err = fmt.Errorf("%s, and %w", refusal.Said, lost)
	default:
		err = errors.Join(err, lost)
	}
	if err != nil {
		err = fmt.Errorf("%s: %w", c.Module.Title, err)
	}
	out := Landed{Then: answer.Then}
	if c.Module.Agent.Brings() {
		signsIn := c.SecretName(vendor{c}.sealedFields()[0], t.Agent.Handle)
		out.Brought = slices.ContainsFunc(stood.made, func(m replaced) bool { return m.name == signsIn })
	}
	return out, err
}

// standing is what a trip sealed, in order, each with the way back to what stood there.
type standing struct {
	seal Unsealer
	made []replaced
}

type replaced struct {
	name string
	undo func(context.Context) error
}

// replace seals value under name.
func (s *standing) replace(ctx context.Context, name, value string) error {
	undo, err := s.seal.Replace(ctx, name, value)
	if undo != nil {
		s.made = append(s.made, replaced{name, undo})
	}
	if err != nil {
		return fmt.Errorf("keeping %s: %w", name, err)
	}
	return nil
}

// restore puts back what stood there, the last one first: a trip may bring two under a name.
func (s *standing) restore(ctx context.Context) error {
	var errs []error
	for _, m := range slices.Backward(s.made) {
		if err := m.undo(ctx); err != nil {
			errs = append(errs, fmt.Errorf("putting back %s: %w", m.name, err))
		}
	}
	return errors.Join(errs...)
}
