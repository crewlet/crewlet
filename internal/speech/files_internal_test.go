package speech

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func sum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// upstream publishes one file for a case, counting who asks.
type upstream struct {
	srv   *httptest.Server
	asked atomic.Int32
	body  atomic.Value
	gate  chan struct{}
}

func publish(t *testing.T, body string) *upstream {
	t.Helper()
	u := &upstream{}
	u.body.Store(body)
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		u.asked.Add(1)
		if u.gate != nil {
			<-u.gate
		}
		_, _ = io.WriteString(w, u.body.Load().(string))
	}))
	t.Cleanup(u.srv.Close)
	return u
}

// node is a node's files over pins whose voice detector is words, published at u.
func node(t *testing.T, u *upstream, words string) (*Files, File) {
	t.Helper()
	file := File{Name: "detector.gz", URL: u.srv.URL, SHA256: sum(words), Size: int64(len(words))}
	module := File{Name: "module.wasm", URL: u.srv.URL, SHA256: sum("module"), Size: 6}
	f := New(Config{DataDir: t.TempDir(), Pins: Pins{Module: module, RelaxedModule: module, VoiceDetector: file,
		Packs: []Pack{}}})
	f.client = u.srv.Client()
	t.Cleanup(f.Close)
	return f, file
}

func read(t *testing.T, f *Files, file File) (string, error) {
	t.Helper()
	opened, _, err := f.Open(t.Context(), file.Served())
	if err != nil {
		return "", err
	}
	defer func() { _ = opened.Close() }()
	got, err := io.ReadAll(opened)
	if err != nil {
		t.Fatal(err)
	}
	return string(got), nil
}

// A FILE IS FETCHED ONCE, whoever asks and however often, and a node that starts
// again has it without asking anybody.
func TestAFileIsFetchedOnceAndKept(t *testing.T) {
	t.Parallel()
	u := publish(t, "the detector")
	f, file := node(t, u, "the detector")
	for range 2 {
		if got, err := read(t, f, file); err != nil || got != "the detector" {
			t.Fatalf("read %q, %v", got, err)
		}
	}
	again := New(Config{DataDir: filepath.Dir(f.keep), Pins: f.pins})
	t.Cleanup(again.Close)
	if got, err := read(t, again, file); err != nil || got != "the detector" {
		t.Fatalf("after a restart: read %q, %v", got, err)
	}
	if n := u.asked.Load(); n != 1 {
		t.Errorf("upstream was asked %d times, want once", n)
	}
}

// A FILE THAT DOESN'T MATCH ITS PIN IS REFUSED AND NOTHING OF IT IS KEPT, be it
// another file, one cut short or one with more behind it; the node says that it
// can't dictate, and has the file once upstream is right again.
func TestAFileThatDoesNotMatchItsPinIsRefusedAndNotKept(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"another file": "the defector", "cut short": "the det", "more behind it": "the detector, and more",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u := publish(t, body)
			f, file := node(t, u, "the detector")
			now := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
			f.now = func() time.Time { return now }
			if got, err := read(t, f, file); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("read %q, %v, want ErrUnavailable", got, err)
			}
			if left, _ := os.ReadDir(f.keep); len(left) != 0 {
				t.Errorf("%d files were kept", len(left))
			}
			if got := f.Availability(); got.Available || got.Reason != ReasonFilesUnavailable {
				t.Errorf("availability %+v", got)
			}
			u.body.Store("the detector")
			if _, err := read(t, f, file); err == nil || u.asked.Load() != 1 {
				t.Errorf("asked upstream again at once (%d times, %v)", u.asked.Load(), err)
			}
			now = now.Add(RetryAfter)
			if got, err := read(t, f, file); err != nil || got != "the detector" {
				t.Errorf("after %s: read %q, %v", RetryAfter, got, err)
			}
			if !f.Availability().Available {
				t.Error("still unavailable with the file here")
			}
		})
	}
}

// SOMEBODY WHO GIVES UP DOESN'T END THE DOWNLOAD the next person needs, and
// everybody who asks meanwhile waits on the one.
func TestGivingUpDoesNotEndTheDownload(t *testing.T) {
	t.Parallel()
	u := publish(t, "the detector")
	u.gate = make(chan struct{})
	f, file := node(t, u, "the detector")
	gone, leave := context.WithCancel(t.Context())
	leave()
	if _, _, err := f.Open(gone, file.Served()); !errors.Is(err, context.Canceled) {
		t.Fatalf("somebody who left was answered %v", err)
	}
	close(u.gate)
	if got, err := read(t, f, file); err != nil || got != "the detector" {
		t.Fatalf("read %q, %v", got, err)
	}
	if n := u.asked.Load(); n != 1 {
		t.Errorf("upstream was asked %d times, want once", n)
	}
}

// A PREPARED DIRECTORY IS ONLY READ: what is missing or wrong there is never
// fetched, and the languages are those it holds.
func TestAPreparedDirectoryIsOnlyRead(t *testing.T) {
	t.Parallel()
	u := publish(t, "the German pack")
	dir := t.TempDir()
	german := File{Name: "de.gz", URL: u.srv.URL, SHA256: sum("the German pack")}
	french := File{Name: "fr.gz", URL: u.srv.URL, SHA256: sum("the German pack")}
	czech := File{Name: "cs.gz", URL: u.srv.URL, SHA256: sum("the German pack")}
	common := File{Name: "common", URL: u.srv.URL, SHA256: sum("common")}
	f := New(Config{Dir: dir, DataDir: t.TempDir(), Pins: Pins{Module: common, RelaxedModule: common,
		VoiceDetector: common, Packs: []Pack{
			{File: german, Languages: []string{"de"}}, {File: french, Languages: []string{"fr"}},
			{File: czech, Languages: []string{"cs"}}}}})
	f.client = u.srv.Client()
	t.Cleanup(f.Close)
	for name, body := range map[string]string{"de.gz": "the German pack", "fr.gz": "something else"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var offered []string
	for _, p := range f.Offers().Packs {
		offered = append(offered, p.Languages...)
	}
	if !slices.Equal(offered, []string{"de", "fr"}) {
		t.Errorf("offers %v, want what the directory holds", offered)
	}
	if got, err := read(t, f, german); err != nil || got != "the German pack" {
		t.Errorf("read %q, %v", got, err)
	}
	for _, missing := range []File{french, czech} {
		if _, err := read(t, f, missing); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v, want ErrUnavailable", missing.Name, err)
		}
	}
	if n := u.asked.Load(); n != 0 {
		t.Errorf("upstream was asked %d times", n)
	}
}

// A NAME NO PIN HAS IS NO FILE, a pinned file's plain name and a path among them.
func TestANameNoPinHasIsNoFile(t *testing.T) {
	t.Parallel()
	u := publish(t, "the detector")
	f, file := node(t, u, "the detector")
	for _, name := range []string{"", file.Name, "../" + file.Served(), "0000000000000000-" + file.Name} {
		if _, _, err := f.Open(t.Context(), name); !errors.Is(err, ErrUnknownFile) {
			t.Errorf("%q: %v, want ErrUnknownFile", name, err)
		}
	}
	if n := u.asked.Load(); n != 0 {
		t.Errorf("upstream was asked %d times", n)
	}
}

// EVERY PIN IS WHOLE: one commit's address, a digest and a size, a name of its
// own, and a language in one pack alone.
func TestEveryPinIsWhole(t *testing.T) {
	t.Parallel()
	address := regexp.MustCompile(`^https://(raw\.githubusercontent\.com|huggingface\.co)/.*[/][0-9a-f]{40}/`)
	digest := regexp.MustCompile(`^[0-9a-f]{64}$`)
	files := Pinned.Common()
	languages := map[string]string{}
	for _, p := range Pinned.Packs {
		files = append(files, p.File)
		if len(p.Languages) == 0 {
			t.Errorf("%s recognises nothing", p.Name)
		}
		for _, code := range p.Languages {
			if other, ok := languages[code]; ok {
				t.Errorf("%s is in %s and %s", code, other, p.Name)
			}
			languages[code] = p.Name
		}
	}
	names := map[string]bool{}
	for _, f := range files {
		if !address.MatchString(f.URL) || !strings.HasSuffix(f.URL, "/"+f.Name) || !digest.MatchString(f.SHA256) ||
			f.Size <= 0 || f.Size > 64_000_000 || names[f.Name] {
			t.Errorf("a pin is not whole: %+v", f)
		}
		names[f.Name] = true
	}
	if len(languages) < 70 {
		t.Errorf("%d languages", len(languages))
	}
}
