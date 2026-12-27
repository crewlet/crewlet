package boxrun

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ErrNoChild is a file for a child when none runs, or one that ended before the file
// was there.
var ErrNoChild = errors.New("no child runs in the box")

// Puts is the way in for a file while a child runs ([Job.Puts]). Its zero value is ready
// to use, by one run at a time.
type Puts struct {
	mu  sync.Mutex
	run *putRun
}

// putRun is a [Puts] while one run has it.
type putRun struct {
	next chan put
	over chan struct{}
}

// put is one file on its way, done told what became of it.
type put struct {
	at      string
	content []byte
	done    chan error
}

// Put writes content at a path of the box, its directory made where there is none, and
// returns once it is there: whole, and in one step in the place of what was. An error is
// why it is not there, [ErrNoChild] where nobody is left to read it.
func (p *Puts) Put(ctx context.Context, at string, content []byte) error {
	p.mu.Lock()
	run := p.run
	p.mu.Unlock()
	if run == nil {
		return ErrNoChild
	}
	one := put{at: at, content: content, done: make(chan error, 1)}
	select {
	case run.next <- one:
	case <-run.over:
		return ErrNoChild
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-one.done:
		return err
	case <-run.over:
		return ErrNoChild
	case <-ctx.Done():
		return ctx.Err()
	}
}

// begin gives p to one run until end, and is nil where another has it.
func (p *Puts) begin() (run *putRun, end func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.run != nil {
		return nil, nil
	}
	run = &putRun{next: make(chan put), over: make(chan struct{})}
	p.run = run
	return run, sync.OnceFunc(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.run = nil
		close(run.over)
	})
}

// handPut hears what became of the last file and answers with the next, once there is one:
// where it goes, in a line of its own, and what it holds. One question at a time, since
// each is the answer to the one before it.
func (e *engineEnd) handPut(w http.ResponseWriter, r *http.Request) {
	if e.puts == nil {
		http.NotFound(w, r)
		return
	}
	if !e.putting.CompareAndSwap(false, true) {
		refuseTwice(w)
		return
	}
	defer e.putting.Store(false)
	why, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSaid))
	if err != nil {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	if e.given != nil {
		var became error
		if len(why) > 0 {
			became = errors.New(string(why))
		}
		e.given <- became
		e.given = nil
	}
	select {
	case one := <-e.puts.next:
		e.given = one.done
		if json.NewEncoder(w).Encode(one.at) == nil {
			_, _ = w.Write(one.content)
		}
	case <-e.puts.over:
		http.Error(w, "the run is over", http.StatusGone)
	case <-r.Context().Done():
	}
}

// puts writes each file that the engine gives, until the function that it answers is
// called.
func (b *boxEnd) puts(ctx context.Context, wanted bool) (end func()) {
	if !wanted {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for became := ""; ; {
			file, err := b.ask(ctx, http.MethodPost, pathPut, strings.NewReader(became))
			if err != nil {
				return
			}
			became = ""
			if err := writePut(file); err != nil {
				// The engine takes no more of it than this.
				became = err.Error()[:min(len(err.Error()), maxSaid)]
			}
			_ = file.Close()
		}
	}()
	return func() {
		cancel()
		<-ended
	}
}

// writePut writes one file as the engine sent it.
func writePut(from io.Reader) error {
	in, at := bufio.NewReader(from), ""
	line, err := in.ReadBytes('\n')
	if err == nil {
		err = json.Unmarshal(line, &at)
	}
	if err != nil {
		return fmt.Errorf("its name did not come: %w", err)
	}
	dir := filepath.Dir(at)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Whoever reads it meets what was there or all of this, and never a part.
	f, err := os.CreateTemp(dir, ".crewlet-next-*")
	if err != nil {
		return err
	}
	_, err = io.Copy(f, in)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), at)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
