package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// A NODE WHOSE BROKER CONNECTION IS CLOSED FOR GOOD SAYS WHY, AND COMES BACK BY ITSELF.
//
// A real process pointed at an operator's NATS server that then refuses it
// (credentials rotated), so the client closes the connection for good, and the
// lease connection with it. Its engine must stop by a signal's shutdown (drain,
// then teardown), naming the cause and the setting to change, and another starts
// once the server admits the node again, with nobody touching it.
//
// Mutation: wait on the signal context alone in runEngine, or return nil after the
// shutdown, and no engine follows; skip the shutdown, and the order row is red, and the
// copy's where the engine lets go of it before it says why it ended. The
// drain line's choice is TestTheDrainLineSaysWhatTheLostConnectionDecides's.
func TestANodeThatLosesItsBrokerForGoodSaysWhyAndComesBack(t *testing.T) {
	// Not parallel, for the drain probe's reason: a whole node in a second
	// process.
	const token = "the-one-this-node-holds"
	srv := externaltest.Start(t, queue.MaxPayloadBytes, func(o *server.Options) {
		o.Authorization = token
	})

	dir := t.TempDir()
	boot := writeFile(t, dir, "crewlet.yaml", fmt.Sprintf(`node:
  id: lost-broker-probe
store:
  path: %s
stream:
  type: nats
  url: %s
  token: %s
coordination:
  type: embedded-kv
secrets:
  active_key_id: lost-broker-probe
  keys:
    - id: lost-broker-probe
      material: %s
api:
  port: 0
backup:
  enabled: false
`, filepath.Join(dir, "crewlet.db"), srv.URL(), token, testKeyMaterial(t)))

	var output lockedBuffer
	node := runProgram(t, &output, "run", "-config", boot, "-log-format", "json")
	// THE TEMPORARY DIRECTORY, so the default -company path names nothing
	// this package's own directory might hold.
	node.Dir = dir
	alive, stop := startedNode(t, node, &output)
	logged := func(message string) int { return strings.Count(output.String(), `"msg":"`+message+`"`) }
	eventually(t, "the node to start", alive, func() bool { return logged("engine_started") == 1 })

	// THE OPERATOR'S GESTURE: the server's credentials rotated under the
	// running node, which it then no longer admits, and put back.
	srv.RestartAs(func(o *server.Options) { o.Authorization = "rotated" })
	eventually(t, "the engine to stop itself", alive, func() bool { return logged("engine_retry_scheduled") == 1 })
	srv.RestartAs(func(o *server.Options) { o.Authorization = token })
	eventually(t, "the next engine to start", alive, func() bool { return logged("engine_started") == 2 })
	stop()

	// THE SENTENCE, on main's own line: what closed, why, and what to change.
	var said string
	for line := range strings.SplitSeq(output.String(), "\n") {
		if strings.HasPrefix(line, "crewlet: ") {
			said = line
		}
	}
	if said == "" {
		t.Fatal("the engine ended without main's `crewlet: ` line naming why")
	}
	for _, want := range []string{"the node stopped itself", "stream",
		"closed this node's connection for good", "Authorization Violation",
		"stream.token", srv.HostPort()} {
		if !strings.Contains(said, want) {
			t.Errorf("the exit line %q does not say %q", said, want)
		}
	}
	if strings.Contains(said, token) {
		t.Errorf("the exit line %q carries the token the node signs in with", said)
	}
	// AND THE DEPLOYMENT GUIDE PRINTS ITS EXAMPLE AS main DOES: everything
	// main and the engine put in front of the backend's own sentence, which
	// the jetstream suite holds to the guide's example on its own.
	if at := strings.Index(said, "jetstream: "); at < 0 {
		t.Errorf("the exit line %q does not carry the backend's sentence", said)
	} else {
		guide, err := os.ReadFile(filepath.Join(sourcetree.Root(t),
			"docs", "guides", "deployment.md"))
		if err != nil {
			t.Fatalf("read the deployment guide: %v", err)
		}
		if prefix := said[:at+len("jetstream: ")]; !strings.Contains(string(guide), "\n"+prefix) {
			t.Errorf("docs/guides/deployment.md prints no exit line starting %q, "+
				"which is how main writes one", prefix)
		}
	}

	// AND THE DRAIN SAYS IT WAITS FOR NOTHING. The connection lost is the
	// queue's own, the one every delivery is acknowledged over, so the drain
	// cancels the turns still running rather than finishing them for a peer
	// to run again — and the line an operator reads before it must not
	// promise that they finish first.
	var draining struct {
		Detail string `json:"detail"`
	}
	for line := range strings.SplitSeq(output.String(), "\n") {
		var record struct {
			Msg string `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Msg == "engine_draining" {
			_ = json.Unmarshal([]byte(line), &draining)
			break
		}
	}
	if !strings.Contains(draining.Detail, "cancelled rather than waited for") {
		t.Errorf("engine_draining says %q: the queue's own connection is gone, so "+
			"the line should say the running turns are cancelled and the drain "+
			"ends at once", draining.Detail)
	}

	// AND THROUGH THE ORDINARY SHUTDOWN: said, drained, stopped — the order a
	// signal takes, with the fatal line where the signal would be.
	order := logOrder(output.String(), "engine_fatal", "engine_draining",
		"drain_complete", "engine_stopped", "run_failed")
	if !slices.IsSorted(order) || slices.Contains(order, -1) {
		t.Errorf("the shutdown ran out of order or in part: engine_fatal, "+
			"engine_draining, drain_complete, engine_stopped and run_failed "+
			"logged at lines %v", order)
	}

	// AND ALL OF IT IS IN WHAT THE NODE KEEPS TO ANSWER WITH, the line that says why among it, and the next
	// engine's start after it: whoever asks what went wrong asks the node, from anywhere.
	kept, err := os.ReadFile(filepath.Join(dir, "crewlet.db.log"))
	if err != nil {
		t.Fatalf("the node keeps no copy of its log: %v", err)
	}
	order = logOrder(string(kept), "engine_started", "engine_fatal", "engine_draining",
		"drain_complete", "engine_stopped", "run_failed")
	if started := strings.Count(string(kept), `"msg":"engine_started"`); !slices.IsSorted(order) ||
		slices.Contains(order, -1) || started != 2 {
		t.Errorf("the node's own copy has the shutdown at lines %v and %d starts, want all of it in order and both",
			order, started)
	}

	// AND THE START SAID WHAT ITS TIER A IS WORTH KNOWING before it built
	// the engine: this document leaves its backups to somebody it does not name,
	// so it carries that advisory, and a node booted from it logs the line
	// whether or not anybody ever ran `crewlet validate` on the file.
	if order := logOrder(output.String(), "config_advisory", "engine_starting"); !slices.IsSorted(order) ||
		slices.Contains(order, -1) {
		t.Errorf("config_advisory and engine_starting logged at lines %v, want the "+
			"advisory first", order)
	}
}

// THE DRAIN LINE SAYS WHAT THE LOST CONNECTION DECIDES: with the queue's own
// closed for good the running turns are cancelled; with another's loss
// reported while the queue's own is down, the line says both outcomes, since
// the queue's own decides and has not yet; otherwise they finish first.
//
// Mutant: the down-too branch dropped — the second row promises they finish.
// Mutant: the closed-for-good branch dropped — the first row does.
func TestTheDrainLineSaysWhatTheLostConnectionDecides(t *testing.T) {
	t.Parallel()
	const finish, probes, press = "the turns already running finish", "/ready answers 503", "an interrupt"
	for _, c := range []struct {
		name      string
		c         drainCase
		want, not string
	}{
		{"the queue's own closed for good", drainCase{acksLost: true},
			"closed for good, so nothing the turns still running conclude", finish},
		{"another lost, the queue's own down", drainCase{ownDown: true},
			"down too: if it is closed for good", "until they have"},
		{"a signal, or another lost with the queue's own up", drainCase{},
			finish + " before this node stops; until they have, " + probes, "cancelled"},
	} {
		line := drainLine(0, c.c, finish, probes, press)
		detail := fmt.Sprint(line[slices.Index(line, any("detail"))+1])
		if !strings.Contains(detail, c.want) || strings.Contains(detail, c.not) {
			t.Errorf("%s: the drain says %q, want %q and not %q", c.name, detail, c.want, c.not)
		}
	}
}
