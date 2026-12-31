// Package trips sends a person to an app and takes them back, for an agent's account at a
// connected module whose program asks for it (internal/module's Trip): an app made from what
// the program wrote, or an install approved.
//
//	POST /setup/integrations/{kind}/access/seats/{handle}/{lane}/trip   the button (internal/api/setupapi)
//	GET  /trips/{connection}/go?state=…       sends them on, to where the program says
//	GET  /trips/{connection}?state=…&code=…   takes them back, and has the program see to it
//
// # One landing for every module
//
// An app is made with the address it sends people back to, so that is one for each
// connection and the same for all of its agents and trips. What tells them apart comes back
// in the query, as the state. The pages are on the dashboard's own listener, never on the
// public one: they act for whoever is signed in there, and the session is that host's.
//
// # Who may land
//
// A STATE IS GOOD ONCE, FOR TEN MINUTES, for the person, the agent, the connection and the
// trip it was made for, and while the session stands that they set out in. Those are in it,
// sealed under the fleet's keyring, since it passes through the app, a browser's history and
// the logs of whatever is in between. That it was handed out and that it was used are kept in
// the coordination store, so any node lands what another sent out.
//
// THE STORE KNOWS IT BY ALL THAT IT SAYS, not by its id. The keyring goes on opening what a key
// sealed that has since got out, so whoever has that key could put the session that they have
// now into a state that was handed out in one that ended.
//
// One that is forged, over, used, somebody else's or of another connection gets one answer,
// which is to begin again in Crewlet: anything more would tell a stranger which it was. Nothing
// of it reaches the program.
//
// The person is whoever the session says it is, never whoever the state names. So a link that
// leaked is of no use to anybody else, and a person who is sent one with an app of somebody
// else's in it lands nowhere. Whoever had got into their account could make one of theirs, and
// that ends as they are signed out. What the button asked of them is asked again here, but for how
// recently they proved who they are: a state is made only for somebody who just had, and lasts
// for less than most take to make an app twice.
//
// WHOEVER COMES BACK WITHOUT ANY STATE HAS DONE NOTHING WRONG. An app may hand one on from some of
// its pages and not from others, and send people here after every later change of theirs. There is
// nothing to take over then, so a plain page says how to have the agent's row look again. Anybody
// may read it: it asks for no session, and doesn't say whether there is such a connection.
//
// # What is spent, and when
//
// THE STATE IS USED UP BEFORE THE PROGRAM IS ASKED, and only once everything else is in order:
// who it is, what they may do, and that the agent is still there. A page that can't tell one of
// those now uses up nothing, so it can be opened again. From there on the person closing the
// tab, or a proxy that waits no longer, ends nothing: what the app hands out once is being
// sealed.
//
// # What is said and what is not
//
// What came back in the address is as good as a password for a while. It is never logged and
// never shown, and neither is where a person was sent, which has the state in it. The form that
// a person sends from here goes to that one address: the page's policy names no other.
package trips

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/secrets"
)

var log = logging.Get("api.trips")

const (
	// lasts is how long a state is good for: to read a page of the app's, sign in there and
	// press a button.
	lasts = 10 * time.Minute

	// keptFor is how long the coordination store knows of a state. It is honoured until the
	// latest that its maker's clock could mean by [lasts], and what is known of it is judged on
	// the store's, which may be ahead after a failover (ADR-0201, ADR-0210). One that outlived
	// that would be good twice. A test holds it to what the store keeps.
	keptFor = lasts + 4*fleettime.WindowClockErr + 2*objstore.AssumedClockSkew

	// stateAAD keeps anything else that the keyring sealed from opening as a state.
	stateAAD = "trips/state"
)

// Trip is one agent's at one connection, by the name that the connection's module has for it.
type Trip struct {
	Connection string `json:"c"`
	Agent      string `json:"a"`
	Name       string `json:"t"`
}

// Way is where a person on a trip goes.
type Way struct {
	URL string

	// Form is what their own browser sends there, by name; nil where they just open it.
	Form map[string]string
}

// Leg is a trip that is still there to go on.
type Leg struct {
	// App is what the connection is called, Agent whom it is for, and Button the words on what
	// they pressed.
	App, Agent, Button string

	// SetOut is where somebody goes who leaves now, with state to come back with. An
	// [*seataccess.Refusal] says why nobody can.
	SetOut func(ctx context.Context, state string) (Way, error)

	// CameBack sees to what somebody came back with, as by, for as long as the session that
	// they set out in stands, and has the agent's account looked at again. Then is the trip
	// that they go on with at once, empty for none. An [*seataccess.Refusal] says why nothing
	// came of it.
	CameBack func(ctx context.Context, query url.Values, by iam.Actor, session string) (then string, err error)
}

// Claims is where it is kept which states were handed out and which were used, the first
// claim of a key winning: the fleet's ([coord.SpendClaims]). ONE THAT CAN'T ANSWER lets
// nobody through, since it has not said that a state is unused.
type Claims interface {
	ClaimSpend(ctx context.Context, key string, ttl time.Duration) (bool, error)
	SpendClaimed(ctx context.Context, key string) (bool, error)
	ReleaseSpend(ctx context.Context, key string) error
}

// Options wire the pages. All of them are required but Base.
type Options struct {
	// Leg is t as the company stands now. That nobody can go on it any more is an
	// [*seataccess.Refusal]. Any other error is this node's, which can't tell.
	Leg func(ctx context.Context, t Trip) (Leg, error)

	// Cipher is the fleet's keyring, and Claims and FleetTime are the fleet's as well.
	Cipher    secrets.Cipher
	Claims    Claims
	FleetTime fleettime.Clock

	// Guard decides what a person may do, as it does at the button.
	Guard authz.Guard

	// Stands is whether the session called name still lets its person in, on rows that hold
	// every end there is. An error is this node's, which can't tell.
	Stands func(ctx context.Context, name string) (bool, error)

	// Base is where a person reaches this deployment (`api.external_url`), without its
	// trailing slash. Without one nobody sets out, which the button sees to.
	Base string
}

// Pages are the two pages of a trip.
type Pages struct {
	Options
}

// New are the pages, or what they lack.
func New(o Options) (*Pages, error) {
	if o.Leg == nil || o.Cipher == nil || o.Claims == nil || o.Guard == nil || o.Stands == nil || o.FleetTime.IsZero() {
		return nil, errors.New("trips: Options needs all but Base")
	}
	// WITHIN A CAP, so that what is known of a state outlives it ([keptFor]).
	o.FleetTime = o.FleetTime.WithinAtMost(fleettime.WindowClockErr)
	return &Pages{Options: o}, nil
}

// state is what goes to the app with a person and comes back with them.
type state struct {
	Trip

	// ID tells it from any other that says the same.
	ID     string    `json:"i"`
	Person uuid.UUID `json:"p"`

	// Session is the one that they set out in, by its name.
	Session string             `json:"s"`
	Expires fleettime.Deadline `json:"e"`

	// known is what the coordination store knows it by: a digest of all of that as it was
	// sealed. NEVER OF THE SEALED TEXT: the same can be sealed again, and each would be good once.
	known string
}

// The two things that are kept of a state.
func (s state) handedOut() string { return "trip|out|" + s.known }
func (s state) usedUp() string    { return "trip|used|" + s.known }

// knownAs is the digest of what a state says.
func knownAs(says string) string {
	sum := sha256.Sum256([]byte(says))
	return hex.EncodeToString(sum[:])
}

// Start is the page that person leaves on t from, for them alone, once, and while the session
// stands that they are in now.
func (p *Pages) Start(ctx context.Context, t Trip, person iam.Principal) (string, error) {
	s := state{Trip: t, ID: rand.Text(), Person: person.ID, Session: person.Via, Expires: p.FleetTime.DeadlineIn(lasts)}
	body, err := json.Marshal(s)
	if err != nil {
		return "", fmt.Errorf("trips: %w", err)
	}
	s.known = knownAs(string(body))
	sealed, err := p.Cipher.Encrypt(string(body), stateAAD)
	if err != nil {
		return "", fmt.Errorf("trips: seal a state: %w", err)
	}
	first, err := p.Claims.ClaimSpend(ctx, s.handedOut(), keptFor)
	switch {
	case err != nil:
		return "", fmt.Errorf("trips: record a state: %w", err)
	case !first:
		return "", errors.New("trips: a new state was handed out before")
	}
	return p.Base + auth.TripStart(t.Connection) + "?state=" + base64.RawURLEncoding.EncodeToString([]byte(sealed)), nil
}

// open reads text as a state of person's at connection that has time left. What is wrong with
// any other is for the log.
func (p *Pages) open(text, connection string, person uuid.UUID) (state, error) {
	var s state
	sealed, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil {
		return s, errors.New("it is no state")
	}
	body, err := p.Cipher.Decrypt(string(sealed), stateAAD)
	if err != nil {
		return s, errors.New("nobody here made it")
	}
	if err := json.Unmarshal([]byte(body), &s); err != nil {
		return s, errors.New("it does not read as a state")
	}
	s.known = knownAs(body)
	switch {
	case slices.Contains([]string{s.ID, s.Agent, s.Name}, ""):
		return s, errors.New("it names no trip")
	case s.Expires.Passed(p.FleetTime):
		return s, errors.New("its time is over")
	case s.Person != person:
		return s, errors.New("it is somebody else's")
	case s.Connection != connection:
		return s, errors.New("it is of another connection")
	}
	return s, nil
}

// use uses s up, and reports whether it was good still: handed out by this fleet, and not
// used before.
func (p *Pages) use(ctx context.Context, s state) (bool, error) {
	// USED UP FIRST, so that of two who bring it at once one is out whatever comes next.
	first, err := p.Claims.ClaimSpend(ctx, s.usedUp(), keptFor)
	if err != nil {
		return false, fmt.Errorf("trips: use up a state: %w", err)
	}
	if !first {
		return false, nil
	}
	known, err := p.Claims.SpendClaimed(ctx, s.handedOut())
	if err != nil {
		return false, errors.Join(fmt.Errorf("trips: look up a state: %w", err), p.Claims.ReleaseSpend(ctx, s.usedUp()))
	}
	return known, nil
}
