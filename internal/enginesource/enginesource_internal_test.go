package enginesource

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
)

// ref is the build whose source these cases ask for.
const ref = "4fa80e3baf3d5c6d7e8f9a0b1c2d3e4f5a6b7c8d"

// tree is a source as the repository archives it, what does not run beside what does.
var tree = map[string]string{
	"go.mod":                              "module github.com/crewlet/crewlet\n",
	"README.md":                           "upload_failed is explained here\n",
	"docs/guides/backups.md":              "upload_failed is explained here\n",
	"dashboard/src/app.ts":                "const upload_failed = 1;\n",
	"scripts/gate.sh":                     "echo upload_failed\n",
	"cmd/crewlet/main.go":                 "package main\n\nfunc main() {}\n",
	"internal/backup/upload.go":           "package backup\n\nfunc upload() {\n\tslog.Error(\"upload_failed\")\n}\n",
	"internal/backup/upload_test.go":      "package backup\n\n// upload_failed is said once.\n",
	"internal/backup/testdata/said.yaml":  "upload_failed\n",
	"internal/backups/other.go":           "package backups\n\n// upload_failed is another package's.\n",
	"internal/store/schema/node/0001.sql": "CREATE TABLE upload_failed (id TEXT);\n",
	"internal/sandbox/executor/run.mjs":   "report(\"upload_failed\");\n",
}

// archived is files as the repository serves them: packed under one directory that names the
// build, behind the header git writes.
func archived(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	w := tar.NewWriter(z)
	write := func(h *tar.Header, body string) {
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatal(err)
		}
	}
	write(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": ref}}, "")
	write(&tar.Header{Typeflag: tar.TypeDir, Name: "crewlet-" + ref + "/", Mode: 0o755}, "")
	for _, name := range slices.Sorted(maps.Keys(files)) {
		write(&tar.Header{Typeflag: tar.TypeReg, Name: "crewlet-" + ref + "/" + name, Mode: 0o644,
			Size: int64(len(files[name]))}, files[name])
	}
	if err := errors.Join(w.Close(), z.Close()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// repository is the public repository: answer to every request, and what it was asked.
type repository struct {
	mu    sync.Mutex
	asked []string
	// answer is what it says next.
	answer http.HandlerFunc
}

func (r *repository) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	r.asked = append(r.asked, fmt.Sprintf("%s %s %q %q", req.Method, req.URL, body, slices.Sorted(maps.Keys(req.Header))))
	answer := r.answer
	r.mu.Unlock()
	answer(w, req)
}

// said is what it was asked so far.
func (r *repository) said() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.asked)
}

func serving(body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }
}

// over is the source of ref at a repository holding files, on a clock of the case's own.
func over(t *testing.T, files map[string]string) (*Source, *repository, *time.Time) {
	t.Helper()
	repo := &repository{answer: serving(archived(t, files))}
	now := time.Date(2030, 1, 9, 12, 0, 0, 0, time.UTC)
	return at(ref, "https://source.example/", httpxtest.InProcess(t, repo), func() time.Time { return now }), repo, &now
}

// THE REPOSITORY IS ASKED FOR THE BUILD, ONCE, AND TOLD NOTHING ELSE, whatever is searched for
// and read here, and however many ask at once: what somebody looks for can quote anybody.
// Mutations: ask for a file at a time; let two fetch it.
func TestOnlyTheBuildIsEverAskedOfTheRepository(t *testing.T) {
	t.Parallel()
	s, repo, _ := over(t, tree)
	var asking sync.WaitGroup
	for i := range 4 {
		asking.Go(func() {
			if _, err := s.Search(t.Context(), fmt.Sprintf("a stranger's words %d", i), ""); err != nil {
				t.Errorf("search: %v", err)
			}
			if _, err := s.Read(t.Context(), "internal/secrets of the company", 0); err == nil {
				t.Error("a file nobody has was read")
			}
		})
	}
	asking.Wait()
	if want := []string{`GET https://source.example/` + ref + `.tar.gz "" []`}; !slices.Equal(repo.said(), want) {
		t.Errorf("the repository was asked\n%q\nwant\n%q", repo.said(), want)
	}
}

// A SEARCH ANSWERS EACH LINE THAT HOLDS THE TEXT OF WHAT RUNS, by its file and number: no
// test, fixture, page or dashboard file, and in a directory only what is under it. Mutations:
// keep a test or a fixture; take a directory whose name begins the same for the one asked.
func TestASearchAnswersEachLineOfWhatRuns(t *testing.T) {
	t.Parallel()
	s, _, _ := over(t, tree)
	for in, want := range map[string][]string{
		"": {"internal/backup/upload.go:4\tslog.Error(\"upload_failed\")",
			"internal/backups/other.go:3\t// upload_failed is another package's.",
			"internal/sandbox/executor/run.mjs:1\treport(\"upload_failed\");",
			"internal/store/schema/node/0001.sql:1\tCREATE TABLE upload_failed (id TEXT);"},
		"internal/backup":           {"internal/backup/upload.go:4\tslog.Error(\"upload_failed\")"},
		" ./internal/backup/ ":      {"internal/backup/upload.go:4\tslog.Error(\"upload_failed\")"},
		"internal/backup/upload.go": {"internal/backup/upload.go:4\tslog.Error(\"upload_failed\")"},
	} {
		got, err := s.Search(t.Context(), "upload_failed", in)
		if err != nil || got != strings.Join(want, "\n") {
			t.Errorf("in %q: %v\n%s\nwant\n%s", in, err, got, strings.Join(want, "\n"))
		}
	}
	if got, err := s.Search(t.Context(), "nothing_says_this", ""); err != nil || !strings.Contains(got, "No line") {
		t.Errorf("a text nowhere is answered %q, %v", got, err)
	}
	for text, in := range map[string]string{"upload_failed": "internal/back", " ": "", "two\nlines": "",
		strings.Repeat("x", maxSought+1): ""} {
		if got, err := s.Search(t.Context(), text, in); err == nil {
			t.Errorf("%.20q in %q is answered %q, want it refused", text, in, got)
		}
	}
}

// A SEARCH WITH MORE LINES THAN IT ANSWERS SAYS SO, with how many there are and where most of
// them stand. Mutation: answer the first as though they were all.
func TestASearchThatFindsTooManyLinesSaysWhere(t *testing.T) {
	t.Parallel()
	s, _, _ := over(t, map[string]string{
		"internal/few/a.go":  strings.Repeat("retry()\n", 3),
		"internal/many/b.go": strings.Repeat("retry() "+strings.Repeat("é", maxHitBytes)+"\n", maxHits),
	})
	got, err := s.Search(t.Context(), "retry()", "")
	if err != nil {
		t.Fatal(err)
	}
	said, lines, _ := strings.Cut(got, "\n")
	if !strings.HasPrefix(said, "43 lines hold it, most of them in internal/many (40), internal/few (3).") {
		t.Errorf("it says %q, want how many lines there are and where", said)
	}
	hits := strings.Split(lines, "\n")
	if len(hits) != maxHits {
		t.Errorf("%d lines answered, want the first %d", len(hits), maxHits)
	}
	for _, hit := range hits {
		if _, line, _ := strings.Cut(hit, "\t"); len(line) > maxHitBytes {
			t.Fatalf("a line of %d bytes is answered, want at most %d", len(line), maxHitBytes)
		}
	}
}

// A READ ANSWERS A PART OF A FILE UNDER ITS OWN LINE NUMBERS: from the line it is told, or
// around the one a search gave, and never past what one answer holds. The lines alone come
// beside it, since a line's number measures nothing. Mutations: begin at the line itself;
// answer the whole file; leave out a line longer than an answer; number the lines alone.
func TestAReadAnswersTheLinesAroundTheOneItNames(t *testing.T) {
	t.Parallel()
	var long, wide strings.Builder
	for n := 1; n <= 600; n++ {
		fmt.Fprintf(&long, "line %d\n", n)
		fmt.Fprintf(&wide, "line %d %s\n", n, strings.Repeat("w", 1000))
	}
	s, _, _ := over(t, map[string]string{"internal/a/long.go": long.String(), "internal/a/wide.go": wide.String(),
		"internal/a/one.go": strings.Repeat("o", 2*maxReadBytes)})
	for name, c := range map[string]struct {
		where            string
		from             int
		file, said       string
		firstAt, answers int
	}{
		"from its start":       {"internal/a/long.go", 0, "internal/a/long.go", "lines 1 to 250 of 600", 1, 250},
		"around a line":        {"internal/a/long.go:300", 0, "internal/a/long.go", "lines 260 to 509 of 600", 260, 250},
		"around an early line": {"internal/a/long.go:3", 0, "internal/a/long.go", "lines 1 to 250 of 600", 1, 250},
		"from a line":          {"internal/a/long.go:3", 590, "internal/a/long.go", "lines 590 to 600 of 600", 590, 11},
		"as an import says it": {"github.com/crewlet/crewlet/internal/a/long.go", 600, "internal/a/long.go", "lines 600 to 600 of 600", 600, 1},
		"of wide lines":        {"internal/a/wide.go", 1, "internal/a/wide.go", "lines 1 to 16 of 600", 1, 16},
	} {
		got, err := s.Read(t.Context(), c.where, c.from)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		head, numbered, _ := strings.Cut(got.Text, "\n")
		alone := strings.Split(got.Lines, "\n")
		if got.File != c.file || !strings.Contains(head, c.file) || !strings.Contains(head, c.said) || len(alone) != c.answers ||
			strings.Count(numbered, "\n") != c.answers {
			t.Errorf("%s: answers %s, %q with %d lines, want %s, %q with %d", name, got.File, head, len(alone), c.file, c.said, c.answers)
		}
		first := fmt.Sprintf("line %d", c.firstAt)
		if !strings.HasPrefix(numbered, fmt.Sprintf("%d\t%s", c.firstAt, first)) || !strings.HasPrefix(alone[0], first) {
			t.Errorf("%s: begins %.40q and %.40q, want line %d under its number, and alone", name, numbered, alone[0], c.firstAt)
		}
	}
	if got, err := s.Read(t.Context(), "internal/a/one.go", 0); err != nil || len(got.Lines) != maxReadBytes {
		t.Errorf("one line past the bound is answered with %d bytes, %v, want it cut to %d", len(got.Lines), err, maxReadBytes)
	}
	if got, err := s.Read(t.Context(), "internal/a/long.go", 601); err == nil || !strings.Contains(err.Error(), "600 lines") {
		t.Errorf("past the end: %+v, %v, want how many lines there are", got, err)
	}
}

// A DIRECTORY IS ANSWERED WITH WHAT IT HOLDS, and is no file that was read. Mutation: answer
// what lies deeper by its whole path.
func TestADirectoryAnswersWhatItHolds(t *testing.T) {
	t.Parallel()
	s, _, _ := over(t, tree)
	for where, want := range map[string]string{
		"":                  "The source holds:\ncmd/\ngo.mod\ninternal/",
		"internal":          "internal holds:\nbackup/\nbackups/\nsandbox/\nstore/",
		"internal/backup/":  "internal/backup holds:\nupload.go",
		"internal/sandbox/": "internal/sandbox holds:\nexecutor/",
	} {
		if got, err := s.Read(t.Context(), where, 0); err != nil || got != (Passage{Text: want}) {
			t.Errorf("%q: %+v, %v, want %q and no file", where, got, err, want)
		}
	}
	if got, err := s.Read(t.Context(), "internal/none", 0); err == nil {
		t.Errorf("a directory nobody has is answered %+v", got)
	}
}

// A FETCH THAT FAILED ANSWERS FOR A WHILE without the repository being asked again, saying
// what was wrong, and then it is tried again. Mutations: ask at every call; never ask again.
func TestAFetchThatFailedIsTriedAgainAfterAWhile(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answer http.HandlerFunc
		why    string
	}{
		"no such build":          {http.NotFound, "holds no such build"},
		"the repository is down": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }, "502"},
		"no archive":             {serving([]byte("<html>")), "archive"},
		"an archive cut short":   {serving(archived(t, tree)[:200]), "archive"},
		"an archive of nothing":  {serving(archived(t, map[string]string{"README.md": "hello"})), "holds no source"},
	} {
		s, repo, now := over(t, tree)
		whole := repo.answer
		repo.answer = c.answer
		for range 3 {
			_, err := s.Search(t.Context(), "upload_failed", "")
			if err == nil || !strings.Contains(err.Error(), c.why) || !strings.Contains(err.Error(), ref) {
				t.Errorf("%s: %v, want it to say so of %s", name, err, ref)
			}
		}
		if n := len(repo.said()); n != 1 {
			t.Errorf("%s: the repository was asked %d times at once, want once", name, n)
		}
		repo.answer = whole
		*now = now.Add(askAgain)
		if _, err := s.Search(t.Context(), "upload_failed", ""); err != nil || len(repo.said()) != 2 {
			t.Errorf("%s: a while later: %v after asking %d times, want it fetched", name, err, len(repo.said()))
		}
	}
}

// AN ARCHIVE THAT DOES NOT ARRIVE IS GIVEN UP ON in its few minutes; and whoever stops
// waiting for one leaves nobody after them without the source. Mutations: wait for good; keep
// a caller's own end as the repository's failure.
func TestASourceThatDoesNotArriveIsGivenUpOn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, repo, now := over(t, tree)
		whole := repo.answer
		repo.answer = func(w http.ResponseWriter, req *http.Request) {
			_, _ = w.Write(archived(t, tree)[:100])
			w.(http.Flusher).Flush()
			<-req.Context().Done()
		}
		began := time.Now()
		left, leave := context.WithTimeoutCause(t.Context(), time.Minute, errors.New("the look ended"))
		defer leave()
		if _, err := s.Search(left, "upload_failed", ""); err == nil || !strings.Contains(err.Error(), "the look ended") {
			t.Errorf("whoever stopped waiting is told %v, want why it stopped", err)
		}
		if _, err := s.Search(t.Context(), "upload_failed", ""); err == nil || !strings.Contains(err.Error(), "within 3 minutes") {
			t.Errorf("after its minutes: %v, want it given up on", err)
		}
		if took := time.Since(began); took != time.Minute+fetchFor || len(repo.said()) != 2 {
			t.Errorf("it took %v and %d requests, want a minute, then the fetch's own %v", took, len(repo.said()), fetchFor)
		}
		repo.answer = whole
		*now = now.Add(askAgain)
		if _, err := s.Search(t.Context(), "upload_failed", ""); err != nil {
			t.Errorf("once it arrives: %v", err)
		}
	})
}

// AN ARCHIVE LARGER THAN ITS BOUND IS NOT KEPT, by what it holds unpacked, and what does not
// run counts for nothing. Mutation: count nothing, and a disk fills.
func TestAnArchiveIsHeldToItsBound(t *testing.T) {
	t.Parallel()
	files := map[string]string{"internal/a/a.go": strings.Repeat("a", 600), "internal/a/b.go": strings.Repeat("b", 600),
		"docs/a.md": strings.Repeat("d", 5000)}
	s, _, _ := over(t, files)
	s.limit = 1199
	if _, err := s.Search(t.Context(), "aaa", ""); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("past the bound: %v, want it refused", err)
	}
	s, _, _ = over(t, files)
	s.limit = 1200
	if _, err := s.Search(t.Context(), "aaa", ""); err != nil {
		t.Errorf("at the bound: %v", err)
	}
}

// WHAT IS KEPT HAS NO NAME ON THE DISK, so nothing is left there by a process that is killed.
// Mutation: remove it when the process ends.
func TestWhatIsKeptLeavesNoFileBehind(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	s, _, _ := over(t, tree)
	if _, err := s.Search(t.Context(), "upload_failed", ""); err != nil {
		t.Fatal(err)
	}
	left, err := os.ReadDir(dir)
	if err != nil || len(left) != 0 {
		t.Errorf("%d files stand in the temporary directory, %v, want none while the source is held", len(left), err)
	}
	if got, err := s.Read(t.Context(), "cmd/crewlet/main.go", 0); err != nil || !strings.Contains(got.Text, "func main") {
		t.Errorf("read after it: %+v, %v", got, err)
	}
}
