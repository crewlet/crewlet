package store_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/store"
)

const (
	bobsThread  = "email:0193f0c3-0d5e-7a14-8b2f-61c9e2d0a7f7"
	janeAddress = "jane@example.com"
)

// A TURN THAT HELD EMAILS IS KNOWN AS ONE WHEREVER IT IS LISTED, by one row of it that says so or by the conversation
// it was in, whichever node keeps that row. A list or a chart narrowed to an address says nothing of such turns where
// whoever asks may not read them, that somebody wrote being theirs no more than what. Narrowed to who such a row is
// shown as then, both have it.
//
// Mutations, each red: read the mark alone, drop it as parts are combined, leave the bound out of the shared filter, or
// have it leave out every row of such a turn.
func TestATurnThatHeldEmailsIsKnownWhereverItIsListed(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	base := time.Now().UTC().Add(-time.Hour)
	for i, row := range []struct{ id, turn, held, conversation, actor string }{
		{"a1", "marked", "", "chat:a", "bob"}, {"a2", "marked", string(executorkeep.EmailWritten), "chat:a", janeAddress},
		{"b1", "of its thread", "", bobsThread, janeAddress},
		{"c1", "without", "", "chat:email:x", janeAddress},
	} {
		body := map[string]any{"turn_id": row.turn, "agent_id": "a-1", "conversation_key": row.conversation, "emails": row.held}
		raw := marshal(t, body)
		if err := log.Append(t.Context(), store.EventRecord{ID: row.id, Type: "agent_phase_completed", Source: "agent",
			Category: "lifecycle", Actor: row.actor, Time: base.Add(time.Duration(i) * time.Second),
			Tags: store.ExtractTags(raw), Payload: raw}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	turns, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: now, At: now})
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]bool{}
	for _, turn := range turns {
		held[turn.TurnID] = turn.Emails
	}
	if want := map[string]bool{"marked": true, "of its thread": true, "without": false}; !maps.Equal(held, want) {
		t.Errorf("the turns that held emails are %v, want %v", held, want)
	}
	for _, order := range [][]store.TurnPartial{{{Emails: true}, {}}, {{}, {Emails: true}}} {
		if !store.CombineTurnPartials(order...).Turn().Emails {
			t.Error("a turn that says so on one node only is not known as one that held emails")
		}
	}
	for _, tc := range []struct {
		q    store.ListQuery
		want []string
	}{
		{store.ListQuery{Actor: janeAddress}, []string{"a2", "b1", "c1"}},
		{store.ListQuery{Actor: janeAddress, HideEmailActors: true}, []string{"c1"}},
		{store.ListQuery{Actor: "agent", HideEmailActors: true}, []string{"a2", "b1"}},
		{store.ListQuery{Actor: "agent"}, nil},
		{store.ListQuery{HideEmailActors: true}, []string{"a1", "a2", "b1", "c1"}},
	} {
		tc.q.FloorAt, tc.q.At, tc.q.Limit = now, now, 10
		rows, err := log.List(t.Context(), tc.q)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		slices.Sort(ids)
		tc.q.Limit, tc.q.Since, tc.q.Until = 0, base.Add(-time.Hour), now
		chart, err := log.Histogram(t.Context(), store.HistogramQuery{ListQuery: tc.q, Bucket: store.BucketHour})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ids, tc.want) || chart.Total != len(tc.want) {
			t.Errorf("narrowed to %+v the log has %v and its chart counts %d, want %v", tc.q, ids, chart.Total, tc.want)
		}
	}
}

// A ROW WITHOUT ITS EMAILS NAMES NOBODY WHO WROTE ONE: neither as who acted, nor as the sender, nor in the sentence it
// is listed with or what that names. Every other tag stays, so that the row is still found and filed as it was.
//
// Mutation: keep the actor, the refs, the summary or the sender, or drop any other tag of the writer's.
func TestARowWithoutItsEmailsNamesNobodyWhoWroteOne(t *testing.T) {
	t.Parallel()
	raw := marshal(t, map[string]any{"type": "agent_wake", "source": "email", "agent_id": "a-1", "role": "Support", "turn_id": "t1",
		"conversation_key": bobsThread, "work_key": "w1", "sender": janeAddress, "error_kind": "timeout", "error": "it stopped",
		"trigger": map[string]any{"type": "email_received", "summary": "zebra",
			"origin": map[string]any{"kind": "email", "id": "m1", "reason": "answer"}}})
	row := store.EventRecord{ID: "e1", Type: "agent_phase_completed", Source: "email", Summary: "Jane wrote: zebra",
		Refs: []named.Ref{{ID: janeAddress}}, Actor: janeAddress, AgentID: "a-1", TraceID: "tr1", Tags: store.ExtractTags(raw), Payload: raw}
	if row.Tags["sender"] != janeAddress || row.EmailsHeld() != bobsThread {
		t.Fatalf("the row has the tags %v and holds %q, so this asserts nothing", row.Tags, row.EmailsHeld())
	}
	before := maps.Clone(row.Tags)
	got := row.WithoutEmailWords()
	if text := string(marshal(t, got)); strings.Contains(text, "zebra") || strings.Contains(text, "jane") {
		t.Errorf("an email's words, or who wrote it, are left in %s", text)
	}
	if got.Summary != "Agent Phase Completed" || got.Actor != "email" || got.ID != "e1" || got.TraceID != "tr1" || got.AgentID != "a-1" {
		t.Errorf("without its words the row is %+v", got)
	}
	want := maps.Clone(before)
	delete(want, "sender")
	if !maps.Equal(got.Tags, want) {
		t.Errorf("without its words the row's tags are %v, want %v", got.Tags, want)
	}
	if !maps.Equal(row.Tags, before) || row.Actor != janeAddress {
		t.Error("the row itself was changed, which every other reader is shown")
	}
	if listed := (store.EventRecord{Type: "x"}).WithoutEmailWords(); listed.Payload != nil {
		t.Errorf("a listed row, which has no payload, got %s", listed.Payload)
	}
	turn := store.Turn{Summary: "zebra", Trigger: "zebra", Error: "it stopped:\nzebra", ErrorKind: "timeout", TurnID: "t1", Emails: true}
	if got := turn.WithoutEmailWords(); got != (store.Turn{Error: "it stopped", ErrorKind: "timeout", TurnID: "t1", Emails: true}) {
		t.Errorf("without its words the turn is %+v", got)
	}
}

func marshal(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
