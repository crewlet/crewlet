package queries_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// browserLaunch is the job every case's run record names, and browserRun that
// record: a running job on the seat `swe`, with a ready browser that relays
// its screen.
var browserLaunch = uuid.MustParse("0f8c4b1e-6a3d-4c2b-9e1f-7a5d3c2b1e0f")

func browserRun() sandbox.PendingRun {
	return sandbox.PendingRun{TurnID: "t1", LaunchID: browserLaunch.String(), AgentHandle: "swe",
		AgentID: uuid.NewString(), Status: sandbox.StatusRunning,
		Launch: sandbox.LaunchRecord{Browser: &types.ExecutorBrowser{State: browser.EnsureReady,
			Chromium: "158.0.8127.18", ChromiumMajor: 158}}}
}

// browserParams names browserRun's job.
var browserParams = map[string]any{"turn_id": "t1", "launch_id": browserLaunch.String()}

// recordingBrowsers answers every question with the outcome it is told to, and
// keeps what it was handed.
type recordingBrowsers struct {
	mu      sync.Mutex
	handed  []screen.ViewQuery
	outcome screen.ViewOutcome
}

func (r *recordingBrowsers) View(_ context.Context, q screen.ViewQuery) (screen.Status, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handed = append(r.handed, q)
	return screen.Status{V: screen.StatusVersion, TurnID: q.TurnID, LaunchID: q.LaunchID, Outcome: r.outcome},
		nil
}

// countedRuns is fixedRuns counting every record it is asked for.
type countedRuns struct {
	fixedRuns
	mu   sync.Mutex
	gets int
}

func (c *countedRuns) Get(ctx context.Context, turnID string) (sandbox.PendingRun, bool, error) {
	c.mu.Lock()
	c.gets++
	c.mu.Unlock()
	return c.fixedRuns.Get(ctx, turnID)
}

// browserState asks executor_browser of browserRun's job as caller.
func browserState(caller context.Context, s queries.Sources) (any, error) {
	r := queries.NewRegistry()
	queries.Register(r, s)
	return r.Answer(caller, "executor_browser", browserParams)
}

// ONLY THE PEOPLE WHO LEAD A SEAT READ ITS BROWSER'S STATE, and an
// administrator: a page can show a credential, so the state is decided as a
// watch of the browser is, on the run's seat, and never for an agent seat or an
// assistant, whoever's grant it carries.
//
// The seat is the one the run's record names, read only once the caller could
// be admitted by it: a caller who leads nobody is refused before the record is
// read, so a record that cannot be read is no reason to come back for them.
//
// Mutations: decide `audit.read` first, as the tail does, and the
// administrator's assistant is answered; read the record before the first
// decision, and the caller who leads nobody is answered unavailable.
func TestOnlyThePeopleWhoLeadASeatReadItsBrowsersState(t *testing.T) {
	t.Parallel()
	lead := iam.Principal{ID: uuid.New(), Login: "ana", Kind: iam.KindPerson, Seat: "ana",
		Stage: iam.StageActive}
	admin := iam.Principal{ID: uuid.New(), Login: "root", Kind: iam.KindPerson, Seat: "root",
		Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin}}
	token := lead
	token.ID, token.Via = uuid.New(), iam.MachineTokenName(uuid.NewString())
	agent := iam.Principal{ID: uuid.New(), Login: "seat:ana", Kind: iam.KindSeat, Seat: "ana",
		Stage: iam.StageActive}
	leadsSwe := leadsChart{lead: "ana", report: "swe"}
	for _, c := range []struct {
		name   string
		caller context.Context
		chart  authz.Chart
		runs   queries.PendingRuns
		reason authz.Reason
		err    error
	}{
		{"the seat's lead", iam.WithPrincipal(t.Context(), lead), leadsSwe, fixedRuns{browserRun()}, "", nil},
		{"an administrator", iam.WithPrincipal(t.Context(), admin), flatChart{}, fixedRuns{browserRun()}, "",
			nil},
		{"the lead's machine token", iam.WithPrincipal(t.Context(), token), leadsSwe,
			fixedRuns{browserRun()}, "", nil},
		{"a lead of another seat", iam.WithPrincipal(t.Context(), lead),
			leadsChart{lead: "ana", report: "ops"}, fixedRuns{browserRun()}, authz.ReasonNotSelf, nil},
		{"a person who leads nobody, on a record that cannot be read",
			iam.WithPrincipal(t.Context(), lead), flatChart{}, unreachableRuns{}, authz.ReasonNotSelf, nil},
		{"an agent seat leading the seat", iam.WithPrincipal(t.Context(), agent), leadsSwe,
			fixedRuns{browserRun()}, authz.ReasonSeatRefused, nil},
		{"the lead's assistant", through(lead), leadsSwe, fixedRuns{browserRun()},
			authz.ReasonAssistRefused, nil},
		{"an administrator's assistant", through(admin), flatChart{}, fixedRuns{browserRun()},
			authz.ReasonAssistRefused, nil},
		{"the seat's lead, on a record that cannot be read", iam.WithPrincipal(t.Context(), lead), leadsSwe,
			unreachableRuns{}, "", queries.ErrUnavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			reader := &recordingBrowsers{outcome: screen.OutcomeReady}
			got, err := browserState(c.caller, queries.Sources{FleetTime: fleettime.New(nil, nil), ExecutorBrowser: reader, Audience: sandboxtest.Audiences{}, Sandbox: c.runs,
				Chart: c.chart})
			var refusal *queries.Refusal
			switch {
			case c.err != nil:
				if !errors.Is(err, c.err) {
					t.Fatalf("answered %v, want %v", err, c.err)
				}
			case c.reason != "":
				if !errors.As(err, &refusal) || refusal.Reason != c.reason {
					t.Fatalf("answered %#v, %v; want a refusal for %s", got, err, c.reason)
				}
				if c.reason == authz.ReasonNotSelf && !slices.Equal(refusal.Grants, []iam.Grant{iam.GrantAdmin}) {
					t.Errorf("the refusal names %v, want the access that admits anybody: [admin]",
						refusal.Grants)
				}
			default:
				status, ok := got.(screen.Status)
				if err != nil || !ok || status.Outcome != screen.OutcomeReady {
					t.Fatalf("answered %#v, %v; want the reader's answer", got, err)
				}
			}
			if asked := len(reader.handed) > 0; asked != (c.reason == "" && c.err == nil) {
				t.Errorf("the reader was asked: %v", asked)
			}
		})
	}
}

// A CALLER THIS NODE COULD NOT TELL IS UNDECIDED, NEVER REFUSED: while the
// identity estate does not answer, the question is unavailable and the watch's
// decision on the seat unknown, so neither a person asking nor a stream held
// open is told they may not watch a browser they lead.
//
// Mutation: read the principal with its resolution dropped in WatchDecision,
// and the decision is a refusal of nobody.
func TestACallerThisNodeCouldNotTellIsUndecidedNeverRefused(t *testing.T) {
	t.Parallel()
	caller := iam.WithUnresolved(t.Context(), errors.New("the identity estate did not answer"))
	s := queries.Sources{FleetTime: fleettime.New(nil, nil), ExecutorBrowser: &recordingBrowsers{outcome: screen.OutcomeReady},
		Audience: sandboxtest.Audiences{}, Sandbox: fixedRuns{browserRun()}, Chart: leadsChart{lead: "ana", report: "swe"}}
	if _, err := browserState(caller, s); !errors.Is(err, queries.ErrUnavailable) {
		t.Errorf("the question was answered %v, want unavailable", err)
	}
	if d := s.WatchDecision(caller, "swe"); !d.Unknown() {
		t.Errorf("the watch's decision is %+v, want unknown", d)
	}
}

// A BROWSER QUESTION NAMES ITS JOB BY ITS TURN AND ITS LAUNCH, the launch a
// UUID: a turn can launch more than one job, and a browser is its job's.
// Anything else is the caller's to change, refused before anything is decided
// or read.
//
// Mutation: accept any launch id, and the run whose launch is no UUID is
// answered.
func TestABrowserQuestionNamesItsJobByTurnAndLaunch(t *testing.T) {
	t.Parallel()
	runs := &countedRuns{fixedRuns: fixedRuns{browserRun()}}
	reader := &recordingBrowsers{outcome: screen.OutcomeReady}
	s := queries.Sources{FleetTime: fleettime.New(nil, nil), ExecutorBrowser: reader, Audience: sandboxtest.Audiences{}, Sandbox: runs, Chart: flatChart{}}
	for _, params := range []map[string]any{
		{"turn_id": "t1"}, {"launch_id": browserLaunch.String()},
		{"turn_id": " ", "launch_id": browserLaunch.String()},
		{"turn_id": "t1", "launch_id": "launch-1"},
		{"turn_id": "t1", "launch_id": uuid.Nil.String()},
	} {
		r := queries.NewRegistry()
		queries.Register(r, s)
		if _, err := r.Answer(everyGrant(t), "executor_browser", params); !errors.Is(err, queries.ErrBadParams) {
			t.Errorf("executor_browser %v = %v; want a bad-params refusal", params, err)
		}
	}
	if runs.gets != 0 || len(reader.handed) != 0 {
		t.Errorf("a refused question read %d records and asked the reader %d times, want none",
			runs.gets, len(reader.handed))
	}
	if _, err := browserState(everyGrant(t), s); err != nil {
		t.Fatalf("the job's own ids were refused: %v", err)
	}
	if len(reader.handed) != 1 || reader.handed[0].LaunchID != browserLaunch || reader.handed[0].TurnID != "t1" {
		t.Errorf("the reader was handed %+v, want the job named", reader.handed)
	}
}

// countingBroker is a fleet broker that hears nothing and counts every ask a
// reader makes of a seat's holder.
type countingBroker struct {
	mu   sync.Mutex
	asks int
}

func (b *countingBroker) AskEach(context.Context, string, []byte, func([]byte) bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.asks++
	return nil
}

func (b *countingBroker) Listen(context.Context, string, queue.ListenFunc) (queue.Unsubscribe, error) {
	return func(context.Context) error { return nil }, nil
}

// A RUN NO RECORD NAMES IS NOT RUNNING, AND NO HOLDER IS ASKED: the record is
// what names the run's seat, its launch and its browser, so with none there is
// nothing to ask about and nobody to ask. Answered by the real reader, which
// judges the record the decision read: `not_running` with no status, as a
// record that is gone reads, and with what no holder said sent as nothing:
// `running` empty, no browser, check-in or relay heard (each null), no node
// asked, and no watchers.
//
// Mutation: hand the reader a record as found whatever the decision read, and
// the run is answered as one that moved to another launch.
func TestARunNoRecordNamesIsNotRunningAndAsksNoHolder(t *testing.T) {
	t.Parallel()
	wires, err := screen.NewWires(recordseal.OneKey("k1", "the executor browser question's fleet key"))
	if err != nil {
		t.Fatal(err)
	}
	broker := &countingBroker{}
	reader, err := screen.NewReader(screen.FleetOptions{Node: "node-a", Broker: broker,
		Leases: queries.StillLeases(), Wires: wires})
	if err != nil {
		t.Fatal(err)
	}
	for name, caller := range map[string]context.Context{
		"an administrator":   everyGrant(t),
		"a person who leads": asSeat(t, "ana"),
	} {
		got, err := browserState(caller, queries.Sources{FleetTime: fleettime.New(nil, nil), ExecutorBrowser: reader, Audience: sandboxtest.Audiences{}, Sandbox: fixedRuns{},
			Chart: leadsChart{lead: "ana", report: "swe"}})
		status, ok := got.(screen.Status)
		if err != nil || !ok || status.Outcome != screen.OutcomeNotRunning || status.RecordStatus != "" ||
			status.LaunchID != browserLaunch {
			t.Errorf("%s was answered %#v, %v; want not_running with no status", name, got, err)
		}
		wire := asMap(t, got)
		for key, want := range map[string]any{"running": "", "browser": nil, "checkin": nil,
			"relay_seen": nil, "node": "", "watchers": []any{}, "watchers_more": float64(0)} {
			if value, sent := wire[key]; !sent || !reflect.DeepEqual(value, want) {
				t.Errorf("%s was sent %s %#v (sent %v), want %#v", name, key, value, sent, want)
			}
		}
	}
	if broker.asks != 0 {
		t.Errorf("a run no record names asked a seat's holder %d times, want none", broker.asks)
	}
}

// THE READER IS HANDED THE RECORD THE DECISION READ: one read of the run's
// record a question, so the state is judged from the record that decided who
// may read it, never from a later one a second read could find.
//
// Mutation: read the record again before asking the reader, and the question
// reads it twice.
func TestTheReaderIsHandedTheRecordTheDecisionRead(t *testing.T) {
	t.Parallel()
	run := browserRun()
	for name, caller := range map[string]context.Context{
		"an administrator, admitted before the record": everyGrant(t),
		"a lead, decided on the record's seat":         asSeat(t, "ana"),
	} {
		runs := &countedRuns{fixedRuns: fixedRuns{run}}
		reader := &recordingBrowsers{outcome: screen.OutcomeReady}
		if _, err := browserState(caller, queries.Sources{FleetTime: fleettime.New(nil, nil), ExecutorBrowser: reader, Audience: sandboxtest.Audiences{}, Sandbox: runs,
			Chart: leadsChart{lead: "ana", report: "swe"}}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if runs.gets != 1 {
			t.Errorf("%s: the record was read %d times, want once", name, runs.gets)
		}
		if len(reader.handed) != 1 || !reader.handed[0].Found || reader.handed[0].Run.TurnID != run.TurnID ||
			reader.handed[0].Run.AgentID != run.AgentID {
			t.Errorf("%s: the reader was handed %+v, want the record read", name, reader.handed)
		}
	}
}
