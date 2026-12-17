package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/opkey"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/e2e/standintest"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/statelog"
)

// codingConversation is the DM line the coding gate's turn arrives on, and
// codingThread the thread within it the kick-off message sits in.
//
// A DIRECT MESSAGE, which is the one surface where the inbox partition and the
// durable conversation differ — the batch is the thread, the conversation is
// the whole line. The two values are carried apart from the turn onto the
// detached run's row and back, and on every other surface they are the same
// string: a gate that woke the seat there would pass for a frame that wrote
// either one into both, which is exactly the mis-mapping this pair invites.
const (
	codingConversation = "slack:D-coding"
	codingThread       = "root-1"
)

// executorRows reads a seat's rows on the executor log through the node's
// estate router, at the level a turn's dispatch reads its conversation at, so
// an end recorded since is in the copy that answers.
func (n *node) executorRows(t *testing.T, handle string) []executordomain.Session {
	t.Helper()
	reads, ok := engine.ExecutorSessionReads(n.engine)
	if !ok {
		t.Fatal("the node has no estate router to read the executor log through")
	}
	page, err := reads.Sessions(context.Background(), handle, "", 0,
		statelog.Freshness{Level: statelog.ReadLinearizable})
	if err != nil {
		t.Fatalf("the executor log's rows for %s: %v", handle, err)
	}
	return page.Sessions
}

// GATE G6 — the golden coding turn.
//
// A real local sandbox, detached process, suspend and resume: the path every
// turn takes. This gate adds the box's whole life seen from outside: its argv,
// its stream, its park on a question, the reaper, and a restart mid-run.
//
// The harness is the stand-in of codingcli_test.go: this binary, installed as
// `claude` on the box's PATH by the catalogue's setup step, asking the same
// scripted model the seat's phases use. The detached protocol is all real
// (process group, done marker, result line, ask signal, bridge); what the agent
// DOES is the test's, through role.sandbox.env ([standintest.ModeEnv]).

// sandboxCompanyDoc is the golden coding company, filled by [sandboxCompany]:
// one agent seat whose executor runs in a `direct` box (see [codingSandbox] for
// why direct), on a pause TTL a case may shorten.
const sandboxCompanyDoc = `
name: Nimbus
providers:
%s    default_pause_ttl_seconds: 1800
  llm:
%s%sroles:
  - name: SWE
    handle: swe
    llm: [scripted, coder]
    sandbox:
      # The seat's own round cap. What is under test is that a number
      # written HERE reaches the harness's argv, which is the whole of
      # "wired".
      max_turns: 7
      env:
        FAKE_AGENT_MODE: "${FAKE_AGENT_MODE}"
        FAKE_AGENT_ARGV: "${FAKE_AGENT_ARGV}"
        FAKE_AGENT_RELEASE: "${FAKE_AGENT_RELEASE}"
        FAKE_AGENT_TOKEN: "${FAKE_AGENT_TOKEN}"
        FAKE_AGENT_PUSH_LOG: "${FAKE_AGENT_PUSH_LOG}"
        FAKE_AGENT_CANCEL_TAKE: "${FAKE_AGENT_CANCEL_TAKE}"
      # Only the cases that read the argv, hold the run, keep what a push
      # run's git saw (its token, its log) or give a hook's call up set these
      # five. Declared optional, a case that sets none runs
      # without them; undeclared, every such run starts without what it never
      # needed and logs the gap.
      optional_keys: [FAKE_AGENT_ARGV, FAKE_AGENT_RELEASE, FAKE_AGENT_TOKEN, FAKE_AGENT_PUSH_LOG,
        FAKE_AGENT_CANCEL_TAKE]
  - name: Founder
    kind: human
    contact:
      slack_user_id: U0FOUNDER
turn_engine:
  max_iterations: 1
`

// sandboxCompany is the coding company's document: its phases on this host on model's
// scripted harness, and its executor's boxes under stateDir, each running the
// stand-in that asks model.
func sandboxCompany(t *testing.T, model *scriptedModel, stateDir string) string {
	t.Helper()
	return fmt.Sprintf(sandboxCompanyDoc, codingSandbox(stateDir, model.shim),
		model.entry("scripted"), model.coder("coder"))
}

// oneRunAtATime holds doc's coding seat to one run, for a case that reads
// [engine.Engine.SeatHeldBySandbox] (every slot held) as "the seat's run holds
// it": at the default of two one run never fills the seat, and the read could
// not fail. A seat's runs beside each other are internal/engine's (ADR-0169).
func oneRunAtATime(t *testing.T, doc string) string {
	t.Helper()
	const turns = "      max_turns: 7\n"
	if !strings.Contains(doc, turns) {
		t.Fatal("the coding company's seat names no max_turns to set its run cap beside")
	}
	return strings.Replace(doc, turns, turns+"      max_concurrent_runs: 1\n", 1)
}

// codingNode is a running node whose seat can run code.
type codingNode struct {
	*node
	stateDir string
	argvPath string
}

// agentArgv is what the stand-in harness was actually invoked with.
func (n *codingNode) agentArgv(t *testing.T) []string {
	t.Helper()
	return n.invocation(t).Argv
}

// agentBrief is the brief the stand-in harness read on its stdin — the
// prompt it ran.
func (n *codingNode) agentBrief(t *testing.T) string {
	t.Helper()
	return n.invocation(t).Stdin
}

// invocation is how the stand-in harness last recorded it was started.
func (n *codingNode) invocation(t *testing.T) standintest.Invocation {
	t.Helper()
	raw, err := os.ReadFile(n.argvPath)
	if err != nil {
		t.Fatalf("the harness recorded no invocation: %v", err)
	}
	var out standintest.Invocation
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("the harness's invocation does not read: %v\n%s", err, raw)
	}
	return out
}

// startCoding stands up a node with a local sandbox whose runs are in mode, its
// company document passed through edits in order.
func startCoding(t *testing.T, mode string, edits ...func(*testing.T, string) string) *codingNode {
	t.Helper()
	stateDir := t.TempDir()
	// Outside the box directory, so it survives the teardown that ends the
	// turn under test.
	argv := filepath.Join(stateDir, "argv.txt")
	// Both reach the box through role.sandbox.env, which is the ONLY way an
	// operator's own value gets there: the engine names no variable but an
	// integration's credential for the seat. That the run honours its mode is
	// therefore also the proof that ${VAR} references in that block resolve.
	env := map[string]string{standintest.ModeEnv: mode, standintest.ArgvEnv: argv}

	model := newScriptedModel(t)
	doc := sandboxCompany(t, model, stateDir)
	for _, edit := range edits {
		doc = edit(t, doc)
	}
	n := bootCompany(t, doc, model, env)
	return &codingNode{node: n, stateDir: stateDir, argvPath: argv}
}

// bootCompany stands a node (an engine and its API) up over a company document,
// with env added to its environment ([nodeEnvironment]).
//
// The same assembly startNode does, factored out so a suite whose subject
// needs its own store directory — one that SURVIVES a restart — can supply it.
func bootCompany(t *testing.T, doc string, model *scriptedModel, env map[string]string) *node {
	t.Helper()
	dir := brokertest.TempDir(t)
	return bootCompanyIn(t, doc, model, filepath.Join(dir, "crewlet.db"),
		filepath.Join(dir, "stream"), env, nil)
}

// bootCompanyIn is [bootCompany] over the store and stream directories given.
//
// host is what the node keeps of one it replaces on the same host — see
// [sameHost] — and nil for a node with none: a port of the system's choosing
// and a keyring of its own.
func bootCompanyIn(t *testing.T, doc string, model *scriptedModel, dbPath, streamDir string,
	env map[string]string, host *sameHost) *node {
	t.Helper()
	logs.attribute(t)
	cfg, err := config.ParseCompany([]byte(doc))
	if err != nil {
		t.Fatalf("company config: %v", err)
	}
	boot := config.DefaultBootstrap()
	withServingTierA(t, &boot)
	boot.Store.Path = dbPath
	brokertest.StoreIn(&boot.Stream, streamDir)
	brokertest.GitletCacheIn(&boot.Gitlet)
	var ln net.Listener
	if host != nil {
		host.ring.hold(&boot)
		ln = host.port.serve(t)
	} else {
		ln = bridgeListener(t)
	}
	seedStore(t, &boot)

	// THE API IS SERVED ON ln, and api.port names it, as on a node that
	// cmd/crewlet starts: an ingress node whose api.port is 0 serves
	// nothing and joins no relay (internal/engine's joinBridgeFleet), so its
	// bridge is reachable only once the route below is mounted — and a node
	// that recovers a running run's seat before then has no bridge to serve
	// the run's box from again.
	boot.API.Port = ln.Addr().(*net.TCPAddr).Port
	boot.API.ExternalURL = listenerURL(ln)
	e, chatLive := bootEngine(t, engine.Options{
		Bootstrap: &boot, Company: cfg, ActivatedAt: harnessActivation,
		Environment: nodeEnvironment(env), SandboxPollInterval: runPollInterval,
		BoxHostURL: listenerURL(ln),
		// THIS TEST BINARY IS THE HOOK a node hosting code execs, as
		// startNode hands it; a company hosting none never reads it.
		GitHook: gitlettest.HookCommand(t),
	})
	if err := e.Start(t.Context()); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}

	app, srv := serveAPI(t, e, &boot, chatLive.Hub(), ln, func(opts *api.Options) {
		// The DURABLE record, which is what the board must read: a run
		// parked on a question waits days, and the live projection sweeps
		// long before that.
		opts.Sources.Sandbox = sandbox.NewCoordStore(e.Backends().Fleet, e.FleetTime)
	})
	return &node{engine: e, app: app, server: srv, model: model, chat: chatLive, id: e.Node().ID()}
}

// sameHost is what a node restarted on its host keeps of the one before it:
// the address its API listened on — the URL a run's box was handed names it —
// held for the whole case ([hostPort]), and its Tier A keyring, which signed
// that URL's token. Both are the operator's file, and a restart changes
// neither; a harness that changed either would be testing a redeploy, in
// which a box still running cannot reach its tools by design.
type sameHost struct {
	port *hostPort
	ring keyring
}

// ---------------------------------------------------------------------
// the gate
// ---------------------------------------------------------------------

// A coding turn end to end: decide, launch, suspend, poll, collect, resume, and
// the same turn finishing with the agent's findings in hand.
func TestAGoldenCodingTurnSuspendsAndResumes(t *testing.T) {
	t.Parallel()
	n := startCoding(t, standintest.ModeWork)
	waitFor(t, "the seat to be claimed", func() bool {
		return slices.Contains(n.engine.Node().Host().Held(), "swe")
	})
	// IN A DM THREAD, as a chat message arrives. The conversation is what
	// the resumed turn owes an answer to and what its row on the executor
	// log is keyed by; the thread beside it is the batch this run was
	// launched from, and the run's record carries both.
	n.wakeInDirectThread(t, "swe", "the api test is flaking, please fix it",
		codingConversation, codingThread)

	// The SUSPEND: the turn ends with a row that outlives it.
	waitFor(t, "a detached run to be recorded", func() bool {
		return len(n.activeRuns(t)) == 1
	})
	// The RUN does the executor's work in its box: its round reaches the
	// scripted model from inside the box, and the submission it makes lands
	// over the seat's bridge.
	waitFor(t, "the run to do its work", func() bool {
		return slices.Contains(n.model.seen(), "execute")
	}, n.diagnose)

	// The RESUME: the waiter detects the completion and the engine re-enters
	// the same turn, whose reviewer judges the run on the record it left.
	waitFor(t, "the suspended turn to be resumed", func() bool {
		return slices.Contains(n.model.seen(), "review")
	}, n.diagnose)
	waitFor(t, "the run to settle", func() bool {
		return len(n.activeRuns(t)) == 0
	})

	// ONE turn, not two, and one run of it: a second executor round would
	// mean the engine launched again — a fresh turn re-deriving work already
	// done, or a resume that relaunched instead of collecting.
	seen := n.model.seen()
	if got := countOf(seen, "execute"); got != 1 {
		t.Fatalf("the executor's run asked the model %d times; one run, one round. "+
			"phases = %v", got, seen)
	}
	if got := countOf(seen, "review"); got != 1 {
		t.Fatalf("the turn was reviewed %d times; a resume re-enters the turn it "+
			"parked. phases = %v", got, seen)
	}
	// THE RESUMED RECORD NAMES THE LAUNCH IT COLLECTED. One turn can launch
	// more than once, so a sandbox segment of a phase is identified by the
	// job the resume claimed — copied off the run's row by the engine, which
	// is the only frame holding both, and asserted end to end because the
	// row and the record are written by different processes' worth of code.
	var launch string
	waitFor(t, "the resumed phase's record to name its launch", func() bool {
		rows, _, err := n.engine.Backends().Store.Events().Phases(t.Context(), "", 60, 0, nil, time.Now())
		if err != nil {
			t.Fatalf("phases: %v", err)
		}
		for _, row := range rows {
			var rec map[string]any
			if json.Unmarshal(row.Payload, &rec) != nil {
				continue
			}
			if rec["phase"] == "execute" && collectedARun(rec) {
				launch, _ = rec["launch_id"].(string)
				return true
			}
		}
		return false
	})
	if launch == "" {
		t.Error("the resumed execute phase names no launch_id")
	}
	// THE RUN'S STREAM REACHED ITS RECORD: the transcript the runner built
	// from the stand-in's stream-json messages — its bridged submission
	// among them — and the spend its result line, the stream's last, copied
	// out by the wrapper, reported: Claude Code's input is its uncached
	// remainder, and the record's is the whole prompt, both cache figures
	// folded in. End to end because the halves are the harness's flags, the
	// box's shell and the record's publisher, and each compiles without the
	// others. Read through the phase list, which answers a launch's record
	// beside the phase records of the round that launched it.
	var record map[string]any
	waitFor(t, "the launch's own record", func() bool {
		rows, _, err := n.engine.Backends().Store.Events().Phases(t.Context(), "", 60, 0, nil, time.Now())
		if err != nil {
			t.Fatalf("phases: %v", err)
		}
		for _, row := range rows {
			var rec map[string]any
			if row.Type == "executor_collected" && json.Unmarshal(row.Payload, &rec) == nil {
				record = rec
				return true
			}
		}
		return false
	})
	submitted := "mcp__" + config.ToolServerName + "__" + runner.SubmitWorkTool
	transcript, _ := record["activity_transcript"].(string)
	if !slices.ContainsFunc(strings.Split(transcript, "\n"), func(line string) bool {
		call := activityline.Parse(line)
		return call.Tag == activityline.TagCall && call.Tool == submitted
	}) {
		t.Errorf("the run's transcript is %q; want the bridged call its stream made, %q",
			transcript, submitted)
	}
	wantInput := standintest.ToolUseUsage.Prompt()
	if input, _ := record["input_tokens"].(float64); input != float64(wantInput) {
		t.Errorf("the run's input tokens are %v; want the %d its result line reported",
			record["input_tokens"], wantInput)
	}
	// The box is gone: the turn settled, and a settled turn's box is
	// reclaimed with it.
	if boxes := n.liveBoxes(t); len(boxes) != 0 {
		t.Fatalf("%d box directories survived the turn: %v", len(boxes), boxes)
	}
	// THE SEAT'S ROUND CAP REACHED THE HARNESS'S ARGV. This is the
	// whole of "wired": role.sandbox.max_turns, through the config, the
	// spec overlay, the launch and the runner, to the flag the harness reads.
	// The field existed and rendered long before anything filled it in, so
	// only an end-to-end assertion tells a wired knob from a decorative one.
	argv := n.agentArgv(t)
	i := slices.Index(argv, "--max-turns")
	if i < 0 || i == len(argv)-1 {
		t.Fatalf("the harness was invoked uncapped: %v", argv)
	}
	if argv[i+1] != "7" {
		t.Fatalf("--max-turns %s, want the seat's own 7", argv[i+1])
	}
	// AND THE MODEL OF THE ENTRY THE LAUNCH PICKED, which is the half of a
	// run's pairing the seat's phases on this host cannot show: those run on the
	// chain's head, a different entry altogether, so a run handed their
	// model — or none, on the harness's own default — would look the same from
	// everywhere else.
	m := slices.Index(argv, "--model")
	if m < 0 || m == len(argv)-1 || argv[m+1] != codingModel {
		t.Fatalf("the harness was not handed the coder entry's model %s: %v", codingModel, argv)
	}
	// AND THE CONVERSATION'S NEXT TURN WILL FIND IT. A turn ending on the resume
	// path ends a conversation's turn like one on the inbox path: its end on the
	// executor log and its row's session are what the next turn is told and
	// continues, each read under the conversation the row names.
	//
	// End to end because the LAUNCH writes the conversation onto the run's
	// record and the RESUME, which cannot see the trigger, ends the turn under it.
	//
	// UNDER THE CONVERSATION RATHER THAN THE BATCH, which only a DM-shaped wake
	// can assert: the launch copies two string values off the turn into two
	// record fields, and a crossed pair compiles, so the row's key is the only
	// proof they did not swap.
	var ended executordomain.Session
	waitFor(t, "the turn's end to reach the executor log", func() bool {
		for _, row := range n.executorRows(t, "swe") {
			if row.Ended() {
				ended = row
				return true
			}
		}
		return false
	})
	if ended.ConversationKey != codingConversation {
		t.Fatalf("the turn's row is keyed %q, want the DM line %q: the conversation's "+
			"next turn reads its head and its endings under the line and would find "+
			"nothing", ended.ConversationKey, codingConversation)
	}
	if ended.Ending.Decision != "done" {
		t.Errorf("decision = %q, want the resumed turn's own outcome", ended.Ending.Decision)
	}
}

// The clarification park AND the answer that ends it: the agent asks, the seat
// is freed, the person replies, and the SAME turn resumes.
//
// END TO END: every layer must agree a chat message might be an answer (the
// coordinator, the screening before a turn consumes it, the match); injecting
// the screening's conditions would assume the one that was false. AND THE
// JOB'S CALLS ARE ON ITS RUN'S LOG UNDER THEIR HARNESS'S IDS (tool_use id in
// `_meta`), read off the parked run.
//
// Mutation: name the job without its runner's key (launch-names-no-key), and
// the parked run's calls are on its log with no id.
func TestAnExecutorThatAsksAQuestionParksAndResumesOnTheAnswer(t *testing.T) {
	t.Parallel()
	// ONE RUN AT A TIME, so the run holding the seat fills it, and its park is
	// seen to free it.
	n := startCoding(t, standintest.ModeAsk, oneRunAtATime)
	waitFor(t, "the seat to be claimed", func() bool {
		return slices.Contains(n.engine.Node().Host().Held(), "swe")
	})
	// THE FOUNDER WHO ASKS AND ANSWERS HOLDS THEIR SEAT: a reply in the
	// conversation answers the run's question only from a seat it was put to
	// whose holder may act now, and the founder's is the run's requester
	// (ADR-0077's amendment).
	employFounder(t, n.node)
	// IN A DM THREAD, which is the shape that stranded every clarification:
	// the run parks under the thread it was asked in, and a person answering
	// on the DM line arrives in a different batch entirely. Matched on the
	// batch the two never meet; matched on the conversation — one line
	// however it is threaded — the answer arrives.
	n.wakeInDirectThread(t, "swe", "the api test is flaking, please fix it",
		codingConversation, codingThread)

	waitFor(t, "the run to park on its question", func() bool {
		for _, run := range n.activeRuns(t) {
			if run.Status == sandbox.StatusAwaiting && run.Question != "" {
				return true
			}
		}
		return false
	}, n.diagnose)
	parked := n.runFor(t, sandbox.StatusAwaiting)
	if parked.Question != standintest.Question {
		t.Fatalf("question = %q", parked.Question)
	}
	if parked.Audience != "requester" || parked.Branch != "wip/flake" {
		t.Fatalf("audience = %q, branch = %q", parked.Audience, parked.Branch)
	}
	// THE QUESTION IS ASKED AS A DECISION: its options as options, the one
	// recommended, and its context apart from the title, which is what the
	// Inbox draws as a choice a person presses rather than prose.
	if d := parked.Decision; d == nil || len(d.Options) != len(standintest.Options) ||
		d.Recommended != "main" || d.Question != standintest.Question ||
		!strings.Contains(parked.QuestionContext, "**api**") {
		t.Fatalf("the parked question is %+v with context %q, want the run's decision",
			parked.Decision, parked.QuestionContext)
	}
	// The seat is FREE while it waits: a person can take days, and the
	// answer arrives on the seat's own inbox.
	if n.engine.SeatHeldBySandbox("swe") {
		t.Fatal("a seat waiting on a person cannot receive their answer while parked")
	}
	// The box is held paused, its working tree kept for the answer's
	// relaunch, with its TTL now ticking for the reaper.
	if parked.SandboxID == "" {
		t.Fatal("the box was torn down, so the answer cannot resume the checkout")
	}
	if parked.PausedAt.IsZero() {
		t.Fatal("the row does not record that a snapshot is being held")
	}
	// EVERY CALL THE ASKING JOB MADE IS ON ITS LOG UNDER ITS OWN ID: the
	// question, and the submission the bridge refused it once it had asked.
	logged, err := sandbox.NewCoordStore(n.engine.Backends().Fleet, n.engine.FleetTime).BridgeLog(t.Context(), parked)
	if err != nil {
		t.Fatalf("the parked run's log: %v", err)
	}
	ids := map[string]bool{}
	asked := false
	for _, call := range logged.Calls {
		asked = asked || call.Name == builtin.AskAndWaitTool
		if !claudeToolUseID.MatchString(call.CallID) || ids[call.CallID] {
			t.Errorf("the parked run's log lists %s at place %d under the id %q, want one of its own, of the "+
				"shape its harness hands it", call.Name, call.Seq, call.CallID)
		}
		ids[call.CallID] = true
	}
	if !asked {
		t.Fatalf("the parked run's log lists %+v, want its question among its calls", logged.Calls)
	}

	// THE PERSON ANSWERS, top-level on the DM line rather than back in the
	// thread — a different inbox batch from the one the run parked under, and
	// the same conversation.
	n.wakeInConversation(t, "swe", "target main, please", codingConversation)

	waitFor(t, "the answer to resume the suspended turn", func() bool {
		return slices.Contains(n.model.seen(), "review")
	}, n.diagnose)
	waitFor(t, "the answered run to settle", func() bool {
		return len(n.activeRuns(t)) == 0
	}, n.diagnose)

	// ONE TURN, not two. This is the assertion the whole path turns on: the
	// answer re-entered the parked turn rather than starting a fresh one,
	// which is what a seat that treated the reply as an ordinary message
	// would have done — launching the work again with the parked run still
	// waiting beside it. A fresh turn's run would ask again and park again,
	// so the run would never settle; and the parked turn is reviewed once.
	if got := countOf(n.model.seen(), "review"); got != 1 {
		t.Fatalf("the turn was reviewed %d times; the answer started a new turn "+
			"instead of resuming the one that asked. phases = %v",
			got, n.model.seen())
	}
	// THE ANSWER CARRIED THE RUN ON: the run that finished the work is the
	// asking run's own conversation, resumed in its box with the person's
	// words as its next prompt — the last argv the box recorded.
	argv := n.agentArgv(t)
	if i := slices.Index(argv, "--resume"); parked.SessionID == "" || i < 0 || i+1 >= len(argv) ||
		argv[i+1] != parked.SessionID {
		t.Fatalf("the answered run was not resumed in the session the asking run parked in (%q): "+
			"argv = %v", parked.SessionID, argv)
	}
	if brief := n.agentBrief(t); !strings.Contains(brief, "target main, please") {
		t.Fatalf("the resumed run was not given the answer: its prompt = %q", brief)
	}
	// AND IT SUBMITTED: the turn settled on the carried-on run's own
	// submission, never on the answer filed as a report and rescued.
	if outcome := n.settledOutcome(t, parked.TurnID); outcome != "delivered" {
		t.Fatalf("the answered turn settled with outcome %q, want the run's own "+
			"`delivered` submission", outcome)
	}
}

// A RUN'S STRUCTURED QUESTION IS ANSWERED WITH A PRESS AND CARRIES THE RUN ON
// (ADR-0068). The run asks through `ask_and_wait` over its bridge, with its
// options as options; the board the Inbox reads carries the question as a
// decision; a person answers by choosing one, through the route the Inbox's
// option button presses (`answer_executor` with `choice`); and the run resumes in
// its own session told the option it was given, in its own words and by its
// id, then submits its work.
//
// Mutation: deliver an answer's words without its choice, and the resumed run
// is told nothing it can act on.
func TestARunsStructuredQuestionIsAnsweredWithAChoiceAndResumes(t *testing.T) {
	t.Parallel()
	n := startCoding(t, standintest.ModeAsk)
	waitFor(t, "the seat to be claimed", func() bool {
		return slices.Contains(n.engine.Node().Host().Held(), "swe")
	})
	n.wakeInConversation(t, "swe", "the api test is flaking, please fix it", codingConversation)
	waitFor(t, "the run to park on its question", func() bool {
		for _, run := range n.activeRuns(t) {
			if run.Status == sandbox.StatusAwaiting && run.Decision != nil {
				return true
			}
		}
		return false
	}, n.diagnose)
	parked := n.runFor(t, sandbox.StatusAwaiting)

	// THE INBOX'S SOURCE says the question as a decision.
	var row map[string]any
	for _, r := range n.board(t) {
		if r["turn_id"] == parked.TurnID {
			row = r
		}
	}
	d, _ := row["decision"].(map[string]any)
	if row["question"] != standintest.Question || d == nil || d["recommended"] != "main" ||
		len(d["options"].([]any)) != len(standintest.Options) {
		t.Fatalf("the board carries %v, want the question with its decision", row)
	}

	status, raw := bearer(t, n.node, http.MethodPost, "/operator/act/"+builtin.AnswerExecutorTool,
		map[string]any{"args": map[string]any{"turn_id": parked.TurnID,
			"launch_id": parked.LaunchID, "choice": "main"}},
		map[string]string{opkey.Header: uuid.Must(uuid.NewV7()).String()})
	if status != http.StatusOK {
		t.Fatalf("POST /operator/act/%s answered %d: %s", builtin.AnswerExecutorTool, status, raw)
	}
	waitFor(t, "the answered run to settle", func() bool {
		return len(n.activeRuns(t)) == 0
	}, n.diagnose)
	if argv := n.agentArgv(t); !slices.Contains(argv, "--resume") {
		t.Fatalf("the answered run was not resumed in its own session: argv = %v", argv)
	}
	if brief := n.agentBrief(t); !strings.Contains(brief, "Chosen option: Target main (`main`).") {
		t.Fatalf("the resumed run was not told the option chosen: its prompt = %q", brief)
	}
	if outcome := n.settledOutcome(t, parked.TurnID); outcome != "delivered" {
		t.Fatalf("the answered turn settled with outcome %q, want the run's own "+
			"`delivered` submission", outcome)
	}
}

// settledOutcome is the outcome the record that ENDED turnID states — not one a
// segment published as it parked — waited for.
func (n *codingNode) settledOutcome(t *testing.T, turnID string) string {
	t.Helper()
	var outcome string
	waitFor(t, "the settled turn to state its outcome", func() bool {
		evs, _, err := n.engine.Backends().Store.Events().Turn(t.Context(), turnID, 0, time.Now())
		if err != nil {
			t.Fatalf("the turn's events: %v", err)
		}
		for _, ev := range evs {
			var rec struct {
				Outcome   string `json:"outcome"`
				Suspended bool   `json:"suspended"`
			}
			if ev.Type == "turn_completed" && json.Unmarshal(ev.Payload, &rec) == nil &&
				!rec.Suspended {
				outcome = rec.Outcome
				return true
			}
		}
		return false
	})
	return outcome
}

// withBoxRepo is the coding company hosting code, as
// [TestAnExecutorChecksOutPushesAndIsHeldToItsGrant] runs it: one repository,
// `web`, the coding seat's own, and the seat's code access full, so a
// checkout that names no access is given write.
func withBoxRepo(doc string) string {
	const seat = "    llm: [scripted, coder]\n"
	if !strings.Contains(doc, seat) {
		panic("the coding company names no executor chain to give code access beside")
	}
	doc = strings.Replace(doc, seat, seat+"    code: {access: full_access}\n", 1)
	return doc + `code:
  backend: gitlet
  repos:
    - name: web
      owner: {seat: swe}
`
}

// AN EXECUTOR CHECKS A REPOSITORY OUT, PUSHES IT AND IS HELD TO ITS GRANT
// (ADR-0093), end to end: the run is launched with the box's git environment
// and no repository; its model calls `code_checkout` for web over the bridge,
// the row is granted web to write, and the stand-in harness runs the answer's
// commands, commits one file and pushes by git alone. Gitlet records the push
// as the agent's, through this launch, on the seat's branch for the run, its
// commit carrying the run's trailers; once the run ends its token admits nothing.
//
// Mutations: a launch whose RunEnv sets no git variables → the clone has no
// credential and the run fails, red; code_checkout granting nothing on the
// row → the clone is refused not_granted, red; the run's token minted for
// another launch → refused run_superseded, red.
func TestAnExecutorChecksOutPushesAndIsHeldToItsGrant(t *testing.T) {
	t.Parallel()
	// THE NODE'S OWN ADDRESS, KNOWN BEFORE IT BOOTS: CREWLET_BOX_GIT_URL is
	// read once at boot, and the box dials it from the same host, so the
	// API's listener is also the box's way to Gitlet. Held from here on.
	port := holdHostPort(t)
	addr := port.addr()
	stateDir := t.TempDir()
	tokenPath := filepath.Join(stateDir, "git-token")
	release := filepath.Join(stateDir, "release")
	pushLog := filepath.Join(stateDir, "push.log")
	base := "http://" + addr + "/box/git"
	env := map[string]string{standintest.ModeEnv: standintest.ModePush, standintest.TokenEnv: tokenPath,
		standintest.ReleaseEnv: release, standintest.PushLogEnv: pushLog, sandbox.BoxGitURLVar: base}

	model := newScriptedModel(t)
	model.callOnExecute(builtin.CodeCheckoutTool, map[string]any{"repo": "web"})
	doc := withBoxRepo(sandboxCompany(t, model, stateDir))
	dir := brokertest.TempDir(t)
	n := &codingNode{node: bootCompanyIn(t, doc, model, filepath.Join(dir, "crewlet.db"),
		filepath.Join(dir, "stream"), env, &sameHost{port: port, ring: fleetRing(t)}), stateDir: stateDir}
	repo := awaitRepo(t, "web", gitlet.RepoStatusActive, n.node)
	waitFor(t, "the seat to be claimed", func() bool {
		return slices.Contains(n.engine.Node().Host().Held(), "swe")
	})
	// THE FOUNDER WHO ASKS HOLDS THEIR SEAT, with Gitlet among their apps: the
	// turn is worked for whoever woke it (ADR-0109), and a turn a person
	// without Gitlet woke checks no repository out (ADR-0110).
	employFounder(t, n.node)
	n.wakeInDirectThread(t, "swe", "the web test is failing, please fix it", codingConversation, codingThread)

	// THE ROW, WHILE THE RUN HOLDS IT: the stand-in waits for the release
	// once it has pushed.
	var run sandbox.PendingRun
	waitFor(t, "the run to check web out", func() bool {
		runs := n.activeRuns(t)
		if len(runs) != 1 || len(runs[0].Repos) != 1 {
			return false
		}
		run = runs[0]
		return true
	}, n.diagnose)
	if got := run.Repos[0]; got.Repo != "web" || got.RepoID != repo.ID || got.Access != sandbox.RepoWrite {
		t.Fatalf("the run was given %+v; want web (%s) to write", got, repo.ID)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the run to settle", func() bool { return len(n.activeRuns(t)) == 0 }, n.diagnose)

	// THE PUSH, AS GITLET RECORDED IT.
	seam, ok := engine.OperatorCode(n.engine)
	if !ok {
		t.Fatal("the node serves no code operations")
	}
	answer, err := seam.Read(t.Context(), gitlet.ReadQuery{Kind: gitlet.ReadRunPushes, Limit: 10,
		RunPushes: &gitlet.RunPushesQuery{Run: run.LaunchID, Repos: []string{repo.ID}, After: repo.Position},
		Fresh:     statelog.Freshness{Level: statelog.ReadLinearizable}})
	if err != nil {
		t.Fatalf("read the run's pushes: %v", err)
	}
	if len(answer.Pushes) != 1 {
		// WHY, IN THE FAILURE ITSELF: the stand-in's own failure — a clone,
		// a commit or a push the box's git refused — ends its run in its box,
		// whose standard error is reclaimed with it, so a case that said
		// only the count would leave the cause on a runner nobody can read.
		// What its commands said is kept outside the box ([standintest.PushLogEnv]).
		said, err := os.ReadFile(pushLog)
		if err != nil {
			said = []byte(fmt.Sprintf("(no log of the push: %v)", err))
		}
		t.Fatalf("the run is recorded as %d pushes, want its one: %+v\nthe stand-in's push said:\n%s\n"+
			"the turn settled %q; %s", len(answer.Pushes), answer.Pushes, said,
			n.settledOutcome(t, run.TurnID), n.diagnose())
	}
	push := answer.Pushes[0]
	branch := "refs/heads/" + run.Repos[0].Branch
	switch {
	case !strings.HasPrefix(branch, "refs/heads/seats/swe/run-"):
		t.Errorf("the run worked on %s; want the seat's branch for a run on no work item", branch)
	case push.Via != gitlet.ViaGit || push.ActorKind != string(gitlet.PrincipalAgent) || push.ActorSeat != "swe":
		t.Errorf("the push is recorded via %s by %s %q; want via git by the agent swe", push.Via,
			push.ActorKind, push.ActorSeat)
	case push.Run.RunID != run.LaunchID || push.Run.Harness != executor.ClaudeCodeName:
		t.Errorf("the push is recorded as run %q by %q; want this launch, %s, by %s", push.Run.RunID,
			push.Run.Harness, run.LaunchID, executor.ClaudeCodeName)
	case len(push.Commands) != 1 || push.Commands[0].Ref != branch || push.Commands[0].Result != gitlet.ResultOK:
		t.Fatalf("the push moved %+v; want %s created", push.Commands, branch)
	}

	// AND THE REVIEWER WAS TOLD WHAT THE RUN PUSHED, from that record: the
	// executor's report the resumed turn files (internal/sandbox's runReport)
	// names the branch the row created, at its commit — read by the
	// coordinator's collect through the engine's own reader of the run's push
	// rows, the first page linearizable and every later one at session from
	// its launch position — and the reviewer judges the run on that report.
	// Never the box's own report, which says "Pushed the fix." whatever it did.
	told := "Pushed to Gitlet (its push record):\n- web " + branch + " created at " +
		push.Commands[0].New[:12]
	if !n.model.sawText(told) {
		t.Errorf("no model request carried the run's push as its record names it, %q; %s", told, n.diagnose())
	}

	// THE COMMIT, READ BACK FROM GITLET, CARRIES THE RUN'S TRAILERS:
	// each asked as a literal of the pushed commit's whole message. The run
	// is named by its turn, as the executors board names it, since a turn's
	// launches are one executor's work.
	for _, trailer := range []string{"Crewlet-Seat: swe", "Crewlet-Run: " + run.TurnID,
		"Crewlet-Work-Item: none"} {
		got, err := seam.GitRead(t.Context(), gitlet.GitQuery{Kind: gitlet.GitLog, RepoID: repo.ID,
			Asker: gitlet.Principal{Kind: gitlet.PrincipalAgent, Seat: "swe"},
			Log:   &gitlet.LogQuery{Rev: push.Commands[0].New, Grep: trailer, Limit: 1}})
		if err != nil {
			t.Fatalf("read the pushed commit's history: %v", err)
		}
		if got.Log == nil || len(got.Log.Commits) != 1 || got.Log.Commits[0].OID != push.Commands[0].New {
			t.Errorf("the pushed commit %s does not carry %q", push.Commands[0].New, trailer)
		}
	}

	// AND ITS TOKEN ADMITS NOTHING ONCE THE RUN HAS ENDED.
	token, err := os.ReadFile(tokenPath)
	if err != nil || len(token) == 0 {
		t.Fatalf("the harness kept no git token (%v)", err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		base+"/web.git/info/refs?service=git-upload-pack", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("run", string(token))
	// Through the client of the server this listener is, never
	// http.DefaultClient: its pool is swept by every httptest.Server.Close in
	// the binary (internal/httpx/httpxtest).
	resp, err := n.server.Client().Do(req)
	if err != nil {
		t.Fatalf("ask with the ended run's token: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "ended") {
		t.Errorf("an ended run's token is answered %d %q; want 403 saying the run ended", resp.StatusCode, body)
	}
}

// ---------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------

func (n *codingNode) activeRuns(t *testing.T) []sandbox.PendingRun {
	t.Helper()
	runs, err := sandbox.NewCoordStore(n.engine.Backends().Fleet, n.engine.FleetTime).ListActive(t.Context())
	if err != nil {
		t.Fatalf("ListActive: %v", err)
	}
	return runs
}

func (n *codingNode) runFor(t *testing.T, status string) sandbox.PendingRun {
	t.Helper()
	for _, run := range n.activeRuns(t) {
		if run.Status == status {
			return run
		}
	}
	t.Fatalf("no run in %q", status)
	return sandbox.PendingRun{}
}

// diagnose renders everything a stalled coding turn is stuck on.
//
// Every field here is one somebody reading a CI log had to guess at: which
// state the run reached (a launching run has not suspended yet; a failed one
// was settled by a tail that could not resume it), whether its conversation
// was ever written, whether its box still exists, and how far the model got.
// It reads the DURABLE record rather than the projection, so it answers after
// the run has been settled just as well as while it is live.
func (n *codingNode) diagnose() string {
	// EVERY ROW, not ListActive. That read is the operator board's and
	// excludes `failed` and `done` by construction — which is precisely the
	// row a destroyed turn leaves behind, so a diagnostic built on it prints
	// "0 active run(s)" for the most likely stall and stops. The raw fleet
	// records are decoded here rather than widening the store's contract
	// with a list-everything a test is the only caller of.
	records, err := n.engine.Backends().Fleet.SandboxRuns(context.Background())
	if err != nil {
		return fmt.Sprintf("the run records could not be read: %v", err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "phases seen = %v; boxes on disk = %v; %d run record(s)",
		n.model.seen(), n.liveBoxesQuietly(), len(records))
	for _, record := range records {
		var run struct {
			Status       string         `json:"status"`
			SandboxID    string         `json:"sandbox_id"`
			CommandID    string         `json:"command_id"`
			Question     string         `json:"question"`
			PausedAt     time.Time      `json:"paused_at"`
			ExecuteState map[string]any `json:"execute_state"`
		}
		if err := json.Unmarshal(record.Value, &run); err != nil {
			fmt.Fprintf(&b, "\n  turn=%s <undecodable: %v>", record.Key, err)
			continue
		}
		fmt.Fprintf(&b, "\n  turn=%s status=%s sandbox=%q command=%q "+
			"execute_state_keys=%d question=%q paused_at=%s",
			record.Key, run.Status, run.SandboxID, run.CommandID,
			len(run.ExecuteState), run.Question, run.PausedAt)
	}
	return b.String()
}

// liveBoxesQuietly is [codingNode.liveBoxes] for a diagnostic, which must
// report what it finds rather than fail the test it is explaining.
func (n *codingNode) liveBoxesQuietly() []string {
	entries, err := os.ReadDir(filepath.Join(n.stateDir, "boxes"))
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// liveBoxes is what the local backend still has on disk.
func (n *codingNode) liveBoxes(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(n.stateDir, "boxes"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func countOf(list []string, want string) int {
	n := 0
	for _, s := range list {
		if s == want {
			n++
		}
	}
	return n
}

// collectedARun reports whether a phase record names the run it collected —
// the harness that did the work or the box it ran in — which only the executor's
// record that collected one does.
func collectedARun(rec map[string]any) bool {
	agent, _ := rec["harness"].(string)
	box, _ := rec["sandbox_id"].(string)
	return agent != "" || box != ""
}

// The board an operator looks at when a run needs somebody.
//
// The DURABLE record, over the same query channel every other read uses: a run
// parked on a question waits days, and the live projection sweeps long before
// that — so the states that most need a person were the ones least likely to
// be on screen.
func TestAParkedRunReachesTheBoardAnOperatorReads(t *testing.T) {
	t.Parallel()
	n := startCoding(t, standintest.ModeAsk)
	waitFor(t, "the seat to be claimed", func() bool {
		return slices.Contains(n.engine.Node().Host().Held(), "swe")
	})
	n.wake(t, "swe", "the api test is flaking, please fix it")

	waitFor(t, "the parked run to reach the board", func() bool {
		for _, row := range n.board(t) {
			if row["status"] == sandbox.StatusAwaiting {
				return true
			}
		}
		return false
	})
	var parked map[string]any
	for _, row := range n.board(t) {
		if row["status"] == sandbox.StatusAwaiting {
			parked = row
		}
	}
	if parked["question"] != standintest.Question {
		t.Fatalf("question = %v", parked["question"])
	}
	if parked["agent_handle"] != "swe" || parked["harness"] != "claude-code" {
		t.Fatalf("row = %v", parked)
	}
	if parked["box_exists"] != true || parked["paused_at"] == "" {
		t.Fatalf("the held snapshot is invisible, so nobody can see what is being paid for: %v", parked)
	}
	// The parked turn's state is by far the largest column in the row — the
	// context the turn froze at its start among it — and every prompt built
	// from it is already reachable through the event store.
	if _, leaked := parked["execute_state"]; leaked {
		t.Fatal("execute_state reached a board that renders one line per run")
	}
}

// board reads the executors answer over the query surface, exactly as the
// dashboard does.
func (n *codingNode) board(t *testing.T) []map[string]any {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		n.server.URL+"/query/executors", nil)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	res, err := n.server.Client().Do(present(req))
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /query/executors = %d", res.StatusCode)
	}
	var payload struct {
		Runs []map[string]any `json:"runs"`
	}
	if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return payload.Runs
}

// THE RESTART LEG of the gate. An executor outlives the engine that started
// it, so the state that matters is the row: a fresh process picks the run up
// on the seat's next claim, drives it to completion, and re-enters the SAME
// turn the dead process parked.
//
// AND THE RUN KEEPS ITS TOOLS. The box goes on dialing the URL it was handed,
// on the node's own address, and the process now listening there never opened
// its session: it rebuilds it from the run's park under the token the box
// holds, and the run's submission — made after the restart, as a real harness's
// last call is — lands on the row and decides the turn's outcome. Refused, the
// run that did its work was rescued as `incomplete`.
func TestAnEngineRestartMidRunStillFinishesTheSameTurn(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	// THE JOB RUNS UNTIL THIS FILE APPEARS. The restart has to happen while
	// it is still running, and how long a second engine takes to boot is a
	// property of the machine rather than of the design.
	release := filepath.Join(t.TempDir(), "release")
	env := map[string]string{standintest.ModeEnv: standintest.ModeHeld, standintest.ReleaseEnv: release}

	// ONE store and ONE stream directory across both processes, which is
	// what makes this a restart rather than a fresh company.
	dir := brokertest.TempDir(t)
	dbPath := filepath.Join(dir, "crewlet.db")
	streamDir := filepath.Join(dir, "stream")

	model := newScriptedModel(t)
	// ONE RUN AT A TIME, so the recovered run alone fills the seat and its
	// recount is read off the hold.
	doc := oneRunAtATime(t, sandboxCompany(t, model, stateDir))

	host := &sameHost{port: holdHostPort(t), ring: fleetRing(t)}
	first := bootCompanyIn(t, doc, model, dbPath, streamDir, env, host)
	firstNode := &codingNode{node: first, stateDir: stateDir}
	waitFor(t, "the seat to be claimed", func() bool {
		return slices.Contains(first.engine.Node().Host().Held(), "swe")
	})
	first.wake(t, "swe", "the api test is flaking, please fix it")

	// The run is launched and its conversation persisted — the two facts
	// the restart depends on.
	waitFor(t, "the run to be recorded with its conversation", func() bool {
		for _, run := range firstNode.activeRuns(t) {
			if run.Status == sandbox.StatusRunning && len(run.ExecuteState) > 0 {
				return true
			}
		}
		return false
	})
	launched := firstNode.runFor(t, sandbox.StatusRunning)

	// The engine goes away with the job still running. Its box does NOT: a
	// detached run is reparented to init and keeps going, which is the
	// whole reason the row exists. ITS CHAT HUB GOES FIRST, as the process
	// stops it: the engine's teardown closes the broker the hub answers on,
	// and a hub left running would be answering over a stopped engine for
	// the rest of the case.
	first.chat.Stop(context.Background())
	first.engine.Stop(context.Background())
	// AND ITS SERVER WITH IT, so the next process serves the same address:
	// the run's box was handed a URL on it, as a node restarted on its own
	// api.port is dialled at the address it had.
	first.server.Close()

	second := bootCompanyIn(t, doc, model, dbPath, streamDir, env, host)
	secondNode := &codingNode{node: second, stateDir: stateDir}
	waitFor(t, "the new engine to claim the seat", func() bool {
		return slices.Contains(second.engine.Node().Host().Held(), "swe")
	})
	// Recovery re-marked the seat busy from the row, so its mail is parked
	// rather than starting a second turn beside the running job.
	waitFor(t, "the recovered run to park the seat", func() bool {
		return second.engine.SeatHeldBySandbox("swe")
	})

	// The job may finish now: the restart happened while it was running,
	// which is the whole staging this case needed.
	if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
		t.Fatalf("release the held agent: %v", err)
	}

	// And it drives the same run to completion, re-entering the turn the
	// dead process parked: the run it collects is the one that process
	// launched, and the turn is reviewed once.
	waitFor(t, "the recovered run to resume its turn", func() bool {
		return slices.Contains(model.seen(), "review")
	}, secondNode.diagnose)
	waitFor(t, "the recovered run to settle", func() bool {
		return len(secondNode.activeRuns(t)) == 0
	})
	if got := countOf(model.seen(), "review"); got != 1 {
		t.Fatalf("the turn was reviewed %d times across the restart; the resume must "+
			"re-enter the one turn. phases = %v", got, model.seen())
	}
	var collected string
	waitFor(t, "the resumed phase's record to name the launch it collected", func() bool {
		rows, _, err := second.engine.Backends().Store.Events().Phases(t.Context(), "", 60, 0, nil, time.Now())
		if err != nil {
			t.Fatalf("phases: %v", err)
		}
		for _, row := range rows {
			var rec map[string]any
			if json.Unmarshal(row.Payload, &rec) == nil && rec["phase"] == "execute" &&
				collectedARun(rec) {
				collected, _ = rec["launch_id"].(string)
				return true
			}
		}
		return false
	})
	if collected != launched.LaunchID {
		t.Errorf("the resumed turn collected launch %q, want %q — the one the dead "+
			"process started", collected, launched.LaunchID)
	}
	// THE SUBMISSION THE RUN MADE AFTER THE RESTART decided the turn: its
	// outcome, not the engine's `incomplete` rescue of a run that said
	// nothing.
	if outcome := secondNode.settledOutcome(t, launched.TurnID); outcome != standintest.HeldOutcome {
		t.Errorf("the turn settled with outcome %q, want the %q the run submitted over "+
			"its bridge after the restart", outcome, standintest.HeldOutcome)
	}
}

// THE CONTAINER LEG. Same protocol, real host isolation — and the mode whose
// in-box paths match a remote backend's, so a path a step or a brief names
// under the home reads the same in both. (A setup FILE at a system path is
// refused here exactly as in `direct`: a container box writes files only
// under its home mount.)
//
// Skipped where no container runtime is usable rather than dropped: it is the
// half of the gate a workstation cannot always run, and a suite that quietly
// tested only the easy mode would report a gate it had not met.
func TestTheContainerModeRunsTheSameProtocol(t *testing.T) {
	t.Parallel()
	runtime := usableContainerRuntime(t)
	if runtime == "" {
		t.Skip("no usable container runtime; the direct mode covers the protocol here")
	}
	image := sandboxImage()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{
		Placement: sandbox.Container, StateDir: t.TempDir(),
		Image: image, Runtime: filepath.Base(runtime),
	})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { box.Close(context.Background()) })

	// The in-box home matches a remote backend's, which is what makes a
	// setup step written for one work on the other.
	if box.Home() != sandbox.DefaultHome {
		t.Fatalf("home = %q, want %q", box.Home(), sandbox.DefaultHome)
	}
	runner := executor.NewClaudeCode()
	if err := runner.Install(t.Context(), box); err != nil {
		t.Fatalf("Install: %v", err)
	}
	p := executor.PathsFor(box)

	// A file written from the host side of the mount is visible inside.
	if err := box.WriteFile(t.Context(), p.WorkDir()+"/probe", []byte("hello")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	res, err := box.Exec(t.Context(), "cat "+p.WorkDir()+"/probe", sandbox.ExecOptions{})
	if err != nil || res.ExitCode != 0 || !strings.Contains(res.Stdout, "hello") {
		t.Fatalf("Exec = %+v, %v", res, err)
	}
}

// A KEPT CONTAINER OUTLIVES THE ENGINE THAT KEPT IT, on a real runtime: the next
// engine on the host shares only the box root with the last, reads the box's
// record there and starts the very container again, so what its turn wrote in its
// home is there and what it wrote outside, in the container's own layer, too.
//
// Mutation: keep the record off the box root, and the second engine lists none.
func TestAKeptContainerOutlivesItsEngine(t *testing.T) {
	t.Parallel()
	runtime := usableContainerRuntime(t)
	if runtime == "" {
		t.Skip("no usable container runtime; internal/sandbox proves the restart on a stand-in one")
	}
	root := t.TempDir()
	// boot is an engine process's own view of the host: its cell and its record.
	boot := func() (*sandbox.Local, *sandbox.KeptFiles) {
		local, err := sandbox.NewLocal(sandbox.LocalOptions{
			Placement: sandbox.Container, StateDir: root,
			Image: sandboxImage(), Runtime: filepath.Base(runtime),
		})
		if err != nil {
			t.Fatalf("NewLocal: %v", err)
		}
		files, err := sandbox.NewKeptFiles(root)
		if err != nil {
			t.Fatalf("NewKeptFiles: %v", err)
		}
		return local, files
	}

	local, files := boot()
	box, _, err := local.CreateProvisioned(t.Context(), sandbox.Spec{TurnID: "turn-1"}, nil)
	if err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	t.Cleanup(func() { box.Close(context.Background()) })
	if res, err := box.Exec(t.Context(), "echo home > $HOME/work && echo layer > /tmp/work",
		sandbox.ExecOptions{}); err != nil || res.ExitCode != 0 {
		t.Fatalf("Exec = %+v, %v", res, err)
	}
	facts, err := local.KeepBox(t.Context(), box.ID(), nil)
	if err != nil {
		t.Fatalf("KeepBox: %v", err)
	}
	if err := files.Keep(t.Context(), sandbox.KeptBox{Box: box.ID(), Turn: "turn-1", Placement: sandbox.Container,
		ImageID: facts.ImageID, SetupKey: facts.SetupKey, Bytes: facts.Bytes, KeptAt: time.Now().UTC()}); err != nil {
		t.Fatalf("Keep: %v", err)
	}

	local, files = boot()
	records, err := files.List(t.Context())
	if err != nil || len(records) != 1 || records[0].Box != box.ID() {
		t.Fatalf("the next engine reads %+v, %v; want the kept box's record", records, err)
	}
	if lost, err := files.Take(t.Context(), box.ID(), "turn-1", "turn-2"); err != nil || lost != "" {
		t.Fatalf("Take = %q, %v", lost, err)
	}
	taken, outcome, err := local.TakeBox(t.Context(), records[0], sandbox.Spec{TurnID: "turn-2"})
	if err != nil || outcome != executorkeep.BoxInPlace {
		t.Fatalf("TakeBox = %q, %v; want the box in place", outcome, err)
	}
	res, err := taken.Exec(t.Context(), "cat $HOME/work /tmp/work", sandbox.ExecOptions{})
	if err != nil || res.ExitCode != 0 || res.Stdout != "home\nlayer\n" {
		t.Errorf("the kept container holds %+v, %v; want the turn's work in its home and its layer", res, err)
	}
}

// usableContainerRuntime returns a runtime that can actually start a
// container, or "". Present-on-PATH is not enough: a daemon can be installed
// and unreachable, which is the ordinary case in a container-in-container CI.
// sandboxImage is the image the container legs run their boxes from.
func sandboxImage() string {
	if image := os.Getenv("CREWLET_TEST_SANDBOX_IMAGE"); image != "" {
		return image
	}
	// PINNED, like every image docker-compose.yml names. `alpine:3` is a
	// floating tag, and CLAUDE.md's rule against those is not about
	// tidiness: a green run under one is a claim about a build nobody can
	// name afterwards, and the day the tag moves this gate's subject
	// changes with no commit to point at. 3.24.1 is the version `3`
	// resolves to today (Docker Hub puts 3, 3.24, 3.24.1 and latest on one
	// digest); nothing bumps a literal in Go source, so a failure here that
	// names the image IS the bump signal.
	return "alpine:3.24.1"
}

func usableContainerRuntime(t *testing.T) string {
	t.Helper()
	found, err := sandbox.ResolveContainerRuntime("auto")
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, found, "info").Run(); err != nil {
		return ""
	}
	return found
}

// THE RESEED LEG. A person can take days, and a paused box is held and paid
// for the whole time — so the reaper reclaims it past its TTL. The run is NOT
// over: the answer can still arrive, and the work re-seeds from the branch the
// agent pushed, which was always the durable half.
func TestAnExpiredPauseReclaimsTheBoxAndLeavesTheRunWaiting(t *testing.T) {
	t.Parallel()
	n := startCodingWithPause(t, standintest.ModeAsk, 1)
	waitFor(t, "the seat to be claimed", func() bool {
		return slices.Contains(n.engine.Node().Host().Held(), "swe")
	})
	// THE FOUNDER WHO ASKS AND ANSWERS HOLDS THEIR SEAT, as in
	// TestAnExecutorThatAsksAQuestionParksAndResumesOnTheAnswer.
	employFounder(t, n.node)
	// ON A CONVERSATION, which is what a person's answer is matched on.
	n.wakeInConversation(t, "swe", "the api test is flaking, please fix it", codingConversation)

	waitFor(t, "the run to park with its box held", func() bool {
		for _, run := range n.activeRuns(t) {
			if run.Status == sandbox.StatusAwaiting && run.SandboxID != "" {
				return true
			}
		}
		return false
	})

	// Past the TTL, the reaper takes the box and the run moves to reseed.
	waitFor(t, "the pause to expire", func() bool {
		for _, run := range n.activeRuns(t) {
			if run.Status == sandbox.StatusReseed {
				return true
			}
		}
		return false
	})
	reseeded := n.runFor(t, sandbox.StatusReseed)
	if reseeded.SandboxID != "" {
		t.Fatalf("the row still names a box that was reclaimed: %q", reseeded.SandboxID)
	}
	if reseeded.Question == "" {
		t.Fatal("the question was lost, so the answer has nothing to match")
	}
	// The run is still on the board, still answerable — which is the whole
	// point: a reseed used to look exactly like work that had finished.
	found := false
	for _, row := range n.board(t) {
		if row["status"] == sandbox.StatusReseed {
			found = true
			if row["box_exists"] != false {
				t.Fatalf("the board claims a box that is gone: %v", row)
			}
		}
	}
	if !found {
		t.Fatal("a reseeded run has no surface, so nobody knows it is waiting")
	}
	// And the box really is gone from disk, not merely forgotten.
	waitFor(t, "the box to be removed", func() bool { return len(n.liveBoxes(t)) == 0 })

	// THE ANSWER STILL CARRIES THE RUN ON — fresh, since the session it
	// asked from went with its box: a new conversation, in a new box, told
	// the question it asked and the person's answer, which then does the
	// work and submits it.
	n.wakeInConversation(t, "swe", "target main, please", codingConversation)
	waitFor(t, "the answered run to settle", func() bool {
		return len(n.activeRuns(t)) == 0
	}, n.diagnose)
	argv := strings.Join(n.agentArgv(t), "\n")
	if strings.Contains(argv, "--resume") {
		t.Fatalf("a run whose box was reclaimed resumed a session that went with it: %s", argv)
	}
	brief := n.agentBrief(t)
	for _, want := range []string{standintest.Question, "target main, please"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("the fresh run was not told %q: its prompt = %q", want, brief)
		}
	}
	if outcome := n.settledOutcome(t, reseeded.TurnID); outcome != "delivered" {
		t.Fatalf("the answered turn settled with outcome %q, want the fresh run's own "+
			"`delivered` submission", outcome)
	}
}

// startCodingWithPause stands a node up whose paused boxes expire after
// pauseTTL seconds, so a test can watch the reaper without waiting half an
// hour for the production value.
func startCodingWithPause(t *testing.T, mode string, pauseTTL int) *codingNode {
	t.Helper()
	stateDir := t.TempDir()

	model := newScriptedModel(t)
	doc := strings.Replace(
		sandboxCompany(t, model, stateDir),
		"default_pause_ttl_seconds: 1800",
		fmt.Sprintf("default_pause_ttl_seconds: %d", pauseTTL), 1)
	argv := filepath.Join(stateDir, "argv.txt")
	n := bootCompany(t, doc, model, map[string]string{standintest.ModeEnv: mode, standintest.ArgvEnv: argv})
	return &codingNode{node: n, stateDir: stateDir, argvPath: argv}
}
