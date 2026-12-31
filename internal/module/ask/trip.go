package ask

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/redact"
)

const (
	// tripWithin bounds saying where a trip leads, for which somebody waits at an empty page,
	// and tripBackWithin seeing what came of it: an exchange, a look or two, and undoing it.
	tripWithin     = 30 * time.Second
	tripBackWithin = time.Minute

	// The bounds of where a trip leads. Servers read some 8 KB of an address, and what an app
	// is made from is a few.
	maxTripAddress = 8 << 10
	maxFormFields  = 32
	maxForm        = 64 << 10
)

// Addresses are those of this deployment that an agent's app at the vendor is made with.
// One that there is none of is left out.
type Addresses struct {
	// Back is where a person comes back to from any trip of the connection's.
	Back string `json:"back,omitempty"`

	// Webhook is where the vendor sends the agent's events: an address of its own, or else
	// the company's.
	Webhook string `json:"webhook,omitempty"`
}

// addresses are agent's.
func (a *Asker) addresses(agent string) Addresses {
	if a.Addresses == nil {
		return Addresses{}
	}
	return a.Addresses(agent)
}

// Back is where a person comes back to from a trip of agent's, empty where nobody can.
func (a *Asker) Back(agent string) string { return a.addresses(agent).Back }

// TripQuestion asks where a person goes who has just pressed a trip's button.
type TripQuestion struct {
	Question
	Addresses

	// Trip is the definition's name for it, and Agent whom it is for.
	Trip  string `json:"trip"`
	Agent Member `json:"agent"`

	// State has to come back with them, as `state` in the address's query. Most vendors
	// hand on the one they are sent.
	State string `json:"state"`
}

// TripAnswer is where they go: one of its three.
type TripAnswer struct {
	// Open is an address to open.
	Open string `json:"open,omitempty" untrusted:"name"`

	// Send is a form for their own browser to send, which a page of the engine's has.
	Send *Form `json:"send,omitempty"`

	// Refused is why nobody can go there now.
	Refused *Refused `json:"refused,omitempty"`

	to *url.URL // Open's or Send's
}

// Form is what a browser sends, and where.
type Form struct {
	URL    string            `json:"url" untrusted:"name"`
	Fields map[string]string `json:"form"`
}

// TripBackQuestion asks what came of a trip, as the person is back.
type TripBackQuestion struct {
	Question
	Addresses
	Trip  string `json:"trip"`
	Agent Member `json:"agent"`

	// Query is what the vendor added to the address, by name, without the state. What is
	// there twice is left out: which of the two it means is nobody's to know.
	Query map[string]string `json:"query"`
}

// TripBackAnswer is what came of it. An empty one says that it is done.
type TripBackAnswer struct {
	// Then is a trip further down in the file, which they take at once.
	Then string `json:"then,omitempty"`

	// Refused is why nothing came of it. What the run brought is then not kept.
	Refused *Refused `json:"refused,omitempty"`

	from string // the trip they are back from
}

// Trip has the program say where a person goes on agent's trip. state is in the answer, for
// them to come back with. IT IS MADE FOR THIS PERSON, NOW: it is neither kept nor logged.
func (a *Asker) Trip(ctx context.Context, trip string, agent Member, state string) (*TripAnswer, error) {
	asked, err := a.question(ctx, DoTrip, tripWithin)
	if err != nil {
		return nil, err
	}
	q := TripQuestion{Question: asked, Addresses: a.addresses(agent.Handle), Trip: trip, State: state}
	if q.Agent, err = a.member(ctx, agent); err != nil {
		return nil, err
	}
	may := allowed{agents: []string{agent.Handle}, within: tripWithin, unsaid: redact.NewKnown([]string{state}, math.MaxInt)}
	answer := &TripAnswer{}
	if err := a.ask(ctx, DoTrip, may, q, answer); err != nil {
		return nil, err
	}
	if answer.Refused == nil {
		if err := a.leads(ctx, answer, state); err != nil {
			return nil, err
		}
	}
	return answer, nil
}

// leads holds where an answer leads to the definition, and to bringing them back.
func (a *Asker) leads(ctx context.Context, t *TripAnswer, state string) error {
	leads, err := a.Definition.Leads(t.to, func(place string) (any, bool, error) { return a.value(ctx, "", place) })
	switch {
	case err != nil:
		return fmt.Errorf("%s: the hosts: %w", a.Connection, err)
	case !leads:
		return a.fault(host.Broke, "its answer to %q leads to %s, which is none of the definition's hosts and no page's",
			DoTrip, said(t.to.Scheme+"://"+t.to.Host, maxTitle))
	case !t.holds(state):
		return a.fault(host.Broke, "its answer to %q leaves out the state, without which nobody comes back", DoTrip)
	}
	return nil
}

// holds reports whether state goes with them.
func (t *TripAnswer) holds(state string) bool {
	if strings.Contains(t.to.String(), state) {
		return true
	}
	if t.Send != nil {
		for _, v := range t.Send.Fields {
			if strings.Contains(v, state) {
				return true
			}
		}
	}
	return false
}

// TripBack has the program see what came of agent's trip. query is what stands in the
// address the person came back to. keep seals what the program brings, once stands has said
// of the answer that it is in that the person may still have it kept. Nil asks nobody.
func (a *Asker) TripBack(ctx context.Context, trip string, agent Member, query url.Values,
	stands func(ctx context.Context) error, keep Keeper) (*TripBackAnswer, error) {

	asked, err := a.question(ctx, DoTripBack, tripBackWithin)
	if err != nil {
		return nil, err
	}
	q := TripBackQuestion{Question: asked, Addresses: a.addresses(agent.Handle), Trip: trip, Query: map[string]string{}}
	if q.Agent, err = a.member(ctx, agent); err != nil {
		return nil, err
	}
	var codes []string
	for name, all := range query {
		if name != "state" && len(all) == 1 {
			q.Query[name] = all[0]
		}
		for _, v := range all {
			if len(v) >= shortest {
				codes = append(codes, v, url.PathEscape(v), url.QueryEscape(v)) // as an address has it
			}
		}
	}
	may := allowed{
		agents: []string{agent.Handle}, writes: true, records: true, keep: keep, stands: stands, within: tripBackWithin,
		unsaid: redact.NewKnown(codes, math.MaxInt),
	}
	answer := &TripBackAnswer{from: trip}
	if err := a.ask(ctx, DoTripBack, may, q, answer); err != nil {
		return nil, err
	}
	return answer, nil
}

func (t *TripAnswer) judge(*module.Definition) error {
	switch {
	case t.Refused != nil && t.Open == "" && t.Send == nil:
		return t.Refused.judge()
	case t.Refused != nil, (t.Open == "") == (t.Send == nil):
		return errors.New("must say one of open, send and refused")
	}
	// THE BROWSER GETS THE ADDRESS THAT WAS READ HERE, and not the text of it, which it
	// might read as another.
	at := &t.Open
	if t.Send != nil {
		if err := t.Send.judge(); err != nil {
			return err
		}
		at = &t.Send.URL
	}
	u, err := url.Parse(*at)
	if err != nil || len(*at) > maxTripAddress || u.Host == "" || u.User != nil || t.Send != nil && u.Fragment != "" {
		return fmt.Errorf("leads to no address of a page, of %d characters at most", maxTripAddress)
	}
	t.to, *at = u, u.String()
	return nil
}

func (f *Form) judge() error {
	size := 0
	for name, v := range f.Fields {
		if name == "" {
			return errors.New("has a field without a name in its form")
		}
		size += len(name) + len(v)
	}
	if len(f.Fields) == 0 || len(f.Fields) > maxFormFields || size > maxForm {
		return fmt.Errorf("must have 1 to %d fields in its form, of %d KB at most", maxFormFields, maxForm>>10)
	}
	return nil
}

func (t *TripBackAnswer) judge(d *module.Definition) error {
	at := func(name string) int {
		return slices.IndexFunc(d.Trips(), func(t module.Trip) bool { return t.Name == name })
	}
	switch {
	case t.Refused != nil && t.Then != "":
		return errors.New("leads on and is refused at once")
	case t.Refused != nil:
		return t.Refused.judge()
	case t.Then != "" && at(t.Then) <= at(t.from):
		// ONLY EVER DOWN THE FILE, so that nobody is sent in a circle.
		return fmt.Errorf("leads on to %q, which is no trip that the file has after %q", said(t.Then, maxTitle), t.from)
	}
	return nil
}
