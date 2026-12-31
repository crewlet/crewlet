package queries_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// janes is whoever wrote the email in these cases, and zebra a word of it that the turn repeats.
const (
	janes = "jane@example.com"
	zebra = "zebra"
)

// asked is the context of a person in seat who holds grants, asking themselves or through Ask Crewlet.
func asked(t *testing.T, seat string, assisted bool, grants ...iam.Grant) context.Context {
	t.Helper()
	p := iam.Principal{ID: uuid.New(), Login: seat + ".example", Kind: iam.KindPerson, Seat: seat, Stage: iam.StageActive, Grants: grants}
	if assisted {
		p.Via, p.AssistScope = iam.AssistName(uuid.New()), iam.AssistScopeRead
	}
	return iam.WithPrincipal(t.Context(), p)
}

// sentTo is what s answers what in ctx, as it goes over the wire.
func sentTo(ctx context.Context, t *testing.T, s queries.Sources, what string, params map[string]any) (map[string]any, string) {
	t.Helper()
	r := queries.NewRegistry()
	queries.Register(r, s)
	got, err := r.Answer(ctx, what, params)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	return asMap(t, got), string(raw)
}

// emailedTrail is the event log of two agents, each with one turn that somebody's message started: eng-payments' an
// email from Jane, eng-search's a chat message of hers.
func emailedTrail(t *testing.T) queries.Sources {
	t.Helper()
	company, err := config.ParseCompany([]byte(twinUnitsCompany))
	if err != nil {
		t.Fatal(err)
	}
	log, at := openStore(t).Events(), time.Now().UTC().Add(-30*time.Minute)
	for handle, held := range map[string]executorkeep.EmailHeld{"eng-payments": "email:" + executorkeep.EmailHeld(uuid.NewString()),
		"eng-search": executorkeep.EmailNone} {
		id, ok := org.DeriveAgentID("Acme", handle)
		if !ok {
			t.Fatalf("no id for %s", handle)
		}
		for kind, payload := range map[string]map[string]any{
			types.ExternalNotification{}.EventType(): {"sender": janes, "subject": zebra, "body": zebra},
			types.AgentPhaseCompleted{}.EventType(): {"phase": "execute", "response": zebra, "failed": true, "error_kind": "timeout",
				"error": "the harness ended with status 1:\n" + zebra, "tool_executions": []any{map[string]any{"name": "read_email",
					"output": zebra}}},
		} {
			payload["agent_id"], payload["role"], payload["turn_id"] = id.String(), "Engineer", "turn-"+handle
			if held != executorkeep.EmailNone {
				payload[store.EmailsTagKey] = string(held)
			}
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			rec := store.EventRecord{ID: kind + "-" + handle, Type: kind, Source: "engine", Category: "task", Time: at,
				AgentID: id.String(), Emails: held, Tags: store.ExtractTags(raw), Payload: raw}
			if kind == (types.ExternalNotification{}).EventType() {
				rec.Actor, rec.Summary = janes, zebra
			} else {
				rec.Source, rec.Actor = "Engineer", "Engineer" // As a turn's own events say.
			}
			if err := log.Append(t.Context(), rec); err != nil {
				t.Fatal(err)
			}
		}
	}
	return queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log), Company: companySource(t, company),
		Chart: leadsChart{lead: "lead", report: "eng-payments"}}
}

// AN ANSWER THAT LEAVES AN EMAIL'S WORDS OUT SAYS WHY, once: that the reader may not read them, or that nobody can tell
// right now, which asking again can change. How the turn failed stays, in the engine's own line, with its tools, since
// that is what most who read a trail come for. Whoever may read the emails is told nothing, and so is whoever reads a
// turn that held none.
//
// Mutations, each red: say the one for the other, say it to whoever reads all, or leave the failure out.
func TestAnAnswerSaysWhyAnEmailsWordsAreMissing(t *testing.T) {
	t.Parallel()
	s := emailedTrail(t)
	blind := s
	blind.Chart = authz.NoChart{}
	const refused, unknown = "You may not read those emails", "can't be told right now"
	for name, tc := range map[string]struct {
		ctx  context.Context
		s    queries.Sources
		seat string
		says string
	}{
		"the agent's lead":                        {asked(t, "lead", false), s, "eng-payments", ""},
		"an administrator":                        {asked(t, "ana", false, iam.GrantAdmin), s, "eng-payments", ""},
		"the assistant for the lead":              {asked(t, "lead", true), s, "eng-payments", refused},
		"the assistant for an administrator":      {asked(t, "ana", true, iam.GrantAdmin), s, "eng-payments", refused},
		"who sits in the agent's seat":            {asked(t, "eng-payments", false), s, "eng-payments", refused},
		"who sits there while no chart is read":   {asked(t, "eng-payments", false), blind, "eng-payments", unknown},
		"the assistant, of a turn without emails": {asked(t, "ana", true, iam.GrantAdmin), s, "eng-search", ""},
	} {
		got, raw := sentTo(tc.ctx, t, tc.s, "phases", map[string]any{"seat": tc.seat})
		said, _ := got["emails_withheld"].(string)
		if (said == "") != (tc.says == "") || !strings.Contains(said, tc.says) {
			t.Errorf("%s is told %q, want %q", name, said, tc.says)
		}
		if strings.Contains(raw, zebra) != (tc.says == "") {
			t.Errorf("%s reads the email's words %v: %s", name, tc.says != "", raw)
		}
		for _, kept := range []string{"the harness ended with status 1", "read_email", `"error_kind":"timeout"`} {
			if !strings.Contains(raw, kept) {
				t.Errorf("%s isn't told %s: %s", name, kept, raw)
			}
		}
	}
}

// NOBODY FINDS OUT WHO WROTE TO AN AGENT BY NARROWING THE LOG TO THEM who isn't shown it on the rows: neither the list
// nor the chart over it has the email's row then. What else its writer did is found as ever, and so is what the agent
// did in such a turn, with its words missing and the answer saying why.
//
// Mutation: narrow the list, or the chart, by the actor alone, or leave every row of such a turn out of them.
func TestNarrowingTheLogToAWriterFindsNoEmail(t *testing.T) {
	t.Parallel()
	s := emailedTrail(t)
	for name, tc := range map[string]struct {
		assisted bool
		actor    string
		want     int
		says     bool
	}{
		"an administrator, of Jane": {false, janes, 2, false}, "the assistant, of Jane": {true, janes, 1, false},
		"an administrator, of the agents": {false, "Engineer", 2, false}, "the assistant, of the agents": {true, "Engineer", 2, true},
	} {
		ctx := asked(t, "ana", tc.assisted, iam.GrantAdmin)
		list, _ := sentTo(ctx, t, s, "events", map[string]any{"actor": tc.actor})
		if got := len(rowsOf(t, list["events"])); got != tc.want {
			t.Errorf("%s: %d events are in the log, want %d", name, got, tc.want)
		}
		if _, said := list["emails_withheld"]; said != tc.says {
			t.Errorf("%s: that words are missing is said %t, want %t", name, said, tc.says)
		}
		chart, _ := sentTo(ctx, t, s, "event_series", map[string]any{"actor": tc.actor, "bucket": "hour"})
		if got := chart["total"]; got != float64(tc.want) {
			t.Errorf("%s: %v events are counted, want %d", name, got, tc.want)
		}
	}
}

// goneRuns is a record of runs that has none of them any more.
type goneRuns struct{ fixedRuns }

func (goneRuns) Get(context.Context, string) (sandbox.PendingRun, bool, error) {
	return sandbox.PendingRun{}, false, nil
}

// WHAT A RUN PRINTS HAS AN EMAIL'S WORDS from the moment it holds one, so its live output asks the right to them by the
// run's own record, read once the output is in hand. Who may not read them is refused the output of that run and gets
// every other's. A record that can't be read decides nothing, and one that went is told as a run that is over.
//
// Mutations, each red: ask the trail alone, take an unread record for a run without emails, or refuse every run's.
func TestARunsOutputAsksTheRightToItsEmails(t *testing.T) {
	t.Parallel()
	runs := fixedRuns{{TurnID: "emailed", AgentHandle: "swe", Emails: executorkeep.EmailWritten},
		{TurnID: "started", AgentHandle: "swe", ConversationKey: "email:" + uuid.NewString()}, {TurnID: "plain", AgentHandle: "swe"}}
	for name, tc := range map[string]struct {
		assisted bool
		runs     queries.PendingRuns
		turn     string
		want     error // nil for what the run prints
		over     bool
	}{
		"an administrator, of a run of emails":      {false, runs, "emailed", nil, false},
		"the assistant, of a run that read one":     {true, runs, "emailed", queries.ErrUnauthorized, false},
		"the assistant, of one an email started":    {true, runs, "started", queries.ErrUnauthorized, false},
		"the assistant, of any other":               {true, runs, "plain", nil, false},
		"the assistant, of a record nobody reads":   {true, unreachableRuns{}, "plain", queries.ErrUnavailable, false},
		"the assistant, of a node without records":  {true, nil, "plain", queries.ErrUnavailable, false},
		"the assistant, of a run that is over":      {true, goneRuns{}, "emailed", nil, true},
		"an administrator, of a record that's gone": {false, goneRuns{}, "emailed", nil, false},
	} {
		s := viewerSources(t, &stubWork{})
		s.Sandbox = tc.runs
		s.ExecutorTail = &recordingTails{answer: sandbox.TailAnswer{Outcome: sandbox.TailRunning, Output: &sandbox.Output{Text: zebra}}}
		r := queries.NewRegistry()
		queries.Register(r, s)
		got, err := r.Answer(asked(t, "ana", tc.assisted, iam.GrantAdmin), "executor_tail",
			map[string]any{"turn_id": tc.turn, "launch_id": "l-1"})
		if tc.want != nil {
			if tail, _ := got.(sandbox.TailAnswer); !errors.Is(err, tc.want) || tail.Output != nil {
				t.Errorf("%s: answered %+v, %v, want %v and no output", name, got, err, tc.want)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if tail := got.(sandbox.TailAnswer); (tail.Output == nil) != tc.over || (tail.Outcome == sandbox.TailRunning) == tc.over {
			t.Errorf("%s: answered %+v, want it over %v", name, tail, tc.over)
		}
	}
}

// A QUESTION OUT OF AN EMAIL IS READ BY WHO IT IS PUT TO, on the board while it waits and among what they decided once
// they answered it, though they may read neither the agent's trail nor its emails: nobody can answer what they were not
// shown. What the run was asked stays from them. Ask Crewlet, reading for them, is shown it of no run that holds an email.
//
// Mutation: ask only whom the question is put to, on the board or of an answer.
func TestAQuestionOutOfAnEmailIsReadByWhoIsAsked(t *testing.T) {
	t.Parallel()
	thread := executorkeep.EmailHeld("email:" + uuid.NewString())
	log := openStore(t).Events()
	var runs fixedRuns
	for turn, held := range map[string]executorkeep.EmailHeld{"t-email": thread, "t-chat": executorkeep.EmailNone} {
		runs = append(runs, sandbox.PendingRun{TurnID: turn, LaunchID: "l-" + turn, AgentHandle: "swe", Status: sandbox.StatusAwaiting,
			Question: zebra + " of " + turn, TaskDescription: "the task of " + turn, AudienceHandles: []string{"ana"}, Emails: held})
		raw, err := json.Marshal(types.ExecutorAnswered{AgentHandle: "swe", TurnID: turn, LaunchID: "l-" + turn, Question: zebra + " of " + turn,
			Questions: []decision.Question{}, Answer: "yes", Outcome: types.AnswerResumed, AudienceHandles: []string{"ana"}, AnsweredBy: "ana",
			AnsweredByKind: "human", AskedAt: time.Now().UTC().Add(-2 * time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		tags := store.ExtractTags(raw)
		if held != executorkeep.EmailNone {
			tags[store.EmailsTagKey] = string(held)
		}
		storetest.WriteEvents(t, log, []store.EventRecord{{ID: turn, Type: types.ExecutorAnswered{}.EventType(), Source: "engine",
			Time: time.Now().UTC().Add(-time.Hour), Category: "task", Payload: raw, Tags: tags}})
	}
	s := viewerSources(t, &stubWork{})
	s.Sandbox, s.Events = runs, fleetOf(log)
	for name, tc := range map[string]struct {
		assisted bool
		email    bool
	}{"who is asked": {false, true}, "the assistant for them": {true, false}} {
		ctx := asked(t, "ana", tc.assisted, iam.GrantWorklet)
		for _, what := range []string{"executors", "decisions", "answered_decisions"} {
			_, raw := sentTo(ctx, t, s, what, nil)
			if got := strings.Contains(raw, zebra+" of t-email"); got != tc.email {
				t.Errorf("%s reads the question out of an email in %s %v, want %v: %s", name, what, got, tc.email, raw)
			}
			if !strings.Contains(raw, zebra+" of t-chat") || strings.Contains(raw, "the task of") {
				t.Errorf("%s reads in %s %s, want the chat's question and no task", name, what, raw)
			}
		}
	}
}

// WHAT A HELD CALL WOULD SEND CAN REPEAT THE EMAILS ITS RUN HOLDS, so the list of the calls that wait for a person asks
// the right to those, as the run's own row does. Ask Crewlet is told of the call, its tool and its agent, that what it
// would send is withheld, and why: never as a call whose seal this node can't open. Of a run without emails it reads all.
//
// Mutations, each red: list what a call would send by the administrator's reading alone, or don't say that it is left out.
func TestAHeldCallOutOfAnEmailIsListedWithoutWhatItWouldSend(t *testing.T) {
	t.Parallel()
	seal := heldSeal(t)
	call := func(id string) sandbox.HeldCall {
		return sandbox.HeldCall{ID: id, Server: "github", Tool: "gh_create_issue", Raw: "create_issue", Digest: "sha256:d1"}
	}
	emailed, _, _ := heldOn(t, seal, "backend-dev", "t-email", call("0190f3a8-0000-7000-8000-0000000000c4"),
		map[string]any{"body": zebra})
	plain, _, _ := heldOn(t, seal, "backend-dev", "t-chat", call("0190f3a8-0000-7000-8000-0000000000c5"),
		map[string]any{"body": "a chat's word"})
	emailed.Emails = executorkeep.EmailHeld("email:" + uuid.NewString())
	s := mcpSources(t, mcpFleet(t))
	s.Sandbox, s.HeldCalls, s.Chart = fixedRuns{emailed, plain}, seal, leadsChart{lead: "lead", report: "backend-dev"}
	for name, assisted := range map[string]bool{"an administrator": false, "the assistant for one": true} {
		got, raw := sentTo(asked(t, "ana", assisted, iam.GrantAdmin), t, s, "mcp_servers_status", nil)
		if strings.Contains(raw, zebra) == assisted || !strings.Contains(raw, "a chat's word") {
			t.Errorf("%s reads what the calls would send as %s", name, raw)
		}
		if said, _ := got["emails_withheld"].(string); strings.Contains(said, "You may not read those emails") != assisted {
			t.Errorf("%s is told %q", name, said)
		}
		for _, row := range rowsOf(t, got["approvals"]) {
			held, withheld := row["turn_id"] == "t-email", row["args_withheld"] == true
			if _, marked := row["emails"]; withheld != (held && assisted) || marked != held || row["tool"] != "gh_create_issue" ||
				row["seat"] != "backend-dev" {
				t.Errorf("%s reads the call %v", name, row)
			}
		}
	}
}
