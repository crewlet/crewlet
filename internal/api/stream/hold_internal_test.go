package stream

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
)

// heldRig is one request a case holds: its opening resolved p, the guard
// answers each decision as decide does, and its own verb as verb does, each
// call counted.
type heldRig struct {
	held      *Held
	opened    opened
	decisions atomic.Int64
	rechecks  atomic.Int64

	mu    sync.Mutex
	verb  authz.Decision
	asked []iam.Principal
}

// holdFor holds one request on svc for p, decided by decide and a published
// company by seat, its own verb answering verb until a case says otherwise.
// The rig's hold is released when the case ends.
func holdFor(t *testing.T, svc *Service, p iam.Principal, ends time.Time,
	decide answer, seat seatFunc, verb authz.Decision) *heldRig {

	t.Helper()
	rig := &heldRig{opened: sessionOf(p), verb: verb}
	r := httptest.NewRequest(http.MethodGet, "/executors/t/browser/frames", nil)
	rig.held = svc.hold(t.Context(), credential{
		who: &asking{principal: p}, opened: rig.opened,
		ends: fleettime.StoredDeadline(ends), clock: fleettime.New(svc.now, nil),
		decide: func(ctx context.Context) (*http.Request, *auth.Refusal) {
			rig.decisions.Add(1)
			return decide(r.Clone(ctx))
		},
		seat: seat,
	}, HoldOptions{Recheck: func(ctx context.Context) authz.Decision {
		rig.rechecks.Add(1)
		principal, how := iam.From(ctx)
		if how != iam.Resolved {
			t.Errorf("the request's own verb was asked as nobody resolved (%s)", how)
		}
		rig.mu.Lock()
		defer rig.mu.Unlock()
		rig.asked = append(rig.asked, principal)
		return rig.verb
	}})
	t.Cleanup(rig.held.Release)
	return rig
}

// answers sets what the request's own verb answers from now on.
func (rig *heldRig) answers(d authz.Decision) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.verb = d
}

// done reports whether the hold has ended.
func (rig *heldRig) done() bool {
	select {
	case <-rig.held.Done():
		return true
	default:
		return false
	}
}

// registered is how many held connections the service's registry holds.
func registered(svc *Service) int {
	svc.listeners.mu.Lock()
	defer svc.listeners.mu.Unlock()
	return len(svc.listeners.open)
}

// allowed is a held request's own verb, admitting it.
var allowed = authz.Decision{Allowed: true, Reason: authz.ReasonGrant}

// signedOutNow is the guard's answer to a credential that resolves to nobody.
func signedOutNow(r *http.Request) (*http.Request, *auth.Refusal) {
	return r.WithContext(iam.WithAnonymous(r.Context())), nil
}

// A HELD REQUEST IS DECIDED BY WHAT DECIDES A SOCKET, and by nothing else.
//
// Each case holds a request opened as ana, kept by the decision covering its
// registration (its verb asked once), and moves one thing: a move naming its
// session signs it out; one the guard refuses, or a company it was seen in
// dropping its seat or giving it to an agent, ends it with the guard's own
// refusal, field for field; a seat never seen held or one this node cannot
// say, a move naming nobody (nothing read) and somebody else resolved are
// undecided; the same principal, or a company keeping its seat, keeps it and
// asks its verb again. Its own end is decided on the service's clock, and a
// real guard decides a hold. Mutations: decide only at the opening, read on a
// move naming nobody, skip a kept one's verb, or refuse a seat in other words.
func TestAHeldRequestIsDecidedByWhatDecidesASocket(t *testing.T) {
	t.Parallel()
	ana, bo := boundTo("ana"), person("bo")
	held := map[string]string{"ana": session.SeatKindHuman}
	type move func(svc *Service, book *seatBook, o opened)
	for _, c := range []struct {
		name      string
		seats     map[string]string
		after     answer
		move      move
		kind      EndingKind
		status    int
		code      httpjson.Code
		decisions int64
		rechecks  int64
	}{
		{"a move naming its session signs it out", held, signedOutNow,
			func(svc *Service, _ *seatBook, o opened) {
				svc.CredentialsMoved(Moved{Sessions: []string{o.lineage}})
			}, EndSignedOut, http.StatusUnauthorized, httpjson.CodeInvalidToken, 2, 1},
		{"its seat removed from a company it was seen in refuses it", held, resolvedAs(ana),
			func(svc *Service, book *seatBook, _ opened) {
				book.set(map[string]string{}, nil)
				svc.CompanyPublished()
			}, EndRefused, http.StatusForbidden, httpjson.CodeSeatUnavailable, 1, 1},
		{"its seat turned over to an agent refuses it", held, resolvedAs(ana),
			func(svc *Service, book *seatBook, _ opened) {
				book.set(map[string]string{"ana": "agent"}, nil)
				svc.CompanyPublished()
			}, EndRefused, http.StatusForbidden, httpjson.CodeSeatUnavailable, 1, 1},
		{"a seat no company was seen to hold is undecided", map[string]string{},
			resolvedAs(ana), func(svc *Service, _ *seatBook, _ opened) { svc.CompanyPublished() },
			EndUndecided, 0, "", 1, 1},
		{"a seat this node cannot say is undecided", held, resolvedAs(ana),
			func(svc *Service, book *seatBook, _ opened) {
				book.set(held, errors.New("this node runs no company yet"))
				svc.CompanyPublished()
			}, EndUndecided, 0, "", 1, 1},
		{"a move naming nobody is undecided and reads nothing", held, resolvedAs(ana),
			func(svc *Service, _ *seatBook, _ opened) {
				svc.CredentialsMoved(Moved{Everyone: true})
			}, EndUndecided, 0, "", 1, 1},
		{"a decision resolving somebody else is undecided", held, resolvedAs(bo),
			func(svc *Service, _ *seatBook, o opened) {
				svc.CredentialsMoved(Moved{People: []string{o.person}})
			}, EndUndecided, 0, "", 2, 1},
		{"the same principal keeps it and asks its verb again", held, resolvedAs(ana),
			func(svc *Service, _ *seatBook, o opened) {
				svc.CredentialsMoved(Moved{People: []string{o.person}})
			}, "", 0, "", 2, 2},
		{"a company keeping its seat keeps it and asks its verb again", held, resolvedAs(ana),
			func(svc *Service, _ *seatBook, _ opened) { svc.CompanyPublished() }, "", 0, "", 1, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				book := &seatBook{seats: c.seats}
				svc := newDecidingService(t, authz.NoChart{})
				decide := &switched{before: resolvedAs(ana), after: c.after}
				rule := seatRuleOver(book)
				rig := holdFor(t, svc, ana, time.Time{}, decide.answer, rule, allowed)
				synctest.Wait()
				if rig.done() || rig.decisions.Load() != 1 || rig.rechecks.Load() != 1 {
					t.Fatalf("at its opening the hold was ended %v after %d decision(s) and %d "+
						"recheck(s), want kept after one of each", rig.done(),
						rig.decisions.Load(), rig.rechecks.Load())
				}
				decide.flip()
				c.move(svc, book, rig.opened)
				synctest.Wait()
				if got := rig.held.Ending(); got.Kind != c.kind || rig.done() != (c.kind != "") {
					t.Errorf("the hold ended %q (done %v), want %q", got.Kind, rig.done(), c.kind)
				}
				var want httpjson.Detail
				if c.code == httpjson.CodeSeatUnavailable {
					// THE GUARD'S OWN REFUSAL, the one a request presenting the
					// credential meets, its sentence naming the seat.
					refusal, err := rule(t.Context(), ana)
					if err != nil || refusal == nil || refusal.Status != c.status || refusal.Code != c.code {
						t.Fatalf("the guard's seat rule answers %+v, %v; want its %d %q", refusal, err,
							c.status, c.code)
					}
					want = refusal.Fields()
				}
				if status, code, detail := rig.held.Ending().Envelope(); status != c.status ||
					code != c.code || !reflect.DeepEqual(detail, want) {
					t.Errorf("its ending is answered %d %q %v, want %d %q %v, the guard's own", status, code,
						detail, c.status, c.code, want)
				}
				if got := rig.decisions.Load(); got != c.decisions {
					t.Errorf("the guard was asked %d time(s), want %d", got, c.decisions)
				}
				if got := rig.rechecks.Load(); got != c.rechecks {
					t.Errorf("the request's own verb was asked %d time(s), want %d", got,
						c.rechecks)
				}
			})
		})
	}

	t.Run("its credential's own end is decided by the guard on the service's clock",
		func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				svc := newDecidingService(t, authz.NoChart{})
				ends := svc.now().Add(time.Hour)
				rig := holdFor(t, svc, ana, ends, func(r *http.Request) (*http.Request, *auth.Refusal) {
					if svc.now().Before(ends) {
						return resolvedAs(ana)(r)
					}
					return signedOutNow(r)
				}, heldSeat, allowed)
				synctest.Wait()
				if rig.done() || rig.decisions.Load() != 1 {
					t.Fatalf("before its end the hold was ended %v after %d decision(s)",
						rig.done(), rig.decisions.Load())
				}
				time.Sleep(time.Hour)
				synctest.Wait()
				if got := rig.held.Ending(); got.Kind != EndSignedOut || rig.decisions.Load() != 2 {
					t.Errorf("at its credential's end the hold ended %q after %d decision(s), "+
						"want signed out by the guard's second", got.Kind, rig.decisions.Load())
				}
			})
		})

	t.Run("a move the guard refuses ends it with the guard's own refusal", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			svc := newDecidingService(t, authz.NoChart{})
			refusal := &auth.Refusal{Status: http.StatusForbidden, Code: httpjson.CodeSeatUnavailable,
				Detail: `seat "ana" isn't in the org chart anymore`}
			decide := &switched{before: resolvedAs(ana),
				after: func(r *http.Request) (*http.Request, *auth.Refusal) {
					resolved, _ := resolvedAs(ana)(r)
					return resolved, refusal
				}}
			rig := holdFor(t, svc, ana, time.Time{}, decide.answer, heldSeat, allowed)
			synctest.Wait()
			decide.flip()
			svc.CredentialsMoved(Moved{People: []string{rig.opened.person}})
			synctest.Wait()
			ending := rig.held.Ending()
			status, code, detail := ending.Envelope()
			if ending.Kind != EndRefused || status != refusal.Status || code != refusal.Code ||
				!reflect.DeepEqual(detail, refusal.Fields()) || rig.rechecks.Load() != 1 {
				t.Errorf("the guard's refusal ended the hold %q answered %d %q %v after %d "+
					"recheck(s), want refused %d %q %v with no recheck past the opening's",
					ending.Kind, status, code, detail, rig.rechecks.Load(), refusal.Status,
					refusal.Code, refusal.Fields())
			}
		})
	})

	t.Run("a hold over the guard itself is decided by it", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			b := config.DefaultBootstrap()
			b.API.Auth.Tokens = []config.APIToken{{ID: "ci", Token: "a-tier-a-token-long-enough",
				Grants: []iam.Grant{iam.GrantWorklet}}}
			b.API.Auth.Admin = iam.AdminServe
			guard := auth.New(&b, fleettime.New(nil, nil))
			r := httptest.NewRequest(http.MethodGet, "/executors/t/browser/frames", nil)
			r.Header.Set("Authorization", "Bearer a-tier-a-token-long-enough")
			r, _ = guard.Resolve(httptest.NewRecorder(), r)
			svc := newDecidingService(t, authz.NoChart{})
			var rechecks atomic.Int64
			h := svc.Hold(t.Context(), guard, r, HoldOptions{
				Recheck: func(context.Context) authz.Decision {
					rechecks.Add(1)
					return authz.Decision{Allowed: true}
				}})
			t.Cleanup(h.Release)
			synctest.Wait()
			if rechecks.Load() != 1 || registered(svc) != 1 {
				t.Fatalf("the guard's decision at the opening asked the verb %d time(s), with %d "+
					"held in the registry; want once, and the hold registered", rechecks.Load(),
					registered(svc))
			}
			svc.CredentialsMoved(Moved{Logins: []string{iam.TokenLogin("ci")}})
			synctest.Wait()
			select {
			case <-h.Done():
				t.Fatalf("the token still resolves, and the hold ended %q", h.Ending().Kind)
			default:
			}
			if rechecks.Load() != 2 {
				t.Errorf("a move naming the token's row asked the verb %d time(s) in all, want "+
					"twice: the guard decided it again and kept it", rechecks.Load())
			}
		})
	})
}

// WHAT IS CUT WITH A CREDENTIAL GOES ON FOR AS LONG AS IT STANDS: through a decision that
// keeps it, until one that doesn't, until its request ends, or until it is let go of,
// after which nothing of it is left.
//
// Mutations: never end it; end it with the first decision; let go of nothing.
func TestAContextGoesOnForAsLongAsItsCredentialStands(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := config.DefaultBootstrap()
		b.API.Auth.Tokens = []config.APIToken{{ID: "ci", Token: "a-tier-a-token-long-enough",
			Grants: []iam.Grant{iam.GrantWorklet}}}
		b.API.Auth.Admin = iam.AdminServe
		guard := auth.New(&b, fleettime.New(nil, nil))
		svc := newDecidingService(t, authz.NoChart{})
		for name, ends := range map[string]func(leave context.CancelFunc){
			"its credential": func(context.CancelFunc) { svc.CredentialsMoved(Moved{Everyone: true}) },
			"its request":    func(leave context.CancelFunc) { leave() },
			"nothing yet":    nil,
		} {
			asked, leave := context.WithCancel(t.Context())
			t.Cleanup(leave)
			r := httptest.NewRequestWithContext(asked, http.MethodGet, "/assistant/conversations/c/stream", nil)
			r.Header.Set("Authorization", "Bearer a-tier-a-token-long-enough")
			r, _ = guard.Resolve(httptest.NewRecorder(), r)
			ctx, release := svc.While(guard, r)
			svc.CredentialsMoved(Moved{Logins: []string{iam.TokenLogin("ci")}})
			synctest.Wait()
			if ctx.Err() != nil || registered(svc) != 1 {
				t.Errorf("%s: the token still stands, and its context ended (%v) or isn't held (%d)", name,
					ctx.Err(), registered(svc))
			}
			if ends != nil {
				ends(leave)
				synctest.Wait()
				if ctx.Err() == nil {
					t.Errorf("%s has ended, and the context goes on", name)
				}
			}
			release()
			if ctx.Err() == nil || registered(svc) != 0 {
				t.Errorf("%s has ended: let go of, the context goes on (%v) or is held still (%d)", name, ctx.Err(), registered(svc))
			}
		}
	})
}

// A REQUEST ITS ROUTE DID NOT RESOLVE IS NEVER HELD.
//
// A surface holds only what its guard admitted, so a request that presented no
// credential, or one this node could not resolve, is answered with a hold
// already ended as a decision would end it: signed out, and undecided. Nothing
// registers it and its verb is never asked. Mutations: hold an unresolved
// request as a resolved one, or end an unknown resolution signed out.
func TestARequestItsRouteDidNotResolveIsNeverHeld(t *testing.T) {
	t.Parallel()
	svc := newDecidingService(t, authz.NoChart{})
	b := config.DefaultBootstrap()
	guard := auth.New(&b, fleettime.New(nil, nil))
	var rechecks atomic.Int64
	for _, c := range []struct {
		how  iam.Resolution
		as   func(context.Context) context.Context
		kind EndingKind
	}{
		{iam.Anonymous, iam.WithAnonymous, EndSignedOut},
		{iam.Unknown, func(ctx context.Context) context.Context {
			return iam.WithUnresolved(ctx, errors.New("the identity estate did not answer"))
		}, EndUndecided},
	} {
		r := httptest.NewRequest(http.MethodGet, "/executors/t/browser/frames", nil)
		r = r.WithContext(c.as(r.Context()))
		h := svc.Hold(t.Context(), guard, r,
			HoldOptions{Recheck: func(context.Context) authz.Decision {
				rechecks.Add(1)
				return allowed
			}})
		select {
		case <-h.Done():
		default:
			h.Release()
			t.Fatalf("a request resolved %s is held", c.how)
		}
		if got := h.Ending().Kind; got != c.kind || registered(svc) != 0 || rechecks.Load() != 0 {
			t.Errorf("a request resolved %s: its hold ended %q with %d held in the registry and "+
				"its verb asked %d time(s); want %q, none held and none asked", c.how, got,
				registered(svc), rechecks.Load(), c.kind)
		}
		h.Release()
	}
}

// A HELD REQUEST'S OWN VERB, REFUSED, ENDS IT; UNKNOWN, KEEPS IT.
//
// The verb is asked as the principal the decision kept, after every decision
// that keeps it and every company that keeps its seat. An answer this node
// could not reach learned nothing against the one that admitted the request,
// so it keeps the hold, as a socket keeps its watch; a refusal ends it, with
// the refusal's own code and detail. Mutation: end on an unknown, and the hold
// ends at its opening.
func TestAHeldRequestsRecheckRefusalEndsItAndItsUnknownKeepsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ana := person("ana")
		svc := newDecidingService(t, authz.NoChart{})
		rig := holdFor(t, svc, ana, time.Time{}, resolvedAs(ana), heldSeat,
			authz.Decision{Err: errors.New("the chart could not be read")})
		synctest.Wait()
		svc.CompanyPublished()
		synctest.Wait()
		if rig.done() || rig.rechecks.Load() != 2 {
			t.Fatalf("an undecidable verb ended the hold (%v) after %d recheck(s), want it kept "+
				"through two", rig.done(), rig.rechecks.Load())
		}

		refusal := authz.Decision{Reason: authz.ReasonNotLead}
		status, code, detail := authz.RefusalFields(refusal)
		rig.answers(refusal)
		svc.CompanyPublished()
		synctest.Wait()
		ending := rig.held.Ending()
		gotStatus, gotCode, gotDetail := ending.Envelope()
		if ending.Kind != EndRefused || gotStatus != status || gotCode != code ||
			!reflect.DeepEqual(gotDetail, detail) {
			t.Errorf("a refused verb ended the hold %q answered %d %q %v, want refused %d %q %v",
				ending.Kind, gotStatus, gotCode, gotDetail, status, code, detail)
		}
		rig.mu.Lock()
		defer rig.mu.Unlock()
		for _, p := range rig.asked {
			if p.Login != ana.Login {
				t.Errorf("the verb was asked as %q, want the principal the decision kept", p.Login)
			}
		}
	})
}

// A RELEASED HOLD LEAVES THE REGISTRY AND DECIDES NOTHING.
//
// Release returns once the deciding goroutine has ended and the request is out
// of the registry every identity move and published company walks, so a move
// naming it, a move naming nobody and a publish reach nothing: the guard and the
// verb are not asked again, and the hold reads as never ended. A second Release
// returns at once. Mutation: leave the request registered, and it is still
// walked after its holder let it go.
func TestAReleasedHoldLeavesTheRegistryAndDecidesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ana := person("ana")
		svc := newDecidingService(t, authz.NoChart{})
		rig := holdFor(t, svc, ana, time.Time{}, resolvedAs(ana), heldSeat, allowed)
		synctest.Wait()
		if registered(svc) != 1 {
			t.Fatalf("a held request is not in the registry (%d there)", registered(svc))
		}
		rig.held.Release()
		select {
		case <-rig.held.gone:
		default:
			t.Fatal("Release returned with the deciding goroutine still running")
		}
		if n := registered(svc); n != 0 {
			t.Errorf("a released hold left %d connection(s) in the registry, want none", n)
		}
		svc.CredentialsMoved(Moved{People: []string{rig.opened.person}})
		svc.CompanyPublished()
		svc.CredentialsMoved(Moved{Everyone: true})
		synctest.Wait()
		if rig.decisions.Load() != 1 || rig.rechecks.Load() != 1 || rig.done() ||
			rig.held.Ending().Kind != "" {
			t.Errorf("after its release the hold was decided %d time(s), its verb asked %d, "+
				"ended %v; want only its opening's, and never ended", rig.decisions.Load(),
				rig.rechecks.Load(), rig.done())
		}
		rig.held.Release()
	})
}

// A HELD REQUEST'S SURFACE IS TOLD WHERE ITS VERB KEEPS IT, AND NOTHING IT DOES
// ENDS IT.
//
// Kept is called once the verb is asked and keeps the hold, allowed or
// unknown, as the principal just decided: at the opening, after a move naming
// the person (resolved with a fresher proof), and after a company keeping its
// seat. A refused verb ends the hold with no word to the surface. A panic in
// Kept is heard once and ends nothing: the next decision asks both again.
// Mutations: tell the surface before its verb is asked, tell it on a refusal,
// tell it as the principal the hold opened with, or let its panic reach the
// hold's own recovery.
func TestAHeldRequestsKeptCallbackRunsWhereItsRecheckKeepsItAndEndsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ana := person("ana")
		svc := newDecidingService(t, authz.NoChart{})
		defect := errors.New("the surface could not say what the decision changed")
		heard := heardIn(t, valueIs(defect))
		var (
			mu        sync.Mutex
			said      []string
			verb      = allowed
			panicking bool
		)
		reproved := ana
		reproved.ReauthAt = fleettime.New(nil, nil).LapseIn(time.Minute)
		decide := &switched{before: resolvedAs(ana), after: resolvedAs(reproved)}
		r := httptest.NewRequest(http.MethodGet, "/executors/t/browser/frames", nil)
		opened := sessionOf(ana)
		held := svc.hold(t.Context(), credential{who: &asking{principal: ana}, opened: opened, seat: heldSeat,
			decide: func(ctx context.Context) (*http.Request, *auth.Refusal) { return decide.answer(r.Clone(ctx)) }},
			HoldOptions{
				Recheck: func(context.Context) authz.Decision {
					mu.Lock()
					defer mu.Unlock()
					said = append(said, "verb")
					return verb
				},
				Kept: func(ctx context.Context) {
					p, how := iam.From(ctx)
					mu.Lock()
					said = append(said, fmt.Sprintf("kept as %s proved at %s (%s)", p.Login,
						p.ReauthAt.Shown().Format(time.RFC3339), how))
					boom := panicking
					mu.Unlock()
					if boom {
						panic(defect)
					}
				},
			})
		t.Cleanup(held.Release)
		keptAs := func(p iam.Principal) string {
			return fmt.Sprintf("kept as %s proved at %s (%s)", p.Login, p.ReauthAt.Shown().Format(time.RFC3339),
				iam.Resolved)
		}
		then := func(d authz.Decision, boom bool) {
			mu.Lock()
			verb, panicking = d, boom
			mu.Unlock()
		}
		synctest.Wait()
		decide.flip()
		svc.CredentialsMoved(Moved{People: []string{opened.person}})
		synctest.Wait()
		svc.CompanyPublished()
		synctest.Wait()
		then(authz.Decision{Err: errors.New("the chart could not be read")}, false)
		svc.CompanyPublished()
		synctest.Wait()
		then(allowed, true)
		svc.CompanyPublished()
		synctest.Wait()
		if held.Ending().Kind != "" {
			t.Fatalf("a panic in Kept ended the hold %q, want it kept", held.Ending().Kind)
		}
		heardOnce(t, heard, 1)
		then(allowed, false)
		svc.CompanyPublished()
		synctest.Wait()
		then(authz.Decision{Reason: authz.ReasonNotLead}, false)
		svc.CompanyPublished()
		synctest.Wait()
		if got := held.Ending().Kind; got != EndRefused {
			t.Errorf("a refused verb ended the hold %q, want refused", got)
		}
		want := []string{"verb", keptAs(ana)}
		for range 5 {
			want = append(want, "verb", keptAs(reproved))
		}
		want = append(want, "verb")
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(said, want) {
			t.Errorf("the hold was told, in order:\n%s\nwant:\n%s", strings.Join(said, "\n"),
				strings.Join(want, "\n"))
		}
	})
}

// A HOLD GIVEN KEPT ALONE TELLS ITS SURFACE WHEREVER IT IS KEPT: with no verb
// of its own to ask, its surface is told at the opening, after a move naming
// the person, after a company keeping its seat and at its credential's own end
// while the guard still serves it (a wall clock stepped back), each time as the
// principal just decided, as it is beside a Recheck.
//
// Mutations: tell the surface only where a Recheck is given, or decide the
// credential's own end without telling it.
func TestAHoldGivenKeptAloneTellsItsSurfaceWhereverItIsKept(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ana := person("ana")
		svc := newDecidingService(t, authz.NoChart{})
		ends := svc.now().Add(time.Hour)
		reproved, atEnd := ana, ana
		reproved.ReauthAt = fleettime.New(nil, nil).LapseIn(time.Minute)
		atEnd.ReauthAt = fleettime.New(func() time.Time { return ends }, nil).LapseIn(time.Minute)
		decide := &switched{before: resolvedAs(ana), after: func(r *http.Request) (*http.Request, *auth.Refusal) {
			if svc.now().Before(ends) {
				return resolvedAs(reproved)(r)
			}
			return resolvedAs(atEnd)(r)
		}}
		r := httptest.NewRequest(http.MethodGet, "/executors/t/browser/frames", nil)
		opened := sessionOf(ana)
		type toldAs struct {
			How iam.Resolution
			At  fleettime.Lapse
		}
		var (
			mu   sync.Mutex
			told []toldAs
		)
		held := svc.hold(t.Context(), credential{who: &asking{principal: ana}, opened: opened, seat: heldSeat,
			ends: fleettime.StoredDeadline(ends), clock: fleettime.New(svc.now, nil),
			decide: func(ctx context.Context) (*http.Request, *auth.Refusal) { return decide.answer(r.Clone(ctx)) }},
			HoldOptions{Kept: func(ctx context.Context) {
				p, how := iam.From(ctx)
				mu.Lock()
				defer mu.Unlock()
				told = append(told, toldAs{how, p.ReauthAt})
			}})
		t.Cleanup(held.Release)
		synctest.Wait()
		decide.flip()
		svc.CredentialsMoved(Moved{People: []string{opened.person}})
		synctest.Wait()
		svc.CompanyPublished()
		synctest.Wait()
		time.Sleep(time.Hour)
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		want := []toldAs{{iam.Resolved, ana.ReauthAt}, {iam.Resolved, reproved.ReauthAt},
			{iam.Resolved, reproved.ReauthAt}, {iam.Resolved, atEnd.ReauthAt}}
		if !slices.EqualFunc(told, want, func(a, b toldAs) bool { return a.How == b.How && a.At.Equal(b.At) }) {
			t.Errorf("the surface was told %v, want %v: resolved, as proved at the opening, after the move, "+
				"after the company and at its end", told, want)
		}
	})
}
