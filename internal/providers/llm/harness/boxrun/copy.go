package boxrun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
)

// Copy is a file of the box that is kept on the engine's machine too, for whatever
// there reads a harness's files. One that the box no longer has stays as it was. All
// the files of one Copy hold at most [childrun.MaxOutput], and a run whose files pass
// that, or cannot be kept, is ended ([childrun.CutFile]).
type Copy struct {
	// At is the file in the box. Its last element may be a pattern
	// ([filepath.Match]), and is then every file there that has such a name.
	At string
	// To is the directory it is kept in, by the name it has in the box.
	To string
	// Grows is a file that is only added to: what is new of it crosses. Any other
	// crosses whole each time it changed, and takes the last one's place in one step.
	Grows bool
	// Changed, where set, is told of each change once it is there, and holds up the
	// next until it returns.
	Changed func()
}

// maxCopies bounds the files that one [Copy] is.
const maxCopies = 64

// errOutOfStep is what is new of a file whose beginning is not here.
var errOutOfStep = errors.New("what is there of it is not what this goes on from")

// names reports whether name is one of c's files: of all that a box says, the one
// word that a path is made of.
func (c *Copy) names(name string) bool {
	like, err := filepath.Match(filepath.Base(c.At), name)
	return like && err == nil && filepath.IsLocal(name) && filepath.Base(name) == name && name != "."
}

// put writes what came of name: in the place of what is there, or behind it, where
// from says how much that is.
func (c *Copy) put(name string, from int64, body io.Reader) (n int64, err error) {
	if err = os.MkdirAll(c.To, 0o700); err != nil {
		return 0, err
	}
	root, err := os.OpenRoot(c.To)
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	to, how := name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC
	switch {
	case !c.Grows:
		// Whoever reads it meets the last one or this one, and never a part.
		to = ".crewlet-next-" + name
	case from > 0:
		how = os.O_WRONLY | os.O_APPEND
	}
	f, err := root.OpenFile(to, how, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return 0, errOutOfStep
	}
	if err != nil {
		return 0, err
	}
	if info, serr := f.Stat(); serr != nil || info.Size() != from {
		err = errors.Join(serr, errOutOfStep)
	} else {
		n, err = io.Copy(f, body)
	}
	if err = errors.Join(err, f.Close()); err == nil && to != name {
		err = root.Rename(to, name)
	}
	if err != nil && to != name {
		// What came of a login is no login, and is not left beside it.
		_ = root.Remove(to)
	}
	return n, err
}

// takeCopy puts one change of a file where the engine reads it.
func (e *engineEnd) takeCopy(w http.ResponseWriter, r *http.Request) {
	at, ok := place(w, r, len(e.job.Copies))
	if !ok {
		return
	}
	c, asked := &e.job.Copies[at], r.URL.Query()
	name := asked.Get(nameParam)
	from, err := strconv.ParseUint(asked.Get(fromParam), 10, 63)
	if err != nil || !c.names(name) {
		http.NotFound(w, r)
		return
	}
	e.copying.Lock()
	defer e.copying.Unlock()
	if closed(e.ended) {
		refuseTwice(w)
		return
	}
	held, files, room := e.copies[at], 1, int64(childrun.MaxOutput)-int64(from)
	for other, size := range held {
		if other != name {
			files++
			room -= size
		}
	}
	if files > maxCopies {
		e.cutShort(w, c, fmt.Errorf("there are more than %d of it", maxCopies))
		return
	}
	body := &counted{from: http.MaxBytesReader(w, r.Body, max(room, 0))}
	n, err := c.put(name, int64(from), body)
	var past *http.MaxBytesError
	switch {
	case errors.As(body.err, &past):
		e.cutShort(w, c, fmt.Errorf("it holds more than %d bytes", childrun.MaxOutput))
		return
	case errors.Is(err, errOutOfStep):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case err != nil && body.err == nil:
		e.cutShort(w, c, err)
		return
	case err != nil:
		// The link's own end, which ends the run by itself.
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	held[name] = int64(from) + n
	if c.Changed != nil {
		c.Changed()
	}
	w.WriteHeader(http.StatusNoContent)
}

// cutShort ends the run over a file of c: whoever reads it would go on as though
// nothing more had come. It is named as the job does, not as the box.
func (e *engineEnd) cutShort(w http.ResponseWriter, c *Copy, why error) {
	cut := &childrun.Cut{Stream: filepath.Base(c.At), Why: childrun.CutFile, Err: why}
	e.mu.Lock()
	if e.cut == nil {
		e.cut = cut
	}
	e.mu.Unlock()
	e.giveUp(cut)
	http.Error(w, "it could not be kept", http.StatusInsufficientStorage)
}

// counted reads from, and knows how much came and what stopped it before its end.
type counted struct {
	from io.Reader
	n    int64
	err  error
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.from.Read(p)
	c.n += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		c.err = err
	}
	return n, err
}

// copies tells the engine of each change to the files of its copies while the child
// runs, a stopped one too, and with done of the last. What stands there before the
// child does is the engine's own, which it has.
func (b *boxEnd) copies(ctx context.Context, of []copyMessage) (done func()) {
	if len(of) == 0 {
		return func() {}
	}
	c := newCopier(of, func(ctx context.Context, at int, name string, from int64, body io.Reader) error {
		return b.send(ctx, fmt.Sprintf("%s%d?%s", pathCopy, at,
			url.Values{nameParam: {name}, fromParam: {strconv.FormatInt(from, 10)}}.Encode()), body)
	})
	c.look(ctx, before)
	over, last := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(last)
		every := time.NewTicker(childrun.Poll)
		defer every.Stop()
		for {
			select {
			case <-every.C:
				c.look(ctx, during)
			case <-over:
				c.look(ctx, after)
				return
			}
		}
	}()
	return func() {
		close(over)
		<-last
	}
}

// moment is when a look is taken: before its child runs, while it does and after it.
type moment int

const (
	before moment = iota
	during
	after
)

// copier knows what the engine has of each file that it keeps a copy of.
type copier struct {
	of   []copyMessage
	tell func(ctx context.Context, at int, name string, from int64, body io.Reader) error
	told []map[string]*toldFile
}

// toldFile is one file as it was last seen, and what the engine was told of it: how
// much of one that grows, or the whole of any other.
type toldFile struct {
	seen os.FileInfo
	size int64
	text []byte
	// rests is a file that has not changed since the engine was told of it.
	rests bool
}

func newCopier(of []copyMessage, tell func(ctx context.Context, at int, name string, from int64, body io.Reader) error) *copier {
	c := &copier{of: of, tell: tell}
	for range of {
		c.told = append(c.told, map[string]*toldFile{})
	}
	return c
}

// look tells of each file that changed. One that cannot be read, or be told of, is
// looked at again: a link that is gone ends the run by itself.
func (c *copier) look(ctx context.Context, when moment) {
	for at, m := range c.of {
		dir, like := filepath.Split(m.At)
		names := []string{like}
		if strings.ContainsAny(like, `*?[\`) {
			names = nil
			entries, _ := os.ReadDir(dir)
			for _, entry := range entries {
				if fits, _ := filepath.Match(like, entry.Name()); fits {
					names = append(names, entry.Name())
				}
			}
		}
		for _, name := range names {
			_ = c.file(ctx, at, name, when)
		}
	}
}

// file looks at one file.
func (c *copier) file(ctx context.Context, at int, name string, when moment) error {
	f, err := openFile(filepath.Join(filepath.Dir(c.of[at].At), name))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	seen, err := f.Stat()
	if err != nil {
		return err
	}
	told := c.told[at][name]
	if told == nil {
		told = &toldFile{}
		c.told[at][name] = told
	}
	last := told.seen
	told.seen = seen
	another := last == nil || !os.SameFile(last, seen)
	if c.of[at].Grows {
		return c.grown(ctx, at, name, told, f, another, when)
	}
	if another || last.Size() != seen.Size() || !last.ModTime().Equal(seen.ModTime()) {
		told.rests = false
		if when == during {
			// IT MAY BE HALF WRITTEN, and is told of once it stood still for a look.
			return nil
		}
	}
	if told.rests && when == during {
		return nil
	}
	text, err := io.ReadAll(io.LimitReader(f, childrun.MaxOutput+1))
	if err != nil {
		return err
	}
	if when != before && !bytes.Equal(text, told.text) {
		if err = c.tell(ctx, at, name, 0, bytes.NewReader(text)); err != nil {
			return err
		}
	}
	told.text, told.rests = text, true
	return nil
}

// grown tells what is new of a file that grows, and all of it where it is another file
// than it was or where the engine has not what it goes on from.
func (c *copier) grown(ctx context.Context, at int, name string, told *toldFile, f *os.File, another bool, when moment) error {
	size := told.seen.Size()
	if when == before {
		told.size = size
		return nil
	}
	from := told.size
	if another || size < from {
		from = 0
	}
	if size == from && !another {
		return nil
	}
	for {
		body := &counted{from: io.NewSectionReader(f, from, size-from)}
		err := c.tell(ctx, at, name, from, body)
		if err == nil {
			told.size = from + body.n
			return nil
		}
		if from == 0 {
			// Told of again at the next look, whole.
			told.size, told.seen = 0, nil
			return err
		}
		from = 0
	}
}
