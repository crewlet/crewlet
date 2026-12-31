package executor

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
)

// kimiUnheard is what the driver says of a run whose events it cannot hear.
const kimiUnheard = "crewlet: the session's events could not be subscribed"

// kimiDriverCases is every case that runs the driver by [kimiDriverRun].
var kimiDriverCases = []func(*testing.T){
	TestACappedHeldKimiRunSaysWhatItsCapLeaves,
	TestAContinuedKimiSessionIsRenewedByItsBindAndReportsNothing,
	TestAHandAHookKeepsNeverEndsAKimiRun,
	TestAHeldKimiRunAsksBesideAnEndItsAgentIsNotTold,
	TestAHeldKimiRunAsksTheEngineAndEndsOnItsWord,
	TestAHeldKimiRunEndsAsASubAgentSpendsItsCap,
	TestAHeldKimiRunSaysWhichTurnStartedItsWork,
	TestAHeldKimiRunStopsEverySubAgentItReported,
	TestAHookThatKeepsTheEnginesNoteFromAKimiRunEndsIt,
	TestAKimiCloneDuringATurnKimiOpenedIsPostedAsAPrompt,
	TestAKimiFiringInFlightAtIdleIsHandedOverBeforeTheRunEnds,
	TestAKimiHoldNoteIsReadByItsTurnWhateverItsPostAnswered,
	TestAKimiHoldNoteQueuedBehindAKimiTurnIsNotLost,
	TestAKimiHoldNoteStillQueuedAtTheEndIsWithdrawn,
	TestAKimiNoteDuringATurnKimiOpenedWaitsForIt,
	TestAKimiNoteWhileKimisOwnPromptIsActiveIsQueued,
	TestAKimiRunAskedToEndWaitsForNoSocket,
	TestAKimiRunCountsWhatOnlyARecordOrASubAgentShowsAsItWorks,
	TestAKimiRunEndsWhereKimiDeniesItsOwnTool,
	TestAKimiRunFinishesItsLastAllowedRequest,
	TestAKimiRunGoesOnWhereAHookKeepsAPersonsNoteFromTheModel,
	TestAKimiRunHandsACheckoutAtTheMainLoopsToolCalls,
	TestAKimiRunHearsItsEventsOnceARefusedSocketOpens,
	TestAKimiRunHeldByASubAgentEndsOnRequest,
	TestAKimiRunIsHeldToItsTurnCapAcrossAGoalsTurns,
	TestAKimiRunIsOverThoughAShellStillRuns,
	TestAKimiRunRefusesTheEnginesNoteOnceItsRequestsAreSpent,
	TestAKimiRunSaysHowManySubAgentsItsCapStopped,
	TestAKimiRunShortOfRequestsIsHandedNoCheckout,
	TestAKimiRunShortOfRequestsTakesNoTurnOnWorkThatEnded,
	TestAKimiRunTheEngineEndedIsAsItsAgentLeftIt,
	TestAKimiRunTheEngineEndedIsHandedNoCheckout,
	TestAKimiRunWaitsForAServerAsLongAsKimiDoes,
	TestAKimiRunWithdrawsANoteStillQueuedAtItsCap,
	TestAKimiRunWorksOnWhereItsEventsCannotBeHeard,
	TestAKimiRunsCapIsKimisWithinOneTurnAndTheDriversAcrossTurns,
	TestAKimiShellItsServerLeftIsEndedAndNamed,
	TestAKimiShellThatKeepsASubAgentsAnswerBackIsEnded,
	TestAKimiSteerThatLostTheRaceIsSaid,
	TestAKimiStepsEndSaidLateCutsNoStepAfterIt,
	TestAKimiSubAgentFinishesTheLastAllowedRequest,
	TestAKimiSubAgentHoldsNoRunPastItsTurnCap,
	TestAKimiTurnAfterTheEnginesEndIsCutAtTheCap,
	TestAPersonsNoteIsNeverSteeredIntoARefusedKimiTurn,
	TestARefusedKimiTurnIsNoneOfTheRuns,
	TestATurnKimiOpensOnceTheRunIsOverIsRefused,
	TestKimisDriverWatchAndCollectionCountAlike,
	TestTheKimiDriverEndsOnRequestByCancellingTheTurn,
	TestTheKimiDriverMarksALostRequestOfAnyAgent,
	TestTheKimiDriverPrintsTheUpdateThatSaysWhatACallWasGiven,
	TestTheKimiDriverReportsOnceAndSteersEachNoteUnderItsInboxID,
	TestTheKimiDriverWaitsOutAPromptStillActiveAtIdle,
	TestTheKimiGuardRefusesARunARepositoryDisplacesTheServersOf,
	TestWhatAKimiRunIsRefusedGoesWithEveryPrompt,
}

// THE DRIVER HOLDS ON THE NODE A BOX CARRIES, the floor's, as on the machine's
// own: the two differ in what they say of a socket never opened, and a run on
// the floor waited for ever there while every case passed on a newer Node.
//
// Mutation: drop a case from the roster, or settle an attempt on `close` alone.
func TestTheKimiDriversCasesHoldOnTheFloorNode(t *testing.T) {
	files, err := filepath.Glob("*_internal_test.go")
	if err != nil {
		t.Fatal(err)
	}
	var run []string
	for _, name := range files {
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !strings.HasPrefix(fn.Name.Name, "Test") {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && (id.Name == "kimiDriverRun" || id.Name == "kimiPlayed") && !slices.Contains(run, fn.Name.Name) {
					run = append(run, fn.Name.Name)
				}
				return true
			})
		}
	}
	slices.Sort(run)
	cases := map[string]func(*testing.T){}
	for _, run := range kimiDriverCases {
		name := runtime.FuncForPC(reflect.ValueOf(run).Pointer()).Name()
		cases[name[strings.LastIndex(name, ".")+1:]] = run
	}
	names := slices.Sorted(maps.Keys(cases))
	if !slices.Equal(run, names) {
		t.Fatalf("kimiDriverCases names\n%q\nand the cases that run the driver are\n%q", names, run)
	}

	t.Setenv("PATH", filepath.Dir(boxhelpertest.Floor(t))+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, name := range names {
		t.Run(name, cases[name])
	}
}

// A RUN WORKS ON WHERE ITS EVENTS CANNOT BE HEARD, saying so: its live view is
// what it loses. A socket refused is told at once, and one never answered is
// waited for no longer than any call.
//
// Mutation: settle on `close` alone (the floor's Node), or drop the bound.
func TestAKimiRunWorksOnWhereItsEventsCannotBeHeard(t *testing.T) {
	for name, probe := range map[string]*kimiProbe{
		"refused":        {},
		"never answered": {unanswered: true, callBoundMs: 3_000},
	} {
		t.Run(name, func(t *testing.T) {
			probe.t, probe.idle = t, make(chan struct{}, 1)
			probe.idle <- struct{}{}
			cmd, stdout := kimiDriverRun(t, probe, "")
			if code := kimiDriverEnds(t, cmd); code != 0 {
				t.Fatalf("the driver exited %d, want 0:\n%s%s", code, stdout, &probe.stderr)
			}
			probe.mu.Lock()
			defer probe.mu.Unlock()
			if probe.brief == "" {
				t.Errorf("calls = %q, want the brief posted", probe.calls)
			}
			if got := strings.Count(probe.stderr.String(), kimiUnheard); got != 1 {
				t.Errorf("the driver said %d times that its events are not heard, want once:\n%s", got, &probe.stderr)
			}
		})
	}
}

// A SOCKET REFUSED IS DIALLED AGAIN, and the run's events are heard from there.
//
// Mutation: settle a failed attempt without dialling again.
func TestAKimiRunHearsItsEventsOnceARefusedSocketOpens(t *testing.T) {
	const event = `{"type":"turn.started","turn_id":"t_1","agent_id":"main"}`
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 1), idleWhenSent: true, refusals: 1, events: []string{event}}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s%s", code, stdout, &probe.stderr)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if probe.dials != 2 {
		t.Errorf("the driver dialled its socket %d times, want the one refused and one more", probe.dials)
	}
	if !strings.Contains(stdout.String(), event) {
		t.Errorf("the run's stream lacks the event sent after:\n%s", stdout)
	}
}

// AN ASKED END WAITS FOR NO SOCKET: the script kills a driver still waiting
// five seconds on, its server not stopped. The bound of a call is past the
// case's own here, so only the ask ends the wait.
//
// Mutation: leave the ask out of the wait, or go on to the brief after it.
func TestAKimiRunAskedToEndWaitsForNoSocket(t *testing.T) {
	probe := &kimiProbe{t: t, idle: make(chan struct{}), unanswered: true, callBoundMs: 600_000}
	cmd, stdout := kimiDriverRun(t, probe, "")
	<-probe.dialled
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if code := kimiDriverEnds(t, cmd); code != 143 {
		t.Fatalf("the driver exited %d, want 143:\n%s%s", code, stdout, &probe.stderr)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if probe.brief != "" || !slices.Contains(probe.calls, "shutdown") {
		t.Errorf("calls = %q, want the server stopped and no brief posted", probe.calls)
	}
	if strings.Contains(probe.stderr.String(), kimiUnheard) {
		t.Errorf("an asked end says the live view stays empty:\n%s", &probe.stderr)
	}
}
