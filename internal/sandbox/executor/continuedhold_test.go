package executor_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A RUN THAT CONTINUES A SESSION ASKS ITS HOLD UNDER EITHER TOKEN, for every harness
// whose script asks, at the engine host as its box reaches it: a container's 127.0.0.1
// is its own loopback, and a launch whose other wiring lost the route is refused, or
// asks nothing in a session of its own.
//
// Mutations, each red: keep the route out of the other wiring; hand either as it came.
func TestAContinuedRunAsksItsHoldUnderEitherToken(t *testing.T) {
	t.Parallel()
	hold := func(host, token string) string { return "http://" + host + ":8000/mcp/" + token + "/hold" }
	asks := 0
	for _, harness := range executor.Registered() {
		runner := executor.New(harness)
		if !runner.AsksHold() {
			continue
		}
		asks++
		t.Run(harness.Name(), func(t *testing.T) {
			t.Parallel()
			fake := sandbox.NewFakeSandbox("box-1").CapReads(boxReadCap)
			fake.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
				if strings.Contains(cmd, "uname -sm") {
					return sandbox.ExecResult{Stdout: "Linux x86_64\n"}, nil // which picks the box's note helper
				}
				return sandbox.ExecResult{}, nil
			}
			box := containerLike{fake}
			if err := runner.Install(t.Context(), box); err != nil {
				t.Fatalf("Install: %v", err)
			}
			if _, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "b", Resume: uuid.NewString(),
				Hold:        hold("127.0.0.1", "continued-token"),
				FreshWiring: &sandbox.Wiring{Hold: hold("127.0.0.1", "fresh-token")}}); err != nil {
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
				if !strings.Contains(written, hold("host.docker.internal", token)) {
					t.Errorf("no file of the box names the hold route of the %s at the engine host", token)
				}
				if strings.Contains(written, hold("127.0.0.1", token)) {
					t.Errorf("a file of the box names the hold route of the %s at its own loopback", token)
				}
			}
		})
	}
	if asks == 0 {
		t.Error("no harness's script asks its hold")
	}
}
