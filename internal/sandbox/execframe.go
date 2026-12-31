package sandbox

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A CONTAINER'S AND A POD'S COMMAND IS HANDED ITS ENVIRONMENT in a script on its
// exec's stdin, before its own input, which a fixed frame, the exec's argv, runs. So
// a value arrives byte for byte, and no file of them is on the engine's host. Never
// `exec -e NAME`, which hands on a value of the runtime's client's own environment:
// a seat's PATH, DOCKER_HOST or proxy would steer that client on the engine's host.
//
// TWO FRAMES READ ONE FORM ([framed]), since only the shell's `read` takes nothing
// past the script and only `cat` is fast: at 20 KB `read`, a byte at a time, adds 10
// to 40 ms to a command, `cat` one to four. Neither runs the command of a script that
// was cut off, nor starts a program but that `cat`: each start is a cost every command
// of a launch pays.

// argMaxBytes is the longest argument a program is started with in every box: Linux
// refuses one of 128 KiB (MAX_ARG_STRLEN), its closing NUL counted.
const argMaxBytes = 128<<10 - 1

// fitsArgument reports whether cmd can be a shell's argument. ONE THAT CAN'T IS RUN BY THE
// FRAME'S OWN SHELL ([framedRun]), a direct box's too, which frames no other: a command
// names the home's paths as often as it has places to look at, and one path may be nearly
// 4 KiB.
func fitsArgument(cmd string) bool { return len(cmd) <= argMaxBytes }

const (
	// frameUnread is what a frame says on stderr where it was not handed its
	// whole script, so its exit (125) is told from a command's own.
	frameUnread = "crewlet-frame-unread"

	// frameEnd is a script's last line, a command that does nothing. One cut
	// inside a value that holds this line leaves a quote open, which no shell runs.
	frameEnd = ": crewlet-frame-end"

	frameRefuse = `{ echo ` + frameUnread + ` >&2; exit 125; }`

	// frameAll reads the script as all there is on stdin.
	frameAll = `IFS= read -r crewlet_n || ` + frameRefuse + `; crewlet_s=$(cat); ` +
		`case $crewlet_s in *"` + frameEnd + `") ;; *) ` + frameRefuse + ` ;; esac; eval "$crewlet_s"`

	// frameLines reads the script's lines and leaves what follows on stdin. Their
	// count is under ten digits: past 2³¹ a shell of 32-bit integers counts wrong. IN
	// THE C LOCALE, for the read alone: in a UTF-8 one bash 5.1 and 5.2 take a line
	// break that cuts a character short as part of it, and one line too many.
	frameLines = `IFS= read -r crewlet_n && [ "${#crewlet_n}" -lt 10 ] || ` + frameRefuse + `; crewlet_s=; ` +
		`while [ "$crewlet_n" -gt 0 ]; do LC_ALL=C IFS= read -r crewlet_l || ` + frameRefuse + `; ` +
		"crewlet_s=\"$crewlet_s$crewlet_l\n\"; crewlet_n=$((crewlet_n - 1)); done; " + `eval "$crewlet_s"`
)

// framed is how an exec runs script with payload, nil for none, on its stdin: the
// frame that `/bin/sh -c` runs, and the exec's stdin, which is how many lines the
// script has, the script, [frameEnd] and the payload. The payload is the script's
// to read; with none its stdin is at its end. A NUL is refused: no shell carries one.
func framed(script string, payload io.Reader) (frame string, stdin io.Reader, err error) {
	if strings.IndexByte(script, 0) >= 0 {
		return "", nil, errors.New("sandbox: a box's command holds a NUL byte, which no shell runs")
	}
	script = strings.TrimSuffix(script, "\n") + "\n" + frameEnd + "\n"
	stdin = strings.NewReader(strconv.Itoa(strings.Count(script, "\n")) + "\n" + script)
	if payload == nil {
		return frameAll, stdin, nil
	}
	return frameLines, io.MultiReader(stdin, payload), nil
}

// framedRun is the end of a frame's script, which runs cmd: in a shell of its own that
// is handed it as arg, a word of the script's, or, where no argument holds it, in the
// frame's. Without an input of its own (fed) its stdin is /dev/null, never the frame's.
func framedRun(cmd, arg string, fed bool) string {
	stdin := " </dev/null"
	if fed {
		stdin = ""
	}
	if fitsArgument(cmd) {
		return "exec /bin/sh -c " + arg + stdin
	}
	// Quoted, so cmd ends where it does; and its exit is the shell's, not [frameEnd]'s.
	return "eval " + shellword.Quote(cmd) + stdin + "\nexit"
}

// frameLeftUnread reports an exec whose frame was not handed its whole script, by
// its exit and what it said first on stderr.
func frameLeftUnread(code int, stderr string) bool {
	return code == 125 && strings.HasPrefix(stderr, frameUnread)
}

// exports is env as one `export NAME='value'` line each, sorted, a value one quoted
// word, line breaks included. What [handable] refuses is an error: dropped, a
// command would run without it and nobody would be told.
func exports(env map[string]string) (string, error) {
	if err := handable(env); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(env)) {
		b.WriteString("export " + name + "=" + shellword.Quote(env[name]) + "\n")
	}
	return b.String(), nil
}

// errUnhandable is an environment some box's shell would not hand on as it is.
var errUnhandable = errors.New("sandbox: a variable not every box's shell hands on")

// handable refuses a variable of env that not every cell hands every command as it
// is, naming it and never its value: one rule for all three, so a seat's run does
// not depend on the box it lands in. THE CONFIGURATION'S FAULT ([WhyConfiguration]),
// which no later try heals.
func handable(env map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(env)) {
		if why := envref.Exported(name); why != "" {
			return Because(WhyConfiguration, fmt.Errorf("%w: %q %s. Rename it, or write what reads it a file with "+
				"a setup step's `files`", errUnhandable, name, why))
		}
		if strings.IndexByte(env[name], 0) >= 0 {
			return Because(WhyConfiguration, fmt.Errorf("%w: %s holds a NUL byte, which no environment carries. "+
				"Write it as a file with a setup step's `files`, or store it encoded", errUnhandable, name))
		}
	}
	return nil
}
