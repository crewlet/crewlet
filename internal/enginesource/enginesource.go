// Package enginesource is Crewlet's own source at the build this process runs, for the
// Advisor's model to look a fault up in.
//
// # One public request, with nothing of the company in it
//
// The source is the public repository's archive of the build, fetched the first time
// somebody asks. The request names the build and nothing else, and every search and read
// is answered here. A repository asked a file at a time would be sent names a model chose,
// after it read text a stranger may have written.
//
// # What is kept, and for how long
//
// What runs: the Go source without its tests, the schema's migrations, and the scripts and
// profiles the binary carries. It is kept packed in a temporary file with no name, about
// 25 MB that go with the process however it ends. A build never changes while a process
// runs, so it is fetched once.
//
// Not every build has a public source: issuereport.Origin.SourceRef says which.
package enginesource

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"compress/flate"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/textcut"
)

// archives is where the public repository answers a build's source.
const archives = "https://github.com/crewlet/crewlet/archive/"

const (
	// fetchFor bounds the fetch. The archive is about 100 MB, so a link of 5 Mbit/s still
	// brings it, and whoever waits has minutes of its own.
	fetchFor = 3 * time.Minute
	// askAgain is how long a fetch that failed answers for the next one: a run asks many
	// times in its few minutes, and each would wait out the same silence.
	askAgain = 10 * time.Minute
	// maxKept bounds what is kept, unpacked: nearly four times what it is today.
	maxKept = 256 << 20
)

// The bounds of an answer: what a model reads at once and still finds its way in.
const (
	maxHits      = 40
	maxHitBytes  = 200
	maxLines     = 250
	maxReadBytes = 16 << 10
	// before is how many lines ahead of a line somebody names a read starts, so what the
	// line is part of is read with it.
	before = 40
	// maxListed is how many names of a directory are listed.
	maxListed = 400
	// maxSought bounds what is searched for: a name or a phrase of one line.
	maxSought = 200
)

// Source is one build's source. Its methods are safe to call together.
type Source struct {
	ref    string
	url    string
	client *http.Client
	now    func() time.Time
	limit  int64
	// turn is held by whoever fetches, and guards what is below: a caller whose context
	// ends stops waiting for it.
	turn     chan struct{}
	held     *held
	failed   error
	failedAt time.Time
}

// At is the source at ref, a commit or a release's tag of the public repository
// (issuereport.Origin.SourceRef). Nothing is fetched until somebody asks.
func At(ref string) *Source { return at(ref, archives, httpx.Client(0), time.Now) }

// at is [At] asking base through client.
func at(ref, base string, client *http.Client, now func() time.Time) *Source {
	return &Source{ref: ref, url: base + ref + ".tar.gz", client: client, now: now, limit: maxKept,
		turn: make(chan struct{}, 1)}
}

// Search is each line that holds text, by its file and number, in in: a directory or a file
// of the source, "" for all of it.
func (s *Source) Search(ctx context.Context, text, in string) (string, error) {
	text, in = strings.TrimSpace(text), named(in)
	if text == "" || len(text) > maxSought || strings.ContainsAny(text, "\r\n") {
		return "", fmt.Errorf("search for one name or phrase, of 1 to %d characters on one line", maxSought)
	}
	h, err := s.source(ctx)
	if err != nil {
		return "", err
	}
	var hits []string
	total, files, perDir := 0, 0, map[string]int{}
	for _, name := range h.names {
		if in != "" && name != in && !strings.HasPrefix(name, in+"/") {
			continue
		}
		if err := ctx.Err(); err != nil {
			return "", context.Cause(ctx)
		}
		files++
		body, err := h.read(name)
		if err != nil {
			return "", err
		}
		if !bytes.Contains(body, []byte(text)) {
			continue
		}
		for n, line := range lines(body) {
			if !strings.Contains(line, text) {
				continue
			}
			total++
			perDir[path.Dir(name)]++
			if len(hits) < maxHits {
				hits = append(hits, fmt.Sprintf("%s:%d\t%s", name, n+1,
					textcut.Within(strings.TrimSpace(line), maxHitBytes)))
			}
		}
	}
	switch {
	case files == 0:
		return "", none(in)
	case total == 0:
		return "No line holds it as it is written. Search for a shorter part of it.", nil
	case total == len(hits):
		return strings.Join(hits, "\n"), nil
	}
	return fmt.Sprintf("%d lines hold it, most of them in %s. These are the first %d; search in one directory for "+
		"the others.\n%s", total, most(perDir), len(hits), strings.Join(hits, "\n")), nil
}

// most is the directories holding the most hits, the first of them first.
func most(perDir map[string]int) string {
	dirs := slices.SortedFunc(maps.Keys(perDir), func(a, b string) int {
		return cmp.Or(cmp.Compare(perDir[b], perDir[a]), strings.Compare(a, b))
	})
	var said []string
	for _, d := range dirs[:min(len(dirs), 5)] {
		said = append(said, fmt.Sprintf("%s (%d)", d, perDir[d]))
	}
	return strings.Join(said, ", ")
}

// Passage is what one read answers.
type Passage struct {
	// File is the file it is from, as the source names it, "" for what a directory holds.
	File string
	// Text is the answer, a file's lines each under its number, and Lines those lines alone.
	Text, Lines string
}

// Read is the file at where from line from on. where may name its line, as a search does
// (internal/engine/run.go:120): it is read with what stands before it. A directory is
// answered with what it holds.
func (s *Source) Read(ctx context.Context, where string, from int) (Passage, error) {
	name, line, _ := strings.Cut(named(where), ":")
	if n, err := strconv.Atoi(line); err == nil && from == 0 {
		from = n - before
	}
	h, err := s.source(ctx)
	if err != nil {
		return Passage{}, err
	}
	if h.files[name] == nil {
		listed, ok := h.list(name)
		if !ok {
			return Passage{}, none(name)
		}
		return Passage{Text: listed}, nil
	}
	body, err := h.read(name)
	if err != nil {
		return Passage{}, err
	}
	all := lines(body)
	from = max(from, 1)
	if from > len(all) {
		return Passage{}, fmt.Errorf("%s has %d lines", name, len(all))
	}
	var shown []string
	var numbered strings.Builder
	size := 0
	for _, line := range all[from-1:] {
		// A LINE LONGER THAN AN ANSWER is cut to one, so that every read answers something.
		line = textcut.Within(line, maxReadBytes)
		if len(shown) == maxLines || size+len(line) > maxReadBytes {
			break
		}
		fmt.Fprintf(&numbered, "%d\t%s\n", from+len(shown), line)
		shown, size = append(shown, line), size+len(line)+1
	}
	return Passage{File: name, Lines: strings.Join(shown, "\n"), Text: fmt.Sprintf("%s, lines %d to %d of %d:\n%s",
		name, from, from+len(shown)-1, len(all), numbered.String())}, nil
}

// none is why name cannot be answered.
func none(name string) error {
	return fmt.Errorf("the source has no %s: search for what you need", name)
}

// named is a path of the source as the source names it, however an import or a link spells
// it.
func named(p string) string {
	p = strings.TrimPrefix(strings.TrimSpace(p), "github.com/crewlet/crewlet/")
	return strings.Trim(strings.TrimPrefix(p, "./"), "/")
}

// lines is body's lines.
func lines(body []byte) []string { return strings.Split(strings.TrimSuffix(string(body), "\n"), "\n") }

// source is the build's source, fetched where nobody has yet.
func (s *Source) source(ctx context.Context) (*held, error) {
	select {
	case s.turn <- struct{}{}:
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
	defer func() { <-s.turn }()
	if s.held != nil {
		return s.held, nil
	}
	if s.failed != nil && s.now().Sub(s.failedAt) < askAgain {
		return nil, s.failed
	}
	h, err := s.fetch(ctx)
	switch {
	case err == nil:
		s.held = h
	case ctx.Err() != nil:
		// WHOEVER ASKED STOPPED WAITING, which says nothing of the repository.
		return nil, context.Cause(ctx)
	default:
		err = fmt.Errorf("the source at %s could not be fetched, so go on without it: %w", s.ref, err)
		s.failed, s.failedAt = err, s.now()
	}
	return h, err
}

// fetch asks the public repository for the build's archive and keeps what is wanted of it.
func (s *Source) fetch(ctx context.Context) (*held, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, fetchFor,
		fmt.Errorf("it did not arrive within %d minutes", int(fetchFor/time.Minute)))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, http.NoBody)
	if err != nil {
		return nil, err
	}
	res, err := s.client.Do(req)
	if err != nil {
		return nil, whyStopped(ctx, err)
	}
	defer func() { _ = res.Body.Close() }()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, errors.New("the public repository holds no such build")
	default:
		return nil, fmt.Errorf("the public repository answered %s", res.Status)
	}
	h, err := keep(res.Body, s.limit)
	if err != nil {
		return nil, whyStopped(ctx, err)
	}
	return h, nil
}

// whyStopped is ctx's own reason where it ended the work, else err.
func whyStopped(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}

// held is a build's source, packed in a file that has no name any more.
type held struct {
	names []string
	files map[string]*zip.File
}

// keep reads an archive as the repository serves it and keeps what runs, at most limit bytes
// of it unpacked.
func keep(archive io.Reader, limit int64) (*held, error) {
	packed, err := gzip.NewReader(bufio.NewReaderSize(archive, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read its archive: %w", err)
	}
	f, err := os.CreateTemp("", "crewlet-source-")
	if err != nil {
		return nil, err
	}
	// NO NAME FROM HERE ON, so nothing is left behind by a process that is killed.
	if err := os.Remove(f.Name()); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	size, err := pack(f, tar.NewReader(packed), limit)
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	r, err := zip.NewReader(f, size)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("read back what was kept: %w", err), f.Close())
	}
	h := &held{files: make(map[string]*zip.File, len(r.File))}
	for _, file := range r.File {
		h.files[file.Name] = file
	}
	h.names = slices.Sorted(maps.Keys(h.files))
	if len(h.names) == 0 {
		return nil, errors.Join(errors.New("its archive holds no source"), f.Close())
	}
	return h, nil
}

// pack writes what runs of archive to f, and answers how many bytes f then holds.
func pack(f *os.File, archive *tar.Reader, limit int64) (int64, error) {
	z := zip.NewWriter(f)
	// THE FASTEST LEVEL: it is packed once and read many times, for a third of its size.
	z.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(w, flate.BestSpeed)
	})
	for left := limit; ; {
		entry, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, fmt.Errorf("read its archive: %w", err)
		}
		// THE ARCHIVE'S ONE DIRECTORY names the build again.
		_, name, _ := strings.Cut(entry.Name, "/")
		if entry.Typeflag != tar.TypeReg || !runs(name) {
			continue
		}
		if left -= entry.Size; left < 0 {
			return 0, fmt.Errorf("its archive holds more than %d MB of source", limit>>20)
		}
		w, err := z.Create(name)
		if err != nil {
			return 0, err
		}
		if _, err := io.Copy(w, archive); err != nil {
			return 0, fmt.Errorf("read %s of its archive: %w", name, err)
		}
	}
	if err := z.Close(); err != nil {
		return 0, err
	}
	return f.Seek(0, io.SeekCurrent)
}

// runEndings end the files that run: the Go source, the schema's migrations, and the
// harnesses' profiles and the scripts the binary carries into the boxes its agents work in.
var runEndings = []string{".go", ".sql", ".yaml", ".js", ".mjs", ".py", ".sh"}

// runs reports whether the engine runs what the file name names holds, or is built on what
// it lists.
func runs(name string) bool {
	if name == "go.mod" {
		return true
	}
	return (strings.HasPrefix(name, "internal/") || strings.HasPrefix(name, "cmd/")) &&
		slices.Contains(runEndings, path.Ext(name)) &&
		!strings.HasSuffix(name, "_test.go") && !strings.Contains(name, "/testdata/")
}

// read is the file name names, whole.
func (h *held) read(name string) ([]byte, error) {
	r, err := h.files[name].Open()
	if err != nil {
		return nil, fmt.Errorf("read %s back: %w", name, err)
	}
	defer func() { _ = r.Close() }()
	body, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read %s back: %w", name, err)
	}
	return body, nil
}

// list is what the directory dir holds, "" the top of the source, and false where there is
// none by that name.
func (h *held) list(dir string) (string, bool) {
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	var in []string
	for _, name := range h.names {
		rest, ok := strings.CutPrefix(name, prefix)
		if !ok {
			continue
		}
		if sub, _, deeper := strings.Cut(rest, "/"); deeper {
			rest = sub + "/"
		}
		if len(in) == 0 || in[len(in)-1] != rest {
			in = append(in, rest)
		}
	}
	if len(in) == 0 {
		return "", false
	}
	said := strings.Join(in[:min(len(in), maxListed)], "\n")
	if len(in) > maxListed {
		said += fmt.Sprintf("\nand %d more: search for what you need.", len(in)-maxListed)
	}
	return fmt.Sprintf("%s holds:\n%s", cmp.Or(dir, "The source"), said), true
}
