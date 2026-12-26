package estate

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// ranChange is one change a data node ran.
type ranChange struct {
	what   string
	by     ChangeAuthor
	change any
}

// changer is a data node that makes every change alike, recording each it ran.
type changer struct {
	mu  sync.Mutex
	ran []ranChange
	err error
}

func (c *changer) end(what string, by ChangeAuthor, in any) (iamdomain.Ended, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ran = append(c.ran, ranChange{what, by, in})
	if c.err != nil {
		return iamdomain.Ended{}, c.err
	}
	return endedAt, nil
}

func (c *changer) calls() []ranChange {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.ran)
}

func (c *changer) EndSessions(_ context.Context, by ChangeAuthor, in PeopleChange) (iamdomain.Ended, error) {
	return c.end("end sessions", by, in)
}

func (c *changer) EndEveryone(_ context.Context, by ChangeAuthor, in PeopleChange) (iamdomain.Ended, error) {
	return c.end("end everyone", by, in)
}

func (c *changer) Suspend(_ context.Context, by ChangeAuthor, in PeopleChange) (iamdomain.Ended, error) {
	return c.end("suspend", by, in)
}

func (c *changer) Remove(_ context.Context, by ChangeAuthor, in PeopleChange) (iamdomain.Ended, error) {
	return c.end("remove", by, in)
}

func (c *changer) RevokeCredential(_ context.Context, by ChangeAuthor, in PeopleChange) (
	iamdomain.CredentialRevoked, error) {
	ended, err := c.end("revoke", by, in)
	return iamdomain.CredentialRevoked{Result: ended.Result}, err
}

func (c *changer) RemoveIssuerLink(_ context.Context, by ChangeAuthor, in PeopleChange) (iamdomain.Ended, error) {
	return c.end("unlink", by, in)
}

func (c *changer) CancelInvitation(_ context.Context, by ChangeAuthor, in PeopleChange) (iamdomain.Ended, error) {
	return c.end("cancel", by, in)
}

func (c *changer) Reactivate(_ context.Context, by ChangeAuthor, in PeopleChange) (iamdomain.Ended, error) {
	return c.end("reactivate", by, in)
}

func (c *changer) SetGrants(_ context.Context, by ChangeAuthor, in GrantsChange) (iamdomain.Ended, error) {
	return c.end("set grants", by, in)
}

func (c *changer) SetIdentity(_ context.Context, by ChangeAuthor, in iamdomain.IdentityEdit) (iamdomain.Ended, error) {
	return c.end("set identity", by, in)
}

func (c *changer) ResetSecondFactor(_ context.Context, by ChangeAuthor, in PeopleChange) (iamdomain.Ended, error) {
	return c.end("reset factor", by, in)
}

func (c *changer) IssuePasswordLink(_ context.Context, by ChangeAuthor, in iamdomain.PasswordLinkIssue) (
	iamdomain.Ended, error) {
	return c.end("password link", by, in)
}

func (c *changer) Invite(_ context.Context, by ChangeAuthor, in iamdomain.SealedInvitation) (
	iamdomain.InvitedSealed, error) {
	ended, err := c.end("invite", by, in)
	return iamdomain.InvitedSealed{Result: ended.Result, ID: in.ID, ExpiresAt: in.ExpiresAt}, err
}

func (c *changer) CreatePerson(_ context.Context, by ChangeAuthor, in iamdomain.SealedCreation) (
	iamdomain.CreatedSealed, error) {
	ended, err := c.end("create", by, in)
	return iamdomain.CreatedSealed{Result: ended.Result, LinkExpiresAt: in.Link.ExpiresAt, LinkClosed: true}, err
}

func (c *changer) ChangePassword(_ context.Context, by ChangeAuthor, in iamdomain.OwnPassword) (iamdomain.Ended, error) {
	return c.end("own password", by, in)
}

func (c *changer) EnrolAuthenticator(_ context.Context, by ChangeAuthor, in iamdomain.AuthenticatorEnrolment) (
	iamdomain.Ended, error) {
	return c.end("own authenticator", by, in)
}

func (c *changer) ReplaceRecoveryCodes(_ context.Context, by ChangeAuthor, in iamdomain.RecoveryCodes) (
	iamdomain.Ended, error) {
	return c.end("own recovery codes", by, in)
}

func (c *changer) LinkIssuer(_ context.Context, by ChangeAuthor, in iamdomain.IssuerLinkEdit) (iamdomain.Ended, error) {
	return c.end("own link", by, in)
}

func (c *changer) MintToken(_ context.Context, by ChangeAuthor, in iamdomain.TokenMint) (iamdomain.TokenMinted, error) {
	ended, err := c.end("own token", by, in)
	return iamdomain.TokenMinted{Result: ended.Result, Grants: in.Grants, ExpiresAt: linkUntil, Epoch: 3, Generation: 2}, err
}

// anAdministrator is who asks in these cases, admitted on rows through 50.
var anAdministrator = ChangeAuthor{Credential: iam.SessionName(sessionLineage),
	AsOf:  iam.RowsAt{Position: uint64(peopleAt(50).At.Packed()), Log: peopleLog},
	Admin: iam.AdminServe, StepUp: 15 * time.Minute,
	Token: "ci", TokenGrants: []iam.Grant{iam.GrantAdmin}}

var aChange = PeopleChange{Target: "p-1", Owner: "p-2", Reason: "left the company", OpID: "op-1"}

// asked is one change as the asking node makes it.
type asked struct {
	change any
	ask    func(Changes, context.Context) (statelog.Result, error)
}

func ends(ask func(Changes, context.Context, PeopleChange) (iamdomain.Ended, error)) asked {
	return asked{aChange, func(x Changes, ctx context.Context) (statelog.Result, error) {
		r, err := ask(x, ctx, aChange)
		return r.Result, err
	}}
}

// ownEnds is one change somebody makes to their own account, whose answer says at
// which epoch it stands.
func ownEnds[C any](ask func(Changes, context.Context, C) (iamdomain.Ended, error), c C) asked {
	return asked{c, func(x Changes, ctx context.Context) (statelog.Result, error) {
		r, err := ask(x, ctx, c)
		if err == nil && r != endedAt {
			err = fmt.Errorf("answered as %+v", r)
		}
		return r.Result, err
	}}
}

// linkUntil is when the links of these cases stop opening.
var linkUntil = fleettime.StoredDeadline(time.Unix(9000, 0).UTC())

var (
	aGrantsChange = GrantsChange{Person: "p-1", Reason: "their new role", OpID: "op-1", Grants: iamdomain.GrantsEdit{
		Set: &[]iam.Grant{}, Add: []iam.Grant{iam.GrantWorklet}, Remove: []iam.Grant{iam.GrantAdmin}},
		NameSealed: "a name"}
	aLogin, noSeat = "jane.smith", ""
	aMove          = iamdomain.IdentityEdit{PersonID: "p-1", Login: &aLogin, Seat: &noSeat, OpID: "op-1", Reason: "married"}
	aPasswordLink  = iamdomain.PasswordLinkIssue{PersonID: "p-1", CredentialID: "c-1", Verifier: "check", ExpiresAt: linkUntil,
		OpID: "op-1", Reason: "forgotten"}
	anInvitation = iamdomain.SealedInvitation{ID: "i-1", EmailBlind: "blind", EmailSealed: "sealed", Verifier: "check",
		Seat: "jane", Grants: []iam.Grant{iam.GrantWorklet}, ExpiresAt: linkUntil, OpID: "op-1", Reason: "hired"}
	aCreation = iamdomain.SealedCreation{PersonID: "p-9", Kind: iam.KindPerson, Stage: iam.StageActive,
		NameSealed: "a name", EmailSealed: "an address", EmailBlind: "blind", Login: "jane.doe", Seat: "jane",
		Grants: []iam.Grant{iam.GrantWorklet}, OpID: "op-1", Reason: "hired", Link: &iamdomain.Credential{
			V: iamdomain.DocumentVersion, ID: "c-1", Method: iamdomain.MethodReset, Verifier: "check", ExpiresAt: linkUntil}}

	aPassword = iamdomain.OwnPassword{PersonID: "p-1", Proved: "c-1", CredentialID: "c-2", Verifier: "sealed",
		OpID: "op-1", Reason: "their own"}
	anAuthenticator = iamdomain.AuthenticatorEnrolment{PersonID: "p-1", CredentialID: "c-3", SealedSeed: "sealed",
		Step: 7, FirstFactor: true, OpID: "op-1", Reason: "their own"}
	recoveryCodes = iamdomain.RecoveryCodes{PersonID: "p-1", CredentialID: "c-4", Verifiers: []string{"one", "two"},
		OpID: "op-1", Reason: "their own"}
	aLink  = iamdomain.IssuerLinkEdit{PersonID: "p-1", Issuer: "blind", OpID: "op-1", Reason: "their own"}
	aToken = iamdomain.TokenMint{PersonID: "p-1", ID: "c-5", Verifier: "check", Label: "laptop",
		Grants: []iam.Grant{}, Lifetime: 90 * time.Minute, OpID: "op-1", Reason: "their own"}
)

// everyChange is each change as the asking node makes it, by the name [changer]
// records it under.
var everyChange = map[string]asked{
	"end sessions":  ends(Changes.EndSessions),
	"end everyone":  ends(Changes.EndEveryone),
	"suspend":       ends(Changes.Suspend),
	"remove":        ends(Changes.Remove),
	"unlink":        ends(Changes.RemoveIssuerLink),
	"cancel":        ends(Changes.CancelInvitation),
	"reactivate":    ends(Changes.Reactivate),
	"reset factor":  ends(Changes.ResetSecondFactor),
	"set identity":  ownEnds(Changes.SetIdentity, aMove),
	"password link": ownEnds(Changes.IssuePasswordLink, aPasswordLink),
	"revoke": {aChange, func(x Changes, ctx context.Context) (statelog.Result, error) {
		r, err := x.RevokeCredential(ctx, aChange)
		return r.Result, err
	}},
	"set grants": {aGrantsChange, func(x Changes, ctx context.Context) (statelog.Result, error) {
		r, err := x.SetGrants(ctx, aGrantsChange)
		return r.Result, err
	}},
	"invite": {anInvitation, func(x Changes, ctx context.Context) (statelog.Result, error) {
		r, err := x.Invite(ctx, anInvitation)
		if err == nil && (r.ID != anInvitation.ID || r.ExpiresAt != linkUntil) {
			err = fmt.Errorf("answered as %+v", r)
		}
		return r.Result, err
	}},
	"create": {aCreation, func(x Changes, ctx context.Context) (statelog.Result, error) {
		r, err := x.CreatePerson(ctx, aCreation)
		if err == nil && (r.LinkExpiresAt != linkUntil || !r.LinkClosed) {
			err = fmt.Errorf("answered as %+v", r)
		}
		return r.Result, err
	}},
	"own password":       ownEnds(Changes.ChangePassword, aPassword),
	"own authenticator":  ownEnds(Changes.EnrolAuthenticator, anAuthenticator),
	"own recovery codes": ownEnds(Changes.ReplaceRecoveryCodes, recoveryCodes),
	"own link":           ownEnds(Changes.LinkIssuer, aLink),
	"own token": {aToken, func(x Changes, ctx context.Context) (statelog.Result, error) {
		r, err := x.MintToken(ctx, aToken)
		if err == nil && (r.ExpiresAt != linkUntil || r.Epoch != 3 || r.Generation != 2 || r.Grants == nil) {
			err = fmt.Errorf("answered as %+v", r)
		}
		return r.Result, err
	}},
}

// EVERY CHANGE CROSSES WHOLE, AS ITSELF: who asks, under which settings, and what
// for reach the node that makes it, and its answer raises the asking node's floor.
// One that names no credential, or no posture to judge it under, is asked of
// nobody.
//
// Mutations: declare one with another's method; drop the author from changeArgs;
// drop Observe from askChange; drop refusedBeforeAsking.
func TestAChangeToPeopleCrossesWithWhoAsksForIt(t *testing.T) {
	t.Parallel()
	for name, one := range everyChange {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				f := newFleet(t, "data-a")
				run := &changer{}
				f.nodes["data-a"].set(func(n *fakeNode) {
					n.peopleChanges, n.people = run, &peopleRows{through: peopleAt(50)}
				})
				got, err := one.ask(f.client.Changes(anAdministrator, peopleAt(50)), t.Context())
				if err != nil || got != endedAt.Result {
					t.Fatalf("the change = %+v, %v, want %+v", got, err, endedAt.Result)
				}
				if ran := run.calls(); len(ran) != 1 ||
					!reflect.DeepEqual(ran[0], ranChange{name, anAdministrator, one.change}) {
					t.Errorf("the data node ran %+v, want %s once as asked", ran, name)
				}
				floors := f.client.floorsFor(opPeopleRemove.spec)
				if len(floors) != 1 || floors[0] != endedAt.Result.Position {
					t.Errorf("the next request is served at %v, want %v", floors, endedAt.Result.Position)
				}
				nameless, unset := anAdministrator, anAdministrator
				nameless.Credential, unset.Admin = "", ""
				for what, by := range map[string]ChangeAuthor{"no credential": nameless, "no posture": unset} {
					if _, err := one.ask(f.client.Changes(by, peopleAt(50)), t.Context()); err == nil ||
						len(run.calls()) != 1 {
						t.Errorf("a change naming %s = %v and ran %d times, want it refused here", what, err,
							len(run.calls())-1)
					}
				}
			})
		})
	}
}

// A NODE'S REFUSAL IS THE ANSWER ONCE NO OTHER NODE MAKES THE CHANGE. Rows as old
// as the asking node's may lack a permission given since, so the next is asked;
// rows that are newer have the last word, and raise the floor the caller is
// judged at next; and beside a node that was sent it and said nothing, a refusal
// is no answer, since that one may have made it, whichever of the two was asked first.
//
// Mutations: drop refusedOnRows from unvouched, and the next node is never asked;
// hold a refusal on newer rows back too; drop the arm of heldAnswer, and the
// silent node's change is called refused.
func TestARefusedChangeIsAskedOfTheNextNode(t *testing.T) {
	t.Parallel()
	missing := func(newer bool) *authz.Refused {
		return &authz.Refused{Reason: authz.ReasonNoGrant, Grants: []iam.Grant{iam.GrantAdmin}, Newer: newer,
			Rows: iam.RowsAt{Position: uint64(peopleAt(90).At.Packed()), Log: peopleLog}}
	}
	behind := &statelog.Unavailable{Reason: statelog.ReasonBehind}
	refused := func(newer bool) func(error) bool {
		return func(err error) bool {
			var got *authz.Refused
			return errors.As(err, &got) && reflect.DeepEqual(got, missing(newer))
		}
	}
	for name, tc := range map[string]struct {
		first, next error
		silent      bool
		lost        bool
		asked       bool
		want        func(error) bool
		floor       uint64
	}{
		"the next makes it":  {first: missing(false), asked: true, want: func(err error) bool { return err == nil }, floor: 70},
		"both refuse":        {first: missing(false), next: missing(false), asked: true, want: refused(false)},
		"the next can't say": {first: missing(false), next: behind, asked: true, want: refused(false)},
		"a refusal on newer": {first: missing(true), want: refused(true), floor: 90},
		"the first said nothing": {lost: true, next: missing(true), asked: true,
			want: func(err error) bool { return errors.Is(err, ErrOutcomeUnknown) }},
		"the first said nothing, the next made it": {lost: true, asked: true,
			want: func(err error) bool { return err == nil }, floor: 70},
		"the first said nothing, the next wrote what it can't read": {lost: true, asked: true,
			next: &iamdomain.NotReadBack{Result: endedAt.Result}, floor: 70,
			want: func(err error) bool { return errors.As(err, new(*iamdomain.NotReadBack)) }},
		"the next says nothing": {first: missing(false), silent: true, want: func(err error) bool { return errors.Is(err, ErrOutcomeUnknown) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				f := newFleet(t, "data-a", "data-b")
				_, first := f.first(t, f.client)
				next := &changer{err: tc.next}
				first.set(func(n *fakeNode) {
					n.peopleChanges, n.people = &changer{err: tc.first}, &peopleRows{through: peopleAt(50)}
					n.silent = tc.lost
				})
				f.other(first).set(func(n *fakeNode) {
					n.peopleChanges, n.people, n.silent = next, &peopleRows{through: peopleAt(50)}, tc.silent
				})
				ctx, cancel := context.WithTimeout(t.Context(), 2*WayInAttempt)
				defer cancel()
				_, err := f.client.Changes(anAdministrator, peopleAt(50)).Remove(ctx, aChange)
				if !tc.want(err) {
					t.Errorf("the change = %v", err)
				}
				if asked := len(next.calls()) == 1; asked != tc.asked {
					t.Errorf("the next node was asked = %v, want %v", asked, tc.asked)
				}
				var floor uint64
				if floors := f.client.floorsFor(opPeopleRemove.spec); len(floors) == 1 {
					floor = floors[0].Seq
				}
				if floor != tc.floor {
					t.Errorf("the caller is judged next on rows through %d, want %d", floor, tc.floor)
				}
			})
		})
	}
}

// NO CHANGE IS MADE ON ROWS THAT LACK WHAT THE ASKING NODE'S HOLD: they may let
// somebody act whom the asking node has seen lose the right. Mutation: drop
// holdsPeople from defineChange.
func TestAChangeIsMadeOnRowsHoldingTheAskersOwn(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		run := &changer{}
		f.nodes["data-a"].set(func(n *fakeNode) { n.peopleChanges, n.people = run, &peopleRows{through: peopleAt(49)} })
		if _, err := f.client.Changes(anAdministrator, peopleAt(50)).Suspend(t.Context(), aChange); err == nil ||
			len(run.calls()) != 0 {
			t.Errorf("a node behind the asker's rows made the change (%v, ran %d)", err, len(run.calls()))
		}
	})
}

// WHAT LANDED AND CAN'T BE READ BACK YET IS ASKED FOR AGAIN ON ROWS THAT HOLD IT:
// the answer names the record's position, and the next ask is served from there.
// Mutation: drop the NotReadBack arm of askChange.
func TestALinkNotReadBackYetIsReadWhereItLanded(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		f.nodes["data-a"].set(func(n *fakeNode) {
			n.peopleChanges = &changer{err: &iamdomain.NotReadBack{Result: endedAt.Result}}
			n.people = &peopleRows{through: peopleAt(50)}
		})
		_, err := f.client.Changes(anAdministrator, peopleAt(50)).CreatePerson(t.Context(), aCreation)
		var unread *iamdomain.NotReadBack
		if !errors.As(err, &unread) || unread.Result != endedAt.Result {
			t.Fatalf("the create = %v, want it landed and not read back", err)
		}
		if floors := f.client.floorsFor(opPeopleCreate.spec); len(floors) != 1 || floors[0] != endedAt.Result.Position {
			t.Errorf("the next ask is served at %v, want %v", floors, endedAt.Result.Position)
		}
	})
}

// A NODE OF AN OLDER BUILD, WHICH DOESN'T KNOW A CHANGE, IS PASSED OVER and never
// read as a refusal of it; with no other the change is nobody's, and nothing was
// made. Mutation: read an operation a node doesn't declare as its answer.
func TestAnOlderNodeIsPassedOverForAChange(t *testing.T) {
	t.Parallel()
	for name, one := range everyChange {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				f := newFleet(t, "data-a", "data-b")
				_, first := f.first(t, f.client)
				older, newer := &changer{}, &changer{}
				met := make(chan struct{}, 4)
				serves := func(run *changer, before bool) func(*fakeNode) {
					return func(n *fakeNode) {
						n.peopleChanges, n.people = run, &peopleRows{through: peopleAt(50)}
						if before {
							n.olderBuild = func(r request) request {
								r.Op += ".undeclared"
								met <- struct{}{}
								return r
							}
						}
					}
				}
				first.set(serves(older, true))
				f.other(first).set(serves(newer, false))
				changes := f.client.Changes(anAdministrator, peopleAt(50))
				if _, err := one.ask(changes, t.Context()); err != nil || len(newer.calls()) != 1 || len(met) != 1 {
					t.Errorf("beside a node of the older build: %v, made %d times after it was asked %d times, want once each",
						err, len(newer.calls()), len(met))
				}
				f.other(first).set(serves(older, true))
				var unserved *ErrUnserved
				if _, err := one.ask(changes, t.Context()); !errors.As(err, &unserved) || unserved.Silent() {
					t.Errorf("with both of the older build: %v, want it unserved", err)
				}
				if made := len(older.calls()); made != 0 {
					t.Errorf("a node of the older build made it %d times", made)
				}
			})
		})
	}
}

// A NAME IS SET WITH THE PERMISSIONS BESIDE IT OR NOT AT ALL: a node whose build
// doesn't know the name is passed over with both, having set neither, and takes an
// edit without one. Mutation: send the name to every node, set or not.
func TestANodeThatKnowsNoNameSetsNoPermissionsBesideOne(t *testing.T) {
	t.Parallel()
	nameless := aGrantsChange
	nameless.NameSealed = ""
	for name, tc := range map[string]struct {
		change       GrantsChange
		older, newer int
	}{
		"with a name": {aGrantsChange, 0, 1},
		"without one": {nameless, 1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				f := newFleet(t, "data-a", "data-b")
				_, first := f.first(t, f.client)
				older, newer := &changer{}, &changer{}
				first.set(func(n *fakeNode) {
					n.peopleChanges, n.people = older, &peopleRows{through: peopleAt(50)}
					n.undeclared = []string{"args.Change.NameSealed"}
				})
				f.other(first).set(func(n *fakeNode) {
					n.peopleChanges, n.people = newer, &peopleRows{through: peopleAt(50)}
				})
				if _, err := f.client.Changes(anAdministrator, peopleAt(50)).SetGrants(t.Context(), tc.change); err != nil {
					t.Fatal(err)
				}
				if a, b := len(older.calls()), len(newer.calls()); a != tc.older || b != tc.newer {
					t.Errorf("the older build made it %d times and the newer %d, want %d and %d", a, b, tc.older, tc.newer)
				}
			})
		})
	}
}
