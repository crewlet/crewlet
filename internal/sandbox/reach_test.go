package sandbox

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
)

const elsewhere = "93.184.215.14:25"

// AN ADDRESS IS TRIED FROM WHERE AN AGENT WOULD: in its image, on its network, with the
// operator's run_args, any of which may open or shut the way. Nothing of an agent's is in the
// box, and it is gone afterwards, whatever it said, also where nobody is left to remove it.
//
// Mutation: leave out the network or the run_args, mount a home, or let the operator's --restart
// hold.
func TestAnAddressIsTriedFromWhereAnAgentWould(t *testing.T) {
	t.Parallel()
	l, _, calls := closedRuntime(t, map[string]string{"start": "echo 'fatal: unable to connect to 93.184.215.14: errno=Connection refused' >&2; exit 128"})
	l.opts.Network = "agents"
	l.opts.RunArgs = []string{"--dns", "192.0.2.53", "--user", "0:0", "--restart", "always"}
	if got, err := l.TryAddress(t.Context(), elsewhere, 10*time.Second); err != nil || got != TurnedAway {
		t.Fatalf("it is %q, %v", got, err)
	}
	all := calls()
	if got := verbs(all); !slices.Equal(got, []string{"image", "info", "create", "start", "rm"}) {
		t.Fatalf("a try took %q", got)
	}
	argv := all[2]
	for flag, want := range map[string][]string{"--network": {"agents"}, "--dns": {"192.0.2.53"}, "--pull": {"never"}, "--entrypoint": {"sh"}, "-v": nil,
		"--restart": {"always", "no"}, "--add-host": {"host.docker.internal:host-gateway"}} {
		if got := valuesOf(argv, flag); !slices.Equal(got, want) {
			t.Errorf("%s is %q, want %q", flag, got, want)
		}
	}
	if !slices.Contains(argv, "--rm") {
		t.Errorf("a box that nobody removes stays: %q", argv)
	}
	if users := valuesOf(argv, "--user"); len(users) != 2 || users[1] != "0:0" {
		t.Errorf("the box runs as %q, want the operator's word last", users)
	}
	if at := slices.Index(argv, "img"); at < 0 || !slices.Equal(argv[at+3:], []string{"try", "git://93.184.215.14:25/x", "10"}) {
		t.Errorf("the box is given %q", argv)
	}
	name := valuesOf(argv, "--name")
	if len(name) != 1 || strings.Contains(name[0], ContainerPrefix) || !slices.Contains(all[3], name[0]) || !slices.Contains(all[4], name[0]) {
		t.Errorf("a box named %q is started by %q and removed by %q", name, all[3], all[4])
	}
}

// ONLY WHAT GIT SAYS OF A CONNECTION IS AN ANSWER. It says its request once it has one, whatever
// it hears then, and that it has none in words of its own; whatever else a box ends with says nothing
// of the address, and is never taken for a way that is shut. And only a refusal is one: a network that is
// down turns nobody away. An image without git is told from the rest, since no other try mends it.
//
// Mutation: go by the exit status, take what isn't understood for "unanswered", or a way that is
// missing for one that is shut; or call each failure a missing git.
func TestOnlyAConnectionDecidesWhatIsReached(t *testing.T) {
	t.Parallel()
	const asked = "packet: ls-remote> git-upload-pack /x\\0host=93.184.215.14:25\\0"
	for name, c := range map[string]struct {
		run  string
		want Reach
	}{
		"a mail server's greeting": {"echo '" + asked + "' >&2; echo 'fatal: protocol error: bad line length character: 220' >&2; exit 128", Reached},
		"one that says nothing":    {"echo '" + asked + "' >&2; exit 143", Reached},
		"one that hangs up":        {"echo '" + asked + "' >&2; echo 'fatal: read error: Connection reset by peer' >&2; exit 128", Reached},
		"a firewall that rejects":  {"echo 'fatal: unable to connect to 93.184.215.14: errno=Connection refused' >&2; exit 128", TurnedAway},
		"no way there":             {"echo 'fatal: unable to connect to 93.184.215.14: errno=No route to host' >&2; exit 128", Unanswered},
		"a network that is down":   {"echo 'fatal: unable to connect to 93.184.215.14: errno=Network is unreachable' >&2; exit 128", Unanswered},
		"a firewall that drops":    {"exit 143", Unanswered},
		"the kernel's own time":    {"echo 'fatal: unable to connect to 93.184.215.14: errno=Connection timed out' >&2; exit 128", Unanswered},
		"a name that is nowhere":   {"echo 'fatal: unable to look up mx.example.net (port 25) (Name or service not known)' >&2; exit 128", Unresolved},
		"no git":                   {"echo 'sh: git: not found' >&2; exit 127", ""},
		"git by another way":       {"echo 'fatal: unable to access https://93.184.215.14:25/x/' >&2; exit 128", ""},
		"nothing at all":           {"exit 0", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l, _, _ := closedRuntime(t, map[string]string{"start": c.run})
			got, err := l.TryAddress(t.Context(), elsewhere, time.Second)
			if got != c.want || (err != nil) != (c.want == "") || errors.Is(err, ErrNoGit) != (name == "no git") {
				t.Errorf("it is %q, %v; want %q", got, err, c.want)
			}
		})
	}
	for _, said := range []string{"docker: no such network", "Error: unable to connect to Podman socket: dial unix /run/podman.sock: Connection refused"} {
		l, _, calls := closedRuntime(t, map[string]string{"create": "echo '" + said + "' >&2; exit 125"})
		if got, err := l.TryAddress(t.Context(), elsewhere, time.Second); got != "" || err == nil || slices.Contains(verbs(calls()), "start") {
			t.Errorf("of a box that a runtime didn't make, with %q, it is %q, %v, after %q", said, got, err, verbs(calls()))
		}
	}
	absent, _, calls := closedRuntime(t, map[string]string{"image": "echo 'Error: No such image: img' >&2; exit 1"})
	if got, err := absent.TryAddress(t.Context(), elsewhere, time.Second); got != "" || !errors.Is(err, ErrImageAbsent) || len(calls()) != 1 {
		t.Errorf("without its image it is %q, %v, after %q", got, err, calls())
	}
	if got, err := (&Local{opts: LocalOptions{Placement: Direct}}).TryAddress(t.Context(), elsewhere, time.Second); got != "" || err == nil {
		t.Errorf("a box that is no container is %q, %v", got, err)
	}
}

// WHAT THE SCRIPT ASKS IS THE ADDRESS ITSELF, whatever the image or run_args have set for git, and no
// longer than it was told: git has no time of its own for a connection that nobody takes.
//
// Mutation: leave a variable out of the ones that git is given, or the time out of the script.
func TestTheScriptOfATryAsksTheAddressItself(t *testing.T) {
	t.Parallel()
	suites, hangs := filepath.Dir(gittest.Require(t)), t.TempDir()
	writeExecutable(t, filepath.Join(hangs, "git"), "#!/bin/sh\nexec sleep 600\n")
	settings := filepath.Join(t.TempDir(), "gitconfig") // has git speak to cat, as each variable below does
	if err := os.WriteFile(settings, []byte("[core]\n\tgitProxy = cat\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mail, gone := listens(t), listens(t)
	_ = gone.Close()
	go func() {
		for {
			conn, err := mail.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(conn, "220 mx.example.net at your service\r\n")
			_ = conn.Close()
		}
	}()
	for name, c := range map[string]struct {
		git, seconds, at string
		want             Reach
	}{
		"a mail server":          {suites, "600", mail.Addr().String(), Reached},
		"a port that is shut":    {suites, "600", gone.Addr().String(), TurnedAway},
		"a name that is nowhere": {suites, "600", "no-such-host.invalid:25", Unresolved},
		"a git that says never":  {hangs, "0", mail.Addr().String(), Unanswered},
	} {
		t.Run(name, func(t *testing.T) {
			said, err := os.Create(filepath.Join(t.TempDir(), "said"))
			if err != nil {
				t.Fatal(err)
			}
			defer said.Close()
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", "-c", tryScript, "try", "git://"+c.at+"/x", c.seconds)
			cmd.Env = append([]string{"PATH=" + c.git + ":" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=" + settings, "GIT_CONFIG_SYSTEM=" + settings,
				"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.gitProxy", "GIT_CONFIG_VALUE_0=cat", "GIT_CONFIG_PARAMETERS='core.gitProxy=cat'",
				"GIT_PROXY_COMMAND=cat"}, tryEnv...)
			cmd.Stderr = said
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait() // how it ended is read below
			// The script's own sleep, which ends with the box where it has one.
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			text, err := os.ReadFile(said.Name())
			if err != nil {
				t.Fatal(err)
			}
			if got, err := reachOf(ExecResult{ExitCode: cmd.ProcessState.ExitCode(), Stderr: string(text)}); got != c.want {
				t.Errorf("it is %q, %v, want %q", got, err, c.want)
			}
		})
	}
}

// listens is a port of this machine's that takes connections.
func listens(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// A BOX IS REMOVED ALSO WHERE NOBODY WAITS FOR IT ANY MORE, or each stop would leave one, and only
// once it is there: a runtime finishes one that it is making.
//
// Mutation: make or remove it under the caller's context.
func TestABoxOfATryIsRemovedAfterItsCallerLeft(t *testing.T) {
	t.Parallel()
	for during, c := range map[string]struct {
		scripts map[string]string
		took    []string
	}{
		"create": {map[string]string{
			"create": `echo > "$NOTES/began"; read -r _ < "$NOTES/left"; echo > "$NOTES/made"`,
			"rm":     `[ -e "$NOTES/made" ] || echo > "$NOTES/early"`,
		}, []string{"image", "info", "create", "rm"}},
		"start": {map[string]string{"start": `echo > "$NOTES/began"; exec sleep 600`}, []string{"image", "info", "create", "start", "rm"}},
	} {
		t.Run(during, func(t *testing.T) {
			t.Parallel()
			l, notes, calls := closedRuntime(t, c.scripts)
			began, left := filepath.Join(notes, "began"), filepath.Join(notes, "left")
			for _, pipe := range []string{began, left} {
				if err := syscall.Mkfifo(pipe, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// Open for both, so that a word on it waits for nobody.
			word, err := os.OpenFile(left, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer word.Close()
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			go func() {
				_, _ = os.ReadFile(began) // comes back once the box has written to it
				leave()
				_, _ = word.WriteString("\n")
			}()
			if got, err := l.TryAddress(ctx, elsewhere, time.Second); got != "" || !errors.Is(err, context.Canceled) {
				t.Errorf("for a caller that left it is %q, %v", got, err)
			}
			if got := verbs(calls()); !slices.Equal(got, c.took) {
				t.Errorf("a try whose caller left took %q", got)
			}
			if _, err := os.Stat(filepath.Join(notes, "early")); err == nil {
				t.Error("the box was removed before it was made")
			}
		})
	}
}
