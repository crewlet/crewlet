package sandbox

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
)

// givenOf is what a box is given with token in each credential position: its
// environment, a setup file and a server's header.
func givenOf(token string) Given {
	return Given{
		Env:     map[string]string{"TOOL_TOKEN": token + "-env"},
		Setup:   []SetupStep{{Name: "login", Files: map[string]string{".tool/token": token + "-file"}}},
		Secrets: []string{token + "-env", token + "-file"},
		MCPServers: map[string]MCPServer{"tracker": {Name: "tracker", Transport: TransportHTTP,
			URL: "https://mcp.example.com/", Headers: map[string]string{"Authorization": token + "-header"}}},
	}
}

// waitingForMemory launches t1 on a node whose box line is full, handing it
// what given reads, and runs waited once the launch waits. free gives the line
// back, ended is the launch's end, and stop cancels it.
func waitingForMemory(t *testing.T, given func(context.Context) Given, waited func()) (rig *coordRig,
	free, stop func(), ended <-chan error) {

	t.Helper()
	budget := NewBoxBudget(4, nil)
	rig = newCoordRigWith(t, func(o *CoordinatorOptions) { o.BoxBudget = budget })
	rig.coordinator.boxStarted = true
	held, err := budget.Admit(t.Context(), "", 4, nil)
	if err != nil {
		t.Fatal(err)
	}
	held.Bind("another-box")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	req := launchReq("t1")
	req.BoxWeight, req.Given = 4, given
	done := make(chan error, 1)
	go func() {
		_, err := rig.coordinator.Launch(ctx, rig.manager, req)
		done <- err
	}()
	synctest.Wait()
	if rig.coordinator.MemoryWaits().Launches != 1 {
		t.Fatal("the premise: the launch waits for the node's memory")
	}
	waited()
	return rig, func() { budget.Release("another-box") }, cancel, done
}

// A BOX IS GIVEN WHAT ITS SEAT HAS ONCE THE LAUNCH'S WAITS ARE OVER. A token
// may be issued for ten minutes, and a launch may wait longer for its node's
// memory, so what the box is given is read once, after that wait and before
// the box exists: its environment, its setup, its servers, and the values its
// session is scrubbed of, which its maker holds before the box runs anything.
//
// Mutations, each red: read it before the wait; read it twice; read it once
// the box is made; hand the box's maker no secrets.
func TestABoxIsGivenWhatItsSeatHasOnceTheLaunchsWaitsAreOver(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		now, reads, boxed := "before", 0, false
		var provider *FakeProvider
		rig, free, _, ended := waitingForMemory(t, func(context.Context) Given {
			reads++
			boxed = boxed || provider.Box("box-1") != nil
			return givenOf(now)
		}, func() { now = "after" })
		provider = rig.provider
		if reads != 0 {
			t.Fatalf("what the box is given was read %d times while the launch waited", reads)
		}
		free()
		if err := <-ended; err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if reads != 1 || boxed {
			t.Fatalf("what the box is given was read %d times, with a box already made %v; want once, before it",
				reads, boxed)
		}
		spec, started := rig.provider.SpecOf("box-1"), rig.runner.Started()
		for _, want := range []string{"after-env", "after-file", "after-header"} {
			if !slices.Contains(spec.Secrets, want) {
				t.Errorf("the box was made without %q among its secrets: %q", want, spec.Secrets)
			}
		}
		file, err := rig.provider.Box("box-1").ReadFile(t.Context(), ".tool/token")
		if err != nil || string(file) != "after-file" {
			t.Errorf("the box's setup wrote %q (%v), want the token as it is now", file, err)
		}
		if len(started) != 1 || spec.Env["TOOL_TOKEN"] != "after-env" || started[0].Env["TOOL_TOKEN"] != "after-env" ||
			started[0].MCPServers["tracker"].Headers["Authorization"] != "after-header" {
			t.Errorf("the box was made with %v and its job started as %+v, want each token as it is now",
				spec.Env, started)
		}
	})
}

// A LAUNCH THAT ENDS WAITING ISSUES NOTHING: what its box would have been given
// is never read.
//
// Mutation: read it before the wait, and it goes red.
func TestALaunchThatEndsWaitingReadsNothingForItsBox(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		reads := 0
		_, _, stop, ended := waitingForMemory(t, func(context.Context) Given {
			reads++
			return Given{}
		}, func() {})
		stop()
		if err := <-ended; err == nil || reads != 0 {
			t.Fatalf("a launch stopped while it waited ended %v over %d reads, want an error and none", err, reads)
		}
	})
}

// A TURN'S NEXT JOB, ITS BOX LOST, IS GIVEN WHAT ITS SEAT HAS THEN: nothing the
// first launch read reaches the second box, its job or its secrets.
//
// Mutation: keep the first launch's answer for the turn, and it goes red.
func TestARelaunchAfterALostBoxReusesNothingItsFirstLaunchRead(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, _ := keepingRig(t)
		tokens := []string{"first", "second"}
		reads := 0
		started := relaunchedOverPasses(t, rig, func(req *LaunchRequest) {
			req.Given = func(context.Context) Given {
				reads++
				if reads == 2 {
					rig.provider.Vanish("box-1", true)
				}
				return givenOf(tokens[reads-1])
			}
		})
		if len(started) != 2 || reads != 2 || rig.provider.Box("box-2") == nil {
			t.Fatalf("%d jobs started over %d reads, want two over two, the second in a new box", len(started), reads)
		}
		spec, job := rig.provider.SpecOf("box-2"), started[1]
		if spec.Env["TOOL_TOKEN"] != "second-env" || !slices.Contains(spec.Secrets, "second-header") {
			t.Errorf("the new box was made with %v and the secrets %q, want the second read's", spec.Env, spec.Secrets)
		}
		for what, held := range map[string]string{
			"box": fmt.Sprintf("%+v", spec), "job": fmt.Sprintf("%+v %+v %s", job.Env, job.MCPServers, job.System),
		} {
			for _, old := range []string{"first-env", "first-file", "first-header"} {
				if strings.Contains(held, old) {
					t.Errorf("the new %s holds %q, which the first launch read", what, old)
				}
			}
		}
	})
}
