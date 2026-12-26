package harnessprofile

import (
	"bytes"
	"errors"
	"fmt"

	"gopkg.in/yaml.v3"
)

// THE BOUNDS OF A FILE A LAUNCH HOLDS TO ITS ADDRESSES, since a box may write anything there
// and the engine reads it: each is checked before what it bounds is made, and past one the
// launch ends.
const (
	// MaxAddressFileBytes is the most one such file may be. The settings Hermes's installers
	// write are the largest there are, 134 KB in 0.23.3 and 138 KB in 1.1.0, nearly all of it
	// comments: a person has some seven times that to add.
	MaxAddressFileBytes = 1 << 20

	// maxSettingBytes is the most of it that may stand outside comments, a setting there
	// costing its readers hundreds of times its size and a comment next to nothing. Those of
	// the shipped file come to 4 KB: a person has eight times that. At this size the
	// costliest file measured takes 0.9 s, and an `.env` and a settings file crafted together
	// so that every pass costs the most take 3.1 s; both stay under 40 MB. Half of it would
	// refuse ordinary files to spare that pair's own launch.
	maxSettingBytes = 32 << 10

	// maxValueBytes is the most a variable may come to with its references followed: Linux
	// starts no program with a longer one.
	maxValueBytes = 128 << 10

	// maxValuesBytes is the most all of a file's may come to, and a file of settings with each
	// part it shares written out where it is referred to, comments with it.
	maxValuesBytes = 2 * MaxAddressFileBytes

	// maxWrittenBytes is the most the settings alone may come to then, their lines set in as
	// deep as they lie there.
	maxWrittenBytes = 4 * maxSettingBytes

	// maxDepth is how deep settings may lie within one another, far past any a harness reads.
	maxDepth = 100
)

// tooMuch is a file past one of its bounds, which no reader here goes on with.
type tooMuch string

func (e tooMuch) Error() string { return string(e) }

const (
	errFileBytes    = tooMuch("it is larger than 1 MiB, the most the engine reads of a harness's settings: make it smaller")
	errSettingBytes = tooMuch("it holds more than 32 KiB beside its comments, the most the engine reads of a harness's settings: " +
		"make it smaller")
	errValueBytes = tooMuch("a variable comes to more than 128 KiB with its references followed, more than a program " +
		"can be started with: take references out of it")
	errValuesBytes = tooMuch("its variables come to more than 2 MiB with their references followed: take references out of them")
	errWritten     = tooMuch("it comes to more than 128 KiB beside its comments with each part it shares written out: take references to shared parts out, " +
		"or make it smaller")
	errWrittenAll = tooMuch("it comes to more than 2 MiB with each part it shares and their comments written out: take references " +
		"to shared parts out, or make it smaller")
	errDepth = tooMuch("it holds settings more than 100 levels deep: take the deepest out")
)

// Fits refuses content, all of a file or as much of it as was read, past
// [MaxAddressFileBytes], or [maxSettingBytes] beside its comments: the lines that begin as
// one, of which the end alone counts.
func Fits(content []byte) error {
	if len(content) > MaxAddressFileBytes {
		return errFileBytes
	}
	left := maxSettingBytes
	for len(content) > 0 && left >= 0 {
		line := content
		if end := bytes.IndexAny(content, "\r\n"); end >= 0 {
			line = content[:end+1]
		}
		content = content[len(line):]
		if text := bytes.TrimLeft(line, " \t"); len(text) > 0 && text[0] == '#' {
			left--
		} else {
			left -= len(line)
		}
	}
	if left < 0 {
		return errSettingBytes
	}
	return nil
}

// isTooMuch reports whether err is a file past one of its bounds.
func isTooMuch(err error) bool {
	var past tooMuch
	return errors.As(err, &past)
}

// writtenSize is what a node comes to written out: bytes at no depth of its own, how many
// lines, which each level sets in by two, how many levels lie below it, and its comments.
type writtenSize struct{ bytes, lines, levels, comments int }

// fits refuses a file of settings that is too deep or too large with its references written
// out, BEFORE ANY READER WRITES THEM OUT.
func fits(root *yaml.Node) error {
	_, err := (&sizing{known: map[*yaml.Node]writtenSize{}, within: map[*yaml.Node]bool{}}).of(root, 0)
	return err
}

type sizing struct {
	known  map[*yaml.Node]writtenSize // of each node with a name to refer to it by
	within map[*yaml.Node]bool
}

func (s *sizing) of(node *yaml.Node, depth int) (writtenSize, error) {
	if node.Kind == yaml.AliasNode {
		if s.within[node.Alias] {
			return writtenSize{}, fmt.Errorf("line %d refers to a part it is in itself", node.Line)
		}
		if size, known := s.known[node.Alias]; known {
			return size, size.fit(depth)
		}
		return s.of(node.Alias, depth)
	}
	if depth > maxDepth {
		return writtenSize{}, errDepth
	}
	if node.Anchor != "" {
		s.within[node] = true
		defer delete(s.within, node)
	}
	size := writtenSize{lines: 1, bytes: len(node.Value) + 2,
		comments: len(node.HeadComment) + len(node.LineComment) + len(node.FootComment)}
	below := depth + 1
	if node.Kind == yaml.DocumentNode {
		below = depth
	}
	for _, child := range node.Content {
		in, err := s.of(child, below)
		if err != nil {
			return writtenSize{}, err
		}
		size.bytes += in.bytes + 2*in.lines
		size.lines += in.lines
		size.levels = max(size.levels, in.levels+1)
		size.comments += in.comments
		if size.bytes > maxWrittenBytes {
			return writtenSize{}, errWritten
		}
		if size.bytes+size.comments > maxValuesBytes {
			return writtenSize{}, errWrittenAll
		}
	}
	if node.Anchor != "" {
		s.known[node] = size
	}
	return size, nil
}

// fit refuses a part referred to at depth.
func (w writtenSize) fit(depth int) error {
	if depth+w.levels > maxDepth {
		return errDepth
	}
	return nil
}
