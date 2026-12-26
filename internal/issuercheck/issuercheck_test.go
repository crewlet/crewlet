package issuercheck

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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

// issuer answers renewals as an issuer that rotates its tokens: each is good once.
type issuer struct {
	// answer, where it isn't nil, is what an ask about subject gets instead.
	answer func(subject string) error
	good   map[string]oidc.RefreshToken
	asked  []string
}

func (i *issuer) Renew(_ context.Context, held oidc.RefreshToken, subject string) (oidc.RefreshToken, error) {
	i.asked = append(i.asked, subject)
	if i.answer != nil {
		if err := i.answer(subject); err != nil {
			return held, err
		}
	}
	if i.good[subject] != held {
		return held, fmt.Errorf("%w (invalid_grant)", oidc.ErrEnded)
	}
	i.good[subject] = held + "+"
	return i.good[subject], nil
}

// rig is one node with the duty, over the coordination twin, on synctest's clock.
type rig struct {
	t        *testing.T
	fleet    *coordmemory.Fleet
	issuer   *issuer
	duty     *Duty
	sessions map[string]iamdomain.IssuerCheckedSession
	whole    bool
	held     bool
	grace    time.Duration
	ended    map[string]Why
	readErr  error
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, fleet: coordmemory.NewFleet(), issuer: &issuer{good: map[string]oidc.RefreshToken{}},
		sessions: map[string]iamdomain.IssuerCheckedSession{}, whole: true, held: true, grace: 4 * time.Hour,
		ended: map[string]Why{}}
	r.duty = r.node()
	return r
}

// node is another node's duty over the same store.
func (r *rig) node() *Duty {
	r.t.Helper()
	d, err := New(Options{Issuer: r.issuer, Records: r, Cipher: binding{}, Fleet: fleettime.New(nil, nil),
		Sessions: func(context.Context) ([]iamdomain.IssuerCheckedSession, bool, error) {
			var out []iamdomain.IssuerCheckedSession
			for _, s := range r.sessions {
				out = append(out, s)
			}
			slices.SortFunc(out, func(a, b iamdomain.IssuerCheckedSession) int {
				return strings.Compare(a.Lineage, b.Lineage)
			})
			return out, r.whole, nil
		},
		End: func(_ context.Context, s iamdomain.IssuerCheckedSession, why Why) error {
			delete(r.sessions, s.Lineage)
			r.ended[s.Lineage] = why
			return nil
		},
		Grace: func() time.Duration { return r.grace },
		Claim: func(context.Context) (bool, error) { return r.held, nil }})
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
	return r.fleet.UpdateIssuerCheck(ctx, c)
}

func (r *rig) DeleteIssuerCheck(ctx context.Context, id uuid.UUID, version uint64) (bool, error) {
	return r.fleet.DeleteIssuerCheck(ctx, id, version)
}

// signIn signs subject in through the issuer, with a refresh token or none.
func (r *rig) signIn(subject string, token oidc.RefreshToken) uuid.UUID {
	r.t.Helper()
	id, asked := uuid.New(), fleettime.New(nil, nil).Proved()
	r.issuer.good[subject] = token
	err := File(r.t.Context(), r.fleet, binding{}, id, oidc.Identity{Subject: subject, Refresh: token}, asked)
	if token == "" && !errors.Is(err, ErrNothingToAskWith) || token != "" && err != nil {
		r.t.Fatalf("File: %v", err)
	}
	r.sessions[subject] = iamdomain.IssuerCheckedSession{Lineage: subject, PersonID: "p-" + subject,
		Check: session.IssuerCheck{ID: id.String(), Since: asked}}
	return id
}

// stepFor steps d every tick for that long.
//
//fixedwait:bubble
func (r *rig) stepFor(d *Duty, long time.Duration) {
	r.t.Helper()
	for range long / Tick {
		time.Sleep(Tick)
		if err := d.Step(r.t.Context()); err != nil {
			r.t.Fatalf("Step: %v", err)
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

// silent answers nobody.
func silent(string) error { return fmt.Errorf("%w: down", oidc.ErrUnreachable) }

// A SESSION THE ISSUER STANDS BY LIVES, CONFIRMED INSIDE EVERY HOUR though two tries of
// every three go unanswered, each time with the token the last answer left, and never
// asked about at every tick. Mutations: keep the old token, and the second good ask ends
// it; ask first at the hour, and it goes unconfirmed for longer.
func TestAStandingSignInIsConfirmedInsideEveryHour(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		id := r.signIn("jane", "rt")
		r.issuer.answer = func(subject string) error {
			if len(r.issuer.asked)%3 != 0 {
				return silent(subject)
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
		if asked := len(r.issuer.asked); asked > 3*2*24 {
			t.Errorf("asked %d times in a day", asked)
		}
	})
}

// THE ISSUER'S WORD ENDS THE SIGN-IN'S SESSIONS AT ONCE, all of them, and nobody
// else's.
func TestTheIssuersWordEndsASignInsSessions(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signIn("jane", "rt")
		second := r.sessions["jane"]
		second.Lineage = "jane-2"
		r.sessions["jane-2"] = second
		r.signIn("omar", "rt")
		r.issuer.answer = func(subject string) error {
			if subject == "jane" {
				return oidc.ErrEnded
			}
			return nil
		}
		r.stepFor(r.duty, time.Hour)
		if len(r.ended) != 2 || r.ended["jane"] != WhyOver || r.ended["jane-2"] != WhyOver {
			t.Errorf("ended %v, want jane's two alone", r.ended)
		}
		if got := r.records(); got != 1 {
			t.Errorf("%d records are left, want omar's", got)
		}
	})
}

// NO GOOD ANSWER ENDS A SESSION AFTER THE HOUR AND THE GRACE, AND NOT BEFORE, whatever
// kept the answer away.
func TestASessionEndsAfterTheHourAndTheGraceUnanswered(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		token  oidc.RefreshToken
		answer func(string) error
		why    Why
	}{
		"a silent issuer": {"rt", silent, WhySilent},
		"a refused client": {"rt", func(string) error {
			return &oidc.Refusal{Reason: oidc.ReasonIssuerRefused, IssuerError: "invalid_client"}
		}, WhySilent},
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
				r.stepFor(r.duty, refusedRest)
				if len(r.ended) != 3 || r.ended["jane"] != c.why {
					t.Errorf("past the grace: %v, want all three %s", r.ended, c.why)
				}
			})
		})
	}
}

// A SILENT ISSUER IS ASKED ABOUT ONE SIGN-IN A TICK, a different one each time, and
// about the rest once it answers.
func TestASilentIssuerIsAskedAboutOneAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		for i := range 6 {
			r.signIn(fmt.Sprint("p", i), "rt")
		}
		r.issuer.answer = silent
		r.stepFor(r.duty, askAfter)
		if got := len(r.issuer.asked); got != asksAtOnce {
			t.Fatalf("the first pass asked %d times, want one batch of %d", got, asksAtOnce)
		}
		r.issuer.asked = nil
		r.stepFor(r.duty, 6*Tick)
		if got := slices.Compact(slices.Sorted(slices.Values(r.issuer.asked))); len(r.issuer.asked) != 6 || len(got) != 6 {
			t.Errorf("six ticks asked about %v, want each of the six once", r.issuer.asked)
		}
		r.issuer.answer, r.issuer.asked = nil, nil
		r.stepFor(r.duty, Tick)
		if len(r.issuer.asked) != 6 {
			t.Errorf("once it answers, a tick asks about %v, want all six", r.issuer.asked)
		}
	})
}

// ONE REFUSED PERSON HOLDS UP NOBODY, and rests before being asked about again.
func TestARefusedSignInHoldsUpNobody(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		for i := range 6 {
			r.signIn(fmt.Sprint("p", i), "rt")
		}
		r.issuer.answer = func(subject string) error {
			if subject == "p0" {
				return &oidc.Refusal{Reason: oidc.ReasonIssuerRefused, IssuerError: "consent_required"}
			}
			return nil
		}
		r.stepFor(r.duty, askAfter)
		if len(r.issuer.asked) != 6 {
			t.Fatalf("the pass asked about %v, want all six", r.issuer.asked)
		}
		if got := r.duty.Standing().Refusal; got != "consent_required" {
			t.Errorf("the standing names %q", got)
		}
		r.issuer.asked = nil
		r.stepFor(r.duty, refusedRest)
		if !slices.Equal(r.issuer.asked, []string{"p0"}) {
			t.Errorf("over its rest %v was asked about, want p0 once", r.issuer.asked)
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
		r.stepFor(r.duty, 10*Tick)
		if len(r.ended) != 0 || len(r.issuer.asked) != 0 {
			t.Fatalf("with nothing read: ended %v, asked %v", r.ended, r.issuer.asked)
		}
		r.readErr = nil
		r.stepFor(r.duty, Tick)
		if len(r.ended) != 0 || len(r.issuer.asked) != 1 {
			t.Fatalf("ended %v, asked %v, want one good answer", r.ended, r.issuer.asked)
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
		r.held = false
		asked := len(r.issuer.asked)
		r.stepFor(r.duty, 2*Tick)
		if s := r.duty.Standing(); len(r.issuer.asked) != asked || s.Held {
			t.Fatalf("a node without the lease asked %d times, %+v", len(r.issuer.asked)-asked, s)
		}
		r.held = true
		r.stepFor(r.node(), 3*time.Hour)
		if len(r.ended) != 0 || len(r.issuer.asked) < asked+3 {
			t.Errorf("the next holder asked %d times and ended %v", len(r.issuer.asked)-asked, r.ended)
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
	widest := held{subject: strings.Repeat("s", 255), token: oidc.RefreshToken(strings.Repeat("\"", oidc.MaxRefreshToken))}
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
