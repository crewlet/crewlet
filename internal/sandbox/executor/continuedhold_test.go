package executor_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A RUN THAT CONTINUES A SESSION ASKS ITS HOLD UNDER EITHER TOKEN, for every harness
// whose script asks, at the engine host as its box reaches it: a container's 127.0.0.1
// is its own loopback, and a launch whose other wiring lost the route is refused, or
// asks nothing in a session of its own.
//
// Mutations, each red: keep the route out of the other wiring; hand either as it came.
func TestAContinuedRunAsksItsHoldUnderEitherToken(t *testing.T) {
	t.Parallel()
	asks := 0
	for _, harness := range executor.Registered() {
		runner := executor.New(harness)
		if !runner.AsksHold() {
			continue
		}
		asks++
		t.Run(harness.Name(), func(t *testing.T) {
			t.Parallel()
			routedUnderEitherToken(t, runner, "hold", func(continued, fresh string) sandbox.RunRequest {
				return sandbox.RunRequest{Hold: continued, FreshWiring: &sandbox.Wiring{Hold: fresh}}
			})
		})
	}
	if asks == 0 {
		t.Error("no harness's script asks its hold")
	}
}

// AND SAVES ITS NOTES UNDER EITHER, for every harness that saves them as it works.
//
// Mutations, each red: keep the route out of the other wiring; hand either as it came.
func TestAContinuedRunSavesItsNotesUnderEitherToken(t *testing.T) {
	t.Parallel()
	saves := 0
	for _, harness := range executor.Registered() {
		runner := executor.New(harness)
		if _, ok := runner.SavedMemoryDir(); !ok {
			continue
		}
		saves++
		t.Run(harness.Name(), func(t *testing.T) {
			t.Parallel()
			routedUnderEitherToken(t, runner, "memory", func(continued, fresh string) sandbox.RunRequest {
				return sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}, MemorySaves: continued,
					FreshWiring: &sandbox.Wiring{MemorySaves: fresh}}
			})
		})
	}
	if saves == 0 {
		t.Error("no harness saves its notes as it works")
	}
}

// routedUnderEitherToken starts a run that continues a session in a container's box,
// handed one route of the bridge under the token of that session and of one of its own,
// and holds the box to both, each at the engine host as the box reaches it.
func routedUnderEitherToken(t *testing.T, runner *executor.Runner, route string,
	ask func(continued, fresh string) sandbox.RunRequest) {

	t.Helper()
	at := func(host, token string) string { return "http://" + host + ":8000/mcp/" + token + "/" + route }
	fake := sandbox.NewFakeSandbox("box-1").CapReads(boxReadCap)
	fake.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		switch {
		case strings.Contains(cmd, "uname -sm"): // which picks the box's note helper
			return sandbox.ExecResult{Stdout: "Linux x86_64\n"}, nil
		case strings.Contains(cmd, "mr=$(pwd -P)"): // where the harness starts, by which its notes' place goes
			// Its settings files are staged beside that: there are none.
			err := fake.WriteFile(t.Context(), executor.PathsFor(fake).WorkDir()+"/harness-memory-settings", []byte("."))
			return sandbox.ExecResult{Stdout: shellword.LoginAnswer("R" + sandbox.DefaultHome + "/work\x00")}, err
		}
		return sandbox.ExecResult{}, nil
	}
	box := containerLike{fake}
	if err := runner.Install(t.Context(), box); err != nil {
		t.Fatalf("Install: %v", err)
	}
	req := ask(at("127.0.0.1", "continued-token"), at("127.0.0.1", "fresh-token"))
	req.Brief, req.Resume = "b", uuid.NewString()
	if _, err := runner.Start(t.Context(), box, req); err != nil {
		t.Fatalf("Start: %v", err)
	}
	var files strings.Builder
	for _, file := range fake.Files() {
		if strings.Contains(file, "/program-staging/") {
			continue // the box's note helper, past what is read back
		}
		content, err := fake.ReadFile(t.Context(), file)
		if err != nil {
			t.Fatalf("reading %s: %v", file, err)
		}
		files.Write(content)
	}
	written := files.String()
	for _, token := range []string{"continued-token", "fresh-token"} {
		if !strings.Contains(written, at("host.docker.internal", token)) {
			t.Errorf("no file of the box names the %s route of the %s at the engine host", route, token)
		}
		if strings.Contains(written, at("127.0.0.1", token)) {
			t.Errorf("a file of the box names the %s route of the %s at its own loopback", route, token)
		}
	}
}
