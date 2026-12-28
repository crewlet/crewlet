package sandbox

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

var elsewhere = netip.MustParseAddrPort("93.184.215.14:25")

// AN ADDRESS IS TRIED FROM WHERE AN AGENT WOULD: in its image, on its network, with the
// operator's run_args, any of which may open or shut the way. Nothing of an agent's is in the
// box, and it is gone afterwards, whatever it said, also where nobody is left to remove it.
//
// Mutation: leave out the network or the run_args, mount a home, or let the operator's --restart
// hold.
func TestAnAddressIsTriedFromWhereAnAgentWould(t *testing.T) {
	t.Parallel()
	l, _, calls := closedRuntime(t, map[string]string{"run": "echo 'fatal: unable to connect to 93.184.215.14: errno=Connection refused' >&2; exit 128"})
	l.opts.Network = "agents"
	l.opts.RunArgs = []string{"--dns", "192.0.2.53", "--user", "0:0", "--restart", "always"}
	if got, err := l.TryAddress(t.Context(), elsewhere, 10*time.Second); err != nil || got != TurnedAway {
		t.Fatalf("it is %q, %v", got, err)
	}
	all := calls()
	if got := verbs(all); !slices.Equal(got, []string{"image", "info", "run", "rm"}) {
		t.Fatalf("a try took %q", got)
	}
	argv := all[2]
	for flag, want := range map[string][]string{"--network": {"agents"}, "--dns": {"192.0.2.53"}, "--pull": {"never"}, "--entrypoint": {"sh"}, "-v": nil, "--restart": {"always", "no"}} {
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
	if len(name) != 1 || strings.Contains(name[0], ContainerPrefix) || !slices.Contains(all[3], name[0]) {
		t.Errorf("a box named %q is removed by %q", name, all[3])
	}
}

// ONLY WHAT GIT SAYS OF A CONNECTION IS AN ANSWER. It says its request once it has one, whatever
// it hears then, and that it has none in words of its own; whatever else a box ends with, an
// image without git among it, says nothing of the address, and is never taken for a way that
// is shut. And only a refusal is one: a network that is down turns nobody away.
//
// Mutation: go by the exit status, take what isn't understood for "unanswered", or a way that is
// missing for one that is shut.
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
		"no git":                   {"echo 'sh: git: not found' >&2; exit 127", ""},
		"a runtime that refuses":   {"echo 'docker: no such network' >&2; exit 125", ""},
		"git by another way":       {"echo 'fatal: unable to access https://93.184.215.14:25/x/' >&2; exit 128", ""},
		"nothing at all":           {"exit 0", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l, _, _ := closedRuntime(t, map[string]string{"run": c.run})
			got, err := l.TryAddress(t.Context(), elsewhere, time.Second)
			if got != c.want || (err != nil) != (c.want == "") {
				t.Errorf("it is %q, %v; want %q", got, err, c.want)
			}
		})
	}
	absent, _, calls := closedRuntime(t, map[string]string{"image": "echo 'Error: No such image: img' >&2; exit 1"})
	if got, err := absent.TryAddress(t.Context(), elsewhere, time.Second); got != "" || !errors.Is(err, ErrImageAbsent) || len(calls()) != 1 {
		t.Errorf("without its image it is %q, %v, after %q", got, err, calls())
	}
	if got, err := (&Local{opts: LocalOptions{Placement: Direct}}).TryAddress(t.Context(), elsewhere, time.Second); got != "" || err == nil {
		t.Errorf("a box that is no container is %q, %v", got, err)
	}
}

// A BOX IS REMOVED ALSO WHERE NOBODY WAITS FOR IT ANY MORE, or each stop would leave one.
//
// Mutation: remove it under the caller's context.
func TestABoxOfATryIsRemovedAfterItsCallerLeft(t *testing.T) {
	t.Parallel()
	l, notes, calls := closedRuntime(t, map[string]string{"run": `echo > "$NOTES/began"; exec sleep 600`})
	began := filepath.Join(notes, "began")
	if err := syscall.Mkfifo(began, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	go func() {
		_, _ = os.ReadFile(began) // comes back once the box has written to it
		leave()
	}()
	if got, err := l.TryAddress(ctx, elsewhere, time.Second); got != "" || !errors.Is(err, context.Canceled) {
		t.Errorf("for a caller that left it is %q, %v", got, err)
	}
	if got := verbs(calls()); got[len(got)-1] != "rm" {
		t.Errorf("a try whose caller left took %q", got)
	}
}
