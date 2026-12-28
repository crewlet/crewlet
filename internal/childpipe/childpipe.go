// Package childpipe hands a child process ends of pipes at descriptors past its
// standard three, and has the child find them.
//
// SAID, NOT GUESSED: one variable names every end by the descriptor it is at and
// the device and inode of its pipe. A descriptor a process was handed nothing at
// is the Go runtime's next, and on macOS its kqueue reads as a pipe (XNU's fstat
// answers S_IFIFO), so a child that took whatever pipe it found there would talk
// into its own runtime, or close it and die. By identity a kqueue is told apart
// too: its inode is 0 (kqueue_stat), and a pipe's its own.
//
// NOBODY BELOW THE CHILD HOLDS AN END. A pipe says its other side is gone only
// once every copy of that side is closed, so [Take] keeps the ends, and the
// variable, from whatever the child starts itself.
package childpipe

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// first is the descriptor the first end is at in the child: where os/exec puts
// the first of a command's ExtraFiles.
const first = 3

// Give has cmd, not started yet and its environment set, start with ends, each
// an end of a pipe, for [Take] to find by variable. The caller closes its own
// copies once cmd has started, or an end would never be the child's alone.
func Give(cmd *exec.Cmd, variable string, ends ...*os.File) error {
	words := make([]string, len(ends))
	for i, end := range ends {
		word, err := name(int(end.Fd()), first+i)
		if err != nil {
			return fmt.Errorf("naming the pipe for descriptor %d: %w", first+i, err)
		}
		words[i] = word
	}
	env := cmd.Env
	if env == nil {
		env = cmd.Environ()
	}
	cmd.ExtraFiles = ends
	// Appended to a set environment, not rebuilt: Environ drops an entry
	// holding a NUL byte, which Start refuses.
	cmd.Env = append(slices.Clip(env), variable+"="+strings.Join(words, ","))
	return nil
}

// Take is the ends this process was given under variable, in [Give]'s order, and
// none where the variable is not set: a process started some other way. One that
// is set and names no pipe that is there is an error, which names it: a word
// written to whatever is at the descriptor would reach somebody else.
//
// CALLED ONCE, before this process starts another ([Give]).
func Take(variable string) ([]*os.File, error) {
	told, set := os.LookupEnv(variable)
	if err := os.Unsetenv(variable); err != nil {
		return nil, fmt.Errorf("keeping %s from what this process starts: %w", variable, err)
	}
	if !set {
		return nil, nil
	}
	words := strings.Split(told, ",")
	for i, word := range words {
		here, err := name(first+i, first+i)
		if err != nil {
			return nil, fmt.Errorf("%s=%q, but descriptor %d: %w", variable, told, first+i, err)
		}
		if here != word {
			return nil, fmt.Errorf("%s=%q, but the pipe at descriptor %d is %s", variable, told, first+i, here)
		}
	}
	ends := make([]*os.File, len(words))
	for i := range words {
		keep(first + i)
		ends[i] = os.NewFile(uintptr(first+i), fmt.Sprintf("%s:%d", variable, first+i))
	}
	return ends, nil
}
