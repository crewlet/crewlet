package e2e

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/opkey"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/e2e/standintest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// stepsTaken is every step the stand-in's harness let through.
func (n *codingNode) stepsTaken(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(standintest.StepsTaken(n.argvPath))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("reading the steps the run took: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

// A STEP A RUN'S HARNESS ASKS ABOUT IS TAKEN ONCE A PERSON ALLOWS IT, end to end. The
// harness asks over the run's bridge as it would at its terminal and is told no; the run
// parks; the board the Inbox reads carries the step with its three answers and recommends
// none; a person allows it once by a press; and the run carries on in its own session,
// told to make its call again, which is let through once.
//
// Mutations, each red: leave the prompt's tool off the job's wiring; carry the run on
// without what its person allowed; tell it its own question was answered.
func TestAStepAHarnessAsksAboutIsTakenOnceAPersonAllowsIt(t *testing.T) {
	t.Parallel()
	n := startCoding(t, standintest.ModePrompt)
	parked := n.parkedOnItsHarness(t, "publish the web package")
	if took := n.stepsTaken(t); len(took) != 0 {
		t.Fatalf("the run took %q before anybody allowed it", took)
	}

	// THE INBOX'S SOURCE says the step as a decision with nothing recommended.
	row := n.boardRow(t, parked.TurnID)
	d, _ := row["decision"].(map[string]any)
	offered, _ := d["options"].([]any)
	var options []string
	for _, o := range offered {
		option, _ := o.(map[string]any)
		id, _ := option["id"].(string)
		options = append(options, id)
	}
	if want := []string{sandbox.PromptOnce, sandbox.PromptEach, sandbox.PromptDeny}; !slices.Equal(options, want) ||
		row["question"] != "May swe run `"+standintest.PromptedStep+"`?" {
		t.Fatalf("the board carries %v, want the step with the answers %v", row, want)
	}
	if recommended, _ := d["recommended"].(string); recommended != "" {
		t.Errorf("the board recommends %q, and the engine asks for the harness with no view of its own", recommended)
	}

	brief := n.answered(t, parked, map[string]any{"choice": sandbox.PromptOnce})
	if !strings.Contains(brief, "stopped until a person answered") ||
		!strings.Contains(brief, "make the same call again") {
		t.Fatalf("the resumed run was not told to take its step: its prompt = %q", brief)
	}
	if took := n.stepsTaken(t); !slices.Equal(took, []string{standintest.PromptedStep}) {
		t.Fatalf("the run took %q, want the step it was allowed, once", took)
	}
}

// QUESTIONS A RUN'S AGENT ASKS THROUGH ITS HARNESS ARE ANSWERED TOGETHER, end to end. They
// are handed over as at its terminal, and the run parks; the board the Inbox reads carries
// each with its options and what its agent recommends; a person answers one with an option
// and the other with two and words; and the run carries on in its own session, told each by
// its question's number.
//
// Mutations, each red: leave the questions off the run's row or off the board; carry the
// run on without its second answer.
func TestQuestionsARunsHarnessAsksAreAnsweredTogether(t *testing.T) {
	t.Parallel()
	n := startCoding(t, standintest.ModeQuestions)
	parked := n.parkedOnItsHarness(t, "set the new service up")

	row := n.boardRow(t, parked.TurnID)
	raw, err := json.Marshal(row["questions"])
	if err != nil {
		t.Fatal(err)
	}
	var asked []decision.Question
	if err := json.Unmarshal(raw, &asked); err != nil {
		t.Fatalf("the board carries questions no reader takes: %v: %s", err, raw)
	}
	if len(asked) != 2 || row["question"] != "2 questions: Database, Checks" || row["decision"] != nil {
		t.Fatalf("the board carries %v, want both questions, named in a line", row)
	}
	database, checks := asked[0], asked[1]
	if !slices.Equal(database.Recommended, []string{database.Options[0].ID}) || database.Options[0].Label != "Postgres" ||
		database.Multiple || !checks.Multiple || len(checks.Options) != 3 {
		t.Fatalf("the board carries %+v, want each question as its agent put it", asked)
	}

	brief := n.answered(t, parked, map[string]any{"answers": []map[string]any{
		{"question": checks.ID, "options": []string{checks.Options[0].ID, checks.Options[2].ID}, "words": "The scan weekly."},
		{"question": database.ID, "options": []string{database.Options[1].ID}},
	}})
	for _, want := range []string{"2 of 2 questions.", "1. Chosen option: SQLite", "2. Chosen options: Lint; Scan",
		"The scan weekly."} {
		if !strings.Contains(brief, want) {
			t.Errorf("the resumed run was not told %q: its prompt = %q", want, brief)
		}
	}
}

// parkedOnItsHarness is the swe seat's run on task once it is parked on what its harness
// asked a person.
func (n *codingNode) parkedOnItsHarness(t *testing.T, task string) sandbox.PendingRun {
	t.Helper()
	waitFor(t, "the seat to be claimed", func() bool {
		return slices.Contains(n.engine.Node().Host().Held(), "swe")
	})
	n.wakeInConversation(t, "swe", task, codingConversation)
	waitFor(t, "the run to park on its harness's prompt", func() bool {
		for _, run := range n.activeRuns(t) {
			if run.Status == sandbox.StatusAwaiting && run.HarnessPrompt != nil {
				return true
			}
		}
		return false
	}, n.diagnose)
	return n.runFor(t, sandbox.StatusAwaiting)
}

// answered answers parked with given, as the Inbox does, and is what the run carrying it on
// in its own session was told, once that delivered.
func (n *codingNode) answered(t *testing.T, parked sandbox.PendingRun, given map[string]any) string {
	t.Helper()
	args := map[string]any{"turn_id": parked.TurnID, "launch_id": parked.LaunchID}
	maps.Copy(args, given)
	status, raw := bearer(t, n.node, http.MethodPost, "/operator/act/"+builtin.AnswerExecutorTool,
		map[string]any{"args": args}, map[string]string{opkey.Header: uuid.Must(uuid.NewV7()).String()})
	if status != http.StatusOK {
		t.Fatalf("POST /operator/act/%s answered %d: %s", builtin.AnswerExecutorTool, status, raw)
	}
	waitFor(t, "the answered run to settle", func() bool {
		return len(n.activeRuns(t)) == 0
	}, n.diagnose)
	if argv := n.agentArgv(t); !slices.Contains(argv, "--resume") {
		t.Fatalf("the answered run was not resumed in its own session: argv = %v", argv)
	}
	if outcome := n.settledOutcome(t, parked.TurnID); outcome != "delivered" {
		t.Fatalf("the answered turn settled with outcome %q, want the run's own `delivered` submission", outcome)
	}
	return n.agentBrief(t)
}
