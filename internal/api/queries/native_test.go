package queries_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// stubWork and stubPages record what filter the surface built, which is the
// half a round trip through a real reader would hide: the questions here are
// almost entirely about turning a query string into a Filter, and a test that
// only checked the rows would pass with every filter dropped.
type stubWork struct {
	flowHours    []worklet.FlowHours
	pickups      []time.Duration
	patterns     worklet.WorkPatterns
	places       map[string]worklet.TurnPlace
	placesAsked  []string
	turns        worklet.TaskTurns
	turnsRef     string
	turnsCursor  string
	turnsLimit   int
	inbox        worklet.InboxAnswer
	inboxQuery   worklet.InboxQuery
	routing      worklet.RoutingAnswer
	routingQuery worklet.RoutingQuery
	ranked       []worklet.Ranked
	searchText   string
	searchLimit  int
	searched     knowledge.Coverage
	query        worklet.Query
	answer       worklet.Answer
	detail       worklet.TaskDetail
	// The work that names atlas entries, and how often it was read.
	marks       worklet.EntryMarks
	entryWork   worklet.EntryWork
	entryQuery  worklet.EntryWorkQuery
	entryReads  int
	views       worklet.ViewQuery
	every       worklet.EveryViewQuery
	listing     worklet.ViewListing
	personQuery worklet.PersonQuery
	person      worklet.PersonState

	projectQuery  worklet.ProjectQuery
	projects      worklet.ProjectListing
	detailQuery   worklet.ProjectDetailQuery
	project       worklet.ProjectDetail
	workloadQuery worklet.WorkloadQuery
	workload      worklet.WorkloadAnswer

	// The instant and the clock each day-cutting read was handed, so a
	// test can hold a surface to the company's own midnight.
	expandNow, workloadNow, myWorkNow    time.Time
	expandZone, workloadZone, myWorkZone *time.Location

	expandViewer  worklet.Viewer
	activityQuery worklet.ActivityQuery
	activity      worklet.ActivityAnswer
	myWorkQuery   worklet.MyWorkQuery
	myWork        worklet.MyWork

	flowQuery      worklet.FlowQuery
	flow           worklet.FlowAnswer
	feedQuery      worklet.FeedQuery
	feed           worklet.FeedPage
	decisionsQuery worklet.DecisionsQuery
	decisions      worklet.DecisionsAnswer
	answeredQuery  worklet.DecisionsQuery
	answered       worklet.AnsweredAnswer

	catalogueQuery worklet.CatalogueQuery
	taskLevel      statelog.ReadLevel
	taskFresh      statelog.Freshness
	taskWants      worklet.DetailWants

	// expandErr is what expanding a view's parameters fails with.
	expandErr error

	// asks is the thread the asked probe reads: the comment an OPEN ask
	// addressed to each author's handle would be answered as, absent for
	// one nobody asked; threadErr is what that read fails with, and
	// threadAsked every query it was handed.
	asks        map[string]string
	threadErr   error
	threadAsked []worklet.ThreadQuery

	err error
}

// Thread answers the asked probe from [stubWork.asks], as the tracker's own
// inference would: the one open ask addressed to the author, or none.
func (s *stubWork) EntryMarks(context.Context, statelog.ReadLevel) (worklet.EntryMarks, error) {
	s.entryReads++
	return s.marks, s.err
}

func (s *stubWork) EntryWork(_ context.Context, q worklet.EntryWorkQuery, _ time.Time) (worklet.EntryWork, error) {
	s.entryReads++
	s.entryQuery = q
	return s.entryWork, s.err
}

func (s *stubWork) FlowHours(context.Context, worklet.FlowHoursQuery) ([]worklet.FlowHours, error) {
	return s.flowHours, nil
}

func (s *stubWork) FlowItems(context.Context, worklet.FlowHoursQuery) (map[string]int, error) {
	return map[string]int{}, nil
}

func (s *stubWork) FlowPickups(context.Context, worklet.FlowHoursQuery) ([]time.Duration, error) {
	if s.pickups == nil {
		return []time.Duration{}, nil
	}
	return s.pickups, nil
}

func (s *stubWork) WorkPatterns(context.Context, worklet.PatternsQuery) (worklet.WorkPatterns, error) {
	return s.patterns, nil
}

func (s *stubWork) Thread(_ context.Context, q worklet.ThreadQuery,
	_ statelog.Freshness) (worklet.ResolvedThread, error) {

	s.threadAsked = append(s.threadAsked, q)
	if s.threadErr != nil {
		return worklet.ResolvedThread{}, s.threadErr
	}
	return worklet.ResolvedThread{Answers: s.asks[q.Author]}, nil
}

func (s *stubWork) Projects(_ context.Context, q worklet.ProjectQuery) (
	worklet.ProjectListing, error) {

	s.projectQuery = q
	return s.projects, s.err
}

func (s *stubWork) Project(_ context.Context, q worklet.ProjectDetailQuery) (
	worklet.ProjectDetail, error) {

	s.detailQuery = q
	return s.project, s.err
}

func (s *stubWork) Workload(_ context.Context, q worklet.WorkloadQuery,
	now time.Time, loc *time.Location) (worklet.WorkloadAnswer, error) {

	s.workloadQuery = q
	s.workloadNow, s.workloadZone = now, loc
	return s.workload, s.err
}

func (s *stubWork) Activity(_ context.Context, q worklet.ActivityQuery,
	_ time.Time) (worklet.ActivityAnswer, error) {

	s.activityQuery = q
	return s.activity, s.err
}

func (s *stubWork) MyWork(_ context.Context, q worklet.MyWorkQuery,
	now time.Time, loc *time.Location) (worklet.MyWork, error) {

	s.myWorkQuery = q
	s.myWorkNow, s.myWorkZone = now, loc
	return s.myWork, s.err
}

func (s *stubWork) EveryView(_ context.Context, q worklet.EveryViewQuery) (worklet.ViewListing, error) {
	s.every = q
	return s.listing, s.err
}

func (s *stubWork) Views(_ context.Context, q worklet.ViewQuery) (worklet.ViewListing, error) {
	s.views = q
	return s.listing, s.err
}

func (s *stubWork) ExpandedQuery(_ context.Context, params map[string]any,
	viewer worklet.Viewer, now time.Time, loc *time.Location) (worklet.Query, error) {

	// RECORDED, because the viewer is the one input to this call that the
	// parsed query does not carry: it is a property of the surface rather
	// than a filter, so a handler that dropped it would still return rows.
	s.expandViewer = viewer
	s.expandNow, s.expandZone = now, loc
	if s.expandErr != nil {
		return worklet.Query{}, s.expandErr
	}
	return worklet.ParseQuery(worklet.MapParams(params), now, loc)
}

func (s *stubWork) Catalogue(_ context.Context,
	q worklet.CatalogueQuery) (worklet.CatalogueAnswer, error) {

	s.catalogueQuery = q
	return worklet.CatalogueAnswer{}, nil
}

func (s *stubWork) Person(_ context.Context, q worklet.PersonQuery, _ time.Time) (worklet.PersonState, error) {
	s.personQuery = q
	return s.person, s.err
}

func (s *stubWork) Inbox(_ context.Context, q worklet.InboxQuery, _ time.Time) (worklet.InboxAnswer, error) {
	s.inboxQuery = q
	return s.inbox, s.err
}

func (s *stubWork) Flow(_ context.Context, q worklet.FlowQuery, _ time.Time,
	_ *time.Location) (worklet.FlowAnswer, error) {

	s.flowQuery = q
	return s.flow, s.err
}

func (s *stubWork) CompanyFeed(_ context.Context, q worklet.FeedQuery) (worklet.FeedPage, error) {
	s.feedQuery = q
	// AT THE LEVEL ASKED, as the reader answers, so a case can tell which
	// half of a composed feed set the answer's level.
	page := s.feed
	if page.Level == "" {
		page.Level = q.Level
	}
	return page, s.err
}

func (s *stubWork) Decisions(_ context.Context, q worklet.DecisionsQuery, _ time.Time,
	_ *time.Location) (worklet.DecisionsAnswer, error) {

	s.decisionsQuery = q
	return s.decisions, s.err
}

func (s *stubWork) AnsweredAsks(_ context.Context, q worklet.DecisionsQuery, _ time.Time,
	_ *time.Location) (worklet.AnsweredAnswer, error) {

	s.answeredQuery = q
	return s.answered, s.err
}

func (s *stubWork) TurnPlaces(_ context.Context, runs []string,
	_ statelog.Freshness) (map[string]worklet.TurnPlace, error) {

	s.placesAsked = runs
	return s.places, s.err
}

func (s *stubWork) Routing(_ context.Context, q worklet.RoutingQuery, _ time.Time) (
	worklet.RoutingAnswer, error) {

	s.routingQuery = q
	return s.routing, s.err
}

// Search is the stub's half of the SEPARATE search seam — see
// [queries.WorkSearcher]. It is on this type for the harness's convenience
// only; the surface takes the two independently, and a case that wants a node
// with a board and no index leaves `WorkSearch` nil.
func (s *stubWork) Search(_ context.Context, q worklet.SearchQuery) (worklet.SearchAnswer, error) {
	s.searchText, s.searchLimit = q.Text, q.Limit
	return worklet.SearchAnswer{Hits: s.ranked, Coverage: s.searched}, s.err
}

func (s *stubWork) TurnsOf(_ context.Context, ref, cursor string, limit int,
	fresh statelog.Freshness) (worklet.TaskTurns, error) {

	s.turnsRef, s.turnsCursor, s.turnsLimit, s.taskFresh = ref, cursor, limit, fresh
	return s.turns, s.err
}

func (s *stubWork) Tasks(_ context.Context, q worklet.Query, _ time.Time) (worklet.Answer, error) {
	s.query = q
	return s.answer, s.err
}

func (s *stubWork) Task(_ context.Context, _ string, want worklet.DetailWants,
	fresh statelog.Freshness) (worklet.TaskDetail, error) {

	s.taskLevel, s.taskFresh = fresh.Level, fresh
	s.taskWants = want
	return s.detail, s.err
}

type stubPages struct {
	filter doclet.Filter
	list   []doclet.Summary
	total  int
	after  string
	err    error

	// level is what the surface asked for, so a route that stopped naming
	// one is visible: an unset level is what made every page read on this
	// surface a label rather than a guarantee.
	level statelog.ReadLevel

	// fresh is the whole ask, so a route that carried the level and
	// dropped the bounds or the floor beside it is visible too.
	fresh statelog.Freshness

	// activity and revision are what the two newest reads were asked, so a
	// case can prove a filter reached the reader rather than only that
	// rows came back.
	activity     doclet.PageActivityQuery
	changes      []doclet.PageChange
	revision     doclet.Revision
	revisionHeld bool
	askedPage    string
	askedVersion int

	// detail is what Get answers.
	detail doclet.Detail
}

func (s *stubPages) List(_ context.Context, f doclet.Filter,
	fresh statelog.Freshness,
) (doclet.Listing, error) {
	s.filter, s.level, s.fresh = f, fresh.Level, fresh
	return doclet.Listing{
		Pages: s.list, Total: s.total, After: s.after, Level: fresh.Level, Complete: true,
	}, s.err
}

func (s *stubPages) Get(_ context.Context, _ string,
	fresh statelog.Freshness,
) (doclet.Detail, error) {
	s.level, s.fresh = fresh.Level, fresh
	return s.detail, s.err
}

func (s *stubPages) Containers(_ context.Context,
	fresh statelog.Freshness,
) ([]doclet.ContainerListing, error) {
	s.level, s.fresh = fresh.Level, fresh
	return nil, s.err
}

func (s *stubPages) Activity(_ context.Context, q doclet.PageActivityQuery) (
	doclet.PageActivity, error) {

	s.activity = q
	s.level, s.fresh = q.Freshness.Level, q.Freshness
	return doclet.PageActivity{
		Changes: s.changes, Level: q.Freshness.Level, Complete: true,
	}, s.err
}

func (s *stubPages) Revision(_ context.Context, pageID string, version int,
	fresh statelog.Freshness,
) (doclet.Revision, bool, error) {
	s.askedPage, s.askedVersion = pageID, version
	s.level, s.fresh = fresh.Level, fresh
	return s.revision, s.revisionHeld, s.err
}

// personalQuestions are the five scoped by the caller's own record — see
// Sources.recordHandle. They refuse a caller who
// names somebody else's record without the relation or grant that reaches it,
// so a sweep that walks every native question has to present a credential for
// these five. Named once rather than per sweep: the set grew from one to five,
// and each sweep that spelled it as `== "work_my_work"` silently stopped
// covering the rest.
var personalQuestions = map[string]bool{
	"work_my_work": true,
	"work_person":  true,
	"work_inbox":   true,
	"decisions":    true,
	"inbox":        true,
	// The other half of `decisions`, scoped as it is.
	"answered_decisions": true,
}

// askNative runs one question against a registry built from these sources,
// returning the error rather than failing on it: every case here is about a
// refusal, which the shared `ask` helper turns into a Fatalf.
// askNative asks as somebody who USES THE COMPANY: a credential holding every
// app and not admin.
//
// It is that rather than a credential holding everything, deliberately: these
// cases are about the board and the wiki, and asking them with the narrowest
// credential that may use both is what keeps a question quietly becoming
// admin's from going unnoticed here.
func askNative(t *testing.T, s queries.Sources, what string, params map[string]any) (any, error) {
	t.Helper()
	r := queries.NewRegistry()
	queries.Register(r, s)
	return r.Answer(asGrants(t, "", iam.Apps...), what, params)
}

// askTranscripts is askNative for the questions that serve what a turn SAID:
// prompts, tool arguments, a seat's channels with who it has worked with. Every seat's at once is the company-wide trail, which is admin's —
// somebody who uses the company's apps must not reach it (ADR-0033).
func askTranscripts(t *testing.T, s queries.Sources, what string,
	params map[string]any) (any, error) {

	t.Helper()
	r := queries.NewRegistry()
	queries.Register(r, s)
	return r.Answer(asGrants(t, "", iam.GrantAdmin), what, params)
}

// askAsOperator is askNative for the questions that describe the DEPLOYMENT
// rather than the company's work. Separate rather than a parameter on the one
// above, so no case here can hand itself a wider credential by accident.
func askAsOperator(t *testing.T, s queries.Sources, what string,
	params map[string]any) (any, error) {

	t.Helper()
	r := queries.NewRegistry()
	queries.Register(r, s)
	return r.Answer(asGrants(t, "ops-1", iam.AllGrants...), what, params)
}

// asSeat is a context carrying a caller BOUND TO A SEAT, which is what every
// personal answer is scoped by now — the viewer is the principal's own seat
// and no longer a parameter anybody types.
func asSeat(t *testing.T, handle string, grants ...iam.Grant) context.Context {
	t.Helper()
	return iam.WithPrincipal(t.Context(), iam.Principal{
		ID: uuid.New(), Login: handle, Kind: iam.KindPerson, Seat: handle,
		Stage: iam.StageActive, Grants: grants,
	})
}

// askAsSeat is [askNative] for a caller who holds one.
func askAsSeat(t *testing.T, s queries.Sources, handle, what string,
	params map[string]any) (any, error) {

	t.Helper()
	r := queries.NewRegistry()
	queries.Register(r, s)
	return r.Answer(asSeat(t, handle, iam.AllGrants...), what, params)
}

// askHolding is [askAsSeat] for a case about AUTHORITY, which states the
// grants rather than taking every one: [iam.AllGrants] carries admin, which
// every personal class admits before it asks the chart — so a case using it
// against a chart that reports no relation is allowed anyway and asserts
// nothing.
func askHolding(t *testing.T, s queries.Sources, handle, what string,
	params map[string]any, grants ...iam.Grant) (any, error) {

	t.Helper()
	r := queries.NewRegistry()
	queries.Register(r, s)
	return r.Answer(asSeat(t, handle, grants...), what, params)
}

// asGrants is a context carrying a credential with exactly these grants.
func asGrants(t *testing.T, id string, grants ...iam.Grant) context.Context {
	t.Helper()
	if id == "" {
		id = "reader"
	}
	return iam.WithPrincipal(t.Context(), iam.Principal{
		ID: uuid.New(), Login: "token:" + id, Kind: iam.KindMachine,
		Stage: iam.StageActive, Grants: grants,
	})
}

// A QUESTION WITH NO SOURCE IS UNREGISTERED, not registered-and-empty. A
// company on Jira has no native record for this node to have a copy of, and a
// board answering "no work" would say the opposite of what is true.
func TestTheNativeQuestionsAreAbsentWithoutTheirReaders(t *testing.T) {
	for _, what := range []string{"work_items", "work_item", "pages", "page", "containers"} {
		if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil)}, what, nil); !errors.Is(err, queries.ErrUnknown) {
			t.Errorf("%s on a node with no native backend answered %v, want unknown", what, err)
		}
	}
}

// THE CONTAINERS SAY WHICH ONE HOLDS THE TOOL SKILLS, so a screen with no
// skill to list can point at the space one is written in: Agent skills said
// "Add a page to the skills space" with no way to it, because nothing in the
// answer said which space that was. A company that turned tool skills off
// names none.
//
// Mutation: drop `skills` from the answer and the first half fails; answer it
// for a company with tool skills off and the second does.
func TestTheContainersNameTheToolSkillsSpace(t *testing.T) {
	company := &config.Company{}
	src := queries.Sources{FleetTime: fleettime.New(nil, nil),
		Pages:   &stubPages{},
		Company: func() (*config.Company, *org.Organization) { return company, nil },
	}
	got, err := askNative(t, src, "containers", nil)
	if err != nil {
		t.Fatalf("containers: %v", err)
	}
	if skills := got.(map[string]any)["skills"]; skills != config.DefaultSkillsContainer {
		t.Errorf("skills = %v, want the default container %q", skills, config.DefaultSkillsContainer)
	}

	off := ""
	company = &config.Company{Knowledge: config.Knowledge{SkillsContainer: &off}}
	got, err = askNative(t, src, "containers", nil)
	if err != nil {
		t.Fatalf("containers with tool skills off: %v", err)
	}
	if skills, named := got.(map[string]any)["skills"]; named {
		t.Errorf("skills = %v on a company with tool skills off, want none named", skills)
	}
}

// A COPY THAT CANNOT ANSWER SAYS SO. Flattening a failure to an empty list
// would tell a person the company has no work — an answer they act on, by
// filing the duplicate or concluding the migration failed.
//
// THE HYDRATION SENTINEL IS GONE with the projection that raised it: both
// native backends are state-log domains now and both say how far behind they
// are through the coverage on the answer itself, which is a POSITION rather
// than a boolean. What still has to hold is that a read which FAILED is not
// rendered as a read that found nothing.
func TestAReadThatFailedIsNotRenderedAsEmpty(t *testing.T) {
	sentinel := errors.New("the store could not be reached")
	w := &stubWork{err: sentinel}
	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_items", nil); !errors.Is(err, sentinel) {
		t.Errorf("a failed board read answered %v, want the failure", err)
	}
	p := &stubPages{err: sentinel}
	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Pages: p}, "pages", nil); !errors.Is(err, sentinel) {
		t.Errorf("a failed page listing answered %v, want the failure", err)
	}
}

// A RECORD THAT IS NOT THERE IS NOT A FAILURE. A mistyped item key must read
// to an operator as a dead link, not as the server being broken.
func TestAMissingRecordIsNotFound(t *testing.T) {
	w := &stubWork{err: worklet.ErrNoTask}
	_, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_item", map[string]any{"id": "ENG-999"})
	if !errors.Is(err, queries.ErrNotFound) {
		t.Errorf("a missing item answered %v, want not-found", err)
	}
	p := &stubPages{err: doclet.ErrNotFound}
	_, err = askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Pages: p}, "page", map[string]any{"id": "nope"})
	if !errors.Is(err, queries.ErrNotFound) {
		t.Errorf("a missing page answered %v, want not-found", err)
	}
}

// THE ITEM QUERY ASKS FOR EVERY PART, the custom fields included.
//
// A detail read without them rendered a task filed with a severity as one that
// carried none — confidently, in a properties panel, beside a board that had
// just filtered on that very field. The four are asked for together because
// one screen draws all four and a second read for the fields would be a second
// answer that can disagree with the first.
func TestTheItemQueryAsksForEveryPart(t *testing.T) {
	w := &stubWork{}
	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_item",
		map[string]any{"id": "ENG-1"}); err != nil {
		t.Fatalf("work_item: %v", err)
	}
	got := w.taskWants
	// THE CLOCK IS CHECKED ON ITS OWN, below: a pointer compares by address.
	got.Clock = nil
	want := worklet.DetailWants{Comments: true, History: true, Links: true, Fields: true}
	if got != want {
		t.Errorf("work_item asked the reader for %+v, want %+v", got, want)
	}
}

// AND IT ASKS ON THE COMPANY'S CLOCK, so the rail's due date stands on the
// calendar every board's overdue mark was cut on (ADR-0018). Without a clock
// the answer carries no standing and the task page fell back to the reader's
// own "1d ago" beside a board drawing the same task two days late.
func TestTheItemQueryStandsTheDueDateOnTheCompanyClock(t *testing.T) {
	losAngeles, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2031, time.April, 17, 6, 30, 0, 0, time.UTC)
	w := &stubWork{}
	src := queries.Sources{FleetTime: fleettime.New(func() time.Time { return now }, nil),
		Work:    w,
		Now:     func() time.Time { return now },
		Company: companySource(t, &config.Company{Timezone: "America/Los_Angeles"}),
	}
	if _, err := askNative(t, src, "work_item", map[string]any{"id": "ENG-1"}); err != nil {
		t.Fatalf("work_item: %v", err)
	}
	clock := w.taskWants.Clock
	if clock == nil {
		t.Fatal("work_item asked the reader with no clock, so no due date can be stood")
	}
	if !clock.Now.Equal(now) || clock.Zone.String() != losAngeles.String() {
		t.Fatalf("work_item asked on %v in %v, want %v in %v", clock.Now, clock.Zone, now, losAngeles)
	}
}

// AND IT ASKS WITH THE CHART, so the properties panel reads a team's NAME
// where the row holds its key.
//
// What a task's unit fields hold is the unit's KEY as it was when the row was
// written — an address a person typed, short, and possibly one the chart has
// since dropped. Without the chart this answer carried that key alone, and an item
// page said `eng` beside a board column that said Engineering. An unresolved
// reference is also a FINDING — the team has left the chart — so a surface
// that holds a chart and does not pass it reports every task as orphaned.
func TestTheItemQueryAsksWithTheChart(t *testing.T) {
	w := &stubWork{}
	cfg := company(t)
	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Work: w, Company: companySource(t, cfg),
	}, "work_item", map[string]any{"id": "ENG-1"}); err != nil {
		t.Fatalf("work_item: %v", err)
	}
	if w.taskWants.Units == nil {
		t.Error("work_item read the item with no chart, so its unit fields " +
			"render as a key nobody reads and as a team the chart has lost")
	}
}

// A TASK'S TURNS ARE ASKED AT THE CALLER'S CURSOR AND PAGE, HELD TO THE CEILING.
//
// The page walks back through a task's turns by the cursor the previous page
// handed out, and a page bigger than the tracker's own ceiling is the
// ceiling rather than a refusal or an unbounded read. A task that does not
// exist is `not_found`, never an empty list a screen would draw as "no agent
// has worked on this".
func TestTheTurnsQuestionFollowsTheCursorAtTheCallersPage(t *testing.T) {
	w := &stubWork{turns: worklet.TaskTurns{
		Task: "t-1", Key: "ENG-1",
		Turns: []worklet.TaskTurn{{TurnID: "run-2", Ordinal: 2, Tokens: 900}},
		Next:  "41",
	}}
	got, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_item_turns",
		map[string]any{"id": "ENG-1", "cursor": "88", "limit": 500})
	if err != nil {
		t.Fatalf("work_item_turns: %v", err)
	}
	if w.turnsRef != "ENG-1" || w.turnsCursor != "88" || w.turnsLimit != worklet.MaxTaskTurns {
		t.Errorf("asked the reader for (%q, %q, %d), want (ENG-1, 88, %d)",
			w.turnsRef, w.turnsCursor, w.turnsLimit, worklet.MaxTaskTurns)
	}
	page, ok := got.(worklet.TaskTurns)
	if !ok || page.Next != "41" || len(page.Turns) != 1 || page.Turns[0].Ordinal != 2 {
		t.Errorf("answered %#v, want the reader's page with its cursor", got)
	}

	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_item_turns",
		map[string]any{}); !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("no id answered %v, want bad_params", err)
	}
	gone := &stubWork{err: worklet.ErrNoTask}
	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: gone}, "work_item_turns",
		map[string]any{"id": "ENG-404"}); !errors.Is(err, queries.ErrNotFound) {
		t.Errorf("a task that does not exist answered %v, want not_found", err)
	}
}

// THE THREAD QUESTION ASKS FOR THE THREAD ALONE, AT THE CALLER'S CURSOR.
//
// `work_item` returns the newest page and a cursor that nothing read, so every
// comment older than the twentieth was unreachable. This is the read that
// follows the cursor — and it asks for the comments and nothing else, because
// the pane that walks a thread draws none of the history, links or fields a
// detail assembles. The page size is the caller's, held to the tracker's own
// ceiling.
func TestTheThreadQuestionFollowsTheCursorAtTheCallersPage(t *testing.T) {
	w := &stubWork{detail: worklet.TaskDetail{
		Task:           worklet.Task{ID: "t-1", Key: "ENG-1"},
		Comments:       []worklet.Comment{{ID: "c-21", Body: "older"}},
		CommentsCursor: "1700000000:c-20",
	}}
	got, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_comments",
		map[string]any{"item": "ENG-1", "cursor": "1800000000:c-41", "limit": 500})
	if err != nil {
		t.Fatalf("work_comments: %v", err)
	}
	want := worklet.DetailWants{
		Comments: true, CommentCursor: "1800000000:c-41", CommentLimit: worklet.MaxCommentPage,
	}
	if w.taskWants != want {
		t.Errorf("work_comments asked the reader for %+v, want %+v", w.taskWants, want)
	}
	answer := got.(map[string]any)
	if answer["next_cursor"] != "1700000000:c-20" || answer["key"] != "ENG-1" {
		t.Errorf("the answer lost the next cursor or the key: %v", answer)
	}
	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_comments",
		map[string]any{}); err == nil {
		t.Error("a thread asked of no item was answered")
	}
	// AN EMPTY THREAD IS A LIST: an absent key reads like an answer that
	// failed to carry one.
	w.detail = worklet.TaskDetail{Task: worklet.Task{ID: "t-2", Key: "ENG-2"}}
	got, _ = askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_comments",
		map[string]any{"item": "ENG-2"})
	if list, ok := got.(map[string]any)["comments"].([]worklet.Comment); !ok || list == nil {
		t.Errorf("an empty thread answered %v rather than an empty list", got)
	}
	if w.taskWants.CommentLimit != worklet.DetailComments {
		t.Errorf("a caller naming no page got %d, want the detail's own %d",
			w.taskWants.CommentLimit, worklet.DetailComments)
	}
	if w.taskWants.CommentThread != (worklet.CommentThread{}) {
		t.Errorf("a caller naming no thread narrowed the read to %+v", w.taskWants.CommentThread)
	}
	// ONE COMMENT'S CONVERSATION IS NARROWED BY THE READ, so its cursor is
	// that conversation's and not the task's.
	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_comments",
		map[string]any{"item": "ENG-2", "thread": " c-7 ", "with_root": true}); err != nil {
		t.Fatalf("work_comments with a thread: %v", err)
	}
	if want := (worklet.CommentThread{Root: "c-7", WithRoot: true}); w.taskWants.CommentThread != want {
		t.Errorf("a thread asked the reader for %+v, want %+v", w.taskWants.CommentThread, want)
	}
}

// EVERY FILTER REACHES THE READER. A filter honoured on one transport and
// dropped on the other is the exact divergence this package exists to
// prevent, and a board silently ignoring `assignee` looks like a board with
// nothing assigned.
func TestABoardFilterReachesTheReader(t *testing.T) {
	w := &stubWork{}
	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_items", map[string]any{
		"container": "project:eng", "assignee": "swe", "tag": "urgent",
		"status": "todo,in_progress", "q": "deploy", "limit": 10,
	}); err != nil {
		t.Fatalf("work_items: %v", err)
	}
	got := w.query
	// UPPERCASED, because a project key is compared upper everywhere else
	// and a board that only matched the case somebody typed would answer
	// empty for the same project spelled two ways.
	if got.Scope.Project != "ENG" {
		t.Errorf("project reached the reader as %q, want it upper-cased",
			got.Scope.Project)
	}
	if len(got.Assignee) != 1 || got.Assignee[0] != "swe" {
		t.Errorf("assignee reached the reader as %v", got.Assignee)
	}
	if len(got.Tags.Tags) != 1 || got.Tags.Tags[0] != "urgent" || got.Text != "deploy" {
		t.Errorf("a filter was dropped on the way: %+v", got)
	}
	if len(got.Status) != 2 || got.Status[0] != worklet.StatusTodo {
		t.Errorf("statuses reached the reader as %v", got.Status)
	}
	if got.Limit != 10 {
		t.Errorf("paging reached the reader as limit=%d", got.Limit)
	}
}

// AN ABSENT SCOPE IS NEITHER THE WORKSPACE NOR A PROJECT, and the caller
// resolves it from its own surface. Defaulting an omitted container to the
// workspace would make the cheapest thing to type the most expensive query in
// the system — every seat's idle board scanning every project.
func TestAnAbsentContainerIsNeither(t *testing.T) {
	for name, tc := range map[string]struct {
		params    map[string]any
		workspace bool
		project   string
	}{
		"absent":    {params: nil},
		"workspace": {params: map[string]any{"container": "workspace"}, workspace: true},
		"a project": {params: map[string]any{"container": "project:ENG"}, project: "ENG"},
	} {
		t.Run(name, func(t *testing.T) {
			w := &stubWork{}
			if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_items", tc.params); err != nil {
				t.Fatalf("work_items: %v", err)
			}
			if w.query.Scope.Workspace != tc.workspace || w.query.Scope.Project != tc.project {
				t.Errorf("the scope reached the reader as %+v", w.query.Scope)
			}
		})
	}
}

// The same three states for `skills`, and all three are real: only the
// tool-skill pages, everything but them, and everything.
func TestSkillsIsThreeStated(t *testing.T) {
	p := &stubPages{}
	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Pages: p}, "pages", nil); err != nil {
		t.Fatalf("pages: %v", err)
	}
	if p.filter.Skills != nil {
		t.Errorf("an absent `skills` reached the reader as %v", *p.filter.Skills)
	}
	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Pages: p}, "pages", map[string]any{"skills": false}); err != nil {
		t.Fatalf("pages: %v", err)
	}
	if p.filter.Skills == nil || *p.filter.Skills {
		t.Error("skills=false reached the reader as absent or true")
	}
}

// A PAGE CONTAINER REACHES THE READER IN THE KNOWLEDGE BASE'S OWN SPELLING, on
// both reads that take one.
//
// The rows are keyed upper-case, and the READ'S DEFERRAL SCOPE is composed from
// the value as handed in — so a `container=eng` reaching the reader as typed
// asked whether a record held against `eng` was pending, which no writer ever
// files one under, and answered complete over a container a retained record
// was about. The activity read passed its container on untrimmed and
// un-upper-cased, and the list read kept a private copy of the rule.
func TestAPageContainerReachesTheReaderCanonical(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"eng", " Eng ", "ENG"} {
		p := &stubPages{}
		if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Pages: p}, "pages",
			map[string]any{"container": raw}); err != nil {
			t.Fatalf("pages: %v", err)
		}
		if p.filter.Container != "ENG" {
			t.Errorf("pages container=%q reached the reader as %q, want ENG",
				raw, p.filter.Container)
		}
		if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Pages: p}, "page_activity",
			map[string]any{"container": raw}); err != nil {
			t.Fatalf("page_activity: %v", err)
		}
		if p.activity.Container != "ENG" {
			t.Errorf("page_activity container=%q reached the reader as %q, "+
				"want ENG", raw, p.activity.Container)
		}
	}
}

// A TREE LEVEL IS ASKED FOR AND ANSWERED WHOLE: `roots` and `after` reach
// the reader, and the answer carries the listing's TOTAL and the next cursor
// beside the window — without them fifty pages and a container of four hundred
// were one answer.
func TestAPageListingCarriesItsTotalAndCursor(t *testing.T) {
	p := &stubPages{list: []doclet.Summary{{ID: "p1", Title: "Runbooks"}}}
	p.total, p.after = 412, "next-window"
	got, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Pages: p}, "pages",
		map[string]any{"container": "ENG", "roots": true, "after": "cursor-1", "limit": 500})
	if err != nil {
		t.Fatalf("pages: %v", err)
	}
	if !p.filter.Roots || p.filter.After != "cursor-1" || p.filter.Limit != 500 {
		t.Errorf("the reader was asked %+v, want roots, after=cursor-1, limit 500", p.filter)
	}
	answer := got.(map[string]any)
	if answer["total"] != 412 || answer["after"] != "next-window" {
		t.Errorf("the answer carries total %v and after %v, want 412 and the cursor",
			answer["total"], answer["after"])
	}
	// ROOTS AND A PARENT ARE OPPOSITE QUESTIONS, refused rather than one
	// silently winning.
	_, err = askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Pages: p}, "pages",
		map[string]any{"roots": true, "parent": "p1"})
	if !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("roots with a parent answered %v, want bad params", err)
	}
	// AND A CURSOR THE READER REFUSES IS THE CALLER'S MISTAKE.
	p.err = fmt.Errorf("wrapped: %w", doclet.ErrBadCursor)
	_, err = askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Pages: p}, "pages", map[string]any{"after": "junk"})
	if !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("a refused cursor answered %v, want bad params", err)
	}
}

// A LISTING'S ORDER REACHES THE READER, AND ONE IT DOES NOT SERVE IS THE
// CALLER'S MISTAKE.
//
// Agent skills asks for the newest tool skills, which the reader serves from
// the skill rows' own index and nowhere else. So `order` reaches it as asked,
// an order nobody reads is refused naming the set, and the reader's refusal of
// the newest order over any other listing is bad params naming what it is
// served beside — never a 500 for a question the caller can correct.
func TestAPageListingsOrderReachesTheReader(t *testing.T) {
	t.Parallel()
	p := &stubPages{}
	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Pages: p}, "pages",
		map[string]any{"skills": true, "order": "newest"}); err != nil {
		t.Fatalf("pages: %v", err)
	}
	if p.filter.Order != doclet.OrderNewest {
		t.Errorf("order=newest reached the reader as %q", p.filter.Order)
	}
	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Pages: p}, "pages", nil); err != nil {
		t.Fatalf("pages: %v", err)
	}
	if p.filter.Order != "" {
		t.Errorf("an absent order reached the reader as %q, want the reader's own", p.filter.Order)
	}
	_, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Pages: p}, "pages", map[string]any{"order": "oldest"})
	if !errors.Is(err, queries.ErrBadParams) || !strings.Contains(err.Error(), "newest") {
		t.Errorf("an unknown order answered %v, want bad params naming the orders", err)
	}
	p.err = fmt.Errorf("wrapped: %w", doclet.ErrUnservedOrder)
	_, err = askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Pages: p}, "pages", map[string]any{"order": "newest"})
	if !errors.Is(err, queries.ErrBadParams) || !strings.Contains(err.Error(), "skills=true") {
		t.Errorf("an unserved order answered %v, want bad params naming skills=true", err)
	}
}

// A BAD ENUM IS REFUSED NAMING THE CLOSED SET, rather than silently matching
// nothing: a board that answered empty for `status=done` (which is not a
// status here) would send somebody looking for the missing items.
func TestAnUnknownStatusIsRefusedNamingTheSet(t *testing.T) {
	_, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: &stubWork{}}, "work_items",
		map[string]any{"status": "finished"})
	if !errors.Is(err, queries.ErrBadParams) {
		t.Fatalf("an unknown status answered %v, want bad params", err)
	}
	if msg := err.Error(); !strings.Contains(msg, "finished") ||
		!strings.Contains(msg, "six") {
		t.Errorf("the refusal does not name the value and the set: %q", msg)
	}
}

// THE BOARD'S TOTAL IS A SEPARATE HINT, never len(items). A header reporting
// the page size as the project's size says "50 items" for every project with
// more than fifty — and an EXACT total over an unbounded set is the one query
// in this grammar that turns a poll into a scan, which is why it says hint.
func TestTheBoardCarriesItsOwnTotalAndReadLevel(t *testing.T) {
	w := &stubWork{answer: worklet.Answer{
		Rows:      []worklet.TaskRow{{ID: "i1", Key: "ENG-1"}},
		TotalHint: 42, Level: statelog.ReadStale, Complete: true,
	}}
	got, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_items", nil)
	if err != nil {
		t.Fatalf("work_items: %v", err)
	}
	payload, _ := got.(map[string]any)
	if payload["total_hint"] != 42 {
		t.Errorf("the board carried total_hint=%v with one row", payload["total_hint"])
	}
	// AND THE READ LEVEL RIDES WITH IT. A screen that could not say how
	// stale its answer is would render a lagging node identically to a
	// caught-up one — which is the one thing this framework's read levels
	// exist to make impossible.
	if payload["read_level"] != statelog.ReadStale {
		t.Errorf("the board carried read_level=%v", payload["read_level"])
	}
	if payload["complete"] != true {
		t.Errorf("the board carried complete=%v", payload["complete"])
	}
}

// A NODE THAT IS BEHIND ANSWERS "COME BACK", NOT "THE SERVER BROKE".
//
// This is a difference a client acts on: a 503 with a hint refreshes the
// screen in a few seconds, where a 500 tells it to give up on a screen that
// would have worked. The API reference has documented the 503 since the
// surface existed, and nothing produced it — every read refusal reached the
// caller as a plain failure once the tracker moved onto the log.
func TestAReadThisNodeCannotServeYetIsUnavailableRatherThanFailed(t *testing.T) {
	t.Parallel()
	work := &stubWork{err: &statelog.Refused{
		Code: statelog.RefuseBehind, Level: statelog.ReadSession,
		Detail: "this node is 40 000 records behind", RetryAfter: 12 * time.Second,
	}}
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: work})

	_, err := r.Answer(asGrants(t, "", iam.GrantWorklet), "work_items", map[string]any{})
	if !errors.Is(err, queries.ErrUnavailable) {
		t.Fatalf("a node that is behind answered %v — a read refusal that "+
			"reaches a client as a plain failure is rendered as a broken "+
			"server on a screen that would have worked in a few seconds", err)
	}
	// AND THE HINT IS THE REFUSAL'S OWN, derived from how far behind this
	// node is over how fast it is draining, and it survives the wrapping:
	// the REST answer reads it through [statelog.RetryAfter]. A flat five
	// seconds is wrong in both directions on one fleet.
	if got := statelog.RetryAfter(err, 5*time.Second); got != 12*time.Second {
		t.Errorf("the retry hint is %s, want the refusal's own 12s", got)
	}
}

// A FLOOR ON ANOTHER LOG IS THE REQUEST'S MISTAKE, AND A REBUILT STREAM IS
// THIS NODE'S.
//
// The reader refuses a `min_position` naming another domain's log before it
// looks at anything about this node, because every node refuses it the same:
// the caller has to change what it asks, so it is [queries.ErrBadParams]. It
// used to arrive as a `wrong_stream` refusal and be answered unavailable — a
// 503 sending a client to another node that refused it identically. The code
// keeps its other meaning, which IS a state of this node (its checkpoint past
// the log's end, or a stream rebuilt under it), and that one stays
// unavailable: the control.
func TestAFloorOnAnotherLogIsBadParamsAndARebuiltStreamIsNot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{"a min_position on another domain's log",
			fmt.Errorf("worklet: read: %w: this read floors at CREWLET_PAGES_LOG@1:5",
				statelog.ErrForeignPosition),
			queries.ErrBadParams},
		{"a node whose stream was rebuilt under it",
			&statelog.Refused{Code: statelog.RefuseWrongStream, Level: statelog.ReadStale},
			queries.ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := queries.NewRegistry()
			queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: &stubWork{err: tc.err}})
			_, err := r.Answer(asGrants(t, "", iam.GrantWorklet), "work_items",
				map[string]any{})
			if !errors.Is(err, tc.want) {
				t.Fatalf("answered %v, want %v", err, tc.want)
			}
			if errors.Is(tc.want, queries.ErrBadParams) && errors.Is(err, queries.ErrUnavailable) {
				t.Errorf("answered %v, which is also unavailable — a request "+
					"every node refuses is not this node's to come back to", err)
			}
			if detail := queries.RefusalDetail(err); errors.Is(tc.want, queries.ErrBadParams) &&
				(strings.Contains(detail, "worklet:") || strings.Contains(detail, "statelog")) {
				t.Errorf("the refusal is told %q, a package's words", detail)
			}
		})
	}
}

// A FEED'S REQUEST MISTAKE IS BAD PARAMS, AND A FEED'S FAULT IS NOT.
//
// `work_activity` and `work_inbox` read two positions off the wire — a cursor
// and a `since` — and the reader refuses one it cannot use, before any row, as
// [worklet.ErrBadQuery]: not a position, or a position from another log. That
// is the caller's, so it is bad params. `work_activity` used to answer EVERY
// failure that was not the state log's as bad params, so a store this node
// could not read was told to the caller as their mistake; `work_inbox` answered
// none, so a malformed cursor was a fault. The sentinel decides now, and a
// store's own error stays a fault — the control.
func TestAFeedsRequestMistakeIsBadParamsAndItsFaultIsNot(t *testing.T) {
	t.Parallel()
	mistake := fmt.Errorf("%w: cursor: statelog: a position on another log",
		worklet.ErrBadQuery)
	fault := errors.New("open /var/lib/crewlet/replicated.db: disk I/O error")
	for _, what := range []struct {
		name string
		args map[string]any
	}{
		{"work_activity", map[string]any{"container": "workspace"}},
		{"work_inbox", map[string]any{"handle": "ana"}},
	} {
		t.Run(what.name, func(t *testing.T) {
			t.Parallel()
			_, err := askAsOperator(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: &stubWork{err: mistake}},
				what.name, what.args)
			if !errors.Is(err, queries.ErrBadParams) {
				t.Errorf("a refused request answered %v, want %v", err, queries.ErrBadParams)
			}
			if detail := queries.RefusalDetail(err); strings.Contains(detail, "worklet:") ||
				strings.Contains(detail, "statelog") {
				t.Errorf("a refused request is told %q, a package's words", detail)
			}
			_, err = askAsOperator(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: &stubWork{err: fault}},
				what.name, what.args)
			if err == nil || errors.Is(err, queries.ErrBadParams) ||
				errors.Is(err, queries.ErrUnavailable) {
				t.Errorf("a store fault answered %v, want a plain failure — it "+
					"is this node's, not the caller's and not a refusal", err)
			}
		})
	}
}

// AND A REFUSAL WAITING CANNOT CLEAR IS UNAVAILABLE TOO — WITH NO HINT.
//
// A node holding a record it cannot decode will not catch up however long the
// caller waits, and a log at its ceiling or a barrier its broker refused will
// not either. None of them is a fault: they were one, a 500 `query_failed`
// whose remedy went only to the log, and a linearizable read on a full log
// became one the moment its barrier stopped reading as a missed quorum. So
// every state-log refusal is [queries.ErrUnavailable], and what keeps a
// client out of a loop is the hint, which is the state log's own rule and
// ZERO for these — a surface answers it with no Retry-After. A behind node
// is the control: it keeps its derived hint.
func TestARefusalWaitingCannotClearIsUnavailableWithNoHint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		code statelog.ReadRefusal
		want time.Duration
	}{
		{"a record this node cannot decode", statelog.RefuseDeferred, 0},
		{"a log at its byte ceiling", statelog.RefuseLogFull, 0},
		{"a barrier the broker refused", statelog.RefuseBrokerRefused, 0},
		{"a node that is behind, the control", statelog.RefuseBehind, 12 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refused := &statelog.Refused{Code: tc.code, Level: statelog.ReadLinearizable,
				Detail: "what the refusal is about"}
			if tc.code.Retryable() {
				refused.RetryAfter = 12 * time.Second
			}
			r := queries.NewRegistry()
			queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: &stubWork{err: refused}})

			_, err := r.Answer(asGrants(t, "", iam.GrantWorklet), "work_items",
				map[string]any{})
			if !errors.Is(err, queries.ErrUnavailable) {
				t.Fatalf("a read refused %s answered %v, want %v — it is this "+
					"node's refusal, not a fault", tc.code, err, queries.ErrUnavailable)
			}
			if got := statelog.RetryAfter(err, 5*time.Second); got != tc.want {
				t.Errorf("a read refused %s carries a hint of %s, want %s",
					tc.code, got, tc.want)
			}
		})
	}
}

// A REFUSAL ABOUT THE REQUEST STAYS ONE, even when what it wraps is a refusal
// the registry would otherwise answer as unavailable. The caller has to change
// the request; "come back" would send the identical one round a loop.
func TestARefusalAboutTheRequestIsNeverReclassifiedAsUnavailable(t *testing.T) {
	t.Parallel()
	behind := &statelog.Refused{Code: statelog.RefuseBehind, Level: statelog.ReadSession,
		RetryAfter: time.Second}
	work := &stubWork{err: fmt.Errorf("%w: %w", worklet.ErrTooBroad, behind)}
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: work})

	_, err := r.Answer(asGrants(t, "", iam.GrantWorklet), "work_items", map[string]any{})
	if !errors.Is(err, queries.ErrBadParams) {
		t.Fatalf("err = %v, want ErrBadParams", err)
	}
	if errors.Is(err, queries.ErrUnavailable) {
		t.Errorf("a refusal about the request was also reported as %v", queries.ErrUnavailable)
	}
}

// A CURSOR THE TRACKER CANNOT RESUME IS A BAD REQUEST, on the work list and on
// a thread alike: answered as a fault, a reader pressing "Load more" after
// somebody added a seat met a 500 on every press, and the dashboard could not
// tell it to start again from the first page.
//
// Mutation: drop ErrBadCursor from either answer's refusal arm and its case
// goes red.
func TestACursorTheTrackerRefusesIsBadParams(t *testing.T) {
	t.Parallel()
	refused := fmt.Errorf("%w: it was minted for another order", worklet.ErrBadCursor)
	for what, params := range map[string]map[string]any{
		"work_items":    {"container": "project:ENG", "cursor": "stale"},
		"work_comments": {"item": "ENG-1", "cursor": "stale"},
	} {
		r := queries.NewRegistry()
		queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: &stubWork{err: refused}})
		_, err := r.Answer(asGrants(t, "", iam.GrantWorklet), what, params)
		if !errors.Is(err, queries.ErrBadParams) || !errors.Is(err, worklet.ErrBadCursor) {
			t.Errorf("%s answered a refused cursor with %v, want ErrBadParams", what, err)
		}
		if detail := queries.RefusalDetail(err); strings.Contains(detail, "worklet:") {
			t.Errorf("%s told the reader %q, the domain's Go error", what, detail)
		}
	}
}

// A READ NO COPY COULD ANSWER IS "COME BACK", NEVER "ASK SOMETHING ELSE".
//
// A copy out of service, a restarting peer or no live data node reaches this
// surface as the router's refusal; reading that as a refusal of the request
// tells a caller to change a sound question with a 400. AND SO IS EVERY OTHER
// CONDITION OF THIS NODE (builtin.Condition): a queue not live, a store closed
// while it adopts a snapshot, a read that ran out of time. No shorter list here.
//
// Mutation: put the old three-sentinel list back in unavailableHere and the
// queue, store and deadline cases go red; drop the ErrUnserved arm from
// builtin.Condition and the router's do.
func TestAReadNoCopyCouldAnswerIsUnavailable(t *testing.T) {
	t.Parallel()
	unserved := &estate.ErrUnserved{Detail: "data-a: no answer"}
	notLive := fmt.Errorf("estate: tracker.expanded_query: %w", queue.ErrNotLive)
	closed := fmt.Errorf("worklet: read the board: %w", store.ErrNoEstate)
	for _, tc := range []struct {
		name   string
		what   string
		params map[string]any
		work   *stubWork
	}{
		{"the board", "work_items", map[string]any{}, &stubWork{err: unserved}},
		{"a view's expansion", "work_items", map[string]any{},
			&stubWork{expandErr: fmt.Errorf("estate: tracker.expanded_query: %w", unserved)}},
		{"the activity", "work_activity", map[string]any{"container": "workspace"},
			&stubWork{err: unserved}},
		{"a view's expansion this node could not send", "work_items", map[string]any{},
			&stubWork{expandErr: notLive}},
		{"a view's expansion that ran out of time", "work_items", map[string]any{},
			&stubWork{expandErr: fmt.Errorf("estate: tracker.expanded_query: %w",
				context.DeadlineExceeded)}},
		{"the board on a store held closed", "work_items", map[string]any{},
			&stubWork{err: closed}},
		{"the board on a node that serves no company yet", "work_items", map[string]any{},
			&stubWork{expandErr: fmt.Errorf("%w: no company", queries.ErrUnavailable)}},
	} {
		_, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: tc.work}, tc.what, tc.params)
		if !errors.Is(err, queries.ErrUnavailable) || errors.Is(err, queries.ErrBadParams) {
			t.Errorf("%s: a read no copy could answer = %v, want %v and never %v", tc.name,
				err, queries.ErrUnavailable, queries.ErrBadParams)
		}
	}
}

// A BOARD WHOSE SERVICE IS OFF IS NO MISTAKE OF THE REQUEST, though its source says so while
// the parameters are read. Mutation: let the expansion's refusal arm take it.
func TestTheBoardOfAServiceThatIsOffIsNotABadParameter(t *testing.T) {
	t.Parallel()
	_, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Work: &stubWork{expandErr: &queries.Off{Detail: "Worklet is off"}}}, "work_items", map[string]any{})
	if !errors.Is(err, queries.ErrUnknown) || errors.Is(err, queries.ErrBadParams) {
		t.Errorf("a board whose service is off = %v, want %v and never %v", err, queries.ErrUnknown,
			queries.ErrBadParams)
	}
}

// A VIEW STRIP'S CONTAINER IS THE QUERY GRAMMAR'S OWN SPELLING.
//
// A screen reaches the strip and then the tasks in it; two spellings of one
// container would make the tab it lands on belong to a different project from
// the rows beneath it.
func TestAViewStripTakesTheContainerTheBoardTakes(t *testing.T) {
	for _, tc := range []struct {
		raw      string
		kind, id string
	}{
		{"workspace", worklet.ContainerWorkspace, ""},
		{"project:eng", worklet.ContainerProject, "ENG"},
		{"project:ENG", worklet.ContainerProject, "ENG"},
		{"unit:engineering", worklet.ContainerUnit, "engineering"},
		{"person:ana", worklet.ContainerPerson, "ana"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			w := &stubWork{}
			// AS ANA, because the strip is personalised by the
			// CALLER's own seat now: a `viewer=` parameter was a
			// free choice of whose pins to read.
			if _, err := askAsSeat(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "ana",
				"work_views", map[string]any{"container": tc.raw}); err != nil {
				t.Fatalf("work_views: %v", err)
			}
			if w.views.Container.Kind != tc.kind || w.views.Container.ID != tc.id {
				t.Fatalf("%q reached the reader as %s %q, want %s %q", tc.raw,
					w.views.Container.Kind, w.views.Container.ID, tc.kind, tc.id)
			}
			if w.views.Viewer != "ana" {
				t.Fatalf("the viewer reached the reader as %q", w.views.Viewer)
			}
		})
	}

	// AND A CONTAINER THE TRACKER COULD NOT HOLD IS A BAD PARAMETER, not
	// an empty strip: a screen rendering nothing cannot tell a container
	// with no views from one that does not exist.
	for _, raw := range []string{"", "team:eng", "project:", "ENG"} {
		w := &stubWork{}
		_, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_views",
			map[string]any{"container": raw})
		if !errors.Is(err, queries.ErrBadParams) {
			t.Errorf("container=%q answered %v, want a bad-parameter refusal", raw, err)
		}
	}
}

// THE PROJECTS LISTING'S TWO CLOSED SETS REACH THE READER AS THEMSELVES.
//
// `archived=` SELECTS a set and `sort=` orders the WHOLE of it before the
// engine's own cap takes a page. Both were the screen's own work once — the
// route sent a widening boolean and the directory narrowed and re-sorted what
// came back — so past the cap the Archived segment reported a company with
// dozens of retired projects as having none, and `sort=-open` ranked the most
// open work among the projects whose keys sort first.
func TestTheProjectsListingCarriesItsArchivalSetAndOrdering(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		archived   string
		sort       string
		wantSet    worklet.ArchivedMode
		wantSort   worklet.ProjectSort
		descending bool
	}{
		{"", "", worklet.ArchivedExclude, "", false},
		{"false", "key", worklet.ArchivedExclude, worklet.ProjectSortKey, false},
		{"only", "-active", worklet.ArchivedOnly, worklet.ProjectSortActive, true},
		{"true", "last_change", worklet.ArchivedInclude, worklet.ProjectSortLastChange, false},
	} {
		w := &stubWork{}
		args := map[string]any{}
		if tc.archived != "" {
			args["archived"] = tc.archived
		}
		if tc.sort != "" {
			args["sort"] = tc.sort
		}
		if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_projects",
			args); err != nil {
			t.Fatalf("work_projects%+v: %v", args, err)
		}
		if w.projectQuery.Archived != tc.wantSet {
			t.Errorf("archived=%q reached the reader as %q, want %q",
				tc.archived, w.projectQuery.Archived, tc.wantSet)
		}
		if w.projectQuery.Sort != tc.wantSort ||
			w.projectQuery.Descending != tc.descending {
			t.Errorf("sort=%q reached the reader as %q/%v, want %q/%v",
				tc.sort, w.projectQuery.Sort, w.projectQuery.Descending,
				tc.wantSort, tc.descending)
		}
	}

	// AND A VALUE THAT IS NEITHER SET'S IS A 400 NAMING THE PARAMETER, not
	// a silent fall back: a screen handed the default for a filter it
	// asked for draws a set nobody chose, and the reader has no way to
	// tell. `bad_params` is also the one code the dashboard renders as the
	// SCREEN's fault, so retrying is not offered.
	for _, tc := range []struct{ key, value, want string }{
		{"archived", "yes", "archived"},
		// `active` READS LIKE A VALUE and is not one — the live set is
		// `false`. Accepting it as the default would be exactly the
		// silent narrowing this refusal exists to stop.
		{"archived", "active", "archived"},
		{"sort", "lead", "sort"},
		{"sort", "-progress", "sort"},
	} {
		w := &stubWork{}
		_, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_projects",
			map[string]any{tc.key: tc.value})
		if !errors.Is(err, queries.ErrBadParams) {
			t.Errorf("%s=%s answered %v, want a bad-parameter refusal",
				tc.key, tc.value, err)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) ||
			!strings.Contains(err.Error(), tc.value) {
			t.Errorf("%s=%s is refused with %q, want the parameter and the "+
				"value named", tc.key, tc.value, err)
		}
		// AND THE READ IS NEVER MADE. A refusal that had already asked
		// the store would be a 400 over an answer somebody paid for.
		if w.projectQuery.Level != "" {
			t.Errorf("%s=%s reached the reader as %+v, want no read at all",
				tc.key, tc.value, w.projectQuery)
		}
	}
}

// A PROJECT THAT IS THERE IS NEVER ANSWERED AS MISSING. A `for_type` the
// company does not file was refused wrapped in worklet.ErrNoProject, so the
// route answered 404 about a project that exists — a dead link to a person,
// for an argument they could fix. The key that names nothing is still 404.
func TestAProjectDetailClassesWhatIsMissing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{"no project", fmt.Errorf("worklet: no project \"ENGG\": %w", worklet.ErrNoProject),
			queries.ErrNotFound},
		{"no type", fmt.Errorf("worklet: no type \"epic\": %w", worklet.ErrNoType),
			queries.ErrBadParams},
	} {
		_, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: &stubWork{err: tc.err}},
			"work_project", map[string]any{"key": "ENG", "for_type": "epic"})
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: answered %v, want %v", tc.name, err, tc.want)
		}
		if errors.Is(tc.want, queries.ErrBadParams) && errors.Is(err, queries.ErrNotFound) {
			t.Errorf("%s: an unknown type is also classed not-found", tc.name)
		}
		if detail := queries.RefusalDetail(err); errors.Is(tc.want, queries.ErrBadParams) &&
			strings.Contains(detail, "worklet:") {
			t.Errorf("%s: told %q, a package's words", tc.name, detail)
		}
	}
}

// A STRIP IS PERSONALISED BY THE CALLER AND BY NOBODY ELSE.
//
// There is no `viewer=` to select WHOSE pins and personal views order the
// strip (a caller could page through every seat's pins by handle): the strip
// is ordered by the caller's own record.
//
// A CALLER WITH NO SEAT GETS THEIR OWN STRIP TOO, under the name their record
// is kept under, the login `set_pins` and `save_work_view` write with. And a
// strip is about a CONTAINER, so a caller the engine can name nothing for
// still gets the shared one, never a refusal.
func TestAStripIsPersonalisedByTheCallerAlone(t *testing.T) {
	t.Parallel()

	// THE CALLER'S OWN, never a handle in the bag.
	w := &stubWork{}
	if _, err := askAsSeat(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "ada-okonkwo",
		"work_views", map[string]any{"container": "workspace"}); err != nil {

		t.Fatalf("work_views: %v", err)
	}
	if w.views.Viewer != "ada-okonkwo" {
		t.Errorf("the strip was personalised by %q, want the caller's own seat",
			w.views.Viewer)
	}

	// AND A HANDLE IN THE BAG IS IGNORED rather than honoured: the
	// parameter does not exist, so there is no way to ask for somebody
	// else's pins at all.
	w = &stubWork{}
	if _, err := askAsSeat(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "ada-okonkwo",
		"work_views", map[string]any{
			"container": "workspace", "viewer": "somebody.else",
		}); err != nil {

		t.Fatalf("work_views: %v", err)
	}
	if w.views.Viewer != "ada-okonkwo" {
		t.Errorf("a `viewer` in the bag reached the reader as %q", w.views.Viewer)
	}

	// AND AN UNBOUND CALLER'S STRIP IS THEIRS, under their login.
	w = &stubWork{}
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w})
	if _, err := r.Answer(everyGrant(t), "work_views",
		map[string]any{"container": "workspace"}); err != nil {

		t.Fatalf("the strip, asked by an unbound caller: %v", err)
	}
	if w.views.Viewer != "token:test" {
		t.Errorf("an unbound token's strip was personalised by %q, want its "+
			"login — the name its own pins are written under", w.views.Viewer)
	}
}

// PINNED COUNTS ARE ASKED FOR, AND ONLY FOR A RECORD.
//
// `counts=true` reaches the reader with the company's own clock, because a
// pinned view's relative dates are cut on it exactly as the board it opens
// cuts them. The counts are of the CALLER's own pins — their record, never a
// name they typed — so for a caller the engine can name no record for it is
// refused by name: answering it with none would read as nothing pinned.
func TestPinnedCountsReachTheReaderOnlyForARecord(t *testing.T) {
	t.Parallel()
	w := &stubWork{}
	if _, err := askAsSeat(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "ada-okonkwo", "work_views",
		map[string]any{"container": "workspace", "counts": "true"}); err != nil {
		t.Fatalf("counts for the caller: %v", err)
	}
	if !w.views.Counts || w.views.Viewer != "ada-okonkwo" || w.views.Now.IsZero() ||
		w.views.Zone == nil {
		t.Errorf("the reader was asked %+v — want the caller's pins counted, with "+
			"an instant and the company's clock", w.views)
	}

	w = &stubWork{}
	nobody := iam.Principal{ID: uuid.New(), Kind: iam.KindPerson,
		Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantWorklet}}
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w})
	if _, err := r.Answer(iam.WithPrincipal(t.Context(), nobody), "work_views",
		map[string]any{"container": "workspace", "counts": "true"}); !errors.Is(
		err, queries.ErrBadParams) {
		t.Errorf("counts for a caller with no record answered %v, want a "+
			"bad-params refusal", err)
	}
	if w.views.Counts {
		t.Error("the refused counts reached the reader")
	}

	w = &stubWork{}
	if _, err := askAsSeat(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "ada-okonkwo", "work_views",
		map[string]any{"container": "workspace"}); err != nil {
		t.Fatalf("a strip without counts: %v", err)
	}
	if w.views.Counts {
		t.Error("a strip that did not ask for counts was counted — every " +
			"poll would pay a query per pin")
	}
}

// A GROUPED ANSWER REACHES THE CALLER.
//
// The payload was built by hand from `items` alone, and a grouped answer has
// NO flat rows by construction — so a populated board arrived as `items: []`
// and a screen rendered a company with no work.
func TestAGroupedAnswerReachesTheCaller(t *testing.T) {
	w := &stubWork{answer: worklet.Answer{
		Groups: []worklet.Group{{
			Key: "todo", Count: 12,
			Rows: []worklet.TaskRow{{ID: "t-1", Key: "ENG-1"}},
		}},
		GroupsDropped: 3, GroupsOverlap: true,
		Totals:   []worklet.Total{{Key: "points:sum", Column: "points", Op: "sum"}},
		Complete: true,
	}}
	got, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_items",
		map[string]any{"container": "project:eng", "group_by": "status"})
	if err != nil {
		t.Fatalf("work_items: %v", err)
	}
	payload, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("the answer is %T", got)
	}
	for _, key := range []string{"groups", "groups_dropped", "groups_overlap",
		"totals"} {
		if _, held := payload[key]; !held {
			t.Errorf("the payload carries no %q, so a board built from it "+
				"renders a company with no work", key)
		}
	}
}

// A CALLER THAT ASKED WHERE A TASK SITS IS ANSWERED, NULL INCLUDED.
//
// `around=` is a task page asking "3 of what": a task that has moved off the
// board answers `null`, and the key has to be ON the payload for a page to
// tell that from a server that never understood the question — while a caller
// that did not ask gets no key at all, so every other board's payload is
// unchanged.
func TestAroundReachesTheCallerAndIsNullWhenAbsent(t *testing.T) {
	position := 3
	next := "ENG-4"
	for _, tc := range []struct {
		name   string
		params map[string]any
		answer worklet.Answer
		held   bool
		want   any
	}{
		{"placed", map[string]any{"container": "project:eng", "around": "ENG-3"},
			worklet.Answer{Complete: true, Around: &worklet.Around{
				Position: &position, Next: &next, TotalHint: 18}}, true, nil},
		{"absent", map[string]any{"container": "project:eng", "around": "ENG-9"},
			worklet.Answer{Complete: true}, true, (*worklet.Around)(nil)},
		{"not asked", map[string]any{"container": "project:eng"},
			worklet.Answer{Complete: true}, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: &stubWork{
				answer: tc.answer}}, "work_items", tc.params)
			if err != nil {
				t.Fatalf("work_items: %v", err)
			}
			payload, _ := got.(map[string]any)
			value, held := payload["around"]
			if held != tc.held {
				t.Fatalf("the payload carries around=%v (held %v), want held %v",
					value, held, tc.held)
			}
			switch {
			case !held:
			case tc.answer.Around != nil:
				if value != tc.answer.Around {
					t.Errorf("around is %v, want the reader's own answer", value)
				}
			default:
				if value != tc.want {
					t.Errorf("around is %#v, want a typed null", value)
				}
			}
		})
	}
}

// sessionQuestion is one question this surface serves at a caller's floor:
// the domains whose logs it reads — one, or each of the several an answer
// composed from more than one log reads, each at its own floor — the
// arguments it needs to answer at all, and where the stubs record the level it
// was asked at and the staleness bound each of its readers was handed.
type sessionQuestion struct {
	what    string
	domains []string
	args    map[string]any
	level   func(stubs) statelog.ReadLevel
	// bounds are the staleness bounds the readers this question reads were
	// handed, as the stubs recorded them: ONE PER READER, in the order of
	// domains, so an answer composed of halves names each half's, and a half
	// that dropped the caller's bound is seen as the half it is.
	bounds func(stubs) []bound
	// ready prepares stubs a question needs to answer rather than refuse
	// (a revision has to be held to be read); nil for none.
	ready func(stubs)
}

// bound is a staleness bound as one reader was handed it, in both of its
// units.
type bound struct {
	maxLag    time.Duration
	maxLagSeq uint64
}

// stubs are the readers one ask of a [sessionQuestion] is answered from — the
// tracker's, the knowledge base's and Gitlet's — each recording what
// it was asked.
type stubs struct {
	work  *stubWork
	pages *stubPages
	code  *stubCode
	arts  *artifactsEstate
}

// newStubs are stubs nothing has asked yet, readied for q.
func newStubs(q sessionQuestion) stubs {
	s := stubs{work: &stubWork{}, pages: &stubPages{}, code: &stubCode{}, arts: &artifactsEstate{}}
	if q.ready != nil {
		q.ready(s)
	}
	return s
}

// sources are s as a registry is wired with them.
func (s stubs) sources() queries.Sources {
	return queries.Sources{FleetTime: fleettime.New(nil, nil), Work: s.work, Pages: s.pages, Code: s.code, Artifacts: artifactsSeam(s.arts)}
}

// sessionQuestions are EVERY question on this surface that reads a
// freshness — and therefore takes a write's position as its floor. One
// table, walked by [TestEveryNativeQuestionResolvesTheCallersOwnLevel] for
// the level, by [TestTheStalenessBoundsReachEveryQuestionThatCanHoldThem] for
// the bound and by [TestEverySessionQueryTakesAFreshnessFloor] against the
// dashboard's own list, so the three cannot come to describe different sets.
var sessionQuestions = []sessionQuestion{
	{"work_items", []string{"tracker"}, map[string]any{},
		func(s stubs) statelog.ReadLevel { return s.work.query.Level },
		func(s stubs) []bound { return handed(s.work.query.MaxLag, s.work.query.MaxLagSeq) }, nil},
	{"work_item", []string{"tracker"}, map[string]any{"id": "ENG-1"},
		func(s stubs) statelog.ReadLevel { return s.work.taskLevel },
		func(s stubs) []bound { return handedWhole(s.work.taskFresh) }, nil},
	{"work_comments", []string{"tracker"}, map[string]any{"item": "ENG-1"},
		func(s stubs) statelog.ReadLevel { return s.work.taskLevel },
		func(s stubs) []bound { return handedWhole(s.work.taskFresh) }, nil},
	{"work_item_turns", []string{"tracker"}, map[string]any{"id": "ENG-1"},
		func(s stubs) statelog.ReadLevel { return s.work.taskFresh.Level },
		func(s stubs) []bound { return handedWhole(s.work.taskFresh) }, nil},
	{"work_views", []string{"tracker"}, map[string]any{"container": "workspace"},
		func(s stubs) statelog.ReadLevel { return s.work.views.Level },
		func(s stubs) []bound { return handed(s.work.views.MaxLag, s.work.views.MaxLagSeq) }, nil},
	{"work_saved_views", []string{"tracker"}, map[string]any{},
		func(s stubs) statelog.ReadLevel { return s.work.every.Level },
		func(s stubs) []bound { return handed(s.work.every.MaxLag, s.work.every.MaxLagSeq) }, nil},
	{"work_catalogue", []string{"tracker"}, map[string]any{},
		func(s stubs) statelog.ReadLevel { return s.work.catalogueQuery.Level },
		func(s stubs) []bound {
			return handed(s.work.catalogueQuery.MaxLag, s.work.catalogueQuery.MaxLagSeq)
		}, nil},
	{"work_person", []string{"tracker"}, map[string]any{"handle": "ana"},
		func(s stubs) statelog.ReadLevel { return s.work.personQuery.Level },
		func(s stubs) []bound { return handed(s.work.personQuery.MaxLag, s.work.personQuery.MaxLagSeq) }, nil},
	{"work_projects", []string{"tracker"}, map[string]any{},
		func(s stubs) statelog.ReadLevel { return s.work.projectQuery.Level },
		func(s stubs) []bound {
			return handed(s.work.projectQuery.MaxLag, s.work.projectQuery.MaxLagSeq)
		}, nil},
	{"work_project", []string{"tracker"}, map[string]any{"key": "ENG"},
		func(s stubs) statelog.ReadLevel { return s.work.detailQuery.Level },
		func(s stubs) []bound { return handed(s.work.detailQuery.MaxLag, s.work.detailQuery.MaxLagSeq) }, nil},
	{"work_workload", []string{"tracker"}, map[string]any{},
		func(s stubs) statelog.ReadLevel { return s.work.workloadQuery.Level },
		func(s stubs) []bound {
			return handed(s.work.workloadQuery.MaxLag, s.work.workloadQuery.MaxLagSeq)
		}, nil},
	{"work_activity", []string{"tracker"}, map[string]any{"container": "workspace"},
		func(s stubs) statelog.ReadLevel { return s.work.activityQuery.Level },
		func(s stubs) []bound {
			return handed(s.work.activityQuery.MaxLag, s.work.activityQuery.MaxLagSeq)
		}, nil},
	// OPERATOR-ONLY, and it is in this walk precisely because it
	// is: `my_work` is somebody's whole day, and an operator
	// reading it at a level nobody chose is the same defect with a
	// credential in front of it.
	{"work_my_work", []string{"tracker"}, map[string]any{"handle": "ana"},
		func(s stubs) statelog.ReadLevel { return s.work.myWorkQuery.Level },
		func(s stubs) []bound { return handed(s.work.myWorkQuery.MaxLag, s.work.myWorkQuery.MaxLagSeq) }, nil},
	{"work_inbox", []string{"tracker"}, map[string]any{"handle": "ana"},
		func(s stubs) statelog.ReadLevel { return s.work.inboxQuery.Level },
		func(s stubs) []bound { return handed(s.work.inboxQuery.MaxLag, s.work.inboxQuery.MaxLagSeq) }, nil},
	{"work_routing", []string{"tracker"}, map[string]any{"record_id": "r-1"},
		func(s stubs) statelog.ReadLevel { return s.work.routingQuery.Level },
		func(s stubs) []bound {
			return handed(s.work.routingQuery.MaxLag, s.work.routingQuery.MaxLagSeq)
		}, nil},
	{"work_flow", []string{"tracker"}, map[string]any{},
		func(s stubs) statelog.ReadLevel { return s.work.flowQuery.Level },
		func(s stubs) []bound { return handed(s.work.flowQuery.MaxLag, s.work.flowQuery.MaxLagSeq) }, nil},
	// TWO LOGS: the work is the tracker's and the pages the knowledge
	// base's, each half at its own floor
	// ([TestTheCompanyFeedWaitsOnTheFloorOfEachLogItReads]). Asked for a
	// kind of each, so every walk reaches both halves, and each half's
	// bound is its own ([statelog.Freshness.On] hands each a copy of the
	// ask).
	{"company_feed", []string{"tracker", "pages"}, map[string]any{"kinds": "completed,page"},
		func(s stubs) statelog.ReadLevel { return s.work.feedQuery.Level },
		func(s stubs) []bound {
			return append(handed(s.work.feedQuery.MaxLag, s.work.feedQuery.MaxLagSeq),
				handedWhole(s.pages.fresh)...)
		}, nil},
	{"decisions", []string{"tracker"}, map[string]any{"handle": "ana"},
		func(s stubs) statelog.ReadLevel { return s.work.decisionsQuery.Level },
		func(s stubs) []bound {
			return handed(s.work.decisionsQuery.MaxLag, s.work.decisionsQuery.MaxLagSeq)
		}, nil},
	{"answered_decisions", []string{"tracker"}, map[string]any{"handle": "ana"},
		func(s stubs) statelog.ReadLevel { return s.work.answeredQuery.Level },
		func(s stubs) []bound {
			return handed(s.work.answeredQuery.MaxLag, s.work.answeredQuery.MaxLagSeq)
		}, nil},
	{"pages", []string{"pages"}, map[string]any{},
		func(s stubs) statelog.ReadLevel { return s.pages.level },
		func(s stubs) []bound { return handedWhole(s.pages.fresh) }, nil},
	{"page", []string{"pages"}, map[string]any{"id": "p1"},
		func(s stubs) statelog.ReadLevel { return s.pages.level },
		func(s stubs) []bound { return handedWhole(s.pages.fresh) }, nil},
	{"containers", []string{"pages"}, map[string]any{},
		func(s stubs) statelog.ReadLevel { return s.pages.level },
		func(s stubs) []bound { return handedWhole(s.pages.fresh) }, nil},
	{"page_activity", []string{"pages"}, map[string]any{},
		func(s stubs) statelog.ReadLevel { return s.pages.level },
		func(s stubs) []bound { return handedWhole(s.pages.fresh) }, nil},
	{"page_revision", []string{"pages"}, map[string]any{"page": "p1", "version": 2},
		func(s stubs) statelog.ReadLevel { return s.pages.level },
		func(s stubs) []bound { return handedWhole(s.pages.fresh) },
		func(s stubs) { s.pages.revisionHeld = true }},
	// GITLET'S ROWS, each read back at the code log's floor once a
	// write lands there and answers with where (code.go).
	{"code_repos", []string{"code"}, map[string]any{},
		func(s stubs) statelog.ReadLevel { return s.code.last().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.last().Fresh) }, nil},
	{"code_repo", []string{"code"}, map[string]any{"name": "web"},
		func(s stubs) statelog.ReadLevel { return s.code.last().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.last().Fresh) }, nil},
	{"code_pushes", []string{"code"}, map[string]any{"name": "web"},
		func(s stubs) statelog.ReadLevel { return s.code.last().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.last().Fresh) }, nil},
	// AND A CHANGE'S, read back at the code log's floor once a write to it
	// lands there (codechange.go).
	{"code_changes", []string{"code"}, map[string]any{"repo": "web"},
		func(s stubs) statelog.ReadLevel { return s.code.last().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.last().Fresh) }, nil},
	{"code_change", []string{"code"}, map[string]any{"name": "web", "change": "1"},
		func(s stubs) statelog.ReadLevel { return s.code.last().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.last().Fresh) }, nil},
	{"code_change_routing", []string{"code"}, map[string]any{"name": "web", "change": "1"},
		func(s stubs) statelog.ReadLevel { return s.code.last().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.last().Fresh) }, nil},
	{"code_reviews", []string{"code"}, map[string]any{"reviewer": "dev"},
		func(s stubs) statelog.ReadLevel { return s.code.last().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.last().Fresh) }, nil},
	// AND A REPOSITORY'S CONTENT (codegit.go), which a screen reads its own
	// push back through: its refs read at the caller's freshness; a tree, a
	// file, a history, a blame, a diff and a comparison at HEAD — what `ref`
	// defaults to, and what these ask — each ONE resolve of its refs at it,
	// the default branch answered from the repository's row in the same read
	// (gitlet.HeadRef), with no read of the repository ahead of it; and a
	// commit's changes, read first.
	{"code_refs", []string{"code"}, map[string]any{"name": "web"},
		func(s stubs) statelog.ReadLevel { return s.code.last().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.last().Fresh) }, nil},
	{"code_tree", []string{"code"}, map[string]any{"name": "web"},
		func(s stubs) statelog.ReadLevel { return s.code.firstResolve().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.firstResolve().Fresh) }, nil},
	{"code_find", []string{"code"}, map[string]any{"name": "web", "q": "main"},
		func(s stubs) statelog.ReadLevel { return s.code.firstResolve().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.firstResolve().Fresh) }, nil},
	{"code_blob", []string{"code"}, map[string]any{"name": "web", "path": "go.mod"},
		func(s stubs) statelog.ReadLevel { return s.code.firstResolve().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.firstResolve().Fresh) }, nil},
	{"code_log", []string{"code"}, map[string]any{"name": "web"},
		func(s stubs) statelog.ReadLevel { return s.code.firstResolve().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.firstResolve().Fresh) }, nil},
	{"code_blame", []string{"code"}, map[string]any{"name": "web", "path": "go.mod"},
		func(s stubs) statelog.ReadLevel { return s.code.firstResolve().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.firstResolve().Fresh) }, nil},
	{"code_tree_commits", []string{"code"}, map[string]any{"name": "web"},
		func(s stubs) statelog.ReadLevel { return s.code.firstResolve().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.firstResolve().Fresh) }, nil},
	{"code_diff", []string{"code"}, map[string]any{"name": "web", "base": "HEAD", "head": "HEAD"},
		func(s stubs) statelog.ReadLevel { return s.code.firstResolve().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.firstResolve().Fresh) }, nil},
	{"code_tips", []string{"code"}, map[string]any{"name": "web",
		"oids": "4b825dc642cb6eb9a060e54bf8d69288fbee4904", "base": "HEAD"},
		func(s stubs) statelog.ReadLevel { return s.code.firstResolve().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.firstResolve().Fresh) }, nil},
	{"code_tags", []string{"code"}, map[string]any{"name": "web"},
		func(s stubs) statelog.ReadLevel { return s.code.first().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.first().Fresh) }, nil},
	{"code_compare", []string{"code"}, map[string]any{"name": "web", "base": "HEAD", "head": "HEAD"},
		func(s stubs) statelog.ReadLevel { return s.code.firstResolve().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.firstResolve().Fresh) }, nil},
	{"code_commit", []string{"code"}, map[string]any{"name": "web", "sha": "4b825dc642cb6eb9a060e54bf8d69288fbee4904"},
		func(s stubs) statelog.ReadLevel { return s.code.first().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.first().Fresh) }, nil},
	// AND ITS MERGE QUEUES AND ITS CHECKS (codechecks.go): a screen's merge,
	// enqueue or re-run is read back at the code log's floor — the attempt
	// whose log a page reads included, so a re-run's new attempt is never
	// answered "no such attempt" from before it applied.
	{"code_queue", []string{"code"}, map[string]any{"repo": "web"},
		func(s stubs) statelog.ReadLevel { return s.code.last().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.last().Fresh) }, nil},
	{"code_checks", []string{"code"}, map[string]any{"repo": "web", "state": "failed"},
		func(s stubs) statelog.ReadLevel { return s.code.last().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.last().Fresh) }, nil},
	{"code_check", []string{"code"}, map[string]any{"name": "web", "oid": stubOID, "check": "unit",
		"attempt": "1", "target": "refs/heads/main"},
		func(s stubs) statelog.ReadLevel { return s.code.last().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.last().Fresh) }, nil},
	{"code_check_log", []string{"code"}, map[string]any{"name": "web", "oid": stubOID, "check": "unit",
		"attempt": "1", "target": "refs/heads/main"},
		func(s stubs) statelog.ReadLevel { return s.code.last().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.last().Fresh) }, nil},
	{"code_commit_marks", []string{"code"}, map[string]any{"name": "web", "commits": stubOID},
		func(s stubs) statelog.ReadLevel { return s.code.last().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.last().Fresh) }, nil},
	{"code_counts", []string{"code"}, map[string]any{"parts": "changes"},
		func(s stubs) statelog.ReadLevel { return s.code.last().Fresh.Level },
		func(s stubs) []bound { return handedWhole(s.code.last().Fresh) }, nil},
	// THE COMPOSED INBOX: the tracker's notices, Gitlet's and the
	// artifacts', each half at the floor of its own log, so a "mark all
	// read" that wrote a record on each is read back past every one.
	{"inbox", []string{"tracker", "code", "artifacts"}, map[string]any{"handle": "ana"},
		func(s stubs) statelog.ReadLevel { return s.work.inboxQuery.Level },
		func(s stubs) []bound {
			return slices.Concat(handed(s.work.inboxQuery.MaxLag, s.work.inboxQuery.MaxLagSeq),
				handedWhole(s.code.last().Fresh), handedWhole(s.arts.lastInbox().Fresh))
		}, nil},
}

// handed is the bound of a reader of one log, as its stub recorded the two
// units off the reader's own query.
func handed(maxLag time.Duration, maxLagSeq uint64) []bound {
	return []bound{{maxLag: maxLag, maxLagSeq: maxLagSeq}}
}

// handedWhole is [handed] for a reader handed the ask whole.
func handedWhole(f statelog.Freshness) []bound { return handed(f.MaxLag, f.MaxLagSeq) }

// EVERY QUESTION ON THIS SURFACE RESOLVES THE CALLER'S OWN FRESHNESS, and the
// one that did not was twelve of the thirteen.
//
// A caller asking for a linearizable answer must not be served this node's rows
// under a `read_level` saying they were: a level never downgrades silently,
// and silently ignoring the ask breaks that too.
//
// The case WALKS the questions rather than asserting per reader, because a
// new question would otherwise inherit whatever the last one typed.
func TestEveryNativeQuestionResolvesTheCallersOwnLevel(t *testing.T) {
	t.Parallel()
	for _, tc := range sessionQuestions {
		t.Run(tc.what, func(t *testing.T) {
			t.Parallel()
			ask := askNative
			if personalQuestions[tc.what] {
				ask = askAsOperator
			}
			// asked asks tc with params beside its own arguments, of stubs
			// nothing has asked yet, which it answers with what they
			// recorded.
			asked := func(params map[string]any) (stubs, error) {
				s := newStubs(tc)
				all := map[string]any{}
				for k, v := range params {
					all[k] = v
				}
				for k, v := range tc.args {
					all[k] = v
				}
				_, err := ask(t, s.sources(), tc.what, all)
				return s, err
			}

			// THE DEFAULT FIRST: a caller who says nothing gets this
			// surface's own level, not whatever the reader defaults to.
			s, err := asked(nil)
			if err != nil {
				t.Fatalf("%s: %v", tc.what, err)
			}
			want := statelog.DefaultReadLevel(statelog.SurfaceDashboard)
			if got := tc.level(s); got != want {
				t.Errorf("%s read at %q with no ask, want this surface's "+
					"default %q", tc.what, got, want)
			}

			// AND THE ASK IS HONOURED, which is the half twelve of these
			// questions dropped on the floor.
			if s, err = asked(map[string]any{"read_level": "linearizable"}); err != nil {
				t.Fatalf("%s asking linearizable: %v", tc.what, err)
			}
			if got := tc.level(s); got != statelog.ReadLinearizable {
				t.Errorf("%s asked for linearizable and read at %q — a level "+
					"the answer then reports back as the one asked for is a "+
					"stale answer wearing a stronger name", tc.what, got)
			}

			// AND A BARE `session` IS REFUSED RATHER THAN QUIETLY
			// SERVED: it waits for a position, and none was named.
			if _, err := asked(map[string]any{"read_level": "session"}); !errors.Is(err, queries.ErrBadParams) {
				t.Errorf("%s accepted a bare read_level=session, answering %v",
					tc.what, err)
			}

			// WITH THE POSITION IT IS HONOURED, which is the whole of
			// read-your-writes over this wire: a write answered with
			// where it landed and the caller hands that back.
			if s, err = asked(map[string]any{
				"read_level": "session", "min_position": "CREWLET_TRACKER_LOG@1:4711",
			}); err != nil {
				t.Fatalf("%s asking session with a floor: %v", tc.what, err)
			}
			if got := tc.level(s); got != statelog.ReadSession {
				t.Errorf("%s asked for session with a floor and read at %q",
					tc.what, got)
			}
		})
	}
}

// AND THE STALENESS BOUND REACHES THE READER, in both of its units.
//
// THE POINT READS AND THE PAGE READS TOO: the bound is about this node's LAG,
// and a row is as far behind as a board.
//
// A WALK OVER [sessionQuestions], the one table, not a list of its own (it went
// stale, and a half of `company_feed` ([statelog.Freshness.On]) dropped the
// bound unnoticed). EVERY READER a question reads is held to it, one per log.
//
// Mutation: build the feed's halves as `Freshness{Level: f.Level}` in
// [statelog.Freshness.On] and `company_feed` goes red here, for both halves.
func TestTheStalenessBoundsReachEveryQuestionThatCanHoldThem(t *testing.T) {
	t.Parallel()
	args := map[string]any{"max_lag_seconds": "30", "max_lag_seq": "250"}
	for _, tc := range sessionQuestions {
		t.Run(tc.what, func(t *testing.T) {
			t.Parallel()
			ask := askNative
			if personalQuestions[tc.what] {
				ask = askAsOperator
			}
			all := map[string]any{}
			for k, v := range args {
				all[k] = v
			}
			for k, v := range tc.args {
				all[k] = v
			}
			s := newStubs(tc)
			if _, err := ask(t, s.sources(), tc.what, all); err != nil {
				t.Fatalf("%s: %v", tc.what, err)
			}
			got := tc.bounds(s)
			if want := len(tc.domains); len(got) != want {
				t.Fatalf("%s names the bounds of %d reader(s) and reads %d log(s) — "+
					"name one per reader, or a half goes unchecked", tc.what, len(got), want)
			}
			for i, b := range got {
				reader := fmt.Sprintf("%s's %s reader", tc.what, tc.domains[i])
				if b.maxLag != 30*time.Second {
					t.Errorf("%s carried max_lag_seconds as %s", reader, b.maxLag)
				}
				if b.maxLagSeq != 250 {
					t.Errorf("%s carried max_lag_seq as %d — the record count is "+
						"the reading the broker actually answers", reader, b.maxLagSeq)
				}
			}

			// AND A BOUND AT A LEVEL THAT IS NOT STALE IS REFUSED
			// rather than carried and ignored: it is not a level of its
			// own and it narrows nothing at the other two, so passing
			// it there is a caller who believes they asked for
			// something they did not.
			all["read_level"] = "linearizable"
			if _, err := ask(t, newStubs(tc).sources(), tc.what, all); !errors.Is(err, queries.ErrBadParams) {
				t.Errorf("%s took a staleness bound at linearizable, answering %v",
					tc.what, err)
			}
		})
	}
}

// AND THE FLOOR REACHES EVERY QUESTION, at every level it may be asked at.
//
// `min_position` is what a write's answer carries, handed back: a caller that
// created a task and redraws the board is served nothing from before it. A
// question that parsed the key and dropped it would answer identically (same
// rows, same `read_level`), so the walk is over every question.
//
// AND EVERY FLOOR REACHES IT, not the first: `min_position` repeats once per
// log, and a reader handed only the first would never refuse a floor on
// another log as the request's mistake
// ([TestASingleLogReadRefusesAnotherLogsFloor]).
func TestTheCallersFloorReachesEveryNativeQuestion(t *testing.T) {
	t.Parallel()
	want := statelog.Position{Stream: "CREWLET_TRACKER_LOG", Generation: 1, Seq: 4711}
	other := statelog.Position{Stream: "CREWLET_CODE_LOG", Generation: 1, Seq: 99}
	for _, tc := range []struct {
		what   string
		args   map[string]any
		floors func(*stubWork, *stubPages) []statelog.Position
	}{
		{"work_items", nil, func(w *stubWork, _ *stubPages) []statelog.Position { return w.query.Floors }},
		{"work_item", map[string]any{"id": "ENG-1"},
			func(w *stubWork, _ *stubPages) []statelog.Position { return w.taskFresh.Floors }},
		{"work_comments", map[string]any{"item": "ENG-1"},
			func(w *stubWork, _ *stubPages) []statelog.Position { return w.taskFresh.Floors }},
		{"work_item_turns", map[string]any{"id": "ENG-1"},
			func(w *stubWork, _ *stubPages) []statelog.Position { return w.taskFresh.Floors }},
		{"work_views", map[string]any{"container": "workspace"},
			func(w *stubWork, _ *stubPages) []statelog.Position { return w.views.Floors }},
		{"work_catalogue", nil, func(w *stubWork, _ *stubPages) []statelog.Position { return w.catalogueQuery.Floors }},
		{"work_person", map[string]any{"handle": "ana"},
			func(w *stubWork, _ *stubPages) []statelog.Position { return w.personQuery.Floors }},
		{"work_projects", nil, func(w *stubWork, _ *stubPages) []statelog.Position { return w.projectQuery.Floors }},
		{"work_project", map[string]any{"key": "ENG"},
			func(w *stubWork, _ *stubPages) []statelog.Position { return w.detailQuery.Floors }},
		{"work_activity", map[string]any{"container": "workspace"},
			func(w *stubWork, _ *stubPages) []statelog.Position { return w.activityQuery.Floors }},
		{"work_my_work", map[string]any{"handle": "ana"},
			func(w *stubWork, _ *stubPages) []statelog.Position { return w.myWorkQuery.Floors }},
		{"work_inbox", map[string]any{"handle": "ana"},
			func(w *stubWork, _ *stubPages) []statelog.Position { return w.inboxQuery.Floors }},
		{"work_routing", map[string]any{"record_id": "r-1"},
			func(w *stubWork, _ *stubPages) []statelog.Position { return w.routingQuery.Floors }},
		{"pages", nil, func(_ *stubWork, p *stubPages) []statelog.Position { return p.fresh.Floors }},
		{"page", map[string]any{"id": "p1"},
			func(_ *stubWork, p *stubPages) []statelog.Position { return p.fresh.Floors }},
		{"containers", nil, func(_ *stubWork, p *stubPages) []statelog.Position { return p.fresh.Floors }},
	} {
		t.Run(tc.what, func(t *testing.T) {
			t.Parallel()
			ask := askNative
			if personalQuestions[tc.what] {
				ask = askAsOperator
			}
			for _, level := range []string{"", "linearizable", "session", "stale", "consistent_prefix"} {
				for _, named := range []struct {
					value any
					want  []statelog.Position
				}{
					{want.String(), []statelog.Position{want}},
					{[]any{want.String(), other.String()}, []statelog.Position{want, other}},
				} {
					work, pages := &stubWork{}, &stubPages{}
					src := queries.Sources{FleetTime: fleettime.New(nil, nil), Work: work, Pages: pages}
					args := map[string]any{"min_position": named.value}
					if level != "" {
						args["read_level"] = level
					}
					for k, v := range tc.args {
						args[k] = v
					}
					if _, err := ask(t, src, tc.what, args); err != nil {
						t.Fatalf("%s at read_level=%q with floors %v: %v", tc.what, level,
							named.value, err)
					}
					if got := tc.floors(work, pages); !slices.Equal(got, named.want) {
						t.Errorf("%s at read_level=%q carried the floors as %v, want %v "+
							"— a floor the reader never sees is one nothing waits for",
							tc.what, level, got, named.want)
					}
				}
			}
			// AND A MALFORMED ONE IS REFUSED AS BAD PARAMETERS, naming
			// the key, rather than silently read as no floor.
			work, pages := &stubWork{}, &stubPages{}
			src := queries.Sources{FleetTime: fleettime.New(nil, nil), Work: work, Pages: pages}
			args := map[string]any{"min_position": "4711"}
			for k, v := range tc.args {
				args[k] = v
			}
			if _, err := ask(t, src, tc.what, args); !errors.Is(err, queries.ErrBadParams) ||
				!strings.Contains(err.Error(), "min_position") {
				t.Errorf("%s took min_position=4711, answering %v", tc.what, err)
			}
		})
	}
}

// THE VIEWER IS THE CALLER, AND NOT A PARAMETER AT ALL.
//
// A typed viewer would be a free choice of whose queue to render, since
// `preset=my_queue`, `preset=priorities` and `f.<slug>=me` resolve against it.
// `viewer` is not in `worklet.QueryKeys`, so `checkKeys` refuses it.
//
// The viewer must reach the EXPANSION as the caller's own seat: dropping the
// parameter without threading it would make `me` and every personal preset
// resolve to nobody, a quieter wrong answer than the refusal.
func TestTheViewerIsTheCallersOwnSeat(t *testing.T) {
	w := &stubWork{}
	if _, err := askAsSeat(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "ada", "work_items",
		map[string]any{"assignee": "ada"}); err != nil {

		t.Fatalf("work_items: %v", err)
	}
	if got := w.query.Assignee; len(got) != 1 || got[0] != "ada" {
		t.Errorf("assignee = %v, want [ada]", got)
	}
	if w.expandViewer.Handle != "ada" {
		t.Errorf("the viewer reached the expansion as %q, want the caller's "+
			"own seat — `me` and every personal preset resolve from it",
			w.expandViewer.Handle)
	}

	// AND A CALLER WHO NAMES ONE IS REFUSED, which is the parameter being
	// gone rather than ignored: a key nothing parses widens an answer
	// silently, so the grammar refuses it.
	if _, err := askAsSeat(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: &stubWork{}}, "ada",
		"work_items", map[string]any{"viewer": "someone.else"}); err == nil {

		t.Error("a caller named a viewer and was answered")
	}
}

// A CHANGE KIND OFF THE WIRE IS CHECKED THE SAME WAY.
//
// It was trusted ([worklet.ChangeKind] over whatever string arrived) on the
// reasoning that an empty feed was survivable. It is the same quiet wrong
// answer: the history screen takes its kind from a URL a person can bookmark,
// so a kind this build does not have drew an empty history that reads exactly
// like a project nothing happened to, where the page activity beside it
// refuses the same mistake by name.
func TestAnUnknownChangeKindIsRefusedRatherThanFilteringToNothing(t *testing.T) {
	t.Parallel()
	w := &stubWork{}
	_, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_activity", map[string]any{
		"container": "workspace", "kinds": "status,promoted",
	})
	if !errors.Is(err, queries.ErrBadParams) || !strings.Contains(err.Error(), "promoted") {
		t.Fatalf("kinds=status,promoted answered %v, want a bad-parameter refusal "+
			"naming the kind", err)
	}
	if w.activityQuery.Kinds != nil {
		t.Errorf("the refused query still reached the reader as %v",
			w.activityQuery.Kinds)
	}

	// THE CONTROL: every kind this build has goes through as itself.
	w = &stubWork{}
	all := make([]string, 0, len(worklet.ChangeKinds))
	for _, kind := range worklet.ChangeKinds {
		all = append(all, string(kind))
	}
	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_activity", map[string]any{
		"container": "workspace", "kinds": strings.Join(all, ","),
	}); err != nil {
		t.Fatalf("every change kind this build has was refused: %v", err)
	}
	if !slices.Equal(w.activityQuery.Kinds, worklet.ChangeKinds) {
		t.Errorf("the kinds reached the reader as %v, want %v",
			w.activityQuery.Kinds, worklet.ChangeKinds)
	}
}

// AN ACTOR KIND OFF THE WIRE IS CHECKED AT THIS SURFACE, and it is the only
// place that can check it.
//
// An unknown kind simply matches nothing, which is a filter that answers
// empty — and the ACTOR kind is the filter the audit screen is made of: an
// empty audit reads as a company nobody has touched, and a filter quietly
// ignored reads as one where everybody is an operator. The reader takes typed
// values and cannot tell a kind the caller invented from one this build was
// compiled without, so the refusal belongs here, at the edge where the string
// still exists.
func TestAnUnknownActorKindIsRefusedRatherThanFilteringToNothing(t *testing.T) {
	w := &stubWork{}
	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_activity", map[string]any{
		"container": "workspace", "actor_kinds": "root",
	}); err == nil {
		t.Fatal("work_activity accepted actor_kinds=root — nothing is written " +
			"under it, so the feed answers empty and the screen reads as a " +
			"company nobody has touched")
	}
	if got := w.activityQuery.ActorKinds; len(got) != 0 {
		t.Errorf("the refused query still reached the reader as %v", got)
	}

	// AND THE KINDS THE ENGINE DOES WRITE UNDER ALL ARRIVE, in the order
	// they were named — a gate that refused everything would pass the case
	// above and take the screen with it.
	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "work_activity", map[string]any{
		"container": "workspace", "actor_kinds": "operator, human",
	}); err != nil {
		t.Fatalf("work_activity naming two real actor kinds: %v", err)
	}
	want := []worklet.AuthorKind{worklet.AuthorOperator, worklet.AuthorHuman}
	if got := w.activityQuery.ActorKinds; !slices.Equal(got, want) {
		t.Errorf("the reader was asked for %v, want %v", got, want)
	}
}

// EVERY SAVED VIEW, ACROSS THE CONTAINERS, takes the strip's rules: whose
// views and pins is the CALLER's own record, never a name they type, and a
// count needs a record to hold pins — so it reaches the reader with the
// company's clock for a caller with one and is refused by name for a caller
// the engine can name no record for.
func TestEverySavedViewIsTheCallersAndCountedOnlyForARecord(t *testing.T) {
	t.Parallel()
	w := &stubWork{}
	if _, err := askAsSeat(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "ada-okonkwo",
		"work_saved_views", map[string]any{"counts": "true"}); err != nil {
		t.Fatalf("every view, counted, for the caller: %v", err)
	}
	if w.every.Viewer != "ada-okonkwo" || !w.every.Counts || w.every.Now.IsZero() ||
		w.every.Zone == nil {
		t.Errorf("the reader was asked %+v — want the caller's own record, counts "+
			"on, an instant and the company's clock", w.every)
	}

	// `viewer=` IS NOT A PARAMETER: whose views is never a typed name.
	w = &stubWork{}
	if _, err := askAsSeat(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w}, "ada-okonkwo",
		"work_saved_views", map[string]any{"viewer": "somebody-else"}); err != nil {
		t.Fatalf("every view with a stray viewer=: %v", err)
	}
	if w.every.Viewer != "ada-okonkwo" {
		t.Errorf("a typed viewer= chose whose views to read: %q", w.every.Viewer)
	}

	w = &stubWork{}
	nobody := iam.Principal{ID: uuid.New(), Kind: iam.KindPerson,
		Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantWorklet}}
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: w})
	if _, err := r.Answer(iam.WithPrincipal(t.Context(), nobody), "work_saved_views",
		map[string]any{"counts": "true"}); !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("counts for a caller with no record answered %v, want a "+
			"bad-params refusal", err)
	}
	if w.every.Counts {
		t.Error("the refused counts reached the reader")
	}
}

// AN ASKED PERSON READS THE ITEM WITHOUT THE TRACKER, and nobody else does
// (ADR-0033, `get_work_item`'s asked arm). A person kept off the tracker may
// read the one item an OPEN ask names them on; only the item says whether one
// does, so it is read, the ask resolved through the answer's own thread read,
// and the item decided again. A tracker holder never asks the thread.
//
// A MISSING ITEM IS THE SAME REFUSAL as one they were not asked on (no oracle
// for keys); an unreadable thread is unavailable, never "you were not asked".
//
// Mutation: answer the detail on the first ErrUnresolved without the probe, and
// bo reads ana's item; return ErrNotFound for a missing item before deciding,
// and the two refusals differ.
func TestAnAskedPersonReadsTheItemWithoutWorklet(t *testing.T) {
	t.Parallel()
	item := worklet.TaskDetail{Task: worklet.Task{ID: "task-1", Key: "ENG-1", Project: "ENG"}}
	ask := func(work *stubWork, ctx context.Context) (any, error) {
		t.Helper()
		r := queries.NewRegistry()
		queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: work, Chart: flatChart{}})
		return r.Answer(ctx, "work_item", map[string]any{"id": "ENG-1"})
	}
	refusalOf := func(err error) queries.Refusal {
		t.Helper()
		var refusal *queries.Refusal
		if !errors.As(err, &refusal) {
			t.Fatalf("answered %v, want a refusal", err)
		}
		return *refusal
	}

	// A TRACKER HOLDER, decided before the item is read.
	holder := &stubWork{detail: item, asks: map[string]string{}}
	if _, err := ask(holder, asSeat(t, "bo", iam.GrantWorklet)); err != nil {
		t.Fatalf("a tracker holder was refused: %v", err)
	}
	if len(holder.threadAsked) != 0 {
		t.Errorf("a tracker holder's read asked the thread %v", holder.threadAsked)
	}

	// THE PERSON THE OPEN ASK NAMES, holding nothing.
	asked := &stubWork{detail: item, asks: map[string]string{"ana": "c-7"}}
	got, err := ask(asked, asSeat(t, "ana"))
	if err != nil {
		t.Fatalf("the person asked was refused the item: %v", err)
	}
	if detail, _ := got.(worklet.TaskDetail); detail.Task.Key != "ENG-1" {
		t.Errorf("the person asked was answered %v, want the item", got)
	}
	if len(asked.threadAsked) != 1 || asked.threadAsked[0].Task != "task-1" ||
		asked.threadAsked[0].Author != "ana" {
		t.Errorf("the thread was asked %v, want task-1 by ana", asked.threadAsked)
	}

	// SOMEBODY ELSE, holding nothing, and a missing item: one refusal.
	notAsked := refusalOf(func() error {
		_, err := ask(&stubWork{detail: item, asks: map[string]string{"ana": "c-7"}},
			asSeat(t, "bo"))
		return err
	}())
	missing := refusalOf(func() error {
		_, err := ask(&stubWork{err: worklet.ErrNoTask}, asSeat(t, "bo"))
		return err
	}())
	if !slices.Equal(notAsked.Grants, []iam.Grant{iam.GrantWorklet}) {
		t.Errorf("a person not asked was refused naming %v, want [worklet]", notAsked.Grants)
	}
	if missing.What != notAsked.What || missing.Reason != notAsked.Reason ||
		!slices.Equal(missing.Grants, notAsked.Grants) {
		t.Errorf("a missing item was refused %+v and an item not asked on %+v — "+
			"the difference says which keys exist", missing, notAsked)
	}
	if _, err := ask(&stubWork{err: worklet.ErrNoTask}, asSeat(t, "bo", iam.GrantWorklet)); !errors.Is(
		err, queries.ErrNotFound) {
		t.Errorf("a missing item asked by a tracker holder = %v, want not found", err)
	}

	// A THREAD THIS NODE CANNOT READ says nothing about who was asked.
	blind := &stubWork{detail: item, threadErr: errors.New("the tracker's applier is behind")}
	if _, err := ask(blind, asSeat(t, "ana")); !errors.Is(err, queries.ErrUnavailable) {
		t.Errorf("an unreadable thread = %v, want unavailable", err)
	}
}
