package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/api/emailapi"
	"github.com/crewlet/crewlet/internal/api/mcpapi"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/api/repoconfigapi"
	"github.com/crewlet/crewlet/internal/api/stream"
	"github.com/crewlet/crewlet/internal/api/webhooks"
	"github.com/crewlet/crewlet/internal/atlassian"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/authevents"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/mcp/catalogue"
	"github.com/crewlet/crewlet/internal/org"
	queuememory "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

var clock = time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)

// sharedEvents is the ONE event log every case that does not seed its own
// history shares.
//
// Shared rather than opened per case, because opening a store runs its whole
// migration set over two estates, and this package builds an app in most of its
// cases: a store apiece is minutes of the suite under -race for a log the cases
// that use it never read. The ones whose subject IS the history
// ([seededApp]) open their own and write to it, so nothing writes to this one.
var sharedEvents *store.EventLog

func TestMain(m *testing.M) {
	os.Exit(runSuite(m))
}

// runSuite is TestMain's body as a function, so the store's cleanup runs:
// os.Exit skips deferred calls.
func runSuite(m *testing.M) int {
	dir, err := os.MkdirTemp("", "api-test")
	if err != nil {
		fmt.Fprintln(os.Stderr, "api test: temp dir:", err)
		return 2
	}
	defer func() { _ = os.RemoveAll(dir) }()

	db, err := store.OpenNode(context.Background(), filepath.Join(dir, "api.db"), store.Options{})
	if err != nil {
		fmt.Fprintln(os.Stderr, "api test: store.OpenNode:", err)
		return 2
	}
	defer func() { _ = db.Close() }()
	sharedEvents = db.Events()

	// THE BINARY'S OWN DASHBOARD, crawled once — see [embeddedDashboard].
	// After the shared log, which the app's history reads are wired to.
	dashboard, err := api.New(withRequired(api.Options{}))
	if err != nil {
		fmt.Fprintln(os.Stderr, "api test: api.New over the embedded dashboard:", err)
		return 2
	}
	defer dashboard.Stop(context.Background())
	embeddedDashboard = embedded{app: dashboard, crawl: crawl(dashboard)}
	return sandboxtest.WithBoxRoot(m.Run)
}

// fakeRuntime is the engine's answers, fixed.
type fakeRuntime struct {
	state api.RuntimeState
	fleet api.FleetState
	tools []queries.ToolRow
	// builtins are the engine's own tools as a seat is offered them,
	// answered as they are set.
	builtins []queries.ToolRow
	// listings is the fleet's MCP listings the node holds, nil for a node
	// that keeps no copy.
	listings queries.MCPListingReader
	// instances reads a server's instances, nil for none read; restarter
	// takes a restart, nil until a case sets one.
	instances queries.MCPInstanceReader
	restarter mcpapi.Restarter
	// alarms is the node's latest alarm evaluation, nil for none run.
	alarms  []statelog.Alarm
	checker mcpapi.Checker
	// tails reads a running executor's live output, nil for an engine that
	// built no reader.
	tails queries.ExecutorTails
	// browsers reads a seat's browser's state, the one reader
	// executor_browser asks and a take reads and tells, as the engine's is,
	// a stub where a case sets none so every route walk sees the question;
	// readsNone is an engine that built no reader of a seat's browser at all,
	// and followsNone one that built no followers of one, so mounts no stream
	// of it.
	browsers    browserapi.Views
	readsNone   bool
	followsNone bool
	// controls is the store's control of a seat's browser, none by default:
	// api.New refuses one beside no run records, which a case names in its
	// Sources.Sandbox.
	controls browserapi.Controls
	// trusts is the fleet's record of the seats' trusted repository
	// configs, none by default: its routes answer unavailable.
	trusts repoconfigapi.Store

	email      emailState
	emailBook  emailapi.Book
	emailStops emailapi.Store

	// presenceHangs makes Fleet's presence read one that never returns on
	// its own, the way a wedged broker's key scan does: it answers only
	// when its context ends, with the in-memory alarms and no count.
	presenceHangs bool
	// fleetReads counts every Fleet call, so a probe that must not scan the
	// fleet can be shown not to.
	fleetReads atomic.Int32
	// snapshotReads counts every Snapshot call, which on a real engine reads
	// the config posture off the coordination plane, so a read that wants
	// only this node's seats can be shown not to make one.
	snapshotReads atomic.Int32
}

func (f *fakeRuntime) Snapshot(context.Context) api.RuntimeState {
	f.snapshotReads.Add(1)
	return f.state
}

func (f *fakeRuntime) Tools() []queries.ToolRow { return f.tools }

func (f *fakeRuntime) Builtins() queries.BuiltinOffer { return queries.BuiltinOffer{Rows: f.builtins} }

func (f *fakeRuntime) Listings() queries.MCPListingReader { return f.listings }

func (f *fakeRuntime) MCPInstances() queries.MCPInstanceReader { return f.instances }

// MCPRestarter is the restarter a case set, else one that records every
// restart it is asked for: what a restart does is held by mcpapi's own suite
// and the engine's.
func (f *fakeRuntime) MCPRestarter() mcpapi.Restarter {
	if f.restarter == nil {
		return acceptingRestarter{}
	}
	return f.restarter
}

// LatestAlarms is the evaluation a case set, nil (none has run) otherwise.
func (f *fakeRuntime) LatestAlarms() []statelog.Alarm { return f.alarms }
func (f *fakeRuntime) AlarmsEvaluated() bool          { return f.alarms != nil }
func (f *fakeRuntime) AlarmMarks() ([]coord.AlarmMark, []coord.AlarmLapse, bool) {
	return nil, nil, f.alarms != nil
}
func (f *fakeRuntime) AlarmRuns() *coord.AlarmRuns {
	if f.alarms == nil {
		return nil
	}
	return &coord.AlarmRuns{}
}

// MCPChecker is the checker a case set, else one that finds every server
// serving: what a test does is held by mcpapi's own suite and the engine's.
func (f *fakeRuntime) MCPChecker() mcpapi.Checker {
	if f.checker == nil {
		return passingChecker{}
	}
	return f.checker
}

// MCPChecks reads no server's latest test.
func (f *fakeRuntime) MCPChecks() queries.MCPCheckReader { return noChecks{} }

// IssueReports is no reporter.
func (f *fakeRuntime) IssueReports() queries.IssueReportReader { return nil }

// Email is what a case says of the company's email: on where it says nothing.
func (f *fakeRuntime) Email() queries.EmailReader { return f.email }

// emailState answers itself.
type emailState engine.EmailState

func (s emailState) EmailState(context.Context) (engine.EmailState, error) {
	return engine.EmailState(s), nil
}

// EmailIsOff is off where a case has a reason why.
func (f *fakeRuntime) EmailIsOff(context.Context) (bool, error) { return len(f.email.Off) > 0, nil }

// EmailBook is the book of emails a case has, an empty one where it says nothing.
func (f *fakeRuntime) EmailBook() emailapi.Book {
	if f.emailBook == nil {
		return noEmails{}
	}
	return f.emailBook
}

// noEmails is a book without an email in it.
type noEmails struct{}

func (noEmails) List(context.Context, email.Filter) ([]email.Message, bool, error) {
	return nil, false, nil
}
func (noEmails) Body(context.Context, uuid.UUID) (email.Body, error) {
	return email.Body{}, email.ErrLost
}
func (noEmails) Original(context.Context, uuid.UUID) (io.ReadCloser, error) {
	return nil, email.ErrLost
}
func (noEmails) Delete(context.Context, email.Filter) (int, error) { return 0, nil }

// EmailStops is the stop of email's store, nil where a case sets none.
func (f *fakeRuntime) EmailStops() emailapi.Store { return f.emailStops }

// ExecutorTails is the tail reader a case set, none otherwise.
func (f *fakeRuntime) ExecutorTails() queries.ExecutorTails { return f.tails }

// ExecutorBrowsers is the reader a case set, else one that finds every launch
// still starting, and none for an engine that built none: what the reader
// answers is held by internal/browser/screen's own suite.
func (f *fakeRuntime) ExecutorBrowsers() queries.ExecutorBrowsers {
	switch {
	case f.readsNone:
		return nil
	case f.browsers != nil:
		return f.browsers
	}
	return launchingBrowsers{}
}

// launchingBrowsers answers every launch it is asked about as one still
// starting.
type launchingBrowsers struct{}

func (launchingBrowsers) View(_ context.Context, q screen.ViewQuery) (screen.Status, error) {
	return screen.Status{V: screen.StatusVersion, TurnID: q.TurnID, LaunchID: q.LaunchID,
		Outcome: screen.OutcomeLaunching, Floor: browser.MinChromiumMajor, Watchers: []screen.StatusWatcher{}}, nil
}

// Forget has no shared read to end: the stand-in asks no holder.
func (launchingBrowsers) Forget(uuid.UUID) {}

// BrowserViews is the reader ExecutorBrowsers answers, as the engine's runtime
// answers one reader for both: what a take decides on the view, and what it
// tells it, is held by browserapi's own suite.
func (f *fakeRuntime) BrowserViews() browserapi.Views {
	switch {
	case f.readsNone:
		return nil
	case f.browsers != nil:
		return f.browsers
	}
	return launchingBrowsers{}
}

// BrowserWatches is a stand-in that starts no stream, so every route walk sees
// the stream's route, and none for an engine that built no followers.
func (f *fakeRuntime) BrowserWatches() browserapi.Watches {
	if f.followsNone {
		return nil
	}
	return noWatches{}
}

// noWatches starts no stream, as a node whose followers closed: the stream's
// route is mounted, and answers 503 once a watch is judged and recorded.
type noWatches struct{}

func (noWatches) Admit(screen.WatchSpec) (screen.Admission, error) { return screen.Admission{}, nil }

func (noWatches) Watch(context.Context, screen.Admission) (browserapi.Watched, error) {
	return nil, screen.ErrFollowersClosed
}

// BrowserControls is the control a case set, none otherwise.
func (f *fakeRuntime) BrowserControls() browserapi.Controls { return f.controls }

// BrowserInputs hears nobody holding any seat: what a hand-back does is held
// by browserapi's own cases.
func (f *fakeRuntime) BrowserInputs() browserapi.Inputs { return silentHolders{} }

// silentHolders is a fleet where nobody holds a seat.
type silentHolders struct{}

func (silentHolders) Ask(context.Context, control.Input) (control.InputHeard, error) {
	return control.InputHeard{}, nil
}

// unanchoredControls is a memory store's control class opening no run's seat,
// so a take decides nothing: what a take does is held by browserapi's own
// suite.
type unanchoredControls struct{ coord.BrowserControls }

func anyControls() browserapi.Controls {
	return unanchoredControls{BrowserControls: coordmemory.New()}
}

func (unanchoredControls) RunSeat(sandbox.PendingRun) (builtin.RunSeat, func()) {
	return builtin.RunSeat{Unverified: steer.ErrSeatUnverified}, func() {}
}

func (f *fakeRuntime) SeatPauses() queries.SeatPauseLister { return nil }

func (f *fakeRuntime) AgentAccess() queries.AgentAccess { return nil }

// MCPApprovals holds no run: what an approval does is held by mcpapi's own
// suite.
func (f *fakeRuntime) MCPApprovals() mcpapi.Approvals  { return nil }
func (f *fakeRuntime) GrowthCards() mcpapi.GrowthCards { return nil }
func (f *fakeRuntime) MCPAccepted() api.AcceptedStore  { return nil }

// RepoConfigTrusts is the case's record of trusts, none where it sets none.
func (f *fakeRuntime) RepoConfigTrusts() repoconfigapi.Store { return f.trusts }

// MCPValues is a secret store over a memory fleet of its own: what a stored
// value does is held by mcpapi's own suite.
func (f *fakeRuntime) MCPValues() mcpapi.ValueStore {
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1", Keys: map[string][]byte{"k1": make([]byte, 32)}})
	if err != nil {
		panic(err)
	}
	return fleetsecrets.New(coordmemory.NewFleet(), cipher)
}

// MCPSignIns signs nothing in: what a sign-in does is held by mcpapi's own
// suite and the engine's.
func (f *fakeRuntime) MCPSignIns() mcpapi.SignIns { return noSignIns{} }

// MCPGrants reads no server's grant, and no address for a sign-in.
func (f *fakeRuntime) MCPGrants() queries.MCPGrantReader { return noSignIns{} }

// OAuthClients reads no OAuth client, so no redirect notice is raised.
func (f *fakeRuntime) OAuthClients() queries.OAuthClientReader { return nil }

// OAuthLanding finishes no sign-in: the callback answers as an engine that
// finishes none.
func (f *fakeRuntime) OAuthLanding() webhooks.OAuthSignIns { return nil }

// noSignIns is an engine nobody has signed in to any server through.
type noSignIns struct{}

func (noSignIns) StartSignIn(context.Context, string, iam.Actor) (mcpapi.SignInAnswer, error) {
	return mcpapi.SignInAnswer{}, mcpapi.ErrNoOAuth
}

func (noSignIns) SignIn(context.Context, uuid.UUID) (mcpapi.SignInAnswer, error) {
	return mcpapi.SignInAnswer{}, mcpapi.ErrNoSignIn
}

func (noSignIns) SignOut(context.Context, string, iam.Actor) (mcpapi.SignOutAnswer, error) {
	return mcpapi.SignOutAnswer{}, mcpapi.ErrNotSignedIn
}

func (noSignIns) MCPGrants(context.Context) ([]coord.OAuthGrant, error) { return nil, nil }

func (noSignIns) MCPSignInAddresses() (string, string) { return "", "" }

func (noSignIns) HeldMCPGrant(context.Context, string) (bool, error) { return false, nil }

func (noSignIns) RevokeMCPServerGrant(context.Context, *config.MCPServer) (string, string, bool, error) {
	return "", "", false, nil
}

func (noSignIns) GiveUpIntegrationGrant(context.Context, *config.Company, string) (string, string, bool, error) {
	return "", "", false, nil
}

// passingChecker finds every server serving on one node, and every address
// asking for no sign-in.
type passingChecker struct{}

func (passingChecker) CheckServer(_ context.Context, req mcpapi.CheckRequest) (mcpapi.Check, error) {
	return mcpapi.Check{Server: req.Server, Seat: req.Seat, Draft: req.Draft, At: time.Now(),
		By: req.By.Name, Node: "node-1", OK: true,
		Nodes: []mcpapi.CheckedNode{{Node: "node-1", Answered: true}}}, nil
}

func (passingChecker) CheckAddress(context.Context, string) mcp.AddressCheck {
	return mcp.AddressCheck{Auth: catalogue.AuthNone}
}

// noChecks reads no server's latest test.
type noChecks struct{}

func (noChecks) LatestMCPCheck(context.Context, string) (coord.MCPCheck, bool, error) {
	return coord.MCPCheck{}, false, nil
}

// acceptingRestarter takes every restart it is asked for.
type acceptingRestarter struct{}

func (acceptingRestarter) RestartServer(_ context.Context, name, seat string, _ coord.MCPRestartMode,
	_ iam.Actor) (mcpapi.Restart, error) {

	return mcpapi.Restart{Server: name, Seat: seat, At: time.Now(), Node: "node-1"}, nil
}

// Seats answers from the same state Snapshot does, as ShuttingDown does.
func (f *fakeRuntime) Seats() []string { return f.state.Seats }

func (f *fakeRuntime) Fleet(ctx context.Context) api.FleetState {
	f.fleetReads.Add(1)
	if f.presenceHangs {
		<-ctx.Done()
		return api.FleetState{Alarms: f.fleet.Alarms}
	}
	return f.fleet
}

// ShuttingDown answers from the same state Snapshot does, which is the
// contract: one fact, two ways to read it.
func (f *fakeRuntime) ShuttingDown() bool { return f.state.ShuttingDown }

// noRoutes is a surface that mounts nothing, for the cases that are not about
// /config, /secrets or /setup. Its Routes RETURNS AN ERROR because the
// real ones refuse at mount: a route carries its authority with its
// registration, and one mounted with none is a hole that ships looking
// correct.
type noRoutes struct{}

func (noRoutes) Routes(authz.Mux) error { return nil }

// nobodyHolds is an identity directory in which nobody holds any login.
type nobodyHolds struct{}

func (nobodyHolds) HolderRecord(_ context.Context, login string) (string, error) {
	return "", fmt.Errorf("%w: %s", iam.ErrNoHolder, login)
}

// noAppFlow is a GitHub App completer that completes nothing.
type noAppFlow struct{}

func (noAppFlow) Complete(context.Context, string, string) (string, error) { return "", nil }
func (noAppFlow) InstallURL(context.Context, string) string                { return "" }

// active is a company revision that is active, for the cases about a
// configured node.
func active(t *testing.T) func() (*config.Company, *org.Organization) {
	t.Helper()
	return companySource(t, &config.Company{Name: "Acme"})
}

// newApp builds the app over whatever a case names, filling each required
// dependency it leaves unset with an inert one: no active revision, an engine
// holding nothing, and surfaces that mount nothing. A case names only what it
// is about.
func newApp(t *testing.T, opts api.Options) *api.App {
	t.Helper()
	a, err := api.New(withRequired(opts))
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	t.Cleanup(func() { a.Stop(context.Background()) })
	return a
}

// fixtureToken is the credential every fixture carries and [get] presents.
//
// EVERY FIXTURE IS CREDENTIALLED, because every guarded route now needs one:
// `allow_anonymous_read` is gone, so a case that issued a bare GET would be
// asserting the 401 rather than its own subject. Cases about the guard itself
// build their own bootstrap and say what they present.
const fixtureToken = "fixture-token-long-enough-to-pass"

// withRequired is opts with every required dependency it leaves unset filled
// with an inert one — newApp's half that needs no test, so TestMain can build
// the app the suite's dashboard cases share.
func withRequired(opts api.Options) api.Options {
	if opts.Bootstrap == nil {
		// ONLY THE BOOTSTRAP THIS HELPER CREATED gets the fixture
		// credential. A case that supplies its own is saying what its
		// posture is — including a Tier A carrying no token at all,
		// which is the shape the guard-is-always-mounted case needs.
		b := config.DefaultBootstrap()
		authorize(&b, config.APIToken{ID: "fixture", Token: fixtureToken})
		opts.Bootstrap = &b
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return clock }
	}
	if opts.Runtime == nil {
		opts.Runtime = &fakeRuntime{state: api.RuntimeState{Posture: "serve"}}
	}
	if opts.Sources.Company == nil {
		// NO ACTIVE REVISION, which needs no test to build: there is no
		// document whose org could fail.
		opts.Sources.Company = func() (*config.Company, *org.Organization) { return nil, nil }
	}
	if opts.Sources.Chart == nil {
		// A CHART THAT CAN ANSWER NOTHING, and says so. A fixture that
		// needs a lead relation states its own; the default must not
		// quietly answer "leads nobody", which is a policy rather than
		// an absence.
		opts.Sources.Chart = authz.NoChart{}
	}
	if opts.Sources.Holders == nil {
		// A DIRECTORY THAT HOLDS NOBODY, and says so: a case about whose
		// record a login names states its own.
		opts.Sources.Holders = nobodyHolds{}
	}
	if opts.Sources.Events == nil {
		opts.Sources.Events = eventfan.Solo(config.DefaultNodeID, sharedEvents, fleettime.New(nil, nil))
	}
	if opts.Sources.NodeID == "" {
		opts.Sources.NodeID = config.DefaultNodeID
	}
	if opts.Sources.WithheldContacts == nil {
		// A DIRECTORY THAT WITHHOLDS NOBODY'S CONTACTS: a case about a
		// suspended person's chat ids states its own.
		opts.Sources.WithheldContacts = func() func(string) bool {
			return func(string) bool { return false }
		}
	}
	fleet := coordmemory.NewFleet()
	if opts.Sources.Coord == nil {
		opts.Sources.Coord = coordmemory.New()
	}
	if opts.Inbound.Publisher == nil {
		opts.Inbound.Publisher = queuememory.New()
	}
	if opts.Inbound.Claims == nil {
		opts.Inbound.Claims = fleet
	}
	if opts.Inbound.Secrets == nil {
		opts.Inbound.Secrets = func() webhooks.Secrets { return webhooks.Secrets{} }
	}
	if opts.Inbound.SettingsAt == nil {
		opts.Inbound.SettingsAt = func() time.Time { return time.Time{} }
	}
	if opts.Inbound.AppFlow == nil {
		opts.Inbound.AppFlow = noAppFlow{}
	}
	if opts.Inbound.CloudIDs == nil {
		opts.Inbound.CloudIDs = atlassian.NewCloudIDs(atlassian.CloudIDOptions{})
	}
	if opts.Config == nil {
		opts.Config = noRoutes{}
	}
	if opts.Secrets == nil {
		opts.Secrets = noRoutes{}
	}
	if opts.Setup == nil {
		opts.Setup = noRoutes{}
	}
	if opts.Models == nil {
		opts.Models = noRoutes{}
	}
	if opts.Modules == nil {
		opts.Modules = noRoutes{}
	}
	if opts.Retention == nil {
		opts.Retention = fleet
	}
	if opts.Capacity == nil {
		opts.Capacity = &fakeStateLog{}
	}
	if opts.FleetBroker == nil {
		opts.FleetBroker = &fakeFleetBroker{}
	}
	if opts.FleetNodes == nil {
		opts.FleetNodes = &fakeFleetNodes{}
	}
	if opts.FleetSettings == nil {
		opts.FleetSettings = &fakeFleetSettings{}
	}
	if opts.DeadLetters == nil {
		// FEEDS HOLDING NO DEAD LETTER: a listing of empty feeds, and every
		// discard answered as an id nothing holds.
		opts.DeadLetters = &fakeDeadLetters{}
	}
	if opts.Backup == nil {
		opts.Backup = &fakeBackup{}
	}
	if opts.Objects == nil {
		opts.Objects = &fakeMigrator{}
	}
	if opts.Nodes == nil {
		opts.Nodes = &fakeNodeGate{}
	}
	if opts.AuthEvents == nil {
		opts.AuthEvents = silentAudit{}
	}
	if opts.FleetTime.IsZero() {
		// THE WALL, unmeasured, as the proofs the cases build are stamped
		// on: the suite's fixed clock is the projection's, not a proof's.
		opts.FleetTime = fleettime.New(nil, nil)
	}
	if opts.Inbox == nil {
		opts.Inbox = &fakeInbox{}
	}
	if opts.Credentials == nil {
		opts.Credentials = &fakeCredentials{}
	}
	if opts.ChatLive == nil {
		// A HUB WITH NOTHING TO SAY: no rooms to decide by, so it pushes
		// no committed frame and no presence, and never started.
		opts.ChatLive = stream.NewChatHub(stream.ChatHubOptions{})
	}
	if opts.Audit == nil {
		opts.Audit = queuememory.New()
	}
	if opts.Code == nil {
		opts.Code = fixedCode{}
	}
	return opts
}

// silentAudit is an audit trail that records nothing, for the cases here that
// are about something else; the guard's own reporting has its suite in
// internal/api/auth, over the real trail.
type silentAudit struct{}

func (silentAudit) Failed(context.Context, authevents.Failure) {}

// EVERY DEPENDENCY THE ENGINE SUPPLIES IS REQUIRED, and a missing one is
// refused by name.
//
// A nil is a wiring mistake, because the engine beside every API holds all of
// them, and an answer built around it would look deliberate (a health body
// missing the engine's fields, a 503, an absent /config). The constructor is the
// one place it can surface before an operator is misled.
func TestNewRefusesEveryMissingDependencyByName(t *testing.T) {
	t.Parallel()
	_, err := api.New(api.Options{})
	if err == nil {
		t.Fatal("an app wired to nothing was built")
	}
	for _, field := range []string{
		"Runtime", "Sources.Company", "Sources.Events", "Sources.NodeID",
		"Sources.Chart", "Sources.Holders", "Sources.WithheldContacts", "Sources.Coord",
		"Inbound.Publisher", "Inbound.Claims", "Inbound.Secrets", "Inbound.SettingsAt", "Inbound.AppFlow", "Inbound.CloudIDs",
		"Config", "Secrets", "Setup", "Models", "Modules", "Retention", "Capacity", "FleetBroker", "FleetNodes", "Backup",
		"AuthEvents", "Inbox", "Credentials", "ChatLive", "Nodes", "Code", "Audit",
	} {
		if !strings.Contains(err.Error(), "Options."+field) {
			t.Errorf("the refusal does not name Options.%s: %v", field, err)
		}
	}
	// And the counterfactual: a complete set builds. Without it a refusal
	// that named every field for any input would pass the case above.
	a, err := api.New(withRequired(api.Options{}))
	if err != nil {
		t.Fatalf("a complete set was refused: %v", err)
	}
	a.Stop(t.Context())
}

// authed presents the fixture's credential on a request built inline.
//
// A HELPER RATHER THAN A HEADER AT EACH SITE, because there are two dozen of
// them and the point of every one is the ROUTE rather than the credential:
// spelled out each time, the next person to read the suite would think the
// header was part of what each case asserts.
func authed(r *http.Request) *http.Request {
	r.Header.Set("Authorization", "Bearer "+fixtureToken)
	return r
}

// get runs one request as the fixture's credential and returns the status and
// decoded body.
func get(t *testing.T, a *api.App, path string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+fixtureToken)
	a.ServeHTTP(rec, req)
	res := rec.Result()
	var body map[string]any
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return res.StatusCode, body
}

// --- liveness ------------------------------------------------------------ //

func TestHealthAnswersWhileTheProcessIsAlive(t *testing.T) {
	t.Parallel()
	a := newApp(t, api.Options{QueueBackend: "jetstream"})
	status, body := get(t, a, "/health")

	if status != http.StatusOK {
		t.Errorf("status = %d, want 200", status)
	}
	// Unconfigured until a revision applies, and saying so is the point:
	// an engine with no active revision drops every inbound webhook and
	// used to look exactly like a healthy idle one.
	if body["status"] != api.StatusUnconfigured || body["configured"] != false {
		t.Errorf("body = %v, want unconfigured", body)
	}
	if body["node"] != config.DefaultNodeID {
		t.Errorf("node = %v", body["node"])
	}
	if body["queue"] != "jetstream" {
		t.Errorf("queue = %v", body["queue"])
	}
}

// THE PAGING FLOOR IS ON THE WIRE, because a reader who has paged to the
// bottom of the log has to be told they reached the floor rather than that the
// company went quiet. Three dashboard screens restated the number as literal
// copy while nothing carried it, so a change to the store's retention would
// have left all three lying with nothing to catch it.
func TestHealthCarriesTheEventPagingFloor(t *testing.T) {
	t.Parallel()
	a := newApp(t, api.Options{})
	_, body := get(t, a, "/health")

	want := store.EventHistory.Seconds()
	if body["event_history_seconds"] != want {
		t.Errorf("event_history_seconds = %v, want %v", body["event_history_seconds"], want)
	}
}

func TestAConfiguredNodeSaysSo(t *testing.T) {
	t.Parallel()
	a := newApp(t, api.Options{Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: active(t)}})
	_, body := get(t, a, "/health")
	if body["status"] != api.StatusOK || body["configured"] != true {
		t.Errorf("body = %v, want ok and configured", body)
	}
}

// CONFIGURED IS READ OFF THE LIVE EPOCH, not remembered. An apply that brings a
// node its first revision flips it with nothing to call, and a revision that
// stops being active flips it back.
func TestConfiguredFollowsTheLiveEpoch(t *testing.T) {
	t.Parallel()
	var current *config.Company
	a := newApp(t, api.Options{Sources: queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: liveCompanySource(t, func() *config.Company { return current }),
	}})
	if a.Configured() {
		t.Fatal("a node with no active revision reported configured")
	}
	current = &config.Company{Name: "Acme"}
	if !a.Configured() {
		t.Error("the first revision applied and the node still reads unconfigured")
	}
}

// THE ENGINE'S FIELDS ARE ALWAYS ON THE BODY, and a zero is a real zero.
//
// Every process that serves the API runs the engine that answers them, so an
// idle node says 0 in flight and an empty seat list rather than leaving a client
// to guess what an absence means.
func TestAnIdleNodeReportsItsZerosRatherThanOmittingThem(t *testing.T) {
	t.Parallel()
	a := newApp(t, api.Options{})
	_, body := get(t, a, "/health")

	if _, present := body["engine"]; present {
		t.Errorf("the body still carries the engine flag: %v", body["engine"])
	}
	if _, present := body["engine_started_at"]; present {
		t.Errorf("the body still carries a second start time: %v", body["engine_started_at"])
	}
	for field, want := range map[string]any{
		"in_flight": float64(0), "shutting_down": false, "applied_epoch": float64(0),
	} {
		if got, present := body[field]; !present || got != want {
			t.Errorf("%s = %v (present %v), want %v", field, got, present, want)
		}
	}
	if seats, ok := body["seats"].([]any); !ok || len(seats) != 0 {
		t.Errorf("seats = %#v, want an empty list", body["seats"])
	}
	// THE ONE ENGINE FIELD WHOSE ABSENCE IS ITS ANSWER: no apply attempt has
	// concluded in this process, and a zero epoch would claim one did.
	if attempt, present := body["config_attempt"]; present {
		t.Errorf("config_attempt = %v before any attempt, want it absent", attempt)
	}
}

func TestANodeReportsWhatOnlyTheEngineCanKnow(t *testing.T) {
	t.Parallel()
	a := newApp(t, api.Options{
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: active(t)},
		Runtime: &fakeRuntime{state: api.RuntimeState{
			InFlight: 3, Posture: "serve", AppliedEpoch: 41,
			StartedAt: "2026-06-14T11:00:00Z", Seats: []string{"ceo", "cto"},
			ConfigAttempt: &api.ConfigAttempt{Epoch: 42, RevisionID: "rev-42", Status: "error"},
		}},
	})
	_, body := get(t, a, "/health")

	if body["in_flight"] != float64(3) || body["applied_epoch"] != float64(41) {
		t.Errorf("body = %v", body)
	}
	// A REFUSAL THE APPLIED EPOCH CANNOT SAY: still 41, and epoch 42's
	// revision refused here.
	want := map[string]any{"epoch": float64(42), "revision_id": "rev-42", "status": "error"}
	if !reflect.DeepEqual(body["config_attempt"], want) {
		t.Errorf("config_attempt = %v, want %v", body["config_attempt"], want)
	}
	seats, _ := body["seats"].([]any)
	if len(seats) != 2 {
		t.Errorf("seats = %v", body["seats"])
	}
	// The ENGINE's start is the node's, and the only start the body names.
	if body["started_at"] != "2026-06-14T11:00:00Z" {
		t.Errorf("started_at = %v, want the engine's own start", body["started_at"])
	}
}

// A STRANDED SEAT IS ON THE HEALTH BODY, with how long it has been stranded.
//
// The seat host computed the age and nothing served it, while the seat
// ownership page told operators to alert on `unproven_seconds`. A seat whose
// teardown failed is held by this node's lease and run by nobody, and until
// this field existed the only trace of that was a periodic log line.
func TestAStrandedSeatIsReportedWithHowLongItHasBeenStranded(t *testing.T) {
	t.Parallel()
	a := newApp(t, api.Options{
		Runtime: &fakeRuntime{state: api.RuntimeState{
			Posture: "serve", Seats: []string{"ceo"},
			Unproven: map[string]time.Duration{"ceo": 90 * time.Second},
		}},
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: active(t)},
	})
	_, body := get(t, a, "/health")

	stranded, ok := body["unproven_seconds"].(map[string]any)
	if !ok {
		t.Fatalf("unproven_seconds = %v, want a map of seat to seconds", body["unproven_seconds"])
	}
	if stranded["ceo"] != float64(90) {
		t.Errorf("unproven_seconds[ceo] = %v, want 90", stranded["ceo"])
	}
}

// And absent when nothing is stranded, so an alert on its presence does not
// fire on every healthy node.
func TestAHealthyNodeReportsNoStrandedSeats(t *testing.T) {
	t.Parallel()
	a := newApp(t, api.Options{
		Runtime: &fakeRuntime{state: api.RuntimeState{
			Posture: "serve", Seats: []string{"ceo"},
		}},
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: active(t)},
	})
	_, body := get(t, a, "/health")
	if _, present := body["unproven_seconds"]; present {
		t.Errorf("unproven_seconds = %v on a node with nothing stranded", body["unproven_seconds"])
	}
}

// A DUTY BEHIND ITS BEAT IS ON THE HEALTH BODY, with how far behind it is:
// the time since its last beat, which climbs towards the lease TTL at which
// the watchdog ends the process.
func TestAStalledDutyIsReportedWithHowFarBehindItIs(t *testing.T) {
	t.Parallel()
	a := newApp(t, api.Options{
		Runtime: &fakeRuntime{state: api.RuntimeState{
			Posture: "serve", Seats: []string{"ceo"}, StallLag: 31 * time.Second,
		}},
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: active(t)},
	})
	_, body := get(t, a, "/health")
	if body["stall_lag_seconds"] != float64(31) {
		t.Errorf("stall_lag_seconds = %v, want 31", body["stall_lag_seconds"])
	}
}

// And absent on a node whose duty is on its beat, so a reader alerting on its
// presence fires on a node falling behind and on no other. The watchdog reads
// a duty on its beat as zero ([seat.Watchdog.Lag]); this is the half that
// leaves zero out.
func TestAHealthyNodeReportsNoStallLag(t *testing.T) {
	t.Parallel()
	a := newApp(t, api.Options{
		Runtime: &fakeRuntime{state: api.RuntimeState{
			Posture: "serve", Seats: []string{"ceo"},
		}},
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: active(t)},
	})
	_, body := get(t, a, "/health")
	if _, present := body["stall_lag_seconds"]; present {
		t.Errorf("stall_lag_seconds = %v on a node whose duty is on its beat",
			body["stall_lag_seconds"])
	}
}

func TestHealthStaysOKThroughADrain(t *testing.T) {
	t.Parallel()
	// An orchestrator watching liveness must not SIGKILL a node that is
	// finishing its in-flight turns.
	a := newApp(t, api.Options{
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: active(t)},
		Runtime: &fakeRuntime{state: api.RuntimeState{
			InFlight: 2, ShuttingDown: true, Posture: "serve",
		}},
	})
	status, body := get(t, a, "/health")

	if status != http.StatusOK {
		t.Errorf("status = %d during a drain, want 200", status)
	}
	if body["status"] != api.StatusShuttingDown {
		t.Errorf("status field = %v, want shutting_down", body["status"])
	}
}

func TestDrainingOutranksEveryOtherStatus(t *testing.T) {
	t.Parallel()
	// A draining engine is draining first, whatever else is true of it.
	a := newApp(t, api.Options{Runtime: &fakeRuntime{state: api.RuntimeState{
		ShuttingDown: true, Posture: "stuck",
	}}})
	// Not configured either — the lowest-precedence claim of all.
	if _, body := get(t, a, "/health"); body["status"] != api.StatusShuttingDown {
		t.Errorf("status = %v, want shutting_down to outrank both", body["status"])
	}
}

func TestUnconfiguredOutranksAPosture(t *testing.T) {
	t.Parallel()
	// The documented precedence, and the one /ready's reason follows. A
	// node with no active revision refuses every delivery whatever it
	// concluded about the fleet's epoch, and a status that named the
	// posture instead would send an operator to read a control-plane error
	// on a node that has no company at all.
	for _, posture := range []string{"shed", "stuck", "isolated"} {
		a := newApp(t, api.Options{Runtime: &fakeRuntime{
			state: api.RuntimeState{Posture: posture},
		}})
		if _, body := get(t, a, "/health"); body["status"] != api.StatusUnconfigured {
			t.Errorf("unconfigured and %q: status = %v, want unconfigured", posture, body["status"])
		}
	}
}

func TestADivergedPostureBecomesTheStatus(t *testing.T) {
	t.Parallel()
	// WHY a node left rotation, on the probe that stays 200: "draining"
	// and "cannot apply epoch 41" call for opposite responses.
	for _, posture := range []string{"shed", "stuck", "isolated"} {
		a := newApp(t, api.Options{
			Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: active(t)},
			Runtime: &fakeRuntime{state: api.RuntimeState{Posture: posture}},
		})
		if _, body := get(t, a, "/health"); body["status"] != posture {
			t.Errorf("posture %q: status = %v", posture, body["status"])
		}
	}
	// And the two that are ordinary do NOT become a status.
	for _, posture := range []string{"serve", "wait"} {
		a := newApp(t, api.Options{
			Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: active(t)},
			Runtime: &fakeRuntime{state: api.RuntimeState{Posture: posture}},
		})
		if _, body := get(t, a, "/health"); body["status"] != api.StatusOK {
			t.Errorf("posture %q: status = %v, want ok", posture, body["status"])
		}
	}
}

func TestAnUnconfiguredNodeSaysSoOverItsPosture(t *testing.T) {
	t.Parallel()
	// The declared precedence puts unconfigured above a posture, and a node
	// whose FIRST apply failed is both: it has no revision, so it discards
	// every inbound webhook, and it reports a diverged posture about the
	// epoch it could not reach. The status names the first; the posture
	// still travels in its own field.
	for _, posture := range []string{"shed", "stuck", "isolated"} {
		a := newApp(t, api.Options{Runtime: &fakeRuntime{
			state: api.RuntimeState{Posture: posture},
		}})
		_, body := get(t, a, "/health")
		if body["status"] != api.StatusUnconfigured {
			t.Errorf("posture %q on an unconfigured node: status = %v, want unconfigured",
				posture, body["status"])
		}
		if body["posture"] != posture {
			t.Errorf("posture field = %v, want %q kept beside the status", body["posture"], posture)
		}
	}
}

// --- readiness ----------------------------------------------------------- //

func TestReadinessNeedsAConfiguredNode(t *testing.T) {
	t.Parallel()
	// An unconfigured node cannot verify a webhook signature, and taking
	// it out of rotation is how a fleet avoids answering with a node that
	// would only reject the delivery.
	var current *config.Company
	a := newApp(t, api.Options{Sources: queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: liveCompanySource(t, func() *config.Company { return current }),
	}})
	if status, body := get(t, a, "/ready"); status != http.StatusServiceUnavailable || body["ready"] != false {
		t.Errorf("status = %d body = %v, want 503", status, body)
	}
	current = &config.Company{Name: "Acme"}
	if status, body := get(t, a, "/ready"); status != http.StatusOK || body["ready"] != true {
		t.Errorf("status = %d body = %v, want 200", status, body)
	}
}

func TestADrainLeavesRotationImmediately(t *testing.T) {
	t.Parallel()
	// The split from /health is what lets a node leave rotation the moment
	// a drain starts while still reporting itself alive for the minutes
	// its turns need to finish.
	a := newApp(t, api.Options{
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: active(t)},
		Runtime: &fakeRuntime{state: api.RuntimeState{ShuttingDown: true, Posture: "serve"}},
	})
	status, body := get(t, a, "/ready")
	if status != http.StatusServiceUnavailable {
		t.Errorf("status = %d during a drain, want 503", status)
	}
	if body["draining"] != true {
		t.Errorf("body = %v", body)
	}
}

// A REFUSED /ready SAYS WHY, in one field, in the precedence the health status
// uses. Three fields that each say part of it leave a load balancer's log of a
// failed probe to be decoded by whoever reads it, and they decode it wrong the
// day a node is both draining and diverged.
func TestARefusedReadinessNamesItsReason(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		configured bool
		state      api.RuntimeState
		want       string
	}{
		{"draining outranks everything", false,
			api.RuntimeState{ShuttingDown: true, Posture: "stuck"}, api.ReasonDraining},
		{"unconfigured outranks a posture", false,
			api.RuntimeState{Posture: "shed"}, api.ReasonUnconfigured},
		{"a diverged posture names itself", true,
			api.RuntimeState{Posture: "shed"}, "shed"},
		{"stuck names itself", true,
			api.RuntimeState{Posture: "stuck"}, "stuck"},
		{"a ready node names nothing", true,
			api.RuntimeState{Posture: "wait"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sources := queries.Sources{FleetTime: fleettime.New(nil, nil), Company: companySource(t, nil)}
			if tc.configured {
				sources.Company = active(t)
			}
			a := newApp(t, api.Options{
				Runtime: &fakeRuntime{state: tc.state}, Sources: sources,
			})
			status, body := get(t, a, "/ready")
			got, present := body["reason"]
			if tc.want == "" {
				if present || status != http.StatusOK {
					t.Errorf("status %d, reason %v, want 200 and no reason", status, got)
				}
				return
			}
			if got != tc.want || status != http.StatusServiceUnavailable {
				t.Errorf("status %d, reason %v, want 503 and %q", status, got, tc.want)
			}
		})
	}
}

func TestOnlyShedAndStuckTakeANodeOutOfRotation(t *testing.T) {
	t.Parallel()
	// Both exclusions are load-bearing. wait is ordinary propagation
	// during a rollout, so failing readiness there would make every
	// successful rollout a fleet-wide outage; isolated means NO node
	// applied the revision, so taking this one out would take the fleet
	// out over one bad revision.
	for posture, wantReady := range map[string]bool{
		"serve": true, "wait": true, "isolated": true,
		"shed": false, "stuck": false,
	} {
		a := newApp(t, api.Options{
			Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: active(t)},
			Runtime: &fakeRuntime{state: api.RuntimeState{Posture: posture}},
		})
		status, body := get(t, a, "/ready")
		if body["ready"] != wantReady {
			t.Errorf("posture %q: ready = %v, want %v", posture, body["ready"], wantReady)
		}
		wantStatus := http.StatusServiceUnavailable
		if wantReady {
			wantStatus = http.StatusOK
		}
		if status != wantStatus {
			t.Errorf("posture %q: status = %d, want %d", posture, status, wantStatus)
		}
	}
}

// --- the guard ----------------------------------------------------------- //

func TestTheProbesAreReachableWithoutAToken(t *testing.T) {
	t.Parallel()
	// An orchestrator has no token, and a liveness check that 401s is a
	// liveness check that fails.
	b := closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: active(t)}})

	for _, path := range []string{"/health", "/ready"} {
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, authed(httptest.NewRequest(http.MethodGet, path, nil)))
		if rec.Code == http.StatusUnauthorized {
			t.Errorf("%s was guarded", path)
		}
	}
}

func TestTheGuardIsMountedEvenWithNoTierA(t *testing.T) {
	t.Parallel()
	// Tier A supplies the posture, never the existence of a check.
	// A TIER A THAT NAMES NO CREDENTIAL, which is what config refuses once
	// the API is served and what an embedder building this struct directly
	// can still produce. Tier A supplies the posture, never the existence
	// of a check.
	b := config.DefaultBootstrap()
	a := newApp(t, api.Options{Bootstrap: &b})
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, authed(httptest.NewRequest(http.MethodPost, "/config/revisions", nil)))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d with no Tier A, want 401", rec.Code)
	}
	if a.Guard() == nil {
		t.Error("no guard was built")
	}
}

func TestAnUnknownRouteIsNotFound(t *testing.T) {
	t.Parallel()
	a := newApp(t, api.Options{})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/nope", nil)
	req.Header.Set("Authorization", "Bearer "+fixtureToken)
	a.ServeHTTP(rec, req)
	// 404 rather than 401: the credential is accepted, so the request
	// reaches the mux, which then has nothing for it.
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

// THERE IS NO BUDGET RESET (ADR-0019). A ceiling is per calendar window and a
// window's allowance comes back when it turns over; room before then is made by
// raising the ceiling. Asked with a credential that could write, so a 404 is
// the mux having nothing rather than the guard refusing a stranger.
func TestThereIsNoBudgetResetRoute(t *testing.T) {
	t.Parallel()
	b := closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b})
	req := httptest.NewRequest(http.MethodPost, "/budgets/reset", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("POST /budgets/reset = %d, want 404: nothing resets a window", rec.Code)
	}
}

// THE NODE ID NAMES THE PROCESS THAT ANSWERED, and it is the RESOLVED one.
//
// The field that turns "the config apply failed" into "the config apply failed
// on node-2" once a load balancer sits in front of more than one process, and
// the only way a caller can tell which one it reached. It used to be read off
// the raw `node.id` field, which is empty on a node named through
// CREWLET_NODE_ID: every such node answered as the default, node-0, while its
// presence lease and the fleet view named it correctly. So the Bootstrap here
// names a DIFFERENT node, and the body must not report it.
func TestTheNodeIDNamesTheProcessThatAnswered(t *testing.T) {
	t.Parallel()
	b := config.DefaultBootstrap()
	b.Node.ID = "the-raw-field"
	a := newApp(t, api.Options{Bootstrap: &b, Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), NodeID: "node-2"}})

	if _, body := get(t, a, "/health"); body["node"] != "node-2" {
		t.Errorf("health node = %v, want the resolved node-2", body["node"])
	}
	if _, body := get(t, a, "/ready"); body["node"] != "node-2" {
		t.Errorf("ready node = %v, want the resolved node-2", body["node"])
	}
}

// closedPosture is Tier A carrying one credential, for the cases that check
// what stays reachable anyway.
//
// It used to also turn `allow_anonymous_read` off, which is what made it
// "closed". Every posture is that posture now: a guarded route needs a
// credential whatever the method, so the only thing this still has to say is
// which credential exists.
func closedPosture() config.Bootstrap {
	b := config.DefaultBootstrap()
	authorize(&b, config.APIToken{ID: "founder", Token: "secret"})
	return b
}

// authorize gives a bootstrap its credentials AND the authority behind them.
//
// BOTH HALVES, because a principal's grants are what its token declares as
// the node's admin posture lets it carry: an unset `api.auth.admin` confers
// nothing whatever a token asks for, and a token declaring nothing carries
// nothing. Either way every question past the overview refuses for want of a
// grant, failing cases about the drain or a route's shape on authority.
//
// The default is `admin` on a node that serves it. A token passed with grants
// of its own keeps them, which is how a case narrows itself to the authority
// it IS about.
func authorize(b *config.Bootstrap, tokens ...config.APIToken) {
	b.API.Auth.Admin = iam.AdminServe
	for i := range tokens {
		if tokens[i].Grants == nil {
			tokens[i].Grants = []iam.Grant{iam.GrantAdmin}
		}
	}
	b.API.Auth.Tokens = tokens
}

// THE APP ANSWERS A PREFLIGHT WITHOUT A CREDENTIAL.
//
// The browser posture has to wrap the credential one, and that is not a style
// choice: a preflight is an `OPTIONS` the browser sends itself with no
// Authorization header, because it will not attach one until it has been told
// the origin is permitted. Wired inside the guard, every preflight to a
// guarded route answers 401, the browser reports a CORS failure, and the real
// request is never sent — so the allow-list would be as unreachable as it was
// when nothing read it at all.
func TestAPreflightToAGuardedRouteIsAnswered(t *testing.T) {
	t.Parallel()
	b := config.DefaultBootstrap()
	b.API.Auth.AllowedOrigins = []string{"https://ops.example.com"}
	authorize(&b, config.APIToken{ID: "founder", Token: "s3cret"})
	a := newApp(t, api.Options{Bootstrap: &b})

	// `/config` is guarded on every method, so it is exactly the route
	// whose preflight the guard would answer 401.
	r := httptest.NewRequest(http.MethodOptions, "/config", nil)
	r.Header.Set("Origin", "https://ops.example.com")
	r.Header.Set("Access-Control-Request-Method", "PATCH")
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, r)

	if rec.Code == http.StatusUnauthorized {
		t.Fatal("the preflight was answered by the guard, which the browser " +
			"cannot put a token on — so every cross-origin write to a guarded " +
			"route fails before it is sent")
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://ops.example.com" {
		t.Errorf("the preflight permitted %q — an allow-list nothing stamps "+
			"onto a response is one the browser never sees", got)
	}
	if n := a.CORS().Origins(); n != 1 {
		t.Errorf("the app reports %d permitted origin(s), want 1", n)
	}
}

// HEALTH NAMES THE IDENTITY DUTIES THIS NODE ARMED, and at which interval.
//
// A duty that was never armed — a node with no workers, no secret store, no
// provider — looks from every other vantage point exactly like one quietly
// finding nothing to do: no record, no log line, no deleted key. This is the
// one place an operator can read off which of them this node will run and how
// often, and a node that armed none says so with `{}` rather than a null a
// client would read as "cannot say".
func TestHealthNamesTheIdentityDutiesThisNodeArmed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		armed map[string]time.Duration
		want  map[string]any
	}{
		{"a worker node", map[string]time.Duration{
			"iam_sweep": time.Hour,
		}, map[string]any{"iam_sweep": 3600.0}},
		{"a node that armed none", nil, map[string]any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newApp(t, api.Options{
				Runtime: &fakeRuntime{state: api.RuntimeState{
					Posture: "serve", IdentityDuties: tc.armed,
				}},
				Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: active(t)},
			})
			_, body := get(t, a, "/health")
			got, ok := body["identity_duty_seconds"].(map[string]any)
			if !ok {
				t.Fatalf("identity_duty_seconds = %#v, want an object",
					body["identity_duty_seconds"])
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("identity_duty_seconds = %v, want %v", got, tc.want)
			}
		})
	}
}

// /HEALTH SAYS WHETHER THE COMPANY HAS ITS FIRST PERSON — TO ANYBODY.
//
// A fresh install has nobody in it; /health is the probe every visitor
// reaches, with no credential but the deployment's own before the first
// person. `unknown` is its own answer, never `unclaimed`: told nobody is in, a
// dashboard would give an empty company's guidance to a started one. A node
// with no identity rows says nothing at all, and none of it moves the status.
//
// Mutations: fold the seam's error into `unclaimed` and the unknown row goes
// red; answer the field on a node with no seam and the first row does.
func TestHealthSaysWhetherTheCompanyHasItsFirstPerson(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		seam     api.Identity
		identity any
	}{
		{"a node that holds no identity rows", nil, nil},
		{"a node that cannot read its identity estate",
			func(context.Context) (bool, error) {
				return false, fmt.Errorf("the identity log is behind")
			}, api.IdentityUnknown},
		{"a company that has started",
			func(context.Context) (bool, error) { return true, nil },
			api.IdentityReady},
		{"a company nobody is enrolled in yet",
			func(context.Context) (bool, error) { return false, nil },
			api.IdentityUnclaimed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newApp(t, api.Options{
				Runtime:  &fakeRuntime{state: api.RuntimeState{Posture: "serve"}},
				Sources:  queries.Sources{FleetTime: fleettime.New(nil, nil), Company: active(t)},
				Identity: tc.seam,
			})
			// NO CREDENTIAL: an unclaimed company has nobody to present one.
			rec := httptest.NewRecorder()
			a.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
			var body map[string]any
			if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if rec.Code != http.StatusOK || body["status"] != api.StatusOK {
				t.Errorf("an anonymous /health answered %d, status %v", rec.Code,
					body["status"])
			}
			if got, present := body["identity"]; got != tc.identity ||
				present != (tc.identity != nil) {
				t.Errorf("identity = %v (present %v), want %v", got, present,
					tc.identity)
			}
		})
	}
}
