package modelpass

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
)

// A DEEP RUN TAKEN OVER MID-AGENDA RESUMES WHERE IT STOOD: the first holder
// answers two of three items and stops; its checkpoint keeps the agenda with
// those verdicts and the read it asked. The next holder starts from it: the
// two items keep their verdicts, the run is told what was read before and
// cites its own reads after it, and it answers only the open items before it
// submits. Mutation: start the second run fresh, and its submission is refused
// with the first two items open again.
func TestADeepRunTakenOverMidAgendaResumesWhereItStood(t *testing.T) {
	t.Parallel()
	d := planted(t)
	d.Unread = []string{advisor.UnreadCapacity}
	down, was := "down", 10.0
	snapshot := advisor.Snapshot{Stats: []advisor.Stat{{Key: "waiting_items", Label: "Items waiting to start",
		Value: 30, Unit: advisor.UnitItems, Was: &was, Better: &down}}}
	verdict := func(id, v, note, from string) llmtest.Call {
		args := map[string]any{"id": id, "verdict": v, "note": note}
		if v == string(VerdictUnreadable) {
			args["read"] = from
		} else {
			args["numbers"] = []any{map[string]any{"label": "The number", "from": from}}
		}
		raw, _ := json.Marshal(args)
		return llmtest.Call{Name: VerdictTool, Args: string(raw)}
	}
	var mu sync.Mutex
	var kept []Checkpoint
	keep := func(c Checkpoint) { mu.Lock(); kept = append(kept, c); mu.Unlock() }

	first := &llmtest.Script{Runs: []llmtest.Run{{Responses: []llmtest.Response{
		{Text: "reading", Calls: []llmtest.Call{{Name: SnapshotTool, Args: `{}`},
			{Name: ReadTool, Args: `{"name":"work_items","params":{"assignee":"qa","status_group":"not_started"}}`}}},
		{Text: "answering", Calls: []llmtest.Call{
			verdict("A1", "confirmed", "30 items wait against 10", "snapshot.stats[0].value"),
			verdict("A2", "refuted", "the health finding names no blocked work", "read_1.total")}},
	}}}}
	got := RunDeepFrom(t.Context(), Deps{Provider: first, ProviderKey: "p", Host: host(t),
		Now: func() time.Time { return monday }}, DeepData{Data: d, Snapshot: snapshot, Reads: &agendaReads{}},
		DefaultDeepBounds, nil, nil, keep)
	if got.Status == advisor.PassDone {
		t.Fatalf("the first holder's run concluded: %+v", got)
	}
	mu.Lock()
	last := kept[len(kept)-1]
	mu.Unlock()
	if len(last.Agenda) != 3 || last.Agenda[0].Verdict != VerdictConfirmed || last.Agenda[1].Verdict != VerdictRefuted ||
		last.Agenda[2].Verdict != "" || len(last.Reads) != 1 || last.Reads[0].As != "read_1" ||
		last.Reads[0].Name != "work_items" || last.Reads[0].Params["assignee"] != "qa" {
		t.Fatalf("checkpoint = %+v, want two items answered and the read asked", last)
	}

	second := &llmtest.Script{Runs: []llmtest.Run{{Responses: []llmtest.Response{
		{Text: "reading", Calls: []llmtest.Call{
			{Name: ReadTool, Args: `{"name":"work_items","params":{"assignee":"qa","status_group":"not_started"}}`},
			{Name: ReadTool, Args: `{"name":"advisor_capacity"}`}}},
		{Text: "answering", Calls: []llmtest.Call{
			verdict("A3", "unreadable", "the capacity tables could not be read", "advisor_capacity")}},
		{Text: "submitting", Calls: []llmtest.Call{{Name: SubmitTool, Args: `{"findings":[]}`}}},
	}}}}
	var told []string
	resumed := RunDeepFrom(t.Context(), Deps{Provider: second, ProviderKey: "p", Host: host(t),
		Now: func() time.Time { return monday }}, DeepData{Data: d, Snapshot: snapshot, Reads: &agendaReads{}},
		DefaultDeepBounds, func(p Progress) { told = append(told, p.Text) }, &last, keep)
	if resumed.Status != advisor.PassDone || resumed.StoppedBy != StoppedDone || resumed.Resumed != 2 {
		t.Fatalf("resumed run = %+v, want it concluded with two items carried", resumed)
	}
	if a := resumed.Agenda; a[0].Note != "30 items wait against 10" || a[1].Verdict != VerdictRefuted ||
		a[2].Verdict != VerdictUnreadable {
		t.Errorf("agenda = %+v, want the first two carried and the last answered now", a)
	}
	opening := openingOf(second)
	for _, want := range []string{"taken over", "2 agenda items keep the verdict", "(answered: confirmed)",
		`{"id":"A1","note":"30 items wait against 10"}`,
		`{"as":"read_1","name":"work_items","params":{"assignee":"qa","status_group":"not_started"}}`} {
		if !strings.Contains(opening, want) {
			t.Errorf("the resumed run was told %q, want it to say %q", opening, want)
		}
	}
	if !slices.ContainsFunc(second.Results(), func(r llmtest.Result) bool {
		return r.Name == ReadTool && strings.Contains(r.Output, `"cite_as":"read_2"`)
	}) {
		t.Errorf("results %+v, want the resumed run's first read cited as read_2", second.Results())
	}
	if !slices.Contains(told, "Picked up where it stopped: 2 of 3 questions already answered") {
		t.Errorf("progress = %q, want the takeover said", told)
	}
}

// openingOf is what p's first run was told as it began.
func openingOf(p *llmtest.Script) string {
	var out strings.Builder
	for _, m := range p.Seen()[0].Messages {
		out.WriteString(m.Content)
	}
	return out.String()
}

// unmarked is what text says beside the parts marked as somebody else's words.
func unmarked(t *testing.T, text string) string {
	t.Helper()
	var out strings.Builder
	for {
		before, rest, found := strings.Cut(text, "[untrusted:")
		out.WriteString(before)
		if !found {
			return out.String()
		}
		_, after, closed := strings.Cut(rest, "[/untrusted:")
		if !closed {
			t.Fatalf("a mark that nothing closes: %.300s", rest)
		}
		_, text, _ = strings.Cut(after, "]")
	}
}

// WHAT THE RUN BEFORE WROTE REACHES A TAKEOVER AS SOMEBODY ELSE'S WORDS, in its opening and in
// its agenda: a note, a question or what a read was asked can repeat what a stranger told the
// model that wrote it. The engine's questions and each verdict stand as the engine's. Mutations:
// say a note, a question or a read beside them.
func TestATakeoverReadsWhatTheRunBeforeWroteAsSomebodyElsesWords(t *testing.T) {
	t.Parallel()
	d := DeepData{Data: planted(t), Reads: &agendaReads{}}
	d.Unread = []string{advisor.UnreadCapacity}
	engines := agendaOf(d)
	engines[0].Verdict, engines[0].Note = VerdictRefuted, "Its note. "+vendorSaid
	from := &Checkpoint{Agenda: append(slices.Clone(engines), AgendaItem{ID: "A9", Source: AgendaModel,
		Question: "Its question. " + vendorSaid}), Reads: []KeptRead{{As: "read_1", Name: "work_items",
		Params: map[string]any{"assignee": "Its read. " + vendorSaid}}}}
	prov := &llmtest.Script{Runs: []llmtest.Run{{Responses: []llmtest.Response{say(llmtest.Call{Name: AgendaTool})}}}}
	RunDeepFrom(t.Context(), Deps{Provider: prov, ProviderKey: "p", Host: host(t),
		Now: func() time.Time { return monday }}, d, DefaultDeepBounds, nil, from, nil)

	for where, c := range map[string]struct {
		text          string
		theirs, still []string
	}{
		"its opening": {openingOf(prov), []string{"Its note.", "Its question.", "Its read."}, []string{"from read_2 on"}},
		"its agenda":  {prov.Results()[0].Output, []string{"Its note.", "Its question."}, nil},
	} {
		beside := unmarked(t, c.text)
		for _, words := range c.theirs {
			if !strings.Contains(c.text, words+" "+vendorSaid) || strings.Contains(beside, words) {
				t.Errorf("%s: want what the run before wrote (%q) between the marks alone, got %q", where, words, c.text)
			}
		}
		if strings.Contains(beside, vendorSaid) {
			t.Errorf("%s says the stranger's words as the engine's: %q", where, beside)
		}
		for _, words := range append(c.still, engines[0].Question+" (answered: refuted)", engines[1].Question+"\n") {
			if !strings.Contains(beside, words) {
				t.Errorf("%s does not say %q as the engine's own: %q", where, words, beside)
			}
		}
	}
}

// A RUN TAKEN OVER SPENDS WHAT IS LEFT OF ITS BOUNDS, and says what it spent in all: it is told
// what is left, and a server that takes it over next hears of both runs. Mutations: hold it to
// the whole of its bounds; leave the run before it out of its record, or of its checkpoint.
func TestARunTakenOverSpendsWhatIsLeftOfItsBounds(t *testing.T) {
	t.Parallel()
	bounds := DeepBounds{Tokens: 10_000, Minutes: 20, Rounds: 10}
	d := DeepData{Data: planted(t), Reads: &agendaReads{}}
	run := func(so Spent, keep func(Checkpoint)) (DeepRun, *llmtest.Script) {
		so.Bounds = bounds
		add := say(llmtest.Call{Name: AddTool, Args: `{"question":"Does the work wait on one seat?"}`})
		prov := &llmtest.Script{Runs: []llmtest.Run{{Responses: []llmtest.Response{add, add, add, add}}}}
		return RunDeepFrom(t.Context(), Deps{Provider: prov, ProviderKey: "p", Host: host(t),
			Now: func() time.Time { return monday }}, d, bounds, nil, &Checkpoint{SoFar: so}, keep), prov
	}

	var stood []Checkpoint
	got, prov := run(Spent{Tokens: 4_000, Minutes: 12, Rounds: 7}, func(c Checkpoint) { stood = append(stood, c) })
	if want := "up to 8 minutes, 3 rounds and 6000 tokens"; !strings.Contains(openingOf(prov), want) {
		t.Errorf("it was told %q, want %q", openingOf(prov), want)
	}
	round := llmtest.DefaultUsage.Input + llmtest.DefaultUsage.Output
	if got.StoppedBy != StoppedRounds || got.Status != advisor.PassCeiling || got.TokensBefore != 4_000 ||
		got.InputTokens+got.OutputTokens != 3*round || got.Minutes != 12 || got.Bounds != bounds {
		t.Errorf("run = %+v, want it stopped after the 3 rounds left, saying what both runs spent", got)
	}
	want := Spent{Tokens: 4_000 + round, Minutes: 12, Rounds: 8, Bounds: bounds}
	if len(stood) == 0 || stood[0].SoFar != want {
		t.Errorf("its checkpoints are %+v, want the first to say %+v spent", stood, want)
	}

	for name, c := range map[string]struct {
		so   Spent
		by   string
		told string
	}{
		"its tokens are spent":  {Spent{Tokens: 10_000, Minutes: 1, Rounds: 1}, StoppedTokens, ""},
		"its minutes are spent": {Spent{Tokens: 1, Minutes: 20, Rounds: 1}, StoppedMinutes, ""},
		// ITS ROUNDS ALONE leave one, in which it is told to hand over what it has.
		"its rounds are spent": {Spent{Tokens: 1, Minutes: 19.8, Rounds: 10}, StoppedRounds,
			"up to 1 minutes, 1 rounds and 9999 tokens"},
	} {
		got, prov := run(c.so, nil)
		told := ""
		if len(prov.Seen()) > 0 {
			told = openingOf(prov)
		}
		if got.StoppedBy != c.by || got.Status != advisor.PassCeiling || (told != "") != (c.told != "") ||
			!strings.Contains(told, c.told) || got.InputTokens > llmtest.DefaultUsage.Input {
			t.Errorf("%s: %+v, its model told %q; want it stopped by its %s, told %q", name, got, told, c.by, c.told)
		}
	}
}

// A TAKEOVER THAT CANNOT START SAYS WHAT THE RUN BEFORE IT SPENT. Mutation: record it as a run
// of its own, and nobody is told of tokens the company was charged for.
func TestATakeoverThatCannotStartSaysWhatTheRunBeforeSpent(t *testing.T) {
	t.Parallel()
	so := Spent{Tokens: 1_200_000, Minutes: 12.5, Rounds: 30, Bounds: DefaultDeepBounds}
	stood, err := json.Marshal(Checkpoint{SoFar: so})
	if err != nil {
		t.Fatal(err)
	}
	unread := func(context.Context, time.Time) (DeepData, error) { return DeepData{}, errors.New("the store is away") }
	read := func(context.Context, time.Time) (DeepData, error) { return DeepData{}, nil }
	for name, s := range map[string]*DeepService{
		"its reads failed":          {Models: lookModels{}, Read: unread},
		"its model could not start": {Models: lookModels{err: errors.New("the entry's plan is out")}, Read: read},
	} {
		got, err := s.Deep(t.Context(), monday, nil, nil, duty.DeepIO{Resume: stood})
		run, _ := got.Summary.(DeepRun)
		if err == nil || !got.Failed || run.Status != advisor.PassFailed || run.TokensBefore != so.Tokens ||
			run.Minutes != so.Minutes || run.Bounds != so.Bounds {
			t.Errorf("%s: %+v (%v), want it failed saying what the run before spent", name, got, err)
		}
	}
}

// WHAT A RUN SPENT IS SAID BY ITS RECORD'S OWN KEYS, by a record that stands in for one the log
// refuses and by one that closes a run from its checkpoint, which the page then reads as any
// other. Mutation: rename a key on one side.
func TestWhatARunSpentIsSaidByItsRecordsKeys(t *testing.T) {
	t.Parallel()
	record := DeepRun{Pass: advisor.Pass{InputTokens: 11, OutputTokens: 7, Ceiling: 2_000_000}, TokensBefore: 5,
		Minutes: 12.5, Bounds: DefaultDeepBounds}
	so := Spent{Tokens: 18, Minutes: 12.5, Rounds: 30, Bounds: DefaultDeepBounds}
	stood, err := json.Marshal(Checkpoint{SoFar: so})
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		said map[string]any
		want DeepRun
	}{
		"a record refused":  {duty.SpentOf(record.Kept()), record},
		"a run closed":      {duty.SpentBy(stood), DeepRun{TokensBefore: 18, Minutes: 12.5, Bounds: DefaultDeepBounds}},
		"a run nobody kept": {duty.SpentBy(nil), DeepRun{}},
	} {
		raw, err := json.Marshal(c.said)
		if err != nil {
			t.Fatal(err)
		}
		var got DeepRun
		if err := json.Unmarshal(raw, &got); err != nil || got.InputTokens != c.want.InputTokens ||
			got.OutputTokens != c.want.OutputTokens || got.Ceiling != c.want.Ceiling ||
			got.TokensBefore != c.want.TokensBefore || got.Minutes != c.want.Minutes || got.Bounds != c.want.Bounds {
			t.Errorf("%s: %s reads back as %+v (%v), want what it spent", name, raw, got, err)
		}
	}
	if said := duty.SpentOf(LookRun{Spent: true}); string(said["spent"].(json.RawMessage)) != "true" {
		t.Errorf("a look's record refused says %v, want that it cost something", said)
	}
}

// scriptedModels is a model assigned that runs provider.
type scriptedModels struct{ deps Deps }

func (scriptedModels) Assigned() bool { return true }

func (m scriptedModels) Deps(context.Context, *config.Company) (Deps, error) { return m.deps, nil }

// ONLY A RUN WHOSE MODEL DID NOT ANSWER FAILED, the daily pass and the investigation alike,
// since one that failed is made again and one that answered is done, whatever it said. Mutation:
// count one that declined as failed, and the company pays for it again every hour of the day.
func TestARunIsFailedOnlyWhereItsModelDidNotAnswer(t *testing.T) {
	t.Parallel()
	silent := slices.Repeat([]llmtest.Run{{Responses: []llmtest.Response{{Text: "I would rather not."}}}}, 8)
	d := planted(t)
	d.Rules = nil
	for name, c := range map[string]struct {
		runs   []llmtest.Run
		failed bool
	}{
		"it submitted": {[]llmtest.Run{{Responses: []llmtest.Response{
			say(llmtest.Call{Name: SubmitTool, Args: `{"findings":[]}`})}}}, false},
		"it declined":       {silent, false},
		"it did not answer": {[]llmtest.Run{{Err: errors.New("the account is out of credit")}}, true},
	} {
		deps := func() Deps {
			return Deps{Provider: &llmtest.Script{Runs: slices.Clone(c.runs)}, ProviderKey: "p", Host: host(t)}
		}
		daily := &Service{Models: scriptedModels{deps()}, Read: func(context.Context, time.Time) (Data, error) { return d, nil }}
		pass, err := daily.Run(t.Context(), monday, nil, nil)
		if err != nil || pass.Failed != c.failed {
			t.Errorf("%s: the daily pass came to %+v (%v), want failed: %t", name, pass, err, c.failed)
		}
		deep := &DeepService{Models: scriptedModels{deps()}, Read: func(context.Context, time.Time) (DeepData, error) {
			return DeepData{Data: d, Reads: &fakeReads{}}, nil
		}}
		run, err := deep.Deep(t.Context(), monday, nil, nil, duty.DeepIO{})
		if err != nil || run.Failed != c.failed {
			t.Errorf("%s: the investigation came to %+v (%v), want failed: %t", name, run, err, c.failed)
		}
	}
}
