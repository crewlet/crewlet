package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"syscall"
)

// PathRefusal is why a box could not follow a path it was asked to read or
// write, where the box itself made the path so ([PathRefusedError]).
type PathRefusal string

const (
	// PathOutside is a path that leads out of the box's home.
	PathOutside PathRefusal = "outside"
	// PathLoops is a path whose links lead round to one another, or through
	// more of them than the box follows.
	PathLoops PathRefusal = "loops"
	// PathDenied is a path the box's permissions keep the engine from.
	PathDenied PathRefusal = "denied"
	// PathEngineDir is a home file whose link leads into the engine's own
	// directory, which the engine clears and keeps its records in ([HomeFiles]).
	PathEngineDir PathRefusal = "engine-dir"
)

// Valid reports whether r is a refusal a box gives.
func (r PathRefusal) Valid() bool {
	return r == PathOutside || r == PathLoops || r == PathDenied || r == PathEngineDir
}

// PathRefusedError is an access a box refused for where its path leads: the
// refusal, as the box worded it, with what it was.
//
// It refuses that file, not the box, as [NotRegularFileError] does: what the
// path leads to stays as the box made it, so a retry would be refused until the
// run was settled as lost, its spend uncharged. A collection describes the
// piece and collects the rest. Any other failure is a box that did not answer.
type PathRefusedError struct {
	// Path is the path the box was asked for.
	Path    string
	Refusal PathRefusal
	err     error
}

func (e *PathRefusedError) Error() string { return e.err.Error() }

// Unwrap is the refusal as the box worded it.
func (e *PathRefusedError) Unwrap() error { return e.err }

// Reason is why the file was not read, as the rest of a sentence about it.
func (e *PathRefusedError) Reason() string {
	switch e.Refusal {
	case PathOutside:
		return "leads out of the box, so it was not read"
	case PathLoops:
		return "leads through links that never end, so it was not read"
	case PathEngineDir:
		return "leads into the engine's own directory, so it was not read"
	default:
		return "is closed to the engine by its permissions, so it was not read"
	}
}

// refusedPath is err, a failed access to path as the box words it, classed
// where one of causes says the path is what refused it.
func refusedPath(path string, err error, causes ...error) error {
	cause := errors.Join(causes...)
	switch {
	case errors.Is(cause, fs.ErrPermission):
		return &PathRefusedError{Path: path, Refusal: PathDenied, err: err}
	case errors.Is(cause, syscall.ELOOP):
		return &PathRefusedError{Path: path, Refusal: PathLoops, err: err}
	}
	return err
}

// leftRoot is whether err is an [os.Root] refusing a path that leads out of
// it: the one failure of its walk the system did not give, so the one with no
// errno, and exported by no name. It is what tells a link that dangles outside
// the box, or an absolute one round to itself, which resolves to nothing to
// compare with the home.
func leftRoot(err error) bool {
	var walk *fs.PathError
	var errno syscall.Errno
	return errors.As(err, &walk) && !errors.As(err, &errno) && !errors.Is(err, fs.ErrClosed) &&
		!errors.Is(err, fs.ErrInvalid) && !errors.Is(err, fs.ErrNotExist)
}

// wayOutWords is why a box refused p, a path in its home: a link on its way is
// absolute or leads out of home, which no box follows (os.Root's rule), and
// what to change. Every backend says it, each in its own error.
func wayOutWords(p, home string) string {
	return fmt.Sprintf("a link on the way to %s is absolute or leads out of the home %s, and a box's file "+
		"is reached only through relative links that stay in its home: point the link at a directory under "+
		"the home, relative to it", p, home)
}
