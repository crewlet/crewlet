package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
)

// aFleetsRecord is a broker and the fleet's record of the nodes away on it, which is there before
// any node says anything on it, as a fleet's is, and what it says of failed-node.
func aFleetsRecord(t *testing.T) (broker string, fleet *kv.FleetStore, said func() *coord.NodeAway) {
	t.Helper()
	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	nc, err := nats.Connect(srv.URL(), nats.Token(externaltest.Token))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := jsapi.Account().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	fleet, err = kv.OpenFleet(t.Context(), js, kv.FleetConfig{
		Reach:         kv.AcrossLink,
		MaxRateWindow: coord.MaxRateWindow, MaxClaimTTL: coord.MaxClaimTTL, LedgerRetention: coord.LedgerRetention,
		FireRetention: coord.FireRetention, FollowRetention: coord.FollowRetention,
		RebaseRetention: coord.RebaseRetention, BudgetRetention: coord.BudgetRetention,
		StatusFreshness: coord.StatusFreshness, CustodyRetention: coord.CustodyRetention,
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv.URL(), fleet, func() *coord.NodeAway {
		away, err := fleet.NodesAway(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if n, there := away.Of("failed-node"); there {
			return &n
		}
		return nil
	}
}

// wasKilledStarting has the record say of failed-node what process left as it was killed in its
// start, after tries that failed before it.
func wasKilledStarting(t *testing.T, fleet *kv.FleetStore, process string, tries int) {
	t.Helper()
	record, err := fleet.NodesAway(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	clock := fleettime.New(nil, nil)
	record, err = record.With(coord.NodeAway{Node: "failed-node", Boot: process, Reason: coord.AwayRestart,
		State: coord.AwayStarting, Since: time.Now().UTC(), Until: clock.DeadlineIn(-time.Second),
		Failed: &coord.NodeFailure{Error: "it was killed", Tries: tries, Since: time.Now().UTC()}}, clock)
	if err != nil {
		t.Fatal(err)
	}
	if _, landed, err := fleet.SetNodesAway(t.Context(), record); err != nil || !landed {
		t.Fatal(landed, err)
	}
}

// failedNodesFile is failed-node's configuration on broker, in dir and with its API at addr: a node
// that has run before.
func failedNodesFile(t *testing.T, dir, broker, addr string) string {
	t.Helper()
	path, port := filepath.Join(dir, "crewlet.db"), addr[strings.LastIndexByte(addr, ':')+1:]
	if err := nodestart.Beside(path).Started(); err != nil {
		t.Fatal(err)
	}
	return writeFile(t, dir, "crewlet.yaml", fmt.Sprintf("node:\n  id: failed-node\nstore:\n  path: %s\n"+
		"stream:\n  type: nats\n  url: %s\n  token: %s\ncoordination:\n  type: embedded-kv\n"+
		"api:\n  host: 127.0.0.1\n  port: %s\n  external_url: http://%s\n  auth:\n    admin: serve\n"+
		"    tokens:\n      - id: ops\n        token: %s\n        grants: [admin]\nbackup:\n  enabled: false\n",
		path, broker, externaltest.Token, port, addr, cliFixtureToken)+fixtureKeyring)
}

// WHAT SAYS OF AN ENGINE THAT IT FAILED SAYS WHICH ONE: where that one's last word never landed, the
// record goes on saying that it is starting, and what failed there is this failure and no other. It says
// so BY THE SETTINGS THE NODE CAME UP WITH LAST: the ones it tries may be the wrong way to the fleet.
//
// Mutation: leave out which engine it was, as what stands in for it, or as the engine on its own; or go by
// the node's file as it lies there.
func TestAnEngineThatFailedIsCountedOnce(t *testing.T) {
	// Not parallel, as every case that boots a whole node here.
	broker, fleet, said := aFleetsRecord(t)
	const failed = "failed-node:1"
	quiet := slog.New(slog.DiscardHandler)
	byItself := func(t *testing.T, flags *nodeFlags, node nodestart.Files) {
		start := &engineStart{parent: &hearsEngine{}, flags: flags, node: node, kept: true, process: failed,
			file: engineFile(t.Context(), flags.cfg, quiet)}
		t.Cleanup(start.file.end)
		start.over(errors.New("no such key"), quiet)
	}
	for name, tells := range map[string]func(t *testing.T, flags *nodeFlags, node nodestart.Files){
		"by what stands in for it": func(t *testing.T, flags *nodeFlags, _ nodestart.Files) {
			at := time.Now().UTC()
			c, err := standIn(t.Context(), flags, engineparent.Waiting{Failure: engineparent.Failure{Error: "no such key",
				Process: failed}, Tries: 1, Since: at, Next: at.Add(time.Hour)}, bindTCP, quiet)
			t.Cleanup(func() { c.leave(false) })
			if err != nil {
				t.Fatal(err)
			}
		},
		"by itself, with nothing beside it": func(t *testing.T, flags *nodeFlags, node nodestart.Files) {
			byItself(t, flags, node)
		},
		"by itself, as it tries another broker": func(t *testing.T, flags *nodeFlags, node nodestart.Files) {
			changesFile(t, *flags.cfg.bootstrap, broker, "nats://127.0.0.1:1")
			byItself(t, flags, node)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			flags, err := parseNodeFlags("run", []string{failedNodesFile(t, dir, broker, lastingAddr(t))}, t.Output())
			if err != nil {
				t.Fatal(err)
			}
			wasKilledStarting(t, fleet, failed, 5)
			tells(t, flags, nodestart.Beside(filepath.Join(dir, "crewlet.db")))
			eventually(t, "the fleet to hear why the engine can't run", func() bool { return true }, func() bool {
				n := said()
				return n != nil && n.Failed != nil && n.Failed.Error == "no such key"
			})
			if n := said(); n.Failed.Tries != 6 {
				t.Errorf("after 5 that failed the engine is said to have failed %d times, want 6", n.Failed.Tries)
			}
		})
	}
}

// THE FLEET HEARS OF A NODE WHOSE ENGINE CAN'T RUN FROM WHAT STANDS IN FOR THAT ONE: why it
// can't, nothing more once the node is stopped, which one signal does, and that it owes its
// return as another engine starts. That one gets no further here than to be started, so what was
// said last stands. HOW OFTEN IT FAILED IS EVERY START'S, the one that was killed as it started
// and could say nothing included, and this one, which says nothing of itself either: it fails
// before it takes any part in the fleet.
//
// Mutation: tell nobody, or have either end of the wait said for the other; say that the engine
// that fails is the one the record still says is starting.
func TestTheFleetHearsFromWhatStandsInForAnEngine(t *testing.T) {
	// Not parallel, as every case that boots a whole node here.
	broker, fleet, said := aFleetsRecord(t)
	dir, held := t.TempDir(), lastingAddr(t)
	taken, err := bindTCP(t.Context(), held)
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	cfg := failedNodesFile(t, dir, broker, held)
	program := filepath.Join(dir, "crewlet")
	if err := os.Symlink(os.Args[0], program); err != nil {
		t.Fatal(err)
	}
	start := func() (alive func() bool, stop func()) {
		var out lockedBuffer
		cmd := runProgram(t, &out, "run", cfg, "-log-format", "json")
		cmd.Path, cmd.Args[0], cmd.Dir = program, program, dir
		hold, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan struct{})
		go func() { _ = cmd.Wait(); close(exited) }()
		t.Cleanup(func() {
			_, _ = cmd.Process.Kill(), hold.Close()
			<-exited
			if t.Failed() {
				t.Logf("a node said:\n%s", out.String())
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
		eventually(t, "the fleet to hear why the engine can't run", alive, func() bool {
			n := said()
			return n != nil && n.State == coord.AwayFailed && n.Failed != nil
		})
		return alive, func() {
			t.Helper()
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			if <-exited; cmd.ProcessState.ExitCode() != 1 {
				t.Errorf("a node stopped while its engine couldn't run ended with %v, want its engine's status 1",
					cmd.ProcessState)
			}
		}
	}

	_, stop := start()
	n := said()
	if n.Reason != coord.AwayRestart || !strings.Contains(n.Failed.Error, "address already in use") ||
		n.Failed.Tries != 1 || n.Failed.NextTry.IsZero() {
		t.Errorf("the fleet is told %+v with %+v, want why the engine can't run, at its first try, and when the next is",
			n, n.Failed)
	}
	if stop(); said() != nil {
		t.Errorf("a node that was stopped is still said to be away: %+v", said())
	}

	wasKilledStarting(t, fleet, "failed-node:killed", 5)
	alive, _ := start()
	first := said().Failed
	if first.Tries != 7 {
		t.Errorf("after 5 that failed and one that was killed the engine is said to have failed %d times, want 7", first.Tries)
	}
	// It stays for as long as the case holds the node's standard input.
	next := filepath.Join(dir, "next")
	if err := programtest.WriteFile(next, []byte("#!/bin/sh\nexec cat > /dev/null\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, program); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the node to be started again", alive, func() bool {
		n := said()
		if n == nil {
			t.Fatal("a node that is started again is said to be nowhere")
		}
		return n.State == coord.AwayGone
	})
	if n := said(); n.Failed == nil || n.Failed.Error != first.Error || !n.Failed.NextTry.IsZero() {
		t.Errorf("while the next engine starts the fleet is told %+v with %+v, want what the last one failed at",
			n, n.Failed)
	}
}
