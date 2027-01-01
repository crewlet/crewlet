package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/store"
)

// asks is the status and the JSON body url answers bearer's request with, zero and none
// where nobody answers.
func asks(t *testing.T, url, bearer string) (int, map[string]any) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := httpxtest.Pool(t).Do(r)
	if err != nil {
		return 0, nil
	}
	defer res.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(res.Body).Decode(&body)
	return res.StatusCode, body
}

// wholeNode is a node that a case runs as whoever has one does: `crewlet run`, in a process of its
// own that ends with the case.
type wholeNode struct {
	t                 *testing.T
	cfg, company, url string
	// flags are its command line's, beside those of every node here.
	flags []string
	// out is what it logs since it was run last, exited is closed once it has ended, and ended is how.
	out     *lockedBuffer
	process *os.Process
	exited  chan struct{}
	ended   error
}

// runsNode is a node whose engine runs, called cli-test, with flags beside its own. Its case is not
// parallel, as none that boots a whole node here is.
func runsNode(t *testing.T, flags ...string) *wholeNode {
	t.Helper()
	url := "http://" + lastingAddr(t)
	cfg := bootstrapForURL(t, url)
	n := &wholeNode{t: t, cfg: cfg, url: url, flags: flags, company: companyFile(t, filepath.Dir(cfg), "company.yaml", nil)}
	n.run()
	return n
}

// run runs it, once or once more, until its engine does.
func (n *wholeNode) run() {
	n.t.Helper()
	n.out, n.exited = &lockedBuffer{}, make(chan struct{})
	cmd := runProgram(n.t, n.out, append([]string{"run", n.cfg, "-company", n.company, "-log-format", "json",
		"-roles", "data,ingress,workers"}, n.flags...)...)
	if err := cmd.Start(); err != nil {
		n.t.Fatal(err)
	}
	n.process = cmd.Process
	out, exited := n.out, n.exited
	go func() { n.ended = cmd.Wait(); close(exited) }()
	n.t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
		if n.t.Failed() {
			n.t.Logf("the node said:\n%s", out.String())
		}
	})
	eventually(n.t, "the engine to start", n.alive, func() bool { return logOrder(out.String(), "engine_started")[0] >= 0 })
}

// alive reports whether it hasn't ended.
func (n *wholeNode) alive() bool {
	select {
	case <-n.exited:
		return false
	default:
		return true
	}
}

// told is what `crewlet fleet OP` of this node says. AGAIN WHERE ITS ENGINE STARTS JUST THEN, which
// takes no order yet.
func (n *wholeNode) told(op string, flags ...string) (said string, err error) {
	n.t.Helper()
	eventually(n.t, "the node to take the order", n.alive, func() bool {
		told := make(chan struct{})
		go func() {
			defer close(told)
			said, _, err = cli(n.t, append([]string{"fleet", op, "cli-test", n.cfg}, flags...)...)
		}()
		select {
		case <-told:
		case <-n.exited:
			n.t.Fatal("the node ended, and whoever waited for it would ask on for good")
		case <-time.After(drainProbeBudget): //fixedwait:liveness
			n.t.Fatalf("crewlet fleet %s %s still waits for the node", op, strings.Join(flags, " "))
		}
		refused, _ := errors.AsType[*nodeRefusal](err)
		return !comesBack(err) && (refused == nil || refused.Code != string(httpjson.CodeNodeStarting))
	})
	return said, err
}

// ends has what runs it stop it, and fails the case where it ended otherwise than told to.
func (n *wholeNode) ends(how string) {
	n.t.Helper()
	if err := n.process.Signal(syscall.SIGTERM); err != nil {
		n.t.Fatal(err)
	}
	<-n.exited
	if n.ended != nil {
		n.t.Errorf("a node that %s ended with %v when it was told to stop", how, n.ended)
	}
}

// A NODE WHOSE ENGINE CAN'T START ANSWERS AT ITS OWN ADDRESS: that it is so to anybody, and
// why to an admin and to whoever waits for the restart that led to it. A command that works
// while the engine is down works beside it. Whoever has put right what it failed at has it
// started there, and waits for the node as after a restart. Told once more, the engine that runs
// by then is left as it is. What the node logged is read there all the while.
//
// Mutation: let the node end with its engine, hold the store, start the caretaker under
// another name, go on waiting for a node whose engine can't run, take no order there, start
// an engine that runs once more, or leave the engine or what stands in for it without the log.
func TestANodeWhoseEngineFailsAnswers(t *testing.T) {
	node := runsNode(t)
	cfg, url := node.cfg, node.url

	// A FILE THAT IS RIGHT IN ITSELF, which only a start can find fault with: its broker is
	// to keep its messages below something that is no folder.
	written, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(filepath.Dir(cfg), "stream")
	inAFile := strings.Replace(string(written), folder, filepath.Join(node.company, "stream"), 1)
	if inAFile == string(written) {
		t.Fatalf("the file names no %s:\n%s", folder, written)
	}
	if err := os.WriteFile(cfg, []byte(inAFile), 0o600); err != nil {
		t.Fatal(err)
	}
	const why = "not a directory"
	_, refused := node.told("restart", "-wait")
	if refused == nil || !strings.Contains(refused.Error(), "engine can't run") || !strings.Contains(refused.Error(), why) {
		t.Fatalf("whoever waited for the restart was told %v, want that the engine can't run and why", refused)
	}

	if status, body := asks(t, url+"/health", ""); status != http.StatusServiceUnavailable ||
		body["status"] != api.StatusEngineFailed || body["node"] != "cli-test" {
		t.Errorf("/health = %d %v, want 503 %q of cli-test", status, body, api.StatusEngineFailed)
	}
	for bearer, told := range map[string]bool{"": false, cliFixtureToken: true} {
		status, body := asks(t, url+"/agents", bearer)
		detail, _ := body["detail"].(string)
		if status != http.StatusServiceUnavailable || body["error"] != string(httpjson.CodeEngineFailed) ||
			strings.Contains(detail, why) != told {
			t.Errorf("/agents = %d %v to bearer %q, want 503 %q, and why the engine failed said: %t", status, body, bearer,
				httpjson.CodeEngineFailed, told)
		}
	}
	if said, stderr, err := configCmd(t, cfg, "import", node.company); err != nil || !strings.Contains(said, "nothing imported") {
		t.Errorf("a command beside a node whose engine can't run = %v, said %q\n%s", err, said, stderr)
	}
	if said, stderr, err := cli(t, "fleet", "log", "cli-test", cfg, "-words", "run_failed"); err != nil || !strings.Contains(said, why) {
		t.Errorf("the log of a node whose engine can't run = %v, said %q, want why\n%s", err, said, stderr)
	}

	if err := os.WriteFile(cfg, written, 0o600); err != nil {
		t.Fatal(err)
	}
	const runs = "cli-test runs already.\n"
	// Its own next try may be the one that brings it back.
	if said, err := node.told("start", "-wait"); err != nil || said != runs && !strings.Contains(said, "cli-test is back.") {
		t.Errorf("a node that was put right, told to start = %v, said %q", err, said)
	}
	if said, err := node.told("start"); err != nil || said != runs {
		t.Errorf("a node that runs, told to start = %v, said %q, want %q", err, said, runs)
	}
	if said, stderr, err := cli(t, "fleet", "log", "cli-test", cfg, "-words", "engine_started"); err != nil || strings.Count(said, "engine_started") < 2 {
		t.Errorf("the log of a node that runs again = %v, said %q, want both its starts\n%s", err, said, stderr)
	}
	node.ends("runs again")
}

// A NODE THAT SOMEBODY STOPS GOES DOWN AND STAYS SO until somebody has it started: it says so at its
// own address, by whom to an admin, and a command that works while the engine is down works beside it.
// A company's only node takes that said twice. What runs a stopped node stops it as any other, and
// starts its engine with it the next time.
//
// Mutation: start the next engine by itself, or end with this one; stop a company's only node for a slip;
// name nobody; keep the stop past the parent process that kept it.
func TestAStoppedNodeStaysDownUntilItIsStarted(t *testing.T) {
	node := runsNode(t)
	_, err := node.told("stop", "-wait")
	if refused, _ := errors.AsType[*nodeRefusal](err); refused == nil || refused.Code != string(httpjson.CodeNodeNeeded) {
		t.Fatalf("a company's only node told to stop = %v, want 409 %q", err, httpjson.CodeNodeNeeded)
	}
	stop := func() {
		t.Helper()
		if said, err := node.told("stop", "-force", "-wait"); err != nil || !strings.HasSuffix(said, "cli-test is stopped.\n") {
			t.Fatalf("a node told to stop = %v, said %q, want it to end stopped", err, said)
		}
	}
	stop()

	if status, body := asks(t, node.url+"/health", ""); status != http.StatusServiceUnavailable ||
		body["status"] != api.StatusEngineStopped || body["node"] != "cli-test" {
		t.Errorf("/health = %d %v, want 503 %q of cli-test", status, body, api.StatusEngineStopped)
	}
	for bearer, told := range map[string]bool{"": false, cliFixtureToken: true} {
		status, body := asks(t, node.url+"/agents", bearer)
		detail, _ := body["detail"].(string)
		if status != http.StatusServiceUnavailable || body["error"] != string(httpjson.CodeEngineStopped) ||
			strings.Contains(detail, "token:ops stopped") != told {
			t.Errorf("/agents = %d %v to bearer %q, want 503 %q, and who stopped it said: %t", status, body, bearer,
				httpjson.CodeEngineStopped, told)
		}
	}
	if said, stderr, err := configCmd(t, node.cfg, "import", node.company); err != nil || !strings.Contains(said, "nothing imported") {
		t.Errorf("a command beside a stopped node = %v, said %q\n%s", err, said, stderr)
	}
	if said, err := node.told("stop"); err != nil || said != "cli-test is stopped.\n" {
		t.Errorf("a stopped node told to stop = %v, said %q", err, said)
	}

	if said, err := node.told("start", "-wait"); err != nil || !strings.HasSuffix(said, "cli-test is back.\n") {
		t.Fatalf("a stopped node told to start = %v, said %q", err, said)
	}
	stop()
	node.ends("is stopped")
	node.run()
	node.ends("runs again with what runs it")
}

// fakeParent is a caretaker's parent process, and what that one was asked for: another start, each
// with its arguments, and to leave the node down, each with who has it so.
type fakeParent struct {
	stopped chan struct{}
	again   [][]string
	stays   []engineparent.Stopped
}

func (p *fakeParent) Beside() bool             { return true }
func (p *fakeParent) Stopped() <-chan struct{} { return p.stopped }
func (p *fakeParent) Again(args ...string) error {
	p.again = append(p.again, args)
	return nil
}

func (p *fakeParent) StayDown(by engineparent.Stopped, _ ...string) error {
	p.stays = append(p.stays, by)
	return nil
}

// A CARETAKER ENDS ONCE ITS NODE IS TOLD WHAT TO DO, and has its parent do that: start the engine,
// or leave the node down for whoever said so. Here nothing else would. Let go by its parent, it asks
// that one for nothing. A stopped node's makes way for another, which goes by the node's file as
// it is by then, and the node is still down by whoever stopped it. The next one is told that it
// follows this one, which leaves it nothing to wait for.
//
// Mutation: go on until it is let go, end without a word, or ask however it ends; have the engine
// started of a node that is to stay down, or name nobody, or somebody else, as who stopped it; or
// don't say whom the next one follows.
func TestACaretakerHasItsParentDoWhatItsNodeIsTold(t *testing.T) {
	t.Parallel()
	ada := engineparent.Stopped{By: "ada@example.test", ByKind: iam.ActorHuman, OperatorID: "op-1",
		Since: time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)}
	token := engineparent.Stopped{By: "token:ops", ByKind: iam.ActorOperator, OperatorID: "token:ops"}
	failed := engineparent.Waiting{Failure: engineparent.Failure{Error: "no broker"}, Tries: 1}
	stopped := engineparent.Waiting{Stopped: &ada}
	for name, tc := range map[string]struct {
		down engineparent.Waiting
		// order is what the node is told, says what whoever told it reads, and file what is added to
		// the node's file. With none of them its parent lets the caretaker go.
		order, says, file string
		again             [][]string
		stays             []engineparent.Stopped
	}{
		"its engine failed, and it is told to start": {down: failed, order: "start",
			says: "cli-test is restarting (down now).\n", again: [][]string{nil}},
		"its engine failed, and it is told to stop": {down: failed, order: "stop",
			says: "cli-test is stopped.\n", stays: []engineparent.Stopped{token}},
		"its engine failed, and it is let go": {down: failed},
		"it was stopped, and is told to start": {down: stopped, order: "start",
			says: "cli-test is restarting (down now).\n", again: [][]string{nil}},
		"it was stopped, and its file is changed": {down: stopped, file: "\n# As somebody left it.\n",
			stays: []engineparent.Stopped{ada}},
		"it was stopped, and it is let go": {down: stopped},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			addr := lastingAddr(t)
			cfg, parent := bootstrapForURL(t, "http://"+addr), &fakeParent{stopped: make(chan struct{})}
			told, tell := io.Pipe()
			over := make(chan struct{})
			var ended error
			go func() {
				defer close(over)
				ended = runCaretaker([]string{cfg}, told, t.Output(), bindTCP, parent, time.Millisecond)
			}()
			if err := json.NewEncoder(tell).Encode(tc.down); err != nil {
				t.Fatal(err)
			}
			stands := func() bool {
				select {
				case <-over:
					return false
				default:
					return true
				}
			}
			switch {
			case tc.order != "":
				var said string
				eventually(t, "the node to take the order", stands, func() (taken bool) {
					var err error
					said, _, err = cli(t, "fleet", tc.order, "cli-test", cfg)
					return err == nil
				})
				if said != tc.says {
					t.Errorf("whoever ordered it reads %q, want %q", said, tc.says)
				}
			case tc.file != "":
				eventually(t, "it to answer for the node", stands, func() bool {
					status, _ := asks(t, "http://"+addr+"/health", "")
					return status != 0
				})
				addTo(t, cfg, tc.file)
			default:
				close(parent.stopped)
				_ = tell.Close()
			}
			within, cancel := context.WithTimeout(t.Context(), drainProbeBudget)
			defer cancel()
			select {
			case <-over:
			case <-within.Done():
				t.Fatal("it goes on standing in for the engine")
			}
			for i, by := range parent.stays {
				if by.Since.IsZero() {
					t.Errorf("the node is to stay down since no time: %+v", by)
				}
				if this, named := strings.CutPrefix(by.Process, "cli-test:"); !named || this == "" {
					t.Errorf("the next one isn't told that it follows this process: %+v", by)
				}
				parent.stays[i].Process = "" // Another each time.
				if tc.order != "" {
					parent.stays[i].Since = time.Time{} // When it was told to.
				}
			}
			if ended != nil || !reflect.DeepEqual(parent.again, tc.again) || !reflect.DeepEqual(parent.stays, tc.stays) {
				t.Errorf("it ended with %v, having asked its parent to start %q and to leave down %+v, want %q and %+v",
					ended, parent.again, parent.stays, tc.again, tc.stays)
			}
		})
	}
}

// addTo adds more to the file at path.
func addTo(t *testing.T, path, more string) {
	t.Helper()
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(written, more...), 0o600); err != nil {
		t.Fatal(err)
	}
}

// WHAT STANDS IN FOR A STOPPED NODE GOES BY ITS FILE AS IT IS, which it may outlast by weeks: once
// another is written it makes way for one that has read it. Never while the file is wrong, as one
// that is being written is, or is gone: it would answer for the node no more, over a slip.
//
// Mutation: go by a file that can't be read, or that no node starts from; by one that was only written
// again, or changed for the node and not tried; or by nothing after the first that was wrong.
func TestAStoppedNodesFileIsReadAgain(t *testing.T) {
	t.Parallel()
	path := bootstrapForURL(t, "http://127.0.0.1:1")
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		file := standInFile(t.Context(), configFlags{bootstrap: &path}, slog.New(slog.DiscardHandler))
		defer file.end()
		changed := fileChanged(ctx, file, time.Minute)
		write := func(content []byte) {
			t.Helper()
			if err := os.WriteFile(path, content, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, step := range []struct {
			name  string
			does  func()
			moves bool
		}{
			{"left as it was", func() {}, false},
			{"written again", func() { write(written) }, false},
			{"changed, for its next engine to try", func() { changesFile(t, path, "node:\n", "node:\n  owner: ada\n") }, false},
			{"half written", func() { write(written[:len(written)/2]) }, false},
			{"gone", func() { _ = os.Remove(path) }, false},
			{"a setting nobody knows", func() { write(append(slices.Clone(written), "nonsense: {}\n"...)) }, false},
			{"put right", func() { write(append(slices.Clone(written), "# As it is now.\n"...)) }, true},
		} {
			step.does()
			time.Sleep(time.Minute)
			synctest.Wait()
			select {
			case <-changed:
				if !step.moves {
					t.Fatalf("a file %s has what stands in for the node make way", step.name)
				}
			default:
				if step.moves {
					t.Errorf("a file %s has what stands in for the node go on", step.name)
				}
			}
		}
	})
}

// WHAT STANDS IN FOR AN ENGINE ANSWERS WHEREVER IT CAN, and names each address it can't: one
// that another program took must not leave the node's others silent. It keeps the node while
// it does, and never the store, and lets go of both.
//
// Mutation: close the others where one can't be bound, or name the first alone; keep no
// claim, or take the store.
func TestWhatStandsInForAnEngineAnswersWhereverItCan(t *testing.T) {
	t.Parallel()
	cfg := bootstrapForURL(t, "http://127.0.0.1:1")
	written, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	listens := strings.Replace(string(written), "api:\n", "api:\n"+
		"  public:\n    port: 2\n    external_url: https://hooks.example.test\n"+
		"  artifacts:\n    port: 3\n    external_url: https://artifacts.example.test\n", 1)
	if err := os.WriteFile(cfg, []byte(listens), 0o600); err != nil {
		t.Fatal(err)
	}
	flags, err := parseNodeFlags("run", []string{cfg}, t.Output())
	if err != nil {
		t.Fatal(err)
	}
	failed := engineparent.Waiting{Failure: engineparent.Failure{Error: "no broker"}, Tries: 1, Next: time.Now().Add(time.Hour)}
	files, path := nodestart.Beside(filepath.Join(filepath.Dir(cfg), "index.db")), filepath.Join(filepath.Dir(cfg), "index.db")

	taken := errors.New("address already in use")
	c, err := standIn(t.Context(), flags, failed, func(ctx context.Context, addr string) (net.Listener, error) {
		if strings.HasSuffix(addr, ":1") {
			return bindTCP(ctx, "127.0.0.1:0")
		}
		return nil, taken
	}, slog.New(slog.DiscardHandler))
	if !errors.Is(err, taken) || !strings.Contains(err.Error(), ":2:") || !strings.Contains(err.Error(), ":3:") {
		t.Errorf("it says %v, want both addresses it can't answer at", err)
	}
	if c.listeners.api == nil {
		t.Fatal("it answers nowhere, want it to answer at the one address it can")
	}
	at := "http://" + c.listeners.api.addr()
	if status, body := asks(t, at+"/health", ""); status != http.StatusServiceUnavailable || body["status"] != api.StatusEngineFailed {
		t.Errorf("/health = %d %v at the one it can, want 503 %q", status, body, api.StatusEngineFailed)
	}
	if _, err := files.Keep(); !errors.Is(err, nodestart.ErrKept) {
		t.Errorf("another process could be this node beside it (%v)", err)
	}
	release, err := store.Hold(path)
	if err != nil {
		t.Errorf("a command that works offline is refused the store: %v", err)
	} else {
		release()
	}
	socket := c.listeners.api.socket
	c.leave(true)
	if listening(t, socket) {
		t.Errorf("it still listens at %s", at)
	}
	again, err := files.Keep()
	if err != nil {
		t.Errorf("the next engine is refused the node: %v", err)
	}
	again.Release()
}

// THE NODE'S DISK MAY BE WHAT ITS ENGINE FAILS AT, and what stands in for that one says so all
// the same: without the log file, and without a folder to keep the node in.
//
// Mutation: answer nowhere for want of either.
func TestWhatStandsInForAnEngineNeedsNoDisk(t *testing.T) {
	t.Parallel()
	cfg := bootstrapForURL(t, "http://127.0.0.1:1")
	written, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Below a file, where nothing can be made.
	gone := strings.ReplaceAll(string(written), filepath.Dir(cfg), filepath.Join(cfg, "disk"))
	gone += "logging:\n  file:\n    path: " + filepath.Join(cfg, "disk", "crewlet.log") + "\n"
	broken := cfg + ".gone"
	if err := os.WriteFile(broken, []byte(gone), 0o600); err != nil {
		t.Fatal(err)
	}
	flags, err := parseNodeFlags("run", []string{broken}, t.Output())
	if err != nil {
		t.Fatal(err)
	}
	var log lockedBuffer
	c, err := standIn(t.Context(), flags, engineparent.Waiting{Tries: 1}, func(ctx context.Context, _ string) (net.Listener, error) {
		return bindTCP(ctx, "127.0.0.1:0")
	}, slog.New(slog.NewTextHandler(&log, nil)))
	defer c.leave(true)
	if err != nil || c.listeners.api == nil {
		t.Fatalf("it answers nowhere (%v), and said:\n%s", err, log.String())
	}
	if status, body := asks(t, "http://"+c.listeners.api.addr()+"/health", ""); body["status"] != api.StatusEngineFailed {
		t.Errorf("/health = %d %v, want %q", status, body, api.StatusEngineFailed)
	}
	for _, said := range []string{"log_file_unopened", "node_unkept"} {
		if !strings.Contains(log.String(), said) {
			t.Errorf("its log says nothing of what it goes without, want %q:\n%s", said, log.String())
		}
	}
}

// WHERE THERE IS NOTHING TO ANSWER AT, NOTHING IS OPENED: a node that serves no HTTP says no
// more, and one whose file can't be read says why it is silent. So does one that another
// process is, which answers for it here and to the fleet.
//
// Mutation: bind for any of them, or go without the claim whoever has it.
func TestWhatStandsInForAnEngineOpensNothingItDoesNotServe(t *testing.T) {
	t.Parallel()
	bind := func(_ context.Context, addr string) (net.Listener, error) {
		t.Errorf("it binds %s", addr)
		return nil, errors.New("not here")
	}
	cfg, taken := bootstrapForURL(t, "http://127.0.0.1:1"), bootstrapForURL(t, "http://127.0.0.1:1")
	kept, err := nodestart.Beside(filepath.Join(filepath.Dir(taken), "index.db")).Keep()
	if err != nil {
		t.Fatal(err)
	}
	defer kept.Release()
	for name, tc := range map[string]struct {
		args  []string
		fails bool
	}{
		"no port":                     {[]string{cfg, "-api-port", strconv.Itoa(0)}, false},
		"no such file":                {[]string{cfg + ".gone"}, true},
		"a role unknown":              {[]string{cfg, "-roles", "nonsense"}, true},
		"another process is the node": {[]string{taken}, true},
	} {
		flags, err := parseNodeFlags("run", tc.args, t.Output())
		if err != nil {
			t.Fatal(err)
		}
		c, err := standIn(t.Context(), flags, engineparent.Waiting{Tries: 1}, bind, slog.New(slog.DiscardHandler))
		if l := c.listeners; (err != nil) != tc.fails || l.api != nil || l.public != nil || l.artifacts != nil {
			t.Errorf("%s: it answers at %+v and says %v, want it to answer nowhere and to say why: %t", name, l, err, tc.fails)
		}
		if (c.node == nil) != tc.fails {
			t.Errorf("%s: it tells the fleet: %t, want what answers for the node to", name, c.node != nil)
		}
		c.leave(true)
	}
}

// caretakerProbeEnds is what a caretaker in a process of its own ([caretakerProbeEnv]) says last: how
// it ended, and how often it had its parent start the engine and leave the node down.
const caretakerProbeEnds = "probe: the caretaker ended with %v, its parent asked to start the engine %d times and to leave it %d"

// A CARETAKER THAT A SIGNAL ENDS ASKS ITS PARENT FOR NOTHING. Whoever stops the node signals every
// process of it, and this one may have heard before its parent has: asked for an engine then, that one
// would start it, for a node that is on its way down.
//
// Mutation: ask however it ends.
func TestACaretakerThatASignalEndsAsksForNothing(t *testing.T) {
	t.Parallel()
	port, socket := reserveNodeSocket(t)
	url := "http://127.0.0.1:" + strconv.Itoa(port)
	told, err := json.Marshal(engineparent.Waiting{Failure: engineparent.Failure{Error: "no broker"}, Tries: 1})
	if err != nil {
		t.Fatal(err)
	}
	node := startNodeChild(t, "TestACaretakerThatASignalEndsAsksForNothing", socket,
		[]string{bootstrapForURL(t, url)}, caretakerProbeEnv+"="+string(told))
	eventually(t, "it to answer for the node", node.alive, func() bool {
		status, _ := asks(t, url+"/health", "")
		return status == http.StatusServiceUnavailable
	})
	if err := node.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-node.exited
	node.exitedWith(t, drainProbeExit)
	if want := fmt.Sprintf(caretakerProbeEnds, error(nil), 0, 0); !strings.Contains(node.output.String(), want) {
		t.Errorf("it said how it ended otherwise than %q", want)
	}
}

// NOBODY RUNS A CARETAKER BY HAND: it would answer for a node nobody starts.
//
// Mutation: run without a parent.
func TestNobodyRunsACaretakerByHand(t *testing.T) {
	t.Parallel()
	err := runCaretaker(nil, strings.NewReader(""), t.Output(), bindTCP, engineparent.Parent{}, time.Hour)
	if err == nil || !strings.Contains(err.Error(), "`crewlet run` starts this command by itself") {
		t.Errorf("a caretaker with no parent = %v, want what starts it", err)
	}
}
