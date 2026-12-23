package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/redact"
)

// stepOf is the report's step for stage, failing the test where it has none.
func stepOf(t *testing.T, r TestReport, stage TestStage) TestStep {
	t.Helper()
	for _, s := range r.Steps {
		if s.Stage == stage {
			return s
		}
	}
	t.Fatalf("the report has no %s step: %+v", stage, r.Steps)
	return TestStep{}
}

// failedAt is the stage the report stopped at, "" where none failed.
func failedAt(r TestReport) TestStage {
	for _, s := range r.Steps {
		if s.State == StepFailed {
			return s.Stage
		}
	}
	return ""
}

// A TEST NEVER CALLS A TOOL. A local server that would mark a call it received
// lists its tools to a test, and is never called; a remote one is asked for
// its handshake and its listing, and nothing else that names a tool.
func TestATestNeverCallsATool(t *testing.T) {
	t.Parallel()
	seen := filepath.Join(t.TempDir(), "called")
	spec := helperSpec(t, "local", "serve", map[string]string{
		helperToolsEnv:    toolsJSON([3]string{"search", "Searches.", `{"readOnlyHint":true}`}),
		helperCallSeenEnv: seen,
	})
	report := Test(t.Context(), spec, discardLogger())
	if !report.Serving() || len(report.Tools) != 1 {
		t.Fatalf("the local server did not test as serving one tool: %+v", report)
	}
	if _, err := os.Stat(seen); !os.IsNotExist(err) {
		t.Fatalf("a test called a tool of the local server (%v)", err)
	}

	srv, h := newHTTPMCPServer(t, `[{"name":"remote_tool","inputSchema":{"type":"object"}}]`)
	report = Test(t.Context(), httpSpec("remote", srv.URL), discardLogger())
	if !report.Serving() {
		t.Fatalf("the remote server did not test as serving: %+v", report)
	}
	for _, r := range h.seen() {
		if r.RPCMethd == "tools/call" {
			t.Fatal("a test called a tool of the remote server")
		}
	}
}

// EACH FAILURE CLASS IS DECIDED AT ITS STAGE: the stage whose facts produced
// it, and every stage after it not reached. (blocked_address is an address
// a server's sign-in metadata names, which an address check reaches:
// TestAnAddressCheckFollowsWhatTheServerNamesOnlyThroughTheGuard.)
func TestEachFailureClassIsDecidedAtItsStage(t *testing.T) {
	t.Parallel()
	answering := func(status int, header map[string]string, body string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			for k, v := range header {
				w.Header().Set(k, v)
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(srv.Close)
		return srv.URL + "/mcp"
	}
	closed := "http://" + httpxtest.Refusing(t) + "/mcp"
	unsigned := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(unsigned.Close)
	empty, _ := newHTTPMCPServer(t, `[]`)

	exits := helperSpec(t, "exits", "serve", map[string]string{helperExitEnv: "3",
		helperStderrEnv: stderrWords("Error: DATABASE_URI is not set")})
	mute := helperSpec(t, "mute", "mute", nil)
	mute.StartupTimeout = 300 * time.Millisecond

	cases := []struct {
		name  string
		spec  Spec
		stage TestStage
		class FailureClass
	}{
		{"a host nobody resolves", httpSpec("dns", "http://crewlet-test-no-such-host.invalid/mcp"), StageResolve, FailDNS},
		{"a port nothing listens on", httpSpec("closed", closed), StageConnect, FailUnreachable},
		{"a certificate nobody signed", httpSpec("tls", unsigned.URL+"/mcp"), StageTLS, FailTLS},
		{"a sign-in it asks for", httpSpec("signin", answering(401,
			map[string]string{"WWW-Authenticate": `Bearer resource_metadata="https://example.com/.well-known/oauth-protected-resource"`}, "")),
			StageDiscover, FailNeedsSignIn},
		{"a credential it refuses", httpSpec("rejected", answering(401, nil, "")), StageDiscover, FailCredentialRejected},
		{"a scope missing", httpSpec("scope", answering(403, nil, "")), StageDiscover, FailMissingPermission},
		{"no endpoint", httpSpec("gone", answering(404, nil, "")), StageDiscover, FailNoEndpoint},
		{"a login page", httpSpec("page", answering(200, map[string]string{"Content-Type": "text/html"}, "<html></html>")),
			StageDiscover, FailNotMCP},
		{"an old server", httpSpec("old", answering(400, nil, "Unsupported protocol version")), StageDiscover, FailOldProtocol},
		{"slow down", httpSpec("busy", answering(429, nil, "")), StageDiscover, FailRateLimited},
		{"a gateway whose server is down", httpSpec("gateway", answering(503, nil, "")), StageDiscover, FailUnreachable},
		{"a process that never answers", mute, StageDiscover, FailUnreachable},
		{"a command not on PATH", Spec{Name: "absent", Command: "crewlet-test-no-such-command",
			StartupTimeout: 5 * time.Second}, StageLaunch, FailCommandNotFound},
		{"a process that exits before it answers", exits, StageLaunch, FailExited},
		{"a server listing no tool", httpSpec("empty", empty.URL), "", FailEmptyTools},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			report := Test(t.Context(), tc.spec, discardLogger())
			if report.Failure == nil || report.Failure.Class != tc.class {
				t.Fatalf("failure = %+v, want class %q", report.Failure, tc.class)
			}
			if got := failedAt(report); got != tc.stage {
				t.Fatalf("stopped at %q, want %q: %+v", got, tc.stage, report.Steps)
			}
			past := false
			for _, s := range report.Steps {
				if past && s.State != StepNotReached {
					t.Errorf("%s after the failed stage is %s, want not reached", s.Stage, s.State)
				}
				past = past || s.State == StepFailed
			}
			if tc.stage != "" && stepOf(t, report, tc.stage).Detail != report.Failure.Said {
				t.Errorf("the failed step says %q, the failure %q", stepOf(t, report, tc.stage).Detail,
					report.Failure.Said)
			}
		})
	}
	// EVERY CLASS IS COVERED: by a case here, or by the address check's.
	covered := map[FailureClass]bool{FailBlockedAddress: true}
	for _, tc := range cases {
		covered[tc.class] = true
	}
	for _, class := range FailureClasses {
		if !covered[class] {
			t.Errorf("no case decides %q at its stage", class)
		}
	}
}

// A PROCESS THAT EXITS SAYS WHY in the failure, from its own last words.
// (Two lines, so the line the process prints last is not the whole of a
// variable the spec carries, which the report would withhold.)
func TestALocalServerThatExitsIsReportedInItsOwnWords(t *testing.T) {
	t.Parallel()
	spec := helperSpec(t, "exits", "serve", map[string]string{helperExitEnv: "3",
		helperStderrEnv: stderrWords("starting\nError: DATABASE_URI is not set")})
	report := Test(t.Context(), spec, discardLogger())
	if report.Failure == nil || !strings.Contains(report.Failure.Said, "DATABASE_URI is not set") {
		t.Fatalf("failure = %+v, want the process's last words in it", report.Failure)
	}
}

// A SERVER THAT WORKS IS WALKED THROUGH EVERY STAGE, each timed, the ones its
// address has no need of skipped, and its tools as the engine would offer
// them: the prefix applied, an operator's override over the server's hints,
// the ones blocked left out, and a name no model can be handed refused.
func TestAServerThatWorksPassesEveryStageItNeeds(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 60)
	srv, _ := newHTTPMCPServer(t, `[{"name":"search","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}},`+
		`{"name":"drop","inputSchema":{"type":"object"}},`+
		`{"name":"hidden","inputSchema":{"type":"object"}},`+
		`{"name":"`+long+`","inputSchema":{"type":"object"}}]`)
	spec := httpSpec("remote", srv.URL)
	spec.ToolPrefix = "acme_"
	spec.Levels = Levels{Tools: map[string]Level{"hidden": LevelBlocked, "search": LevelAllow}}
	spec.AnnotationOverrides = map[string]Annotations{"acme_drop": {Destructive: No}}
	report := Test(t.Context(), spec, discardLogger())
	if report.Failure != nil {
		t.Fatalf("failure = %+v", report.Failure)
	}
	want := map[TestStage]StepState{StageAddress: StepPassed, StageResolve: StepSkipped,
		StageConnect: StepPassed, StageTLS: StepSkipped, StageDiscover: StepPassed, StageList: StepPassed}
	for _, s := range report.Steps {
		if s.State != want[s.Stage] {
			t.Errorf("%s is %s, want %s (%s)", s.Stage, s.State, want[s.Stage], s.Detail)
		}
	}
	if report.Identity.Name != "http-helper" {
		t.Errorf("identity = %+v, want the server's", report.Identity)
	}
	names := make([]string, 0, len(report.Tools))
	for _, tool := range report.Tools {
		names = append(names, tool.Name)
	}
	if !slices.Equal(names, []string{"acme_search", "acme_drop", "acme_" + long}) {
		t.Fatalf("tools = %v, want the prefixed listing without the blocked one", names)
	}
	if report.Tools[1].Annotations.Destructive != No || report.Tools[0].Annotations.ReadOnly != Yes {
		t.Errorf("hints = %+v, want the server's with the override over them", report.Tools[:2])
	}
	if report.Tools[2].Refused != NameTooLong || report.Tools[0].Refused != "" {
		t.Errorf("refusals = %q, %q; want only the long name refused", report.Tools[0].Refused, report.Tools[2].Refused)
	}
}

// A TEST'S WORDS CARRY NO VALUE: a process that prints the credential it was
// started with has it withheld from the failure, and an address with a key in
// its query is written with the key withheld, one its server quotes in a JSON
// document too. A header's credential is withheld where a server repeats it
// without its scheme.
//
// Mutations, each red: replace the address as it is alone; look for a header's
// whole value alone.
func TestATestsWordsCarryNoValue(t *testing.T) {
	t.Parallel()
	const token = "sk-test-0123456789abcdef"
	spec := helperSpec(t, "echo", "serve", map[string]string{helperExitEnv: "3",
		helperEchoEnv: "VENDOR_TOKEN", "VENDOR_TOKEN": token})
	report := Test(t.Context(), spec, discardLogger())
	if report.Failure == nil {
		t.Fatal("a process that exited tested as serving")
	}
	for _, s := range report.Steps {
		if strings.Contains(s.Detail, token) {
			t.Errorf("step %s repeats the credential: %q", s.Stage, s.Detail)
		}
	}
	if strings.Contains(report.Failure.Said, token) || !strings.Contains(report.Failure.Said, "[withheld]") {
		t.Errorf("failure = %q, want the credential withheld", report.Failure.Said)
	}

	// A server quotes it in a document of its own, escaped as its encoder does.
	said := withheld(`answered {"sent":"key\/of\u0026the-server"}`, Spec{Headers: map[string]string{"X-Key": "key/of&the-server"}})
	if said != `answered {"sent":"[withheld]"}` {
		t.Errorf("a quoted answer reads %q", said)
	}
	said = withheld(`no such token: tok/0123456789`, Spec{Headers: map[string]string{"Authorization": "Bearer tok/0123456789"}})
	if said != `no such token: [withheld]` {
		t.Errorf("an answer that repeats a header's credential reads %q", said)
	}

	address := "http://" + httpxtest.Refusing(t) + "/mcp?api_key=opaque-key-value-42"
	report = Test(t.Context(), httpSpec("keyed", address), discardLogger())
	for _, s := range report.Steps {
		if strings.Contains(s.Detail, "opaque-key-value-42") {
			t.Errorf("step %s writes the address's key: %q", s.Stage, s.Detail)
		}
	}
	quoted := newWalk(httpSpec("keyed", address))
	quoted.fail(StageAddress, 0, "", errors.New(`answered {"at":"`+strings.ReplaceAll(address, "/", `\/`)+`"}`))
	if said := quoted.report.Failure.Said; strings.Contains(said, "opaque-key-value-42") || !strings.Contains(said, redact.URL(address)) {
		t.Errorf("an answer that quotes the address reads %q", said)
	}

	// A variable that is a JSON document, whose string the server says alone.
	said = withheld("no such token: "+token, Spec{Env: map[string]string{"HEADERS": `{"X-Vendor":{"keys":["` + token + `"]}}`}})
	if said != "no such token: [withheld]" {
		t.Errorf("an answer that repeats a string of a variable's document reads %q", said)
	}
}

// A LIVE SERVER'S ERROR IS WORDED AS A TEST'S REPORT WORDS IT, since it goes to the
// node's log and the fleet's status record: what the server was handed is withheld
// from a refused start, listing or call, and the error is still the server's by its
// type.
//
// Mutation: return any of them as the SDK words it, and its case goes red.
func TestALiveServersErrorWithholdsWhatItWasHanded(t *testing.T) {
	t.Parallel()
	const token = "opaque-0123456789-value"
	for _, refused := range []string{"initialize", "tools/list", "tools/call"} {
		t.Run(refused, func(t *testing.T) {
			t.Parallel()
			srv, h := newHTTPMCPServer(t, `[]`)
			h.refused = refused
			spec := httpSpec("keyed", srv.URL+"/mcp?api_key="+token+"-of-the-address")
			spec.Headers = map[string]string{"Authorization": "Bearer " + token}
			c, err := connect(t.Context(), spec, discardLogger())
			if refused != "initialize" {
				if err != nil {
					t.Fatalf("connecting: %v", err)
				}
				t.Cleanup(func() { _ = c.stop(context.WithoutCancel(t.Context())) })
				if _, err = c.listTools(t.Context()); refused == "tools/call" {
					_, err = c.callTool(t.Context(), "get_me", nil)
				}
			}
			if err == nil {
				t.Fatal("the server's refusal is no error")
			}
			if said := err.Error(); strings.Contains(said, token) || !strings.Contains(said, "the key [withheld] is not valid at ") {
				t.Errorf("the error reads %q, want the key and the address's withheld", said)
			}
			if answered, ok := errors.AsType[*jsonrpc.Error](err); !ok || answered.Code != -32001 {
				t.Errorf("the error is no longer the server's own: %#v", err)
			}
		})
	}
}

// SO ARE THE CAUSE OF A SESSION'S END, which can quote the answer that ended it,
// and a failed stop, which quotes the address the engine asked.
//
// Mutation: keep either as the transport words it, and it goes red.
func TestALiveServersEndWithholdsWhatItWasHanded(t *testing.T) {
	t.Parallel()
	const token = "opaque-0123456789-value"
	srv, h := newHTTPMCPServer(t, `[]`)
	h.refused, h.garbled = "tools/call", true
	address := srv.URL + "/mcp?api_key=" + token + "-of-the-address"
	spec := httpSpec("keyed", address)
	spec.Headers = map[string]string{"Authorization": "Bearer " + token}
	ended, err := connect(t.Context(), spec, discardLogger())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	t.Cleanup(func() { _, _ = ended.close(context.WithoutCancel(t.Context())) })
	stopped, err := connect(t.Context(), spec, discardLogger())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}

	_, _ = ended.callTool(t.Context(), "get_me", nil)
	select {
	case <-ended.ended():
	case <-t.Context().Done():
		t.Fatal("an answer of no JSON-RPC version did not end the session")
	}
	if said := ended.deathStory(); strings.Contains(said, token) || !strings.Contains(said, "the key [withheld] is not valid at ") {
		t.Errorf("the session's end reads %q, want the key and the address's withheld", said)
	}

	srv.Close()
	err = stopped.stop(t.Context())
	if err == nil {
		t.Fatal("the premise: stopping a server that is gone is no error")
	}
	if said := err.Error(); strings.Contains(said, token) || !strings.Contains(said, redact.URL(address)) {
		t.Errorf("the stop reads %q, want the address without its key", said)
	}
}

// A CALL'S ERROR WITHHOLDS THE TOKEN IT WAS SENT WITH, though another call renewed
// it while this one was out.
//
// Mutation: remember the latest token alone, or none, and it goes red.
func TestACallsErrorWithholdsTheTokenItWasSentWith(t *testing.T) {
	t.Parallel()
	const stale, fresh = "at-stale-0123456789", "at-fresh-0123456789"
	var accept atomic.Pointer[string]
	accept.Store(new(stale))
	serve, _, _ := acceptingOnly(t, &accept)
	arrived, answer := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(answer) })
	var held atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req rpcRequest
		_ = json.Unmarshal(body, &req)
		if req.Method == "tools/call" && held.CompareAndSwap(false, true) {
			// Its headers at once, so that the client can send another call.
			w.Header().Set("Content-Type", "text/event-stream")
			_ = http.NewResponseController(w).Flush()
			close(arrived)
			<-answer
			_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", refusal(r, req, false))
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		serve.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(release)
	spec := httpSpec("vendor", srv.URL)
	spec.Bearer = &scriptedBearer{token: stale, next: []string{fresh}}
	c, err := connect(t.Context(), spec, discardLogger())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	t.Cleanup(func() { _, _ = c.close(context.WithoutCancel(t.Context())) })

	first := make(chan error, 1)
	go func() {
		_, err := c.callTool(t.Context(), "search", nil)
		first <- err
	}()
	<-arrived
	accept.Store(new(fresh))
	if _, err := c.callTool(t.Context(), "search", nil); err != nil {
		t.Fatalf("the call that renews the token: %v", err)
	}
	release()
	err = <-first
	if err == nil {
		t.Fatal("the held call's refusal is no error")
	}
	if said := err.Error(); strings.Contains(said, stale) || !strings.Contains(said, "the key [withheld] is not valid at ") {
		t.Errorf("the error reads %q, want its own token withheld", said)
	}
}

// A CALL'S ERROR WITHHOLDS THE TOKEN ITS RETRY CARRIED, which no request had before.
//
// Mutation: remember a token at a first send alone, and it goes red.
func TestACallsErrorWithholdsTheTokenItsRetryCarried(t *testing.T) {
	t.Parallel()
	const stale, fresh = "at-stale-0123456789", "at-fresh-0123456789"
	var accept atomic.Pointer[string]
	accept.Store(new(stale))
	h := &httpMCPServer{tools: `[]`, refused: "tools/call"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+*accept.Load() {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	spec := httpSpec("vendor", srv.URL)
	spec.Bearer = &scriptedBearer{token: stale, next: []string{fresh}}
	c, err := connect(t.Context(), spec, discardLogger())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	t.Cleanup(func() { _, _ = c.close(context.WithoutCancel(t.Context())) })

	accept.Store(new(fresh))
	_, err = c.callTool(t.Context(), "search", nil)
	if err == nil {
		t.Fatal("the retry's refusal is no error")
	}
	if said := err.Error(); strings.Contains(said, fresh) || !strings.Contains(said, "the key [withheld] is not valid at ") {
		t.Errorf("the error reads %q, want the renewed token withheld", said)
	}
}

// A CONNECTION FORGETS A TOKEN NO REQUEST CAN STILL BE OUT WITH, twice the longer of
// its two budgets after it was last sent, and no other: a server that refuses every
// token gets a new one with each request.
//
// Mutation: drop none, count from when a token was first sent, or keep one for the
// longer budget once or for either alone, and it goes red.
func TestAConnectionForgetsATokenOnceNoRequestIsOutWithIt(t *testing.T) {
	t.Parallel()
	for name, budgets := range map[string][2]time.Duration{
		"a call's budget the longer":    {time.Minute, 5 * time.Minute},
		"the start's budget the longer": {5 * time.Minute, time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				spec := httpSpec("vendor", "http://mcp.example.com/mcp")
				spec.StartupTimeout, spec.RequestTimeout = budgets[0], budgets[1]
				_, h := newHTTPTransport(spec, discardLogger(), dialing{})
				send := func(token string) {
					h.carry(httptest.NewRequestWithContext(t.Context(), http.MethodPost, spec.URL, nil), token)
				}
				send("once")
				send("again")
				time.Sleep(10 * time.Minute)
				send("again")
				if got := slices.Sorted(slices.Values(h.carried())); !slices.Equal(got, []string{"again", "once"}) {
					t.Errorf("remembers %q while a request can still be out with each", got)
				}
				time.Sleep(time.Nanosecond)
				send("new")
				if got := slices.Sorted(slices.Values(h.carried())); !slices.Equal(got, []string{"again", "new"}) {
					t.Errorf("remembers %q, want the one last sent too long ago gone", got)
				}
			})
		})
	}
}

// A TEST STOPPED BEFORE ANYTHING STARTED stops at its first stage, the
// address or the launch, with the caller's sentence.
func TestATestStoppedBeforeAnythingStartedStopsAtItsFirstStage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		spec  Spec
		stage TestStage
	}{
		{httpSpec("plain", "http://mcp.example.com/mcp"), StageAddress},
		{Spec{Name: "local", Command: "tracker-mcp"}, StageLaunch},
	} {
		report := Unstarted(tc.spec, "is plain http to a public host")
		if failedAt(report) != tc.stage || report.Failure.Said != "is plain http to a public host" {
			t.Fatalf("report = %+v, want a failure at %s", report, tc.stage)
		}
		if report.Serving() {
			t.Fatal("a test that started nothing tests as serving")
		}
	}
}
