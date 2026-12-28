package authapi_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/logging"
)

// THE SIGN-IN THROUGH AN ISSUER ON A NODE WHOSE IDENTITY COPY IS OUT OF SERVICE:
// answered by another node's rows and written through it, as a password's is.

// elsewhereRig is an issuer rig whose copy is out, dana linked, its company asking f.
func elsewhereRig(t *testing.T, f config.IssuerSecondFactor) (*issuerRig, *writtenElsewhere, *answeredElsewhere) {
	t.Helper()
	there, rows := &writtenElsewhere{}, &answeredElsewhere{t: t}
	r := newIssuerRig(t, func(o *authapi.Options) {
		rows.estate = o.Directory.(*estate)
		o.Directory, o.Elsewhere = rows, there.asPerson
		o.SignIn = func() config.SignInPolicy {
			p := config.DefaultSignInPolicy()
			p.IssuerSecondFactor = f
			return p
		}
	})
	r.link(t, dana)
	r.estate.counters.Epoch, r.estate.counters.Generation = 4, 2
	return r, there, rows
}

// here is how many writes this node's own writer was asked for.
func (r *issuerRig) here() int {
	r.estate.mu.Lock()
	defer r.estate.mu.Unlock()
	return len(r.estate.starts) + len(r.estate.credentialOps) + len(r.estate.redemptions) + r.estate.closeCalls
}

// AN ISSUER'S SIGN-IN LOOKED UP ON ANOTHER NODE'S ROWS IS WRITTEN THERE: the session,
// and where the company asks one the code's use, by the person, judged on rows no
// older than the look-up's and inside one bound, on the issuer's word with the
// counters it was given at. The code's half is looked up on rows no older than the
// first's, whichever node it reaches. This node's own writer is asked for nothing.
// An administrator is known for one though no grant crosses.
//
// Mutations: open here; drop After, or the counters; ask the second half from
// nowhere; bound nothing.
func TestAnIssuersSignInLookedUpElsewhereIsWrittenThere(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		policy       config.IssuerSecondFactor
		admin, asked bool
	}{
		{"no second factor asked", config.IssuerFactorNone, false, false},
		{"a member, administrators asked", config.IssuerFactorAdmins, false, false},
		{"an administrator asked", config.IssuerFactorAdmins, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, there, _ := elsewhereRig(t, tc.policy)
			if tc.admin {
				r.estate.person.Grants = []iam.Grant{iam.GrantAdmin}
			}
			rec := r.signIn(t, dana)
			want := iamdomain.SessionProof{Issuer: r.estate.person.IssuerLink,
				VouchedAt: &iamdomain.Counters{Epoch: 4, Generation: 2}}
			from := []iamdomain.Through{{}}
			if tc.asked {
				if _, outcome := landedOn(t, rec); outcome != "issuer_second_factor" || len(there.starts) != 0 {
					t.Fatalf("landed naming %q with %d sessions, want the code asked for and none", outcome, len(there.starts))
				}
				flight := factorFlightOf(rec)
				if wrong := r.presentFactor(t, flight, "000000"); wrong.Code != http.StatusUnauthorized ||
					len(there.spends)+len(there.starts) != 0 {
					t.Errorf("a wrong code answered %d with %d writes, want 401 and none", wrong.Code,
						len(there.spends)+len(there.starts))
				}
				if rec = r.presentFactor(t, flight, appCode(t, clock)); rec.Code != http.StatusOK {
					t.Fatalf("the code answered %d %s", rec.Code, rec.Body)
				}
				if len(there.spends) != 1 || there.spends[0].After != lookedUpAt {
					t.Errorf("the codes used there are %+v, want one on rows no older than %v", there.spends, lookedUpAt)
				}
				want.Factor = "app"
				from = append(from, lookedUpThrough, lookedUpThrough)
			} else if screen, outcome := landedOn(t, rec); screen != "/dashboard#/" || outcome != "" {
				t.Fatalf("landed on %q (%q), want signed in", screen, outcome)
			}
			if len(there.starts) != 1 || r.here() != 0 {
				t.Fatalf("%d sessions opened there and %d writes asked for here, want one and none", len(there.starts), r.here())
			}
			if start := there.starts[0]; start.After != lookedUpAt || !reflect.DeepEqual(start.Proof, want) || start.IssuerSession == "" {
				t.Errorf("the session states %+v, want %+v on rows no older than %v, under the issuer's session",
					start, want, lookedUpAt)
			}
			for _, as := range there.as {
				if as != "jane.doe" {
					t.Errorf("written as %q, want the person", as)
				}
			}
			for _, due := range there.due {
				if due.IsZero() {
					t.Error("a write there may take for ever")
				}
			}
			if !reflect.DeepEqual(r.estate.issuerFrom, from) {
				t.Errorf("looked up from %+v, want %+v", r.estate.issuerFrom, from)
			}
		})
	}
}

// WHAT ENDED THE ISSUER'S WORD BETWEEN THE TWO HALVES USES NO CODE AND OPENS NOTHING,
// though this node's own copy has heard of none of it: the link removed or given to
// somebody else, the person suspended or signed out everywhere, each as the other
// node's rows say. Mutation: skip any of factorPerson's comparisons.
func TestTheCodeIsAskedOfWhoTheOtherNodeStillVouchesFor(t *testing.T) {
	t.Parallel()
	for name, since := range map[string]func(*estate){
		"the link removed": func(e *estate) { e.links = nil },
		// Somebody whose own authenticator the code presented is right for.
		"linked to somebody else": func(e *estate) {
			e.person.ID = "0192f00d-0000-7000-8000-00000000000b"
			e.links = map[string]string{e.person.IssuerLink: e.person.ID}
			e.person.Credentials = slices.Clone(e.person.Credentials)
			for i, c := range e.person.Credentials {
				if c.Method == iamdomain.MethodTOTP {
					e.person.Credentials[i].Verifier = sealedSeed(t, e.person.ID, c.ID, totpSeed)
				}
			}
		},
		"suspended":             func(e *estate) { e.person.Stage = iam.StageSuspended },
		"signed out everywhere": func(e *estate) { e.counters.Epoch++ },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, there, _ := elsewhereRig(t, config.IssuerFactorEveryone)
			flight := factorFlightOf(r.signIn(t, dana))
			since(r.estate)
			if rec := r.presentFactor(t, flight, appCode(t, clock)); rec.Code != http.StatusUnauthorized {
				t.Errorf("answered %d %s, want 401", rec.Code, rec.Body)
			}
			if len(there.spends)+len(there.starts)+r.here() != 0 {
				t.Errorf("used %d codes and opened %d sessions there, %d writes here; want none",
					len(there.spends), len(there.starts), r.here())
			}
		})
	}
}

// WITH NO ROWS TO GO BY IT IS THIS SERVER'S TROUBLE, in either half: never "you are no
// member", nothing opened, no code used and no failed try counted, and the code's
// flight stands for when a node answers. Mutation: answer nobody for the fault.
func TestWithNoRowsAnIssuersSignInIsUnavailable(t *testing.T) {
	t.Parallel()
	none := fmt.Errorf("no node: %w", authapi.ErrNoRows)
	r, there, rows := elsewhereRig(t, config.IssuerFactorEveryone)
	flight := factorFlightOf(r.signIn(t, dana))
	rows.err = none
	if screen, outcome := landedOn(t, r.signIn(t, dana)); screen != "/dashboard#/login" || outcome != "issuer_unavailable" {
		t.Errorf("landed on %q naming %q, want issuer_unavailable", screen, outcome)
	}
	if rec := r.presentFactor(t, flight, appCode(t, clock)); rec.Code != http.StatusServiceUnavailable || spent(rec) {
		t.Errorf("the code answered %d %s, its flight spent %v; want 503 and the flight kept", rec.Code, rec.Body, spent(rec))
	}
	if _, failures := r.audit.snapshot(); len(failures) != 0 || len(there.spends)+len(there.starts)+r.here() != 0 {
		t.Errorf("counted %+v, used %d and opened %d there, %d writes here; want nothing", failures,
			len(there.spends), len(there.starts), r.here())
	}
	rows.err = nil
	if rec := r.presentFactor(t, flight, appCode(t, clock)); rec.Code != http.StatusOK {
		t.Errorf("once a node answers the code is answered %d %s", rec.Code, rec.Body)
	}
	there.openErr = errors.New("no data node took it")
	flight = factorFlightOf(r.signIn(t, dana))
	if rec := r.presentFactor(t, flight, appCode(t, clock)); rec.Code != http.StatusServiceUnavailable || r.here() != 0 {
		t.Errorf("a session no node opens is answered %d %s with %d writes here, want 503 and none", rec.Code, rec.Body, r.here())
	}
}

// invitedElsewhere is [goesOut] with dana's live invitation on it.
type invitedElsewhere struct{ goesOut }

func (d invitedElsewhere) InvitationByID(ctx context.Context, id string) (iamdomain.InvitationRow, error) {
	return invitedEstate{d.estate}.InvitationByID(ctx, id)
}

// JOINING BY AN INVITATION NEEDS THIS NODE'S OWN COPY: with another node's rows alone
// nobody is enrolled, here or there, though the copy went out while they were at the
// issuer. Mutation: go on past the look-up.
func TestAnInvitationIsNeverRedeemedThroughAnotherNode(t *testing.T) {
	t.Parallel()
	there, out := &writtenElsewhere{}, &atomic.Bool{}
	r := newIssuerRig(t, func(o *authapi.Options) {
		o.Directory = invitedElsewhere{goesOut{answeredElsewhere{estate: o.Directory.(*estate), t: t}, out}}
		o.Sealer = stubSealer{address: dana.Email}
		o.Elsewhere = there.asPerson
	})
	where, flight := r.start(t, auth.PathAuthOIDCStart, `{"invitation":{"id":"`+invitationID+`","secret":"`+
		invitationSecret+`","login":"dana.lee","name":"Dana Lee"}}`, "")
	back, err := r.issuer.Authorize(where, dana)
	if err != nil {
		t.Fatal(err)
	}
	out.Store(true)
	if _, outcome := landedOn(t, r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, "")); outcome != "issuer_unavailable" {
		t.Errorf("landed naming %q, want issuer_unavailable", outcome)
	}
	if len(there.starts)+r.here() != 0 {
		t.Errorf("opened %d there and made %d writes here, want none", len(there.starts), r.here())
	}
}

// AN INVITATION REFUSED FOR WANT OF THE ACCOUNTS IS IN THE LOG, with its cause: the
// person is told only that sign-in is unavailable. Not parallel: it installs the
// process's log. Mutation: refuse without the line.
func TestAnInvitationRefusedForWantOfTheAccountsIsLogged(t *testing.T) {
	logs := &lockedBuffer{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })

	out, cause := &atomic.Bool{}, errors.New("no data node answered")
	r := newIssuerRig(t, func(o *authapi.Options) {
		o.Directory = invitedElsewhere{goesOut{answeredElsewhere{estate: o.Directory.(*estate), t: t, err: cause}, out}}
		o.Sealer = stubSealer{address: dana.Email}
	})
	where, flight := r.start(t, auth.PathAuthOIDCStart, `{"invitation":{"id":"`+invitationID+`","secret":"`+
		invitationSecret+`","login":"dana.lee","name":"Dana Lee"}}`, "")
	back, err := r.issuer.Authorize(where, dana)
	if err != nil {
		t.Fatal(err)
	}
	out.Store(true)
	if _, outcome := landedOn(t, r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, "")); outcome != "issuer_unavailable" {
		t.Errorf("landed naming %q, want issuer_unavailable", outcome)
	}
	if got := logs.String(); !strings.Contains(got, `"msg":"api_issuer_redemption_unavailable"`) ||
		!strings.Contains(got, cause.Error()) {
		t.Errorf("the refusal was logged as %q, want its cause", got)
	}
}

// THE NODE THAT IS ASKED TO SIGN IN DECIDES WHETHER THERE IS AN ISSUER: one whose
// settings name none opens nothing on a flight begun where they did, though the node
// that would open the session still trusts it. Mutation: drop the check from either
// route.
func TestANodeWhoseSettingsNameNoIssuerOpensNothingOnItsWord(t *testing.T) {
	t.Parallel()
	r, _, _ := elsewhereRig(t, config.IssuerFactorEveryone)
	flight := factorFlightOf(r.signIn(t, dana))
	there := &writtenElsewhere{}
	without := newIssuerRigFor(t, r.issuer, issuerClient, func(o *authapi.Options) {
		o.Directory = answeredElsewhere{estate: o.Directory.(*estate), t: t}
		o.Elsewhere, o.Issuer = there.asPerson, nil
		o.Bootstrap.API.Auth.OIDC = config.APIOIDC{}
	})
	without.link(t, dana)
	if rec := without.presentFactor(t, flight, appCode(t, clock)); rec.Code != http.StatusNotFound {
		t.Errorf("the code answered %d %s, want 404", rec.Code, rec.Body)
	}
	if len(there.spends)+len(there.starts)+without.here() != 0 {
		t.Errorf("used %d and opened %d there, %d writes here; want none", len(there.spends), len(there.starts), without.here())
	}
}
