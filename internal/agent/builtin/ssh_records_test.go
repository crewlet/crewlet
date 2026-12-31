package builtin_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	sshint "github.com/crewlet/crewlet/internal/ssh"
	"github.com/crewlet/crewlet/internal/tools"
)

// The words of the calls below, which no record may hold.
const (
	recordCommand = "sudo mysql -popen-sesame-7"
	recordStdin   = "swordfish-of-the-day\n"
	recordPrinted = "printed-by-the-server"
)

// recordSurface is an executor's surface over the SSH tools of a turn of the sre
// seat, carrying out act where it is one.
func recordSurface(t *testing.T, act *sandbox.HeldAct) (*tools.Surface, *fakeServers) {
	t.Helper()
	cfg, o, chart := sshFixture(t)
	servers := &fakeServers{cfg: cfg, approvers: []string{"ops-lead"},
		res: sshint.Result{Stdout: []byte(recordPrinted), Started: true}}
	reg := tools.NewRegistry()
	if _, err := builtin.Register(reg, builtin.Deps{Authorize: builtin.Decide(chart, fleettime.New(nil, nil)),
		SSH: builtin.SSHDeps{Clock: fleettime.New(nil, nil), Servers: servers, Requesters: healthRequesters(),
			Chart: chart}}); err != nil {
		t.Fatal(err)
	}
	turn := sshTurn(o, "sre", "", nil)
	if act != nil {
		turn.Answered = []string{"a-1"}
	}
	return tools.NewSurface("execute", reg.Snapshot(), builtin.SSHToolNames()).
		WithHolder(builtin.NewCallHold(&askDesk{outcome: sandbox.AskRecorded}, callSeal(t), actedOn{act: act}, nil,
			sandboxtest.Fleet(nil))).ForTurn(turn), servers
}

// NO RECORD OF A TURN HOLDS A COMMAND FOR A SERVER, OR WHAT IT READS: a call's
// record says on which server it was and how it ended, and the servers' audit
// alone keeps the rest, for who may read it. Whatever became of the call: a read
// that ran, a call refused before anybody was asked, one whose argument the
// model misnamed, and one a decision had already approved.
//
// Mutation: let [tools.Surface]'s record keep a call's arguments as they came,
// and every case fails; name an argument the tool does not take in its refusal,
// and the one written as a name does.
func TestNoRecordOfATurnHoldsACommandForAServer(t *testing.T) {
	t.Parallel()
	cfg, _, _ := sshFixture(t)
	api, _ := cfg.Integrations.SSH.Host("api-1")
	approved := &sandbox.HeldAct{Item: "id-4", Key: "OPS-4", Ask: "q-op", Question: "May sre run a command?",
		Choice: "Run it once", ChoiceID: "run-once", AnsweredBy: "ops-lead", AnsweredAt: delegatedAt,
		Act: &delegated.Act{Kind: delegated.KindSSHOperate, Approve: "run-once", Host: "api-1",
			Digest: builtin.OperateCallDigest(api, recordCommand, []byte(recordStdin))}}
	for name, c := range map[string]struct {
		tool string
		args map[string]any
		act  *sandbox.HeldAct
		ran  bool
	}{
		"a read": {tool: builtin.SSHReadTool, ran: true,
			args: map[string]any{"host": "api-1", "command": recordCommand}},
		"a read whose command the model misnamed": {tool: builtin.SSHReadTool,
			args: map[string]any{"host": "api-1", "cmd": recordCommand}},
		"a read whose command the model wrote as a name": {tool: builtin.SSHReadTool,
			args: map[string]any{"host": "api-1", recordCommand: ""}},
		"an operate call on no server of the seat's": {tool: builtin.SSHOperateTool,
			args: map[string]any{"host": "api-9", "command": recordCommand, "stdin": recordStdin, "reason": "disk"}},
		"an operate call a decision approved": {tool: builtin.SSHOperateTool, act: approved, ran: true,
			args: map[string]any{"host": "api-1", "command": recordCommand, "stdin": recordStdin, "reason": "disk"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			surface, servers := recordSurface(t, c.act)
			res, err := surface.Execute(asExecutor("sre"), llm.ToolCall{Name: c.tool, Arguments: c.args})
			if err != nil {
				t.Fatal(err)
			}
			if ran := len(servers.reads)+len(servers.ops) == 1; ran != c.ran || res.Failed == c.ran || res.Held {
				t.Fatalf("the call ran %v and answered %+v, want it run %v and answered as what it was", ran, res, c.ran)
			}
			if c.ran && (!strings.Contains(res.Output, recordPrinted) || !res.Unkept) {
				t.Errorf("the turn was answered %q (unkept %v), want what the server printed, kept on no record",
					res.Output, res.Unkept)
			}
			calls := surface.Calls()
			if len(calls) != 1 || calls[0].Name != c.tool || calls[0].Failed == c.ran ||
				calls[0].Args["host"] != c.args["host"] {
				t.Fatalf("the turn recorded %+v, want the call, on which server and how it ended", calls)
			}
			for said, word := range map[string]string{"the command": "open-sesame-7", "its standard input": "swordfish",
				"what the server printed": recordPrinted} {
				if record := fmt.Sprintf("%+v", calls); strings.Contains(record, word) {
					t.Errorf("the turn's record holds %s:\n%s", said, record)
				}
			}
		})
	}
}

// decidedBy is a live rule that puts every act to one seat.
type decidedBy string

func (d decidedBy) Rule(delegated.Kind) ([]string, int, int, bool) {
	return []string{string(d)}, 1, 0, true
}

// WHAT A DELEGATE ANSWERS WITH SAYS NOTHING OF THE CALL IT DECIDES, since the record of its
// turn keeps it: one call held twice is told under two codes, and the digest the access
// log keeps of it is neither.
//
// Mutation: make the code of the call's arguments.
func TestADelegatesCodeSaysNothingOfTheCall(t *testing.T) {
	t.Parallel()
	args := map[string]any{"host": "api-1", "command": recordCommand, "stdin": recordStdin, "reason": "disk"}
	one, two := heldOperate(t, decidedBy("dev"), args).Held.Delegation, heldOperate(t, decidedBy("dev"), args).Held.Delegation
	if one == nil || two == nil || one.Digest != two.Digest {
		t.Fatalf("one call was put to a delegate as %+v and %+v, want it put to one twice", one, two)
	}
	if one.Code == "" || one.Code == two.Code || strings.EqualFold(one.Code, one.Digest) {
		t.Errorf("one call is told under the codes %q and %q beside the digest %q, want two of its own", one.Code,
			two.Code, one.Digest)
	}
}

// WHAT A RECORD KEEPS OF A CALL FOR A SERVER IS READ OFF THE TOOL'S OWN
// ARGUMENTS: every tool that takes a command is one whose record leaves it out,
// and what is kept is an argument the tool still takes, so one renamed is left
// out with the rest until somebody says otherwise.
//
// Mutation: rename ssh_operate's `reason`, or drop ask_to_operate from the
// table, and this names it.
func TestEveryToolThatTakesACommandLeavesItOutOfItsRecord(t *testing.T) {
	t.Parallel()
	reg := tools.NewRegistry()
	if _, err := builtin.Register(reg, gated(fullDeps(t))); err != nil {
		t.Fatal(err)
	}
	var takes []string
	for _, name := range reg.Snapshot().Names() {
		entry, _ := reg.Lookup(name)
		properties, _ := entry.Tool.Parameters()["properties"].(map[string]any)
		if _, takesHost := properties["host"]; !takesHost || properties["command"] == nil {
			continue
		}
		takes = append(takes, name)
		given := map[string]any{}
		for argument := range properties {
			given[argument] = "words"
		}
		left := kept.Arguments(name, given)
		if left[kept.OtherArgument] != nil {
			t.Errorf("%s takes an argument its record does not know: %v", name, left)
		}
		for argument, want := range map[string]bool{"command": true, "stdin": true, "host": false, "reason": false,
			"item": false, "ask": false} {
			if properties[argument] != nil && (left[argument] == kept.Unrecorded) != want {
				t.Errorf("a record of %s holds its `%s` as %v, want it left out: %v", name, argument, left[argument], want)
			}
		}
	}
	slices.Sort(takes)
	if !slices.Equal(takes, kept.LeavingOut()) {
		t.Errorf("the tools that take a command for a server are %v, and a record leaves words out of %v", takes,
			kept.LeavingOut())
	}
}
