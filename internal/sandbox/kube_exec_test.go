package sandbox_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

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

// A KUBERNETES BOX'S SECRET NAMES NO CREDENTIAL ISSUED FOR A WHILE: written before the pod
// is ready and never again, it would hand a command one long over. The home's setup key
// is the one that a launch reading the whole environment makes.
//
// Mutations, each red: store the whole environment; key the home by what is stored.
func TestAKubernetesBoxsSecretHoldsNoIssuedCredential(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	env := map[string]string{"MODE": "strict", "TOOL_TOKEN": "first-token"}
	box := f.kubeBox(t, sandbox.Spec{Env: env, Issued: []string{"TOOL_TOKEN"}})
	const ask = `printf '%s|%s' "$MODE" "${TOOL_TOKEN-none}"`
	for want, handed := range map[string]map[string]string{"strict|none": nil,
		"strict|second-token": {"TOOL_TOKEN": "second-token"}} {
		res, err := box.Exec(t.Context(), ask, sandbox.ExecOptions{Env: handed})
		if err != nil || res.Stdout != want {
			t.Errorf("a command handed %v saw %q (%v), want %q", handed, res.Stdout, err, want)
		}
	}
	homes, steps := newKeptKube(t).homes(t, "f1eet/node-1"), []sandbox.SetupStep{{Name: "tools", Commands: []string{"echo tools"}}}
	whole, _, err := homes.SetupKey(t.Context(), sandbox.Spec{Env: env}, steps)
	if err != nil {
		t.Fatal(err)
	}
	if key, _, err := homes.SetupKey(t.Context(), sandbox.Spec{Env: env, Issued: []string{"TOOL_TOKEN"}}, steps); err != nil || key != whole {
		t.Errorf("the home's setup key is %q (%v), want %q as before", key, err, whole)
	}
	if key, _, err := homes.SetupKey(t.Context(), sandbox.Spec{Env: env, Issued: []string{"TOOL_TOKEN"}},
		[]sandbox.SetupStep{{Name: "tools", Commands: []string{"echo tools v2"}}}); err != nil || key == whole {
		t.Errorf("a changed step keys the home %q (%v), want another key", key, err)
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

// A REQUEST OF A BOX THAT RAN OUT OF TIME HAD NO ANSWER, as one the API server
// refused for being away had none; one its caller cancelled is the caller's own end.
//
// Mutation: answer the exec's own error unmarked.
func TestAKubernetesRequestThatRanOutOfTimeIsUnanswered(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	hung := false
	api := f.cluster.API()
	exec := api.Exec
	api.Exec = func(ctx context.Context, namespace, pod string, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		if hung {
			<-ctx.Done()
			return 0, ctx.Err()
		}
		return exec(ctx, namespace, pod, argv, stdin, stdout, stderr)
	}
	box := f.kubeBox(t, sandbox.Spec{})
	hung = true
	due, stop := context.WithDeadline(t.Context(), time.Now())
	defer stop()
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for name, tc := range map[string]struct {
		ctx context.Context
		why sandbox.Why
	}{"out of time": {due, sandbox.WhyProviderUnavailable}, "cancelled": {cancelled, ""}} {
		_, started := box.StartBackground(tc.ctx, "true", sandbox.ExecOptions{})
		for what, err := range map[string]error{"a write": box.WriteFile(tc.ctx, "f", nil), "a start": started} {
			if why, _ := sandbox.WhyOf(err); err == nil || why != tc.why || !errors.Is(err, tc.ctx.Err()) {
				t.Errorf("%s %s = %v (%q), want %q", what, name, err, why, tc.why)
			}
		}
	}
}
