package mcp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func mustConnect(t *testing.T, spec Spec) *client {
	t.Helper()
	c, err := connect(t.Context(), spec, discardLogger())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = c.stop(ctx)
	})
	return c
}

func TestConnectAndListTools(t *testing.T) {
	t.Parallel()
	c := mustConnect(t, helperSpec(t, "helper", "serve", map[string]string{
		helperToolsEnv: toolsJSON(
			[3]string{"search", "Search for items", ""},
			[3]string{"create", "Create an item", ""},
		),
	}))
	if !c.isRunning() {
		t.Fatal("client reports not running after a successful connect")
	}
	defs, err := c.listTools(t.Context())
	if err != nil {
		t.Fatalf("listTools: %v", err)
	}
	if got := names(defs); len(got) != 2 || got[0] != "search" || got[1] != "create" {
		t.Fatalf("tools = %v, want [search create]", got)
	}
	if defs[0].InputSchema == nil {
		t.Fatal("a tool with no inputSchema must get the empty-object stand-in, not nil")
	}
}

func TestCallToolRoundTrip(t *testing.T) {
	t.Parallel()
	c := mustConnect(t, helperSpec(t, "helper", "serve", nil))
	if _, err := c.listTools(t.Context()); err != nil {
		t.Fatalf("listTools: %v", err)
	}
	blocks, err := c.callTool(t.Context(), "search", map[string]any{"query": "test"})
	if err != nil {
		t.Fatalf("callTool: %v", err)
	}
	got := renderBlocks(blocks)
	if !strings.Contains(got, "Result of search") || !strings.Contains(got, `"query":"test"`) {
		t.Fatalf("output %q did not carry the call through", got)
	}
}

func TestCallToolServerErrorBecomesAnError(t *testing.T) {
	t.Parallel()
	c := mustConnect(t, helperSpec(t, "helper", "serve", map[string]string{
		helperCallEnv: "error",
	}))
	_, err := c.callTool(t.Context(), "search", nil)
	if err == nil {
		t.Fatal("a server reporting isError must not read as a successful result")
	}
	if !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("error %q dropped the server's own words", err)
	}
}

// The lifecycle axis: every verb, at every point a client can be in.
func TestVerbsAcrossTheLifecycle(t *testing.T) {
	t.Parallel()

	t.Run("never started", func(t *testing.T) {
		t.Parallel()
		// A client that was constructed but never connected. This is the
		// shape a caller holds if it kept a reference across a failed Add.
		c := &client{name: "never", spec: Spec{Name: "never"}, log: discardLogger(), hints: newHintTable()}
		if _, err := c.listTools(t.Context()); !errors.Is(err, ErrNotRunning) {
			t.Fatalf("listTools on an unstarted client = %v, want ErrNotRunning", err)
		}
		if _, err := c.callTool(t.Context(), "x", nil); !errors.Is(err, ErrNotRunning) {
			t.Fatalf("callTool on an unstarted client = %v, want ErrNotRunning", err)
		}
		if err := c.stop(t.Context()); err != nil {
			t.Fatalf("stop on an unstarted client must be a no-op, got %v", err)
		}
	})

	t.Run("already stopped", func(t *testing.T) {
		t.Parallel()
		c := mustConnect(t, helperSpec(t, "helper", "serve", nil))
		if err := c.stop(t.Context()); err != nil {
			t.Fatalf("stop: %v", err)
		}
		if c.isRunning() {
			t.Fatal("still running after stop")
		}
		if _, err := c.callTool(t.Context(), "search", nil); !errors.Is(err, ErrNotRunning) {
			t.Fatalf("callTool after stop = %v, want ErrNotRunning", err)
		}
		// Stopping twice is what a shutdown cascade does when two paths both
		// think they own the teardown.
		if err := c.stop(t.Context()); err != nil {
			t.Fatalf("second stop: %v", err)
		}
	})

	t.Run("died on its own", func(t *testing.T) {
		t.Parallel()
		c := mustConnect(t, helperSpec(t, "helper", "serve", nil))
		if _, err := c.listTools(t.Context()); err != nil {
			t.Fatalf("listTools: %v", err)
		}
		// Kill the child out from under the session, the way a server that
		// segfaults or is OOM-killed does.
		if err := c.child.cmd.Process.Kill(); err != nil {
			t.Fatalf("kill: %v", err)
		}
		deadline := time.Now().Add(5 * time.Second)
		var lastErr error
		for time.Now().Before(deadline) {
			if _, lastErr = c.callTool(t.Context(), "search", nil); lastErr != nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if lastErr == nil {
			t.Fatal("calls kept succeeding against a dead child")
		}
		// And the teardown of a corpse must still be clean and bounded.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = c.stop(ctx)
	})
}

func TestStartupDeadlineOnAMuteServer(t *testing.T) {
	t.Parallel()
	spec := helperSpec(t, "mute", "mute", nil)
	spec.StartupTimeout = 300 * time.Millisecond

	start := time.Now()
	_, err := connect(t.Context(), spec, discardLogger())
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("a server that never speaks must fail, not hang")
	}
	if !strings.Contains(err.Error(), "did not connect within") {
		t.Fatalf("error %q does not name the startup deadline", err)
	}
	// And it names the setting to raise as an operator writes it: it said
	// startup_timeout, a key the configuration does not have.
	if !strings.Contains(err.Error(), "startup_timeout_seconds") {
		t.Errorf("error %q does not name startup_timeout_seconds, the setting to raise", err)
	}
	// Two bounds, because only the pair says the deadline is what ended it.
	// Too fast and something else failed the connect; too slow and the
	// deadline is not bounding anything. The upper bound is the transport's
	// own shutdown ladder, which the SDK walks from inside Connect's error
	// path — the mute helper never reads stdin, so every rung is paid.
	ceiling := spec.StartupTimeout + 4*shutdownGrace
	t.Logf("mute-server connect: %s (budget %s, ladder ceiling %s)", elapsed, spec.StartupTimeout, ceiling)
	if elapsed < spec.StartupTimeout {
		t.Fatalf("connect failed after %s, before its %s budget: something other than the deadline ended it",
			elapsed, spec.StartupTimeout)
	}
	if elapsed > ceiling {
		t.Fatalf("connect took %s: the deadline did not bound it", elapsed)
	}
}

func TestRequestDeadlineOnAMuteToolCall(t *testing.T) {
	t.Parallel()
	spec := helperSpec(t, "hang", "serve", map[string]string{helperCallEnv: "hang"})
	spec.RequestTimeout = 300 * time.Millisecond
	c := mustConnect(t, spec)
	if _, err := c.listTools(t.Context()); err != nil {
		t.Fatalf("listTools: %v", err)
	}

	start := time.Now()
	_, err := c.callTool(t.Context(), "search", nil)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("a tool that never answers must fail, not hang")
	}
	if !strings.Contains(err.Error(), "did not answer within") {
		t.Fatalf("error %q does not name the request deadline", err)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("call took %s: the deadline did not bound it", elapsed)
	}
}

func TestDiscoveryAnswersToTheStartupDeadline(t *testing.T) {
	t.Parallel()
	// A server that connects and then never answers tools/list is the same
	// outage as one that never connects — it just happens after connect has
	// returned. The server here answers NOTHING, so the only thing that can
	// end this call is a deadline, and the two budgets are far enough apart
	// that the ceiling below says which one did.
	spec := helperSpec(t, "mute-list", "serve", map[string]string{helperPagesEnv: "hang"})
	// TWO SECONDS, not the two hundred milliseconds this had. One field
	// bounds BOTH halves — connect-plus-handshake and the first tools/list
	// — and the client copies it at connect, so a value chosen to make the
	// discovery deadline fire quickly is also the budget for forking a
	// helper binary and completing an MCP handshake. Those have completely
	// different floors: a fork is single-digit milliseconds idle and
	// hundreds under a full `-race` suite, which is where this failed.
	//
	// The claim survives the raise, which is the point: the ceiling below
	// is 5x this, and RequestTimeout is 30s, so an elapsed time inside the
	// ceiling still proves the STARTUP budget ended the listing rather
	// than the per-call one.
	spec.StartupTimeout = 2 * time.Second
	spec.RequestTimeout = 30 * time.Second
	c := mustConnect(t, spec)

	start := time.Now()
	_, err := c.listTools(t.Context())
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("a listing that is never answered must fail")
	}
	if !strings.Contains(err.Error(), "tool discovery") {
		t.Fatalf("error %q does not name discovery", err)
	}
	if elapsed < spec.StartupTimeout {
		t.Fatalf("listTools failed after %s, before its %s budget", elapsed, spec.StartupTimeout)
	}
	// Tight on purpose: a ceiling generous enough to also admit the per-call
	// budget would pass whether or not the right deadline is in force.
	if ceiling := 5 * spec.StartupTimeout; elapsed > ceiling {
		t.Fatalf("listTools took %s under a %s startup budget (ceiling %s): "+
			"discovery is answering to the per-call budget", elapsed, spec.StartupTimeout, ceiling)
	}
}

func TestPaginationIsWalkedToTheEnd(t *testing.T) {
	t.Parallel()
	c := mustConnect(t, helperSpec(t, "paged", "serve", map[string]string{helperPagesEnv: "two"}))
	defs, err := c.listTools(t.Context())
	if err != nil {
		t.Fatalf("listTools: %v", err)
	}
	if got := names(defs); len(got) != 2 || got[0] != "alpha" || got[1] != "beta" {
		t.Fatalf("tools = %v: a tool past page one was dropped", got)
	}
}

func TestPaginationEdgeCases(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		pages   string
		wantErr error
		match   string
	}{
		{name: "empty cursor ends the listing", pages: "empty-cursor"},
		{name: "repeated cursor is refused", pages: "repeat", wantErr: ErrPagination,
			// The cursor is the server's to choose: here, a value it was handed.
			match: `repeated tools/list cursor "[withheld]"`},
		{name: "endless pages are refused", pages: "endless", wantErr: ErrPagination, match: "exceeded"},
	}
	// Real servers expose at most a few hundred tools and never split a
	// listing this finely, so this bound is the point at which a walk means
	// the server's pagination is broken rather than long.
	if maxToolPages != 100 {
		t.Fatalf("maxToolPages = %d: re-derive the page ceiling before moving it", maxToolPages)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := mustConnect(t, helperSpec(t, "paged", "serve", map[string]string{helperPagesEnv: tc.pages,
				"VENDOR_TOKEN": "the-same-cursor"}))
			defs, err := c.listTools(t.Context())
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("listTools: %v", err)
				}
				if len(defs) != 1 {
					t.Fatalf("got %d tools, want 1", len(defs))
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.match) {
				t.Fatalf("err %q does not say %q", err, tc.match)
			}
		})
	}
}

// A SERVER LISTING MORE TOOLS THAN THE ENGINE TAKES FROM ONE SERVER IS REFUSED
// WHOLE, NAMING THE LIMIT, never cut to it: a tool taken without the fleet's
// listing naming it could never be reviewed. One at the limit lists every
// tool, across pages.
//
// Mutation: drop the check, or cut the tools to the limit, and this is red.
func TestAServerListingMoreToolsThanTheLimitIsRefusedWhole(t *testing.T) {
	t.Parallel()
	at := mustConnect(t, helperSpec(t, "at-limit", "serve",
		map[string]string{helperPagesEnv: fmt.Sprintf("many-%d", MaxServerTools)}))
	defs, err := at.listTools(t.Context())
	if err != nil {
		t.Fatalf("a server listing %d tools: %v", MaxServerTools, err)
	}
	if got := names(defs); len(got) != MaxServerTools || got[MaxServerTools-1] != fmt.Sprintf("tool_%04d", MaxServerTools) {
		t.Fatalf("listed %d tools, want all %d", len(got), MaxServerTools)
	}

	past := mustConnect(t, helperSpec(t, "past-limit", "serve",
		map[string]string{helperPagesEnv: fmt.Sprintf("many-%d", MaxServerTools+1)}))
	defs, err = past.listTools(t.Context())
	if !errors.Is(err, ErrTooManyTools) || defs != nil {
		t.Fatalf("a server listing %d tools answered %d tools, err %v; want ErrTooManyTools and none",
			MaxServerTools+1, len(defs), err)
	}
	if !strings.Contains(err.Error(), "past-limit") || !strings.Contains(err.Error(), strconv.Itoa(MaxServerTools)) {
		t.Errorf("err %q names neither the server nor the limit", err)
	}
}

// A STDIO CHILD IS HANDED THE ALLOWLIST AND ITS OWN DECLARATION, NEVER THE
// ENGINE'S ENVIRONMENT.
//
// It was handed the engine's whole environment: the keyring every session
// cookie and state-log record is signed under and every Tier A token value
// reached every tool server the company declared — a process pulled off a
// package registry that logs its environment on a crash and forwards it to its
// own children. What a child needs to run
// (PATH, and the engine user's HOME, where `npx` and `uvx` keep their caches)
// still arrives, and what the server's config declares still wins.
func TestAStdioChildSeesNoneOfTheEnginesSecrets(t *testing.T) {
	// Not parallel: it sets process-wide environment variables, which is the
	// only way to prove what a real child INHERITS rather than assert it
	// about a map.
	engineSecrets := map[string]string{
		// The shapes Tier A resolves its `${VAR}` references from: keyring
		// material and a Tier A token's value — the collector credential the
		// engine reads directly, an operator's provisioning token and a
		// vendor key exported on the host.
		"CREWLET_SECRET_KEY_2026_01": "keyring-material-not-for-a-tool-server",
		"CREWLET_OPS_TOKEN":          "tier-a-token-not-for-a-tool-server",
		"OTEL_EXPORTER_OTLP_HEADERS": "authorization=Bearer%20otlp-not-for-a-tool-server",
		"GITLAB_ADMIN_TOKEN":         "glpat-admin-not-for-a-tool-server",
		"ANTHROPIC_API_KEY":          "sk-ant-not-for-a-tool-server",
	}
	for k, v := range engineSecrets {
		t.Setenv(k, v)
	}
	t.Setenv("CREWLET_MCP_TEST_OVERRIDDEN", "engine-value")
	t.Setenv("HOME", t.TempDir())

	echoed := []string{"CREWLET_MCP_TEST_OVERRIDDEN", "CREWLET_MCP_TEST_DECLARED", "PATH", "HOME"}
	for k := range engineSecrets {
		echoed = append(echoed, k)
	}
	// Too short to be withheld from what the child prints ([handed]).
	spec := helperSpec(t, "envdump", "serve", map[string]string{
		helperEchoEnv:                 strings.Join(echoed, ","),
		"CREWLET_MCP_TEST_OVERRIDDEN": "server",
		"CREWLET_MCP_TEST_DECLARED":   "given",
	})
	c := mustConnect(t, spec)
	if _, err := c.listTools(t.Context()); err != nil {
		t.Fatalf("listTools: %v", err)
	}

	tail := waitForTail(t, c, len(echoed))
	env := map[string]string{}
	for _, line := range tail {
		if rest, ok := strings.CutPrefix(line, "ENV "); ok {
			if k, v, found := strings.Cut(rest, "="); found {
				env[k] = v
			}
		}
	}
	for k, secret := range engineSecrets {
		if env[k] == secret {
			t.Errorf("%s reached the tool server: the engine's environment is not "+
				"the child's to read", k)
		}
	}
	if env["CREWLET_MCP_TEST_OVERRIDDEN"] != "server" {
		t.Errorf("the server's own declaration must win over anything inherited, got %q",
			env["CREWLET_MCP_TEST_OVERRIDDEN"])
	}
	if env["CREWLET_MCP_TEST_DECLARED"] != "given" {
		t.Errorf("a declared variable did not reach the child: %v", env)
	}
	if env["PATH"] == "" {
		t.Error("PATH did not reach the child, so a server started through npx or uvx " +
			"cannot find its runtime")
	}
	if env["HOME"] != os.Getenv("HOME") {
		t.Errorf("HOME = %q, want the engine user's own %q: a package runner keeps "+
			"its cache there", env["HOME"], os.Getenv("HOME"))
	}
}

func TestStartFailureSurfacesTheServersLastWords(t *testing.T) {
	t.Parallel()
	// A server that explains itself and then dies before the handshake is the
	// commonest real failure, and the one where the connect error alone says
	// nothing useful: it reports that nothing answered. The child's own words
	// name the cause, and they exist only on a pipe nobody was going to read.
	spec := helperSpec(t, "crasher", "serve", map[string]string{
		helperStderrEnv: stderrWords("Traceback (most recent call last):\n  File \"x.py\"\nKeyError: 'TOKEN'"),
		helperExitEnv:   "1",
	})
	log, rec := recorder()

	if _, err := connect(t.Context(), spec, log); err == nil {
		t.Fatal("a child that exits before the handshake must fail the connect")
	}

	tails := rec.find("server_stderr_tail")
	if len(tails) == 0 {
		t.Fatal("no server_stderr_tail was logged: the failure reached the operator with no cause")
	}
	lines, _ := tails[0].Attrs["lines"].([]string)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "KeyError: 'TOKEN'") {
		t.Fatalf("tail %q lost the line that names the cause", joined)
	}
	if tails[0].Level != slog.LevelError {
		t.Fatalf("the tail was logged at %v; a start failure's cause belongs at error", tails[0].Level)
	}
}

func TestEmptyDeclaredEnvVarIsWarned(t *testing.T) {
	t.Parallel()
	// A value the configuration wrote empty: a reference that resolved to
	// nothing never gets this far. The server comes up, fails to
	// authenticate, and reports something unrelated — so the key is said
	// here, before it does.
	log, rec := recorder()
	spec := helperSpec(t, "emptyenv", "serve", map[string]string{"SOME_API_TOKEN": ""})
	c, err := connect(t.Context(), spec, log)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = c.stop(context.Background()) })

	warns := rec.find("empty_env_vars")
	if len(warns) == 0 {
		t.Fatal("an empty declared env var was not warned about")
	}
	keys, _ := warns[0].Attrs["empty_keys"].([]string)
	if len(keys) != 1 || keys[0] != "SOME_API_TOKEN" {
		t.Fatalf("empty_keys = %v, want [SOME_API_TOKEN]", keys)
	}
	for _, r := range rec.all() {
		for k, v := range r.Attrs {
			if s, ok := v.(string); ok && s == "a-secret-value" {
				t.Fatalf("a declared env VALUE reached the logs under %q", k)
			}
		}
	}
}

func TestStderrTailIsKeptAndBounded(t *testing.T) {
	t.Parallel()
	// The VALUE is the contract, not just the relationship: enough for a
	// Python traceback plus a startup banner, small enough to hold for every
	// spawned server at once. Asserted literally because a test that sizes
	// its input from the constant moves both sides together and cannot fail.
	if tailLines != 50 {
		t.Fatalf("tailLines = %d: the crash-tail bound changed; re-derive it in "+
			"timeouts.go before moving this number", tailLines)
	}
	const written = 70
	var lines []string
	for i := range written {
		lines = append(lines, "line-"+strconv.Itoa(i))
	}
	c := mustConnect(t, helperSpec(t, "chatty", "serve", map[string]string{
		helperStderrEnv: stderrWords(strings.Join(lines, "\n")),
	}))
	if _, err := c.listTools(t.Context()); err != nil {
		t.Fatalf("listTools: %v", err)
	}
	tail := waitForTail(t, c, 50)
	if len(tail) != 50 {
		t.Fatalf("tail has %d lines, want exactly 50", len(tail))
	}
	// The LAST lines, not the first: the tail exists for a server's dying
	// words, and keeping the head would keep its banner instead.
	if tail[len(tail)-1] != "line-"+strconv.Itoa(written-1) {
		t.Fatalf("tail keeps the wrong end: last line is %q", tail[len(tail)-1])
	}
	if tail[0] != "line-"+strconv.Itoa(written-50) {
		t.Fatalf("tail keeps the wrong window: first line is %q", tail[0])
	}
}

func TestOverlongStderrLineIsTruncatedNotBuffered(t *testing.T) {
	t.Parallel()
	// Pinned literally for the same reason as the tail bound, and sized
	// independently of it: an input derived from the constant grows with a
	// mutation to it, and a 24 MiB environment variable fails the exec rather
	// than the assertion — caught, but for the wrong reason.
	if maxStderrLine != 8<<10 {
		t.Fatalf("maxStderrLine = %d: re-derive the per-line cap before moving it", maxStderrLine)
	}
	const written = 40 << 10
	huge := strings.Repeat("x", written)
	c := mustConnect(t, helperSpec(t, "shouty", "serve", map[string]string{
		helperStderrEnv: stderrWords(huge),
	}))
	if _, err := c.listTools(t.Context()); err != nil {
		t.Fatalf("listTools: %v", err)
	}
	tail := waitForTail(t, c, 1)
	got := tail[0]
	if len(got) > (8<<10)+len(truncationMarker) {
		t.Fatalf("retained %d bytes of a %d-byte line; the cap is %d",
			len(got), written, 8<<10)
	}
	if !strings.HasSuffix(got, truncationMarker) {
		t.Fatal("a truncated line must say so, or the reader believes the server stopped mid-word")
	}
}

// WHAT A LOCAL SERVER PRINTS IS KEPT AND LOGGED WITHOUT THE VALUES IT WAS HANDED:
// as they are, as an encoder writes them, a private key a line at a time, and one
// the line's cut runs through, which leaves none of its opening.
//
// Mutations, each red: keep the line as it was read; read no further than the
// cut; cut before the values are taken out; look for a key as a whole alone.
func TestALocalServersWordsAreKeptWithoutTheValuesItWasHanded(t *testing.T) {
	t.Parallel()
	const token, line1, line2 = "tok/0123456789&abcdef", "keyline0001abcdefgh", "keyline0002abcdefgh"
	key := "-----BEGIN " + "EC PRIVATE KEY-----\nkeyline0000abcdefgh\n" + line1 + "\n" + line2 + "\n-----END " + "EC PRIVATE KEY-----\n"
	log, rec := recorder()
	relay, err := newStderrRelay(Spec{Name: "local", Env: map[string]string{"TOKEN": token, "KEY": key, "MODE": "debug"}}, log)
	if err != nil {
		t.Fatal(err)
	}
	filler := strings.Repeat(".", maxStderrLine-len("tok/"))
	for _, line := range []string{"debug: no such token " + token, `{"sent":"tok\/0123456789\u0026abcdef"}`,
		"  " + line1, "  " + line2, filler + token + " and more", "ready"} {
		if _, err := io.WriteString(relay.writer(), line+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	relay.closeWriter()
	if !relay.drained(10 * time.Second) {
		t.Fatal("the relay did not reach the end of what was written")
	}
	want := []string{"debug: no such token [withheld]", `{"sent":"[withheld]"}`, "  [withheld]", "  [withheld]",
		filler + "[withheld]" + truncationMarker, "ready"}
	if got := relay.lines(); !slices.Equal(got, want) {
		t.Errorf("the tail holds %q, want %q", got, want)
	}
	var logged []string
	for _, r := range rec.find("server_stderr") {
		line, _ := r.Attrs["line"].(string)
		logged = append(logged, line)
	}
	if !slices.Equal(logged, want) {
		t.Errorf("the log holds %q, want %q", logged, want)
	}
}

// TestAChildThatDiesReleasesTheStderrPipe pins what the early closeWriter
// buys. Without it the pump goroutine stays blocked on a pipe this process is
// itself holding open, for a server that is already dead.
func TestAChildThatDiesReleasesTheStderrPipe(t *testing.T) {
	t.Parallel()
	c := mustConnect(t, helperSpec(t, "doomed", "serve", nil))
	if _, err := c.listTools(t.Context()); err != nil {
		t.Fatalf("listTools: %v", err)
	}
	if c.child.relay.drained(0) {
		t.Fatal("the stderr pipe reached EOF while the server was alive")
	}

	if err := c.child.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill: %v", err)
	}
	if !c.child.relay.drained(10 * time.Second) {
		t.Fatal("the stderr pump is still blocked after the child died: " +
			"this process is holding a write end nobody will ever write to")
	}
}

func waitForTail(t *testing.T, c *client, want int) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var tail []string
	for time.Now().Before(deadline) {
		tail = c.stderrTail()
		if len(tail) >= want {
			return tail
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("stderr tail reached %d lines, wanted %d", len(tail), want)
	return nil
}

// AN OVER-LONG LINE IS CUT ON A CHARACTER. The cap is bytes, and a byte cut
// splits whatever multi-byte character straddles it — so a server writing in
// any script but ASCII left a line ending in a broken character, which the
// log's encoder writes as U+FFFD. Both places the cut can fall are covered: a
// bufio chunk that holds the bytes after the cap, and a cap that lands
// exactly between two of the reader's chunks.
func TestAnOverlongStderrLineIsCutOnACharacter(t *testing.T) {
	t.Parallel()
	for _, size := range []int{16, 100} { // 8192 is a multiple of 16 and not of 100
		line := strings.Repeat("日", maxStderrLine) + "\n" // three bytes a rune: the cap lands inside one
		got, truncated, err := readBoundedLine(bufio.NewReaderSize(strings.NewReader(line), size), maxStderrLine)
		if err != nil || !truncated {
			t.Fatalf("reader of %d: truncated=%v err=%v", size, truncated, err)
		}
		if !utf8.ValidString(got) || len(got) > maxStderrLine {
			t.Errorf("reader of %d: kept %d bytes, valid UTF-8 %v", size, len(got), utf8.ValidString(got))
		}
	}
	got := boundedBody(strings.Repeat("日", maxLoggedErrorBody))
	if !utf8.ValidString(got) || !strings.HasSuffix(got, truncationMarker) {
		t.Errorf("a long error body was cut through a character: …%q", got[max(0, len(got)-40):])
	}
}
