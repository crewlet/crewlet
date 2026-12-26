package issuercheck

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/secrets"
)

// binding is a cipher whose envelopes name what they are bound to.
type binding struct{}

func (binding) Encrypt(plain, aad string) (string, error) { return aad + "|" + plain, nil }

func (binding) Decrypt(token, aad string) (string, error) {
	plain, ok := strings.CutPrefix(token, aad+"|")
	if !ok {
		return "", errors.New("bound to another sign-in")
	}
	return plain, nil
}

const issuerURL, clientID = "https://issuer.example.com", "crewlet"

// issuer answers renewals as an issuer that rotates its tokens: each is good once. The
// duty asks four at a time, so all of it is under mu.
type issuer struct {
	mu sync.Mutex
	// answer, where it isn't nil, is what the n-th ask, about subject, gets instead.
	answer func(n int, subject string) error
	// loses spends the token and answers nothing, and mute is an issuer whose word that
	// a sign-in is over doesn't come either.
	loses, mute bool
	good        map[string]oidc.RefreshToken
	asked       []string
	// idle is how long a token given now lives unused, stated unless unstated; zero for
	// ever. dies is when each at hand does.
	idle     time.Duration
	unstated bool
	dies     map[string]time.Time
	client   string
}

func (i *issuer) Issuer() string   { return issuerURL }
func (i *issuer) ClientID() string { return cmp.Or(i.client, clientID) }

func (i *issuer) Renew(_ context.Context, held oidc.RefreshToken, subject string) (oidc.Refresh, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.asked = append(i.asked, subject)
	if i.answer != nil {
		if err := i.answer(len(i.asked), subject); err != nil {
			return oidc.Refresh{Token: held}, err
		}
	}
	if dies := i.dies[subject]; i.good[subject] != held || !dies.IsZero() && !time.Now().Before(dies) {
		if i.mute {
			return oidc.Refresh{Token: held}, down()
		}
		return oidc.Refresh{Token: held}, fmt.Errorf("%w (invalid_grant)", oidc.ErrEnded)
	}
	i.give(subject, held+"+")
	if i.loses {
		return oidc.Refresh{Token: held}, down()
	}
	return i.token(subject), nil
}

// give makes token subject's, alive from here on.
func (i *issuer) give(subject string, token oidc.RefreshToken) {
	i.good[subject], i.dies[subject] = token, time.Time{}
	if i.idle > 0 {
		i.dies[subject] = time.Now().Add(i.idle)
	}
}

func (i *issuer) token(subject string) oidc.Refresh {
	if i.unstated {
		return oidc.Refresh{Token: i.good[subject]}
	}
	return oidc.Refresh{Token: i.good[subject], Lasts: i.idle}
}

// all is who was asked about, in order, and none from here on.
func (i *issuer) all() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	asked := i.asked
	i.asked = nil
	return asked
}

// rig is one node with the duty, over the coordination twin, on synctest's clock.
type rig struct {
	t      *testing.T
	fleet  *coordmemory.Fleet
	issuer *issuer
	duty   *Duty
	whole  bool
	holder *Duty
	grace  time.Duration

	mu       sync.Mutex
	sessions map[string]iamdomain.IssuerCheckedSession
	ended    map[string]Why

	// readErr is what a check's read fails with, and noWritesUntil until when its writes
	// do.
	readErr       error
	noWritesUntil time.Time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, fleet: coordmemory.NewFleet(), whole: true, grace: 4 * time.Hour,
		issuer:   &issuer{good: map[string]oidc.RefreshToken{}, dies: map[string]time.Time{}},
		sessions: map[string]iamdomain.IssuerCheckedSession{}, ended: map[string]Why{}}
	r.duty = r.node(r.issuer, binding{})
	return r
}

// node is another node's duty over the same store and lease.
func (r *rig) node(asks Issuer, cipher Cipher) *Duty {
	r.t.Helper()
	var d *Duty
	d, err := New(Options{Issuer: asks, Records: r, Cipher: cipher, Fleet: fleettime.New(nil, nil),
		Sessions: func(context.Context) ([]iamdomain.IssuerCheckedSession, bool, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return slices.SortedFunc(maps.Values(r.sessions), func(a, b iamdomain.IssuerCheckedSession) int {
				return strings.Compare(a.Lineage, b.Lineage)
			}), r.whole, nil
		},
		End: func(_ context.Context, s iamdomain.IssuerCheckedSession, why Why) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			if _, live := r.sessions[s.Lineage]; live {
				delete(r.sessions, s.Lineage)
				r.ended[s.Lineage] = why
			}
			return nil
		},
		Grace: func() time.Duration { return r.grace },
		Claim: func(_ context.Context, wanted bool) (bool, error) {
			switch {
			case wanted && r.holder == nil:
				r.holder = d
			case !wanted && r.holder == d:
				r.holder = nil
			}
			return r.holder == d, nil
		}})
	if err != nil {
		r.t.Fatal(err)
	}
	return d
}

// The records are the twin's, whose reads fail with readErr.
func (r *rig) IssuerCheck(ctx context.Context, id uuid.UUID) (coord.IssuerCheck, bool, error) {
	if r.readErr != nil {
		return coord.IssuerCheck{}, false, r.readErr
	}
	return r.fleet.IssuerCheck(ctx, id)
}

func (r *rig) ListIssuerChecks(ctx context.Context) ([]coord.IssuerCheck, error) {
	return r.fleet.ListIssuerChecks(ctx)
}

func (r *rig) CreateIssuerCheck(ctx context.Context, c coord.IssuerCheck) (coord.IssuerCheck, bool, error) {
	return r.fleet.CreateIssuerCheck(ctx, c)
}

func (r *rig) UpdateIssuerCheck(ctx context.Context, c coord.IssuerCheck) (coord.IssuerCheck, bool, error) {
	if time.Now().Before(r.noWritesUntil) {
		return coord.IssuerCheck{}, false, errors.New("the store can't be reached")
	}
	return r.fleet.UpdateIssuerCheck(ctx, c)
}

func (r *rig) DeleteIssuerCheck(ctx context.Context, id uuid.UUID, version uint64) (bool, error) {
	return r.fleet.DeleteIssuerCheck(ctx, id, version)
}

// signIn signs subject in through the issuer, with a refresh token or none.
func (r *rig) signIn(subject string, token oidc.RefreshToken) uuid.UUID {
	r.t.Helper()
	id, asked := uuid.New(), fleettime.New(nil, nil).Proved()
	r.issuer.give(subject, token)
	who := oidc.Identity{Issuer: issuerURL, ClientID: clientID, Subject: subject}
	if token != "" {
		who.Refresh = r.issuer.token(subject)
	}
	err := File(r.t.Context(), r.fleet, binding{}, id, who, asked)
	if token == "" && !errors.Is(err, ErrNothingToAskWith) || token != "" && err != nil {
		r.t.Fatalf("File: %v", err)
	}
	r.sessions[subject] = iamdomain.IssuerCheckedSession{Lineage: subject, PersonID: "p-" + subject,
		Check: session.IssuerCheck{ID: id.String(), Since: asked}}
	return id
}

// signInAll signs n people in, p0 first.
func (r *rig) signInAll(n int) {
	r.t.Helper()
	for i := range n {
		r.signIn(fmt.Sprint("p", i), "rt")
	}
}

// stepFor steps d every tick for that long.
func (r *rig) stepFor(d *Duty, long time.Duration) {
	r.t.Helper()
	r.stepAll(long, d)
}

// stepAll steps each every tick for that long, in this order.
//
//fixedwait:bubble
func (r *rig) stepAll(long time.Duration, all ...*Duty) {
	r.t.Helper()
	for range long / Tick {
		time.Sleep(Tick)
		for _, d := range all {
			if err := d.Step(r.t.Context()); err != nil {
				r.t.Fatalf("Step: %v", err)
			}
		}
	}
}

func (r *rig) records() int {
	r.t.Helper()
	all, err := r.fleet.ListIssuerChecks(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	return len(all)
}

// down is an issuer that answers nobody, and about is one that refuses for a reason
// that says nothing about the person.
func down() error { return fmt.Errorf("%w: down", oidc.ErrUnreachable) }

func about(code string) error {
	return &oidc.Refusal{Reason: oidc.ReasonIssuerRefused, IssuerError: code}
}

func silent(int, string) error { return down() }

// A SESSION THE ISSUER STANDS BY LIVES, CONFIRMED INSIDE EVERY HOUR though two tries of
// every three go unanswered, each time with the token the last answer left, and never
// asked about at every tick. Mutations: keep the old token, and the second good ask ends
// it; ask first at the hour, and it goes unconfirmed for longer.
func TestAStandingSignInIsConfirmedInsideEveryHour(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		id := r.signIn("jane", "rt")
		r.issuer.answer = func(n int, _ string) error {
			if n%3 != 0 {
				return down()
			}
			return nil
		}
		const ticks = int(24 * time.Hour / Tick)
		for tick := range ticks {
			r.stepFor(r.duty, Tick)
			c, _, err := r.fleet.IssuerCheck(t.Context(), id)
			if err != nil || !c.Answered.Fresh(fleettime.New(nil, nil), coord.IssuerCheckEvery) {
				t.Fatalf("tick %d: the last good answer is %v old, %v", tick, c.Answered.Age(fleettime.New(nil, nil)), err)
			}
		}
		if len(r.ended) != 0 {
			t.Errorf("ended %v", r.ended)
		}
		if asked := len(r.issuer.all()); asked > 3*2*24 {
			t.Errorf("asked %d times in a day", asked)
		}
	})
}

// A TOKEN THAT DIES UNUSED IS ASKED WITH IN TIME: at half of the life the issuer states,
// and inside the hour where it states none. Mutation: ask at fifty minutes whatever it
// says, and the first ask ends a sign-in whose token lives for thirty.
func TestATokenIsAskedWithBeforeItDies(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		idle     time.Duration
		unstated bool
		asks     int // at most, in a day
	}{
		{10 * time.Minute, false, 24 * 12}, {30 * time.Minute, false, 24 * 4}, {45 * time.Minute, false, 24*60/22 + 1},
		{61 * time.Minute, false, 24 * 2}, {30 * 24 * time.Hour, false, 24*60/50 + 1}, {time.Hour, true, 24*60/50 + 1},
	} {
		t.Run(fmt.Sprintf("%v unstated=%v", c.idle, c.unstated), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.issuer.idle, r.issuer.unstated = c.idle, c.unstated
				r.signInAll(6)
				r.stepFor(r.duty, 24*time.Hour)
				if len(r.ended) != 0 {
					t.Errorf("ended %v", r.ended)
				}
				if got := len(r.issuer.all()); got > 6*c.asks || got == 0 {
					t.Errorf("asked %d times in a day about six, want at most %d each", got, c.asks)
				}
			})
		})
	}
}

// THE LIFE THE LAST TOKEN CAME WITH COUNTS, not the first one's.
func TestATokenThatLivesShorterIsAskedWithSooner(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.issuer.idle = 24 * time.Hour
		r.signInAll(6)
		r.issuer.idle = 30 * time.Minute
		r.stepFor(r.duty, 5*time.Hour)
		if len(r.ended) != 0 {
			t.Errorf("ended %v", r.ended)
		}
	})
}

// AN ISSUER IS NEVER ASKED ABOUT ONE SIGN-IN MORE OFTEN THAN [askApart], however short
// the life it states.
func TestAShortLivedTokenIsNotAskedWithAtEveryTick(t *testing.T) {
	t.Parallel()
	for lasts, want := range map[time.Duration]time.Duration{
		0: askAfter, time.Second: askApart, 9 * time.Minute: askApart, 10 * time.Minute: askApart,
		time.Hour: 30 * time.Minute, 100 * time.Minute: askAfter, 24 * time.Hour: askAfter} {
		if got := nextAfter(coord.IssuerCheck{LastsSeconds: int64(lasts / time.Second)}); got != want {
			t.Errorf("a token that lives %v is asked with after %v, want %v", lasts, got, want)
		}
	}
}

// AFTER A LONG STOP ONE BAD ANSWER ENDS NOBODY: with everybody past their time, the
// issuer has its chance about each. Mutation: take one silent or refused ask for the
// whole company's, and any row signs out most of the forty.
func TestALongStopAndOneBadAnswerEndNobody(t *testing.T) {
	t.Parallel()
	refuse := func(int, string) error { return about("temporarily_unavailable") }
	const always = 2 * time.Hour
	nth := func(bad ...int) func(int, string) error {
		return func(n int, _ string) error {
			if slices.Contains(bad, n) {
				return down()
			}
			return nil
		}
	}
	for name, c := range map[string]struct {
		answer func(int, string) error
		long   time.Duration // until when it holds
	}{
		"silent once":                       {silent, Tick},
		"the first ask":                     {nth(1), always},
		"the second ask":                    {nth(2), always},
		"the ninth ask":                     {nth(9), always},
		"a whole batch":                     {nth(2, 3, 4, 5), always},
		"refused for a reason about nobody": {refuse, Tick},
		"refused for nine minutes":          {refuse, 9 * Tick},
		"refused for twelve minutes":        {refuse, 12 * Tick},
		"silent for twelve minutes":         {silent, 12 * Tick},
		"nine minutes of silence":           {nth(1, 2, 3, 4, 5, 6, 7, 8, 9), always},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.signInAll(40)
				time.Sleep(12 * time.Hour)
				r.issuer.answer = c.answer
				r.stepFor(r.duty, c.long)
				r.issuer.answer = nil
				r.stepFor(r.duty, 2*time.Hour)
				if len(r.ended) != 0 {
					t.Errorf("%d of 40 are signed out: %v", len(r.ended), r.ended)
				}
				if s := r.duty.Standing(); s.Unanswered != 0 || s.SignIns != 40 {
					t.Errorf("the standing is %+v", s)
				}
			})
		})
	}
}

// AN ISSUER THAT STAYS AWAY STILL ENDS WHAT IS PAST ITS TIME, but only once another node
// could have had the lease and this one has asked again: a lone node a quarter of an hour
// after its first ask, and of two without a way out the first to come round. Mutations:
// end before handing on; forget the run with the lease.
func TestALongStopAndASilentIssuerEndEverybody(t *testing.T) {
	t.Parallel()
	for nodes, long := range map[int]time.Duration{1: handsOnAfter + stayOff, 2: 2*handsOnAfter + Tick} {
		t.Run(fmt.Sprint(nodes), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.signInAll(40)
				time.Sleep(12 * time.Hour)
				r.issuer.answer = silent
				all := []*Duty{r.duty, r.node(r.issuer, binding{})}[:nodes]
				r.stepAll(long, all...)
				if len(r.ended) != 0 {
					t.Fatalf("%d are signed out after %v", len(r.ended), long)
				}
				r.stepAll(2*Tick, all...)
				if len(r.ended) != 40 {
					t.Errorf("%d of 40 are signed out after %v", len(r.ended), long+2*Tick)
				}
			})
		})
	}
}

// A LEASE GONE FOR A MOMENT SHORTENS NOBODY'S CHANCE: the ten minutes count from the first
// ask that brought no answer, whoever held the lease in them.
func TestALeaseLostForAMomentEndsNobodySooner(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signInAll(40)
		time.Sleep(12 * time.Hour)
		r.issuer.answer = silent
		r.stepFor(r.duty, 2*Tick)
		r.holder = r.node(r.issuer, binding{})
		r.stepFor(r.duty, Tick)
		r.holder = nil
		r.stepFor(r.duty, handsOnAfter-3*Tick)
		if len(r.ended) != 0 {
			t.Fatalf("%d are signed out within %v", len(r.ended), handsOnAfter)
		}
		r.stepFor(r.duty, 2*Tick)
		if len(r.ended) != 40 {
			t.Errorf("%d of 40 are signed out, though another node had the lease meanwhile", len(r.ended))
		}
	})
}

// A NODE WITHOUT A WAY OUT ENDS NOBODY WHILE ANOTHER HAS ONE, after a long stop with
// everybody past their time too, nor when the lease comes back to it. Mutation: go on
// with the old run though the records show the other node's answers.
func TestALongStopAndOneNodeCutOffEndNobody(t *testing.T) {
	t.Parallel()
	for name, node := range withoutAWayOut {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.signInAll(40)
				time.Sleep(12 * time.Hour)
				cut := node(r)
				r.issuer.answer = func(_ int, subject string) error {
					if subject == "p7" {
						return down() // so it stays past its time
					}
					return nil
				}
				r.stepAll(handsOnAfter+stayOff+Tick, cut, r.duty)
				if r.holder != r.duty || len(r.issuer.all()) == 0 {
					t.Fatal("the node with a way out hasn't asked")
				}
				r.holder = nil
				r.stepFor(cut, Tick)
				if r.holder != cut {
					t.Fatal("the lease didn't come back")
				}
				if len(r.ended) != 0 {
					t.Errorf("%d of 40 are signed out: %v", len(r.ended), r.ended)
				}
			})
		})
	}
}

// PEOPLE SIGNING IN SAY NOTHING OF WHAT A HOLDER HEARS THAT ASKS, however often: one cut
// off hands on beside a sound node, which ends a closed account's session within the
// hour, and alone it ends what is past its time. So too where the sign-in is a step-up's,
// in the place of the same person's last. Mutation: take a record as it was filed for
// another node's good answer.
func TestNewSignInsKeepNoHolderThatHearsNothing(t *testing.T) {
	t.Parallel()
	for _, every := range []time.Duration{2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 12 * time.Minute} {
		for name, c := range map[string]struct{ sound, again bool }{
			"beside a sound node": {true, false}, "beside a sound node, the same people again": {true, true},
			"alone": {false, false}, "alone, the same people again": {false, true},
		} {
			t.Run(fmt.Sprint(every, " ", name), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t)
					r.signInAll(6)
					r.issuer.give("p0", "gone") // the account is closed there
					nodes := []*Duty{withoutAWayOut["no way to the issuer"](r)}
					if c.sound {
						nodes = append(nodes, r.duty)
					}
					stepFor := func(long time.Duration) {
						for n := range long / every {
							who := fmt.Sprint("new", n)
							if c.again {
								who = "p5"
							}
							r.signIn(who, "rt")
							r.stepAll(every, nodes...)
						}
					}
					stepFor(2 * time.Hour)
					if c.sound {
						if r.holder != r.duty || len(r.ended) != 1 || r.ended["p0"] != WhyOver {
							t.Fatalf("the sound node holds the lease: %t, ended %v", r.holder == r.duty, r.ended)
						}
						return
					}
					stepFor(3*time.Hour + 30*time.Minute)
					for _, who := range []string{"p0", "p1", "p2", "p3", "p4"} {
						if r.ended[who] != WhySilent {
							t.Fatalf("past the grace: %v", r.ended)
						}
					}
				})
			})
		}
	}
}

// A HOLDER THAT HEARS NOTHING HANDS ON THOUGH ANOTHER NODE'S ANSWERS KEEP COMING, which
// only end nobody for it. Mutation: let such an answer begin its ten minutes again.
func TestAnotherNodesAnswersKeepNoHolderThatHearsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signInAll(6)
		id := r.signIn("omar", "rt")
		time.Sleep(12 * time.Hour)
		cut := withoutAWayOut["no way to the issuer"](r)
		for range handsOnAfter / Tick {
			r.stepFor(cut, Tick)
			omar, _, err := r.fleet.IssuerCheck(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			omar.Answered = cut.o.Fleet.Proved()
			if _, won, err := r.fleet.UpdateIssuerCheck(t.Context(), omar); err != nil || !won {
				t.Fatalf("the other node's answer isn't written: %t, %v", won, err)
			}
		}
		r.stepFor(cut, Tick)
		if r.holder != nil || len(r.ended) != 0 {
			t.Errorf("after %v it still holds the lease: %t, ended %v", handsOnAfter+Tick, r.holder != nil, r.ended)
		}
	})
}

// A NODE'S OWN ANSWERS OF BEFORE IT WAS CUT OFF ARE NOBODY ELSE'S: it hands on, and alone
// ends what is past its time. Mutation: take any answer there ever was for another's.
func TestAHolderCutOffLaterDoesntGoByItsOldAnswers(t *testing.T) {
	t.Parallel()
	for name, sound := range map[string]bool{"alone": false, "beside a sound node": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.signInAll(40)
				from := &issuer{good: r.issuer.good, dies: r.issuer.dies}
				nodes := []*Duty{r.node(from, binding{})}
				if sound {
					nodes = append(nodes, r.duty)
				}
				r.stepAll(3*time.Hour, nodes...)
				if r.holder != nodes[0] {
					t.Fatal("the node to be cut off doesn't hold the lease")
				}
				from.answer = silent
				r.stepAll(5*time.Hour+handsOnAfter+stayOff+2*Tick, nodes...)
				if sound && (r.holder != r.duty || len(r.ended) != 0) || !sound && len(r.ended) != 40 {
					t.Errorf("%d of 40 are signed out, the sound node holds the lease: %t", len(r.ended), r.holder == r.duty)
				}
			})
		})
	}
}

// WITH NO GRACE NOBODY ENDS FOR ONE NODE'S TROUBLE in ordinary running either, though
// their time is over ten minutes after the first ask, nor for refusals that stop by then.
func TestWithNoGraceAMinutesTroubleEndsNobody(t *testing.T) {
	t.Parallel()
	refusing := func(r *rig) *Duty {
		stops := time.Now().Add(askAfter + 9*Tick)
		return r.node(&issuer{good: r.issuer.good, dies: r.issuer.dies, answer: func(int, string) error {
			if time.Now().Before(stops) {
				return about("temporarily_unavailable")
			}
			return nil
		}}, binding{})
	}
	for name, c := range map[string]struct {
		node  func(r *rig) *Duty
		alone bool
	}{
		"cut off beside a sound node": {withoutAWayOut["no way to the issuer"], false},
		"keyless beside a sound node": {withoutAWayOut["no key to the tokens"], false},
		"refused for nine minutes":    {refusing, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.grace = 0
				r.signInAll(40)
				all := []*Duty{c.node(r)}
				if !c.alone {
					all = append(all, r.duty)
				}
				r.stepAll(6*time.Hour, all...)
				if len(r.ended) != 0 {
					t.Errorf("%d of 40 are signed out", len(r.ended))
				}
			})
		})
	}
}

// WHETHER ANOTHER NODE HAD AN ANSWER IS READ FROM THE STORE, and what can't be read isn't
// known, which ends nobody; nor does a list that is behind. Mutations: go by the list
// alone; take a failed read for no answer.
func TestAnotherNodesAnswerThatCantBeReadEndsNobody(t *testing.T) {
	t.Parallel()
	for name, broken := range map[string]*behind{
		"the list fails":           {listErr: errors.New("no list")},
		"the list is behind":       {},
		"the record can't be read": {readErr: errors.New("no read")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.signIn("jane", "rt") // whom the ask is about
				id := r.signIn("omar", "rt")
				time.Sleep(12 * time.Hour)
				r.issuer.answer = silent
				r.stepFor(r.duty, handsOnAfter+stayOff)
				if len(r.ended) != 0 {
					t.Fatalf("ended %v before the lease came back", r.ended)
				}

				old, err := r.fleet.ListIssuerChecks(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				broken.IssuerChecks, broken.id, broken.old = r.fleet, id, old
				r.duty.o.Records = broken
				omar, _, err := r.fleet.IssuerCheck(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				omar.Answered = r.duty.o.Fleet.Proved()
				if _, won, err := r.fleet.UpdateIssuerCheck(t.Context(), omar); err != nil || !won {
					t.Fatalf("the other node's answer isn't written: %t, %v", won, err)
				}
				for range 3 {
					time.Sleep(Tick)
					if err := r.duty.Step(t.Context()); (err == nil) != (name == "the list is behind") {
						t.Errorf("Step: %v", err)
					}
				}
				if _, gone := r.ended["omar"]; gone {
					t.Error("omar is signed out, whom another node had an answer about")
				}
			})
		})
	}
}

// A NODE THAT HAS THE LEASE AGAIN ENDS NOBODY BEFORE IT HAS ASKED AGAIN, as where it
// couldn't read what to ask with. Mutation: go by the run alone.
func TestALeaseThatComesBackEndsNobodyUnasked(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signIn("jane", "rt")
		time.Sleep(12 * time.Hour)
		r.issuer.answer = silent
		r.stepFor(r.duty, handsOnAfter+stayOff)
		r.issuer.all()
		r.duty.o.Records = &unreadOnce{IssuerChecks: r.fleet}
		r.stepFor(r.duty, Tick)
		if asked := r.issuer.all(); len(asked) != 0 || len(r.ended) != 0 {
			t.Fatalf("asked about %v, ended %v, with nothing to ask with", asked, r.ended)
		}
		r.stepFor(r.duty, Tick)
		if len(r.ended) != 1 {
			t.Error("jane stands, though the issuer was asked again and silent")
		}
	})
}

// unreadOnce is a store whose first read of one record fails.
type unreadOnce struct {
	coord.IssuerChecks
	read bool
}

func (u *unreadOnce) IssuerCheck(ctx context.Context, id uuid.UUID) (coord.IssuerCheck, bool, error) {
	if !u.read {
		u.read = true
		return coord.IssuerCheck{}, false, errors.New("the store can't be reached")
	}
	return u.IssuerChecks.IssuerCheck(ctx, id)
}

// behind is a store whose list is old, or fails, and whose record id may not be read.
type behind struct {
	coord.IssuerChecks
	id               uuid.UUID
	old              []coord.IssuerCheck
	listErr, readErr error
}

func (b *behind) ListIssuerChecks(context.Context) ([]coord.IssuerCheck, error) {
	return b.old, b.listErr
}

func (b *behind) IssuerCheck(ctx context.Context, id uuid.UUID) (coord.IssuerCheck, bool, error) {
	if id == b.id && b.readErr != nil {
		return coord.IssuerCheck{}, false, b.readErr
	}
	return b.IssuerChecks.IssuerCheck(ctx, id)
}

// THE ISSUER'S WORD ENDS THE SIGN-IN'S SESSIONS AT ONCE, all of them, and nobody
// else's, and what it was asked with goes once no session names it.
func TestTheIssuersWordEndsASignInsSessions(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signIn("jane", "rt")
		second := r.sessions["jane"]
		second.Lineage = "jane-2"
		r.sessions["jane-2"] = second
		r.signIn("omar", "rt")
		r.issuer.answer = func(_ int, subject string) error {
			if subject == "jane" {
				return oidc.ErrEnded
			}
			return nil
		}
		r.stepFor(r.duty, askAfter+2*Tick)
		if len(r.ended) != 2 || r.ended["jane"] != WhyOver || r.ended["jane-2"] != WhyOver {
			t.Errorf("ended %v, want jane's two alone", r.ended)
		}
		r.stepFor(r.duty, orphanAfter+2*Tick)
		if got := r.records(); got != 1 {
			t.Errorf("%d records are left, want omar's", got)
		}
	})
}

// A SESSION PUT IN THE PLACE OF ONE THE ISSUER HAS ENDED ENDS TOO, at the next tick,
// though it opened after the sessions were read. Mutation: remove the record with the
// issuer's word, and it lives on to its own deadline.
func TestASessionReplacedMeanwhileEndsWithItsSignIn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signIn("jane", "rt")
		r.grace = 24 * time.Hour
		once := false
		r.issuer.answer = func(_ int, subject string) error {
			if !once {
				once = true
				r.mu.Lock()
				defer r.mu.Unlock()
				next := r.sessions["jane"]
				next.Lineage = "jane-2"
				delete(r.sessions, "jane")
				r.sessions["jane-2"] = next
			}
			return fmt.Errorf("%w (invalid_grant)", oidc.ErrEnded)
		}
		r.stepFor(r.duty, askAfter+2*Tick)
		if !once || r.ended["jane-2"] != WhyOver || len(r.sessions) != 0 {
			t.Errorf("ended %v, and %v stand", r.ended, slices.Collect(maps.Keys(r.sessions)))
		}
	})
}

// NO GOOD ANSWER ENDS A SESSION AFTER THE HOUR AND THE GRACE, AND NOT BEFORE, whatever
// kept the answer away. The holder's own ten minutes without one, and the ticks for
// which it leaves the lease alone, come on top.
func TestASessionEndsAfterTheHourAndTheGraceUnanswered(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		token  oidc.RefreshToken
		answer func(int, string) error
		why    Why
	}{
		"a silent issuer":        {"rt", silent, WhySilent},
		"a refused client":       {"rt", func(int, string) error { return about("invalid_client") }, WhySilent},
		"nothing to ask it with": {"", nil, WhyNothingToAskWith},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				for _, who := range []string{"jane", "omar", "li"} {
					r.signIn(who, c.token)
				}
				r.issuer.answer = c.answer
				r.stepFor(r.duty, 5*time.Hour-Tick)
				if len(r.ended) != 0 {
					t.Fatalf("ended inside the grace: %v", r.ended)
				}
				if s := r.duty.Standing(); !s.Held || s.SignIns != 3 || s.Unanswered != 3 || (s.Unasked == 3) != (c.token == "") {
					t.Errorf("the standing is %+v", s)
				}
				r.stepFor(r.duty, handsOnAfter+stayOff+2*Tick)
				if len(r.ended) != 3 || r.ended["jane"] != c.why {
					t.Errorf("past the grace: %v, want all three %s", r.ended, c.why)
				}
			})
		})
	}
}

// A PERSON REFUSED FOR GOOD ENDS ALONE beside a company the issuer answers for, once
// their time is over: also one so large that somebody else's good answer always comes
// within minutes. Mutation: end one only while nobody has a good answer.
func TestAPersonRefusedForGoodEndsAlone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.issuer.answer = func(_ int, subject string) error {
			if subject == "p0" {
				return about("consent_required")
			}
			return nil
		}
		const others = 10
		apart := askAfter / others
		for i := range others {
			r.signIn(fmt.Sprint("p", i), "rt")
			r.stepFor(r.duty, apart)
		}
		r.stepFor(r.duty, 5*time.Hour-askAfter-Tick)
		if len(r.ended) != 0 {
			t.Fatalf("ended inside the grace: %v", r.ended)
		}
		r.stepFor(r.duty, 2*refusedRest)
		if len(r.ended) != 1 || r.ended["p0"] != WhySilent {
			t.Errorf("past the grace: %v, want p0 alone", r.ended)
		}
	})
}

// A SILENT ISSUER IS ASKED ABOUT ONE SIGN-IN A TICK, the same one for [asksOfOne] ticks,
// and about the rest once it answers. Mutation: another one each tick, and lost answers
// spend as many people's tokens as there are ticks.
func TestASilentIssuerIsAskedAboutOneAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signInAll(6)
		r.issuer.answer = silent
		r.stepFor(r.duty, askAfter+(asksOfOne-1)*Tick)
		asked := r.issuer.all()
		if len(asked) != asksOfOne || len(slices.Compact(slices.Clone(asked))) != 1 {
			t.Fatalf("%d ticks asked about %v, want one person each time", asksOfOne, asked)
		}
		r.stepFor(r.duty, Tick)
		if next := r.issuer.all(); len(next) != 1 || next[0] == asked[0] {
			t.Errorf("then about %v, want one other person", next)
		}
		r.issuer.answer = nil
		r.stepFor(r.duty, stayOff+Tick) // it handed on meanwhile
		if again := r.issuer.all(); len(again) != 6 {
			t.Errorf("once it answers, %v were asked about, want all six", again)
		}
	})
}

// WHERE EVERY ANSWER IS LOST FEW PEOPLE LOSE THEIR SIGN-IN, since each spends a token: of
// four hundred one in ten minutes, and one in two where the issuer's word that a sign-in
// is over still comes. Mutations: ask about another one at each tick; go on with a batch
// after that word.
func TestLostAnswersSpendFewTokens(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		long time.Duration
		mute bool
		most int
	}{{10 * time.Minute, true, 1}, {time.Hour, true, 6}, {10 * time.Minute, false, 5}, {time.Hour, false, 30}} {
		t.Run(fmt.Sprintf("%v mute=%v", c.long, c.mute), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.signInAll(400)
				r.stepFor(r.duty, askAfter-Tick)
				r.issuer.loses, r.issuer.mute = true, c.mute
				r.stepFor(r.duty, c.long)
				r.issuer.loses, r.issuer.mute = false, false
				r.stepFor(r.duty, 2*time.Hour)
				if len(r.ended) > c.most {
					t.Errorf("sign out %d of 400, want at most %d", len(r.ended), c.most)
				}
			})
		})
	}
}

// A HOLDER WHOSE ANSWERS ARE LOST HANDS ON, though the issuer's word that a sign-in is
// over still comes: that may be all a spent token says. Mutation: take it for a good
// answer, and the holder never hands on beside a sound node.
func TestAHolderWhoseAnswersAreLostHandsOn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signInAll(400)
		losing := r.node(&issuer{loses: true, good: r.issuer.good, dies: r.issuer.dies}, binding{})
		r.stepAll(askAfter+3*time.Hour, losing, r.duty)
		if r.holder != r.duty {
			t.Error("the sound node doesn't have the lease")
		}
		if most := int(handsOnAfter/Tick)/2 + 1; len(r.ended) > most {
			t.Errorf("%d of 400 are signed out in three hours, want at most %d", len(r.ended), most)
		}
	})
}

// ONE REFUSED PERSON HOLDS UP NOBODY, and rests before being asked about again.
func TestARefusedSignInHoldsUpNobody(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signInAll(6)
		r.issuer.answer = func(_ int, subject string) error {
			if subject == "p0" {
				return about("consent_required")
			}
			return nil
		}
		r.stepFor(r.duty, askAfter)
		if got := r.duty.Standing().Refusal; got != "consent_required" {
			t.Errorf("the standing names %q", got)
		}
		r.stepFor(r.duty, Tick)
		if asked := r.issuer.all(); len(asked) != 6 {
			t.Fatalf("two passes asked about %v, want all six", asked)
		}
		r.stepFor(r.duty, refusedRest-Tick)
		if asked := r.issuer.all(); !slices.Equal(asked, []string{"p0"}) {
			t.Errorf("over its rest %v was asked about, want p0 once", asked)
		}
	})
}

// A HOLDER THE ISSUER DOESN'T ANSWER HANDS ON, and one that can't open the tokens: its
// peer asks, nobody is signed out, and the lone node takes the lease again. Mutation:
// keep the lease, and everybody goes after the grace though a peer could have asked.
func TestAHolderWithoutAnAnswerHandsOn(t *testing.T) {
	t.Parallel()
	for name, node := range withoutAWayOut {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.signInAll(6)
				cut := node(r)
				r.stepFor(cut, askAfter+handsOnAfter)
				if r.holder != nil || !cut.Standing().Held {
					t.Fatalf("after %v without an answer: %v holds the lease, standing %+v", handsOnAfter, r.holder, cut.Standing())
				}
				r.stepFor(cut, stayOff-Tick)
				if r.holder != nil {
					t.Fatalf("the lease is taken again within %v", stayOff)
				}
				r.stepFor(cut, 2*Tick)
				if r.holder != cut {
					t.Fatal("a lone node didn't take the lease again")
				}
				r.stepAll(12*time.Hour, cut, r.duty)
				if len(r.ended) != 0 || r.holder != r.duty {
					t.Errorf("ended %v; the node that can ask holds the lease: %v", r.ended, r.holder == r.duty)
				}
				if cut.Standing().Held {
					t.Error("the node that handed on still says that it holds the lease")
				}
			})
		})
	}
}

// withoutAWayOut are the nodes that get no answer while others may.
var withoutAWayOut = map[string]func(r *rig) *Duty{
	"no way to the issuer": func(r *rig) *Duty {
		return r.node(&issuer{answer: silent, good: r.issuer.good, dies: r.issuer.dies}, binding{})
	},
	"no key to the tokens": func(r *rig) *Duty { return r.node(r.issuer, keyless{}) },
}

// keyless opens nothing, as a node whose keyring lacks the key.
type keyless struct{ binding }

func (keyless) Decrypt(string, string) (string, error) { return "", errors.New("no such key") }

// WHILE THE STORE TAKES NO ANSWER NOBODY ELSE IS ASKED, and the answers at hand are
// written first, so nobody loses their sign-in. Mutations: go on with the next batch;
// forget what wasn't written, or hand on with it.
func TestAStoreThatTakesNoAnswerCostsNobody(t *testing.T) {
	t.Parallel()
	for _, long := range []time.Duration{0, 5 * time.Second, 30 * time.Second, time.Minute, 5 * time.Minute, 30 * time.Minute} {
		t.Run(long.String(), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.signInAll(400)
				r.stepFor(r.duty, askAfter-Tick)
				r.noWritesUntil = time.Now().Add(Tick + long)
				r.stepFor(r.duty, Tick)
				if asked := r.issuer.all(); len(asked) == 0 || long >= time.Minute && len(asked) > asksAtOnce {
					t.Errorf("%d were asked about with nothing kept", len(asked))
				}
				// A SECOND NODE, which would ask with the tokens these answers spent.
				peer := r.node(r.issuer, binding{})
				for time.Until(r.noWritesUntil) > 2*Tick { // a step waits for the store, too
					r.stepAll(Tick, r.duty, peer)
				}
				if asked := r.issuer.all(); long > time.Minute && len(asked) != 0 {
					t.Errorf("%d more were asked about with answers at hand", len(asked))
				}
				r.stepAll(2*time.Hour, r.duty, peer)
				if len(r.ended) != 0 {
					t.Errorf("%d of 400 are signed out", len(r.ended))
				}
			})
		})
	}
}

// A STORE THAT TAKES NO WRITE IS NO SILENCE OF THE ISSUER'S: with everybody past their
// time after a long stop nobody ends for it, however long it lasts, also where the issuer
// was silent first. Mutations: count such an answer as none; let the run go on over it.
func TestALongStopAndAStoreThatTakesNoAnswerEndNobody(t *testing.T) {
	t.Parallel()
	for _, quiet := range []time.Duration{0, 9 * Tick} {
		t.Run(fmt.Sprint("silent for ", quiet), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.signInAll(40)
				time.Sleep(12 * time.Hour)
				all := []*Duty{r.duty, r.node(r.issuer, binding{})}
				r.issuer.answer = silent
				r.stepAll(quiet, all...)
				r.issuer.answer = nil
				r.noWritesUntil = time.Now().Add(3 * time.Hour)
				r.stepAll(2*time.Hour, all...)
				if s := r.duty.Standing(); len(r.ended) != 0 || !s.Held || s.Unkept != 1 || s.Unanswered < 39 {
					t.Errorf("%d are signed out while the store takes nothing, standing %+v", len(r.ended), s)
				}
				r.stepAll(2*time.Hour, all...)
				if s := r.duty.Standing(); len(r.ended) != 0 || s.Unkept != 0 || s.Unanswered != 0 {
					t.Errorf("%d are signed out once it does, standing %+v", len(r.ended), s)
				}
			})
		})
	}
}

// AN ANSWER THE STORE HASN'T TAKEN IS WRITTEN AS SOON AS IT DOES, by a node that has lost
// the lease too, or the next holder asks with a spent token. IT COMES LATE FOR ONE THAT
// WAS WRITTEN SINCE, and brings nobody back who has signed out. Mutations: write it with
// the lease alone; write it whatever the store holds.
func TestAnUnwrittenAnswerOutlivesTheLease(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		meanwhile func(r *rig, held coord.IssuerCheck)
		want      string // what the record's token ends in, empty for no record
	}{
		"nobody wrote": {func(*rig, coord.IssuerCheck) {}, "rt+"},
		"the new holder wrote first": {func(r *rig, held coord.IssuerCheck) {
			held.Sealed = "the new holder's"
			if _, won, err := r.fleet.UpdateIssuerCheck(r.t.Context(), held); err != nil || !won {
				r.t.Fatalf("the new holder's write: %t, %v", won, err)
			}
		}, "the new holder's"},
		"signed out": {func(r *rig, held coord.IssuerCheck) {
			delete(r.sessions, "jane")
			if gone, err := r.fleet.DeleteIssuerCheck(r.t.Context(), held.ID, held.Version); err != nil || !gone {
				r.t.Fatalf("the record's removal: %t, %v", gone, err)
			}
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				id := r.signIn("jane", "rt")
				r.noWritesUntil = time.Now().Add(askAfter + 2*Tick + Tick/2)
				r.stepFor(r.duty, askAfter)
				if asked := r.issuer.all(); len(asked) != 1 || len(r.duty.unkept) != 1 {
					t.Fatalf("asked %v, %d answers at hand", asked, len(r.duty.unkept))
				}
				r.holder = r.node(r.issuer, binding{})
				held, _, err := r.fleet.IssuerCheck(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				c.meanwhile(r, held)
				r.stepFor(r.duty, 3*Tick)
				now, found, err := r.fleet.IssuerCheck(t.Context(), id)
				if err != nil || found != (c.want != "") || !strings.HasSuffix(now.Sealed, c.want) || len(r.duty.unkept) != 0 {
					t.Errorf("the store holds %q, %t, %v; %d answers at hand", now.Sealed, found, err, len(r.duty.unkept))
				}
				if _, back := r.sessions["jane"]; back != (name != "signed out") || len(r.ended) != 0 {
					t.Errorf("jane is signed in: %t, ended %v", back, r.ended)
				}
			})
		})
	}
}

// A TOKEN IS SENT ONLY TO THE ISSUER AND CLIENT THAT GAVE IT: after a move, a sign-in
// before it has nothing to be asked with. Mutation: ask with whatever the record holds.
func TestATokenGoesOnlyToTheClientItWasGivenTo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signInAll(3)
		moved := &issuer{client: "another", good: r.issuer.good, dies: r.issuer.dies}
		d := r.node(moved, binding{})
		r.stepFor(d, 5*time.Hour-Tick)
		if s := d.Standing(); s.Unasked != 3 || s.Unanswered != 3 || len(r.ended) != 0 {
			t.Errorf("the standing is %+v, ended %v", s, r.ended)
		}
		r.stepFor(d, 2*Tick)
		if len(r.ended) != 3 || r.ended["p0"] != WhyNothingToAskWith {
			t.Errorf("past the grace: %v, want all three", r.ended)
		}
		if asked := moved.all(); len(asked) != 0 {
			t.Errorf("another client was shown the tokens of %v", asked)
		}
		if a, b := clientAt("https://a.example.com", "c"), clientAt("https://b.example.com", "c"); a == b {
			t.Error("two issuers are one")
		}
	})
}

// ONE SESSION THIS BUILD CAN'T READ STOPS NOBODY ELSE'S, and no record goes on a list
// that lacks it.
func TestAnUnreadableSessionStopsNobodyElses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signIn("jane", "rt")
		r.signIn("omar", "rt")
		odd := r.sessions["omar"]
		odd.Check.ID = "not an id"
		r.sessions["omar"] = odd
		r.issuer.answer = func(int, string) error { return oidc.ErrEnded }
		r.stepFor(r.duty, askAfter+2*orphanAfter)
		if len(r.ended) != 1 || r.ended["jane"] != WhyOver || r.records() != 2 {
			t.Errorf("ended %v with %d records left, want jane's session and both records", r.ended, r.records())
		}
	})
}

// AFTER A LONG STOP THE ISSUER IS ASKED BEFORE ANYBODY IS SIGNED OUT, and a store that
// can't be read signs nobody out. Mutation: end what is past its time before the asks,
// or on a failed read.
func TestNobodyIsSignedOutBeforeTheIssuerIsAsked(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signIn("jane", "rt")
		time.Sleep(12 * time.Hour)
		r.readErr = errors.New("the store can't be reached")
		r.stepFor(r.duty, 20*Tick)
		if asked := r.issuer.all(); len(r.ended) != 0 || len(asked) != 0 {
			t.Fatalf("with nothing read: ended %v, asked %v", r.ended, asked)
		}
		r.readErr = nil
		r.stepFor(r.duty, Tick)
		if asked := r.issuer.all(); len(r.ended) != 0 || len(asked) != 1 {
			t.Fatalf("ended %v, asked %v, want one good answer", r.ended, asked)
		}
	})
}

// A SESSION WHOSE RECORD THE LIST MISSED IS NOT ENDED: the leader is asked first.
func TestARecordTheListMissedEndsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signIn("jane", "rt")
		r.duty.o.Records = missing{r}
		r.stepFor(r.duty, 6*time.Hour)
		if len(r.ended) != 0 {
			t.Errorf("ended %v", r.ended)
		}
	})
}

// missing lists nothing, as a replica that has heard of no record.
type missing struct{ *rig }

func (missing) ListIssuerChecks(context.Context) ([]coord.IssuerCheck, error) { return nil, nil }

// ONLY THE HOLDER ASKS, and one that takes over goes on with the tokens the last left.
func TestTheNextHolderGoesOnWhereTheLastStopped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signIn("jane", "rt")
		r.stepFor(r.duty, 2*time.Hour)
		next := r.node(r.issuer, binding{})
		r.holder = next
		r.issuer.all()
		r.stepFor(r.duty, 2*Tick)
		if s, asked := r.duty.Standing(), r.issuer.all(); len(asked) != 0 || s.Held {
			t.Fatalf("a node without the lease asked %d times, %+v", len(asked), s)
		}
		r.stepFor(next, 3*time.Hour)
		if asked := r.issuer.all(); len(r.ended) != 0 || len(asked) < 3 {
			t.Errorf("the next holder asked %d times and ended %v", len(asked), r.ended)
		}
	})
}

// A RECORD NO SESSION NAMES GOES, once a sign-in under way would have opened its own,
// and never on a list that may lack one.
func TestARecordNoSessionNamesIsRemoved(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signIn("jane", "rt")
		delete(r.sessions, "jane")
		r.whole = false
		r.stepFor(r.duty, 2*orphanAfter)
		if r.records() != 1 {
			t.Fatal("a record was removed on a list that may lack its session")
		}
		r.whole = true
		r.stepFor(r.duty, orphanAfter-Tick)
		if r.records() != 1 {
			t.Fatal("a record was removed while its sign-in may be under way")
		}
		r.stepFor(r.duty, 2*Tick)
		if r.records() != 0 {
			t.Error("the record is still there")
		}
	})
}

// WHAT IS KEPT FITS ITS RECORD AT ITS WIDEST, bound to its sign-in.
func TestTheWidestTokenFitsItsRecord(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	widest := held{client: clientAt(issuerURL, clientID), subject: strings.Repeat("s", 255),
		token: oidc.RefreshToken(strings.Repeat("\"", oidc.MaxRefreshToken))}
	sealed, err := seal(realCipher(t), id, widest)
	if err != nil {
		t.Fatal(err)
	}
	c := coord.IssuerCheck{ID: id, Sealed: sealed, Answered: fleettime.New(nil, nil).Proved()}
	if err := c.Validate(); err != nil {
		t.Errorf("the widest token's record, %d bytes sealed: %v", len(sealed), err)
	}
	if got, err := unseal(realCipher(t), c); err != nil || got != widest {
		t.Errorf("read back as %d and %d bytes, %v", len(got.subject), len(got.token), err)
	}
	c.ID = uuid.New()
	if _, err := unseal(realCipher(t), c); err == nil {
		t.Error("another sign-in's record opened the token")
	}
}

func realCipher(t *testing.T) secrets.Cipher {
	t.Helper()
	c, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1", Keys: map[string][]byte{"k1": make([]byte, 32)}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}
