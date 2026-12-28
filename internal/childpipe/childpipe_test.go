package childpipe_test

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/childpipe"
)

// variable is what these cases name their pipes in.
const variable = "CREWLET_CHILDPIPE_TEST"

// TestMain runs this binary as the child a case starts: it takes its ends, starts a
// process of its own to look for them, and copies the first end to the second.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "child" {
		os.Exit(child())
	}
	os.Exit(m.Run())
}

func child() int {
	ends, err := childpipe.Take(variable)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 3
	}
	fmt.Printf("%d ends\n", len(ends))
	if len(ends) != 2 {
		return 0
	}
	below := exec.Command("/bin/sh", "-c", `for fd in 3 4; do test -p /dev/fd/$fd && echo "held $fd"; done; env | grep '^`+variable+`='; exit 0`)
	below.Stdout = os.Stdout
	if err := below.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 4
	}
	if _, err := io.Copy(ends[1], ends[0]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 5
	}
	return 0
}

// A CHILD HAS EACH END IN THE ORDER IT WAS GIVEN, AND KEEPS THEM TO ITSELF. What it
// starts holds none and is told of none: a pipe ends for its other side only once
// every copy of the end is closed, and a process that outlives the child would keep
// its starter waiting.
//
// Mutation: name the ends in another order, leave them open to what the child starts,
// or the variable in its environment.
func TestAChildHasItsEndsInOrderAndKeepsThemToItself(t *testing.T) {
	t.Parallel()
	theirsIn, in := pipe(t)
	out, theirsOut := pipe(t)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "child")
	if err := childpipe.Give(cmd, variable, theirsIn, theirsOut); err != nil {
		t.Fatal(err)
	}
	var said strings.Builder
	cmd.Stdout, cmd.Stderr = &said, &said
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_, _ = theirsIn.Close(), theirsOut.Close()
	if _, err := io.WriteString(in, "from one end to the other"); err != nil {
		t.Fatal(err)
	}
	_ = in.Close()
	heard, err := io.ReadAll(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the child ended with %v and said\n%s", err, said.String())
	}
	if string(heard) != "from one end to the other" || said.String() != "2 ends\n" {
		t.Errorf("heard %q through the child, which said\n%s", heard, said.String())
	}
}

// A CHILD TAKES ONLY THE PIPES IT WAS TOLD OF. Told of none it has none, whatever is
// at the descriptors; told of others than are there, or in another order, it refuses
// all of them and names the variable.
//
// Mutation: take what is at the descriptors, whatever the variable says.
func TestAChildTakesOnlyThePipesItWasToldOf(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		told func(given string) []string
		want string
	}{
		"none":             {func(string) []string { return nil }, "0 ends\n"},
		"an empty word":    {func(string) []string { return []string{variable + "="} }, variable},
		"the other order":  {func(given string) []string { return []string{swapped(given)} }, variable},
		"a pipe elsewhere": {func(string) []string { return []string{variable + "=3:0:1,4:0:2"} }, variable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Of two pipes: the ends of one share its identity. The first says nothing,
			// so a child that takes it ends too.
			theirsIn, in := pipe(t)
			_ = in.Close()
			_, theirsOut := pipe(t)
			cmd := exec.CommandContext(t.Context(), os.Args[0], "child")
			cmd.Env = os.Environ()
			if err := childpipe.Give(cmd, variable, theirsIn, theirsOut); err != nil {
				t.Fatal(err)
			}
			given := cmd.Env[len(cmd.Env)-1]
			cmd.Env = append(os.Environ(), c.told(given)...)
			said, err := cmd.CombinedOutput()
			if refused := err != nil; refused != (c.want == variable) || !strings.Contains(string(said), c.want) {
				t.Errorf("the child ended with %v and said %q, want %q", err, said, c.want)
			}
		})
	}
}

// AN END THAT IS NO PIPE IS NOT GIVEN: a child would refuse to start for it, which
// whoever started it would hear of too late.
//
// Mutation: name any file.
func TestOnlyAPipeIsGiven(t *testing.T) {
	t.Parallel()
	file, err := os.CreateTemp(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "child")
	if err := childpipe.Give(cmd, variable, file); err == nil || cmd.ExtraFiles != nil {
		t.Errorf("Give() = %v with %d files on the command, want a refusal and none", err, len(cmd.ExtraFiles))
	}
}

// swapped is given, a variable naming two ends, with the pipes the other way around.
func swapped(given string) string {
	_, words, _ := strings.Cut(given, "=")
	first, second, _ := strings.Cut(words, ",")
	return variable + "=3" + second[1:] + ",4" + first[1:]
}

// pipe is a pipe closed with the case.
func pipe(t *testing.T) (read, write *os.File) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = read.Close(), write.Close() })
	return read, write
}
