package engine

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
)

// dayBudget is a turn's meter that holds nothing and keeps the day each charge
// it was told counted in, on the company's zone.
type dayBudget struct {
	zone *time.Location
	mu   sync.Mutex
	days []string
}

func (*dayBudget) Held(context.Context) error { return nil }

func (b *dayBudget) Record(_ context.Context, _ int, at fleettime.Clock) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.days = append(b.days, coord.WindowsAt(at, b.zone)[0].Label)
	return nil
}

func (b *dayBudget) charged() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.days...)
}

// midnightEngine is an engine running Ask Crewlet on the entry "helper", whose
// clock reads either side of midnight by turns (23:59:50, then 00:00:10), its
// fleet time measured within a second, and whose auxiliary ledger publishes to
// pub. Any two readings in a row fall on different days.
func midnightEngine(t *testing.T, pub *capturedEvents) (*Engine, *dayBudget) {
	t.Helper()
	c, err := NewCompany(parseCompany(t, `name: Acme
providers:
  llm:
    helper:
      harness: claude-code
      model: sonnet
      state_dir: `+t.TempDir()+`/helper
assistant:
  model: helper
`))
	if err != nil {
		t.Fatal(err)
	}
	c.Helpers["helper"] = &answeringProvider{in: 30, out: 12}
	eve := time.Date(2026, time.September, 23, 23, 59, 50, 0, time.UTC)
	var reads atomic.Int64
	e := &Engine{fleetTime: newFleetClock(), auxSpend: auxspend.NewLedger(pub, nil),
		clock: func() time.Time {
			if reads.Add(1)%2 == 1 {
				return eve
			}
			return eve.Add(20 * time.Second)
		}}
	e.fleetTime.reading.Store(&clockReading{fleet: &fleetMeasure{within: time.Second}})
	e.epoch.current.Store(c)
	return e, &dayBudget{zone: basisOf(c, nil).zone}
}

// oneDay is the one day the one record holds, failing the case otherwise.
func oneDay(t *testing.T, recs []types.AuxiliarySpend) types.AuxiliarySpend {
	t.Helper()
	if len(recs) != 1 || len(recs[0].SpendDays) != 1 {
		t.Fatalf("the ledger recorded %+v, want one record of one day", recs)
	}
	return recs[0]
}

// A CALL BESIDE AN ASSISTANT TURN'S ROUNDS IS CHARGED AND RECORDED IN ONE DAY:
// a conversation's title returning as midnight passes, the clock read again on
// either side of it, is charged on the turn's meter by the seam, in the day its
// record names.
//
// Mutation: charge it on the caller's own Spend after the record, or cut the
// record's day on a second reading of the clock, and the two days differ.
func TestATitleIsChargedAndRecordedInOneDay(t *testing.T) {
	t.Parallel()
	pub := &capturedEvents{}
	e, budget := midnightEngine(t, pub)
	use := auxspend.Use{Stage: types.AuxStageOperator, Purpose: types.AuxAssistantTitle,
		TurnID: "t-1", Budget: budget}
	provider, _, err := AssistantModels(e).Model(t.Context(), iam.Principal{Seat: "ada"}, use, nil)
	if err != nil {
		t.Fatalf("Model: %v", err)
	}
	if _, err := provider.Complete(t.Context(), llm.Request{}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	e.auxSpend.Flush(t.Context())
	rec := oneDay(t, pub.records(t))
	if days := budget.charged(); len(days) != 1 || days[0] != rec.SpendDays[0].Day {
		t.Fatalf("the title was charged in %v and recorded in %s, want one charge in the "+
			"day its record names", days, rec.SpendDays[0].Day)
	}
}

// AN ASSISTANT RUN WHOSE HARNESS REPORTS NO USAGE IS RECORDED IN ITS CHARGE'S
// DAY: its answer's cost is charged through the turn's own host before the
// record is cut, once, and the record names the day that charge counted in,
// never the day the call returned on.
//
// Mutation: leave the charge to the turn's loop after the call returns, and
// the record names the 23rd where the turn's meter counted the 22nd.
func TestAnUnreportedAssistantRunIsRecordedInItsChargesDay(t *testing.T) {
	t.Parallel()
	r := newSeamRig(&answeringProvider{in: 300, out: 30}, nil)
	member, err := seamMember(r.seam, r.provider, dev, intakeUse)
	if err != nil {
		t.Fatalf("recordedMembers: %v", err)
	}
	host := &dayHost{days: []string{"2026-09-22"}}
	if _, err := member.Provider.Complete(t.Context(), llm.Request{Tools: host}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(host.charged) != 1 || host.charged[0] != (llm.Usage{Input: 300, Output: 30}) {
		t.Fatalf("the host was charged %+v, want the answer's cost once", host.charged)
	}
	rec := oneDay(t, r.flushed(t))
	if d := rec.SpendDays[0]; d.Day != "2026-09-22" || d.TotalTokens != 330 || d.Calls != 1 {
		t.Fatalf("the run was recorded as %+v, want its 330 tokens and its call in the "+
			"day its charge counted in", d)
	}
}

// searchingRun is a search-only run that searches through whatever provider it
// is handed, as a harness's does.
type searchingRun struct{ *answeringProvider }

func (r searchingRun) Search(ctx context.Context, _ string,
	through llm.Provider) ([]harness.SearchHit, int, error) {

	if through == nil {
		through = r
	}
	comp, err := through.Complete(ctx, llm.Request{})
	if err != nil {
		return nil, 0, err
	}
	return []harness.SearchHit{{Title: "Rules", URL: "https://example.com/rules"}},
		comp.InputTokens + comp.OutputTokens, nil
}

func (searchingRun) SittingOut() error { return nil }

// A WEB SEARCH IS RECORDED IN THE DAY THE TURN'S METER CHARGED IT: run through
// the seam under the attribution the asking turn put on the request, it is one
// `assistant_search` record whose day is the charge's. A search no turn
// attributed is refused before it runs, since nobody would record its spend.
//
// Mutation: run the search on the bare provider, and its tokens are charged
// nowhere and recorded in no day.
func TestAWebSearchIsRecordedInTheDayItsMeterCharged(t *testing.T) {
	t.Parallel()
	pub := &capturedEvents{}
	e, budget := midnightEngine(t, pub)
	run := searchingRun{&answeringProvider{in: 40, out: 2}}
	e.Company().Searchers = map[string]searchRun{"helper": run}

	if _, err := e.ResearchSearch(t.Context(), "rules"); err == nil || run.calls != 0 {
		t.Fatalf("an unattributed search = %v after %d run(s), want refused before it ran",
			err, run.calls)
	}
	ctx := iam.WithPrincipal(t.Context(), iam.Principal{Seat: "ada"})
	ctx = auxspend.WithUse(ctx, auxspend.Use{Stage: types.AuxStageOperator,
		Purpose: types.AuxAssistantSearch, TurnID: "t-1", Budget: budget})
	got, err := e.ResearchSearch(ctx, "rules")
	if err != nil || got.Tokens != 42 {
		t.Fatalf("ResearchSearch = (%+v, %v), want its 42 tokens", got, err)
	}
	e.auxSpend.Flush(t.Context())
	rec := oneDay(t, pub.records(t))
	if days := budget.charged(); rec.Purpose != types.AuxAssistantSearch || rec.TurnID != "t-1" ||
		rec.TotalTokens != 42 || len(days) != 1 || days[0] != rec.SpendDays[0].Day {
		t.Fatalf("the search was recorded as %+v and charged in %v, want one %s record "+
			"of its 42 tokens in the day its charge counted in", rec, days, types.AuxAssistantSearch)
	}
}
