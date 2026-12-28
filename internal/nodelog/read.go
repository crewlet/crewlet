package nodelog

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/textcut"
)

// Window is how far back a read goes that names no beginning.
const Window = time.Hour

const (
	// DefaultLines is how many lines an answer holds where its reader asks for no other number.
	DefaultLines = 100
	// MaxLines is how many it may ask for: about the most a person scrolls through.
	MaxLines = 500

	// maxNames is how many names an answer lists. With twenty-five lines beside them these come to
	// 14 KB on a node's own logs, and one step of Ask Crewlet reads 16.
	maxNames = 25

	// maxAnswerBytes bounds the lines of an answer, which crosses from node to node as one message:
	// what [MaxLines] of the usual size come to. maxSaidBytes is one text of a line's part of it, which
	// holds a stack at length.
	maxAnswerBytes = 256 << 10
	maxSaidBytes   = 16 << 10

	// outOfOrder is how much later than its place says a line may have been logged. Two goroutines
	// that log at once write in either order, and a clock is set back.
	outOfOrder = time.Minute

	// block is how much of a file is read at once.
	block = 256 << 10
)

// ErrInvalid is a question no log answers.
var ErrInvalid = errors.New("nodelog: invalid question")

// Levels are the levels a question may name: a copy holds no line at debug.
var Levels = []logging.Level{logging.LevelInfo, logging.LevelWarn, logging.LevelError}

// Query is what is asked of a node's log. The zero value is every line of the last hour.
type Query struct {
	// Since is where the window begins, and Until where it ends, itself outside. Until is now where
	// none is given, and Since [Window] before it.
	Since time.Time `json:"since,omitzero"` //fleettime:local judged by the node that logged the lines, on its own clock
	Until time.Time `json:"until,omitzero"` //fleettime:local
	// Level is the least level, info where none is given.
	Level logging.Level `json:"level,omitempty"`
	// Words are what every line holds, all of them, anywhere in it and in either case.
	Words string `json:"words,omitempty"`
	// Limit is how many lines at the most, [DefaultLines] where none is given.
	Limit int `json:"limit,omitempty"`
	// Sentences leaves each line's Said out, and finds no words there: for a reader who may not be
	// told who did something.
	Sentences bool `json:"sentences,omitempty"`
}

// Check refuses a question no log answers ([ErrInvalid]).
func (q Query) Check() error {
	switch {
	case q.Level != "" && !slices.Contains(Levels, q.Level):
		return fmt.Errorf("%w: level is %q; a node keeps its lines at info, warn and error", ErrInvalid, q.Level)
	case q.Limit < 0 || q.Limit > MaxLines:
		return fmt.Errorf("%w: limit is %d; it is from 1 to %d", ErrInvalid, q.Limit, MaxLines)
	case !q.Since.IsZero() && !q.Until.IsZero() && !q.Since.Before(q.Until):
		return fmt.Errorf("%w: since is not before until", ErrInvalid)
	}
	return nil
}

// at is q with each of its defaults, asked at now.
func (q Query) at(now time.Time) Query {
	q.Until = cmp.Or(q.Until, now)
	q.Since = cmp.Or(q.Since, q.Until.Add(-Window))
	q.Level = cmp.Or(q.Level, logging.LevelInfo)
	q.Limit = cmp.Or(q.Limit, DefaultLines)
	return q
}

// Answer is what a node's log holds of a question's window.
type Answer struct {
	// Since and Until are the window, on the node's own clock.
	Since time.Time `json:"since"` //fleettime:local
	Until time.Time `json:"until"` //fleettime:local
	// KeptSince is the oldest line there is, absent where the log holds none: before it, nothing is
	// known of the node.
	KeptSince time.Time `json:"kept_since,omitzero"`

	// Names counts the window's lines that match by their name, the worst level first and then the
	// most often. NamesTotal is how many names there are, which can be more than are listed, and Total
	// how many lines.
	Names      []Name `json:"names"`
	NamesTotal int    `json:"names_total"`
	Total      int    `json:"total"`

	// Lines are the newest of them, the newest first. Next is the `until` that goes on from there,
	// absent where they are all.
	Lines []Line    `json:"lines"`
	Next  time.Time `json:"next,omitzero"`
}

// Name is one name's lines in a window.
type Name struct {
	Name      string        `json:"name"`
	Component string        `json:"component"`
	Level     logging.Level `json:"level"`
	Lines     int           `json:"lines"`
	// First and Last are the oldest and the newest of them.
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
}

// Line is one line.
type Line struct {
	At    time.Time     `json:"at"`
	Level logging.Level `json:"level"`
	// Component is the subsystem that logged it, and Name its fixed name.
	Component string `json:"component"`
	Name      string `json:"name"`
	// Error is what it failed with, which can quote whoever answered: a vendor, a harness, a person's own
	// server. Detail is what the engine makes of that, and Said all else the line says, as `key=value`,
	// who did something among it.
	Error  string `json:"error,omitempty" untrusted:"fence"`
	Detail string `json:"detail,omitempty" untrusted:"fence"`
	Said   string `json:"said,omitempty" untrusted:"fence"`
}

// Read answers q.
func (l *Log) Read(ctx context.Context, q Query) (Answer, error) {
	if l == nil {
		return Answer{}, ErrNotKept
	}
	if err := q.Check(); err != nil {
		return Answer{}, err
	}
	select {
	case l.reading <- struct{}{}:
		defer func() { <-l.reading }()
	case <-ctx.Done():
		return Answer{}, ctx.Err()
	}
	parts, err := l.file.Parts()
	if err != nil {
		return Answer{}, fmt.Errorf("nodelog: %w", err)
	}
	defer func() {
		for _, part := range parts {
			_ = part.Close()
		}
	}()
	f := newFinding(q.at(time.Now()))
	for _, part := range parts {
		var on bool
		if on, err = backward(ctx, part, part.Size(), f.line); err != nil {
			return Answer{}, fmt.Errorf("nodelog: read the log: %w", err)
		}
		if !on {
			break
		}
	}
	out := f.answer()
	out.KeptSince, err = oldest(parts)
	return out, err
}

// finding is a question on its way through a log.
type finding struct {
	Query
	words []string
	names map[nameKey]*Name
	total int
	// newest are the newest lines so far in the order of their time: as many as are asked for, and
	// every other of the last one's instant.
	newest []logging.Line
}

type nameKey struct {
	name, component string
	level           logging.Level
}

func newFinding(q Query) *finding {
	return &finding{Query: q, words: strings.Fields(strings.ToLower(q.Words)), names: map[nameKey]*Name{}}
}

// line takes one line more, each written before the last, and reports whether an older one can still
// be in the window.
func (f *finding) line(raw []byte) bool {
	l, err := logging.ParseLine(raw)
	if err != nil {
		return true // Half a line, which a full disk or a crash left.
	}
	if l.At.Before(f.Since) {
		return !l.At.Before(f.Since.Add(-outOfOrder))
	}
	if l.At.Before(f.Until) && l.Level >= f.Level.Slog() && f.holdsWords(l) {
		f.total++
		f.count(l)
		f.keep(l)
	}
	return true
}

// holdsWords reports whether l holds every word asked for, AS ITS READER SEES IT, or a word copied out
// of an answer would find nothing.
func (f *finding) holdsWords(l logging.Line) bool {
	if len(f.words) == 0 {
		return true
	}
	said := f.says(l)
	text := strings.ToLower(strings.Join([]string{l.Component, l.Event, said.String(), said.Error, said.Detail}, " "))
	return !slices.ContainsFunc(f.words, func(word string) bool { return !strings.Contains(text, word) })
}

// says is what l says, as much of it as was asked for.
func (f *finding) says(l logging.Line) logging.Said {
	said := l.Said()
	if f.Sentences {
		said.Rest = ""
	}
	return said
}

func (f *finding) count(l logging.Line) {
	key := nameKey{l.Event, l.Component, levelOf(l)}
	n := f.names[key]
	if n == nil {
		n = &Name{Name: l.Event, Component: l.Component, Level: key.level, First: l.At, Last: l.At}
		f.names[key] = n
	}
	n.Lines++
	if l.At.Before(n.First) {
		n.First = l.At
	}
	if l.At.After(n.Last) {
		n.Last = l.At
	}
}

// keep has l among the newest where it is one. They come nearly in order, so its place is at the end
// or close to it.
func (f *finding) keep(l logging.Line) {
	at := len(f.newest)
	if at >= f.Limit && l.At.Before(f.newest[at-1].At) {
		return
	}
	for at > 0 && f.newest[at-1].At.Before(l.At) {
		at--
	}
	f.newest = slices.Insert(f.newest, at, l.Clone())
	if len(f.newest) > f.Limit {
		f.newest = f.newest[:sameInstant(f.newest, f.Limit-1)]
	}
}

// sameInstant is where the instant of lines[i] ends.
func sameInstant(lines []logging.Line, i int) int {
	end := i + 1
	for end < len(lines) && lines[end].At.Equal(lines[i].At) {
		end++
	}
	return end
}

func (f *finding) answer() Answer {
	out := Answer{Since: f.Since.UTC(), Until: f.Until.UTC(), Names: make([]Name, 0, len(f.names)),
		NamesTotal: len(f.names), Total: f.total, Lines: []Line{}}
	for _, n := range f.names {
		n.First, n.Last = n.First.UTC(), n.Last.UTC()
		out.Names = append(out.Names, *n)
	}
	slices.SortFunc(out.Names, func(a, b Name) int {
		return cmp.Or(cmp.Compare(b.Level.Slog(), a.Level.Slog()), cmp.Compare(b.Lines, a.Lines),
			cmp.Compare(a.Name, b.Name), cmp.Compare(a.Component, b.Component))
	})
	out.Names = out.Names[:min(len(out.Names), maxNames)]

	// A PAGE IS WHOLE INSTANTS, since the next one ends at a time: a line left out beside one of its
	// own instant would be in neither, or that one in both. So it holds one instant at least, whatever
	// that comes to.
	size := 0
	for i := 0; i < len(f.newest); {
		end := sameInstant(f.newest, i)
		instant := make([]Line, 0, end-i)
		for _, l := range f.newest[i:end] {
			line := f.lineOf(l)
			size += len(line.Name) + len(line.Component) + len(line.Error) + len(line.Detail) + len(line.Said)
			instant = append(instant, line)
		}
		if i > 0 && (end > f.Limit || size > maxAnswerBytes) {
			break
		}
		out.Lines, i = append(out.Lines, instant...), end
	}
	if given := len(out.Lines); given < f.total {
		out.Next = out.Lines[given-1].At
	}
	return out
}

func (f *finding) lineOf(l logging.Line) Line {
	said := f.says(l)
	cut := func(s string) string { return textcut.Within(s, maxSaidBytes) }
	return Line{At: l.At.UTC(), Level: levelOf(l), Component: l.Component, Name: l.Event,
		Error: cut(said.Error), Detail: cut(said.Detail), Said: cut(said.Rest)}
}

// levelOf is the level of l by the name an operator gives it.
func levelOf(l logging.Line) logging.Level {
	switch {
	case l.Level >= logging.LevelError.Slog():
		return logging.LevelError
	case l.Level >= logging.LevelWarn.Slog():
		return logging.LevelWarn
	}
	return logging.LevelInfo
}

// backward hands each line of r, which is size long, to line, the last one first, until line wants no
// more: it reports whether line would have had another. The bytes are line's only until it returns.
func backward(ctx context.Context, r io.ReaderAt, size int64, line func([]byte) bool) (bool, error) {
	var buf, begun []byte // begun is the end of a line that begins before what was read last.
	for end := size; end > 0; {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		n := int(min(block, end))
		end -= int64(n)
		buf = slices.Grow(buf[:0], n+len(begun))
		text := buf[:n+len(begun)]
		copy(text[n:], begun) // First: begun lies where the next block goes.
		if _, err := r.ReadAt(text[:n], end); err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		for {
			i := bytes.LastIndexByte(text, '\n')
			if i < 0 {
				break
			}
			if whole := text[i+1:]; len(whole) > 0 && !line(whole) {
				return false, nil
			}
			text = text[:i]
		}
		begun = text
	}
	return len(begun) == 0 || line(begun), nil
}

// oldest is when the first line there is was logged, zero where there is none.
func oldest(parts []*logging.Part) (time.Time, error) {
	for _, part := range slices.Backward(parts) {
		first := make([]byte, min(part.Size(), block))
		if _, err := part.ReadAt(first, 0); err != nil && !errors.Is(err, io.EOF) {
			return time.Time{}, fmt.Errorf("nodelog: read the log's first line: %w", err)
		}
		for raw := range bytes.Lines(first) {
			if l, err := logging.ParseLine(raw); err == nil {
				return l.At.UTC(), nil
			}
		}
	}
	return time.Time{}, nil
}
