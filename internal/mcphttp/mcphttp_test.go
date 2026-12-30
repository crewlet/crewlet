package mcphttp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/mcphttp"
)

// madeUp is a value of the company's no text of the relay's may show.
const madeUp = "made-up-value-0001"

// harness is the relay's other side: what a harness writes and reads.
type harness struct {
	t    *testing.T
	in   *io.PipeWriter
	out  *bufio.Reader
	told func() []mcphttp.Outcome
	// end closes the harness's side and waits for the relay to go.
	end func()
}

// relayTo runs a relay to handler, with the company's header set.
func relayTo(t *testing.T, handler http.Handler) *harness {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return relayAt(t, server, server.URL+"/s/"+madeUp)
}

func relayAt(t *testing.T, server *httptest.Server, url string) *harness {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var mu sync.Mutex
	var told []mcphttp.Outcome
	relay := mcphttp.New(mcphttp.Server{URL: url, Headers: map[string]string{"X-Company-Key": madeUp}},
		httpxtest.Pool(t), func(o mcphttp.Outcome) { mu.Lock(); defer mu.Unlock(); told = append(told, o) })
	done := make(chan error, 1)
	go func() { done <- relay.Run(t.Context(), inR, outW); _ = outW.Close() }()
	end := sync.OnceFunc(func() {
		_ = inW.Close()
		go func() { _, _ = io.Copy(io.Discard, outR) }()
		if err := <-done; err != nil {
			t.Errorf("the relay ended with %v", err)
		}
	})
	t.Cleanup(end)
	return &harness{t: t, in: inW, out: bufio.NewReader(outR), end: end,
		told: func() []mcphttp.Outcome { mu.Lock(); defer mu.Unlock(); return told }}
}

func (h *harness) say(line string) {
	h.t.Helper()
	if _, err := io.WriteString(h.in, line+"\n"); err != nil {
		h.t.Fatal(err)
	}
}

// hear is the next message, which must be one line of JSON.
func (h *harness) hear() map[string]any {
	h.t.Helper()
	line, err := h.out.ReadString('\n')
	if err != nil {
		h.t.Fatalf("the relay said nothing more: %v", err)
	}
	if strings.Contains(line, madeUp) {
		h.t.Fatalf("a value of the company's reached the harness: %s", line)
	}
	var m map[string]any
	if err = json.Unmarshal([]byte(line), &m); err != nil {
		h.t.Fatalf("%q is no message: %v", line, err)
	}
	return m
}

const (
	hello  = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{"elicitation":{}},"clientInfo":{"name":"h","version":"1"}}}`
	ready  = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	agreed = `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"s","version":"1"}}}`
)

// asked is one request a scripted server got.
type asked struct {
	http, method, id string
	header           http.Header
	body             string
}

// scripted answers each request by answer, which gets it read.
func scripted(answer func(w http.ResponseWriter, q *http.Request, a asked)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		body, _ := io.ReadAll(q.Body)
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &m)
		answer(w, q, asked{http: q.Method, method: m.Method, id: string(m.ID), header: q.Header, body: string(body)})
	})
}

// usual answers what begins a session, and refuses a standing stream; false for the rest.
func usual(w http.ResponseWriter, a asked, session string) bool {
	switch {
	case a.http == http.MethodGet && a.header.Get("Last-Event-ID") == "":
		w.WriteHeader(http.StatusMethodNotAllowed)
	case a.http == http.MethodDelete:
	case a.method == "initialize":
		w.Header().Set("Mcp-Session-Id", session)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, agreed)
	case a.method == "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	default:
		return false
	}
	return true
}

// begin starts a session.
func (h *harness) begin() {
	h.t.Helper()
	h.say(hello)
	if m := h.hear(); m["result"] == nil {
		h.t.Fatalf("the session didn't start: %v", m)
	}
	h.say(ready)
}

// A REAL SERVER AND A REAL CLIENT ON EITHER SIDE hold a session through the
// relay as over HTTP: a call, a question of the server's in the middle of one,
// and a list of tools that changes while it runs.
func TestASessionThroughTheRelayIsTheServersOwn(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "s", Version: "1"}, nil)
	type in struct {
		Text string `json:"text"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "ask"}, func(ctx context.Context, q *mcp.CallToolRequest, a in) (*mcp.CallToolResult, any, error) {
		r, err := q.Session.Elicit(ctx, &mcp.ElicitParams{Message: "sure?", RequestedSchema: map[string]any{"type": "object",
			"properties": map[string]any{"yes": map[string]any{"type": "string"}}}})
		if err != nil {
			return nil, nil, err
		}
		mcp.AddTool(server, &mcp.Tool{Name: "later"}, func(context.Context, *mcp.CallToolRequest, in) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{}, nil, nil
		})
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: a.Text + fmt.Sprint(r.Content["yes"])}}}, nil, nil
	})
	var keys sync.Map
	inner := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	at := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		keys.Store(q.Header.Get("X-Company-Key"), true)
		inner.ServeHTTP(w, q)
	}))
	t.Cleanup(at.Close)

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	relay := mcphttp.New(mcphttp.Server{URL: at.URL, Headers: map[string]string{"X-Company-Key": madeUp}},
		httpxtest.Pool(t), func(mcphttp.Outcome) {})
	done := make(chan error, 1)
	go func() { done <- relay.Run(t.Context(), inR, outW); _ = outW.Close() }()

	changed := make(chan struct{}, 4)
	client := mcp.NewClient(&mcp.Implementation{Name: "h", Version: "1"}, &mcp.ClientOptions{
		ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"yes": " of course"}}, nil
		},
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) { changed <- struct{}{} },
	})
	session, err := client.Connect(t.Context(), &mcp.IOTransport{Reader: outR, Writer: inW}, &mcp.ClientSessionOptions{ProtocolVersion: "2025-06-18"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "ask", Arguments: map[string]any{"text": "well,"}})
	if err != nil {
		t.Fatal(err)
	}
	if text := got.Content[0].(*mcp.TextContent).Text; text != "well, of course" {
		t.Errorf("the call answered %q", text)
	}
	<-changed
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 2 {
		t.Errorf("the tools are %v, %v, wanted two", tools, err)
	}
	_ = session.Close()
	if err = <-done; err != nil {
		t.Error(err)
	}
	keys.Range(func(key, _ any) bool {
		if key != madeUp {
			t.Errorf("a request came with the company's header as %q", key)
		}
		return true
	})
}

// A CANCELLED CALL REACHES THE SERVER as the harness said it.
func TestACancelledCallReachesTheServer(t *testing.T) {
	called, cancelled := make(chan struct{}), make(chan struct{})
	h := relayTo(t, scripted(func(w http.ResponseWriter, _ *http.Request, a asked) {
		if usual(w, a, "one") {
			return
		}
		if a.method == "tools/call" {
			close(called)
			<-cancelled
			return
		}
		if !strings.Contains(a.body, `"requestId":7`) {
			t.Errorf("the server was told %s", a.body)
		}
		w.WriteHeader(http.StatusAccepted)
		close(cancelled)
	}))
	h.begin()
	h.say(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"slow"}}`)
	<-called
	h.say(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`)
	<-cancelled
}

// carrier is an HTTP transport played by a function.
type carrier func(*http.Request) (*http.Response, error)

func (c carrier) RoundTrip(q *http.Request) (*http.Response, error) { return c(q) }

// A CANCEL OVERTAKES NO CALL: it waits until the call it names is written.
func TestACancelWaitsForItsCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		write, told := make(chan struct{}), make(chan struct{})
		relay := mcphttp.New(mcphttp.Server{URL: "http://mcp.example.com"}, &http.Client{Transport: carrier(func(q *http.Request) (*http.Response, error) {
			body, _ := io.ReadAll(q.Body)
			if strings.Contains(string(body), "cancelled") {
				close(told)
			} else {
				<-write
				httptrace.ContextClientTrace(q.Context()).WroteRequest(httptrace.WroteRequestInfo{})
				<-q.Context().Done()
			}
			return nil, errors.New("no answer")
		})}, func(mcphttp.Outcome) {})
		in, out := io.Pipe()
		done := make(chan error, 1)
		go func() { done <- relay.Run(t.Context(), in, io.Discard) }()
		_, _ = io.WriteString(out, `{"jsonrpc":"2.0","id":7,"method":"tools/call"}`+"\n"+
			`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`+"\n")
		synctest.Wait()
		select {
		case <-told:
			t.Error("the cancel went ahead of its call")
		default:
		}
		close(write)
		<-told
		_ = out.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

// A CALL GIVEN UP IS OVER: a session begun again meanwhile gets it no more, and
// the harness hears no error of the relay's own for it.
//
// Mutation: send it again without a look, or answer it whatever was given up.
func TestACallGivenUpIsOver(t *testing.T) {
	for _, forgotten := range []bool{true, false} {
		t.Run(fmt.Sprintf("its session forgotten %v", forgotten), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				var seen []string
				var heard bytes.Buffer
				given, begun := make(chan struct{}), 0
				giveUp := sync.OnceFunc(func() { close(given) })
				relay := mcphttp.New(mcphttp.Server{URL: "http://mcp.example.com"}, &http.Client{Transport: carrier(func(q *http.Request) (*http.Response, error) {
					var a asked
					if q.Body != nil {
						body, _ := io.ReadAll(q.Body)
						a.body = string(body)
					}
					mu.Lock()
					defer mu.Unlock()
					answer := func(status int, text string) (*http.Response, error) {
						return &http.Response{StatusCode: status, Request: q, Body: io.NopCloser(strings.NewReader(text)),
							Header: http.Header{"Content-Type": {"application/json"}, "Mcp-Session-Id": {fmt.Sprintf("s-%d", begun)}}}, nil
					}
					wait := func() { mu.Unlock(); <-given; mu.Lock() }
					switch {
					case strings.Contains(a.body, `"initialize"`):
						if begun++; begun > 1 {
							wait()
						}
						return answer(http.StatusOK, agreed)
					case strings.Contains(a.body, "tools/call"):
						seen = append(seen, "call")
						httptrace.ContextClientTrace(q.Context()).WroteRequest(httptrace.WroteRequestInfo{})
						if forgotten {
							return answer(http.StatusNotFound, "")
						}
						wait()
						return answer(http.StatusOK, "")
					case strings.Contains(a.body, "cancelled"):
						giveUp()
						mu.Unlock()
						time.Sleep(time.Second) // what the call still does comes before the cancel is taken
						mu.Lock()
						if forgotten {
							return answer(http.StatusNotFound, "")
						}
						seen = append(seen, "cancel")
					}
					return answer(http.StatusAccepted, "")
				})}, func(mcphttp.Outcome) {})
				in, out := io.Pipe()
				done := make(chan error, 1)
				go func() { done <- relay.Run(t.Context(), in, &heard) }()
				_, _ = io.WriteString(out, hello+"\n"+`{"jsonrpc":"2.0","id":7,"method":"tools/call"}`+"\n")
				synctest.Wait()
				_, _ = io.WriteString(out, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`+"\n")
				time.Sleep(time.Minute)
				_ = out.Close()
				if err := <-done; err != nil {
					t.Error(err)
				}
				want := []string{"call", "cancel"}
				if forgotten {
					want = want[:1] // the new session knows no such call
				}
				if !slices.Equal(seen, want) {
					t.Errorf("the server got %q, want %q", seen, want)
				}
				if got := strings.Count(heard.String(), "\n"); got != 1 {
					t.Errorf("the harness heard more than the session's start: %s", &heard)
				}
			})
		})
	}
}

// A SESSION WHOSE NEW BEGINNING THE SERVER LEAVES UNANSWERED HOLDS NO LATER CALL:
// it ends with the request it was for, given up or at its limit, and after half a
// minute where nobody gives that one up. A call that waited behind it begins a session whole where it was
// given up, and shares its end where the server let the time pass.
// Nothing is said in one half begun, which a server may refuse, and a message
// nobody waits for begins none.
//
// Mutations, each red: begin it again under the relay's own context, or until the
// call's cancel is out; count the new session from its id on; begin one for a
// notification or a cancel too; give the beginning no limit; have whoever waited begin its own whatever became
// of it, or share a beginning given up.
func TestABeginningLeftUnansweredHoldsNoLaterCall(t *testing.T) {
	for _, stuck := range []string{"initialize", "notifications/initialized"} {
		for name, c := range map[string]struct {
			method string
			limit  int64
			within time.Duration
		}{
			"a call given up":        {"tools/call", 0, 3 * time.Second},
			"a call at its limit":    {"tools/call", 5, 3 * time.Second},
			"a list nobody gives up": {"tools/list", 0, 30 * time.Second},
		} {
			t.Run(stuck+", "+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var mu sync.Mutex
					var heard bytes.Buffer
					begun, down, whole := 0, false, map[string]bool{}
					relay := mcphttp.New(mcphttp.Server{URL: "http://mcp.example.com", CallLimitSeconds: c.limit}, &http.Client{Transport: carrier(func(q *http.Request) (*http.Response, error) {
						var a struct {
							Method string
							ID     json.RawMessage
						}
						if q.Body != nil {
							body, _ := io.ReadAll(q.Body)
							_ = json.Unmarshal(body, &a)
						}
						mu.Lock()
						defer mu.Unlock()
						in := q.Header.Get("Mcp-Session-Id")
						answer := func(status int, text string) (*http.Response, error) {
							return &http.Response{StatusCode: status, Request: q, Body: io.NopCloser(strings.NewReader(text)),
								Header: http.Header{"Content-Type": {"application/json"}, "Mcp-Session-Id": {fmt.Sprintf("s-%d", begun)}}}, nil
						}
						if a.Method == "initialize" {
							begun++
						}
						// Until that is cut it takes no cancel either, so nothing may wait for one.
						if first := !down && begun == 2 && a.Method == stuck; first || down && a.Method == "notifications/cancelled" {
							down = true
							mu.Unlock()
							<-q.Context().Done()
							mu.Lock()
							if first {
								down = false
							}
							return nil, q.Context().Err()
						}
						switch {
						case q.Method == http.MethodGet:
							return answer(http.StatusMethodNotAllowed, "")
						case a.Method == "initialize":
							return answer(http.StatusOK, agreed)
						case a.Method == "notifications/initialized":
							whole[in] = true
							return answer(http.StatusAccepted, "")
						case in == "s-1":
							if trace := httptrace.ContextClientTrace(q.Context()); trace != nil {
								trace.WroteRequest(httptrace.WroteRequestInfo{}) // so its cancel goes out
							}
							return answer(http.StatusNotFound, "")
						case !whole[in]:
							t.Errorf("%s was said in %s, which is half begun", a.Method, in)
							return answer(http.StatusBadRequest, "")
						case a.Method == "tools/call":
							return answer(http.StatusOK, `{"jsonrpc":"2.0","id":`+string(a.ID)+`,"result":{}}`)
						}
						return answer(http.StatusAccepted, "")
					})}, func(mcphttp.Outcome) {})
					in, out := io.Pipe()
					done := make(chan error, 1)
					go func() { done <- relay.Run(t.Context(), in, &heard) }()
					say := func(line string) {
						_, _ = io.WriteString(out, line+"\n")
						synctest.Wait()
					}
					say(hello)
					say(ready)
					say(`{"jsonrpc":"2.0","method":"notifications/roots/list_changed"}`)
					say(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":6}}`)
					mu.Lock()
					if begun != 1 {
						t.Errorf("a message nobody waits for began session %d", begun)
					}
					mu.Unlock()
					say(`{"jsonrpc":"2.0","id":7,"method":"` + c.method + `"}`)
					time.Sleep(3 * time.Second)
					say(`{"jsonrpc":"2.0","id":8,"method":"tools/call"}`)
					if name == "a call given up" {
						say(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`)
					}
					time.Sleep(c.within)
					synctest.Wait()
					waited := `"id":8,"result"`
					if name == "a list nobody gives up" {
						waited = `"id":8,"error":{"code":-32603,"message":"the MCP server gave no answer: it ended the session and did not begin another in time"}`
					}
					if !strings.Contains(heard.String(), waited) {
						t.Errorf("the call that waited has no answer: heard\n%s\nwant %s", heard.String(), waited)
					}
					say(`{"jsonrpc":"2.0","id":9,"method":"tools/call"}`)
					_ = out.Close()
					if err := <-done; err != nil {
						t.Error(err)
					}
					if !strings.Contains(heard.String(), `"id":9,"result"`) {
						t.Errorf("the next call has no answer: heard\n%s", heard.String())
					}
				})
			})
		}
	}
}

// A HARNESS THAT READS NO MORE HOLDS THE END for two seconds, no longer.
//
// Mutation: wait for every message to be written.
func TestAnUnreadAnswerHoldsNoEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		relay := mcphttp.New(mcphttp.Server{URL: "http://mcp.example.com"}, &http.Client{Transport: carrier(func(q *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Request: q, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":7,"result":{}}`))}, nil
		})}, func(mcphttp.Outcome) {})
		in, out := io.Pipe()
		unread, says := io.Pipe()
		done := make(chan error, 1)
		go func() { done <- relay.Run(t.Context(), in, says) }()
		_, _ = io.WriteString(out, `{"jsonrpc":"2.0","id":7,"method":"tools/call"}`+"\n")
		synctest.Wait()
		began := time.Now()
		_ = out.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if held := time.Since(began); held != 2*time.Second {
			t.Errorf("the end was held for %v, want 2s", held)
		}
		_ = unread.Close()
	})
}

// A CANCEL GOES OUT BEFORE THE SESSION ENDS, however soon after it the harness
// closes its end or the helper is told to stop; one the server never takes
// holds the end for two seconds, no longer, and a call nobody cancelled for none.
func TestACancelGoesOutBeforeTheEnd(t *testing.T) {
	for _, c := range []struct {
		name   string
		takes  time.Duration
		signal bool
		late   bool
		silent bool
		want   []string
		held   time.Duration
	}{
		{name: "its input closed", takes: time.Second, want: []string{"cancel", "end"}, held: time.Second},
		{name: "told to stop", takes: time.Second, signal: true, want: []string{"cancel", "end"}, held: time.Second},
		{name: "written as it was told to stop", takes: time.Second, signal: true, late: true, want: []string{"cancel", "end"}, held: time.Second},
		{name: "never taken", takes: time.Hour, held: 2 * time.Second},
		{name: "nothing waiting", silent: true, want: []string{"end"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				var seen []string
				note := func(what string) { mu.Lock(); defer mu.Unlock(); seen = append(seen, what) }
				relay := mcphttp.New(mcphttp.Server{URL: "http://mcp.example.com"}, &http.Client{Transport: carrier(func(q *http.Request) (*http.Response, error) {
					var body []byte
					if q.Body != nil {
						body, _ = io.ReadAll(q.Body)
					}
					answer := func(status int, text string) (*http.Response, error) {
						return &http.Response{StatusCode: status, Request: q, Body: io.NopCloser(strings.NewReader(text)),
							Header: http.Header{"Content-Type": {"application/json"}, "Mcp-Session-Id": {"s-1"}}}, nil
					}
					switch text := string(body); {
					case q.Method == http.MethodDelete:
						note("end")
						return answer(http.StatusNoContent, "")
					case strings.Contains(text, `"initialize"`):
						return answer(http.StatusOK, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`)
					case strings.Contains(text, "cancelled"):
						select {
						case <-time.After(c.takes):
							note("cancel")
							return answer(http.StatusAccepted, "")
						case <-q.Context().Done():
							return nil, q.Context().Err()
						}
					}
					httptrace.ContextClientTrace(q.Context()).WroteRequest(httptrace.WroteRequestInfo{})
					<-q.Context().Done()
					return nil, q.Context().Err()
				})}, func(mcphttp.Outcome) {})
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				in, out := io.Pipe()
				done := make(chan error, 1)
				go func() { done <- relay.Run(ctx, in, io.Discard) }()
				_, _ = io.WriteString(out, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`+"\n"+
					`{"jsonrpc":"2.0","id":7,"method":"tools/call"}`+"\n")
				cancel := func() {
					_, _ = io.WriteString(out, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`+"\n")
				}
				if !c.silent && !c.late {
					cancel()
				}
				synctest.Wait()
				began := time.Now()
				if c.signal {
					stop()
				} else {
					_ = out.Close()
				}
				if c.late {
					synctest.Wait()
					go cancel()
				}
				if err := <-done; err != nil {
					t.Error(err)
				}
				_ = out.Close()
				if !slices.Equal(seen, c.want) {
					t.Errorf("the server was told %q, want %q", seen, c.want)
				}
				if held := time.Since(began); held != c.held {
					t.Errorf("the end was held for %v, want %v", held, c.held)
				}
			})
		})
	}
}

// writes is a writer played by a function.
type writes func([]byte)

func (w writes) Write(p []byte) (int, error) { w(p); return len(p), nil }

// A CALL PAST THE LIMIT IS ANSWERED BY THE RELAY AND CANCELLED AT THE SERVER, once
// each: the answer says it may have been done, a later one of the server's is
// dropped, its request is let go, and the next call is answered in the same
// session. One answered just before the limit is answered as usual, and no
// other request has a limit.
func TestACallPastTheLimitIsAnsweredAndCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		var mu sync.Mutex
		var cancels, said []string
		held := false
		relay := mcphttp.New(mcphttp.Server{URL: "http://mcp.example.com", CallLimitSeconds: 3}, &http.Client{Transport: carrier(func(q *http.Request) (*http.Response, error) {
			if trace := httptrace.ContextClientTrace(q.Context()); trace != nil && trace.WroteRequest != nil {
				trace.WroteRequest(httptrace.WroteRequestInfo{})
			}
			answer := func(status int, text string) (*http.Response, error) {
				return &http.Response{StatusCode: status, Request: q, Body: io.NopCloser(strings.NewReader(text)),
					Header: http.Header{"Content-Type": {"application/json"}, "Mcp-Session-Id": {"s-1"}}}, nil
			}
			var m struct {
				ID     int    `json:"id"`
				Method string `json:"method"`
				Params struct {
					RequestID int `json:"requestId"`
				} `json:"params"`
			}
			if q.Method == http.MethodPost {
				_ = json.NewDecoder(q.Body).Decode(&m)
			}
			switch {
			case q.Method == http.MethodDelete:
				return answer(http.StatusNoContent, "")
			case m.Method == "initialize":
				return answer(http.StatusOK, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`)
			case q.Header.Get("Mcp-Session-Id") != "s-1":
				t.Errorf("%s %d is in no session", m.Method, m.ID)
			case m.Method == "notifications/cancelled":
				mu.Lock()
				defer mu.Unlock()
				cancels = append(cancels, fmt.Sprintf("%d after %v", m.Params.RequestID, time.Since(began)))
				return answer(http.StatusAccepted, "")
			}
			time.Sleep(map[int]time.Duration{7: 10 * time.Second, 8: 2900 * time.Millisecond, 9: 10 * time.Second}[m.ID])
			if m.ID == 7 {
				mu.Lock()
				defer mu.Unlock()
				held = q.Context().Err() == nil
			}
			return answer(http.StatusOK, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{}}`, m.ID))
		})}, func(mcphttp.Outcome) {})
		in, out := io.Pipe()
		done := make(chan error, 1)
		go func() {
			done <- relay.Run(t.Context(), in, writes(func(line []byte) {
				mu.Lock()
				defer mu.Unlock()
				said = append(said, fmt.Sprintf("%v %s", time.Since(began), bytes.TrimSpace(line)))
			}))
		}()
		_, _ = io.WriteString(out, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`+"\n"+
			`{"jsonrpc":"2.0","id":7,"method":"tools/call"}`+"\n"+
			`{"jsonrpc":"2.0","id":8,"method":"tools/call"}`+"\n"+
			`{"jsonrpc":"2.0","id":9,"method":"resources/read"}`+"\n")
		time.Sleep(5 * time.Second)
		_, _ = io.WriteString(out, `{"jsonrpc":"2.0","id":10,"method":"tools/call"}`+"\n")
		time.Sleep(time.Minute)
		_ = out.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if want := []string{"7 after 3s"}; !slices.Equal(cancels, want) {
			t.Errorf("the server was told to cancel %q, want %q", cancels, want)
		}
		if held {
			t.Error("the request of the call past the limit was held on to")
		}
		want := []string{
			`0s {"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`,
			`2.9s {"jsonrpc":"2.0","id":8,"result":{}}`,
			`3s {"jsonrpc":"2.0","id":7,"error":{"code":-32603,"message":"the MCP server gave no answer: none came within the call's time limit, ` +
				`so the call was cancelled, and the server may have done its work already"}}`,
			`5s {"jsonrpc":"2.0","id":10,"result":{}}`,
			`10s {"jsonrpc":"2.0","id":9,"result":{}}`,
		}
		if !slices.Equal(said, want) {
			t.Errorf("the harness was told\n%s\nwant\n%s", strings.Join(said, "\n"), strings.Join(want, "\n"))
		}
	})
}

// IN THE REVISION WITHOUT SESSIONS a cancelled call is a closed stream, and
// every request says in its headers what it is about.
func TestTheNewestRevisionSaysItInHeaders(t *testing.T) {
	const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}`
	closed, called := make(chan struct{}), make(chan http.Header, 1)
	h := relayTo(t, scripted(func(w http.ResponseWriter, q *http.Request, a asked) {
		switch a.method {
		case "tools/list":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"größe","inputSchema":{"type":"object","properties":{
				"where":{"type":"object","properties":{"region":{"type":"string","x-mcp-header":"Region"}}},
				"many":{"type":"integer","x-mcp-header":"Many"},"rest":true,"bad":{"type":"string","x-mcp-header":"no good"}}}}]}}`)
		case "tools/call":
			called <- a.header
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-q.Context().Done()
			close(closed)
		default:
			t.Errorf("the server got a %s %s", a.http, a.method)
		}
	}))
	h.say(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{` + meta + `}}`)
	h.hear()
	h.say(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"größe","arguments":{"where":{"region":" eu"},"many":12,"bad":"x"},` + meta + `}}`)
	got := <-called
	for name, want := range map[string]string{"Mcp-Method": "tools/call", "Mcp-Name": "=?base64?Z3LDtsOfZQ==?=", "Mcp-Param-Region": "=?base64?IGV1?=",
		"Mcp-Param-Many": "12", "Mcp-Protocol-Version": "2026-07-28", "Mcp-Session-Id": ""} {
		if got.Get(name) != want {
			t.Errorf("%s is %q, wanted %q", name, got.Get(name), want)
		}
	}
	h.say(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":3,` + meta + `}}`)
	<-closed
}

// AN ANSWER CUT IN THE MIDDLE is taken up after the last event the server
// numbered, and one that can't be is an error, never silence.
func TestAnAnswerCutShortIsTakenUpAgain(t *testing.T) {
	for _, c := range []struct{ name, first, want string }{
		{"numbered", "id: a1\nretry: 1\ndata: \n\nid: a2\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n", "result"},
		{"not numbered", "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n", "error"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := relayTo(t, scripted(func(w http.ResponseWriter, _ *http.Request, a asked) {
				if usual(w, a, "one") {
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if a.http == http.MethodGet {
					if after := a.header.Get("Last-Event-ID"); after != "a2" {
						t.Errorf("the stream was taken up after %q", after)
					}
					fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\ndata: \"id\":4,\"result\":{}}\n\n")
					return
				}
				fmt.Fprint(w, c.first)
			}))
			h.begin()
			h.say(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"x"}}`)
			if m := h.hear(); m["method"] != "notifications/progress" {
				t.Fatalf("heard %v first", m)
			}
			if m := h.hear(); m[c.want] == nil || m["id"] != 4.0 {
				t.Errorf("heard %v, wanted the call's %s", m, c.want)
			}
		})
	}
}

// AN EVENT CUT SHORT COUNTS FOR NOTHING, its id least of all: wherever in it the
// stream breaks, it is taken up after the event before, and the answer comes once.
//
// Mutation: hand on what came of the event, and its id skips the answer.
func TestAnEventCutShortCountsForNothing(t *testing.T) {
	const answer = `{"jsonrpc":"2.0","id":2,"result":{}}`
	const event = "id: e2\ndata: " + answer + "\n\n"
	for cut := range len(event) {
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			var after, said []string
			relay := mcphttp.New(mcphttp.Server{URL: "http://mcp.example.com"}, &http.Client{Transport: carrier(func(q *http.Request) (*http.Response, error) {
				body := io.Reader(strings.NewReader(event))
				if q.Method == http.MethodPost {
					body = io.MultiReader(strings.NewReader("id: e1\ndata: \n\n"+event[:cut]), iotest.ErrReader(io.ErrUnexpectedEOF))
				} else {
					mu.Lock()
					defer mu.Unlock()
					after = append(after, q.Header.Get("Last-Event-ID"))
				}
				return &http.Response{StatusCode: http.StatusOK, Request: q, Body: io.NopCloser(body),
					Header: http.Header{"Content-Type": {"text/event-stream"}}}, nil
			})}, func(mcphttp.Outcome) {})
			in, out := io.Pipe()
			done := make(chan error, 1)
			go func() {
				done <- relay.Run(t.Context(), in, writes(func(line []byte) {
					mu.Lock()
					defer mu.Unlock()
					said = append(said, string(bytes.TrimSpace(line)))
				}))
			}()
			_, _ = io.WriteString(out, `{"jsonrpc":"2.0","id":2,"method":"tools/call"}`+"\n")
			time.Sleep(time.Minute)
			_ = out.Close()
			if err := <-done; err != nil {
				t.Error(err)
			}
			if !slices.Equal(after, []string{"e1"}) || !slices.Equal(said, []string{answer}) {
				t.Errorf("cut after %q: the stream was taken up after %q and the harness told %q", event[:cut], after, said)
			}
		})
	}
}

// NOTHING GOES AHEAD OF THE SESSION: what the harness writes behind the two
// messages that begin it reaches the server after both, in it.
//
// Mutations, each red: send a call at once; send a message that wants no answer at once.
func TestLaterMessagesWaitForTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var seen []string
		relay := mcphttp.New(mcphttp.Server{URL: "http://mcp.example.com"}, &http.Client{Transport: carrier(func(q *http.Request) (*http.Response, error) {
			var m struct {
				Method string `json:"method"`
			}
			if q.Body != nil {
				_ = json.NewDecoder(q.Body).Decode(&m)
			}
			text, status := "", http.StatusAccepted
			switch m.Method {
			case "":
				status = http.StatusMethodNotAllowed
			case "initialize":
				time.Sleep(time.Second)
				text, status = agreed, http.StatusOK
			case "notifications/initialized":
				time.Sleep(time.Second)
			case "tools/call":
				text, status = `{"jsonrpc":"2.0","id":2,"result":{}}`, http.StatusOK
			}
			if m.Method != "" {
				mu.Lock()
				defer mu.Unlock()
				seen = append(seen, m.Method+" "+q.Header.Get("Mcp-Session-Id"))
			}
			return &http.Response{StatusCode: status, Request: q, Body: io.NopCloser(strings.NewReader(text)),
				Header: http.Header{"Content-Type": {"application/json"}, "Mcp-Session-Id": {"s-1"}}}, nil
		})}, func(mcphttp.Outcome) {})
		in, out := io.Pipe()
		done := make(chan error, 1)
		go func() { done <- relay.Run(t.Context(), in, io.Discard) }()
		_, _ = io.WriteString(out, hello+"\n"+ready+"\n"+`{"jsonrpc":"2.0","method":"notifications/roots/list_changed"}`+"\n"+
			`{"jsonrpc":"2.0","id":2,"method":"tools/call"}`+"\n")
		time.Sleep(time.Minute)
		_ = out.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if len(seen) > 2 {
			slices.Sort(seen[2:]) // those two go side by side
		}
		if want := []string{"initialize ", "notifications/initialized s-1", "notifications/roots/list_changed s-1", "tools/call s-1"}; !slices.Equal(seen, want) {
			t.Errorf("the server got %q, want %q", seen, want)
		}
	})
}

// A STOP AND THE END OF THE HARNESS'S INPUT ARE HEARD whatever the server leaves
// unanswered, and hold the end for what has to go out alone; a stop with a call
// open reads for 50 ms more what the harness wrote before it.
//
// Mutation: send the first message in the loop that reads, and the first case never ends.
func TestTheEndIsHeardWhateverIsUnanswered(t *testing.T) {
	const first, second, note, call, standing, rest, again, goodbye = "the first message", "the second message", "a note", "a call",
		"the standing stream", "the rest of an answer", "a session begun again", "the goodbye"
	for what, held := range map[string]time.Duration{first: 0, second: 2 * time.Second, note: 2 * time.Second, call: 0, standing: 0,
		rest: 0, again: 0, goodbye: 2 * time.Second} {
		for _, signal := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, told to stop %v", what, signal), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var begun, hung atomic.Int32
					relay := mcphttp.New(mcphttp.Server{URL: "http://mcp.example.com"}, &http.Client{Transport: carrier(func(q *http.Request) (*http.Response, error) {
						var body []byte
						if q.Body != nil {
							body, _ = io.ReadAll(q.Body)
						}
						text, kind, status, is := "", "application/json", http.StatusOK, call
						switch {
						case q.Method == http.MethodDelete:
							is = goodbye
						case q.Method == http.MethodGet && q.Header.Get("Last-Event-ID") != "":
							is = rest
						case q.Method == http.MethodGet:
							is, status = standing, http.StatusMethodNotAllowed
						case bytes.Contains(body, []byte(`"initialize"`)):
							is, text = first, agreed
							if begun.Add(1) > 1 {
								is = again
							}
						case bytes.Contains(body, []byte("notifications/initialized")):
							is = second
						case bytes.Contains(body, []byte("notifications/roots")):
							is = note
						case what == rest:
							text, kind = "id: e1\ndata: \n\n", "text/event-stream"
						case what == again:
							status = http.StatusNotFound
						default:
							text = `{"jsonrpc":"2.0","id":2,"result":{}}`
						}
						if is == what {
							hung.Add(1)
							<-q.Context().Done()
							return nil, q.Context().Err()
						}
						return &http.Response{StatusCode: status, Request: q, Body: io.NopCloser(strings.NewReader(text)),
							Header: http.Header{"Content-Type": {kind}, "Mcp-Session-Id": {"s-1"}}}, nil
					})}, func(mcphttp.Outcome) {})
					ctx, stop := context.WithCancel(t.Context())
					defer stop()
					in, out := io.Pipe()
					done := make(chan error, 1)
					go func() { done <- relay.Run(ctx, in, io.Discard) }()
					_, _ = io.WriteString(out, hello+"\n")
					if what != first {
						_, _ = io.WriteString(out, ready+"\n"+`{"jsonrpc":"2.0","method":"notifications/roots/list_changed"}`+"\n"+
							`{"jsonrpc":"2.0","id":2,"method":"tools/call"}`+"\n")
					}
					time.Sleep(10 * time.Second) // less than a session has to begin again
					began := time.Now()
					if signal {
						stop()
					} else {
						_ = out.Close()
					}
					if err := <-done; err != nil {
						t.Error(err)
					}
					_ = out.Close()
					held := held
					if signal && slices.Contains([]string{second, call, rest, again}, what) {
						held += 50 * time.Millisecond
					}
					if took := time.Since(began); took != held || hung.Load() != 1 {
						t.Errorf("the end came after %v, want %v, with %d left unanswered", took, held, hung.Load())
					}
				})
			})
		}
	}
}

// THE STANDING STREAM IS TAKEN UP AGAIN as the server states, however often it
// closes with nothing said, and at once where it was closed for its age alone.
//
// Mutation: forget the stated wait once it was used, or count an old stream as a failed one.
func TestTheStandingStreamIsTakenUpAgain(t *testing.T) {
	for name, c := range map[string]struct {
		says string
		open time.Duration
		want []time.Duration
	}{
		"as the server states":  {"retry: 5000\ndata: {}\n\n", 0, []time.Duration{5 * time.Second, 5 * time.Second, 5 * time.Second, 5 * time.Second}},
		"closed for its age":    {"", time.Minute, []time.Duration{61 * time.Second, 61 * time.Second, 61 * time.Second, 61 * time.Second}},
		"closed at every start": {"", 0, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var opened []time.Time
				enough := make(chan struct{})
				relay := mcphttp.New(mcphttp.Server{URL: "http://mcp.example.com"}, &http.Client{Transport: carrier(func(q *http.Request) (*http.Response, error) {
					answer := &http.Response{StatusCode: http.StatusOK, Request: q, Header: http.Header{"Content-Type": {"application/json"}}}
					said := agreed
					if q.Method == http.MethodGet {
						answer.Header.Set("Content-Type", "text/event-stream")
						said = ""
						if opened = append(opened, time.Now()); len(opened) == 1 {
							said = c.says
						}
						if len(opened) == 5 {
							close(enough)
						}
						if len(opened) >= 5 {
							<-q.Context().Done()
							return nil, q.Context().Err()
						}
						time.Sleep(c.open)
					}
					answer.Body = io.NopCloser(strings.NewReader(said))
					return answer, nil
				})}, func(mcphttp.Outcome) {})
				in, out := io.Pipe()
				done := make(chan error, 1)
				go func() { done <- relay.Run(t.Context(), in, io.Discard) }()
				_, _ = io.WriteString(out, hello+"\n"+ready+"\n")
				<-enough
				_ = out.Close()
				if err := <-done; err != nil {
					t.Error(err)
				}
				var gaps []time.Duration
				for i := range c.want {
					gaps = append(gaps, opened[i+1].Sub(opened[i]))
				}
				if !slices.Equal(gaps, c.want) {
					t.Errorf("the stream was opened again after %v, want %v", gaps, c.want)
				}
			})
		})
	}
}

// A SERVER THAT FORGOT THE SESSION gets the first two messages again and the
// one it refused, and the harness hears that one's answer alone.
func TestAForgottenSessionIsBegunAgain(t *testing.T) {
	var mu sync.Mutex
	begun, first := 0, true
	var heard []string
	h := relayTo(t, scripted(func(w http.ResponseWriter, _ *http.Request, a asked) {
		mu.Lock()
		defer mu.Unlock()
		if a.method == "initialize" {
			begun++
			if a.header.Get("Mcp-Session-Id") != "" {
				t.Error("a session was begun in another's name")
			}
		}
		if a.http == http.MethodPost {
			heard = append(heard, a.method+a.header.Get("Mcp-Session-Id"))
		}
		if usual(w, a, fmt.Sprint(" session", begun)[1:]) {
			return
		}
		if first {
			first = false
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"jsonrpc":"2.0","id":5,"result":{}}`)
	}))
	h.begin()
	h.say(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"x"}}`)
	if m := h.hear(); m["id"] != 5.0 || m["result"] == nil {
		t.Errorf("heard %v, wanted the call's answer", m)
	}
	h.end()
	mu.Lock()
	defer mu.Unlock()
	want := "initialize notifications/initializedsession1 tools/callsession1 initialize notifications/initializedsession2 tools/callsession2"
	if got := strings.Join(heard, " "); got != want {
		t.Errorf("the server heard\n%s\nwanted\n%s", got, want)
	}
}

// A SERVER THAT REFUSES TO BEGIN THE SESSION AGAIN leaves each call that needed it, and
// each that waited behind it, with one answer, which says so without the server's own
// words, meant for the beginning. The next call begins it anew.
//
// Mutation: take what the beginning was refused with for the call's answer.
func TestACallWhoseNewSessionIsRefusedIsAnswered(t *testing.T) {
	const why = `{"jsonrpc":"2.0","id":1,"error":{"code":-1,"message":"no, ` + madeUp + `"}}`
	for name, c := range map[string]struct {
		status     int
		body, said string
	}{
		"by its status":            {http.StatusServiceUnavailable, "", ": it answered 503 Service Unavailable"},
		"with an error":            {http.StatusBadRequest, why, ": it answered 400 Bad Request"},
		"with an error, no id":     {http.StatusUnauthorized, strings.Replace(why, `"id":1,`, "", 1), ": it answered 401 Unauthorized"},
		"with an error for answer": {http.StatusOK, why, ""},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var heard bytes.Buffer
				var mu sync.Mutex
				begun, up, refuse := 0, false, make(chan struct{})
				relay := mcphttp.New(mcphttp.Server{URL: "http://mcp.example.com"}, &http.Client{Transport: carrier(func(q *http.Request) (*http.Response, error) {
					var a struct {
						Method string
						ID     json.RawMessage
					}
					if q.Body != nil {
						_ = json.NewDecoder(q.Body).Decode(&a)
					}
					mu.Lock()
					defer mu.Unlock()
					if a.Method == "initialize" {
						if begun++; begun == 2 { // until both calls wait
							mu.Unlock()
							<-refuse
							mu.Lock()
						}
					}
					status, text := http.StatusAccepted, ""
					switch in := q.Header.Get("Mcp-Session-Id"); {
					case q.Method == http.MethodGet:
						status = http.StatusMethodNotAllowed
					case a.Method == "initialize" && begun > 1 && !up:
						status, text = c.status, c.body
					case a.Method == "initialize":
						status, text = http.StatusOK, agreed
					case a.Method == "tools/call" && in == "s-1":
						status = http.StatusNotFound
					case a.Method == "tools/call":
						status, text = http.StatusOK, `{"jsonrpc":"2.0","id":`+string(a.ID)+`,"result":{}}`
					}
					return &http.Response{StatusCode: status, Request: q, Body: io.NopCloser(strings.NewReader(text)),
						Header: http.Header{"Content-Type": {"application/json"}, "Mcp-Session-Id": {fmt.Sprintf("s-%d", begun)}}}, nil
				})}, func(mcphttp.Outcome) {})
				in, out := io.Pipe()
				done := make(chan error, 1)
				go func() { done <- relay.Run(t.Context(), in, &heard) }()
				say := func(line string) string {
					heard.Reset()
					_, _ = io.WriteString(out, line+"\n")
					synctest.Wait()
					return heard.String()
				}
				say(hello)
				say(ready)
				say(`{"jsonrpc":"2.0","id":5,"method":"tools/call"}`)
				if got := say(`{"jsonrpc":"2.0","id":6,"method":"tools/call"}`); got != "" {
					t.Errorf("heard %q before the server refused", got)
				}
				close(refuse)
				synctest.Wait()
				got := heard.String()
				for _, id := range []string{"5", "6"} {
					if strings.Count(got, `"id":`+id+`,"error"`) != 1 {
						t.Errorf("call %s has not one answer: heard\n%s", id, got)
					}
				}
				if strings.Count(got, "\n") != 2 || strings.Count(got, "refused to begin another"+c.said+`"`) != 2 || strings.Contains(got, madeUp) {
					t.Errorf("heard\n%s\nwanted twice that no other session was begun%s", got, c.said)
				}
				mu.Lock()
				up = true
				mu.Unlock()
				if got = say(`{"jsonrpc":"2.0","id":7,"method":"tools/call"}`); !strings.Contains(got, `"id":7,"result"`) {
					t.Errorf("the next call heard %q, wanted its answer", got)
				}
				_ = out.Close()
				if err := <-done; err != nil {
					t.Error(err)
				}
			})
		})
	}
}

// HOW A START WENT is told by its kind, and the harness hears an error for
// each, with no value of the company's in it.
func TestAStartThatFailsIsTold(t *testing.T) {
	refusing := func(status int, body string) http.Handler {
		return scripted(func(w http.ResponseWriter, _ *http.Request, _ asked) {
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		})
	}
	for _, c := range []struct {
		name    string
		handler http.Handler
		want    mcphttp.Outcome
	}{
		{"no sign-in", refusing(http.StatusUnauthorized, "who are you, "+madeUp), mcphttp.SignedOut},
		{"no sign-in, in a message", refusing(http.StatusForbidden, `{"jsonrpc":"2.0","id":null,"error":{"code":-1,"message":"no"}}`), mcphttp.SignedOut},
		{"a fault", refusing(http.StatusInternalServerError, ""), mcphttp.Refused},
		{"an error for an answer", refusing(http.StatusOK, `{"jsonrpc":"2.0","id":1,"error":{"code":-1,"message":"no"}}`), mcphttp.Refused},
		{"nobody there", nil, mcphttp.Unreachable},
		{"there", scripted(func(w http.ResponseWriter, _ *http.Request, a asked) { usual(w, a, "") }), mcphttp.Reached},
	} {
		t.Run(c.name, func(t *testing.T) {
			var h *harness
			if c.handler == nil {
				gone := httptest.NewServer(http.NotFoundHandler())
				url := gone.URL + "/s/" + madeUp
				gone.Close()
				h = relayAt(t, gone, url)
			} else {
				h = relayTo(t, c.handler)
			}
			h.say(hello)
			if m := h.hear(); (m["error"] == nil) != (c.want == mcphttp.Reached) || m["id"] != 1.0 {
				t.Errorf("heard %v", m)
			}
			h.end()
			if told := h.told(); !slices.Equal(told, []mcphttp.Outcome{mcphttp.Unanswered, c.want}) {
				t.Errorf("told %q, wanted %q once it was", told, c.want)
			}
		})
	}
}

// A START NOBODY ANSWERS IS TOLD AS THAT FROM ITS FIRST MOMENT, in either revision's beginning: a harness that waits no longer may end
// the relay with nothing more to say. One refused and begun in the older way is told by that.
//
// Mutations, each red: tell it at the end alone; tell it of an initialize alone.
func TestAStartNobodyAnswersIsTold(t *testing.T) {
	const discover = `{"jsonrpc":"2.0","id":0,"method":"server/discover"}`
	for name, c := range map[string]struct {
		says []string
		want []mcphttp.Outcome
	}{
		"initialize":             {[]string{hello}, []mcphttp.Outcome{mcphttp.Unanswered}},
		"discover":               {[]string{discover}, []mcphttp.Outcome{mcphttp.Unanswered}},
		"the older way after it": {[]string{strings.Replace(discover, `"id":0`, `"id":9`, 1), hello}, []mcphttp.Outcome{mcphttp.Unanswered, mcphttp.Refused, mcphttp.Unanswered}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				var told []mcphttp.Outcome
				relay := mcphttp.New(mcphttp.Server{URL: "http://mcp.example.com"}, &http.Client{Transport: carrier(func(q *http.Request) (*http.Response, error) {
					if body, _ := io.ReadAll(q.Body); bytes.Contains(body, []byte(`"id":9`)) {
						return &http.Response{StatusCode: http.StatusNotFound, Request: q, Header: http.Header{}, Body: http.NoBody}, nil
					}
					<-q.Context().Done()
					return nil, q.Context().Err()
				})}, func(o mcphttp.Outcome) { mu.Lock(); defer mu.Unlock(); told = append(told, o) })
				in, out := io.Pipe()
				done := make(chan error, 1)
				go func() { done <- relay.Run(t.Context(), in, io.Discard) }()
				for _, line := range c.says {
					_, _ = io.WriteString(out, line+"\n")
					synctest.Wait()
				}
				mu.Lock()
				if !slices.Equal(told, c.want) {
					t.Errorf("told %q with the harness waiting, want %q", told, c.want)
				}
				mu.Unlock()
				_ = out.Close()
				if err := <-done; err != nil {
					t.Error(err)
				}
				if !slices.Equal(told, c.want) {
					t.Errorf("told %q once it left, want %q", told, c.want)
				}
			})
		})
	}
}

// A STREAM CUT SHORT IS TAKEN UP IN THE SESSION IT BELONGS TO: the new one's own beginning in that, and a call's of the session before
// in the one before, whichever the relay is in by then.
//
// Mutations, each red: take either up in the session the relay is in.
func TestAStreamIsTakenUpInItsOwnSession(t *testing.T) {
	var mu sync.Mutex
	begun, resumed := 0, map[string]string{}
	again := make(chan struct{})
	h := relayTo(t, scripted(func(w http.ResponseWriter, q *http.Request, a asked) {
		mu.Lock()
		if a.method == "initialize" {
			begun++
		}
		nth, in, after := begun, a.header.Get("Mcp-Session-Id"), a.header.Get("Last-Event-ID")
		if a.http == http.MethodGet && after != "" {
			resumed[after] = in
		}
		mu.Unlock()
		stream := func(text string) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, text)
			w.(http.Flusher).Flush()
		}
		switch {
		case a.method == "initialize" && nth == 2:
			w.Header().Set("Mcp-Session-Id", "two")
			stream("id: begin\nretry: 1\ndata: \n\n")
		case after == "begin":
			stream("data: " + agreed + "\n\n")
		case after == "call":
			stream(`data: {"jsonrpc":"2.0","id":5,"result":{}}` + "\n\n")
		case usual(w, a, "one"):
		case a.id == "5":
			stream("id: call\nretry: 1\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n")
			select {
			case <-again:
			case <-q.Context().Done():
			}
		case in == "one":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{}}`, a.id)
		}
	}))
	h.begin()
	h.say(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"x"}}`)
	if m := h.hear(); m["method"] != "notifications/progress" {
		t.Fatalf("heard %v first", m)
	}
	h.say(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"x"}}`)
	if m := h.hear(); m["id"] != 6.0 || m["result"] == nil {
		t.Errorf("heard %v, wanted the answer of the call that began another session", m)
	}
	close(again)
	if m := h.hear(); m["id"] != 5.0 || m["result"] == nil {
		t.Errorf("heard %v, wanted the answer that was cut short", m)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := map[string]string{"begin": "two", "call": "one"}; !maps.Equal(resumed, want) {
		t.Errorf("the streams were taken up in %v, want %v", resumed, want)
	}
}

// HOW A START WENT IS TOLD though the harness leaves as it hears the refusal.
//
// Mutation: tell nothing once the relay is ending.
func TestAStartIsToldThoughTheHarnessLeaves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var told []mcphttp.Outcome
		relay := mcphttp.New(mcphttp.Server{URL: "http://mcp.example.com"}, &http.Client{Transport: carrier(func(q *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusUnauthorized, Request: q, Header: http.Header{},
				Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","error":{"code":-32001,"message":"no"}}`))}, nil
		})}, func(o mcphttp.Outcome) { told = append(told, o) })
		in, out := io.Pipe()
		done := make(chan error, 1)
		go func() {
			done <- relay.Run(t.Context(), in, writes(func([]byte) {
				_ = out.Close()
				time.Sleep(time.Second) // within what the end waits for a slow reader
			}))
		}()
		_, _ = io.WriteString(out, hello+"\n")
		if err := <-done; err != nil {
			t.Error(err)
		}
		if !slices.Equal(told, []mcphttp.Outcome{mcphttp.Unanswered, mcphttp.SignedOut}) {
			t.Errorf("told %q", told)
		}
	})
}

// A REDIRECT IS FOLLOWED WITHIN THE SERVER'S OWN ORIGIN ALONE, without the last
// address: nothing of a message goes to another one, which the error names.
//
// Mutations, each red: follow every redirect; leave the Referer in.
func TestARedirectStaysWithinTheServersOrigin(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("another origin got a message")
	}))
	t.Cleanup(other.Close)
	for _, c := range []struct {
		name, to string
		want     mcphttp.Outcome
	}{
		{"its own", "/moved", mcphttp.Reached},
		{"another", other.URL + "/s/" + madeUp + "?key=" + madeUp, mcphttp.Unreachable},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := relayTo(t, scripted(func(w http.ResponseWriter, q *http.Request, a asked) {
				if got := a.header.Get("X-Company-Key"); got != madeUp {
					t.Errorf("the server got the company's header as %q", got)
				}
				if got := a.header.Get("Referer"); got != "" {
					t.Errorf("the server was told the last address, %q", got)
				}
				if q.URL.Path != "/moved" {
					http.Redirect(w, q, c.to, http.StatusTemporaryRedirect)
					return
				}
				usual(w, a, "")
			}))
			h.say(hello)
			m := h.hear()
			if c.want == mcphttp.Reached && m["result"] == nil {
				t.Errorf("heard %v", m)
			}
			if c.want != mcphttp.Reached && !strings.Contains(fmt.Sprint(m["error"]), "redirects to "+other.URL+",") {
				t.Errorf("heard %v, which doesn't name %s", m, other.URL)
			}
			h.end()
			if told := h.told(); !slices.Equal(told, []mcphttp.Outcome{mcphttp.Unanswered, c.want}) {
				t.Errorf("told %q, wanted %q once it was", told, c.want)
			}
		})
	}
}
