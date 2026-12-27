package engine

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/observe"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// THE SPEND REPORT AND THE METER AGREE ACROSS MIDNIGHT: on a node 10 s behind
// the fleet at 23:59:55, a seat's round and an Ask Crewlet turn's title,
// summary, round whose harness reported no usage, and web search are each
// charged in the fleet's new day, and each record, stamped on the node's own
// clock in the day before, counts in the day the counter holds it in, so the
// day's spend and its budget read the same 210.
//
// Mutation: count a record in the day its instant falls on, label its share on
// the node's own clock, or leave any of the five uncharged or unrecorded, and
// the fleet's day reads other than its counter holds.
func TestTheSpendReportAndTheMeterAgreeAcrossMidnight(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	lead := &org.Role{Name: "Lead"}
	fleet := coordmem.NewFleet()
	c := meteredCompany(config.TokenBudget{Day: ceiling(1000)}, lead)
	e := measuredEngine(fleet, c, rawEve, -10*time.Second)
	got, err := e.meterFor(c, lead.Handle()).Spend(ctx, 42)
	if err != nil || !got.OK {
		t.Fatalf("Spend(42) = (%+v, %v), want admitted", got, err)
	}
	fleetDay := period.At(period.Day, rawEve.Add(10*time.Second), time.UTC)

	id, _ := c.Org.AgentIDFor(lead)
	payload, err := json.Marshal(map[string]any{
		"agent_id": id.String(), "turn_id": "t-1", "phase": "execute", "model": "m-1",
		"input_tokens": 40, "output_tokens": 2, "total_tokens": 42,
		"spend_days": []any{map[string]any{"day": got.Day, "input_tokens": 40,
			"output_tokens": 2, "total_tokens": 42, "calls": 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Events().Append(ctx, store.EventRecord{
		ID: "phase-1", Type: "agent_phase_completed", Category: "agent", Time: rawEve,
		Tags:    map[string]string{"agent_id": id.String(), "turn_id": "t-1"},
		Payload: payload,
	}); err != nil {
		t.Fatalf("append the phase: %v", err)
	}

	for _, ev := range askedByAda(t, e, c) {
		ev.Timestamp = rawEve // the node's own clock, as the seat's record above
		rec, ok := observe.Record(ev)
		if !ok {
			t.Fatalf("the ledger published a %s, which the store keeps no row of", ev.Type)
		}
		if err := db.Events().Append(ctx, rec); err != nil {
			t.Fatalf("append the %s: %v", ev.Type, err)
		}
	}

	u, err := fleet.Used(ctx, coord.OrgScope, windowsAt(fleetDay.Start, time.UTC))
	if err != nil || u.In(period.Day).Used != 210 {
		t.Fatalf("the company's day %s holds %+v (%v), want the round's 42 and the "+
			"turn's four calls of 42 charged", fleetDay.Label, u.In(period.Day), err)
	}
	derived, err := db.UsageForDay(ctx, store.UsageWindow{Start: fleetDay.Start,
		End: fleetDay.End, Label: fleetDay.Label})
	if err != nil {
		t.Fatal(err)
	}
	var seats, people int64
	for _, s := range derived.Seats {
		for _, cell := range s.Tokens {
			seats += cell.Total
		}
	}
	for _, p := range derived.People {
		for _, cell := range p.Tokens {
			people += cell.Total
		}
	}
	if seats != 42 || people != 168 {
		t.Errorf("the usage day %s reads %d tokens for seats and %d for people where its "+
			"budget counted 42 and 168: a call recorded at the node's 23:59:55 counted "+
			"in another day, or in none", fleetDay.Label, seats, people)
	}
}

// turnHost is an Ask Crewlet turn's tool host as far as its charges go: what a
// run reports is charged by spend, which answers the day it counted in.
type turnHost struct {
	llm.ToolHost
	spend func(llm.Usage) string
}

func (h turnHost) Spent(u llm.Usage) string { return h.spend(u) }

// askedByAda runs one Ask Crewlet turn of the person ada on e's epoch c, on the
// turn's own meter as the assistant builds it: a title and a summary, a round
// whose harness reports no usage as it goes, and a web search, each 42 tokens.
// It answers the auxiliary records the turn published.
func askedByAda(t *testing.T, e *Engine, c *Company) []*events.Event {
	t.Helper()
	ctx := t.Context()
	pub := &capturedEvents{}
	e.auxSpend = auxspend.NewLedger(pub, nil)
	c.Config.Providers.LLM = map[string]config.LLMProvider{"helper": {Model: "sonnet"}}
	c.Config.Assistant.Model = "helper"
	c.Helpers = map[string]llm.Provider{"helper": &answeringProvider{in: 30, out: 12}}
	c.Searchers = map[string]searchRun{"helper": searchingRun{&answeringProvider{in: 40, out: 2}}}

	ada := iam.Principal{Seat: "ada"}
	turn, err := AssistantBudget(e).Meter(ctx, ada)
	if err != nil || turn == nil {
		t.Fatalf("the turn's meter = (%v, %v)", turn, err)
	}
	budget, ok := turn.(auxspend.Budget)
	if !ok {
		t.Fatalf("the turn's meter %T is no budget a call beside its rounds asks", turn)
	}
	beside := func(purpose types.AuxPurpose) auxspend.Use {
		return auxspend.Use{Stage: types.AuxStageOperator, Purpose: purpose, TurnID: "t-2",
			Budget: budget}
	}
	host := turnHost{spend: func(u llm.Usage) string {
		day, err := toolloop.Charge(ctx, turn, u.Total())
		if err != nil {
			t.Errorf("charge the round: %v", err)
		}
		return day
	}}
	for _, call := range []struct {
		use auxspend.Use
		req llm.Request
	}{
		{beside(types.AuxAssistantTitle), llm.Request{}},
		{beside(types.AuxAssistantSummary), llm.Request{}},
		{auxspend.Use{Stage: types.AuxStageOperator, Purpose: types.AuxAssistantTurn,
			TurnID: "t-2"}, llm.Request{Tools: host}},
	} {
		provider, _, err := AssistantModels(e).Model(ctx, ada, call.use, nil)
		if err != nil {
			t.Fatalf("Model(%s): %v", call.use.Purpose, err)
		}
		if _, err := provider.Complete(ctx, call.req); err != nil {
			t.Fatalf("Complete(%s): %v", call.use.Purpose, err)
		}
	}
	asked := auxspend.WithUse(iam.WithPrincipal(ctx, ada), beside(types.AuxAssistantSearch))
	if _, err := e.ResearchSearch(asked, "rules"); err != nil {
		t.Fatalf("ResearchSearch: %v", err)
	}
	e.auxSpend.Flush(ctx)
	pub.mu.Lock()
	defer pub.mu.Unlock()
	if len(pub.got) != 4 {
		t.Fatalf("the turn published %d records, want one per call", len(pub.got))
	}
	return pub.got
}
