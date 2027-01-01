//go:build unix

package sandbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/prereqtest"
)

// boxShells is each shell an image may have as its sh, started under that name.
func boxShells(t *testing.T, names ...string) map[string]func(ctx context.Context, args ...string) *exec.Cmd {
	t.Helper()
	out := map[string]func(ctx context.Context, args ...string) *exec.Cmd{}
	for _, name := range names {
		at := prereqtest.OnPath(t, name, "a box's commands run in its image's sh, which may be "+name, "install "+name)
		out[name] = func(ctx context.Context, args ...string) *exec.Cmd {
			cmd := exec.CommandContext(ctx, at)
			cmd.Args = append([]string{"sh"}, args...)
			cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
			return cmd
		}
	}
	return out
}

var everyShell = []string{"dash", "bash", "busybox", "mksh"}

// oddValues is values that a file of lines, a decoder of text or a shell's own
// expansion would change.
func oddValues() map[string]string {
	every := make([]byte, 0, 255)
	for b := 1; b < 256; b++ {
		every = append(every, byte(b))
	}
	return map[string]string{
		"EMPTY": "", "KEY": "-----BEGIN KEY-----\nMIIE\nqwer==\n-----END KEY-----\n", "NEWLINES": "\n\n x \n\n",
		"QUOTES": `it's "$HOME" ` + "`id` $(id) \\n \\", "FORGED": "a\nPATH=/nowhere\nexport X='", "CR": "a\r\nb\r",
		"CUT": "caf\xe9\nx\n", "BYTES": string(every), "END": "x\n" + frameEnd + "\ny", "TEXT": "déjà vu 完",
	}
}

// BOTH FRAMES HAND A COMMAND THE SAME ENVIRONMENT, BYTE FOR BYTE, in every shell an
// image may have: a command with an input of its own is handed that whole and
// nothing of the frame's, and one without is at its input's end, its script read in
// one go: a byte at a time costs each command of a launch tens of milliseconds. Nor
// does the image's locale change any of it, which the command itself still sees.
//
// Mutations, each red: strip what a value ends in; read the lines without -r, or in the
// image's locale; hand the frame that reads to the end a payload, or read by lines where
// there is none.
func TestEveryShellHandsACommandItsEnvironmentAndInputExactly(t *testing.T) {
	t.Parallel()
	env := oddValues()
	script, err := exports(env)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("\x00\n\\n '\xff\r"), 4096)
	type form struct {
		input  []byte
		locale string
	}
	for name, shell := range boxShells(t, everyShell...) {
		for in, form := range map[string]form{"without input": {}, "with input": {input: payload},
			"without input in UTF-8": {locale: "C.UTF-8"}, "with input in UTF-8": {payload, "C.UTF-8"}} {
			t.Run(name+" "+in, func(t *testing.T) {
				t.Parallel()
				var in io.Reader
				if form.input != nil {
					in = bytes.NewReader(form.input)
				}
				frame, stdin, err := framed(script+`env -0; echo; exec cat`, in)
				if err != nil {
					t.Fatal(err)
				}
				if in == nil && frame != frameAll {
					t.Errorf("a script with no input after it is read by lines, want it read in one go")
				}
				cmd := shell(t.Context(), "-c", frame)
				cmd.Stdin = stdin
				if form.locale != "" {
					cmd.Env = append(cmd.Env, "LC_ALL="+form.locale)
				}
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("the frame failed: %v", err)
				}
				said, input, _ := bytes.Cut(out, []byte("\x00\n"))
				handed := strings.Split(string(said), "\x00")
				for v, want := range env {
					if !slices.Contains(handed, v+"="+want) {
						t.Errorf("the command was not handed %s=%q: %q", v, want, handed)
					}
				}
				if form.locale != "" && !slices.Contains(handed, "LC_ALL="+form.locale) {
					t.Errorf("the command's own locale is not the image's: %q", handed)
				}
				if !bytes.Equal(input, form.input) {
					t.Errorf("the command read %d bytes of input, want its own %d exactly", len(input), len(form.input))
				}
			})
		}
	}
}

// EVERY SHELL RUNS A COMMAND NO ARGUMENT HOLDS as one handed it would: its quotes and
// here-documents its own, one that ends it too, its environment and its input beside it,
// /dev/null where it has none, its last command's exit the shell's.
//
// Mutations, each red: hand it to a shell of its own; write it into the frame unquoted;
// leave it the frame's stdin; end on [frameEnd]'s exit.
func TestEveryShellRunsACommandNoArgumentHolds(t *testing.T) {
	t.Parallel()
	script, err := exports(map[string]string{"A": "a value"})
	if err != nil {
		t.Fatal(err)
	}
	long := "# " + strings.Repeat("h", argMaxBytes) + "\n" +
		`said() { printf '%s|' "$1" "it's"; }; said "$A"; [ ! -c /dev/stdin ] || printf 'null|'` +
		"\ncat <<'E'\n$A \\n\nE\ncat; (cat; exit 3) <<'E'\nits last\nE"
	for name, shell := range boxShells(t, everyShell...) {
		for form, input := range map[string]string{"without input": "", "with input": "its input\n"} {
			null := map[string]string{"": "null|"}[input]
			t.Run(name+" "+form, func(t *testing.T) {
				t.Parallel()
				var in io.Reader
				if input != "" {
					in = strings.NewReader(input)
				}
				frame, stdin, err := framed(script+framedRun(long, "", in != nil), in)
				if err != nil {
					t.Fatal(err)
				}
				cmd := shell(t.Context(), "-c", frame)
				cmd.Stdin = stdin
				out, err := cmd.Output()
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 3 {
					t.Errorf("a command whose last one exits 3 ended with %v", err)
				}
				if want := "a value|it's|" + null + "$A \\n\n" + input + "its last\n"; string(out) != want {
					t.Errorf("a command of %d bytes said %.300q, want %q", len(long), out, want)
				}
			})
		}
	}
}

// A SCRIPT CUT OFF RUNS NOTHING OF ITS COMMAND, wherever it is cut: an exec whose
// connection dies would otherwise run a command with half an environment.
//
// Mutation: drop either frame's check that it has the whole script.
func TestAScriptCutOffRunsNoCommand(t *testing.T) {
	t.Parallel()
	script, err := exports(map[string]string{"A": "it's\n" + frameEnd + "\nb", "B": "2"})
	if err != nil {
		t.Fatal(err)
	}
	for name, shell := range boxShells(t, everyShell...) {
		for form, in := range map[string]io.Reader{"without input": nil, "with input": strings.NewReader("")} {
			t.Run(name+" "+form, func(t *testing.T) {
				t.Parallel()
				frame, stdin, err := framed(script+"echo ran", in)
				if err != nil {
					t.Fatal(err)
				}
				whole, err := io.ReadAll(stdin)
				if err != nil {
					t.Fatal(err)
				}
				run := func(handed []byte) (string, error) {
					cmd := shell(t.Context(), "-c", frame)
					cmd.Stdin = bytes.NewReader(handed)
					out, err := cmd.Output()
					return string(out), err
				}
				if out, err := run(whole); err != nil || out != "ran\n" {
					t.Fatalf("the whole script said %q (%v), want its command run", out, err)
				}
				for cut := range len(whole) - 1 {
					if out, err := run(whole[:cut]); out != "" || err == nil {
						t.Errorf("cut after %q it said %q (%v), want nothing run and a failure", whole[:cut], out, err)
					}
				}
			})
		}
	}
}

// EVERY VARIABLE dash, bash OR busybox KEEPS FOR ITSELF IS REFUSED, and none else that
// they name: each is asked for its own variables, so a newer release that keeps one
// more turns this red.
//
// Mutation: take UID out of the refused names, or add HOME to them.
func TestAVariableAShellKeepsForItselfIsRefused(t *testing.T) {
	t.Parallel()
	env := prereqtest.OnPath(t, "env", "it says what a shell exports", "install coreutils")
	shells := boxShells(t, "dash", "bash", "busybox")
	names := map[string]bool{"_": true}
	for name, shell := range shells {
		list := "set"
		if name == "bash" {
			list = "compgen -v"
		}
		out, err := shell(t.Context(), "-c", list).Output()
		if err != nil {
			t.Fatalf("%s: %s: %v", name, list, err)
		}
		for line := range strings.Lines(string(out)) {
			if v, _, _ := strings.Cut(strings.TrimSpace(line), "="); envref.ValidName(v) {
				names[v] = true
			}
		}
	}
	if !names["RANDOM"] || !names["IFS"] {
		t.Fatalf("the shells named only %v, want their own variables among them", names)
	}
	for v := range names {
		var keeps []string
		for name, shell := range shells {
			out, _ := shell(t.Context(), "-c", "export "+v+"='7x'; exec "+env+" -0").Output()
			if !slices.Contains(strings.Split(string(out), "\x00"), v+"=7x") {
				keeps = append(keeps, name)
			}
		}
		if refused := envref.Exported(v) != ""; refused != (len(keeps) > 0) {
			t.Errorf("%s is refused: %t, and the shells that keep it for themselves are %v", v, refused, keeps)
		}
	}
}

// A FRAME STARTS NO PROGRAM BUT `cat`, in any shell: each start costs every command of a
// launch a millisecond or more. The shells find `cat` alone, so another, one that is a
// shell's own command elsewhere among them, is not found and said so.
//
// Mutations, each red: join the lines, or count them, with a program of the image's.
func TestAFrameStartsNoProgramButCat(t *testing.T) {
	t.Parallel()
	only := t.TempDir()
	cat := prereqtest.OnPath(t, "cat", "the frame reads a script with it", "install coreutils")
	if err := os.Symlink(cat, filepath.Join(only, "cat")); err != nil {
		t.Fatal(err)
	}
	script, err := exports(map[string]string{"A": "it's\nb"})
	if err != nil {
		t.Fatal(err)
	}
	for name, shell := range boxShells(t, everyShell...) {
		for form, in := range map[string]io.Reader{"without input": nil, "with input": strings.NewReader("in\n")} {
			t.Run(name+" "+form, func(t *testing.T) {
				t.Parallel()
				frame, stdin, err := framed(script+`echo "$A"`, in)
				if err != nil {
					t.Fatal(err)
				}
				var said bytes.Buffer
				cmd := shell(t.Context(), "-c", frame)
				cmd.Env, cmd.Stdin, cmd.Stderr = []string{"PATH=" + only}, stdin, &said
				if out, err := cmd.Output(); err != nil || string(out) != "it's\nb\n" || said.Len() != 0 {
					t.Errorf("with no program but cat it said %q and %q (%v), want the command run", out, said.String(), err)
				}
			})
		}
	}
}

// A VARIABLE NOT EVERY BOX'S SHELL HANDS ON IS AN ERROR THAT NAMES IT, never a
// command run without it, and never says its value.
//
// Mutation: leave the variable out and go on.
func TestAVariableNotEveryBoxHandsOnIsRefusedByName(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{"npm_config_//registry.example.com/:_authToken": "s3cret",
		"A-B": "s3cret", "1ST": "s3cret", "": "s3cret", "UID": "s3cret", "NUL": "s3cret\x00"} {
		_, err := exports(map[string]string{"FINE": "x", name: value})
		if !errors.Is(err, errUnhandable) || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("exports with %q = %v, want it refused by name and not by value", name, err)
		}
	}
}

// A LAUNCH WHOSE ENVIRONMENT COULD NOT BE HANDED OVER ENDS BEFORE ANY BOX: a stored
// company may carry a name that its next save is refused for. IT IS THE CONFIGURATION'S
// FAULT, for a run and for a check, so whoever starts it again and again stops and says
// so to a person.
//
// Mutations, each red: launch, or check, without the variable; leave the fault unnamed.
func TestALaunchWithAVariableNotEveryBoxHandsOnMakesNoBox(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	req := launchReq("t1")
	req.Given = gives(Given{Env: map[string]string{"A-B": "x"}})
	_, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
	if !errors.Is(err, errUnhandable) || !strings.Contains(err.Error(), "A-B") {
		t.Errorf("Launch = %v, want it refused naming A-B", err)
	}
	if why, _ := WhyOf(err); why != WhyConfiguration {
		t.Errorf("the launch fails for %q, want the configuration", why)
	}
	for name, value := range map[string]string{"A-B": "x", "NUL": "x\x00"} {
		_, err = rig.manager.AcquireBox(t.Context(), Spec{Check: "c1", Placement: Container,
			Env: map[string]string{name: value}}, nil)
		if why, _ := WhyOf(err); !errors.Is(err, errUnhandable) || why != WhyConfiguration {
			t.Errorf("a check's box with %s = %v for %q, want it refused as the configuration's fault", name, err, why)
		}
	}
	if box := rig.provider.Box("box-1"); box != nil {
		t.Errorf("a box was made for a launch that could not run in it")
	}
}
