package queries_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/tokens"
	"github.com/crewlet/crewlet/internal/usage"
)

// spendCompany is a company on Tokyo's clock with a root seat and a seat
// inside a unit — the one whose handle the live rollup used to lose.
const spendCompany = `
name: Acme
timezone: Asia/Tokyo
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
roles:
  - name: Lead
    handle: lead
    llm: zulu
units:
  - name: Engineering
    roles:
      - name: Site Reliability
        handle: sre
        llm: zulu
`

// spendNow is 09:00 on 25 September 2026 in Tokyo — still the 24th in UTC,
// so a window cut on the wrong clock is a day off.
var spendNow = time.Date(2026, time.September, 25, 0, 0, 0, 0, time.UTC)

// spendFixture is a store, the spend company and a registry over both.
type spendFixture struct {
	t       *testing.T
	db      *store.DB
	company *config.Company
	seq     uint64
}

func newSpendFixture(t *testing.T) *spendFixture {
	t.Helper()
	company, err := config.ParseCompany([]byte(spendCompany))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return &spendFixture{t: t, db: openStore(t), company: company}
}

func (f *spendFixture) sources() queries.Sources {
	return queries.Sources{FleetTime: fleettime.New(nil, nil),
		// On the registry's clock: the live window is aged and labelled
		// on the projection's own, and on the wall clock a record stamped
		// beside spendNow left it long ago.
		State:   livestate.New(livestate.WithClock(func() time.Time { return spendNow })),
		Usage:   usage.Reader{Estate: f.db.Replicated()},
		Company: companySource(f.t, f.company),
		Now:     func() time.Time { return spendNow },
	}
}

// agentID is the id every node derives for a handle in this company.
func (f *spendFixture) agentID(handle string) string {
	id, ok := org.DeriveAgentID("Acme", handle)
	if !ok {
		f.t.Fatalf("no id for %s", handle)
	}
	return id.String()
}

// day publishes one node's seat-day through the shipped applier — the rows a
// data node's usage publisher would have replicated to every data node.
func (f *spendFixture) day(node, day, handle string, turns, failed int64, cells ...usage.Tokens) {
	f.t.Helper()
	f.seq++
	r := usage.Record{
		RecordEnvelope: usage.RecordEnvelope{Writer: node, Subject: usage.Subject{
			Kind: usage.KindSeat, Node: node, Day: day, Seat: f.agentID(handle)}},
		Handle: handle, Role: strings.ToUpper(handle),
		Turns:  &usage.Turns{Count: turns, Failed: failed},
		Tokens: cells,
	}
	body, err := r.Encode()
	if err != nil {
		f.t.Fatalf("encode: %v", err)
	}
	env, err := usage.Domain{}.Envelope(body)
	if err != nil {
		f.t.Fatalf("envelope: %v", err)
	}
	rec := statelog.Record{Envelope: env, Payload: body, Position: statelog.Position{
		Stream: usage.Domain{}.Stream().Name, Generation: 1, Seq: f.seq}}
	if err := f.db.Replicated().Tx(f.t.Context(), func(tx *sql.Tx) error {
		_, err := usage.NewApplier().Apply(f.t.Context(), tx, rec, statelog.ApplyOptions{
			MaxVariables: f.db.Replicated().Caps().MaxVariables})
		return err
	}); err != nil {
		f.t.Fatalf("apply %s %s %s: %v", node, day, handle, err)
	}
}

func spent(phase, model string, total int64) usage.Tokens {
	return usage.Tokens{Phase: phase, Model: model, ProviderKey: "zulu",
		Input: total, Total: total, Calls: 1}
}

func rollupOf(t *testing.T, r *queries.Registry, params map[string]any) tokens.Rollup {
	t.Helper()
	got, ok := askRaw(t, r, "tokens", params).(tokens.Rollup)
	if !ok {
		t.Fatalf("tokens answered %T, want a rollup", got)
	}
	return got
}

func seriesOf(t *testing.T, r *queries.Registry, params map[string]any) tokens.Series {
	t.Helper()
	got, ok := askRaw(t, r, "token_series", params).(tokens.Series)
	if !ok {
		t.Fatalf("token_series answered %T, want a series", got)
	}
	return got
}

// ONE NODE ANSWERS FOR EVERY DATA NODE. The rows node A's publisher
// replicated are in the estate node B reads, so B's answer carries A's spend —
// which is the whole point of the domain. Read from B's own event log, this
// answer described B alone, under the company's name.
func TestANamedWindowAnswersEveryNodesSpend(t *testing.T) {
	t.Parallel()
	f := newSpendFixture(t)
	f.day("node-a", "2026-09-24", "lead", 2, 1, spent("execute", "sonnet", 100))
	f.day("node-b", "2026-09-24", "lead", 1, 0, spent("review", "haiku", 30))
	f.day("node-a", "2026-09-25", "sre", 1, 0, spent("execute", "cli", 7))

	got := rollupOf(t, registryOver(t, f.sources()), map[string]any{"days": 7})
	if got.Totals.TotalTokens != 137 || got.Totals.Calls != 3 {
		t.Errorf("totals = %+v, want both nodes' days summed", got.Totals)
	}
	seats := map[string]tokens.AgentRow{}
	for _, a := range got.ByAgent {
		seats[a.Handle] = a
	}
	lead := seats["lead"]
	if lead.TotalTokens != 130 || lead.Turns == nil || *lead.Turns != 3 || *lead.Failed != 1 {
		t.Errorf("lead = %+v (turns %v), want both nodes' 130 tokens over 3 turns, 1 failed",
			lead, lead.Turns)
	}
	if got.From != "2026-09-19" || got.To != "2026-09-25" || got.Days != 7 {
		t.Errorf("window = %s..%s (%d days), want the seven company days ending "+
			"Tokyo's today", got.From, got.To, got.Days)
	}
	if got.Since != "2026-09-18T15:00:00Z" {
		t.Errorf("since = %s, want Tokyo's midnight on the 19th", got.Since)
	}
	if got.Horizon == nil || got.Horizon.Days != usage.HorizonDays ||
		got.Horizon.Floor != "2026-03-28" {
		t.Errorf("horizon = %+v, want %d days back to 2026-03-28", got.Horizon, usage.HorizonDays)
	}
	if got.ByTurn != nil {
		t.Errorf("a named window lists turns %+v — a company day holds none", got.ByTurn)
	}
}

// THE PREVIOUS WINDOW REACHES BACK AS FAR AS THE OFFER DOES, and past it is a
// refusal naming `days`. The event log this read kept thirty days, so the
// previous half of a thirty- or ninety-day comparison was silently empty.
func TestThePreviousWindowIsServedAtSevenThirtyAndNinetyDays(t *testing.T) {
	t.Parallel()
	f := newSpendFixture(t)
	today := period.At(period.Day, spendNow, mustZone(t, "Asia/Tokyo"))
	for _, n := range []int{7, 30, 90} {
		// One cell on the first day of each previous window.
		f.day("node-a", today.Shift(-(2*n - 1)).Label, "lead", 1, 0,
			spent("execute", "sonnet", int64(n)))
	}
	r := registryOver(t, f.sources())
	for _, n := range []int{7, 30, 90} {
		got := rollupOf(t, r, map[string]any{"days": n, "previous": true})
		if got.Days != n || got.To != today.Shift(-n).Label {
			t.Errorf("previous of %d = %s..%s (%d days)", n, got.From, got.To, got.Days)
		}
		if got.Totals.TotalTokens < n {
			t.Errorf("previous of %d days counts %d tokens — its first day's %d is "+
				"missing", n, got.Totals.TotalTokens, n)
		}
	}
	for _, params := range []map[string]any{
		{"days": 91},
		{"days": 0},
		{"days": "a week"},
	} {
		_, err := r.Answer(everyGrant(t), "tokens", params)
		if !errors.Is(err, queries.ErrBadParams) || !errors.Is(err, tokens.ErrWindowLength) ||
			!strings.Contains(queries.RefusalDetail(err), "days is") {
			t.Errorf("%v: err = %v, want a refusal naming days", params, err)
		}
	}
}

// A WINDOW THAT STARTS BEFORE THE HORIZON IS REFUSED rather than floored: the
// rows are gone on every data node, and an answer floored to what remains
// would put a heading over fewer days than it names.
func TestAWindowBeforeTheHorizonIsRefused(t *testing.T) {
	t.Parallel()
	f := newSpendFixture(t)
	r := registryOver(t, f.sources())
	_, err := r.Answer(everyGrant(t), "token_series", map[string]any{"since": "2026-03-01", "until": "2026-03-10"})
	if !errors.Is(err, tokens.ErrOutOfRange) || errors.Is(err, tokens.ErrWindowLength) ||
		!strings.Contains(queries.RefusalDetail(err), "starts 2026-03-01") ||
		!strings.Contains(queries.RefusalDetail(err), "Move since") {
		t.Errorf("err = %v, want the horizon refusal naming since", err)
	}
	// And a custom window's previous half past the floor names days.
	_, err = r.Answer(everyGrant(t), "tokens", map[string]any{"since": "2026-03-29", "until": "2026-04-27", "previous": true})
	if !errors.Is(err, tokens.ErrOutOfRange) || !strings.Contains(err.Error(), "fewer days") {
		t.Errorf("err = %v, want the previous window refused", err)
	}
}

// A WINDOW TOO LONG IS REFUSED FOR ITS LENGTH, NOT ITS PLACE — and in words.
//
// 152 days lying wholly inside the history used to be refused as one that
// "reaches past the spend history", on a screen whose hero said the history
// began weeks earlier: the reader was told to move the dates when the fix was
// to narrow them. And the sentence is the one a person reads, so it carries
// neither class's Go text nor a key=value dump of what they typed.
func TestALongWindowInsideTheHistoryIsRefusedForItsLength(t *testing.T) {
	t.Parallel()
	r := registryOver(t, newSpendFixture(t).sources())
	_, err := r.Answer(everyGrant(t), "tokens", map[string]any{"since": "2026-04-26", "until": "2026-09-24"})
	if !errors.Is(err, queries.ErrBadParams) || !errors.Is(err, tokens.ErrWindowLength) {
		t.Fatalf("err = %v, want a window-length refusal", err)
	}
	if errors.Is(err, tokens.ErrOutOfRange) {
		t.Errorf("err = %v is also the horizon's class, and the window is inside it", err)
	}
	const want = "2026-04-26 to 2026-09-24 is 152 days, and a spend window is at most 90. " +
		"Bring since and until closer together"
	if got := queries.RefusalDetail(err); got != want {
		t.Errorf("detail = %q, want %q", got, want)
	}
}

// EVERY WINDOW PARAMETER A SCREEN CAN GET WRONG IS REFUSED NAMING ITSELF.
func TestASpendWindowItCannotReadIsRefusedNamingTheParameter(t *testing.T) {
	t.Parallel()
	r := registryOver(t, newSpendFixture(t).sources())
	for _, tc := range []struct {
		what   string
		params map[string]any
		names  string
	}{
		{"tokens", map[string]any{"days": 7, "since": "2026-09-01", "until": "2026-09-02"}, "not both"},
		{"tokens", map[string]any{"since": "2026-09-01"}, "pair"},
		{"tokens", map[string]any{"since": "2026-09-02", "until": "2026-09-01"}, "since and until"},
		{"tokens", map[string]any{"since": "2026-06-01", "until": "2026-09-01"}, "at most 90"},
		{"tokens", map[string]any{"seat": "Not A Handle"}, "seat="},
		{"token_series", map[string]any{"days": 1, "bucket": "hour"}, "bucket"},
		{"token_series", map[string]any{"days": 1, "group": "turn"}, "group"},
	} {
		_, err := r.Answer(everyGrant(t), tc.what, tc.params)
		if !errors.Is(err, queries.ErrBadParams) || !strings.Contains(err.Error(), tc.names) {
			t.Errorf("%s %v: err = %v, want a refusal mentioning %q", tc.what, tc.params, err, tc.names)
		}
	}
}

// ONE SEAT, BY ITS HANDLE — including a seat no longer in the chart, whose days
// are still in the history under the id every node derives from its handle.
func TestOneSeatCanBeAskedForByHandleEvenAfterItLeft(t *testing.T) {
	t.Parallel()
	f := newSpendFixture(t)
	f.day("node-a", "2026-09-24", "lead", 1, 0, spent("execute", "sonnet", 10))
	f.day("node-a", "2026-09-24", "sre", 1, 0, spent("execute", "sonnet", 20))
	f.day("node-a", "2026-09-24", "gone", 1, 0, spent("execute", "sonnet", 40))
	r := registryOver(t, f.sources())

	got := rollupOf(t, r, map[string]any{"days": 7, "seat": "sre"})
	if got.Totals.TotalTokens != 20 || got.Seat != "sre" || len(got.ByAgent) != 1 {
		t.Errorf("rollup = %+v, want sre's 20 alone", got)
	}
	departed := rollupOf(t, r, map[string]any{"days": 7, "seat": "gone"})
	if departed.Totals.TotalTokens != 40 {
		t.Errorf("a departed seat's spend = %d, want its 40 — the history outlives "+
			"the chart", departed.Totals.TotalTokens)
	}
	series := seriesOf(t, r, map[string]any{"days": 7, "seat": "lead"})
	if series.Totals.TotalTokens != 10 || series.Seat != "lead" {
		t.Errorf("series = %+v, want lead's 10 alone", series.Totals)
	}
}

// ISO WEEKS ON THE COMPANY'S CLOCK, and every phase folded into its band — the
// executor's run in Execute, which is where its launches' spend is filed, and a
// phase this build no longer runs, an older build's stored row, in Auxiliary.
func TestTheSeriesIsCutInCompanyWeeksAndFoldsPhasesIntoThreeBands(t *testing.T) {
	t.Parallel()
	f := newSpendFixture(t)
	f.day("node-a", "2026-09-20", "lead", 1, 0, spent("execute", "sonnet", 5)) // Sunday, W38
	f.day("node-a", "2026-09-21", "lead", 1, 0, spent("execute", "cli", 7))    // Monday, W39
	f.day("node-b", "2026-09-25", "sre", 1, 0, spent("subagent", "haiku", 3))

	got := seriesOf(t, registryOver(t, f.sources()),
		map[string]any{"days": 14, "bucket": "week"})
	var weeks []string
	for _, p := range got.Points {
		weeks = append(weeks, p.Window)
	}
	if !slices.Equal(weeks, []string{"2026-W37", "2026-W38", "2026-W39"}) {
		t.Fatalf("weeks = %v, want the three ISO weeks the 14 days touch", weeks)
	}
	if at := got.Points[2].At; at != "2026-09-20T15:00:00Z" {
		t.Errorf("W39 starts %s, want Tokyo's Monday midnight", at)
	}
	if w := got.Points[2]; w.Groups["execute"].TotalTokens != 7 || w.Groups["auxiliary"].TotalTokens != 3 {
		t.Errorf("W39 = %+v, want the executor's run in execute and the retired phase in auxiliary", w.Groups)
	}
	var bands []string
	for _, b := range got.ByGroup {
		bands = append(bands, b.Group)
	}
	if !slices.Equal(bands, []string{"execute", "review", "auxiliary"}) {
		t.Errorf("bands = %v, want all three phase bands in stacking order, the unspent one at zero", bands)
	}
}

// A UNIT SEAT HAS A HANDLE IN THE ROLLUP. The handle map walked the company's
// ROOT roles only, so every seat inside a unit rolled up with an empty handle
// and its row linked nowhere.
func TestAUnitSeatHasAHandleInTheRollup(t *testing.T) {
	t.Parallel()
	f := newSpendFixture(t)
	sources := f.sources()
	sources.State.Apply(&livestate.Envelope{
		ID: "p1", Type: "agent_phase_completed",
		Timestamp: spendNow.Add(-time.Minute).Format(time.RFC3339Nano),
		Category:  "agent", Payload: map[string]any{
			"agent_id": f.agentID("sre"), "role": "Site Reliability",
			"phase": "execute", "total_tokens": 9,
		},
	})
	got := rollupOf(t, registryOver(t, sources), nil)
	if len(got.ByAgent) != 1 || got.ByAgent[0].Handle != "sre" {
		t.Errorf("by_agent = %+v, want the unit seat under its handle sre", got.ByAgent)
	}
	seats := sources.Seats()
	if seats[f.agentID("sre")].Handle != "sre" || seats[f.agentID("lead")].Handle != "lead" {
		t.Errorf("seats = %v, want every seat in the chart by its agent id", seats)
	}
	if unit := seats[f.agentID("sre")]; unit.UnitName != "Engineering" || unit.UnitKey == "" {
		t.Errorf("sre's unit = %+v, want the unit it sits in directly", unit)
	}
}

// A SEAT IS ASKED FOR BY ITS HANDLE, and answered from the days filed under the
// agent id derived from it (ADR-0013).
func TestASeatIsAskedByItsHandle(t *testing.T) {
	t.Parallel()
	f := newSpendFixture(t)
	f.day("node-a", "2026-09-25", "ceo", 1, 0, spent("execute", "sonnet", 40))
	sources := f.sources()
	roster := &org.Organization{Name: "Acme", Roles: []*org.Role{
		{Name: "Chief", DeclaredHandle: "ceo"},
	}}
	sources.Company = func() (*config.Company, *org.Organization) {
		return &config.Company{Name: "Acme"}, roster
	}
	got := rollupOf(t, registryOver(t, sources), map[string]any{"days": 7, "seat": "ceo"})
	if got.AgentID != f.agentID("ceo") || got.Totals.TotalTokens != 40 {
		t.Errorf("seat=ceo answered agent %q and %d tokens, want ceo's id and its 40",
			got.AgentID, got.Totals.TotalTokens)
	}
	if got.Seat != "ceo" {
		t.Errorf("the rollup names the seat %q, want its handle", got.Seat)
	}
	// A PERSON'S SEAT NARROWS TO THE PERSON'S SPEND, never to every agent
	// seat's: a person takes no turn, but what was spent for them is filed
	// under their human seat's handle — and an empty agent id asks for
	// every seat, so a person's window read through it held the company's.
	people := f.sources()
	cfg, err := config.ParseCompany([]byte(viewerCompany))
	if err != nil {
		t.Fatal(err)
	}
	people.Company = companySource(t, cfg)
	f.person("node-a", "2026-09-25", "ana", usage.Tokens{Phase: "auxiliary",
		Worker: "assistant_title", Model: "haiku", Input: 5, Output: 2, Total: 7, Calls: 1})
	hers := rollupOf(t, registryOver(t, people), map[string]any{"days": 7, "seat": "ana"})
	if hers.Totals.TotalTokens != 7 || len(hers.ByAgent) != 1 || !hers.ByAgent[0].Person ||
		hers.AgentID != "" || hers.Seat != "ana" {
		t.Errorf("seat=ana, a person, answered %+v; want her 7 tokens alone, named by "+
			"her seat and by no agent id", hers)
	}
}

// EVERY SEAT IS BANDED BY ITS OWN UNIT — the one holding it directly, never a
// unit above it, so a team's spend is not counted again for its division — and
// a root seat by none, which the series places in a band of its own.
//
// Mutation: band a seat by its outermost unit, and Dev reads Engineering.
func TestEverySeatIsBandedByItsOwnUnit(t *testing.T) {
	t.Parallel()
	cfg, err := config.ParseCompany([]byte(`
name: Acme
roles:
  - name: Lead
units:
  - name: Engineering
    roles:
      - name: VP
    children:
      - name: Platform
        roles:
          - name: Dev
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	got := map[string]string{}
	for _, seat := range (queries.Sources{FleetTime: fleettime.New(nil, nil), Company: companySource(t, cfg)}).Seats() {
		if seat.UnitName != "" {
			got[seat.Handle] = seat.UnitName
		}
	}
	if want := map[string]string{"vp": "Engineering", "dev": "Platform"}; !maps.Equal(got, want) {
		t.Errorf("Seats() bands %v, want %v: each seat by the unit holding it, the root seat by none", got, want)
	}
}

// A REGISTRY WITHOUT THE USAGE DOMAIN answers a named window EMPTY and labelled
// as asked — never the live window relabelled.
func TestAWindowNobodyCanSeeIsLabelledAsAsked(t *testing.T) {
	t.Parallel()
	sources := newSpendFixture(t).sources()
	sources.Usage = nil
	got := rollupOf(t, registryOver(t, sources), map[string]any{"days": 14})
	if got.Days != 14 || got.Totals.Calls != 0 {
		t.Errorf("rollup = %+v, want an empty fourteen days", got)
	}
	if got.ByPhase == nil || got.ByAgent == nil || got.ByProvider == nil {
		t.Error("an empty rollup carries nil slices, which marshal to null")
	}
}

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// person publishes one node's person-day through the shipped applier.
func (f *spendFixture) person(node, day, handle string, cells ...usage.Tokens) {
	f.t.Helper()
	f.seq++
	r := usage.Record{
		RecordEnvelope: usage.RecordEnvelope{Writer: node, Subject: usage.Subject{
			Kind: usage.KindPerson, Node: node, Day: day, Person: handle}},
		Role: "Founder", Tokens: cells,
	}
	body, err := r.Encode()
	if err != nil {
		f.t.Fatalf("encode: %v", err)
	}
	env, err := usage.Domain{}.Envelope(body)
	if err != nil {
		f.t.Fatalf("envelope: %v", err)
	}
	rec := statelog.Record{Envelope: env, Payload: body, Position: statelog.Position{
		Stream: usage.Domain{}.Stream().Name, Generation: 1, Seq: f.seq}}
	if err := f.db.Replicated().Tx(f.t.Context(), func(tx *sql.Tx) error {
		_, err := usage.NewApplier().Apply(f.t.Context(), tx, rec, statelog.ApplyOptions{
			MaxVariables: f.db.Replicated().Caps().MaxVariables})
		return err
	}); err != nil {
		f.t.Fatalf("apply %s %s %s: %v", node, day, handle, err)
	}
}

// A NAMED WINDOW HOLDS WHAT THE COMPANY'S PEOPLE COST, as their own rows.
//
// A person's Ask Crewlet call on the operator stage is charged to the company's
// windows, and it named no agent — so it was in no seat's day and no named
// spend window held it, while the counter it was charged to did. It is the
// person's row: marked as one, named by their seat's handle, with no turn
// counts since a person takes none — and a window narrowed to that handle is
// theirs alone.
func TestANamedWindowHoldsWhatPeopleCost(t *testing.T) {
	t.Parallel()
	f := newSpendFixture(t)
	f.day("node-a", "2026-09-24", "lead", 1, 0, spent("execute", "sonnet", 100))
	answer := usage.Tokens{Phase: "auxiliary", Worker: "assistant_title", Model: "haiku",
		ProviderKey: "zulu", Input: 40, Total: 42, Output: 2, Calls: 1}
	f.person("node-a", "2026-09-24", "maya", answer)
	f.person("node-b", "2026-09-25", "maya", answer)

	r := registryOver(t, f.sources())
	got := rollupOf(t, r, map[string]any{"days": 7})
	if got.Totals.TotalTokens != 184 {
		t.Fatalf("totals = %+v, want the seat's 100 and maya's 84", got.Totals)
	}
	var maya *tokens.AgentRow
	for i, a := range got.ByAgent {
		if a.Handle == "maya" {
			maya = &got.ByAgent[i]
		}
	}
	if maya == nil || !maya.Person || maya.TotalTokens != 84 || maya.Turns != nil ||
		maya.AgentID != "" || maya.Role != "Founder" {
		t.Fatalf("maya's row = %+v, want a person's row of 84 tokens and no turns", maya)
	}
	var answered bool
	for _, w := range got.ByWorker {
		answered = answered || (w.Worker == "assistant_title" && w.TotalTokens == 84)
	}
	if !answered {
		t.Errorf("by_worker = %+v, want assistant_title's 84", got.ByWorker)
	}
	hers := rollupOf(t, r, map[string]any{"days": 7, "seat": "maya"})
	if hers.Totals.TotalTokens != 84 || len(hers.ByAgent) != 1 {
		t.Fatalf("maya's own window = %+v, want her 84 alone", hers)
	}
}

// THE PER-ENTRY HALF OF SPEND IS AN ADMIN'S. Spend is everybody's question, and
// its breakdown by `providers.llm` entry names the company's configuration,
// which only an admin reads (as on Settings › Models & Fleets): a reader holding
// every app is answered every figure but that breakdown, told it was withheld, and
// refused a series banded by entry, while an admin is answered both.
//
// Mutation: answer the rollup whole, or band the series by entry, for anybody,
// and the reader is told the entry's key.
func TestTheSpendByEntryIsAnAdminsAlone(t *testing.T) {
	t.Parallel()
	f := newSpendFixture(t)
	f.day("node-a", "2026-09-24", "lead", 1, 0, spent("execute", "sonnet", 5))
	r := registryOver(t, f.sources())
	reader := iam.WithPrincipal(t.Context(), iam.Principal{
		ID: uuid.New(), Login: "token:reader", Kind: iam.KindMachine,
		Stage: iam.StageActive, Grants: iam.Apps,
	})
	for _, params := range []map[string]any{nil, {"days": 7}} {
		got, err := r.Answer(reader, "tokens", params)
		if err != nil {
			t.Fatalf("tokens %v as a reader: %v", params, err)
		}
		rollup, _ := got.(tokens.Rollup)
		if len(rollup.ByProvider) != 0 || !rollup.EntriesWithheld {
			t.Errorf("tokens %v as a reader = %+v (withheld %v), want no entry, said so",
				params, rollup.ByProvider, rollup.EntriesWithheld)
		}
		if raw, _ := json.Marshal(got); strings.Contains(string(raw), "zulu") {
			t.Errorf("tokens %v as a reader names the entry: %s", params, raw)
		}
	}
	if whole := rollupOf(t, r, map[string]any{"days": 7}); len(whole.ByProvider) != 1 ||
		whole.ByProvider[0].ProviderKey != "zulu" || whole.EntriesWithheld {
		t.Errorf("tokens as an admin = %+v, want the entry", whole.ByProvider)
	}

	if _, err := r.Answer(reader, "token_series", map[string]any{"days": 7, "group": "provider"}); !errors.Is(err, queries.ErrUnauthorized) {
		t.Errorf("token_series by provider as a reader = %v, want an authority refusal", err)
	}
	if _, err := r.Answer(reader, "token_series", map[string]any{"days": 7, "group": "model"}); err != nil {
		t.Errorf("token_series by model as a reader = %v, want it answered", err)
	}
	if got := seriesOf(t, r, map[string]any{"days": 7, "group": "provider"}); len(got.ByGroup) == 0 {
		t.Error("token_series by provider as an admin answered no band")
	}
}
