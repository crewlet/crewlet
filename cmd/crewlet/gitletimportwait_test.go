package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
)

// waitsKept is an import's sleep that passes at once and keeps what it was
// asked for, so a case reads the waits and spends none.
type waitsKept struct{ asked []time.Duration }

func (w *waitsKept) sleep(_ context.Context, d time.Duration) bool {
	w.asked = append(w.asked, d)
	return true
}

// importThrough runs `crewlet gitlet import source web -local` against h's node
// as front serves it, its waits kept rather than spent.
func (h gitletHost) importThrough(t *testing.T, front http.Handler, source string) (string, []time.Duration, error) {
	t.Helper()
	server := httptest.NewServer(front)
	defer server.Close()
	var out, errOut bytes.Buffer
	call, err := readImport(tokenEnviron(h.token), []string{source, "web", "-api", server.URL, "-local", "-git",
		hermeticGit(t)}, &errOut)
	if err != nil {
		t.Fatalf("read the import's command line: %v\n%s", err, errOut.String())
	}
	imp, err := call.importer(t.Context(), &out, &errOut)
	if err != nil {
		t.Fatalf("prepare the import: %v", err)
	}
	var waits waitsKept
	imp.sleep = waits.sleep
	err = imp.run(t.Context(), false)
	return errOut.String(), waits.asked, err
}

// AN IMPORT WAITS OUT A NODE THAT REFUSES IT FOR NOW, at each request it makes
// of the node: the push check, the reading of the refs and a step's push are
// each answered 503 twice, with a wait of their own, and then taken. Every wait
// is the node's own, said in one line, and the step lands once. A push cut off
// with no answer is no refusal: that import ends there and waits for nothing.
//
// Mutation: end the import at a step's first 503, wait a time of the import's
// own, or ask again after any failure.
func TestAnImportWaitsOutANodeThatRefusesItForNow(t *testing.T) {
	t.Parallel()
	h := importNode(t)
	var hist sourceHistory
	hist.commit("refs/heads/main", 0, map[string]string{"README.md": "# web\n"})
	git, source, bare := hist.load(t)
	node, err := url.Parse(h.base)
	if err != nil {
		t.Fatal(err)
	}
	behind := &httputil.ReverseProxy{Transport: httpxtest.Pool(t).Transport,
		Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(node) }}

	cut := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git-receive-pack") {
			panic(http.ErrAbortHandler)
		}
		behind.ServeHTTP(w, r)
	})
	said, waits, err := h.importThrough(t, cut, source)
	if err == nil || !strings.Contains(err.Error(), "the import stopped at step 1") || len(waits) != 0 {
		t.Fatalf("an import whose push was cut off = %v after waits %v, want it stopped at step 1 with none\n%s",
			err, waits, said)
	}

	var (
		mu      sync.Mutex
		refused = map[int]int{}
	)
	busy := asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seconds := 0
		switch {
		case r.Header.Get("Authorization") == "":
			// The node's 401 comes first, as it does before any refusal.
		case strings.HasSuffix(r.URL.Path, "/git-receive-pack"):
			seconds = 10
		case r.URL.Query().Get("service") == "git-receive-pack":
			seconds = 2
		case r.URL.Query().Get("service") == "git-upload-pack":
			seconds = 3
		}
		mu.Lock()
		refused[seconds]++
		again := refused[seconds] <= 2
		mu.Unlock()
		if seconds > 0 && again {
			auth.GitUnavailable(w, seconds, "not now")
			return
		}
		w.Header().Del(httpjson.EngineHeader) // the node's own answer carries it
		behind.ServeHTTP(w, r)
	}))
	said, waits, err = h.importThrough(t, busy, source)
	if err != nil {
		t.Fatalf("an import the node refused for now: %v\n%s", err, said)
	}
	want := []time.Duration{2 * time.Second, 2 * time.Second, 3 * time.Second, 3 * time.Second,
		10 * time.Second, 10 * time.Second}
	if !slices.Equal(waits, want) {
		t.Errorf("the import waited %v, want the node's own waits %v", waits, want)
	}
	line := "step 1: the node cannot take it right now (503) and asks for 10s: asking again then\n"
	if strings.Count(said, line) != 2 {
		t.Errorf("the import does not say each wait of step 1 as %q:\n%s", line, said)
	}
	if n := h.pushes(t); n != 1 {
		t.Errorf("web records %d pushes, want the one step", n)
	}
	wantSameRefs(t, h, git, bare)
}

// ONLY THE NODE'S OWN 503 WITH A WAIT IS WAITED FOR, and for a bounded time:
// one that names no wait, another status and a proxy's 503 each end the import
// at once with git's words, a node refusing on and on ends it after
// importRefusedFor, saying so, and an interrupt ends the wait. A person tracing
// git's requests keeps their own trace.
//
// Mutation: drop the engine's mark, the status or the bound from what is waited
// for, or trace over the person's own.
func TestAnImportWaitsOnlyForTheNodesOwnRefusal(t *testing.T) {
	t.Parallel()
	refusing := func(status int, retry string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if retry != "" {
				w.Header().Set("Retry-After", retry)
			}
			auth.GitText(w, status, "not now")
		})
	}
	theirs := filepath.Join(t.TempDir(), "theirs")
	for _, tc := range []struct {
		name        string
		node        http.Handler
		environ     []string
		interrupted bool
		waits       []time.Duration
		says        string
	}{
		{name: "no wait named", node: asEngine(refusing(http.StatusServiceUnavailable, ""))},
		{name: "another status", node: asEngine(refusing(http.StatusInternalServerError, "2"))},
		{name: "a proxy's", node: refusing(http.StatusServiceUnavailable, "2")},
		{name: "a wait past the bound", node: asEngine(refusing(http.StatusServiceUnavailable, "301"))},
		{name: "on and on", node: asEngine(refusing(http.StatusServiceUnavailable, "30")),
			waits: slices.Repeat([]time.Duration{30 * time.Second}, 10), says: "after 5m of waiting"},
		{name: "interrupted", node: asEngine(refusing(http.StatusServiceUnavailable, "30")), interrupted: true,
			waits: []time.Duration{30 * time.Second}, says: "interrupted while waiting"},
		{name: "a trace of the person's own", node: asEngine(refusing(http.StatusServiceUnavailable, "2")),
			environ: []string{"GIT_TRACE_CURL=" + theirs}},
		{name: "a trace the person turned off", node: asEngine(refusing(http.StatusServiceUnavailable, "200")),
			environ: []string{"GIT_TRACE_CURL=0"}, waits: []time.Duration{200 * time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(tc.node)
			defer server.Close()
			var (
				waits  waitsKept
				errOut bytes.Buffer
			)
			imp := &importer{g: operatorGit{path: hermeticGit(t), base: server.URL,
				environ: append(os.Environ(), tc.environ...)}, name: "web", work: t.TempDir(), stderr: &errOut,
				refusedFor: importRefusedFor, sleep: func(ctx context.Context, d time.Duration) bool {
					return waits.sleep(ctx, d) && !tc.interrupted
				}}
			_, err := imp.targetRefs(t.Context())
			if err == nil || !strings.Contains(err.Error(), "git ls-remote") || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("the refusal reads %v, want git's words and %q", err, tc.says)
			}
			if !slices.Equal(waits.asked, tc.waits) {
				t.Errorf("the import waited %v, want %v", waits.asked, tc.waits)
			}
			if left, _ := os.ReadDir(imp.work); len(left) != 0 {
				t.Errorf("the import left %v in its directory", left)
			}
		})
	}
	t.Cleanup(func() {
		if kept, err := os.ReadFile(theirs); err != nil || !bytes.Contains(kept, []byte("Retry-After: 2")) {
			t.Errorf("the person's own trace holds %q (%v), want git's requests", kept, err)
		}
	})
}

// THE LAST ANSWER DECIDES, in either spelling a server's headers come in: a 503
// before the answer that failed the command, or a wait on a 401, is no refusal
// for now, and HTTP/2 spells every header in lower case.
//
// Mutation: read a header of any answer, or match a header's name as written.
func TestTheLastAnswerOfATraceNamesTheWait(t *testing.T) {
	t.Parallel()
	answer := func(status string, headers ...string) string {
		var b strings.Builder
		for _, l := range append([]string{status}, headers...) {
			b.WriteString("22:51:40.123456 http.c:915              <= Recv header: " + l + "\n")
		}
		return "22:51:40.123456 http.c:915              => Send header: GET /git/web.git HTTP/1.1\n" + b.String()
	}
	mark := httpjson.EngineHeader + ": " + httpjson.EngineHeaderValue
	unauthorized := answer("HTTP/1.1 401 Unauthorized", mark, "Retry-After: 9")
	refused := answer("HTTP/1.1 503 Service Unavailable", mark, "Retry-After: 2")
	for name, tc := range map[string]struct {
		trace string
		want  int
	}{
		"nothing traced":   {"", 0},
		"after the 401":    {unauthorized + refused, 2},
		"before another":   {refused + answer("HTTP/1.1 200 OK", mark), 0},
		"a wait on a 401":  {unauthorized, 0},
		"over HTTP/2":      {answer("HTTP/2 503 ", strings.ToLower(mark), "retry-after: 4"), 4},
		"no whole seconds": {answer("HTTP/1.1 503 Service Unavailable", mark, "Retry-After: soon"), 0},
	} {
		if got := nodeAskedWait(tc.trace); got != time.Duration(tc.want)*time.Second {
			t.Errorf("%s: a trace asks for %s, want %d s", name, got, tc.want)
		}
	}
}
