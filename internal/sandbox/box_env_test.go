//go:build unix

package sandbox_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A BOX REACHED AGAIN BRINGS NO ENVIRONMENT OF ITS OWN, in any cell: each command
// there has what it is handed and nothing the box was made with, so a variable the
// next launch does without is not there. The box as made hands every command its
// own, under the command's, one handed over empty too.
//
// Mutation: keep the environment where the box can be reached with it, or lay the
// box's over the command's, and a cell goes red.
func TestABoxReachedAgainBringsNoEnvironmentOfItsOwn(t *testing.T) {
	t.Parallel()
	for placement, backend := range map[sandbox.Placement]func(t *testing.T) sandbox.Provider{
		sandbox.Direct:     func(t *testing.T) sandbox.Provider { return sandbox.LocalOnHost(t, sandbox.Direct) },
		sandbox.Container:  func(t *testing.T) sandbox.Provider { return sandbox.LocalOnHost(t, sandbox.Container) },
		sandbox.Kubernetes: func(t *testing.T) sandbox.Provider { return newKube(t).boxes },
	} {
		t.Run(string(placement), func(t *testing.T) {
			t.Parallel()
			boxes := backend(t)
			holds := func(box sandbox.Sandbox, env map[string]string, want string) {
				t.Helper()
				res, err := box.Exec(t.Context(), `echo "${FIRST-unset} ${BOTH-unset} ${HANDED-unset}"`,
					sandbox.ExecOptions{Env: env})
				if err != nil || res.ExitCode != 0 || res.Stdout != want+"\n" {
					t.Errorf("a command handed %v had %q (exit %d, %q, %v), want %q", env, res.Stdout, res.ExitCode,
						res.Stderr, err, want)
				}
			}
			made, err := boxes.Create(t.Context(), sandbox.Spec{Placement: placement, TurnID: "turn-1",
				Env: map[string]string{"FIRST": "made", "BOTH": "made"}})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			holds(made, nil, "made made unset")
			holds(made, map[string]string{"BOTH": "", "HANDED": "now"}, "made  now")

			for name, reach := range map[string]func() (sandbox.Sandbox, error){
				"Connect": func() (sandbox.Sandbox, error) { return boxes.Connect(t.Context(), made.ID()) },
				"Attach":  func() (sandbox.Sandbox, error) { return boxes.Attach(t.Context(), made.ID()) },
			} {
				again, err := reach()
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				holds(again, nil, "unset unset unset")
				holds(again, map[string]string{"BOTH": "now"}, "unset now unset")
			}
		})
	}
}
