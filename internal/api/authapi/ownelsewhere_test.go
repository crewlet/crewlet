package authapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// ONE'S OWN ACCOUNT ON A NODE WHOSE IDENTITY COPY IS OUT OF SERVICE: read on another
// node's rows and changed through it, as a sign-in there is.

// ownedElsewhere is another node's writer as a change to one's own account reaches it.
type ownedElsewhere struct {
	mu      sync.Mutex
	as      []string
	changes []any
	err     error
	outcome statelog.Outcome
	// made is a change found already made by the ask before it.
	made bool
}

// changedAt is where a change made through another node landed.
var changedAt = statelog.Position{Stream: lookedUpAt.Stream, Seq: 80}

func (o *ownedElsewhere) asPerson(p iam.Principal) authapi.AccountWriter {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.as = append(o.as, p.Login)
	return o
}

func (o *ownedElsewhere) make(change any, opID string) (statelog.Result, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.changes = append(o.changes, change)
	if o.err != nil {
		return statelog.Result{}, o.err
	}
	outcome := o.outcome
	if outcome == "" {
		outcome = statelog.OutcomeApplied
	}
	return statelog.Result{Outcome: outcome, Position: changedAt, OpID: opID, Collapsed: o.made}, nil
}

func (o *ownedElsewhere) EnrolAuthenticator(_ context.Context, in iamdomain.AuthenticatorEnrolment) (statelog.Result, error) {
	return o.make(in, in.OpID)
}

func (o *ownedElsewhere) ReplaceRecoveryCodes(_ context.Context, in iamdomain.RecoveryCodes) (statelog.Result, error) {
	return o.make(in, in.OpID)
}

func (o *ownedElsewhere) ChangeOwnPassword(_ context.Context, in iamdomain.OwnPassword) (iamdomain.Ended, error) {
	result, err := o.make(in, in.OpID)
	return iamdomain.Ended{Epoch: 5, Result: result}, err
}

func (o *ownedElsewhere) SetIssuerLink(_ context.Context, in iamdomain.IssuerLinkEdit) (statelog.Result, error) {
	return o.make(in, in.OpID)
}

// ownRigHere is an issuer rig whose identity copy is in service, and which changes a
// person's own account through one that a case can have refuse it.
func ownRigHere(t *testing.T) (*issuerRig, *ownedElsewhere, *writtenElsewhere) {
	t.Helper()
	account := &ownedElsewhere{}
	return newIssuerRig(t, func(o *authapi.Options) { o.Account = account.asPerson }), account, &writtenElsewhere{}
}

// ownRig is an issuer rig whose identity copy is out of service.
func ownRig(t *testing.T) (*issuerRig, *ownedElsewhere, *writtenElsewhere) {
	t.Helper()
	account, there := &ownedElsewhere{}, &writtenElsewhere{}
	r := newIssuerRig(t, func(o *authapi.Options) {
		o.Directory = answeredElsewhere{estate: o.Directory.(*estate), t: t}
		o.Elsewhere, o.AccountElsewhere = there.asPerson, account.asPerson
		o.OutOfService = func(context.Context) bool { return true }
	})
	return r, account, there
}

// changedHere is how many changes this node's own writer was asked for, but for the hash
// of a password, which it brings up to date by itself as somebody proves theirs.
func (r *issuerRig) changedHere() int {
	r.estate.mu.Lock()
	defer r.estate.mu.Unlock()
	asked := slices.DeleteFunc(slices.Clone(r.estate.credentialOps), isRehash)
	return len(asked) + len(r.estate.passwordSets) + len(r.estate.linkEdits)
}

// usedHere is how many of those used up a code: that proves who somebody is, before
// anything of theirs is changed.
func (r *issuerRig) usedHere() int {
	r.estate.mu.Lock()
	defer r.estate.mu.Unlock()
	used := 0
	for _, op := range r.estate.credentialOps {
		if strings.HasSuffix(op, ".second-factor") {
			used++
		}
	}
	return used
}

// linked takes the session behind cookie to the issuer and back, to link dana's
// account there, with nap between.
func (r *issuerRig) linked(t *testing.T, cookie string, nap func()) (screen, outcome string) {
	t.Helper()
	where, flight := r.start(t, authapi.PathAuthOIDCLink, "", cookie)
	nap()
	back, err := r.issuer.Authorize(where, dana)
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	return landedOn(t, r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, cookie))
}

// ownGestures is each change somebody makes to their own account, but the link,
// which is a navigation.
var ownGestures = []struct {
	path string
	body func(t *testing.T) string
}{
	{"/auth/password", func(t *testing.T) string { return codedChange(password, newPassword, appCode(t, clock)) }},
	{"/auth/totp", enrolmentBody},
	{"/auth/totp/recovery", func(*testing.T) string { return "" }},
}

// ONE'S OWN ACCOUNT IS CHANGED THROUGH ANOTHER NODE WHERE THIS ONE'S COPY IS OUT OF
// SERVICE: each change once, by the person, and nothing asked of this node's own
// writer. A new password's session is opened there too, on rows holding the change.
//
// Mutations: change any one here; open the new password's session here, or on rows
// from before the change.
func TestOnesOwnAccountIsChangedElsewhere(t *testing.T) {
	t.Parallel()
	for _, tc := range ownGestures {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			r, account, there := ownRig(t)
			cookie := r.issuerSession(t, false, false, clock)
			before := r.changedHere()
			if rec := r.post(t, tc.path, tc.body(t), cookie); rec.Code != http.StatusOK {
				t.Fatalf("answered %d %s", rec.Code, rec.Body)
			}
			if len(account.changes) != 1 || !reflect.DeepEqual(account.as, []string{"jane.doe"}) {
				t.Errorf("changed elsewhere: %+v by %v, want one by the person", account.changes, account.as)
			}
			if now := r.changedHere(); now != before {
				t.Errorf("this node's own writer was asked for %d changes, want none", now-before)
			}
			if tc.path != "/auth/password" {
				return
			}
			if len(there.starts) != 1 || there.starts[0].After != changedAt {
				t.Fatalf("opened elsewhere: %+v, want one session on rows holding the change", there.starts)
			}
			made := account.changes[0].(iamdomain.OwnPassword)
			if got := there.starts[0].Proof.Password; got != made.CredentialID {
				t.Errorf("the session rests on password %q, want the new one %q", got, made.CredentialID)
			}
		})
	}
	t.Run("a link", func(t *testing.T) {
		t.Parallel()
		r, account, _ := ownRig(t)
		before := r.changedHere()
		screen, outcome := r.linked(t, r.issuerSession(t, false, false, clock), func() { r.advance(4 * time.Minute) })
		if screen != "/dashboard#/account" && !strings.HasPrefix(screen, "/dashboard#/account?") || outcome != "" {
			t.Fatalf("landed on %q naming %q, want it linked", screen, outcome)
		}
		if len(account.changes) != 1 || r.changedHere() != before {
			t.Fatalf("linked elsewhere %d times and here %d, want once elsewhere", len(account.changes), r.changedHere()-before)
		}
		edit := account.changes[0].(iamdomain.IssuerLinkEdit)
		if edit.Issuer != r.blindOf(t, issuerClient, dana) || edit.PersonID != r.estate.person.ID {
			t.Errorf("linked %+v, want the person and the subject", edit)
		}
		if edit.Began == (iamdomain.IssuerLinkEdit{}).Began {
			t.Error("the link says nothing of when its person set out")
		}
	})
}

// WHAT THE ROWS THAT A CHANGE IS MADE ON REFUSE IS ANSWERED AS AT THE DOOR, another
// node's or this one's: a session over on them is no session, whose cookie goes; a
// step-up is asked for; rows holding more than the caller was admitted on are no
// answer yet; and with no node to ask it is this server's trouble. No try is counted
// for any of them, and nothing is made past the one asked, which refused.
//
// Mutations: answer them all as a failed write; keep the cookie of a session over;
// change it here through what asks nothing of the session.
func TestAnOwnChangeRefusedElsewhereIsAnsweredAsHere(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]struct {
		err    error
		status int
		code   httpjson.Code
		over   bool
		lands  string
	}{
		"the session is over": {&authz.Refused{Over: true}, http.StatusUnauthorized,
			httpjson.CodeSessionRevoked, true, "issuer_flight_lost"},
		"a step-up": {&authz.Refused{Reason: authz.ReasonStepUp, Recency: iam.RecencyStepUp},
			http.StatusForbidden, httpjson.CodeStepUpRequired, false, "issuer_unfinished"},
		"newer rows": {&authz.Refused{Over: true, Newer: true}, http.StatusServiceUnavailable,
			httpjson.CodeUnavailable, false, "issuer_unfinished"},
		"no node": {statelog.ErrUnavailable, http.StatusServiceUnavailable, "", false, "issuer_unfinished"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for where, rig := range map[string]func(*testing.T) (*issuerRig, *ownedElsewhere, *writtenElsewhere){
				"elsewhere": ownRig, "here": ownRigHere} {
				for _, tc := range ownGestures {
					r, account, there := rig(t)
					account.err = want.err
					cookie, before := r.issuerSession(t, false, false, clock), r.changedHere()
					rec := r.post(t, tc.path, tc.body(t), cookie)
					if rec.Code != want.status || want.code != "" && codeOf(t, rec) != string(want.code) {
						t.Errorf("%s %s answered %d %s, want %d %s", tc.path, where, rec.Code, rec.Body, want.status, want.code)
					}
					if cleared := len(rec.Result().Cookies()) != 0; cleared != want.over {
						t.Errorf("%s %s cleared the cookie = %v, want %v", tc.path, where, cleared, want.over)
					}
					if changed := r.changedHere() - r.usedHere() - before; len(there.starts)+len(there.closes) != 0 || changed != 0 {
						t.Errorf("%s %s opened %v, closed %v and changed %d, want nothing", tc.path, where, there.starts,
							there.closes, changed)
					}
					if _, failures := r.audit.snapshot(); len(failures) != 0 {
						t.Errorf("%s %s counted %+v", tc.path, where, failures)
					}
				}
				r, account, _ := rig(t)
				account.err = want.err
				if _, outcome := r.linked(t, r.issuerSession(t, false, false, clock), func() {}); outcome != want.lands {
					t.Errorf("a link %s landed naming %q, want %q", where, outcome, want.lands)
				}
			}
		})
	}
}

// NOTHING TYPED OR MADE FOR THEM LEAVES THIS NODE IN THE CLEAR: no password, code or
// seed, and no recovery code, is in what another node is handed. READ AS HANDED OVER,
// not off the wire. And codes nobody can confirm are stored are shown to nobody.
//
// Mutations: hand over the seed as it was typed; the codes as they are shown; show them
// beside an answer that was lost.
func TestNothingOfAnOwnChangeCrossesInTheClear(t *testing.T) {
	t.Parallel()
	r, account, there := ownRig(t)
	cookie, enrolment, code := r.issuerSession(t, false, false, clock), enrolmentBody(t), appCode(t, clock)
	var typed struct{ Secret, Code string }
	if err := json.Unmarshal([]byte(enrolment), &typed); err != nil {
		t.Fatal(err)
	}
	r.post(t, "/auth/password", codedChange(password, newPassword, code), cookie)
	r.post(t, "/auth/totp", enrolment, cookie)
	var shown struct {
		Codes []string `json:"codes"`
	}
	rec := r.post(t, "/auth/totp/recovery", "", cookie)
	if err := json.Unmarshal(rec.Body.Bytes(), &shown); err != nil || len(shown.Codes) == 0 || len(account.changes) != 3 {
		t.Fatalf("answered %d %s (%v) after %d changes, want codes and three", rec.Code, rec.Body, err, len(account.changes))
	}
	sent, err := json.Marshal(map[string]any{"changes": account.changes, "spends": there.spends, "starts": there.starts})
	if err != nil {
		t.Fatal(err)
	}
	for _, clear := range append(shown.Codes, password, newPassword, code, typed.Secret, typed.Code) {
		if strings.Contains(string(sent), clear) {
			t.Errorf("%q is in what was handed over: %s", clear, sent)
		}
	}
	account.outcome = statelog.OutcomeUnknown
	rec = r.post(t, "/auth/totp/recovery", "", cookie)
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), `"codes"`) {
		t.Errorf("a set nobody can confirm answered %d %s, want 503 and no codes", rec.Code, rec.Body)
	}
}

// A CHANGE THAT LANDED IS NEVER ANSWERED AS ONE TO TRY AGAIN: where the session that
// follows it can't be opened, a new password asks for a sign-in with it, and a first
// factor for one with a code from it. Mutation: answer what the opening answered.
func TestAnOwnChangeThatLandedIsNotToTryAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path, says string
		restricted bool
		body       func(t *testing.T) string
	}{
		{"/auth/password", "password_changed", false, ownGestures[0].body},
		{"/auth/totp", "enrolled", true, enrolmentBody},
	} {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			r, account, there := ownRig(t)
			if tc.restricted {
				passwordOnly(r.estate)
			}
			there.openErr = errors.New("no data node took it")
			rec := r.post(t, tc.path, tc.body(t), r.issuerSession(t, false, tc.restricted, clock))
			if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), tc.says) ||
				!strings.Contains(rec.Body.String(), "ign in again with") {
				t.Errorf("answered %d %s, want 202 saying to sign in again", rec.Code, rec.Body)
			}
			if len(account.changes) != 1 || len(there.starts) != 0 {
				t.Errorf("changed %d times and opened %v, want one change and no session", len(account.changes), there.starts)
			}
		})
	}
}

// A CHANGE FOUND ALREADY MADE IS THIS REQUEST'S, whose first ask nobody answered: its
// operation is the request's own and all it stores came with it, so its person is
// answered as for any other. Mutation: ask of any one that no copy answered it.
func TestAnOwnChangeFoundAlreadyMadeIsAnsweredAsMade(t *testing.T) {
	t.Parallel()
	for i, says := range []string{"signed_in", "enrolled", "codes"} {
		own := ownGestures[i]
		t.Run(own.path, func(t *testing.T) {
			t.Parallel()
			r, account, _ := ownRig(t)
			account.made = true
			rec := r.post(t, own.path, own.body(t), r.issuerSession(t, false, false, clock))
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), says) {
				t.Errorf("answered %d %s, want 200 saying %q", rec.Code, rec.Body, says)
			}
			if emitted, _ := r.audit.snapshot(); len(emitted) == 0 {
				t.Error("nothing of it was announced")
			}
		})
	}
}

// A PASSWORD CHANGE NOBODY CAN CONFIRM IS NEVER TO TRY AGAIN: had it landed, the
// current password they would type is no longer theirs. They are told which to sign in
// with, here and through another node. Mutation: answer what every other write does.
func TestAPasswordChangeNobodyCanConfirmSaysWhichToSignInWith(t *testing.T) {
	t.Parallel()
	r, account, _ := ownRig(t)
	account.outcome = statelog.OutcomeUnknown
	here := newIssuerRig(t, nil)
	here.estate.unresolved = map[string]bool{"SetPassword": true}
	for where, rig := range map[string]*issuerRig{"here": here, "elsewhere": r} {
		rec := rig.post(t, "/auth/password", ownGestures[0].body(t), rig.issuerSession(t, false, false, clock))
		var said struct{ Detail, Outcome string }
		if err := json.Unmarshal(rec.Body.Bytes(), &said); err != nil || rec.Code != http.StatusServiceUnavailable ||
			said.Outcome != httpjson.OutcomeUnknown {
			t.Errorf("%s: answered %d %s (%v), want 503 and an unknown outcome", where, rec.Code, rec.Body, err)
		}
		if !strings.Contains(said.Detail, "Sign in with the new one") || strings.Contains(said.Detail, "ry again") {
			t.Errorf("%s: said %q, want which password to sign in with", where, said.Detail)
		}
	}
}

// SOMEBODY'S FIRST FACTOR, SET UP THROUGH ANOTHER NODE, ENDS THE SESSION THAT COULD
// ONLY ENROL AND OPENS A WHOLE ONE THERE: on the factor it has just stored and what the
// old session was opened at, judged on rows holding the enrolment.
//
// Mutations: open it here; leave After out; keep the restriction.
func TestAFirstFactorEnrolledElsewhereOpensAWholeSession(t *testing.T) {
	t.Parallel()
	r, account, there := ownRig(t)
	passwordOnly(r.estate)
	cookie := r.issuerSession(t, false, true, clock)
	before := r.here()
	rec := r.post(t, "/auth/totp", enrolmentBody(t), cookie)
	if rec.Code != http.StatusOK || len(there.starts) != 1 || len(there.closes) != 1 || len(account.changes) != 1 {
		t.Fatalf("answered %d %s; elsewhere it enrolled %d, closed %v and opened %v", rec.Code, rec.Body,
			len(account.changes), there.closes, there.starts)
	}
	if now := r.here(); now != before {
		t.Errorf("this node's own writer was asked for %d writes, want none", now-before)
	}
	enrolled, opened := account.changes[0].(iamdomain.AuthenticatorEnrolment), there.starts[0]
	want := iamdomain.SessionProof{Continues: &iamdomain.Counters{}, Factor: enrolled.CredentialID}
	if !enrolled.FirstFactor || !reflect.DeepEqual(opened.Proof, want) || opened.After != changedAt || opened.EnrolmentOnly {
		t.Errorf("enrolled %+v and opened %+v, want a whole session on %+v from %v", enrolled, opened, want, changedAt)
	}
	if bearerOf(t, r, rec).EnrolmentOnly {
		t.Error("the new session may still only enrol")
	}
}

// A SESSION SIGNED OUT BEFORE IT IS REPLACED IS REPLACED BY NOTHING: its end is what
// refuses, here and through another node, whether its person was confirming it is them
// on an issuer's session or setting up their first factor. They are signed out.
//
// Mutations: open the new session whatever the old one's end answered; answer "sign
// in again with a code" and leave the cookie.
func TestASessionSignedOutBeforeItIsReplacedIsReplacedByNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		path       string
		restricted bool
	}{
		{"confirming an issuer's session", "/auth/step-up", false},
		{"a first factor", "/auth/totp", true},
	} {
		body := func(t *testing.T) string {
			if tc.restricted {
				return enrolmentBody(t)
			}
			return `{"code":"` + appCode(t, clock) + `"}`
		}
		check := func(t *testing.T, r *issuerRig, opened func() int) {
			t.Helper()
			if tc.restricted {
				passwordOnly(r.estate)
			}
			cookie := r.issuerSession(t, !tc.restricted, tc.restricted, clock)
			before := opened()
			rec := r.post(t, tc.path, body(t), cookie)
			if rec.Code != http.StatusUnauthorized || codeOf(t, rec) != string(httpjson.CodeSessionRevoked) {
				t.Errorf("answered %d %s, want 401 %s", rec.Code, rec.Body, httpjson.CodeSessionRevoked)
			}
			if len(rec.Result().Cookies()) == 0 {
				t.Error("the cookie of a session that is over was left")
			}
			if now := opened(); now != before {
				t.Errorf("%d sessions were opened, want none", now-before)
			}
		}
		t.Run(tc.name+", elsewhere", func(t *testing.T) {
			t.Parallel()
			r, _, there := ownRig(t)
			there.closeErr = iamdomain.ErrSessionEnded
			check(t, r, func() int { return len(there.starts) + r.startCount() })
		})
		t.Run(tc.name+", here", func(t *testing.T) {
			t.Parallel()
			r := newIssuerRig(t, nil)
			r.estate.closeErr = iamdomain.ErrSessionEnded
			check(t, r, r.startCount)
		})
	}
}
