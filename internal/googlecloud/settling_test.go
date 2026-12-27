package googlecloud_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/googleauth"
	"github.com/crewlet/crewlet/internal/googlecloud"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// lane is the one lane a Google Cloud seat has.
const lane = seataccess.LaneGoogleCloud

// withMonitoring binds Google's Monitoring server for every seat, so the
// seat's tool reads as a server's does rather than as no server at all.
func (w *syncWorld) withMonitoring() *syncWorld {
	w.company.MCPServers = []config.MCPServer{{Name: "google-cloud-monitoring", Transport: config.TransportHTTP,
		URL: "https://monitoring.googleapis.com/mcp", Shared: org.Off()}}
	return w
}

// tool is the seat's tool as the Agents tab reads it now, and as it reads
// with no settling at all.
func (w *syncWorld) tool() (seataccess.ToolState, string, seataccess.ToolState) {
	w.t.Helper()
	lr := w.record().Lanes[lane]
	want, _ := seataccess.DesiredOf(w.company, &w.company.Roles[0], lane)
	state, reason := seataccess.ToolOf(w.company, "sre", lane, want, lr.Observed, lr.Settling, w.fleet())
	return state, reason, seataccess.ToolStateOf(w.company, "sre", lane, want, lr.Observed)
}

// wantWaiting fails the test unless the seat's tool waits on reason, the lane
// recording when it ends no later than window from now.
func (w *syncWorld) wantWaiting(reason string, window time.Duration) {
	w.t.Helper()
	if state, said, _ := w.tool(); state != seataccess.ToolWaiting || said != reason {
		w.t.Fatalf("the tool reads %s %q, want waiting on %q", state, said, reason)
	}
	s := w.record().Lanes[lane].Settling
	if left := s.Until.Until(w.fleet()); left <= 0 || left > window {
		w.t.Errorf("the lane waits on %q for %s more, want at most %s", s.Reason, left, window)
	}
}

// fleet is the world's clock as the fleet's time, measured with no error.
func (w *syncWorld) fleet() fleettime.Clock { return fleettime.New(w.clock.now, nil) }

// wantSettled fails the test unless the seat's tool reads as it would with
// nothing settling.
func (w *syncWorld) wantSettled(label string) {
	w.t.Helper()
	if state, said, plain := w.tool(); state != plain || said != "" {
		w.t.Fatalf("%s: the tool reads %s %q, want %s with no reason", label, state, said, plain)
	}
}

// googleStillGranting is the token issuer's judgment of a mint Google refused
// now: Google still applying a grant, which waits on nobody, rather than the
// refusal it says ([googlecloud.GrantSettled], engine/googlecloudtoken.go).
func (w *syncWorld) googleStillGranting() bool {
	return !googlecloud.GrantSettled(w.record()).Passed(seataccess.SettleClock(w.fleet()))
}

// A GRANT IS GOOGLE STILL GRANTING FOR GRANTSETTLE PAST ITS WRITE, AND NO
// LONGER: a token refused until then waits on nobody, across a quiet pass just
// inside the window, and is the refusal it says from then on.
//
// Mutation: shorten the grant's window, and the quiet pass clears the wait
// before Google's documented propagation has run.
func TestAGrantIsGoogleStillGrantingForGrantSettleAndNoLonger(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, "", projectWeb)
	granted := w.clock.now()
	noFindings(t, "turning on", w.sync())
	if s := w.record().Lanes[lane].Settling; s == nil || s.Reason != googlecloud.ReasonGranting ||
		!w.clock.now().Equal(granted) {
		t.Fatalf("turning on recorded %+v by %v, want the grant's wait from %v: the case's own premise",
			s, w.clock.now(), granted)
	}
	w.clock.at(granted.Add(googlecloud.GrantSettle - 30*time.Second))
	noFindings(t, "a quiet pass just inside the window", w.sync())
	if !w.googleStillGranting() {
		t.Fatal("a refusal 30 s before the grant's window ends reads as plain, want Google still granting")
	}
	w.clock.at(granted.Add(googlecloud.GrantSettle))
	if w.googleStillGranting() {
		t.Fatal("a refusal once the grant's window ended reads as Google still granting, want it plain")
	}
}

// AN ACCOUNT MADE WITH NO GRANT WRITTEN WAITS ONLY ITS CREATING WINDOW: with
// no Token Creator grant the provisioner cannot mint the seat's token at all,
// so once a pass past the read-back bound has cleared the creation's wait, a
// refusal is the refusal it says, not Google still granting.
//
// Mutation: hold the creation's wait for GrantSettle, and that refusal still
// reads as Google granting.
func TestAnAccountMadeWithNoGrantWaitsOnlyItsCreatingWindow(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, "", projectWeb)
	email := googleauth.AccountEmail(googlecloud.AccountID(testCompany, "sre"), identity)
	w.f.edit(func(f *fakeGoogle) {
		f.refuse["POST /v1/projects/"+identity+"/serviceAccounts/"+email+":setIamPolicy"] = http.StatusForbidden
	})
	made := w.clock.now()
	w.sync()
	if s := w.record().Lanes[lane].Settling; s == nil || s.Reason != googlecloud.ReasonCreating {
		t.Fatalf("a creation whose grant was refused recorded %+v, want only the creation's wait: the case's "+
			"own premise", s)
	}
	w.clock.at(made.Add(googlecloud.ObserveBudget + time.Second))
	w.sync()
	if w.googleStillGranting() {
		t.Fatalf("past the creation's window with no grant written, a refusal reads as Google still granting "+
			"(the lane holds %+v), want it plain", w.record().Lanes[lane].Settling)
	}
}

// THE TOOL WAITS WHILE GOOGLE APPLIES CREWLET'S WRITE, AND THE SYNC DOES NOT:
// a seat turned on ends OK with no finding, and its tool reads waiting on the
// grant for up to ten minutes, which its first token waits on; dropping a
// project reads waiting on the change for the read-back bound. Each ends by
// itself, and the next pass clears it from the ledger.
func TestTheToolWaitsWhileGoogleAppliesAWrite(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, "", projectWeb, projectData).withMonitoring()
	noFindings(t, "turning on", w.sync())
	if got := w.record().Lanes[lane].Sync; got.Outcome != seataccess.OutcomeOK {
		t.Fatalf("turning on ended %s, want OK: Google's delay is nobody's step", got.Outcome)
	}
	w.wantWaiting(googlecloud.ReasonGranting, googlecloud.GrantSettle)

	// A QUIET PASS INSIDE THE WINDOW keeps it: the ledger holds it fleet-wide.
	w.clock.advance(time.Minute)
	noFindings(t, "a quiet pass", w.sync())
	w.wantWaiting(googlecloud.ReasonGranting, googlecloud.GrantSettle)

	w.clock.advance(googlecloud.GrantSettle)
	w.wantSettled("ten minutes after the grant")
	noFindings(t, "the pass after", w.sync())
	if s := w.record().Lanes[lane].Settling; s != nil {
		t.Fatalf("the ledger still holds %+v once it ended", s)
	}

	w.seat().Projects = []string{projectWeb}
	noFindings(t, "dropping a project", w.sync())
	w.wantRoles(projectData, "")
	w.wantWaiting(googlecloud.ReasonApplying, googlecloud.ObserveBudget)
	w.clock.advance(googlecloud.ObserveBudget)
	w.wantSettled("past the read-back bound")
}

// A NEW ACCOUNT IS GOOGLE STILL CREATING IT, for the read-back bound after it
// is made: the create step says so, and a later step that writes a grant
// replaces it with the grant's wait.
func TestANewAccountIsGoogleStillCreatingIt(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, "", projectWeb)
	session, err := w.vendor.Open(t.Context(), w.open())
	if err != nil {
		t.Fatal(err)
	}
	want := seataccess.Desired{Enabled: true, Level: config.GoogleCloudLevelViewer, Scope: []string{projectWeb}}
	res, err := session.Apply(t.Context(), seataccess.ApplyInput{
		Seat: seataccess.SeatRef{Handle: "sre"}, Lane: lane,
		Step: seataccess.Step{Op: seataccess.OpCreate, Index: 0, Verb: seataccess.VerbCreate}, Want: want,
	})
	if err != nil {
		t.Fatal(err)
	}
	if s := res.Settling; s == nil || s.Reason != googlecloud.ReasonCreating ||
		s.Until.Sub(w.clock.now()) > googlecloud.ObserveBudget || !s.Until.After(w.clock.now()) {
		t.Fatalf("the create step answers %+v, want Google still creating it for the read-back bound", s)
	}
	res, err = session.Apply(t.Context(), seataccess.ApplyInput{
		Seat: seataccess.SeatRef{Handle: "sre"}, Lane: lane,
		Step: seataccess.Step{Op: seataccess.OpCreate, Index: 1, Verb: seataccess.VerbGrant}, Want: want,
		Prior: []seataccess.StepResult{res},
	})
	if err != nil || res.Settling == nil || res.Settling.Reason != googlecloud.ReasonGranting {
		t.Fatalf("the token grant answers %+v, %v; want Google still applying the grant", res.Settling, err)
	}
}

// A GRANT WRITTEN BY A STEP THAT THEN FAILED STILL SETTLES: a level step on
// an account its token grant is missing from writes that grant first, and
// Google applies it whatever the read-back after it showed, so the step
// answers its wait beside its failure, and a refused token in that window is
// Google still granting ([googlecloud.GrantSettled]).
//
// Mutation: answer a delegate's failure with no result, and the grant's wait
// is lost.
func TestAGrantWrittenByAStepThatThenFailedStillSettles(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, "", projectWeb)
	session, err := w.vendor.Open(t.Context(), w.open())
	if err != nil {
		t.Fatal(err)
	}
	want := seataccess.Desired{Enabled: true, Level: config.GoogleCloudLevelViewer, Scope: []string{projectWeb}}
	made, err := session.Apply(t.Context(), seataccess.ApplyInput{
		Seat: seataccess.SeatRef{Handle: "sre"}, Lane: lane,
		Step: seataccess.Step{Op: seataccess.OpCreate, Index: 0, Verb: seataccess.VerbCreate}, Want: want,
	})
	if err != nil {
		t.Fatal(err)
	}
	// EVERY READ-BACK OF THE GRANT IS STALE past the bound, so the step fails
	// after its write.
	w.f.edit(func(f *fakeGoogle) { f.lag = 1 << 20 })
	written := w.clock.now()
	res, err := session.Apply(t.Context(), seataccess.ApplyInput{
		Seat: seataccess.SeatRef{Handle: "sre"}, Lane: lane,
		Step: seataccess.Step{Op: seataccess.OpLevel, Index: 0, Verb: seataccess.VerbGrant}, Want: want,
		Record: &seataccess.Record{Account: &seataccess.Account{ID: made.AccountID, Name: made.Account}},
	})
	if err == nil {
		t.Fatal("the grant step read its grant back, want it to fail: the case's own premise")
	}
	if s := res.Settling; s == nil || s.Reason != googlecloud.ReasonGranting ||
		!s.Until.Equal(written.Add(googlecloud.GrantSettle)) {
		t.Fatalf("the failed grant step answers %+v, want Google applying its grant until %v", s,
			written.Add(googlecloud.GrantSettle))
	}
}

// A WRITE WHOSE ANSWER WAS LOST STILL SETTLES: Google may have applied it,
// so the step that failed on its 5xx answers the write's wait as if it read
// back, at every write a step makes.
//
// Mutation: note a write only when it was answered with success, at any one
// of the four sites, and its case answers no wait.
func TestAWriteWhoseAnswerWasLostStillSettles(t *testing.T) {
	t.Parallel()
	account := func(email, method string) string {
		return "POST /v1/projects/" + identity + "/serviceAccounts/" + email + ":" + method
	}
	cases := []struct {
		name      string
		delegated bool
		disabled  bool
		op        seataccess.Op
		lost      func(email string) string
		reason    string
		window    time.Duration
	}{
		{name: "the token grant", op: seataccess.OpLevel,
			lost:   func(email string) string { return account(email, "setIamPolicy") },
			reason: googlecloud.ReasonGranting, window: googlecloud.GrantSettle},
		{name: "a project grant", delegated: true, op: seataccess.OpLevel,
			lost:   func(string) string { return "POST /v1/projects/" + projectWeb + ":setIamPolicy" },
			reason: googlecloud.ReasonGranting, window: googlecloud.GrantSettle},
		{name: "a disable", delegated: true, op: seataccess.OpDisable,
			lost:   func(email string) string { return account(email, "disable") },
			reason: googlecloud.ReasonApplying, window: googlecloud.ObserveBudget},
		{name: "an enable", delegated: true, disabled: true, op: seataccess.OpEnable,
			lost:   func(email string) string { return account(email, "enable") },
			reason: googlecloud.ReasonApplying, window: googlecloud.ObserveBudget},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newSyncWorld(t, "", projectWeb)
			session, err := w.vendor.Open(t.Context(), w.open())
			if err != nil {
				t.Fatal(err)
			}
			want := seataccess.Desired{Enabled: true, Level: config.GoogleCloudLevelViewer, Scope: []string{projectWeb}}
			apply := func(op seataccess.Op, index int, rec *seataccess.Record, prior ...seataccess.StepResult) (
				seataccess.StepResult, error,
			) {
				return session.Apply(t.Context(), seataccess.ApplyInput{
					Seat: seataccess.SeatRef{Handle: "sre"}, Lane: lane, Want: want, Record: rec, Prior: prior,
					Step: seataccess.Step{Op: op, Index: index},
				})
			}
			made, err := apply(seataccess.OpCreate, 0, nil)
			if err != nil {
				t.Fatal(err)
			}
			if c.delegated {
				if _, err := apply(seataccess.OpCreate, 1, nil, made); err != nil {
					t.Fatal(err)
				}
			}
			w.f.edit(func(f *fakeGoogle) {
				f.accounts[made.AccountID].Disabled = c.disabled
				f.lost[c.lost(made.Account)] = http.StatusServiceUnavailable
			})
			written := w.clock.now()
			res, err := apply(c.op, 0, &seataccess.Record{Account: &seataccess.Account{ID: made.AccountID, Name: made.Account}})
			if googleauth.Status(err) != http.StatusServiceUnavailable {
				t.Fatalf("the step answered %v, want the lost write's 503: the case's own premise", err)
			}
			if s := res.Settling; s == nil || s.Reason != c.reason || !s.Until.Equal(written.Add(c.window)) {
				t.Fatalf("the failed step answers %+v, want %s until %v", s, c.reason, written.Add(c.window))
			}
		})
	}
}

// AN ACCOUNT MADE BY A STEP THAT THEN FAILED STILL SETTLES: Google is still
// creating it whatever its read-back showed, so the step answers that wait
// beside its failure.
//
// Mutation: answer a failed read-back with the account alone, and the wait
// is lost.
func TestAnAccountMadeByAStepThatThenFailedStillSettles(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, "", projectWeb)
	session, err := w.vendor.Open(t.Context(), w.open())
	if err != nil {
		t.Fatal(err)
	}
	// EVERY READ OF THE NEW ACCOUNT IS STALE past the bound.
	w.f.edit(func(f *fakeGoogle) { f.lag = 1 << 20 })
	made := w.clock.now()
	res, err := session.Apply(t.Context(), seataccess.ApplyInput{
		Seat: seataccess.SeatRef{Handle: "sre"}, Lane: lane,
		Step: seataccess.Step{Op: seataccess.OpCreate, Index: 0, Verb: seataccess.VerbCreate},
		Want: seataccess.Desired{Enabled: true, Level: config.GoogleCloudLevelViewer, Scope: []string{projectWeb}},
	})
	if err == nil || res.AccountID == "" {
		t.Fatalf("the create answered %+v, %v; want its account and a failed read-back: the case's own premise", res, err)
	}
	if s := res.Settling; s == nil || s.Reason != googlecloud.ReasonCreating ||
		!s.Until.Equal(made.Add(googlecloud.ObserveBudget)) {
		t.Fatalf("the failed create answers %+v, want Google creating the account until %v", s,
			made.Add(googlecloud.ObserveBudget))
	}
}

// THE RECORDED SETTLING IS THE MARK OF THE LAST WRITE: after a quiet pass has
// replaced the sync that wrote, a stale read inside the bound is still read
// again rather than judged drift.
//
// Mutation: drop the settling from lastWrite, and the stale read is drift.
func TestAStaleReadAfterAQuietPassIsStillInsideTheBound(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, "", projectWeb, projectData)
	noFindings(t, "turning on", w.sync())
	w.settle()
	w.seat().Projects = []string{projectWeb}
	noFindings(t, "dropping a project", w.sync())
	w.clock.advance(10 * time.Second)
	noFindings(t, "a quiet pass", w.sync())
	if steps := w.record().Lanes[lane].Sync.Steps; len(steps) != 0 {
		t.Fatalf("the quiet pass took %+v", steps)
	}

	// THE POLICY AS IT STOOD BEFORE THE DROP, which a stale read answers.
	w.f.edit(func(f *fakeGoogle) {
		past := clonePolicy(f.projects[projectData].Policy)
		roles, _ := googlecloud.LevelRoles(config.GoogleCloudLevelViewer, projectData)
		googlecloud.Grant(&past, "serviceAccount:"+w.email(), roles)
		f.policyPast[projectData], f.policyLag[projectData] = past, 2
	})
	w.clock.advance(10 * time.Second)
	writes := len(w.f.wrote())
	noFindings(t, "a stale read inside the bound", w.sync())
	if len(w.drift) != 0 || len(w.f.wrote()) != writes {
		t.Fatalf("a stale read after a quiet pass was drift %+v, writes %q", w.drift, w.f.wrote()[writes:])
	}
}
