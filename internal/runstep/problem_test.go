package runstep_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/runstep"
)

// STEPS THAT WENT WRONG ALIKE ARE ONE PROBLEM, whatever harness ran them and
// whatever paths, numbers and quoted names each run had; steps that went wrong
// differently are two; and one whose words say too little is none, so nothing
// counts it with another like it.
//
// Mutations, each red: digest the line as it stands; keep what it quotes; open a
// quote at an apostrophe; take an error of two words; put the tool in the digest;
// keep the exit code; read Codex's command by its shell, or one by the directory
// it steps into; read a program no box has as plain words.
func TestStepsThatWentWrongAlikeAreOneProblem(t *testing.T) {
	t.Parallel()
	step := func(tool, call, first, last string) runstep.Step {
		return runstep.Step{Tool: tool, Call: call, Made: 1, Failed: 1, At: 1, Of: 1, First: first, Last: last}
	}
	of := func(s runstep.Step) string { return runstep.NewMark(s, runstep.CauseSetup, "").Problem }
	seen := map[string]string{}
	for name, alike := range map[string][]runstep.Step{
		"a program the box lacks, by every shell's words": {
			step("Bash", "gh pr view 12", "exit code 127: (eval):1: command not found: gh", ""),
			step("Bash", "make open", "exit code 2: building (+3 more line(s))", "zsh:4: command not found: gh"),
			step("shell", "gh issue list --limit 5", "exit code 127: /bin/bash: line 1: gh: command not found", ""),
			step("bash", "gh auth status", "exit code 127: bash: gh: command not found", ""),
			step("Bash", "gh pr list", "exit code 127: /bin/sh: 1: gh: not found", ""),
			step("Bash", "gh pr list", "exit code 127: sh: gh: not found", ""),
		},
		"another program": {step("Bash", "jq . a.json", "exit code 127: (eval):1: command not found: jq", "")},
		"one with a number in its name": {
			step("Bash", "python3 a.py", "exit code 127: (eval):1: command not found: python3", ""),
			step("Bash", "python3 b.py", "exit code 127: /bin/bash: line 1: python3: command not found", ""),
		},
		"another with one": {step("Bash", "pip3 install x", "exit code 127: (eval):1: command not found: pip3", "")},
		"a file that is not there": {
			step("Bash", "ls /srv/alpha", "ls: cannot access '/srv/alpha': No such file or directory", ""),
			step("Bash", "ls beta", "LS: cannot access 'beta': no such file or directory", ""),
		},
		"an apostrophe before a quoted name": {
			step("Bash", "psql", "can't open 'alpha': no such table", ""),
			step("Bash", "psql", "can't open ‘beta’: no such table", ""),
		},
		"an error of two words, by its call": {
			step("Bash", "go test ./internal/alpha/...", "exit code 1", ""),
			step("Bash", "go test -count=1 ./cmd/beta", "exit code 2", ""),
			step("shell", "/bin/bash -lc 'go test ./internal/gamma/...'", "exit code 1: not ok", ""),
			step("shell", "/bin/bash -lc 'cd /srv/alpha && go test ./...'", "exit code 1", ""),
			step("Bash", "cd web && cd ../cmd/beta && go test ./...", "exit code 1", ""),
		},
		"another call that failed as quietly": {step("Bash", "npm run build", "exit code 1", "")},
		"a call that never failed":            {{Tool: "Bash", Call: "git status -s", Made: 12, At: 12, Of: 30}},
	} {
		problem := of(alike[0])
		if problem == "" {
			t.Errorf("%s is no problem", name)
		}
		for _, s := range alike[1:] {
			if got := of(s); got != problem {
				t.Errorf("%s: %q reads as the problem %q, and %q as %q", name, s.First, got, alike[0].First, problem)
			}
		}
		if other, taken := seen[problem]; taken {
			t.Errorf("%s and %s are one problem", name, other)
		}
		seen[problem] = name
	}
	for _, s := range []runstep.Step{
		step("Bash", "make", "exit code 2", ""),
		step("post", `{"channel":"general","text":"one two three four"}`, "denied", ""),
		{Tool: "Read", Made: 1, Failed: 1, At: 1, Of: 1},
	} {
		if got := of(s); got != "" {
			t.Errorf("%q, %q reads as the problem %q, want none", s.Call, s.First, got)
		}
	}
}

// HOW A TOOL SIGNS OFF NAMES NO PROBLEM: a package manager, a test runner or a
// build tool ends every failure on the same words, so two commands that end on
// them are two problems, and one that does twice is one. Nor does the line that
// stands for an end its harness cut.
//
// Mutations: tell a problem by a line that says only that something failed, or
// that the rest was cut.
func TestASignOffNamesNoProblem(t *testing.T) {
	t.Parallel()
	of := func(call, last string) string {
		return runstep.NewMark(runstep.Step{Tool: "Bash", Call: call, Made: 1, Failed: 1, At: 1, Of: 1,
			First: "exit code 1: one (+9 more line(s))", Last: last}, runstep.CauseAgent, "").Problem
	}
	for _, last := range []string{
		"npm error A complete log of this run can be found in: /root/.npm/_logs/2026-12-01T10_00_00_000Z-debug-0.log",
		"\u2009ELIFECYCLE\u2009 Command failed with exit code 1.",
		"info Visit https://yarnpkg.com/en/docs/cli/run for documentation about this command.",
		"=================== 2 failed, 5 passed, 1 warning in 0.42s ===================",
		"Ran all test suites matching /alpha/i.",
		"Found 3 errors in 2 files (checked 5 source files)",
		"\u2716 3 problems (3 errors, 0 warnings)",
		"error: could not compile `web` (lib) due to 2 previous errors",
		"error: test failed, to rerun pass `--lib`",
		"error: Recipe `test` failed on line 9 with exit code 1",
		"ninja: build stopped: subcommand failed.",
		"BUILD FAILED in 3s",
		`ERROR: failed to solve: process "/bin/sh -c npm ci" did not complete successfully: exit code: 1`,
		"For more information, try '--help'.",
		runstep.Cut,
	} {
		alpha, again, beta := of("npm run alpha", last), of("npm run alpha", last), of("npm run beta", last)
		if alpha == "" || alpha != again || alpha == beta {
			t.Errorf("%q makes %q and %q of two commands, and %q of the first again", last, alpha, beta, again)
		}
	}
}
