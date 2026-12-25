package executor

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/shellword/shellwordtest"
)

// placedStores are the stores a launch places by what the box's login shell answers,
// one of each harness that asks it.
func placedStores(t *testing.T) map[string]linkedStore {
	t.Helper()
	out := map[string]linkedStore{}
	for _, s := range linkedStores(t) {
		if s.row.Reads != nil && s.scope.placed() {
			out[s.runner.harness.Name()] = s
		}
	}
	for _, name := range []string{ClaudeCodeName, QwenCodeName} {
		if _, ok := out[name]; !ok {
			t.Fatalf("no store of %s is placed by its login shell's answer: %v", name, out)
		}
	}
	return out
}

// A LOGIN PROFILE MAY PRINT: with or without a line end, words shaped like the answer's
// own, or as the shell ends. The launch reads the facts it reads without one, restores the
// seat's memory where the harness keeps it, and leaves a box the next turn can take,
// whether or not it carries memory.
//
// Mutations, each red: read the answer from the output's start; take what follows its
// last NUL for a record.
func TestALaunchReadsItsFactsPastWhatTheLoginProfilePrints(t *testing.T) {
	t.Parallel()
	for name, s := range placedStores(t) {
		for prints, profile := range map[string]string{
			"a line":                 "echo welcome\n",
			"no line end":            "printf hi\n",
			"an answer of its own":   `printf 'R/elsewhere\0V9.9.9\0Gx'` + "\n",
			"as the shell ends":      "trap 'echo bye' EXIT\n",
			"an answer as it ends":   "trap 'printf R/elsewhere' EXIT\n",
			"before and as it ends":  "echo welcome; printf hi; trap 'echo bye' EXIT\n",
			"on its error stream":    "echo welcome >&2\n",
			"a last command failing": "echo welcome; false\n",
		} {
			t.Run(name+"/"+prints, func(t *testing.T) {
				t.Parallel()
				box := storesBox(t)
				paths := PathsFor(box)
				facts := func() memoryFacts {
					t.Helper()
					f, err := s.runner.memoryFacts(t.Context(), box, paths, s.row, nil)
					if err != nil {
						t.Fatal(err)
					}
					return f
				}
				silent := facts()
				put(t, paths.Home, ".profile", profile)
				if got := facts(); !reflect.DeepEqual(got, silent) {
					t.Errorf("the facts read %+v, want those of a silent profile, %+v", got, silent)
				}
				for _, mem := range []*sandbox.HarnessMemory{nil, s.memory()} {
					digest := launchMemory(t, s.runner, box, mem, sandbox.MemorySetup{Made: true})
					if mem != nil && !s.holds(s.dir(t, box), mem) {
						t.Errorf("the launch left %s without the seat's files", s.dir(t, box))
					}
					if _, err := s.runner.RevertSetup(t.Context(), box, digest); err != nil {
						t.Errorf("the next turn cannot take the box (memory carried: %v): %v", mem != nil, err)
					}
				}
			})
		}
	}
}

// A LOGIN PROFILE THAT ENDS THE SHELL FAILS THE LAUNCH BY NAME, since no harness starts
// there: the error names the file and who may have written it. The box is kept as its last
// launch left it, and once the file is corrected the next one starts there.
//
// Mutations, each red: say the shell's exit alone; remove the last launch's record
// before the facts are read.
func TestALoginProfileThatEndsTheShellIsNamedAndCostsNoBox(t *testing.T) {
	t.Parallel()
	for name, s := range placedStores(t) {
		for ends, profile := range map[string]string{
			"exits 0":                  "echo welcome\nexit 0\n",
			"exits 3":                  "exit 3\n",
			"does not parse":           "if then\n",
			"sources what is not here": ". /nowhere/env\n",
		} {
			t.Run(name+"/"+ends, func(t *testing.T) {
				t.Parallel()
				box := storesBox(t)
				paths := PathsFor(box)
				last := launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true})
				put(t, paths.Home, ".profile", profile)

				req := sandbox.RunRequest{Memory: s.memory(), MemorySetup: sandbox.MemorySetup{Made: true}}
				setup, err := s.runner.clearMemory(t.Context(), box, paths, req, "")
				if err == nil {
					_, err = s.runner.restoreMemory(t.Context(), box, paths, req, setup)
				}
				if !errors.Is(err, errFactsUnread) {
					t.Fatalf("the launch answered %v, want %v", err, errFactsUnread)
				}
				for _, says := range []string{" in " + paths.Home + "/.profile ", "A setup step, the image or an earlier run"} {
					if !strings.Contains(err.Error(), says) {
						t.Errorf("the error does not say %q: %v", says, err)
					}
				}

				put(t, paths.Home, ".profile", "echo welcome\n")
				reverted, err := s.runner.RevertSetup(t.Context(), box, last)
				if err != nil {
					t.Fatalf("the box is lost: %v", err)
				}
				launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true, Reverted: reverted})
				if !s.holds(s.dir(t, box), s.memory()) {
					t.Errorf("the launch after it left %s without the seat's files", s.dir(t, box))
				}
			})
		}
	}
}

// A GUARD NAMES THE LOGIN PROFILE THAT ENDS THE SHELL, whatever it exits with: a shell that
// ended before the guard's script began is no box without the harness, nor one whose
// harness failed to answer.
//
// Mutation, red a guard each: go by the exit alone.
func TestAGuardNamesTheLoginProfileThatEndsTheShell(t *testing.T) {
	t.Parallel()
	servers := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:1/mcp",
		AlwaysLoaded: true}}
	for name, ask := range map[string]func(ctx context.Context, box sandbox.Sandbox) error{
		"Codex": func(ctx context.Context, box sandbox.Sandbox) error {
			_, err := codexGuard(ctx, box, sandbox.RunRequest{MCPServers: servers}, PathsFor(box), "")
			return err
		},
		"Copilot": func(ctx context.Context, box sandbox.Sandbox) error {
			_, err := copilotGuard(ctx, box, sandbox.RunRequest{}, PathsFor(box), copilotPolicy{})
			return err
		},
		"OpenCode's documents": func(ctx context.Context, box sandbox.Sandbox) error {
			_, err := openCodeDocs(ctx, box, sandbox.RunRequest{}, PathsFor(box))
			return err
		},
		"OpenCode's rules": func(ctx context.Context, box sandbox.Sandbox) error {
			_, err := openCodeAgentRules(ctx, box, sandbox.RunRequest{}, PathsFor(box), nil)
			return err
		},
	} {
		for ends, profile := range map[string]string{"exits 0": "exit 0\n", "prints and exits 0": "echo hi\nexit 0\n",
			"exits 3": "exit 3\n"} {
			_, box, _ := memoryBox(t)
			put(t, box.Home(), ".profile", profile)
			if err := ask(t.Context(), box); err == nil || !strings.Contains(err.Error(), "ended in "+box.Home()+"/.profile ") {
				t.Errorf("%s, a profile that %s: %v, want an error naming it", name, ends, err)
			}
		}
	}
}

// answeringBox answers every command alike.
type answeringBox struct {
	*sandbox.FakeSandbox
	out string
	err error
}

func (b answeringBox) Exec(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{Stdout: b.out}, b.err
}

// THE FILE NAMED IS THE ONE THAT ENDS THE SHELL: the machine's where it does so alone, the
// home's where the machine's gets through, and both where the box does not say.
//
// Mutation, red: name the home's whatever the box answers.
func TestTheLoginProfileNamedIsTheOneThatEndsTheShell(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		out, want string
		err       error
	}{
		"the machine's": {out: "welcome\n", want: " in /etc/profile (exit 3: no such thing)"},
		"the home's":    {out: "hi\n" + shellword.LoginReady + "\n", want: " in /home/u/.profile (exit 3: no such thing)"},
		"no answer":     {err: errors.New("gone"), want: " in /etc/profile or /home/u/.profile (exit 3: no such thing)"},
	} {
		box := answeringBox{sandbox.NewFakeSandbox("box"), c.out, c.err}
		got := loginShellEnded(t.Context(), box, Paths{Home: "/home/u"},
			sandbox.ExecResult{ExitCode: 3, Stderr: "no such thing\n"}, sandbox.ExecOptions{})
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: said %q, want %q in it", name, got, c.want)
		}
	}
}

// ClaudePointMoves is [claudePointMoves], for the external table.
var ClaudePointMoves = claudePointMoves

// NO READ OF A BOX TAKES WHAT ITS LOGIN PROFILE PRINTS FOR THE ANSWER, the rest of
// TestNoReadTakesWhatTheLoginProfilePrintsForItsAnswer's: each answers with a profile that
// prints what it answers with a silent one.
//
// Mutation, red a row each: read an answer from the output's start, or Hermes Agent's off
// its last line.
func TestNoGuardTakesWhatTheLoginProfilePrintsForItsAnswer(t *testing.T) {
	t.Parallel()
	// said is a read's whole answer, its error's words included.
	type said struct{ answer, failed string }
	of := func(answer any, err error) said {
		s := said{answer: fmt.Sprintf("%+v", answer)}
		if err != nil {
			s.failed = err.Error()
		}
		return s
	}
	stand := func(t *testing.T, name, script string) sandbox.Sandbox {
		t.Helper()
		_, box, _ := memoryBox(t)
		WriteHostProgram(t, PathsFor(box).BinDir()+"/"+name, "#!/bin/sh\n"+script)
		return box
	}
	servers := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:1/mcp"}}
	for name, r := range map[string]struct {
		box  func(t *testing.T) sandbox.Sandbox
		ask  func(ctx context.Context, box sandbox.Sandbox) said
		want string
	}{
		"Grok Build's servers": {
			box: func(t *testing.T) sandbox.Sandbox {
				return stand(t, "grok", `echo '{"mcpServers":[{"name":"ours","source":{"type":"requirements","path":"/etc/other.toml"}}]}'`+"\n")
			},
			ask: func(ctx context.Context, box sandbox.Sandbox) said {
				return of(nil, grokServersHeld(ctx, box, sandbox.RunRequest{}, PathsFor(box), []string{"ours"}, nil))
			}, want: "/etc/other.toml"},
		"Codex's configuration, in a box with no codex": {
			box: func(t *testing.T) sandbox.Sandbox { _, box, _ := memoryBox(t); return box },
			ask: func(ctx context.Context, box sandbox.Sandbox) said {
				return of(codexGuard(ctx, box, sandbox.RunRequest{MCPServers: servers}, PathsFor(box), ""))
			}, want: "memoryTool:false"},
		"Codex's point": {
			box: func(t *testing.T) sandbox.Sandbox {
				return codexPointBox(t, map[string]string{"version": "codex-cli " + codexCarryRelease,
					"config": `{"id":2,"result":{"config":{"model":"limited"},"layers":[]}}`, "models": codexPointCatalogue})
			},
			ask: func(ctx context.Context, box sandbox.Sandbox) said {
				return of(NewCodex().ReadBoxPoint(ctx, box, sandbox.PointAsk{Writer: codexCarryRelease}))
			}, want: "Tokens:400000"},
		"Copilot's settings": {
			box: func(t *testing.T) sandbox.Sandbox {
				box := stand(t, "copilot", "echo '{}'\n")
				put(t, "/", PathsFor(box).CopilotHeldSettings(), `{"unknown":1}`)
				return box
			},
			ask: func(ctx context.Context, box sandbox.Sandbox) said {
				return of(copilotGuard(ctx, box, sandbox.RunRequest{}, PathsFor(box), copilotPolicy{}))
			}, want: "aside:true"},
		"the home instructions a run holds": {
			box: func(t *testing.T) sandbox.Sandbox { _, box, _ := memoryBox(t); return box },
			ask: func(ctx context.Context, box sandbox.Sandbox) said {
				return of(checkoutHome{agents: []string{"/none/AGENTS.md", "/none/OTHER.md"}}.homeFile(ctx, box,
					sandbox.RunRequest{}, PathsFor(box)))
			}, want: "/none/AGENTS.md"},
		"OpenCode's documents, in a box with no opencode": {
			box: func(t *testing.T) sandbox.Sandbox { _, box, _ := memoryBox(t); return box },
			ask: func(ctx context.Context, box sandbox.Sandbox) said {
				return of(openCodeDocs(ctx, box, sandbox.RunRequest{}, PathsFor(box)))
			}, want: "[]"},
		"OpenCode's rules, in a box with no opencode": {
			box: func(t *testing.T) sandbox.Sandbox { _, box, _ := memoryBox(t); return box },
			ask: func(ctx context.Context, box sandbox.Sandbox) said {
				return of(openCodeAgentRules(ctx, box, sandbox.RunRequest{}, PathsFor(box), nil))
			}, want: "[]"},
		"Hermes Agent's count": {
			box: func(t *testing.T) sandbox.Sandbox {
				box := stand(t, "hermes", "echo 'crewlet-carry ok 4'\n")
				put(t, "/", PathsFor(box).HermesRunStart(), hermesFixtureTitle+" 0\n")
				return box
			},
			ask: func(ctx context.Context, box sandbox.Sandbox) said {
				n, ok, err := (Hermes{}).storeRequests(ctx, box, PathsFor(box))
				return of(fmt.Sprintf("%d %v", n.requests, ok), err)
			}, want: "4 true"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := r.box(t)
			silent := r.ask(t.Context(), box)
			if !strings.Contains(silent.answer+silent.failed, r.want) {
				t.Fatalf("the premise: under a silent profile the answer is %+v, want %q in it", silent, r.want)
			}
			for prints, profile := range shellwordtest.PrintingProfiles {
				put(t, box.Home(), ".profile", profile)
				if got := r.ask(t.Context(), box); got != silent {
					t.Errorf("a profile printing %s: the answer is %+v, want %+v", prints, got, silent)
				}
			}
		})
	}
}
