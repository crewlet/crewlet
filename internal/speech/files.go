package speech

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/nativelib"
)

// BesideBinary is where a container image or a package brings files, as `crewlet speech prepare` lays them
// out: <prefix>/share/crewlet/speech for a binary in <prefix>/bin.
const BesideBinary = "share/crewlet/speech"

// RetryAfter is how long a file that couldn't be had is answered with that failure before it is tried again:
// long enough that a page that asks again doesn't ask upstream each time, short enough that a repaired route
// is noticed within a person's patience.
const RetryAfter = time.Minute

// fetchTimeout bounds one file's download: 40 MB at 70 KB/s, slower than which nobody waits for dictation.
const fetchTimeout = 10 * time.Minute

// Config is where a node has its files from.
type Config struct {
	// Dir is `dictation.recognizer_dir`, resolved. Set, it is the only place: nothing is fetched.
	Dir string

	// DataDir is the node's data directory, whose "speech" directory keeps what was fetched.
	DataDir string

	// Pins is which files they are; the zero value is [Pinned].
	Pins Pins
}

// Files is the node's copy of the pinned files.
type Files struct {
	pins Pins

	// dirs are read in order; keep is where a fetched file goes, empty where nothing is fetched.
	dirs []string
	keep string

	now    func() time.Time
	client *http.Client

	// ctx is the fetches' own, ended by [Files.Close]: a person who gives up must not stop a download the
	// next one needs.
	ctx  context.Context //nolint:containedctx // the fetches' lifetime, not a request's
	stop context.CancelFunc

	mu       sync.Mutex
	verified map[string]string
	having   map[string]*having
	failed   map[string]failure
}

// having is one file being found or fetched, which everybody who asks for it waits on.
type having struct {
	done chan struct{}
	path string
	err  error
}

type failure struct {
	at  time.Time
	err error
}

// New is a node's files. Nothing is read or fetched until somebody asks.
func New(cfg Config) *Files {
	ctx, stop := context.WithCancel(context.Background())
	if cfg.Pins.Packs == nil {
		cfg.Pins = Pinned
	}
	f := &Files{pins: cfg.Pins, now: time.Now, ctx: ctx, stop: stop,
		// GUARDED: the pinned address is ours, but where it redirects to is the host's to name (ADR-0072).
		client:   httpx.Guarded(0),
		verified: map[string]string{}, having: map[string]*having{}, failed: map[string]failure{}}
	if cfg.Dir != "" {
		f.dirs = []string{cfg.Dir}
		return f
	}
	if exe, err := os.Executable(); err == nil {
		if exe, err = filepath.EvalSymlinks(exe); err == nil {
			f.dirs = append(f.dirs, filepath.Join(filepath.Dir(filepath.Dir(exe)), filepath.FromSlash(BesideBinary)))
		}
	}
	f.keep = filepath.Join(cfg.DataDir, "speech")
	f.dirs = append(f.dirs, f.keep)
	return f
}

// Close ends every fetch.
func (f *Files) Close() { f.stop() }

// Availability says whether the files every language needs can be had here, as far as this node knows: a file
// nobody has asked for yet counts as one it can have.
func (f *Files) Availability() Availability {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, file := range f.pins.Common() {
		if was, ok := f.failed[file.Name]; ok && f.now().Sub(was.at) < RetryAfter {
			return Availability{Reason: ReasonFilesUnavailable}
		}
	}
	return Availability{Available: true}
}

// Offers is what this node can hand out: every pack, or those in `dictation.recognizer_dir`.
func (f *Files) Offers() Pins {
	out := f.pins
	if f.keep != "" {
		return out
	}
	out.Packs = slices.DeleteFunc(slices.Clone(out.Packs), func(p Pack) bool {
		info, err := os.Stat(filepath.Join(f.dirs[0], p.Name))
		return err != nil || !info.Mode().IsRegular()
	})
	return out
}

// Open is the file a browser names by [File.Served], fetched first where this node doesn't have it. It answers
// [ErrUnknownFile] or [ErrUnavailable]; the caller closes the file.
func (f *Files) Open(ctx context.Context, served string) (*os.File, File, error) {
	file, err := f.pins.served(served)
	if err != nil {
		return nil, File{}, err
	}
	path, err := f.path(ctx, file)
	if err != nil {
		return nil, File{}, err
	}
	opened, err := os.Open(path)
	if err != nil {
		// Somebody removed it since it was verified: the next one to ask has it fetched again.
		f.mu.Lock()
		delete(f.verified, file.Name)
		f.mu.Unlock()
		return nil, File{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return opened, file, nil
}

// path is where a verified copy of file is.
func (f *Files) path(ctx context.Context, file File) (string, error) {
	f.mu.Lock()
	if path, ok := f.verified[file.Name]; ok {
		f.mu.Unlock()
		return path, nil
	}
	if was, ok := f.failed[file.Name]; ok && f.now().Sub(was.at) < RetryAfter {
		f.mu.Unlock()
		return "", was.err
	}
	h := f.having[file.Name]
	if h == nil {
		h = &having{done: make(chan struct{})}
		f.having[file.Name] = h
		go f.have(file, h) //nolint:contextcheck // the fetch outlives the request that began it (ctx)
	}
	f.mu.Unlock()
	select {
	case <-h.done:
		return h.path, h.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// have finds or fetches file for everybody waiting on h.
func (f *Files) have(file File, h *having) {
	path, err := f.find(file)
	if err != nil && f.keep != "" {
		path, err = f.fetch(file)
	}
	f.mu.Lock()
	delete(f.having, file.Name)
	if err != nil {
		h.err = fmt.Errorf("%w: %s: %w", ErrUnavailable, file.Name, err)
		f.failed[file.Name] = failure{at: f.now(), err: h.err}
	} else {
		h.path = path
		f.verified[file.Name] = path
		delete(f.failed, file.Name)
	}
	f.mu.Unlock()
	close(h.done)
	if err != nil && f.ctx.Err() == nil {
		log.Error("speech_file_unavailable", "file", file.Name, "error", err.Error(),
			"hint", "it is tried again after "+RetryAfter.String()+"; on a host without internet, set dictation.recognizer_dir "+
				"to a directory that `crewlet speech prepare` wrote")
	}
}

// find is the first copy of file that matches its pin.
func (f *Files) find(file File) (string, error) {
	var first error
	for _, dir := range f.dirs {
		err := nativelib.Verify(dir, []nativelib.File{{Path: file.Name, SHA256: file.SHA256}})
		if err == nil {
			return filepath.Join(dir, file.Name), nil
		}
		if first == nil {
			first = err
		}
	}
	return "", first
}

func (f *Files) fetch(file File) (string, error) {
	began := f.now()
	log.Info("speech_file_fetching", "file", file.Name, "bytes", file.Size)
	path, err := fetch(f.ctx, f.client, file, f.keep, nil)
	if err == nil {
		log.Info("speech_file_fetched", "file", file.Name, "took", f.now().Sub(began).Round(time.Millisecond).String())
	}
	return path, err
}

// fetch downloads file into dir, where it has its name only once its digest matched. progress, where given,
// hears each read's length.
func fetch(ctx context.Context, client *http.Client, file File, dir string, progress func(n int)) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("creating the directory for dictation's files: %w", err)
	}
	final := filepath.Join(dir, file.Name)
	// What a fetch that was killed left behind.
	if left, err := filepath.Glob(final + ".tmp-*"); err == nil {
		for _, name := range left {
			_ = os.Remove(name)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, file.URL, nil)
	if err != nil {
		return "", fmt.Errorf("%s: %w", file.URL, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("downloading %s: %w", file.URL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("downloading %s: %s", file.URL, resp.Status)
	}
	// ONE BYTE PAST THE PIN, so a longer answer fails its digest rather than being cut to fit.
	staged, err := nativelib.Stage(&counted{r: io.LimitReader(resp.Body, file.Size+1), heard: progress}, final, file.SHA256)
	if err != nil {
		return "", fmt.Errorf("%s: %w", file.URL, err)
	}
	if err := nativelib.Commit(map[string]string{final: staged}); err != nil {
		return "", err
	}
	return final, nil
}

// counted tells heard of every read.
type counted struct {
	r     io.Reader
	heard func(n int)
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if c.heard != nil && n > 0 {
		c.heard(n)
	}
	return n, err
}
