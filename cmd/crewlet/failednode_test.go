package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
)

// THE FLEET HEARS OF A NODE WHOSE ENGINE CAN'T RUN FROM WHAT STANDS IN FOR THAT ONE: why it
// can't, nothing more once the node is stopped, which one signal does, and that it owes its
// return as another engine starts. That one gets no further here than to be started, so what was
// said last stands.
//
// Mutation: tell nobody, or have either end of the wait said for the other.
func TestTheFleetHearsFromWhatStandsInForAnEngine(t *testing.T) {
	// Not parallel, as every case that boots a whole node here.
	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	nc, err := nats.Connect(srv.URL(), nats.Token(externaltest.Token))
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, err := jsapi.Account().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	// The record is there before the node says anything on it, as a fleet's is.
	fleet, err := kv.OpenFleet(t.Context(), js, kv.FleetConfig{
		Reach:         kv.AcrossLink,
		MaxRateWindow: coord.MaxRateWindow, MaxClaimTTL: coord.MaxClaimTTL, LedgerRetention: coord.LedgerRetention,
		FireRetention: coord.FireRetention, FollowRetention: coord.FollowRetention,
		RebaseRetention: coord.RebaseRetention, BudgetRetention: coord.BudgetRetention,
		StatusFreshness: coord.StatusFreshness, CustodyRetention: coord.CustodyRetention,
	})
	if err != nil {
		t.Fatal(err)
	}
	said := func() *coord.NodeAway {
		away, err := fleet.NodesAway(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if n, there := away.Of("failed-node"); there {
			return &n
		}
		return nil
	}

	dir, held := t.TempDir(), lastingAddr(t)
	taken, err := bindTCP(t.Context(), held)
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	port := held[strings.LastIndexByte(held, ':')+1:]
	path := filepath.Join(dir, "crewlet.db")
	cfg := writeFile(t, dir, "crewlet.yaml", fmt.Sprintf("node:\n  id: failed-node\nstore:\n  path: %s\n"+
		"stream:\n  type: nats\n  url: %s\n  token: %s\ncoordination:\n  type: embedded-kv\n"+
		"api:\n  host: 127.0.0.1\n  port: %s\n  external_url: http://%s\n  auth:\n    admin: serve\n"+
		"    tokens:\n      - id: ops\n        token: %s\n        grants: [admin]\nbackup:\n  enabled: false\n",
		path, srv.URL(), externaltest.Token, port, held, cliFixtureToken)+fixtureKeyring)
	if err := nodestart.Beside(path).Started(); err != nil {
		t.Fatal(err)
	}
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

	alive, _ := start()
	first := said().Failed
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
