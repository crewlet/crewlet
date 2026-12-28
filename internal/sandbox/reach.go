package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// Reach is how far a box comes with an address outside ([Local.TryAddress]).
type Reach string

const (
	// Reached: something took the connection.
	Reached Reach = "reached"
	// TurnedAway: the connection was refused, as by a firewall that rejects it. Nobody says so
	// while a network is down.
	TurnedAway Reach = "turned_away"
	// Unanswered: no connection came of it in the time there was, as where a firewall drops it,
	// or where no way leads there.
	Unanswered Reach = "unanswered"
)

const (
	// tryPrefix names the box of a try, apart from the agents' boxes, which a sweep finds by
	// [ContainerPrefix].
	tryPrefix = "crewlet-try-"

	// tryStarts is what the box of a try has beside the time for its connection, to be made
	// and to go: a second or two, and as long as a closed box has on a busy machine.
	tryStarts = 20 * time.Second
)

// tryScript asks git for the list of what is at $1, and gives it $2 seconds: git has no time of
// its own for a connection, which the kernel gives up after two minutes.
const tryScript = `git ls-remote "$1" & try=$!; { sleep "$2"; kill "$try"; } & wait "$try"`

// tryEnv has git say what it does, in English, and heed no setting of the image's, which may
// send it to another address or by another way.
var tryEnv = []string{"GIT_TRACE_PACKET=1", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}

// TryAddress is whether what an agent runs on this machine gets a connection to an address,
// in a box of its own that is gone when this returns. The box has an agent's image, network
// and run_args, which is all that decides it, and none of an agent's files.
//
// BY GIT, since a box has it surely and hardly anything else: it says "unable to connect", or
// it has a connection and says its request on it. Whoever is at the other end hears that one
// line. A box that gets so far reaches the address, whatever it is answered.
//
// An error is that nothing was tried, [ErrImageAbsent] among them: the image isn't fetched
// here.
func (l *Local) TryAddress(ctx context.Context, to netip.AddrPort, within time.Duration) (Reach, error) {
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
	res, err := runHost(ctx, l.cli.command(within+tryStarts, l.tryArgv(ctx, name, to, within)...))
	if err != nil {
		return "", err
	}
	return reachOf(res)
}

// tryArgv is the runtime's command line for the box of a try, which is an agent's
// ([Local.runArgv]) in all that has to do with its network.
func (l *Local) tryArgv(ctx context.Context, name string, to netip.AddrPort, within time.Duration) []string {
	argv := []string{"run", "--name", name, "--init", "--pull", "never"}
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
	return append(argv, "--entrypoint", "sh", l.opts.Image, "-c", tryScript, "try", "git://"+to.String()+"/x",
		strconv.Itoa(max(1, int(within/time.Second))))
}

// killedByTry is what a shell says of a command that ended at SIGTERM, as [tryScript] ends git.
const killedByTry = 128 + 15

// reachOf is what a try came to, by what git said of it.
func reachOf(res ExecResult) (Reach, error) {
	said := res.Stderr
	switch {
	case strings.Contains(said, "git-upload-pack"): // its request, which it says once it has a connection
		return Reached, nil
	case strings.Contains(said, "unable to connect") && strings.Contains(said, "Connection refused"):
		return TurnedAway, nil
	case strings.Contains(said, "unable to connect"), res.ExitCode == killedByTry:
		return Unanswered, nil
	}
	if said = strings.TrimSpace(said); said == "" {
		said = "it said nothing"
	}
	return "", fmt.Errorf("sandbox: a box that was to try an address ended with exit status %d: %w", res.ExitCode, errors.New(said))
}
