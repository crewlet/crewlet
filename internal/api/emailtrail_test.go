package api_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/config"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/observe"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// The words that each turn of the trail repeats wherever it holds somebody's: of an email, or of a chat alone.
const (
	emailsWord = "zebra"
	chatsWord  = "quagga"
)

// trailTurn is one turn of the trail.
type trailTurn struct {
	id, launch, trace, conversation, word string
	read                                  executorkeep.EmailHeld // what it took of emails beside its own conversation
	event                                 string                 // one of its events
}

// held is what the turn holds of emails, which the engine writes on each of its events and records.
func (t *trailTurn) held() executorkeep.EmailHeld {
	return executorkeep.EmailOf(t.conversation).With(t.read)
}

// emailTrail is the trail of one agent, cto, in every place that keeps one or shows it: the event log, the live state,
// the records of its runs with what they print, its kept sessions and its follow-ups. An email started one of its turns,
// another read an email in a chat, and a third holds none. The run of each holds a call, and asks whoever asks here if it
// may make it.
type emailTrail struct {
	queries.Sources
	state *livestate.LiveState
	agent uuid.UUID
	turns []*trailTurn
}

// Each of the agent's stores as the questions read it.
type (
	trailRuns      struct{ *emailTrail }
	trailTails     struct{ *emailTrail }
	trailSessions  struct{ *emailTrail }
	trailObjects   struct{ *emailTrail }
	trailFollowUps struct{ *emailTrail }
)

func newEmailTrail(t *testing.T, chart leadOf) *emailTrail {
	t.Helper()
	company, err := config.ParseCompany([]byte(rosterCompany))
	if err != nil {
		t.Fatal(err)
	}
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "trail.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1", Keys: map[string][]byte{"k1": make([]byte, 32)}})
	if err != nil {
		t.Fatal(err)
	}
	thread := "email:" + uuid.NewString()
	out := &emailTrail{agent: rosterSeatID(t, "cto"), state: livestate.New(), turns: []*trailTurn{
		{conversation: thread, word: emailsWord},
		{conversation: "chat:room", word: emailsWord, read: executorkeep.EmailHeld(thread)},
		{conversation: "chat:other", word: chatsWord},
	}}
	out.Sources = queries.Sources{FleetTime: fleettime.New(nil, nil), Company: companySource(t, company), Chart: chart, State: out.state,
		Events: eventfan.Solo("node-a", db.Events(), fleettime.New(nil, nil)), Audience: sandboxtest.Audiences{}, Sandbox: trailRuns{out}, ExecutorTail: trailTails{out},
		ExecutorSessions: trailSessions{out}, SessionObjects: trailObjects{out}, FollowUps: trailFollowUps{out},
		HeldCalls: sandbox.NewCallSeal(cipher), Coord: coordmemory.New(), NodeStatuses: coordmemory.NewFleet()}
	for n, turn := range out.turns {
		turn.id, turn.launch, turn.trace = uuid.NewString(), uuid.NewString(), strings.ReplaceAll(uuid.NewString(), "-", "")
		for i, ev := range out.happened(turn) {
			ev.Emails, ev.Source, ev.Timestamp = turn.held(), "agent", time.Now().UTC().Add(time.Duration(n*20+i-120)*time.Second)
			env, live := observe.Envelope(ev)
			if live && !ends(ev) {
				out.state.Apply(&env)
			}
			rec, kept := observe.Record(ev)
			if !kept && !live {
				t.Fatalf("%s is shown nowhere", ev.Type)
			} else if !kept {
				continue
			}
			if err := db.Events().Append(t.Context(), rec); err != nil {
				t.Fatal(err)
			}
			turn.event = ev.ID.String()
		}
	}
	// WHOM A RUN ASKS is on its record alone, which the live state is put beside.
	runs, err := trailRuns{out}.ListActive(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	records, err := observe.SandboxRecords(runs, sandboxtest.Audiences{}.AudienceOf, nil)
	if err != nil {
		t.Fatal(err)
	}
	out.state.ReconcileExecutors(records, time.Now().UTC().Add(time.Second))
	return out
}

// ends reports an event after which a turn is in no live state, which each of these is to stay in.
func ends(ev *events.Event) bool {
	return ev.Type == types.AgentTurnCompleted{}.EventType() || ev.Type == types.TurnCompleted{}.EventType() ||
		ev.Type == types.AgentPhaseCompleted{}.EventType()
}

// happened is what each turn published, its word in every place that holds somebody's.
func (e *emailTrail) happened(turn *trailTurn) []*events.Event {
	agent, w, trace := e.agent.String(), turn.word, events.TraceContext{TraceID: turn.trace}
	trigger := types.Trigger{ID: uuid.NewString(), Type: "external.notification", Summary: w, Actor: w, Sender: w}
	calls := []types.ToolExecution{{"name": "read_email", "args": map[string]any{"q": w}, "output": w}}
	started := time.Now().UTC().Add(-2 * time.Minute)
	return []*events.Event{
		events.New(types.ExternalNotification{Agent: agent, NotificationSource: "chat", SourceEventType: "message", Sender: w, SenderName: w,
			Subject: w, Body: w, SalientBody: &w}, trace),
		events.New(types.AgentTurnStarted{Agent: agent, AgentHandle: "cto", RoleName: "CTO", TurnID: turn.id, Trigger: trigger,
			ConversationKey: turn.conversation, StartedAt: started}, trace),
		events.New(types.AgentPhaseStarted{Agent: agent, RoleName: "CTO", TurnID: turn.id, Phase: types.PhaseExecute, Trigger: trigger}, trace),
		events.New(types.AgentTurnProgress{Agent: agent, RoleName: "CTO", TurnID: turn.id, Phase: types.PhaseExecute, Trigger: trigger, Prompt: w,
			Response: w, ToolExecutions: calls}, trace),
		events.New(types.ExecutorLaunched{Agent: agent, AgentHandle: "cto", RoleName: "CTO", TurnID: turn.id, Harness: executor.ClaudeCodeName,
			ConversationKey: turn.conversation, Task: w, LaunchID: turn.launch, StartedAt: started}, trace),
		events.New(types.ExecutorAsked{Agent: agent, AgentHandle: "cto", RoleName: "CTO", TurnID: turn.id, Question: w, QuestionContext: w,
			ConversationKey: turn.conversation, LaunchID: turn.launch}, trace),
		events.New(types.AgentPhaseCompleted{Agent: agent, RoleName: "CTO", TurnID: turn.id, Phase: types.PhaseExecute, Trigger: trigger,
			SystemPrompt: w, UserPrompt: w, Response: w, ToolExecutions: calls, StartedAt: started}, trace),
		events.New(types.AgentTurnStopped{Agent: agent, AgentHandle: "cto", RoleName: "CTO", TurnID: turn.id, StoppedBy: "boss",
			StoppedByKind: "human", Reason: w}, trace),
		events.New(types.AgentTurnCompleted{Agent: agent, RoleName: "CTO", TurnID: turn.id, Trigger: trigger, Prompt: w, Response: w,
			ToolExecutions: calls, Decision: "done"}, trace),
		events.New(types.TurnCompleted{Agent: agent, AgentHandle: "cto", RoleName: "CTO", TurnID: turn.id, StartedAt: started, EndedAt: time.Now().UTC(),
			TaskSummary: w, Ask: w, PlanSummary: w, Outcome: "completed"}, trace),
	}
}

func (e trailRuns) ListActive(context.Context) ([]sandbox.PendingRun, error) {
	var out []sandbox.PendingRun
	for _, turn := range e.turns {
		call := sandbox.HeldCall{ID: turn.id, LaunchID: turn.launch, Server: "github", Tool: "create_issue", Raw: "create_issue"}
		var err error
		if call.Arguments, err = e.HeldCalls.SealArguments(turn.id, call, map[string]any{"body": turn.word}); err != nil {
			return nil, err
		}
		out = append(out, sandbox.PendingRun{TurnID: turn.id, LaunchID: turn.launch, AgentHandle: "cto", AgentID: e.agent.String(), Role: "CTO",
			Harness: executor.ClaudeCodeName, Status: sandbox.StatusAwaiting, TaskDescription: turn.word, Question: turn.word,
			QuestionContext: turn.word, Audience: assistSeat, HeldCall: &call, ConversationKey: turn.conversation,
			Emails: turn.read, CreatedAt: time.Now().UTC()})
	}
	return out, nil
}

func (e trailRuns) Get(ctx context.Context, turn string) (sandbox.PendingRun, bool, error) {
	runs, err := e.ListActive(ctx)
	for _, run := range runs {
		if run.TurnID == turn {
			return run, true, err
		}
	}
	return sandbox.PendingRun{}, false, err
}

// wordOf is what the turn repeats, "" where the agent has none of that id.
func (e *emailTrail) wordOf(id string) string {
	for _, turn := range e.turns {
		if turn.id == id {
			return turn.word
		}
	}
	return ""
}

func (e trailRuns) BridgeLog(_ context.Context, run sandbox.PendingRun) (sandbox.BridgeLog, error) {
	w := e.wordOf(run.TurnID)
	return sandbox.BridgeLog{Launch: run.LaunchID, Calls: []sandbox.BridgeCall{{Name: "read_email", Args: w, Output: w}}}, nil
}

func (e trailTails) Tail(_ context.Context, q sandbox.TailQuery) (sandbox.TailAnswer, error) {
	return sandbox.TailAnswer{Outcome: sandbox.TailRunning, TurnID: q.TurnID, LaunchID: q.LaunchID,
		Output: &sandbox.Output{Text: e.wordOf(q.TurnID)}}, nil
}

func (e trailSessions) Sessions(_ context.Context, handle, _ string, _ int, _ statelog.Freshness) (executordomain.Page, error) {
	page := executordomain.Page{Complete: true}
	for _, turn := range e.turns {
		if handle == "cto" {
			at := time.Now().UTC().Add(-time.Minute)
			page.Sessions = append(page.Sessions, executordomain.Session{Handle: "cto", Turn: turn.id, ConversationKey: turn.conversation,
				Harness: executor.ClaudeCodeName, ArchiveFormat: executor.ClaudeCode{}.ArchiveFormat(), CapturedAt: at, EndedAt: at,
				Object: objstore.Object{Key: objstore.KeyAt(at), Size: 1}, AskExcerpt: turn.word, Emails: turn.held(),
				Ending: &executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted, CompletedWork: turn.word}})
		}
	}
	return page, nil
}

func (e trailSessions) Session(ctx context.Context, handle, turn string, fresh statelog.Freshness) (executordomain.SessionRead, error) {
	page, err := e.Sessions(ctx, handle, "", 0, fresh)
	for _, row := range page.Sessions {
		if row.Turn == turn {
			return executordomain.SessionRead{Session: row, Complete: true}, err
		}
	}
	return executordomain.SessionRead{}, fmt.Errorf("%w: %s's turn", executordomain.ErrNotFound, handle)
}

// Open is a Claude Code session: what the turn was asked, and one task it keeps.
func (e trailObjects) Open(_ context.Context, row executordomain.Session) (io.ReadCloser, error) {
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	tw, w := tar.NewWriter(zw), e.wordOf(row.Turn)
	for name, text := range map[string]string{"projects/crewlet/s.jsonl": `{"type":"user","message":{"role":"user","content":"` + w + `"}}` + "\n",
		"tasks/s/1.json": `{"subject":"` + w + `"}`} {
		if err := errors.Join(tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(text)), Typeflag: tar.TypeReg}),
			func() error { _, err := io.WriteString(tw, text); return err }()); err != nil {
			return nil, err
		}
	}
	return io.NopCloser(&out), errors.Join(tw.Close(), zw.Close())
}

func (trailObjects) OpenSummary(context.Context, executordomain.Session) (io.ReadCloser, error) {
	return nil, objstore.ErrNotFound
}

func (e trailFollowUps) FollowUps(_ context.Context, handle string, _ statelog.Freshness) ([]executordomain.FollowUp, error) {
	var out []executordomain.FollowUp
	for _, turn := range e.turns {
		if handle == "cto" {
			at := time.Now().UTC().Add(time.Hour)
			out = append(out, executordomain.FollowUp{ID: uuid.New(), Handle: "cto", Turn: turn.id, ConversationKey: turn.conversation,
				Task: turn.word, Emails: turn.held(), At: at, Until: at, Next: at,
				WorkingFor: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: assistSeat}})
		}
	}
	return out, nil
}

func (e trailFollowUps) FollowUpsWorkingFor(ctx context.Context, seat, _ string, fresh statelog.Freshness) (executordomain.FollowUpsPage, error) {
	if seat != assistSeat {
		return executordomain.FollowUpsPage{}, nil
	}
	all, err := e.FollowUps(ctx, "cto", fresh)
	return executordomain.FollowUpsPage{FollowUps: all}, err
}

// named is every way in which a read names a turn or its agent, by the names that the reads give their parameters.
func (e *emailTrail) named() []url.Values {
	agent := e.agent.String()
	out := []url.Values{{}, {"id": {"cto"}}, {"seat": {"cto"}}, {"handle": {"cto"}}, {"agent_id": {agent}}, {"id": {agent}}}
	for _, turn := range e.turns {
		out = append(out, url.Values{"id": {turn.id}}, url.Values{"id": {turn.event}}, url.Values{"trace_id": {turn.trace}},
			url.Values{"turn_id": {turn.id}, "launch_id": {turn.launch}, "handle": {"cto"}},
			url.Values{"agent_id": {agent}, "turn_id": {turn.id}, "phase": {"execute"}, "iteration": {"0"}})
	}
	return out
}

// read is one read of the trail: the question or the route, and how it was asked.
type trailRead struct {
	name    string
	request exec.Request
}

// reads is every read that the assistant's own table of routes has, asked in every way that names one of the turns:
// each question, and each route that is none of a question's.
func (e *emailTrail) reads(t *testing.T, app *api.App) []trailRead {
	t.Helper()
	table, err := catalog.NewRouteTable(app.AssistantRoutes())
	if err != nil {
		t.Fatal(err)
	}
	questions, seen, out := api.NamedReadRoutes(), map[string]bool{}, []trailRead(nil)
	add := func(name, path string, query url.Values) {
		if key := name + " " + path + "?" + query.Encode(); !seen[key] {
			seen[key] = true
			out = append(out, trailRead{name, exec.Request{Method: http.MethodGet, Path: path, Query: query}})
		}
	}
	for _, route := range table.Routes() {
		method, path, _ := strings.Cut(route.Pattern, " ")
		if method != http.MethodGet {
			continue
		}
		for _, names := range e.named() {
			if route.Pattern == catalog.QuestionRoute {
				for question := range route.Questions {
					add(question, strings.Replace(path, "{what}", question, 1), names)
				}
				continue
			}
			filled := wildcardName.ReplaceAllStringFunc(path, func(w string) string {
				if value := names.Get(strings.TrimSuffix(strings.Trim(w, "{}"), "...")); value != "" {
					return value
				}
				return "none"
			})
			name := route.Pattern
			if question := questions[route.Pattern]; question != "" {
				name = question
			}
			add(name, filled, nil)
		}
	}
	return out
}

// answered is what one reader was answered: by each read the bodies that said something, and which reads had one at all.
type answered map[string][]string

// showing is the reads whose answer has word, sorted.
func (a answered) showing(word string) []string {
	out := map[string]bool{}
	for name, bodies := range a {
		if slices.ContainsFunc(bodies, func(body string) bool { return strings.Contains(body, word) }) {
			out[name] = true
		}
	}
	return slices.Sorted(maps.Keys(out))
}

// unasked is each read that shows nothing of the walk's trail, under why none of them repeats what a turn was told, what
// it said or what it did. A name that ends in "_", "-" or "/" is that of a family.
var unasked = map[string][]string{
	"an app's own record under its own right, which holds what an agent wrote there and no turn's trail": {
		"artifact", "artifact_", "artifacts", "GET /artifacts/", "atlas_", "chat_", "code_", "company_feed", "GET /gitlet/",
		"home_board", "inbox", "knowledge", "GET /knowledge/", "page", "page_", "pages", "references", "research_", "GET /worklet/"},
	"the tracker's: its own record of a task's turns is written without the words of one that held emails": {"work_"},
	"what a run asked, once it is answered: queries.TestAQuestionOutOfAnEmailIsReadByWhoIsAsked":           {"answered_decisions"},
	"what agents said to each other in a meet, where each of them wrote it as in a chat":                   {"meet", "meets"},
	"the emails themselves, by the right to read them: TestAgentsEmailIsNeverReadThroughTheAssistant":      {"email_message", "email_messages"},
	"counts, times, states and outcomes": {
		"GET /agents", "budgets", "event_series", "executor_browser", "growth_changes", "schedule_runs", "schedules", "seat_activity",
		"token_series", "tokens", "turn_outcomes"},
	"the company's settings, its people and its machines' state": {
		"assistant_instructions", "backups", "brand", "GET /brand", "GET /brand/", "changes", "colleague", "config", "config_",
		"GET /config", "GET /config/", "containers", "email_status", "GET /feeds/", "fleet", "fleet_broker", "GET /fleet/",
		"go_live_review", "GET /iam/", "integrations", "limits", "link_hosts", "llm_", "machine_", "GET /mcp-",
		"GET /modules", "GET /modules/", "node_profile", "node_programs", "operator_notices", "GET /org", "retention", "GET /secrets",
		"GET /secrets/", "settings", "GET /setup/", "sign_in_policy", "GET /tools", "viewer"},
	"the engine's own log, which belongs to no turn and never says what the company wrote": {
		"diagnostics_insights", "engine_errors", "issue_reports", "node_log"},
	"what the Advisor found, which reads the trail as the engine and so without these words: its steps are TestTheAdvisorsStepsLeaveOutAnEmailsWords'": {
		"advisor_"},
	"a server command, a merge or a deploy that a delegate decided, in the access log": {"delegated_"},
	"what the agent noted for itself in its own files":                                 {"seat_harness_"},
}

// everyReadThereIs is asked and every other read there is: each question that is registered, whatever source it needs,
// and each route of an App with all of its surfaces. One whose source this walk has not is forgotten otherwise.
func everyReadThereIs(t *testing.T, asked map[string]bool) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("queries", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	out, fset := maps.Clone(asked), token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if fn, ok := call.Fun.(*ast.SelectorExpr); !ok || fn.Sel.Name != "Register" {
				return true
			}
			if question, ok := call.Args[0].(*ast.BasicLit); ok {
				out[strings.Trim(question.Value, `"`)] = true
			} else {
				t.Errorf("%s: register the question by its name as it is written, which is how this walk finds it", fset.Position(call.Pos()))
			}
			return true
		})
	}
	table, err := catalog.NewRouteTable(everySurfaceApp(t).AssistantRoutes())
	if err != nil {
		t.Fatal(err)
	}
	questions := api.NamedReadRoutes()
	for _, route := range table.Routes() {
		if route.Method() == http.MethodGet && route.Pattern != catalog.QuestionRoute && questions[route.Pattern] == "" {
			out[route.Pattern] = true
		}
	}
	return slices.Sorted(maps.Keys(out))
}

// EVERY READ OF AN AGENT'S TRAIL ASKS THE RIGHT TO ITS EMAILS for the words of a turn that held one, by the table of
// routes that the assistant names its reads from. The agent's lead and an administrator read them, each in person, and
// whoever a run asks reads the question. Ask Crewlet, on the same grant, reads the same trail without them, is told why,
// and reads the turn that held no email as they do. A NEW READ CAN'T BE FORGOTTEN: it shows an administrator a word of
// the walk's trail, or [unasked] names it with why it has none.
//
// Mutation: take the decision out of any one question, or out of the live state's, or register one that neither shows
// the trail nor is named.
func TestEveryReadOfATrailAsksTheRightToItsEmails(t *testing.T) {
	t.Parallel()
	seats := []string{"GET /stream/snapshot", "agent", "decisions", "executor_session", "executor_session_plans", "executor_sessions",
		"executor_tail", "executors", "followups_for_me", "live_call", "phases", "seat_followups", "turns"}
	for name, tc := range map[string]struct {
		chart  leadOf
		grants []iam.Grant
		want   []string
	}{
		"an administrator":     {grants: []iam.Grant{iam.GrantAdmin}, want: append([]string{"event", "events", "mcp_servers_status", "trace", "turn"}, seats...)},
		"the agent's lead":     {chart: leadOf{lead: assistSeat, report: "cto"}, want: seats},
		"who its runs ask for": {want: []string{"GET /stream/snapshot", "decisions", "executors"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			trail := newEmailTrail(t, tc.chart)
			fx := newAssistAppWith(t, tc.grants, func(o *api.Options) {
				o.State, o.Sources = trail.state, trail.Sources
				o.Runtime = &fakeRuntime{state: api.RuntimeState{Posture: "serve"}, tails: trailTails{trail}}
			})
			grant := fx.derive(t, readTurn())
			person, assistant, asked := answered{}, answered{}, map[string]bool{}
			for _, read := range trail.reads(t, fx.app) {
				asked[read.name] = true
				status, body := fx.asPerson(t, read.request)
				if status == http.StatusOK {
					person[read.name] = append(person[read.name], string(body))
				}
				got, err := fx.disp.Do(t.Context(), grant, read.request)
				if err != nil {
					t.Fatalf("%s: %v", read.name, err)
				}
				at := read.request.Path + "?" + read.request.Query.Encode()
				if strings.Contains(string(got.Body), emailsWord) {
					t.Errorf("%s answers the assistant an email's words: %.600s", at, got.Body)
				}
				if got.Status != http.StatusOK {
					continue
				}
				assistant[read.name] = append(assistant[read.name], string(got.Body))
				if status == http.StatusOK && strings.Contains(string(body), emailsWord) && !saysWithheld(string(got.Body)) {
					t.Errorf("%s leaves an email's words out and does not say so: %.600s", at, got.Body)
				}
			}
			slices.Sort(tc.want)
			if got := person.showing(emailsWord); !slices.Equal(got, tc.want) {
				t.Errorf("an email's words are read in %q, want %q", got, tc.want)
			}
			if got, want := assistant.showing(chatsWord), person.showing(chatsWord); !slices.Equal(got, want) {
				t.Errorf("the turn without an email is read by the assistant in %q, and by its person in %q", got, want)
			}
			if slices.Contains(tc.grants, iam.GrantAdmin) {
				coversEveryRead(t, asked, person)
			}
		})
	}
}

// saysWithheld reports whether an answer says that it leaves words out: of a list once, of a live run or call on it.
func saysWithheld(body string) bool {
	return strings.Contains(body, `"emails_withheld":"`) || strings.Contains(body, `"body_withheld":true`)
}

// coversEveryRead fails for a read that showed an administrator nothing of the walk's trail and that [unasked] does not
// name, and for a name there that no such read has.
func coversEveryRead(t *testing.T, asked map[string]bool, person answered) {
	t.Helper()
	shows, named := append(person.showing(emailsWord), person.showing(chatsWord)...), map[string]bool{}
	for _, read := range everyReadThereIs(t, asked) {
		if slices.Contains(shows, read) {
			continue
		}
		found := false
		for _, names := range unasked {
			for _, name := range names {
				if read == name || strings.ContainsAny(name[len(name)-1:], "_-/") && strings.HasPrefix(read, name) {
					found, named[name] = true, true
				}
			}
		}
		if !found {
			t.Errorf("%s shows nothing of the walk's trail: have the trail answer it, or say in unasked why it repeats no turn's words", read)
		}
	}
	for _, names := range unasked {
		for _, name := range names {
			if !named[name] {
				t.Errorf("unasked names %s, and there is no such read, or it shows the walk's trail", name)
			}
		}
	}
}
