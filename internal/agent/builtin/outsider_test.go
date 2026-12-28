package builtin_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/tools/toolargs"
)

// outsider is somebody outside the company who wrote an agent an email.
var outsider = types.OutsiderOf(uuid.MustParse("7d9f2c1e-0b34-4a55-9c11-6f3b2ad01e77"))

// outsidersTurns is what makes a turn an outsider's: their email started it, or a
// colleague handed their work on, by what a turn of that sort holds.
var outsidersTurns = map[string]func(*turnctx.Turn){
	"their email started it": func(turn *turnctx.Turn) {
		turn.WorkingFor = outsider
		turn.Senders = []types.CanonicalIdentity{{ExternalID: "bob@example.com", Platform: types.EmailSource,
			DisplayName: "Bob"}}
	},
	"a colleague handed it on": func(turn *turnctx.Turn) {
		turn.WorkingFor, turn.Requester = outsider, "agent-ceo"
		turn.Senders = []types.CanonicalIdentity{{Handle: "agent-ceo"}}
	},
}

// NO FAMILY OF TOOLS HOLDS AN OUTSIDER'S TURN BACK. Each family that decides something
// for whoever its turn works for answers it as the agent's own turn: the code reads and
// writes under no ceiling, a checkout to write, the deployment's health, the atlas, an
// artifact shared with the agent alone, a folder, a withdrawal. And what each writes is
// made for that outsider.
//
// Mutation: compare a ceiling's kind with CeilingNone in any one of them, and its
// subtest goes red.
func TestNoFamilyOfToolsHoldsAnOutsidersTurnBack(t *testing.T) {
	t.Parallel()
	for name, theirs := range outsidersTurns {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run("code reads", func(t *testing.T) {
				host, turn := newGitletHost(), codeTurn(t)
				theirs(turn)
				everyCodeQuestion(t, codeRegistry(t, codeDeps(host)), turn)
				readsFor(t, host, "")
			})
			t.Run("code writes", func(t *testing.T) { codeWritesForAnOutsider(t, theirs) })
			t.Run("a checkout to write", func(t *testing.T) {
				turn := launchTurn(t)
				theirs(turn)
				got, err := codeDeps(newGitletHost()).ResolveRunRepos(t.Context(), turn,
					[]builtin.RepoRequest{{Repo: "site", Branch: "main", Access: "write"}}, charted)
				if err != nil || len(got.Repos) != 1 || got.Repos[0].Access != sandbox.RepoWrite || got.Ceiling != "" ||
					!reflect.DeepEqual(got.WorkingFor, outsider) {
					t.Errorf("the run is given %+v under ceiling %q for %+v (%v), want main to write, under none, for the "+
						"outsider", got.Repos, got.Ceiling, got.WorkingFor, err)
				}
			})
			t.Run("the deployment's health", func(t *testing.T) {
				o, chart := healthChart(t)
				backend := heldBackend()
				node(t, backend, "node-a", nil, nil)
				turn := &turnctx.Turn{RunID: "run-1", WorkKey: "wk-1", Seat: o.AgentSeatByHandle("sre"), Org: o,
					Lookups: turnctx.NewLookups()}
				theirs(turn)
				tool := seatHealthTools(t, healthFleet(backend, chart), chart)[builtin.FleetHealthTool]
				got, err := tool.(tools.SeatCallable).CallForTurn(asSeat("sre"), turn, nil)
				if err != nil {
					t.Fatal(err)
				}
				if nodes, _ := healthAnswer(t, got)["nodes"].([]any); len(nodes) != 1 {
					t.Errorf("answered %d nodes, want the one live node", len(nodes))
				}
			})
			t.Run("the atlas", func(t *testing.T) {
				r := newRecordRig(t)
				turn := r.turn("run-1")
				theirs(turn)
				sawOnWeb1(turn, dockerPS)
				if got := r.call(builtin.AtlasRecordTool, turn, ordersDB()); got.Failed || len(r.ledger.by("sre")) == 0 {
					t.Errorf("the turn recorded nothing: %s", got.Output)
				}
			})
			t.Run("artifacts and folders", func(t *testing.T) {
				r, _ := folderRig(t)
				turn := turnFor(t, "agent-cto")
				theirs(turn)
				own := r.f.seed("agent-ceo", iam.ActorAgent, ceo,
					[]artifacts.Share{shareWith("agent-cto", artifacts.RoleViewer)}, [2]string{"index.html", "shared"})
				for _, call := range []struct {
					tool string
					args map[string]any
					says string
				}{
					{builtin.GetArtifactTool, map[string]any{"artifact": own.ID.String()}, "shared"},
					{builtin.ListArtifactsTool, map[string]any{"prefix": "Marketing/"}, "contents"},
					{builtin.CreateArtifactFolderTool, map[string]any{"parent": "Marketing", "name": "Q3"}, "Q3"},
				} {
					if got := r.call(t, turn, call.tool, call.args); got.Failed || !strings.Contains(got.Output, call.says) {
						t.Errorf("%s answered %q, want it to hold %q", call.tool, got.Output, call.says)
					}
				}
			})
			t.Run("a withdrawal", func(t *testing.T) {
				tool, _, res, desk := withdrawRigAuthorized(t, map[string]sandbox.PendingRun{"t-1": {
					TurnID: "t-1", AgentID: ctoSeatID, AgentHandle: "agent-cto", LaunchID: "l-1", Requester: "legal",
					Status: sandbox.StatusAwaiting, HeldCall: &sandbox.HeldCall{ID: "h-1", Tool: "ssh_operate"},
				}}, people)
				turn := turnFor(t, "agent-cto")
				theirs(turn)
				for _, args := range []map[string]any{{"item": "ENG-1", "ask": "c-ask", "reason": "Settled."},
					{"run": "t-1", "reason": "Not needed any more."}} {
					if got := callFor(t, tool, turn, args); got.Failed {
						t.Errorf("withdraw_ask %v answered %q", args, got.Output)
					}
				}
				if len(res.resolved) != 1 || len(desk.delivered) != 1 {
					t.Errorf("%d questions and %d runs were withdrawn, want one of each", len(res.resolved), len(desk.delivered))
				}
			})
		})
	}
}

// codeWritesForAnOutsider makes every code write in a turn theirs made an outsider's, and
// fails t for one that is held to a ceiling or made for anybody else.
func codeWritesForAnOutsider(t *testing.T, theirs func(*turnctx.Turn)) {
	t.Helper()
	host, writer := carryingHost()
	reg, turn := codeRegistry(t, writeDeps(host, writer)), writerTurn(t)
	theirs(turn)
	for _, call := range codeWriteCalls() {
		if got := callWrite(everyGrant(), t, reg, turn, call.tool, call.args); got.Failed {
			t.Fatalf("%s answered %q", call.tool, got.Output)
		}
	}
	made := 0
	for what, carried := range requestsCarried(writer) {
		for i, f := range carried {
			made++
			if !f.Stated() || !reflect.DeepEqual(f.Carrier(), outsider) {
				t.Errorf("%s %d is made for %+v (stated: %v), want the outsider", what, i, f.Carrier(), f.Stated())
			}
		}
	}
	if made == 0 {
		t.Fatal("no write was sent, so the case holds nothing")
	}
	bound := func(what string, ceiling *gitlet.WriteCeiling) {
		if ceiling != nil {
			t.Errorf("%s is held to %+v, want no ceiling", what, *ceiling)
		}
	}
	writes, requests := writer.asked()
	changes, converses := writer.changesAsked()
	for _, w := range writes {
		bound(string(w.Kind), w.Ceiling)
	}
	for _, r := range requests {
		bound(string(r.Kind), r.Ceiling)
	}
	for _, p := range changes {
		bound("a write of a change's lifecycle", p.Ceiling)
	}
	for _, w := range converses {
		bound("a write of a change's conversation", w.Ceiling)
	}
}

// THE OUTSIDER RIDES EVERY HAND-ON a tool makes, whoever handed them on before: an item
// filed, a comment on a page, a message in a room and a follow-up each carry the same
// outsider, so the turn each wakes works for them too, and never for the agent that wrote.
//
// Mutation: carry an outsider as nobody, as their bound is, or as a stranger, and each
// family's write says so.
func TestWhatAnOutsidersTurnWritesIsTheirs(t *testing.T) {
	t.Parallel()
	who := requesters{"founder": founderPrincipal(iam.Apps...)}
	for name, theirs := range outsidersTurns {
		for _, family := range writeFamilies() {
			reg, written := family.wire(t, who)
			turn := turnFor(t, "agent-cto")
			theirs(turn)
			got := callAsSeat(t, mustLookup(t, reg, family.tool), turn, family.args)
			stated := written()
			if got.Failed || len(stated) != 1 || !stated[0].Stated() || !reflect.DeepEqual(stated[0].Carrier(), outsider) {
				t.Errorf("%s where %s wrote for %+v (%s), want the outsider, stated", family.tool, name, stated, got.Output)
			}
		}
		ledger := &followUpLedger{}
		tool := registered(t, builtin.Deps{FollowUps: ledger.deps(), Requesters: who}, builtin.ScheduleFollowUpTool)
		turn := followUpTurn(t, "agent-cto")
		theirs(turn)
		got := callAsTurn(t, tool, turn, toolargs.Of(tool.Parameters(), map[string]any{"task": "ask Ben again",
			"after": "1h"}).Map())
		if w := ledger.written(); got.Failed || len(w) != 1 || !reflect.DeepEqual(w[0].WorkingFor, outsider) {
			t.Errorf("a follow-up scheduled where %s was answered %q and recorded %+v, want one for the outsider", name,
				got.Output, w)
		}
	}
}
