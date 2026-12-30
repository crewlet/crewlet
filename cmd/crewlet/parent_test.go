package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/childpipe"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// caseVar names the pipe a case holds for as long as the program it started may run
// ([runProgram]).
const caseVar = "CREWLET_MAIN_PROBE_CASE"

// runProgram is this binary as main() runs it, with args and out for all it and
// what it starts print. Its Wait returns once the engine below it is gone too, which
// holds the other end of out.
//
// ITS LIFE IS THE CASE'S, held by the kernel for [parentDeathFD]'s reason, and an
// engine's below it is its own. By a pipe only it takes: that engine's third
// descriptor is another.
func runProgram(t *testing.T, out *lockedBuffer, args ...string) *exec.Cmd {
	t.Helper()
	theirs, hold, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = theirs.Close(), hold.Close() })
	cmd := exec.CommandContext(t.Context(), os.Args[0], args...)
	cmd.Env = append(os.Environ(), mainProbeEnv+"=1",
		procgrouptest.GORACE+"="+procgrouptest.StandInRaceOptions())
	if err := childpipe.Give(cmd, caseVar, theirs); err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = out, out, drainProbeBudget
	return cmd
}

// endWithTheCase ends this process, a program [runProgram] started, once its case is
// gone. Nothing for one started some other way.
func endWithTheCase() {
	pipes, err := childpipe.Take(caseVar)
	if err != nil {
		fmt.Fprintln(os.Stderr, "probe:", err)
		os.Exit(5)
	}
	for _, held := range pipes {
		go func() {
			_, _ = io.Copy(io.Discard, held)
			os.Exit(6)
		}()
	}
}

// `crewlet run` IS A PARENT WITH THE ENGINE BELOW IT, whole, and `crewlet engine` that
// engine alone: either takes the run's flags, drains on one stop and ends well, the
// first though the parent alone was told, and all a node says is its engine's log. Only
// the first counts a parent in its memory.
//
// Mutation: start the engine without the run's flags, dispatch it under another name,
// say a line of the parent's own, answer the parent's word by dying, or tell every
// engine, or none, that it has a parent.
func TestARunDrainsTheEngineBelowIt(t *testing.T) {
	// Not parallel, as every case that boots a whole node here.
	outside := map[string]int64{}
	for _, command := range []string{"run", engineparent.Command} {
		t.Run(command, func(t *testing.T) {
			outside[command] = drainedNode(t, command)
		})
	}
	if held := outside["run"] - outside[engineparent.Command]; held != engineparent.Memory {
		t.Errorf("a run holds %d bytes more outside its engine's runtime than an engine alone, want its parent's %d",
			held, engineparent.Memory)
	}
}

// startedNode starts node, whose output is out, for as long as the case: alive says
// whether it still runs, and stop tells it to stop once and waits for a good end.
func startedNode(t *testing.T, node *exec.Cmd, out *lockedBuffer) (alive func() bool, stop func()) {
	t.Helper()
	if err := node.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	var ended error
	go func() { ended = node.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = node.Process.Kill()
		<-exited
		if t.Failed() {
			t.Logf("the node said:\n%s", out.String())
		}
	})
	alive = func() bool {
		select {
		case <-exited:
			return false
		default:
			return true
		}
	}
	return alive, func() {
		t.Helper()
		if err := node.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		<-exited
		if ended != nil {
			t.Errorf("the node ended with %v, want status 0", ended)
		}
	}
}

// drainedNode starts a node with command, stops it by one signal once its engine
// runs, and is what it said it holds outside the engine's runtime.
func drainedNode(t *testing.T, command string) (outside int64) {
	var out lockedBuffer
	dir := brokertest.TempDir(t)
	// With a company, which is when an engine sizes its memory, and without seats or
	// Gitlet: each keeps for itself what the other lines leave, the parent's among them,
	// so what the node holds outside would be the same with that line and without.
	node := runProgram(t, &out, command, "-config", bootstrapForStore(t, dir), "-company",
		companyFile(t, dir, "company.yaml", nil), "-log-format", "json", "-roles", "data,ingress,workers")
	// Stated, so that the engine says what it would have set, and sets nothing.
	node.Env = append(node.Env, "GOMEMLIMIT=off")
	alive, stop := startedNode(t, node, &out)
	eventually(t, "the engine to start", alive, func() bool { return logOrder(out.String(), "engine_started")[0] >= 0 })
	stop()
	order := logOrder(out.String(), "engine_started", "engine_draining", "engine_stopped")
	if slices.Contains(order, -1) || !slices.IsSorted(order) {
		t.Errorf("the engine started, drained and stopped at lines %v of what the node said, want all three in order", order)
	}
	said := false
	for line := range strings.Lines(out.String()) {
		var record struct {
			Msg     string `json:"msg"`
			Outside int64  `json:"outside"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Errorf("the node said %q beside its engine's log", line)
		}
		if record.Msg == "engine_memory_limit_explicit" {
			outside, said = record.Outside, true
		}
	}
	if !said {
		t.Error("the engine didn't say what it holds outside its runtime")
	}
	return outside
}

// WHAT A START WAS ASKED TO DO ONCE IS DONE ONCE. A node that made a file the company
// comes back from a restart without making it the company again, which would undo all the
// company has become since, and otherwise as it was started.
//
// AND IT GOES ONLY FOR A START THAT WOULD BE ONE: with its file broken it says what is wrong
// and stays up, until that is put right and it is told again.
//
// Mutation: ask for the next engine with this one's command line, or don't ask; go down
// without having the next start checked, or have it checked with this one's command line.
func TestARestartDoesNotImportTheCompanyAgain(t *testing.T) {
	// Not parallel, as every case that boots a whole node here.
	var out lockedBuffer
	cfg := bootstrapForURL(t, "http://"+lastingAddr(t))
	company := companyFile(t, filepath.Dir(cfg), "company.yaml", nil)
	node := runProgram(t, &out, "run", cfg, "-import-company", company,
		"-log-format", "json", "-roles", "data,ingress,workers")
	alive, stop := startedNode(t, node, &out)
	said := func(message string) int { return strings.Count(out.String(), `"msg":"`+message+`"`) }
	eventually(t, "the engine to start", alive, func() bool { return said("engine_started") > 0 })

	// The file was imported, so no start of this node needs it any more.
	if err := os.Remove(company); err != nil {
		t.Fatal(err)
	}
	whole, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// The command that asks reads a file of its own, or the broken one would stop it too.
	asks := writeFile(t, t.TempDir(), "crewlet.yaml", string(whole))
	restarted := func() (refused error) {
		// A node takes orders once it has started, which it says a moment before.
		eventually(t, "the node to answer the order", alive, func() bool {
			_, _, refused = cli(t, "fleet", "restart", "cli-test", asks)
			return refused == nil || !strings.Contains(refused.Error(), engine.ErrNodeStarting.Error())
		})
		return refused
	}
	writeFile(t, filepath.Dir(cfg), filepath.Base(cfg), string(whole)+"no_such_block: 1\n")
	if err := restarted(); err == nil || !strings.Contains(err.Error(), "no_such_block") {
		t.Fatalf("told to restart with its file broken, the node answered %v, want what is wrong with it", err)
	}
	writeFile(t, filepath.Dir(cfg), filepath.Base(cfg), string(whole))
	if err := restarted(); err != nil {
		t.Fatalf("the restart: %v", err)
	}
	eventually(t, "the next engine to start", alive, func() bool { return said("engine_started") > 1 })
	// An engine told to import the file again finds the company it is, and says so.
	if imports, again := said("company_config_seeded"), said("company_import_unchanged"); imports != 1 || again != 0 {
		t.Errorf("the file was imported %d times and then again %d times, want once and never", imports, again)
	}
	stop()
	if engines := said("engine_started"); engines != 2 {
		t.Errorf("%d engines started, want one more than before the restart", engines)
	}
}

// A RUN ASKED ONLY WHETHER IT WOULD START ENDS WITH THE ANSWER, whatever its node has been
// through: after an engine that failed another one is started, and none after this.
//
// Mutation: say of a check that its node has run, or have it pass for a start.
func TestARunAskedWhetherItWouldStartEndsWithTheAnswer(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	cfg := bootstrapForStore(t, dir)
	if err := nodestart.Beside(filepath.Join(dir, "index.db")).Started(); err != nil {
		t.Fatal(err)
	}
	for want, tc := range map[string]struct {
		status int
		args   []string
	}{
		"start_checked":  {0, nil},
		"-dev-principal": {1, []string{"-dev-principal", "ada:b"}},
	} {
		var out lockedBuffer
		node := runProgram(t, &out, append([]string{"run", cfg, "-company", companyFile(t, dir, "company.yaml", nil),
			"-check"}, tc.args...)...)
		if err := node.Start(); err != nil {
			t.Fatal(err)
		}
		ended := make(chan struct{})
		go func() { _ = node.Wait(); close(ended) }()
		select {
		case <-ended:
		case <-time.After(time.Minute): //fixedwait:liveness
			_ = node.Process.Kill()
			t.Fatalf("a check of %q goes on; it said\n%s", tc.args, out.String())
		}
		if status := node.ProcessState.ExitCode(); status != tc.status || strings.Count(out.String(), want) != 1 {
			t.Errorf("a check of %q ended with status %d, want %d and %q once in\n%s", tc.args, status, tc.status, want, out.String())
		}
	}
}

// lastingAddr is a loopback address a case's node can let go of and take again: its port
// is below those a system hands out by itself, so nothing else in the suite takes it
// while no engine runs.
func lastingAddr(t *testing.T) string {
	t.Helper()
	for range 100 {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(20000+rand.IntN(10000)))
		if held, err := bindTCP(t.Context(), addr); err == nil {
			_ = held.Close()
			return addr
		}
	}
	t.Fatal("a hundred ports between 20000 and 30000 are all taken on loopback")
	return ""
}

// THE NEXT ENGINE GETS WHAT THIS ONE WAS GIVEN, a flag that says nothing included, and
// not what it was told to do once and did, nor a flag nobody gave.
//
// Mutation: pass on every flag, or those alone that say something; or leave out an import
// that never came to be.
func TestAnEngineIsStartedAgainAsItWasStarted(t *testing.T) {
	t.Parallel()
	flags, err := parseNodeFlags(engineparent.Command, []string{"a.yaml", "-debug", "-api-port", "0", "-log-file", "",
		"-import-company", "b.yaml"}, t.Output())
	if err != nil {
		t.Fatal(err)
	}
	for imported, want := range map[bool][]string{
		true:  {"-config=a.yaml", "-api-port=0", "-debug=true", "-log-file="},
		false: {"-config=a.yaml", "-api-port=0", "-debug=true", "-import-company=b.yaml", "-log-file="},
	} {
		if got := flags.startedAgain(imported); !slices.Equal(got, want) {
			t.Errorf("imported: %t, the next engine is started with %q, want %q", imported, got, want)
		}
	}
}

// WHAT KEEPS AN ENGINE FROM STARTING IS SAID ONCE, by the engine, whose status the node
// ends with: a run says what its engine alone says, but for the command's own name.
//
// Mutation: have the parent say its engine failed, end with another status, or name
// every usage `run`.
func TestARunThatCannotStartSaysWhatItsEngineSays(t *testing.T) {
	t.Parallel()
	said := func(t *testing.T, args ...string) (string, int) {
		t.Helper()
		var out lockedBuffer
		err := runProgram(t, &out, args...).Run()
		exit, ok := errors.AsType[*exec.ExitError](err)
		if !ok {
			t.Fatalf("crewlet %s ended with %v, want a status", strings.Join(args, " "), err)
		}
		return out.String(), exit.ExitCode()
	}
	for want, args := range map[string][]string{
		"/no/such/crewlet.yaml": {"-config", "/no/such/crewlet.yaml"},
		"Usage of run:":         {"-no-such-flag"},
		"usage: crewlet run ":   {"a.yaml", "b.yaml"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			run, status := said(t, append([]string{"run"}, args...)...)
			alone, alonesStatus := said(t, append([]string{engineparent.Command}, args...)...)
			if status != 1 || alonesStatus != 1 {
				t.Errorf("a run ended with status %d and an engine alone with %d, want 1", status, alonesStatus)
			}
			named := strings.NewReplacer("crewlet engine ", "crewlet run ", "Usage of engine:", "Usage of run:")
			if alone == named.Replace(alone) && strings.Contains(want, "run") {
				t.Errorf("an engine alone doesn't say its own name:\n%s", alone)
			}
			if !strings.Contains(run, want) || run != named.Replace(alone) {
				t.Errorf("a run said\n%s\nand an engine alone\n%s\nwant %q, and the same of both", run, alone, want)
			}
		})
	}
}
