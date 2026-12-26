package engine

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// tokenDirectory is a data node's identity directory as a request's bearer
// reads it: one machine token's row under its id, one machine bound under its
// login, the vouch of the node holding them — or a directory that cannot be
// read.
type tokenDirectory struct {
	token credential.TokenRow
	bound iamdomain.Sighting
	vouch iamdomain.Vouch
	err   error

	// session answers one session's facts, and nil answers the zero facts.
	session func(lineage, person string) session.Identity

	// standing is what a named session's holder reads, and through where the
	// rows are current to.
	standing iamdomain.HeldSession
	through  iamdomain.Through

	// holder is who holds the one seat it names, and nil answers nobody.
	holder *iamdomain.Requester

	// signIn answers a sign-in's look-up, and nil answers nobody.
	signIn func(ctx context.Context, login string) (iamdomain.SignIn, error)

	// byIssuer is [tokenDirectory.signIn] for an issuer's account.
	byIssuer func(ctx context.Context, blind string, end uint64) (iamdomain.IssuerSignIn, error)
}

func (d tokenDirectory) SignInByIssuer(ctx context.Context, blind string, end uint64) (iamdomain.IssuerSignIn, error) {
	if d.err != nil || d.byIssuer == nil {
		return iamdomain.IssuerSignIn{Through: d.through, Vouch: d.vouch}, d.err
	}
	return d.byIssuer(ctx, blind, end)
}

func (d tokenDirectory) SignIn(ctx context.Context, login, _ string) (iamdomain.SignIn, error) {
	if d.err != nil || d.signIn == nil {
		return iamdomain.SignIn{Lag: d.vouch.Lag}, d.err
	}
	return d.signIn(ctx, login)
}

func (d tokenDirectory) Through() iamdomain.Through { return d.through }

func (d tokenDirectory) SessionStanding(context.Context, string, uint64) (iamdomain.HeldSession, error) {
	return d.standing, d.err
}

func (d tokenDirectory) Resolve(_ context.Context, lineage, person string) (session.Identity, error) {
	if d.err != nil || d.session == nil {
		return session.Identity{}, d.err
	}
	return d.session(lineage, person), nil
}

func (d tokenDirectory) PersonByLoginVouched(_ context.Context, login string) (
	iamdomain.Sighting, iamdomain.Vouch, error) {

	if d.err != nil {
		return iamdomain.Sighting{}, iamdomain.Vouch{}, d.err
	}
	if login != d.bound.Login {
		return iamdomain.Sighting{}, d.vouch, nil
	}
	return d.bound, d.vouch, nil
}

func (d tokenDirectory) SeatHoldersHeld(ctx context.Context) ([]iamdomain.SeatHolder, error) {
	return d.SeatHolders(ctx)
}

func (d tokenDirectory) SeatHolders(context.Context) ([]iamdomain.SeatHolder, error) {
	return nil, d.err
}

func (d tokenDirectory) Requester(_ context.Context, seat string) (iamdomain.Requester, bool, error) {
	if d.err != nil || d.holder == nil || d.holder.Seat != seat {
		return iamdomain.Requester{Vouch: d.vouch}, false, d.err
	}
	held := *d.holder
	held.Vouch = d.vouch
	return held, true, nil
}

func (d tokenDirectory) MachineToken(_ context.Context, id string) (credential.TokenRow, error) {
	if d.err != nil {
		return credential.TokenRow{}, d.err
	}
	if id != routedTokenID {
		return credential.TokenRow{Applied: d.token.Applied}, nil
	}
	return d.token, nil
}

// directoryCopy is a data node's copy serving whichever identity directory a
// case hands it — none at all for the zero copy — and ending sessions through
// ends, where the case hands it that.
type directoryCopy struct {
	mu     sync.Mutex
	dir    estate.IdentityReader
	ends   estate.IdentityEnder
	opens  estate.IdentityOpener
	people estate.PeopleReader

	changes estate.PeopleChanger
}

func (c *directoryCopy) changeBy(changes estate.PeopleChanger) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.changes = changes
}

func (c *directoryCopy) listBy(people estate.PeopleReader) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.people = people
}

func (c *directoryCopy) openBy(opens estate.IdentityOpener) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.opens = opens
}

func (c *directoryCopy) endBy(ends estate.IdentityEnder) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ends = ends
}

func (c *directoryCopy) set(dir estate.IdentityReader) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dir = dir
}

func (c *directoryCopy) For(context.Context, string) (estate.Backend, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return estate.Backend{Identity: c.dir, Ends: c.ends, Opens: c.opens, Changes: c.changes,
		People: estate.PeopleHalf{Reader: c.people}}, true
}

// statelessWithDirectory is a node holding no data whose router asks one data
// node, data-1, serving the case's directory through the estate's own server,
// over a shared broker and under one keyring.
//
// ON A TEST'S CLOCK ALONE: a caller's question waits three seconds on that node,
// which a loaded machine outlasts, and the case reads it as gone.
func statelessWithDirectory(t *testing.T, served *directoryCopy) *Engine {
	t.Helper()
	if time.Now().Year() > 2020 {
		t.Error("a router's short wait on the machine's clock: run the case in synctest.Test")
	}
	return statelessWithDirectoryOver(t, served, func(q estate.Asker) estate.Asker { return q })
}

// statelessWithDirectoryOver is [statelessWithDirectory] whose router asks over
// what through makes of its queue. A case with a real node beside it, whose broker
// runs in no bubble, asks through [servedByNobody] or repeats an ask nobody answered.
func statelessWithDirectoryOver(t *testing.T, served estate.LocalBackends,
	through func(estate.Asker) estate.Asker) *Engine {
	t.Helper()
	broker := memory.NewBroker()
	started := func() *memory.Queue {
		q := broker.Client()
		if err := q.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
		return q
	}
	envelopes := routerEnvelopes(t)
	stop, err := estate.Serve(t.Context(), started(), estate.ServerOptions{
		Held: signedasktest.Uncounted, Incarnation: testBoot("data-1"), Local: served, Envelopes: envelopes,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
	router, err := estate.NewRouter(estate.RouterOptions{
		Self: "git-1", Queue: through(started()), Placement: oneDataNode{}, Git: noGitletNodes{},
		Session: estate.NewSession(), Timing: estate.Production(), Envelopes: envelopes,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &Engine{router: router}
}

// servedByNobody is a queue with no data node behind it, which says so at once.
func servedByNobody(estate.Asker) estate.Asker { return unservedAsker{} }

type unservedAsker struct{}

func (unservedAsker) Ask(context.Context, string, []byte, int) ([][]byte, error) {
	return nil, queue.ErrNobodyServes
}

// routedTokenID is the machine token a data node's directory holds, minted at
// position 40 with routedTokenSecret.
const (
	routedTokenID     = "018f3a9c-0000-7000-8000-0000000000f1"
	routedTokenSecret = "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0"
)

// routedNow is the instant a case checks a token at.
var routedNow = time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)

// routedToken is the row a good token is checked against: found, a token, the
// verifier its secret implies, live for a day and its owner active.
func routedToken() credential.TokenRow {
	return credential.TokenRow{
		Applied: 50, Found: true, IsToken: true,
		Verifier:  credential.TokenVerifier(routedTokenID, routedTokenSecret),
		ExpiresAt: fleettime.StoredDeadline(routedNow.Add(24 * time.Hour)),
		Grants:    []iam.Grant{iam.GrantWorklet},
		Epoch:     2,
		Owner: credential.TokenOwner{
			Found: true, ID: "018f3a9c-0000-7000-8000-00000000a11c", Kind: iam.KindPerson,
			Stage: iam.StageActive, Login: "sarah.chen", Grants: []iam.Grant{iam.GrantWorklet},
			Epoch: 2,
		},
	}
}

// A MACHINE TOKEN RESOLVES ON A NODE WITHOUT DATA, from a data node's rows asked
// through the estate's router, and a node that cannot say says so. A good
// token's row comes back with the stored verifier confirmed and checks valid; a
// wrong secret's comes back with none and is refused, as on a data node. A
// directory the data node cannot read, or none, is an ERROR (the unknown arm,
// a 503), never the zero row, which reads as "no such token". Mutation: read a
// router error as the zero row and no error, and the last two cases fail.
func TestAMachineTokenResolvesOnANodeWithoutData(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		served := &directoryCopy{}
		e := statelessWithDirectory(t, served)
		stored := routedToken()
		served.set(tokenDirectory{token: stored})
		presented := credential.Token{ID: routedTokenID, Position: 40, Secret: routedTokenSecret}

		row, err := e.MachineToken(t.Context(), presented)
		if err != nil {
			t.Fatalf("a good token on a node without data: %v", err)
		}
		if row.Verifier != stored.Verifier {
			t.Fatalf("the row came back with verifier %q, want the stored one confirmed",
				row.Verifier)
		}
		if check := credential.CheckToken(presented, row, fleettime.New(func() time.Time { return routedNow }, nil), statelog.StallGrace); check.Answer !=
			credential.TokenValid {
			t.Fatalf("a good token checked %s (%s), want valid", check.Answer, check.Detail)
		}

		wrong := presented
		wrong.Secret = strings.Repeat("ab", credential.TokenBytes)
		row, err = e.MachineToken(t.Context(), wrong)
		if err != nil || row.Verifier != "" {
			t.Fatalf("a wrong secret = (verifier %q, %v), want the row and no verifier",
				row.Verifier, err)
		}
		if check := credential.CheckToken(wrong, row, fleettime.New(func() time.Time { return routedNow }, nil), statelog.StallGrace); check.Answer !=
			credential.TokenRefused {
			t.Fatalf("a wrong secret checked %s, want refused", check.Answer)
		}

		for name, dir := range map[string]estate.IdentityReader{
			"a directory the data node cannot read": tokenDirectory{err: errors.New("the replicated estate is not open")},
			"a data node holding no directory":      nil,
		} {
			served.set(dir)
			row, err = e.MachineToken(t.Context(), presented)
			if err == nil {
				t.Errorf("%s answered %+v and no error, so a node that cannot say is read "+
					"as one that said", name, row)
				continue
			}
			if !reflect.DeepEqual(row, credential.TokenRow{}) {
				t.Errorf("%s answered a row beside its error: %+v", name, row)
			}
		}
	})
}

// A TIER A TOKEN'S BINDING RESOLVES ON A NODE WITHOUT DATA, weighed as a data
// node weighs its own: a data node's row for the token's login binds its seat,
// a bound row it cannot vouch for is refused in the widening direction, and an
// unreadable directory is unknown. Mutation: answer errNoDirectory on an engine
// without a core and the first case fails; skip boundRowOf's vouch and the
// second does.
func TestATierATokensBindingResolvesOnANodeWithoutData(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		served := &directoryCopy{}
		e := statelessWithDirectory(t, served)

		served.set(tokenDirectory{bound: boundMachine()})
		row, err := e.BoundSeat(t.Context(), "token:ops")
		if err != nil || !row.Found || row.Seat != "platform-lead" {
			t.Fatalf("a bound token on a node without data = (%+v, %v), want its seat", row, err)
		}

		served.set(tokenDirectory{bound: boundMachine(),
			vouch: iamdomain.Vouch{Lag: statelog.StallGrace + time.Second}})
		row, err = e.BoundSeat(t.Context(), "token:ops")
		if err == nil || row.Found {
			t.Fatalf("a binding the data node cannot vouch for = (%+v, %v), want unknown", row, err)
		}

		served.set(tokenDirectory{err: errors.New("disk")})
		row, err = e.BoundSeat(t.Context(), "token:ops")
		if err == nil || row.Found {
			t.Fatalf("a directory the data node cannot read = (%+v, %v), want unknown", row, err)
		}
	})
}

// A NODE THAT CAN READ NO DIRECTORY CANNOT SAY: a nil engine, one with neither
// a core nor a router, and a DATA node whose core is not up yet, for which a
// peer's answer must not stand in for the rows it is about to apply. Each
// answers errNoDirectory, which the guard turns into 503.
func TestAnEngineThatCanReadNoDirectoryCannotSayWhoseTokenItIs(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		served := &directoryCopy{}
		served.set(tokenDirectory{token: routedToken(), bound: boundMachine()})
		routed := statelessWithDirectory(t, served)
		presented := credential.Token{ID: routedTokenID, Position: 40, Secret: routedTokenSecret}
		var none *Engine
		for name, e := range map[string]*Engine{
			"a nil engine":                     none,
			"an engine with no core or router": {},
			"a data node whose core is not up": {router: routed.router, local: &localEstate{}},
		} {
			if _, err := e.MachineToken(t.Context(), presented); !errors.Is(err, errNoDirectory) {
				t.Errorf("%s: MachineToken = %v, want %v", name, err, errNoDirectory)
			}
			if _, err := e.BoundSeat(t.Context(), "token:ops"); !errors.Is(err, errNoDirectory) {
				t.Errorf("%s: BoundSeat = %v, want %v", name, err, errNoDirectory)
			}
		}
	})
}
