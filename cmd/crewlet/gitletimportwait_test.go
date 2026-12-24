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
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// waitsKept is an import's sleep that passes at once and keeps what it was
// asked for, so a case reads the waits and spends none.
type waitsKept struct{ asked []time.Duration }

func (w *waitsKept) sleep(_ context.Context, d time.Duration) bool {
	w.asked = append(w.asked, d)
	return true
}

// throughFront is `crewlet gitlet import source web -local` against h's node as
// front serves it, by git, ready to run, printing to out and said (its stderr).
func (h gitletHost) throughFront(t *testing.T, front http.Handler, git, source string,
	out, said *bytes.Buffer) *importer {

	t.Helper()
	server := httptest.NewServer(front)
	t.Cleanup(server.Close)
	call, err := readImport(tokenEnviron(h.token), []string{source, "web", "-api", server.URL, "-local", "-git", git},
		said)
	if err != nil {
		t.Fatalf("read the import's command line: %v\n%s", err, said)
	}
	imp, err := call.importer(t.Context(), out, said)
	if err != nil {
		t.Fatalf("prepare the import: %v", err)
	}
	return imp
}

// behindFront passes a request on to h's node.
func (h gitletHost) behindFront(t *testing.T) *httputil.ReverseProxy {
	t.Helper()
	node, err := url.Parse(h.base)
	if err != nil {
		t.Fatal(err)
	}
	return &httputil.ReverseProxy{Transport: httpxtest.Pool(t).Transport,
		Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(node) }}
}

// isStepsPush reports the request that carries a step's pack.
func isStepsPush(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git-receive-pack")
}

// refuseForNow answers as the node does while it can't: its 503, its mark and
// its wait.
func refuseForNow(w http.ResponseWriter, seconds int) {
	w.Header().Set(httpjson.EngineHeader, httpjson.EngineHeaderValue)
	auth.GitUnavailable(w, seconds, "not now")
}

// clientGits is the git the suite runs and the oldest a client may have, each
// hermetic, running more first.
func clientGits(t *testing.T, more string) map[string]string {
	t.Helper()
	return map[string]string{
		"pinned": hermeticGitWith(t, more),
		"floor":  hermeticGitWith(t, more+"\nexec "+shellword.Quote(gittest.ClientFloor(t))+" \"$@\"\n"),
	}
}

// AN IMPORT WAITS OUT A NODE THAT REFUSES IT FOR NOW, at each request it makes
// of the node: the push check, the reading of the refs and a step's push are
// each answered 503 twice, with a wait of their own, and then taken. Every wait
// is the node's own, said in one line, and the step lands once, with the newest
// git and the oldest a client may have. A push cut off with no answer is no
// refusal: that import ends there and waits for nothing.
//
// Mutation: say the wait on stdout, end the import at a step's first 503, wait a time of the import's
// own, or ask again after any failure.
func TestAnImportWaitsOutANodeThatRefusesItForNow(t *testing.T) {
	t.Parallel()
	h := importNode(t)
	behind, gits := h.behindFront(t), clientGits(t, "")
	var hist sourceHistory
	tip := hist.commit("refs/heads/main", 0, map[string]string{"README.md": "# web\n"})
	_, source, _ := hist.load(t)

	var (
		said  bytes.Buffer
		waits waitsKept
	)
	imp := h.throughFront(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isStepsPush(r) {
			panic(http.ErrAbortHandler)
		}
		behind.ServeHTTP(w, r)
	}), gits["pinned"], source, &said, &said)
	imp.sleep = waits.sleep
	if err := imp.run(t.Context(), false); err == nil ||
		!strings.Contains(err.Error(), "the import stopped at step 1") || len(waits.asked) != 0 {
		t.Fatalf("an import whose push was cut off = %v after waits %v, want it stopped at step 1 with none\n%s",
			err, waits.asked, &said)
	}

	for pushes, name := range []string{"floor", "pinned"} {
		tip = hist.commit("refs/heads/main", tip, map[string]string{name + ".txt": name})
		git, source, bare := hist.load(t)
		var (
			out     bytes.Buffer
			said    bytes.Buffer
			waits   waitsKept
			mu      sync.Mutex
			refused = map[int]int{}
		)
		imp := h.throughFront(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seconds := 0
			switch {
			case r.Header.Get("Authorization") == "":
				// The node's 401 comes first, as it does before any refusal.
			case isStepsPush(r):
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
				refuseForNow(w, seconds)
				return
			}
			behind.ServeHTTP(w, r)
		}), gits[name], source, &out, &said)
		imp.sleep = waits.sleep
		if err := imp.run(t.Context(), false); err != nil {
			t.Fatalf("%s git: an import the node refused for now: %v\n%s%s", name, err, &out, &said)
		}
		want := []time.Duration{2 * time.Second, 2 * time.Second, 3 * time.Second, 3 * time.Second,
			10 * time.Second, 10 * time.Second}
		if !slices.Equal(waits.asked, want) {
			t.Errorf("%s git: the import waited %v, want the node's own waits %v", name, waits.asked, want)
		}
		line := "step 1: the node cannot take it right now (503) and asks for 10s: asking again then\n"
		if strings.Count(said.String(), line) != 2 {
			t.Errorf("%s git: the import does not say each wait of step 1 on stderr as %q:\n%s", name, line, &said)
		}
		if n := h.pushes(t); n != pushes+1 {
			t.Errorf("%s git: web records %d pushes, want %d: one step an import", name, n, pushes+1)
		}
		wantSameRefs(t, h, git, bare)
	}
}

// ASKING AGAIN AFTER A PUSH THAT LANDED LOSES NOTHING. The node takes a step and
// still answers 503, so the import asks again: where nothing else happened the
// step is up to date and the import goes on, and where somebody has pushed to the
// branch since, their commit stays and the import stops, as a second push meets
// any push it does not know of.
//
// Mutation: force a step's refs, and somebody's commit is gone.
func TestAnImportAskingAgainKeepsWhatLandedSince(t *testing.T) {
	t.Parallel()
	h := importNode(t)
	behind := h.behindFront(t)
	// landedUnsaid is a front whose node takes the first push and says 503.
	landedUnsaid := func() http.Handler {
		var once sync.Once
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lost := false
			if isStepsPush(r) {
				once.Do(func() { lost = true })
			}
			if !lost {
				behind.ServeHTTP(w, r)
				return
			}
			behind.ServeHTTP(httptest.NewRecorder(), r)
			refuseForNow(w, 10)
		})
	}
	var hist sourceHistory
	tip := hist.commit("refs/heads/main", 0, map[string]string{"README.md": "# web\n"})
	git, source, bare := hist.load(t)
	var (
		said  bytes.Buffer
		waits waitsKept
	)
	imp := h.throughFront(t, landedUnsaid(), hermeticGit(t), source, &said, &said)
	imp.sleep = waits.sleep
	if err := imp.run(t.Context(), false); err != nil || len(waits.asked) != 1 {
		t.Fatalf("an import whose step landed under a 503 = %v after waits %v, want it done after one\n%s", err,
			waits.asked, &said)
	}
	if n := h.pushes(t); n != 1 {
		t.Errorf("web records %d pushes, want the step once", n)
	}
	wantSameRefs(t, h, git, bare)

	hist.commit("refs/heads/main", tip, map[string]string{"more.txt": "more\n"})
	_, source, _ = hist.load(t)
	said.Reset()
	imp = h.throughFront(t, landedUnsaid(), hermeticGit(t), source, &said, &said)
	waiting, pushed, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	imp.sleep = func(context.Context, time.Duration) bool {
		waiting <- struct{}{}
		<-pushed
		return true
	}
	go func() { ended <- imp.run(t.Context(), false) }()
	select {
	case <-waiting:
	case err := <-ended:
		t.Fatalf("the import ended without asking again: %v\n%s", err, &said)
	}
	theirs := h.push(t, "web", map[string]string{"theirs.txt": "theirs\n"}, "HEAD:refs/heads/main")
	close(pushed)
	if err := <-ended; err == nil || !strings.Contains(err.Error(), "the import stopped at step 1") {
		t.Errorf("an import asking again over somebody's push = %v, want it stopped at step 1\n%s", err, &said)
	}
	if at := h.served(t)["refs/heads/main"]; at != theirs {
		t.Errorf("main is at %s, want %s, which somebody pushed while the import waited", at, theirs)
	}
}

// ONLY THE NODE'S OWN 503 WITH A WAIT IS WAITED FOR, and for a bounded time:
// one that names no wait, another status and a proxy's 503 each end the import
// at once with git's words, and so does a git whose trace says nothing. A node
// refusing on and on ends it after importRefusedFor, saying so, and an interrupt
// ends the wait. A person tracing git's requests keeps their own trace.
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
		git         string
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
		{name: "a git that traces otherwise", node: asEngine(refusing(http.StatusServiceUnavailable, "2")),
			git: "echo 'answer: 503, retry-after 2' >&3; unset GIT_TRACE_CURL"},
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
				waits waitsKept
				said  bytes.Buffer
			)
			imp := &importer{g: operatorGit{path: hermeticGitWith(t, tc.git), base: server.URL,
				environ: append(os.Environ(), tc.environ...)}, name: "web", work: t.TempDir(), stderr: &said,
				refusedFor: importRefusedFor, sleep: func(ctx context.Context, d time.Duration) bool {
					return waits.sleep(ctx, d) && !tc.interrupted
				}}
			_, err := imp.targetRefs(t.Context())
			if err == nil || !strings.Contains(err.Error(), "remote: not now") ||
				!strings.Contains(err.Error(), tc.says) {
				t.Errorf("the refusal reads %v, want the node's words and %q", err, tc.says)
			}
			if !slices.Equal(waits.asked, tc.waits) {
				t.Errorf("the import waited %v, want %v", waits.asked, tc.waits)
			}
		})
	}
	t.Cleanup(func() {
		if kept, err := os.ReadFile(theirs); err != nil || !bytes.Contains(kept, []byte("Retry-After: 2")) {
			t.Errorf("the person's own trace holds %q (%v), want git's requests", kept, err)
		}
	})
}

// WHAT GIT'S TRACE HOLDS BESIDE THE WAIT GOES NOWHERE: git sends the node a
// password in its address and a header the person configured, and the import
// neither prints them, nor puts them in an error, nor has a file by any name
// that holds them, while git runs or after. It asks git to redact the
// credential and to trace no body, whatever the person's environment says.
//
// Mutation: quote the trace in the error, keep its file's name, or leave the
// person's GIT_TRACE_REDACT as it is.
func TestAnImportKeepsGitsTraceToItself(t *testing.T) {
	t.Parallel()
	const password, header = "pw-in-the-address", "key-in-a-header"
	work, seen := t.TempDir(), filepath.Join(t.TempDir(), "seen")
	more := "case \" $* \" in *\" ls-remote \"*|*\" push \"*)\n" +
		"  { echo \"traced to $GIT_TRACE_CURL, redacted $GIT_TRACE_REDACT, no data $GIT_TRACE_CURL_NO_DATA\"\n" +
		"    find " + shellword.Quote(work) + " -name 'answers-*'; } >> " + shellword.Quote(seen) + ";;\nesac\n"
	for name, git := range clientGits(t, more) {
		if err := os.WriteFile(seen, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		var (
			mu   sync.Mutex
			sent int
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, given, ok := r.BasicAuth()
			if !ok {
				auth.GitChallenge(w)
				return
			}
			if given == password && r.Header.Get("X-Proxy-Key") == header {
				mu.Lock()
				sent++
				mu.Unlock()
			}
			refuseForNow(w, 100)
		}))
		base := strings.Replace(server.URL, "http://", "http://ana:"+password+"@", 1)
		var (
			said  bytes.Buffer
			waits waitsKept
		)
		imp := &importer{g: operatorGit{path: git, base: base, configCount: 1, environ: append(os.Environ(),
			"GIT_TRACE_REDACT=0", "GIT_TRACE_CURL_NO_DATA=0", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader",
			"GIT_CONFIG_VALUE_0=X-Proxy-Key: "+header)}, client: &nodeClient{base: base}, name: "web", work: work,
			stdout: &said, stderr: &said, refusedFor: importRefusedFor, sleep: waits.sleep}
		_, refs := imp.targetRefs(t.Context())
		push := imp.checkPushAccess(t.Context(), filepath.Join(work, name+"-probe.git"))
		server.Close()
		if refs == nil || push == nil {
			t.Fatalf("%s git: a node refusing on and on was taken for an answer: %v, %v", name, refs, push)
		}
		// THREE WAITS EACH, so the trace was read, and the header in it.
		if len(waits.asked) != 6 || sent != 8 {
			t.Errorf("%s git: the import waited %v over %d requests carrying both, want 6 waits over 8", name,
				waits.asked, sent)
		}
		printed := said.String() + refs.Error() + push.Error()
		ran, err := os.ReadFile(seen)
		if err != nil {
			t.Fatal(err)
		}
		if want := strings.Repeat("traced to 3, redacted 1, no data 1\n", 8); string(ran) != want {
			t.Errorf("%s git ran as, and found of the trace,\n%swant\n%s", name, ran, want)
		}
		if err := filepath.WalkDir(work, func(path string, d os.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			held, err := os.ReadFile(path)
			printed += string(held)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{password, header} {
			if strings.Contains(printed, secret) {
				t.Errorf("%s git: the import prints or leaves %q:\n%s", name, secret, printed)
			}
		}
	}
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
