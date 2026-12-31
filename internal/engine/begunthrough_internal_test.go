package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A SIGN-IN ENDS WITH THE SESSION IT WAS STARTED IN, at an MCP server's vendor and of a
// model by a code: finished once that is over it leaves nothing, for whoever is signed in
// at the vendor could be anybody by then. Ask Crewlet's ends with the session it was
// approved in, and a machine token's with that token. The CONTROL is each finished while
// its credential stands.
//
// Mutations: keep whatever comes back; go by Ask Crewlet's own grant; take a machine token
// for one that never ends; leave the sign-in waiting.
func TestASignInEndsWithTheSessionItWasStartedIn(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	browser := d.browserAt(false)
	v := newOAuthVendor(t)
	a, b := oauthNodes(t, v, "dcr")
	b.core.Store(d.node.core.Load())
	login := &fakeDeviceLogin{finish: make(chan error)}
	models := signInNode(t, coordmemory.NewFleet(), coordmemory.New(), "node-1", login)
	models.core.Store(d.node.core.Load())

	writer, ctx := d.node.IAMWriter(), t.Context()
	inBrowser := func(assisted bool) func(does func(context.Context, iam.Actor)) {
		return func(does func(context.Context, iam.Actor)) {
			browser.startOver(false, false)
			browser.signIn(false, false)
			browser.begin(assisted, does)
		}
	}
	through := func(name func() string) func(func(context.Context, iam.Actor)) {
		return func(does func(context.Context, iam.Actor)) {
			does(ctx, iam.Actor{Name: colleagueSeat, Kind: iam.ActorHuman, OperatorID: name()})
		}
	}
	token := through(func() string { return iam.MachineTokenName(d.mintToken()) })
	signedOut := func() error {
		_, err := writer.EndSessions(ctx, writer.Author(), d.colleague, "a case", caseOp())
		return err
	}
	for _, tc := range []struct {
		name  string
		begin func(does func(context.Context, iam.Actor))
		ends  func() error // nil where the credential stands
	}{
		{"a session", inBrowser(false), nil},
		{"a session signed out", inBrowser(false), signedOut},
		{"a session, everybody signed out", inBrowser(false), func() error {
			_, err := writer.InvalidateAll(ctx, caseOp(), "a case")
			return err
		}},
		{"Ask Crewlet", inBrowser(true), nil},
		{"Ask Crewlet, approved in a session signed out", inBrowser(true), signedOut},
		{"a token of a node's file", through(func() string { return iam.TokenLoginPrefix + "ci" }), nil},
		{"a machine token", token, nil},
		{"a machine token, its person signed out everywhere", token, signedOut},
		{"a machine token revoked", token, func() error {
			_, err := writer.RevokeCredential(ctx, iamdomain.CredentialRevocation{PersonID: d.colleague, CredentialID: d.token,
				OpID: caseOp(), Reason: "a case"})
			return err
		}},
	} {
		var atVendor SignInStarted
		var ofModel coord.DeviceSignIn
		tc.begin(func(ctx context.Context, by iam.Actor) {
			var err error
			atVendor, err = a.StartMCPSignIn(ctx, "vendor", by)
			d.must(tc.name+": start a sign-in at the vendor", err)
			ofModel, err = models.StartDeviceSignIn(ctx, "codex-review", by)
			d.must(tc.name+": start a model's sign-in", err)
		})
		if tc.ends != nil {
			d.must(tc.name, tc.ends())
		}
		exchanged, _, _ := v.counts()
		code, state := v.authorize(t, atVendor.AuthorizeURL)
		_, err := completeMCP(ctx, b, SignInLanding{State: state, Code: code, Issuer: v.srv.URL})
		login.finish <- nil
		record, _, read := b.backends.Fleet.OAuthSignIn(ctx, coord.MCPGrantFamily, "vendor")
		d.must("read the sign-in", read)
		now, _, _ := v.counts()
		if tc.ends == nil {
			if err != nil || now != exchanged+1 || record.Status != coord.OAuthSignInApproved {
				t.Errorf("%s: the sign-in at the vendor ends as %s after %d codes were exchanged (%v), want it approved after one",
					tc.name, record.Status, now-exchanged, err)
			}
			statusOn(t, models, ofModel.ID, coord.DeviceApproved)
			continue
		}
		var refused *SignInRefusal
		if !errors.As(err, &refused) || refused.Status != http.StatusForbidden || now != exchanged {
			t.Errorf("%s: finished at the vendor = %v, %d codes exchanged; want it refused before any is", tc.name, err, now-exchanged)
		}
		if record.Status != coord.OAuthSignInFailed || !strings.Contains(record.Detail, "has ended") {
			t.Errorf("%s: the page reads the sign-in as %s, %q; want it failed over the session's end", tc.name, record.Status, record.Detail)
		}
		if got := statusOn(t, models, ofModel.ID, coord.DeviceFailed); got.Detail != errStarterOut.Error()+"; start it again" {
			t.Errorf("%s: the model's sign-in says %q, want %q", tc.name, got.Detail, errStarterOut)
		}
	}
}

// WHERE NOBODY CAN TELL WHETHER THE SESSION STANDS NOTHING IS KEPT, and a sign-in at a
// vendor isn't used up either: approved again once somebody can, it is finished. A model's
// is approved once, so its node asks again itself.
//
// Mutations: keep it where nobody can tell; spend the state first; ask of a model's once.
func TestASignInWaitsForWhoeverCanTellOfItsSession(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	v := newOAuthVendor(t)
	a, b := oauthNodes(t, v, "dcr")
	login := &fakeDeviceLogin{finish: make(chan error)}
	models := signInNode(t, coordmemory.NewFleet(), coordmemory.New(), "node-1", login)
	by := iam.ActorFor(d.administrator())

	started, err := a.StartMCPSignIn(t.Context(), "vendor", by)
	d.must("start a sign-in at the vendor", err)
	code, state := v.authorize(t, started.AuthorizeURL)
	landing := SignInLanding{State: state, Code: code, Issuer: v.srv.URL}
	var refused *SignInRefusal
	if _, err := completeMCP(t.Context(), b, landing); !errors.As(err, &refused) || refused.Status != http.StatusServiceUnavailable {
		t.Errorf("finished on a node without rows = %v, want it asked for again", err)
	}
	b.core.Store(d.node.core.Load())
	if _, err := completeMCP(t.Context(), b, landing); err != nil {
		t.Errorf("finished once the node can tell = %v, want it signed in", err)
	}

	var answers []error
	models.starterAsks = func(ctx context.Context, name string) error {
		if len(answers) == 1 {
			models.core.Store(d.node.core.Load())
		}
		answers = append(answers, models.starterStands(ctx, name))
		return answers[len(answers)-1]
	}
	model, err := models.StartDeviceSignIn(t.Context(), "codex-review", by)
	d.must("start a model's sign-in", err)
	login.finish <- nil
	statusOn(t, models, model.ID, coord.DeviceApproved)
	if len(answers) != 2 || !errors.Is(answers[0], errStarterUnknown) {
		t.Errorf("a node that had no rows as a model's sign-in was approved was told %v, want that it can't tell and then nothing", answers)
	}
}

// AN APPROVED LOGIN IS ASKED FOR UNTIL THIS NODE CAN TELL whose it is, for a minute. A
// sign-in that is over, by its person or with its node, asks once and on time of its own,
// and no question that nobody answers holds it up.
//
// Mutations: ask once; ask for ever; ask again once the run is over; ask on a context that
// is over; wait a question out.
func TestAnApprovedLoginIsAskedForUntilThisNodeCanTell(t *testing.T) {
	t.Parallel()
	unknown := fmt.Errorf("%w: a case", errStarterUnknown)
	const forEver = 500
	for name, tc := range map[string]struct {
		answers []error // each question's, the last one every later one's
		hangs   bool    // a question is answered as its own time is over
		over    bool    // the run is over before
		ends    time.Duration
		want    error
		asked   int // 0 where that isn't told
		took    time.Duration
	}{
		"it stands":             {answers: []error{nil}, asked: 1},
		"it is over":            {answers: []error{errStarterOut}, want: errStarterOut, asked: 1},
		"it can tell later":     {answers: []error{unknown, unknown, nil}, asked: 3, took: 2 * starterAskPause},
		"it never can":          {answers: []error{unknown}, want: errStarterUnknown, took: statelog.StallGrace},
		"the run was over":      {answers: []error{unknown}, over: true, want: errStarterUnknown, asked: 1},
		"the run was, it stood": {answers: []error{nil}, over: true, asked: 1},
		"the run ends then": {answers: []error{unknown}, ends: 5 * starterAskPause / 2, want: errStarterUnknown, asked: 3,
			took: 5 * starterAskPause / 2},
		"nobody answers": {hangs: true, over: true, want: errStarterUnknown, asked: 1, took: starterAskBudget},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				run, end := context.WithCancel(t.Context())
				defer end()
				if tc.over {
					end()
				} else if tc.ends > 0 {
					time.AfterFunc(tc.ends, end)
				}
				var asked int
				var e Engine
				e.starterAsks = func(ctx context.Context, name string) error {
					if asked++; ctx.Err() != nil || name != "a session" {
						t.Errorf("question %d is of %q, with %v left of its time", asked, name, ctx.Err())
					}
					switch {
					case tc.hangs:
						<-ctx.Done()
						return fmt.Errorf("%w: %w", errStarterUnknown, ctx.Err())
					case asked > forEver:
						return nil
					}
					return tc.answers[min(asked, len(tc.answers))-1]
				}
				began := time.Now()
				err := e.awaitStarter(run, "a session")
				if took := time.Since(began); !errors.Is(err, tc.want) || took != tc.took || tc.asked != 0 && asked != tc.asked {
					t.Errorf("it is told %v after %s and %d questions, want %v after %s and %d", err, took, asked, tc.want, tc.took, tc.asked)
				}
			})
		})
	}
}

// WHOEVER IS BACK FROM A VENDOR IS ASKED ABOUT FOR AS LONG AS A BROWSER WAITS, not for as long
// as a sign-in that goes on without one, and for that long also where they leave: what the
// vendor handed out it hands out once.
//
// Mutations: ask for as long as for a sign-in that nobody waits for; ask once they left once.
func TestALandingIsAskedAboutForAsLongAsABrowserWaits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var e Engine
		e.starterAsks = func(context.Context, string) error { return errStarterUnknown }
		left, leave := context.WithCancel(t.Context())
		leave()
		began := time.Now()
		err := e.awaitLanded(left, "a session")
		if took := time.Since(began); !errors.Is(err, errStarterUnknown) || took != oauthStoreBudget {
			t.Errorf("it is told %v after %s, want %v after %s", err, took, errStarterUnknown, oauthStoreBudget)
		}
	})
}

// A SESSION THAT ENDS WHILE THE VENDOR ANSWERS KEEPS NOTHING EITHER: the grant is revoked
// there and is nowhere here, and so it is where this node can't tell any more. What was held
// before stays. One that can again in a moment keeps it. The CONTROL is one that stands.
//
// Mutations: ask before the code is exchanged alone; ask once.
func TestASessionThatEndsAsTheVendorAnswersKeepsNothing(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	v := newOAuthVendor(t)
	a, b := oauthNodes(t, v, "dcr")
	lost := func() error { b.core.Store(nil); return nil }
	signedOut := func() error {
		_, err := d.node.IAMWriter().CloseSession(t.Context(), d.lineage, d.admin, "a case", caseOp())
		return err
	}
	for _, tc := range []struct {
		name   string
		during func() error
		again  bool  // this node can tell once it was asked
		over   bool  // the grant that the case before kept is held
		says   error // nil where the grant is kept
	}{
		{name: "this node can't tell any more", during: lost, says: errStarterUnknown},
		{name: "it can't tell for a moment", during: lost, again: true},
		{name: "signed out, where one was held before", during: signedOut, over: true, says: errStarterOut},
		{name: "signed out", during: signedOut, says: errStarterOut},
		{name: "it stands", during: func() error { return nil }},
	} {
		b.core.Store(d.node.core.Load())
		if !tc.over {
			if _, err := b.SignOutMCPServer(t.Context(), "vendor", signingJane); err != nil && !errors.Is(err, ErrMCPNotSignedIn) {
				t.Fatalf("%s: give up what the case before kept: %v", tc.name, err)
			}
		}
		b.landingWait = starterAskPause / 10
		if tc.again {
			b.landingWait = 0
		}
		b.starterAsks = func(ctx context.Context, name string) error {
			err := b.starterStands(ctx, name)
			if tc.again {
				b.core.Store(d.node.core.Load())
			}
			return err
		}
		d.signIn()
		started, err := a.StartMCPSignIn(t.Context(), "vendor", iam.ActorFor(d.administrator()))
		d.must(tc.name+": start the sign-in", err)
		code, state := v.authorize(t, started.AuthorizeURL)
		v.mu.Lock()
		v.exchanging = func() {
			if err := tc.during(); err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
		}
		v.revoked = nil
		v.mu.Unlock()
		exchanged, _, _ := v.counts()
		_, err = completeMCP(t.Context(), b, SignInLanding{State: state, Code: code, Issuer: v.srv.URL})
		held, readErr := b.HeldMCPGrant(t.Context(), "vendor")
		d.must(tc.name+": read the grant", readErr)
		record, _, readErr := b.backends.Fleet.OAuthSignIn(t.Context(), coord.MCPGrantFamily, "vendor")
		d.must(tc.name+": read the sign-in", readErr)
		v.mu.Lock()
		issued, revoked, now := v.current, slices.Clone(v.revoked), v.exchanges
		v.mu.Unlock()
		if now != exchanged+1 {
			t.Fatalf("%s: %d codes were exchanged, want one", tc.name, now-exchanged)
		}
		if tc.says == nil {
			if err != nil || !held || len(revoked) != 0 || record.Status != coord.OAuthSignInApproved {
				t.Errorf("%s: it ends as %s with a grant held = %v and %v revoked (%v), want it kept", tc.name, record.Status, held, revoked, err)
			}
			continue
		}
		var refused *SignInRefusal
		if !errors.As(err, &refused) || !strings.Contains(refused.Reason, tc.says.Error()) || held != tc.over || !slices.Equal(revoked, []string{issued}) {
			t.Errorf("%s: finished = %v with a grant held = %v and %v revoked, want it refused, held = %v and %q revoked",
				tc.name, err, held, revoked, tc.over, issued)
		}
		if record.Status != coord.OAuthSignInFailed || !strings.Contains(record.Detail, tc.says.Error()) {
			t.Errorf("%s: the page reads the sign-in as %s, %q; want it failed over %q", tc.name, record.Status, record.Detail, tc.says)
		}
	}
}

// WHETHER A SESSION STANDS IS SAID ON ROWS THAT HOLD EVERY END THERE IS: of one signed out
// elsewhere, or just now, this node's rows say nothing until they have it. Where the log
// ends is proved by a barrier, since a former leader's word on it may be old.
//
// Mutations: say it on the rows as they are; take the broker's word.
func TestASessionStandsOnlyOnRowsThatHoldTheWholeLog(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	ctx, name := t.Context(), iam.SessionName(d.lineage)
	_, before := d.identityLog()
	written := d.written()
	if stands, err := d.node.CredentialStands(ctx, name); err != nil || !stands {
		t.Fatalf("the premise: a session that nobody ended stands = %v (%v)", stands, err)
	}
	if _, end := d.identityLog(); end != before+1 || written() != 0 {
		t.Errorf("asked for, the log goes from %d to %d with %d changes in it, want one barrier", before, end, written())
	}
	letGo := d.endInTheLogAlone(d.lineage)
	if stands, err := d.node.CredentialStands(ctx, name); stands || err == nil {
		t.Errorf("signed out in the log alone, the session stands = %v (%v), want nothing said of it", stands, err)
	}
	d.must("sign the session out", letGo())
	if stands, err := d.node.CredentialStands(ctx, name); stands || err != nil {
		t.Errorf("signed out on the rows, the session stands = %v (%v), want it over", stands, err)
	}
}

// NOR IS IT SAID OF ROWS PUT IN PLACE SINCE THE WAIT: where the file was replaced, both begin again,
// and over two swaps nothing is said.
//
// Mutation: wait once and read whatever file is there.
func TestASessionStandsOnlyInTheFileThatWasWaitedFor(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	name := iam.SessionName(d.lineage)
	_, before := d.identityLog()
	if stands, err := d.node.standsInFile(t.Context(), &reopened{swaps: 1}, name); err != nil || !stands {
		t.Errorf("over one swap it stands = %v (%v), want true", stands, err)
	}
	if _, end := d.identityLog(); end != before+2 {
		t.Errorf("over one swap the log goes from %d to %d, want a barrier for each file", before, end)
	}
	if stands, err := d.node.standsInFile(t.Context(), &reopened{swaps: 2}, name); stands || !errors.Is(err, statelog.ErrFileReplaced) {
		t.Errorf("over two swaps it stands = %v (%v), want nothing said", stands, err)
	}
}

// reopened is a file replaced under each of so many asks, which each count it before and after.
type reopened struct{ asked, swaps uint64 }

func (r *reopened) Opening() uint64 {
	r.asked++
	return min(r.asked/2, r.swaps)
}

// A COPY OUT OF SERVICE SAYS OF NOTHING THAT IT STANDS, though it holds the session and the
// token: it is out because it may lack the very end that is asked about. Another data node's
// rows say it, and where none answers nobody can tell.
//
// Mutation: take the copy's own word where no data node answers.
func TestACopyOutOfServiceProvesNothing(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	served := &directoryCopy{}
	served.set(d.node.IAM())
	for _, name := range []string{iam.SessionName(d.lineage), iam.MachineTokenName(d.token)} {
		ask := func(through func(estate.Asker) estate.Asker) (bool, error) {
			e := statelessWithDirectoryOver(t, served, through)
			e.core.Store(d.node.core.Load())
			e.local = localWith(e, time.Now, func(context.Context, *core) copyVerdict { return wrongOn(iamdomain.Domain{}.Name()) })
			e.identityOut(t.Context())
			landed(e.local)
			return e.CredentialStands(t.Context(), name)
		}
		if stands, err := ask(servedByNobody); stands || err == nil {
			t.Errorf("with no data node to ask, %s stands = %v (%v), want nothing said of it", name, stands, err)
		}
		waitUntil(t, 20*time.Second, name+" stands, as another data node says", func() bool {
			stands, err := ask(func(q estate.Asker) estate.Asker { return q })
			return stands && err == nil
		})
	}
}

// NOTHING IS SAID TO STAND THAT NO ROWS OR FILE CAN END: Ask Crewlet's own grant, somebody's
// login, no name at all. A developer's is their node's file's.
func TestOnlyACredentialWithAnEndStands(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	for name, want := range map[string]bool{auth.DevPrincipalLoginPrefix + "laptop": true, iam.AssistName(uuid.New()): false,
		"dana.founder": false, "": false} {
		if stands, err := d.node.CredentialStands(t.Context(), name); stands != want || (err == nil) != want {
			t.Errorf("%q stands = %v (%v), want %v", name, stands, err, want)
		}
	}
}

// WHAT THE VENDOR DOESN'T END OF A GRANT THAT NOBODY KEEPS IS SAID, and how a person ends it
// there: nothing here holds it any more, so nobody could find out later. The CONTROL is one
// that is revoked.
//
// Mutations: say nothing of it; call one that has no address for it revoked.
func TestAGrantThatNobodyKeepsAndTheVendorDoesNotEndIsSaid(t *testing.T) {
	t.Parallel()
	const byHand = ". Remove Crewlet in vendor's own settings to end the access there"
	for keeps, says := range map[string]string{
		"":            "",
		"refuses":     "; nothing was kept, and vendor did not revoke the access (",
		"offers none": "; nothing was kept, and the access may still stand at vendor" + byHand,
	} {
		v := newOAuthVendor(t)
		v.keeps = keeps
		a, b := oauthNodes(t, v, "dcr")
		started, err := a.StartMCPSignIn(t.Context(), "vendor", signingJane)
		if err != nil {
			t.Fatal(err)
		}
		code, state := v.authorize(t, started.AuthorizeURL)
		b.starterAsks = func(context.Context, string) error { return errStarterOut }
		_, err = completeMCP(t.Context(), b, SignInLanding{State: state, Code: code, Issuer: v.srv.URL})
		refused, ok := errors.AsType[*SignInRefusal](err)
		if !ok || !strings.HasPrefix(refused.Reason, errStarterOut.Error()+says) || strings.HasSuffix(refused.Reason, byHand) != (says != "") ||
			keeps == "" && refused.Reason != errStarterOut.Error() {
			t.Errorf("%q: it says %v", keeps, err)
		}
		if held, err := b.HeldMCPGrant(t.Context(), "vendor"); err != nil || held {
			t.Errorf("%q: a grant is held: %t, %v", keeps, held, err)
		}
	}
}

// swaps is a fleet whose first write over a secret comes too late, as one does where somebody
// else has signed in meanwhile, and which records no grant where a case says so.
type swaps struct {
	grantFleet
	late, unrecorded *atomic.Bool
	// unheard is that the next write over a secret, which lands, is said to have failed.
	unheard *atomic.Bool
}

func (o swaps) UpdateSecret(ctx context.Context, s coord.SecretRecord, version uint64) (bool, error) {
	if o.late.CompareAndSwap(true, false) {
		return false, nil
	}
	wrote, err := o.grantFleet.UpdateSecret(ctx, s, version)
	if o.unheard.CompareAndSwap(true, false) && err == nil {
		return false, errors.New("the store gave no answer")
	}
	return wrote, err
}

func (o swaps) UpdateOAuthGrant(ctx context.Context, fam coord.GrantFamily, g coord.OAuthGrant) (coord.OAuthGrant, bool, error) {
	if o.unrecorded.Load() {
		return coord.OAuthGrant{}, false, errors.New("the store is away")
	}
	return o.grantFleet.UpdateOAuthGrant(ctx, fam, g)
}

// WHOEVER SIGNS IN AGAIN HAS THE NEW GRANT SEALED AND RECORDED BEFORE THE ONE IT REPLACES IS
// REVOKED: a vendor takes its time, and until the record names what is sealed a renewal finds
// nobody signed in. It is revoked once, however often the write is tried, and also where the
// record can't be written, since nobody else could end it then.
//
// Mutations: revoke it first; revoke it before the record; revoke it at every try; leave it
// where nothing could be recorded; take a write that nobody answered for one that failed.
func TestASignInAgainIsKeptBeforeWhatItReplacesIsRevoked(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ late, unheard, unrecorded bool }{
		"somebody else was first":         {late: true},
		"nobody heard that it was sealed": {unheard: true},
		"it can't be recorded":            {late: true, unrecorded: true},
	} {
		v := newOAuthVendor(t)
		a, b := oauthNodes(t, v, "dcr")
		// kept is the refresh token that is sealed, and whether the record names its grant.
		kept := func() (string, bool) {
			row, _, err := fleetsecrets.New(a.backends.Fleet, a.cipher).Estate().Held(t.Context(), grantRow(coord.MCPGrantFamily, "vendor"))
			var g sealedGrant
			if err != nil || json.Unmarshal([]byte(row.Value), &g) != nil {
				t.Errorf("what is sealed reads %+v, %v", g, err)
			}
			named, _, err := a.backends.Fleet.OAuthGrant(t.Context(), coord.MCPGrantFamily, "vendor")
			if err != nil {
				t.Errorf("read the grant's record: %v", err)
			}
			return g.Refresh, named.Grant == g.Grant
		}
		signIn(t, v, a, b)
		first, _ := kept()
		var meanwhile string
		var named bool
		v.mu.Lock()
		v.revoking = func() { meanwhile, named = kept() }
		v.mu.Unlock()
		over := swaps{b.backends.Fleet, &atomic.Bool{}, &atomic.Bool{}, &atomic.Bool{}}
		over.late.Store(tc.late)
		over.unheard.Store(tc.unheard)
		over.unrecorded.Store(tc.unrecorded)
		b.backends.Fleet = over

		started, err := a.StartMCPSignIn(t.Context(), "vendor", signingJane)
		if err != nil {
			t.Fatalf("start the second sign-in: %v", err)
		}
		code, state := v.authorize(t, started.AuthorizeURL)
		if _, err = completeMCP(t.Context(), b, SignInLanding{State: state, Code: code, Issuer: v.srv.URL}); (err != nil) != tc.unrecorded {
			t.Errorf("%s: the second sign-in ends in %v", name, err)
		}
		v.mu.Lock()
		if over.late.Load() || over.unheard.Load() || !slices.Equal(v.revoked, []string{first}) || meanwhile != v.current ||
			meanwhile == first || named == tc.unrecorded {
			t.Errorf("%s: %q is revoked while %q is kept and named = %t, want %q revoked once %q is",
				name, v.revoked, meanwhile, named, first, v.current)
		}
		v.mu.Unlock()
	}
}
