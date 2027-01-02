package sandbox

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Reach is how far a box comes with an address outside ([Local.TryAddress]).
type Reach string

const (
	// Reached is a connection that something took.
	Reached Reach = "reached"
	// TurnedAway is a connection that was refused, as by a firewall that rejects it. Nobody
	// says so while a network is down.
	TurnedAway Reach = "turned_away"
	// Unanswered is no connection in the time there was, as where a firewall drops it, or where
	// no way leads there.
	Unanswered Reach = "unanswered"
	// Unresolved is a name that the box finds no address for.
	Unresolved Reach = "unresolved"
)

// ErrNoGit is that nothing can be tried from a box for good, since its image has no git, which
// docs/concepts/code-sandbox.md asks for.
var ErrNoGit = errors.New("sandbox: the image of the boxes has no git to try an address with")

const (
	// tryPrefix names the box of a try, apart from the agents' boxes, which a sweep finds by
	// [ContainerPrefix].
	tryPrefix = "crewlet-try-"

	// tryStarts is what a runtime has to make the box of a try, and again to start and end it,
	// beside the time for its connection: a second or two each, and ten times that on a busy
	// machine.
	tryStarts = 20 * time.Second
)

// tryScript asks git for the list of what is at $1, and gives it $2 seconds: git has no time of
// its own for a connection, which the kernel gives up after two minutes.
const tryScript = `git ls-remote "$1" & try=$!; { sleep "$2"; kill "$try"; } & wait "$try"`

// tryEnv has git say what it does, in English, and heed no setting of the image's or of run_args,
// which may send it to another address or by another way: a file, a variable that holds
// settings, or a program that it speaks through.
var tryEnv = []string{"GIT_TRACE_PACKET=1", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
	"GIT_CONFIG_COUNT=0", "GIT_CONFIG_PARAMETERS=", "GIT_PROXY_COMMAND="}

// TryAddress is whether what an agent runs on this machine gets a connection to an address,
// "host:port", in a box of its own that is gone when this returns. The box has an agent's image,
// network and run_args, which is all that decides it, a name's address too, and none of an
// agent's files.
//
// BY GIT, since a box has it surely and hardly anything else: it says "unable to connect", or
// it has a connection and says its request on it. Whoever is at the other end hears that one
// line. A box that gets so far reaches the address, whatever it is answered.
//
// An error is that nothing was tried: [ErrImageAbsent], where the image isn't fetched here,
// [ErrNoGit], or another.
func (l *Local) TryAddress(ctx context.Context, to string, within time.Duration) (Reach, error) {
	if l.opts.Placement != Container {
		return "", localErrorf("an address is tried from a container, and these boxes are %q", l.opts.Placement)
	}
	if _, err := l.closedImage(ctx); err != nil {
		return "", err
	}
	var id [8]byte
	_, _ = rand.Read(id[:]) // never fails on the platforms this builds for
	name := tryPrefix + hex.EncodeToString(id[:])
	// It goes by itself, but not at the moment its caller leaves.
	defer l.endClosed(context.WithoutCancel(ctx), name)
	// MADE FIRST, ALSO FOR A CALLER WHO LEAVES MEANWHILE, and then started. A runtime whose client is
	// killed while it makes a box makes it all the same, once a removal has found none.
	made, err := runHost(context.WithoutCancel(ctx), l.cli.command(tryStarts, l.tryArgv(ctx, name, to, within)...))
	switch {
	case err != nil:
		return "", err
	case ctx.Err() != nil:
		return "", ctx.Err()
	case made.ExitCode != 0:
		return "", tryFailed(made)
	}
	res, err := runHost(ctx, l.cli.command(within+tryStarts, "start", "--attach", name))
	if err != nil {
		return "", err
	}
	return reachOf(res)
}

// tryArgv is the runtime's command line for the box of a try, which is an agent's
// ([Local.runArgv]) in all that has to do with its network.
func (l *Local) tryArgv(ctx context.Context, name, to string, within time.Duration) []string {
	argv := []string{"create", "--name", name, "--init", "--pull", "never"}
	argv = append(argv, containerUserArgs(ctx, l.cli)...)
	argv = append(argv, l.cli.hostAliasArgs()...)
	if l.opts.Network != "" {
		argv = append(argv, "--network", l.opts.Network)
	}
	if score, ok := boxOOMScore(); ok {
		argv = append(argv, "--oom-score-adj", strconv.Itoa(score))
	}
	argv = append(argv, l.opts.RunArgs...)
	// THE LAST WORD ON ITS END: no --restart of the operator's has it try for ever where a crash of
	// the engine left it, and a runtime takes --rm beside no other one.
	argv = append(argv, "--restart", "no", "--rm")
	for _, v := range tryEnv {
		argv = append(argv, "-e", v)
	}
	return append(argv, "--entrypoint", "sh", l.opts.Image, "-c", tryScript, "try", "git://"+to+"/x",
		strconv.Itoa(max(1, int(within/time.Second))))
}

const (
	// killedByTry is what a shell says of a command that ended at SIGTERM, as [tryScript] ends git.
	killedByTry = 128 + 15

	// notConnected is how git says it, and noAddress that it found none for a name. A runtime has
	// words like these for its own daemon.
	notConnected = "fatal: unable to connect to "
	noAddress    = "fatal: unable to look up "

	// notFound is what a shell says of a command that isn't there (POSIX, "Exit Status for Commands").
	notFound = 127
)

// reachOf is what a try came to, by what git said of it.
func reachOf(res ExecResult) (Reach, error) {
	said := res.Stderr
	switch {
	case strings.Contains(said, "ls-remote> "): // its request goes out, which takes a connection
		return Reached, nil
	case strings.Contains(said, notConnected) && strings.Contains(said, "Connection refused"):
		return TurnedAway, nil
	case strings.Contains(said, notConnected), res.ExitCode == killedByTry:
		return Unanswered, nil
	case strings.Contains(said, noAddress):
		return Unresolved, nil
	case res.ExitCode == notFound:
		return "", ErrNoGit
	}
	return "", tryFailed(res)
}

// tryFailed is that a try ended with res, which says nothing of the address.
func tryFailed(res ExecResult) error {
	return fmt.Errorf("sandbox: a box that was to try an address ended with exit status %d: %s", res.ExitCode,
		cmp.Or(strings.TrimSpace(res.Stderr), "it said nothing"))
}
