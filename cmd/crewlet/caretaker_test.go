package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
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

// A NODE WHOSE ENGINE CAN'T START ANSWERS AT ITS OWN ADDRESS: that it is so to anybody, and
// why to an admin and to whoever waits for the restart that led to it. A command that works
// while the engine is down works beside it. Whoever has put right what it failed at has it
// started there, and waits for the node as after a restart. Told once more, the engine that runs
// by then is left as it is.
//
// Mutation: let the node end with its engine, hold the store, start the caretaker under
// another name, go on waiting for a node whose engine can't run, take no order there, or start
// an engine that runs once more.
func TestANodeWhoseEngineFailsAnswers(t *testing.T) {
	// Not parallel, as every case that boots a whole node here.
	var out lockedBuffer
	url := "http://" + lastingAddr(t)
	cfg := bootstrapForURL(t, url)
	company := companyFile(t, filepath.Dir(cfg), "company.yaml", nil)
	node := runProgram(t, &out, "run", cfg, "-company", company, "-log-format", "json", "-roles", "data,ingress,workers")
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
	alive := func() bool {
		select {
		case <-exited:
			return false
		default:
			return true
		}
	}
	eventually(t, "the engine to start", alive, func() bool { return logOrder(out.String(), "engine_started")[0] >= 0 })

	// A FILE THAT IS RIGHT IN ITSELF, which only a start can find fault with: its broker is
	// to keep its messages below something that is no folder.
	written, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(filepath.Dir(cfg), "stream")
	inAFile := strings.Replace(string(written), folder, filepath.Join(company, "stream"), 1)
	if inAFile == string(written) {
		t.Fatalf("the file names no %s:\n%s", folder, written)
	}
	if err := os.WriteFile(cfg, []byte(inAFile), 0o600); err != nil {
		t.Fatal(err)
	}
	const why = "not a directory"
	// AGAIN WHERE ITS ENGINE STARTS JUST THEN, which takes no order yet.
	tell := func(op string, flags ...string) (said string, err error) {
		t.Helper()
		eventually(t, "the node to take the order", alive, func() bool {
			told := make(chan struct{})
			go func() {
				defer close(told)
				said, _, err = cli(t, append([]string{"fleet", op, "cli-test", cfg}, flags...)...)
			}()
			select {
			case <-told:
			case <-exited:
				t.Fatal("the node ended, and whoever waited for it would ask on for good")
			}
			refused, _ := errors.AsType[*nodeRefusal](err)
			return !comesBack(err) && (refused == nil || refused.Code != string(httpjson.CodeNodeStarting))
		})
		return said, err
	}
	_, refused := tell("restart", "-wait")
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
	if said, stderr, err := configCmd(t, cfg, "import", company); err != nil || !strings.Contains(said, "nothing imported") {
		t.Errorf("a command beside a node whose engine can't run = %v, said %q\n%s", err, said, stderr)
	}

	if err := os.WriteFile(cfg, written, 0o600); err != nil {
		t.Fatal(err)
	}
	const runs = "cli-test runs already.\n"
	// Its own next try may be the one that brings it back.
	if said, err := tell("start", "-wait"); err != nil || said != runs && !strings.Contains(said, "cli-test is back.") {
		t.Errorf("a node that was put right, told to start = %v, said %q", err, said)
	}
	if said, err := tell("start"); err != nil || said != runs {
		t.Errorf("a node that runs, told to start = %v, said %q, want %q", err, said, runs)
	}
	if err := node.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-exited
	if ended != nil {
		t.Errorf("a node that runs again ended with %v when it was told to stop", ended)
	}
}

// fakeParent is a caretaker's parent process, and what that one was asked for.
type fakeParent struct {
	stopped chan struct{}
	again   [][]string
}

func (p *fakeParent) Beside() bool             { return true }
func (p *fakeParent) Stopped() <-chan struct{} { return p.stopped }
func (p *fakeParent) Again(args ...string) error {
	p.again = append(p.again, args)
	return nil
}

// A CARETAKER ENDS ONCE ITS NODE IS TOLD TO START, and has its parent start the engine then:
// here nothing else would. Let go by its parent, it asks that one for nothing.
//
// Mutation: go on until it is let go, end without a word, or ask however it ends.
func TestACaretakerHasTheEngineStartedOnceItsNodeIsToldToStart(t *testing.T) {
	t.Parallel()
	for name, ordered := range map[string]bool{"told to start": true, "let go": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, parent := bootstrapForURL(t, "http://"+lastingAddr(t)), &fakeParent{stopped: make(chan struct{})}
			told, tell := io.Pipe()
			over := make(chan struct{})
			var ended error
			go func() {
				defer close(over)
				ended = runCaretaker([]string{cfg}, told, t.Output(), bindTCP, parent)
			}()
			say := json.NewEncoder(tell)
			if err := say.Encode(engineparent.Waiting{Failure: engineparent.Failure{Error: "no broker"}, Tries: 1}); err != nil {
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
			var asked [][]string
			if ordered {
				asked = [][]string{nil}
				var said string
				eventually(t, "the node to take the order", stands, func() (taken bool) {
					var err error
					said, _, err = cli(t, "fleet", "start", "cli-test", cfg)
					return err == nil
				})
				if want := "cli-test is restarting (down now).\n"; said != want {
					t.Errorf("whoever ordered it reads %q, want %q", said, want)
				}
			} else {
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
			if ended != nil || !reflect.DeepEqual(parent.again, asked) {
				t.Errorf("it ended with %v, having asked its parent for %q, want %q", ended, parent.again, asked)
			}
		})
	}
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
	if again, err := files.Keep(); err != nil {
		t.Errorf("the next engine is refused the node: %v", err)
	} else {
		again()
	}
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
	cfg, kept := bootstrapForURL(t, "http://127.0.0.1:1"), bootstrapForURL(t, "http://127.0.0.1:1")
	release, err := nodestart.Beside(filepath.Join(filepath.Dir(kept), "index.db")).Keep()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for name, tc := range map[string]struct {
		args  []string
		fails bool
	}{
		"no port":                     {[]string{cfg, "-api-port", strconv.Itoa(0)}, false},
		"no such file":                {[]string{cfg + ".gone"}, true},
		"a role unknown":              {[]string{cfg, "-roles", "nonsense"}, true},
		"another process is the node": {[]string{kept}, true},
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

// NOBODY RUNS A CARETAKER BY HAND: it would answer for a node nobody starts.
//
// Mutation: run without a parent.
func TestNobodyRunsACaretakerByHand(t *testing.T) {
	t.Parallel()
	err := runCaretaker(nil, strings.NewReader(""), t.Output(), bindTCP, engineparent.Parent{})
	if err == nil || !strings.Contains(err.Error(), "`crewlet run` starts this command by itself") {
		t.Errorf("a caretaker with no parent = %v, want what starts it", err)
	}
}
