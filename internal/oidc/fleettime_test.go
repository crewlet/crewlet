package oidc_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/oidc/oidctest"
)

// off is how far the clocks of these cases' nodes stand from the fleet's time, far
// past what any token's instants allow.
const off = 40 * time.Minute

// A TOKEN IS JUDGED ON THE FLEET'S TIME, whichever way the node's own clock is off: a
// sign-in and both notices go through on a node forty minutes ahead and on one as far
// behind, and one truly out of its time is refused for good there too.
//
// Mutation: judge an ID token, or a notice, on the node's own clock.
func TestATokenIsJudgedOnTheFleetsTimeOnANodeWhoseClockIsOff(t *testing.T) {
	t.Parallel()
	for name, skew := range map[string]time.Duration{"ahead": off, "behind": -off} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			own := func() time.Time { return r.clock.now().Add(skew) }
			r = r.on(t, own, fleet(own, skew, time.Second))
			if _, err := r.signIn(t, jane); err != nil {
				t.Errorf("a sign-in: %v", err)
			}
			if _, err := r.rp.VerifyDisable(context.Background(), r.issuer.Sign(t, r.issuer.Notice(
				oidc.TypeSecurityEvent, r.issuer.DisableClaims(clientID, "jane")))); err != nil {
				t.Errorf("a disable: %v", err)
			}
			logout := r.issuer.Notice(oidc.TypeLogout, r.issuer.LogoutClaims(clientID, "jane", "sid-7"))
			raw := r.issuer.Sign(t, logout)
			if _, err := r.rp.VerifyLogout(context.Background(), raw); err != nil {
				t.Errorf("a logout: %v", err)
			}
			r.clock.advance(oidc.LogoutLifetime + oidc.Ahead + time.Second)
			if _, err := r.rp.VerifyLogout(context.Background(), raw); reasonOf(err) != oidc.ReasonIssuedAt {
				t.Errorf("a logout past its time: %v, want it refused for its iat", err)
			}
		})
	}
}

// EACH INSTANT IS TAKEN TO THE LAST SECOND THE FLEET'S TIME MAY STILL ALLOW IT, and
// refused past it: too old by the earliest that time can be, still to come by the
// latest, on a node whose measure errs by the most that still counts. A second worse
// is no measure at all.
//
// Mutations: swap the edges; judge both on one; count a measure whatever its error.
func TestEachInstantIsTakenToTheEdgeTheMeasureLeaves(t *testing.T) {
	t.Parallel()
	const within = fleettime.WindowClockErr
	for _, c := range []struct {
		name, claim string
		edge        time.Duration
		past        time.Duration
		want        oidc.Reason
	}{
		{"expired", "exp", -oidc.Skew - within, -time.Second, oidc.ReasonExpired},
		{"issued ahead", "iat", oidc.Skew + within, time.Second, oidc.ReasonIssuedAt},
		{"valid from later", "nbf", oidc.Skew + within, time.Second, oidc.ReasonNotYetValid},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			own := r.clock.now
			tokenAt := func(by time.Duration) func(*oidctest.Token) {
				at := r.clock.now().Add(by).Unix()
				return func(tok *oidctest.Token) { tok.Claims[c.claim] = at }
			}
			judged := r.on(t, own, fleet(own, 0, within))
			r.issuer.Reshape(tokenAt(c.edge))
			if _, err := judged.signIn(t, jane); err != nil {
				t.Errorf("at the edge: %v", err)
			}
			r.issuer.Reshape(tokenAt(c.edge + c.past))
			if _, err := judged.signIn(t, jane); reasonOf(err) != c.want {
				t.Errorf("a second past it: %v, want reason %q", err, c.want)
			}
			worse := r.on(t, own, fleet(own, 0, within+time.Second))
			if _, err := worse.signIn(t, jane); !errors.Is(err, oidc.ErrUndated) {
				t.Errorf("on a measure that doesn't count: %v, want ErrUndated", err)
			}
		})
	}
}

// A NODE WITH NO MEASURE REFUSES NOBODY FOR A TIME ALONE: its own clock may be what
// is off, so what it takes it takes, and what it wouldn't is asked for again. Any
// other fault of the token is still a refusal, though its time is off as well.
//
// Mutations: refuse on the node's own clock; ask again whatever the fault; judge the
// time before the nonce.
func TestANodeWithNoMeasureRefusesNobodyForATimeAlone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	own := r.clock.now
	r = r.on(t, own, fleettime.New(own, nil))
	if _, err := r.signIn(t, jane); err != nil {
		t.Fatalf("a token in its time: %v", err)
	}
	ago := func(d time.Duration) int64 { return r.clock.now().Add(-d).Unix() }
	for name, shape := range map[string]func(*oidctest.Token){
		"expired":          func(tok *oidctest.Token) { tok.Claims["exp"] = ago(off) },
		"issued ahead":     func(tok *oidctest.Token) { tok.Claims["iat"] = ago(-off) },
		"valid from later": func(tok *oidctest.Token) { tok.Claims["nbf"] = ago(-off) },
	} {
		r.issuer.Reshape(shape)
		if _, err := r.signIn(t, jane); !errors.Is(err, oidc.ErrUndated) || !errors.Is(err, oidc.ErrUnreachable) {
			t.Errorf("a sign-in's token %s: %v, want ErrUndated", name, err)
		}
		r.issuer.Reshape(func(tok *oidctest.Token) { shape(tok); tok.Claims["nonce"] = "another" })
		if _, err := r.signIn(t, jane); reasonOf(err) != oidc.ReasonNonce {
			t.Errorf("a sign-in's token %s with another nonce: %v, want it refused", name, err)
		}
	}
	for name, claims := range map[string]map[string]any{
		"stale":        {"iat": ago(oidc.EventLifetime + off)},
		"issued ahead": {"iat": ago(-off)},
		"expired":      {"exp": ago(off)},
	} {
		said := func(more map[string]any) error {
			tok := r.issuer.Notice(oidc.TypeSecurityEvent, r.issuer.DisableClaims(clientID, "jane"))
			for _, from := range []map[string]any{claims, more} {
				for k, v := range from {
					tok.Claims[k] = v
				}
			}
			_, err := r.rp.VerifyDisable(context.Background(), r.issuer.Sign(t, tok))
			return err
		}
		if err := said(nil); !errors.Is(err, oidc.ErrUndated) {
			t.Errorf("a disable %s: %v, want ErrUndated", name, err)
		}
		if err := said(map[string]any{"nonce": "n"}); reasonOf(err) != oidc.ReasonNonce {
			t.Errorf("a disable %s with a nonce: %v, want it refused", name, err)
		}
	}
}

// A FLIGHT BEGUN WITH NO MEASURE HOLDS NOTHING AGAINST AN EARLIER TOKEN: its start is
// that node's own clock's, so a token that seems issued before it is asked for again,
// and one begun on a measure refuses it. Mutation: drop Undated from the check.
func TestAFlightBegunWithNoMeasureRefusesNoEarlierToken(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		undated bool
		want    func(error) bool
	}{
		"dated":   {false, func(err error) bool { return reasonOf(err) == oidc.ReasonIssuedAt }},
		"undated": {true, func(err error) bool { return errors.Is(err, oidc.ErrUndated) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			f, cb := r.begin(t, jane)
			f.Began, f.Undated = f.Began.Add(off), c.undated
			if _, err := r.rp.Redeem(context.Background(), f, cb.Code); !c.want(err) {
				t.Errorf("a token issued before its flight: %v", err)
			}
		})
	}
}

// ONE NOTICE'S CLAIM OUTLASTS EVERY NODE THAT WOULD TAKE IT: from the first that may,
// as its measure errs, to the last. Mutation: leave the measures out of ReplayWindow.
func TestALogoutIsClaimedForAsLongAsAnyNodeTakesIt(t *testing.T) {
	t.Parallel()
	const within = fleettime.WindowClockErr
	r := newRig(t)
	issued := r.clock.now()
	claims := r.issuer.LogoutClaims(clientID, "jane", "sid-7")
	claims["exp"] = issued.Add(time.Hour).Unix()
	raw := r.issuer.Sign(t, r.issuer.Notice(oidc.TypeLogout, claims))
	takes := func(at time.Time, reads time.Duration) bool {
		own := func() time.Time { return at.Add(reads) }
		_, err := r.on(t, own, fleet(own, 0, within)).rp.VerifyLogout(context.Background(), raw)
		return err == nil
	}
	const before, after = oidc.Ahead, oidc.LogoutLifetime + oidc.Ahead
	first, last := issued.Add(-before), issued.Add(after)
	if !takes(first, within) || takes(first.Add(-time.Second), within) {
		t.Errorf("the first node takes it not from %s before its iat", oidc.Ahead)
	}
	if !takes(last, -within) || takes(last.Add(time.Second), -within) {
		t.Errorf("the last node takes it not until %s past its lifetime", oidc.Ahead)
	}
	if taken := before + after; oidc.ReplayWindow < taken {
		t.Errorf("a claim stands %s and a logout may be taken for %s", oidc.ReplayWindow, taken)
	}
}

// AN INVITATION'S REQUEST IS DATED BY THE FLEET'S TIME, at the earliest it can be, so
// an issuer reads one signed on a node far ahead as neither to come nor over.
// Mutation: date it by the node's own clock.
func TestAnInvitationsRequestIsDatedByTheFleetsTime(t *testing.T) {
	t.Parallel()
	for name, skew := range map[string]time.Duration{"ahead": off, "behind": -off} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			own := func() time.Time { return r.clock.now().Add(skew) }
			r = r.on(t, own, fleet(own, skew, time.Second))
			_, at, _ := r.invite(t, r.invitation())
			if back, err := r.issuer.Authorize(at, dana); err != nil || back.Error != "" {
				t.Errorf("the issuer answered %+v, %v", back, err)
			}
		})
	}
}
