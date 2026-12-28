package executor_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// hermesQuestions is each question a launch puts to a box's Hermes about its settings.
var hermesQuestions = map[string]func(context.Context, sandbox.Sandbox) error{
	"whose a name is": func(ctx context.Context, b sandbox.Sandbox) error {
		_, err := executor.NewHermes().ProviderIDs(ctx, b, []string{"somebody"})
		return err
	},
	"its release": func(ctx context.Context, b sandbox.Sandbox) error {
		_, err := executor.NewHermes().HarnessRelease(ctx, b)
		return err
	},
	"where it calls one": func(ctx context.Context, b sandbox.Sandbox) error {
		_, err := executor.NewHermes().ProviderHomes(ctx, b, []string{"openrouter"})
		return err
	},
}

// A QUESTION NOTHING IN A CONTAINER HEARD IS TOLD FROM ONE HERMES COULD NOT ANSWER: a runtime
// that runs no exec there exits as a command does, so the exit says neither.
//
// Mutation: go by the exec's error alone, at either ask.
func TestAContainerThatTakesNoExecHeardNoQuestion(t *testing.T) {
	homes := t.TempDir()
	box := containerBackendIn(t, homes)(t)
	t.Parallel()
	container := filepath.Join(homes, sandbox.ContainerPrefix+box.ID())
	for name, ask := range hermesQuestions {
		if err := ask(t.Context(), box); err == nil || errors.Is(err, sandbox.ErrUnheard) {
			t.Errorf("%s, of a box with no Hermes: %v, want an answer that says nothing", name, err)
		}
	}
	if err := os.Rename(container, container+".stopped"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Rename(container+".stopped", container) })
	for name, ask := range hermesQuestions {
		err := ask(t.Context(), box)
		if why, _ := sandbox.WhyOf(err); !errors.Is(err, sandbox.ErrUnheard) || why != sandbox.WhyProviderUnavailable {
			t.Errorf("%s, of a container that takes no exec: %v (%q), want it told as heard by nothing, for a wait to clear", name, err, why)
		}
	}
}

// scriptedShells is a box whose shells answer as answer has it, a login shell's word left out
// where it does: a [sandbox.FakeSandbox] says that for every one of them.
type scriptedShells struct {
	*sandbox.FakeSandbox
	answer func(cmd string) (sandbox.ExecResult, error)
	asked  bool
}

func (b *scriptedShells) Exec(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if !strings.Contains(cmd, shellword.LoginReady) {
		return b.FakeSandbox.Exec(ctx, cmd, opts)
	}
	return b.answer(cmd)
}

// WHAT SAYS THAT A QUESTION WAS HEARD IS THE LOGIN SHELL'S OWN WORD: an exec that failed or
// ended without it is heard by nothing, and one killed at its bound says neither. A PROFILE
// THAT ENDS THE SHELL is a person's to put right, so it is no wait's to clear; a box that
// answers again by the next exec is.
//
// Mutations, each red: take a kill at the bound for a question nobody heard, or a failed exec
// for one heard; class an ended profile as the provider's; blame one for a box back again;
// leave a profile that loses the output out of the error.
func TestAQuestionIsHeardByTheLoginShellsOwnWord(t *testing.T) {
	t.Parallel()
	const refused = "Error response from daemon: container is not running"
	down := sandbox.ExecResult{ExitCode: 1, Stderr: refused}
	ready := sandbox.ExecResult{Stdout: shellword.LoginAnswer("")}
	for name, tc := range map[string]struct {
		asked, alone, again sandbox.ExecResult // the question, then a plain shell and a login shell
		err                 error
		unheard             bool
		why                 sandbox.Why
		says                string
	}{
		"nothing runs in the box":     {asked: down, alone: down, again: down, unheard: true, why: sandbox.WhyProviderUnavailable, says: refused},
		"the box is back by the next": {asked: down, alone: ready, again: ready, unheard: true, why: sandbox.WhyProviderUnavailable, says: refused},
		"a profile ends the shell":    {asked: sandbox.ExecResult{ExitCode: 3}, alone: ready, again: sandbox.ExecResult{ExitCode: 3}, unheard: true, says: ".profile"},
		"a profile loses the output":  {asked: sandbox.ExecResult{}, alone: ready, again: sandbox.ExecResult{}, unheard: true, says: "sends it elsewhere"},
		"the exec failed":             {err: sandbox.Because(sandbox.WhyProviderUnavailable, errors.New("reset")), unheard: true, why: sandbox.WhyProviderUnavailable, says: "reset"},
		"timed out in its profile":    {asked: sandbox.ExecResult{ExitCode: 124}},
		"killed in its profile":       {asked: sandbox.ExecResult{ExitCode: 137}},
		"heard, and no Hermes there":  {asked: sandbox.ExecResult{ExitCode: 127, Stdout: shellword.LoginAnswer("")}},
	} {
		for question, ask := range hermesQuestions {
			t.Run(name+", "+question, func(t *testing.T) {
				t.Parallel()
				box := &scriptedShells{FakeSandbox: sandbox.NewFakeSandbox("box-1")}
				box.answer = func(cmd string) (sandbox.ExecResult, error) {
					switch {
					case !strings.HasPrefix(cmd, "sh -lc ") && !strings.Contains(cmd, "hermes"):
						return tc.alone, nil
					case !box.asked:
						box.asked = true
						return tc.asked, tc.err
					default:
						return tc.again, nil
					}
				}
				err := ask(t.Context(), box)
				if why, _ := sandbox.WhyOf(err); err == nil || errors.Is(err, sandbox.ErrUnheard) != tc.unheard || why != tc.why ||
					!strings.Contains(err.Error(), tc.says) {
					t.Errorf("the question's error is %v (%q), want heard by nothing %v, for %q, naming %q", err, why, tc.unheard, tc.why, tc.says)
				}
			})
		}
	}
}

// A QUESTION WHOSE SCRIPT COULD NOT BE WRITTEN WAS HEARD BY NOBODY: Hermes never started.
//
// Mutation: hand the write's failure on without [sandbox.ErrUnheard].
func TestAQuestionThatCouldNotBeWrittenIsHeardByNothing(t *testing.T) {
	t.Parallel()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = box.Close(context.WithoutCancel(t.Context())) })
	if err := os.MkdirAll(filepath.Join(paths(box).HermesProviders(), "in-its-place"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"whose a name is", "where it calls one"} {
		if err := hermesQuestions[name](t.Context(), box); !errors.Is(err, sandbox.ErrUnheard) {
			t.Errorf("%s: %v, want it told as heard by nothing", name, err)
		}
	}
}
