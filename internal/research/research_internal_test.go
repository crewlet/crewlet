package research

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/logging"
)

// reading is a reader of answer's pages, at a clock the test moves, and the
// addresses fetched.
func reading(t *testing.T, answer http.HandlerFunc) (*Reader, *time.Time, *[]string) {
	t.Helper()
	fetched := []string{}
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	client := &http.Client{Transport: trip(func(r *http.Request) (*http.Response, error) {
		fetched = append(fetched, r.URL.Path)
		w := httptest.NewRecorder()
		answer(w, r)
		res := w.Result()
		res.Request = r
		return res, nil
	})}
	return New(client, func() time.Time { return now }), &now, &fetched
}

type trip func(*http.Request) (*http.Response, error)

func (f trip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func read(t *testing.T, r *Reader, page string) Page {
	t.Helper()
	p, err := r.Read(t.Context(), "https://example.com/"+page, 0)
	if err != nil {
		t.Fatalf("%s: %v", page, err)
	}
	return p
}

// THE CACHE IS BOUNDED BY WHAT IT HOLDS, NOT BY HOW MANY: the oldest pages go once
// the text passes the bound, a page read again is counted once, and one past its
// life is dropped at the next read of any.
//
// Mutation: bound the pages' number, count a page twice, or keep an expired one
// until a newer page pushes it out.
func TestTheCacheIsBoundedByItsBytes(t *testing.T) {
	t.Parallel()
	large := strings.Repeat("x", MaxBodyBytes)
	var r *Reader
	again := false
	r, now, fetched := reading(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		if req.URL.Path == "/twice" {
			if again = !again; again {
				// A second reader, while the first's fetch is out.
				if _, err := r.Read(req.Context(), "https://example.com/twice", 0); err != nil {
					t.Errorf("the second reader: %v", err)
				}
			}
			_, _ = w.Write([]byte("twice"))
			return
		}
		if req.URL.Path == "/small" {
			_, _ = w.Write([]byte("small"))
			return
		}
		_, _ = w.Write([]byte(large))
	})
	for i := range 40 {
		read(t, r, strconv.Itoa(i))
		if r.held > MaxCachedBytes || len(r.cache) != len(r.order) {
			t.Fatalf("after %d pages it holds %d bytes, %d pages in %d places", i+1, r.held, len(r.cache), len(r.order))
		}
	}
	if len(r.cache) != MaxCachedBytes/MaxBodyBytes-1 {
		t.Errorf("it holds %d pages of 2 MiB, want the 15 its bound has room for", len(r.cache))
	}
	before := len(*fetched)
	read(t, r, "39")
	read(t, r, "0")
	if got := (*fetched)[before:]; len(got) != 1 || got[0] != "/0" {
		t.Errorf("fetched %v, want the page that was dropped alone", got)
	}
	*now = now.Add(CacheTTL)
	read(t, r, "small")
	if len(r.cache) != 1 || r.held > 1<<10 {
		t.Errorf("past their life it still holds %d pages, %d bytes", len(r.cache), r.held)
	}
	*now = now.Add(CacheTTL)
	read(t, r, "small")
	if len(r.order) != 1 || r.held > 1<<10 {
		t.Errorf("a page read again is held %d times, %d bytes", len(r.order), r.held)
	}
	*now = now.Add(CacheTTL)
	read(t, r, "twice")
	if len(r.order) != 1 || r.held > 1<<10 {
		t.Errorf("a page two readers fetched at once is held %d times, %d bytes", len(r.order), r.held)
	}
}

// A PAGE IS READ IN THE ENCODING IT NAMES, by its header or its own markup, and as
// UTF-8 where it names none and is that: also past the first KiB a guess goes by.
// What a <meta> says is a page's own word, and only a quote in any other text.
//
// Mutation: drop the bytes that are not UTF-8, take the guess for a page that
// names none, look for a name in the first KiB alone, or look for one in a text.
func TestAPageIsReadInItsEncoding(t *testing.T) {
	t.Parallel()
	const privet = "<p>\xcf\xf0\xe8\xe2\xe5\xf2</p>" // in windows-1251
	plain, long := strings.Repeat("a", 2000)+" café", "<style>"+strings.Repeat("a", 2000)+"</style>"
	quote := "<meta charset=utf-8> and <meta charset=koi8-r>: "
	pages := map[string]struct{ as, body, want string }{
		"header":   {"text/html; charset=iso-8859-1", "<p>caf\xe9</p>", "café"},
		"markup":   {"text/html", "<meta charset=windows-1251>" + privet, "Привет"},
		"behind":   {"text/html", long + "<meta charset=windows-1251><meta charset=koi8-r>" + privet, "Привет"},
		"xhtml":    {"application/xhtml+xml", long + "<meta charset='windows-1251' />" + privet, "Привет"},
		"typed":    {"text/html", long + "<meta name=a content=b><meta http-equiv=Content-Type content='text/html charset=windows-1251'>" + privet, "Привет"},
		"untyped":  {"text/html", long + "<meta name=description content='text/html; charset=koi8-r'><p>caf\xe9", "café"},
		"twice":    {"text/html", long + "<meta charset=koi8-r charset=windows-1251>" + privet, "Привет"},
		"script":   {"text/html", long + "<script>'<meta charset=koi8-r>'</script><meta charset=windows-1251>" + privet, "Привет"},
		"unread":   {"text/html", long + "<meta charset=hz-gb-2312><p>caf\xe9", "café"},
		"broad":    {"text/html", long + "<meta charset=utf-16><p>caf\xc3\xa9 \xff</p>", "café \uFFFD"},
		"mistaken": {"text/html", "<meta charset=iso-2022-jp><p>日本</p>", "日本"},
		"ascii":    {"text/html", "<meta charset=iso-2022-jp><p>\x1b$BF|K\\\x1b(B</p>", "日本"},
		"unsaid":   {"text/html", "<p>caf\xe9</p>", "café"},
		"utf8":     {"text/html", "<p>" + plain + "</p>", plain},
		"text":     {"text/plain; charset=shift_jis", "\x93\xfa\x96\x7b", "日本"},
		"quotes":   {"text/plain", quote + "café", quote + "café"},
		"quoting":  {"text/plain", quote + "caf\xe9", quote + "café"},
		"css":      {"text/css", plain[:2000] + quote + "caf\xe9", plain[:2000] + quote + "café"},
		"letters":  {"text/markdown", "café " + plain + "\xff", "café " + plain + "\uFFFD"},
		"utf16":    {"text/plain", "\xff\xfeh\x00i\x00", "hi"},
		"broken":   {"text/plain; charset=utf-8", "a\xffb", "a\uFFFDb"},
	}
	r, _, _ := reading(t, func(w http.ResponseWriter, req *http.Request) {
		page := pages[strings.TrimPrefix(req.URL.Path, "/")]
		w.Header().Set("Content-Type", page.as)
		_, _ = w.Write([]byte(page.body))
	})
	for name, page := range pages {
		if got := strings.TrimSpace(read(t, r, name).Text); got != page.want {
			t.Errorf("%s was read as %q, want %q", name, got, page.want)
		}
	}
}

// WHAT KEEPS EVERY ADDRESS FROM BEING JUDGED IS THE MACHINE'S FAULT, so the log says
// it, without the address asked for: its query may hold a secret. The reader, a
// model, is told the page was not reached, and a page that is only down is no
// line at all.
//
// Mutation: log no cause, the client's whole error, or each failure.
func TestTheLogSaysWhatKeptAnAddressFromBeingJudged(t *testing.T) {
	var logs bytes.Buffer
	logging.Configure(slog.LevelInfo, logging.FormatText, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	unlisted := fmt.Errorf("%w: 8.8.8.8, until its own can be listed: %w", httpx.ErrUnjudged, errors.New("no netlink"))
	for why, want := range map[error]string{
		unlisted: `host=example.com reason="` + unlisted.Error() + `"`, io.ErrUnexpectedEOF: "",
	} {
		logs.Reset()
		r := New(&http.Client{Transport: trip(func(*http.Request) (*http.Response, error) { return nil, why })}, time.Now)
		_, err := r.Read(t.Context(), "https://example.com/x?key=held", 0)
		if err == nil || !strings.HasSuffix(err.Error(), "could not be reached") {
			t.Errorf("%v: a reader is told %v", why, err)
		}
		if got := logs.String(); !strings.Contains(got, want) || strings.Contains(got, "held") || (want == "") != (got == "") {
			t.Errorf("%v: logged %q, want %q", why, got, want)
		}
	}
}
