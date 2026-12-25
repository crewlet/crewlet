package sandbox_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// THE RUN'S ENVIRONMENT REACHES EVERY COMMAND AS WRITTEN, the box's from its
// Secret and a command's own from its script: a value with newlines, quotes
// and words a shell would expand arrives byte for byte. A command with no input
// finds none, never the stream its script came on.
//
// Mutations, each red: write a value unquoted or on one line per newline; leave the
// command the frame's stdin.
func TestTheRunsEnvironmentReachesEveryCommandAsWritten(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	odd := "line one\nit's $HOME `id` \\n\n"
	box := f.kubeBox(t, sandbox.Spec{Env: map[string]string{"ODD": odd}})
	res, err := box.Exec(ctx, `printf '%s|%s' "$ODD" "$OWN"`, sandbox.ExecOptions{
		Env: map[string]string{"OWN": odd}})
	if err != nil || res.ExitCode != 0 || res.Stdout != odd+"|"+odd {
		t.Fatalf("Exec = %+v, %v; want both values as written", res, err)
	}
	if res, err = box.Exec(ctx, `[ -c /dev/stdin ]`, sandbox.ExecOptions{}); err != nil || res.ExitCode != 0 {
		t.Errorf("a command with no input finds a stream there (%+v, %v)", res, err)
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

// A READ OF A FILE CLOSED TO THE BOX'S OWN USER IS REFUSED AS ONE, which a
// retry meets again, and never as a box that did not answer.
//
// Mutation: leave the open to fail the exec, and each read here is an error
// nothing tells from a box that went away.
func TestAKubernetesReadSaysAFileItsUserMayNotRead(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	box := f.kubeBox(t, sandbox.Spec{})
	res, err := box.Exec(ctx, "printf kept > shut && chmod 000 shut && id -u", sandbox.ExecOptions{Cwd: box.Home()})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("Exec = %+v, %v", res, err)
	}
	root := strings.TrimSpace(res.Stdout) == "0" // Permissions close nothing to root.
	p := box.Home() + "/shut"
	_, whole := box.ReadFile(ctx, p)
	body, _, part := box.OpenRange(ctx, p, 0, 1)
	if part == nil {
		_ = body.Close()
	}
	for name, err := range map[string]error{"ReadFile": whole, "OpenRange": part} {
		var refused *sandbox.PathRefusedError
		if got := errors.As(err, &refused) && refused.Refusal == sandbox.PathDenied; got == root {
			t.Errorf("%s of a file closed to its user (root %v) = %v, want it refused as denied", name, root, err)
		}
	}
}
