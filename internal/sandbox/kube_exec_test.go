package sandbox_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// THE RUN'S ENVIRONMENT REACHES EVERY COMMAND AS WRITTEN, the box's from its
// Secret and a command's own from its script: a value with newlines, quotes
// and words a shell would expand arrives byte for byte, and a name no shell
// can export is left out rather than ending the shell that sets it.
//
// Mutation: write a value unquoted or on one line per newline, or export a
// name a shell refuses, and this fails.
func TestTheRunsEnvironmentReachesEveryCommandAsWritten(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	odd := "line one\nit's $HOME `id` \\n\n"
	box := f.kubeBox(t, sandbox.Spec{Env: map[string]string{"ODD": odd, "BAD-NAME": "x"}})
	res, err := box.Exec(ctx, `printf '%s|%s' "$ODD" "$OWN"`, sandbox.ExecOptions{
		Env: map[string]string{"OWN": odd, "ALSO BAD": "y"}})
	if err != nil || res.ExitCode != 0 || res.Stdout != odd+"|"+odd {
		t.Fatalf("Exec = %+v, %v; want both values as written", res, err)
	}
}

// A WRITE REFUSES A TARGET THAT IS NO REGULAR FILE and leaves it as it was: a
// directory, and a symbolic link, whose target a rename would never reach.
//
// Mutation: drop the check before the rename, or follow the link, and this
// fails.
func TestAKubernetesWriteRefusesATargetThatIsNoRegularFile(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	box := f.kubeBox(t, sandbox.Spec{})
	home := sandbox.ExecOptions{Cwd: box.Home()}
	if res, err := box.Exec(ctx, "mkdir dir && printf kept > real && ln -s real link", home); err != nil ||
		res.ExitCode != 0 {
		t.Fatalf("Exec = %+v, %v", res, err)
	}
	for _, name := range []string{"dir", "link"} {
		p := box.Home() + "/" + name
		var notRegular *sandbox.NotRegularFileError
		if err := box.WriteFile(ctx, p, []byte("new")); !errors.As(err, &notRegular) {
			t.Errorf("WriteFile of %s = %v, want it refused as no regular file", name, err)
		}
		if err := box.WriteStream(ctx, p, strings.NewReader("new")); !errors.As(err, &notRegular) {
			t.Errorf("WriteStream of %s = %v, want it refused as no regular file", name, err)
		}
	}
	res, err := box.Exec(ctx, `test -d dir && test -L link && cat real && echo && { ls -A | grep crewlet-write || `+
		`echo none; }`, home)
	if err != nil || res.Stdout != "kept\nnone\n" {
		t.Errorf("after the refused writes = %+v, %v; want the directory, the link and its target as they were, "+
			"and no staged file left", res, err)
	}
}
