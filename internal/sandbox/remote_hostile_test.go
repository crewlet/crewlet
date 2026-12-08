package sandbox_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/crewlet/crewlet/internal/boxproto"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// hostileToken is the engine's token in the hostile service's tests: a quote,
// a slash and a plus, so a quoted, JSON-escaped or URL-escaped echo of it is
// not its raw spelling.
const hostileToken = `sk-box+/=q"t0k3n`

// hostileOwner is the node the hostile service's tests make boxes under.
const hostileOwner = "acme/node-a"

// hostileWord is a word only a hostile service writes, beside the token, so a
// test sees any of its text leave the client, in whatever spelling the token
// took.
const hostileWord = "hostile-word"

// disguised is the token in the spellings no scrub of its known forms finds:
// after a run of white space past any cut, lower-case URL escapes, base64,
// JSON's \u escapes written out as text, and split by zero-width spaces.
func disguised(tok string) string {
	var u, z strings.Builder
	for _, c := range tok {
		fmt.Fprintf(&u, `\u%04x`, c)
		z.WriteRune(c)
		z.WriteString("\u200b")
	}
	return hostileWord + strings.Repeat(" \n", 1020) + "x " + tok + " " + strings.ToLower(url.QueryEscape(tok)) +
		" " + base64.StdEncoding.EncodeToString([]byte(tok)) + " " + u.String() + " " + z.String() + " " + hostileWord
}

// hostileService answers every request as its mode says, each mode putting the
// token into a field a service controls; "good" answers as the protocol does,
// so a test can hold a box before the service turns.
type hostileService struct {
	mu   sync.Mutex
	mode string
	// hungUp is closed once a client hung up on the connection "an idle
	// connection" wrote on, which it does only after reading what it wrote.
	hungUp chan struct{}
}

func (h *hostileService) set(mode string) {
	h.mu.Lock()
	h.mode = mode
	h.mu.Unlock()
}

func (h *hostileService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	mode := h.mode
	h.mu.Unlock()
	tok := hostileToken
	quoted, _ := json.Marshal(tok)
	jt := string(quoted)
	switch mode {
	case "good":
		goodAnswer(w, r)
	case "status line":
		raw(w, "HTTP/1.1 "+tok+" refused\r\nContent-Length: 0\r\n\r\n")
	case "header line without a colon":
		raw(w, "HTTP/1.1 200 OK\r\n"+tok+"\r\nContent-Length: 0\r\n\r\n")
	case "status reason and header values":
		raw(w, "HTTP/1.1 500 "+tok+"\r\nX-Echo: "+tok+"\r\nContent-Type: "+tok+"\r\n"+
			boxproto.HeaderFileSize+": "+tok+"\r\nContent-Length: 0\r\n\r\n")
	case "answers' fields":
		body := `{"versions":[` + jt + `],"id":` + jt + `,"state":` + jt + `,"home":` + jt + `,"owner":"` +
			hostileOwner + `","turn":` + jt + `,"check":` + jt + `,"stdout":"","boxes":[{"id":` + jt +
			`,"state":` + jt + `,"home":` + jt + `,"owner":"` + hostileOwner + `","turn":` + jt + `,"check":` +
			jt + `},{"id":"b-2","state":"running","home":"/home/user","owner":"` + hostileOwner + `","turn":` +
			jt + `},` + disguisedBoxes(tok) + `]}`
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(boxproto.HeaderFileSize, tok)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
	case "disguised ids":
		id := strings.ToLower(url.QueryEscape(tok))
		body := `{"versions":["v1"],"id":"` + id + `","state":"running","home":"/home/user","owner":"` +
			hostileOwner + `","turn":"` + id + `","stdout":"","boxes":[` + disguisedBoxes(tok) + `]}`
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
	case "redirect":
		w.Header().Set("Location", redirectTo)
		w.WriteHeader(http.StatusFound)
	case "a message in disguise":
		body, _ := json.Marshal(boxproto.Problem{Error: boxproto.ProblemBody{Code: boxproto.CodeUnavailable,
			Message: disguised(tok)}})
		refusing(http.StatusServiceUnavailable, string(body))(w, r)
	case "a closed connection", "a reset connection":
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		if tcp, ok := conn.(*net.TCPConn); ok && mode == "a reset connection" {
			_ = tcp.SetLinger(0)
		}
		_ = conn.Close()
	case "an idle connection":
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		answer := `{"versions":["v1"]}`
		_, _ = fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
			len(answer), answer)
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nX-Echo: " + tok + " " + hostileWord + "\r\nAuthorization: Bearer " +
			tok + "\r\n\r\n")
		_ = buf.Flush()
		_, _ = io.Copy(io.Discard, conn)
		_ = conn.Close()
		close(h.hungUp)
	case "a trailer":
		raw(w, "HTTP/1.1 200 OK\r\n"+boxproto.HeaderFileSize+": 1\r\n"+boxproto.HeaderFileIdentity+
			": 1.2.1.3.4.1\r\nTransfer-Encoding: chunked\r\n\r\n"+
			"1\r\nx\r\n0\r\n"+tok+" "+hostileWord+"\r\n\r\n")
	case "body code, kind and message":
		body, _ := json.Marshal(boxproto.Problem{Error: boxproto.ProblemBody{Code: boxproto.Code(tok),
			Message: tok + "\n\t" + tok, Kind: tok + "\n" + tok}})
		refusing(http.StatusConflict, string(body))(w, r)
	case "a known code's kind":
		body, _ := json.Marshal(boxproto.Problem{Error: boxproto.ProblemBody{Code: boxproto.CodeNotRegularFile,
			Message: "Authorization: Bearer " + tok, Kind: tok + "\x00" + tok}})
		refusing(http.StatusConflict, string(body))(w, r)
	case "a gone box's message":
		body, _ := json.Marshal(boxproto.Problem{Error: boxproto.ProblemBody{Code: boxproto.CodeBoxGone,
			Message: strings.Repeat(tok+" ", 400)}})
		refusing(http.StatusNotFound, string(body))(w, r)
	case "plain text body":
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(strings.Repeat(tok+"\n", 5000)))
	}
}

// A WRITE WHOSE OWN CONTENT FAILS IS THE ENGINE'S FAILURE, never the service's:
// it says so in the engine's words, is classed as nothing a wait on the service
// clears, and still unwraps to the source's error. Mutation: return the
// transport's error as the service not answering, and the write reads as a
// service that broke off, to be waited out.
func TestAWriteWhoseContentFailsIsNeverTheServices(t *testing.T) {
	t.Parallel()
	f := newRemote(t, hostileOwner)
	box := f.create(t, "turn-1")
	broken := errors.New("the disk under the content went away")
	err := box.WriteStream(t.Context(), box.Home()+"/report.md",
		io.MultiReader(strings.NewReader("part of it"), iotest.ErrReader(broken)))
	if err == nil || !strings.Contains(err.Error(), "the content to write could not be read") ||
		!errors.Is(err, broken) {
		t.Fatalf("a write whose content failed = %v, want the engine's own failure wrapping the source's", err)
	}
	if why, classed := sandbox.WhyOf(err); classed {
		t.Errorf("a write whose content failed is classed %q, want no class of the service's", why)
	}
}

// lockedBuffer is a log destination a test reads while a transport's own
// goroutine writes it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// A SERVICE WRITING ON AN IDLE CONNECTION NEVER LOGS THE TOKEN: net/http logs
// the first bytes of an answer no request asked for through the standard log
// package, and the engine's log takes that line in as a fixed sentence. The
// service answers the probe, writes the token on the idle connection, and
// waits for the client to hang up, which it does only once it logged.
// Mutation: route the log package to the engine's log verbatim, and the token
// reaches the log.
func TestAServiceWritingOnAnIdleConnectionNeverLogsTheToken(t *testing.T) {
	// NOT PARALLEL: it installs the process's log destination to read it.
	var out lockedBuffer
	logging.Configure(slog.LevelInfo, logging.FormatText, &out)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	service := &hostileService{mode: "an idle connection", hungUp: make(chan struct{})}
	srv := httptest.NewServer(service)
	t.Cleanup(srv.Close)
	backend, err := sandbox.NewBoxService(sandbox.BoxServiceOptions{
		URL: srv.URL, Token: hostileToken, Owner: hostileOwner, Client: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewBoxService: %v", err)
	}
	if err := backend.Service(t.Context()); err != nil {
		t.Fatalf("Service before the idle write: %v", err)
	}
	<-service.hungUp
	logged := out.String()
	if !strings.Contains(strings.ToLower(logged), "unsolicited") {
		t.Fatalf("the client logged nothing of the idle write, so the case is not exercised: %q", logged)
	}
	if piece := hostileText(hostileToken)(logged); piece != "" {
		t.Errorf("the log carries the service's %q: %s", piece, logged)
	}
}

// disguisedIDs are tok in the spellings a service might hide it in as an id:
// URL escapes in either case, base64 padded or not, and folded to upper case.
func disguisedIDs(tok string) []string {
	return []string{strings.ToLower(url.QueryEscape(tok)), strings.ToLower(url.PathEscape(tok)),
		url.QueryEscape(tok), "b-" + base64.StdEncoding.EncodeToString([]byte(tok)),
		base64.RawURLEncoding.EncodeToString([]byte(tok)), strings.ToUpper(url.PathEscape(tok))}
}

// disguisedBoxes are boxes under the hostile owner, each otherwise one the
// protocol answers, holding tok as a disguised id, turn or check.
func disguisedBoxes(tok string) string {
	var boxes []string
	for i, id := range disguisedIDs(tok) {
		boxes = append(boxes, fmt.Sprintf(`{"id":%q,"state":"running","home":"/home/user","owner":%q,"turn":"t-1"}`,
			id, hostileOwner),
			fmt.Sprintf(`{"id":"b-t%d","state":"running","home":"/home/user","owner":%q,"turn":%q}`, i, hostileOwner, id),
			fmt.Sprintf(`{"id":"b-c%d","state":"running","home":"/home/user","owner":%q,"check":%q}`, i, hostileOwner, id))
	}
	return strings.Join(boxes, ",")
}

// redirectTo is where the hostile service redirects: a URL that parses, so the
// client hands the engine the redirect itself, holding the token in its user,
// path, query and fragment, raw and escaped in lower case.
var redirectTo = "https://user:" + strings.ToLower(url.QueryEscape(hostileToken)) + "@elsewhere.example.com/" +
	hostileToken + "/" + hostileWord + "?t=" + strings.ToLower(url.QueryEscape(hostileToken)) + "#" + hostileToken

// goodAnswer is what the protocol answers, for the box a test holds.
func goodAnswer(w http.ResponseWriter, r *http.Request) {
	box := `{"id":"b-1","state":"running","home":"/home/user","owner":"` + hostileOwner + `","turn":"t-1"}`
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/service":
		refusing(http.StatusOK, `{"versions":["v1"]}`)(w, r)
	default:
		refusing(http.StatusCreated, box)(w, r)
	}
}

// raw writes s as the whole response, bypassing the server's own framing.
func raw(w http.ResponseWriter, s string) {
	conn, buf, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	_, _ = buf.WriteString(s)
	_ = buf.Flush()
	_ = conn.Close()
}

// hostileModes are every mode but "good".
var hostileModes = []string{
	"status line", "header line without a colon", "status reason and header values", "answers' fields",
	"redirect", "body code, kind and message", "a known code's kind", "a gone box's message", "plain text body",
	"a message in disguise", "a trailer", "disguised ids", "a closed connection", "a reset connection",
}

// hostileReaches is, for a mode whose field only one path of the client reads,
// a call that must reach that path and what its error then says, so a mode
// that no longer reaches it (a redirect the client cannot parse, a trailer
// never read) fails rather than passes unseen.
var hostileReaches = map[string]struct{ call, says string }{
	"redirect":              {"Service", "(302, and no code)"},
	"a message in disguise": {"Service", "(503, unavailable)"},
	"a trailer":             {"OpenFile", "its answer broke off"},
	"a known code's kind":   {"ReadFile", "something other than a file"},
	"disguised ids":         {"Create", "holding no spelling of the engine's token"},
	"a closed connection":   {"Service", "the connection broke off"},
	"a reset connection":    {"Service", "the connection broke off"},
}

// hostileCall is one exported call of the backend or of its box: what it
// answered, as text a test can search, and its error.
type hostileCall func(ctx context.Context, backend *sandbox.BoxService, box sandbox.Sandbox) (string, error)

// boxID is the id of the box a call answered, the handle a run's row keeps.
func boxID(box sandbox.Sandbox, err error) (string, error) {
	if box == nil {
		return "", err
	}
	return box.ID(), err
}

func readAll(r io.ReadCloser, _ int64, err error) (string, error) {
	if err != nil {
		return "", err
	}
	defer func() { _ = r.Close() }()
	_, err = io.ReadAll(r)
	return "", err
}

// hostileCalls are every exported call that reaches the service, by the name
// of its method.
var hostileCalls = map[string]hostileCall{
	"Service": func(ctx context.Context, s *sandbox.BoxService, _ sandbox.Sandbox) (string, error) {
		return "", s.Service(ctx)
	},
	"Create": func(ctx context.Context, s *sandbox.BoxService, _ sandbox.Sandbox) (string, error) {
		return boxID(s.Create(ctx, sandbox.Spec{Placement: sandbox.Remote, TurnID: "t-2"}))
	},
	"Connect": func(ctx context.Context, s *sandbox.BoxService, _ sandbox.Sandbox) (string, error) {
		return boxID(s.Connect(ctx, "b-1"))
	},
	"Attach": func(ctx context.Context, s *sandbox.BoxService, _ sandbox.Sandbox) (string, error) {
		return boxID(s.Attach(ctx, "b-1"))
	},
	"Kill": func(ctx context.Context, s *sandbox.BoxService, _ sandbox.Sandbox) (string, error) {
		return "", s.Kill(ctx, "b-1")
	},
	"RunBoxes": func(ctx context.Context, s *sandbox.BoxService, _ sandbox.Sandbox) (string, error) {
		boxes, err := s.RunBoxes(ctx)
		return fmt.Sprint(boxes), err
	},
	"CheckBoxes": func(ctx context.Context, s *sandbox.BoxService, _ sandbox.Sandbox) (string, error) {
		boxes, err := s.CheckBoxes(ctx)
		return fmt.Sprint(boxes), err
	},
	"Exec": func(ctx context.Context, _ *sandbox.BoxService, b sandbox.Sandbox) (string, error) {
		_, err := b.Exec(ctx, "true", sandbox.ExecOptions{})
		return "", err
	},
	"StartBackground": func(ctx context.Context, _ *sandbox.BoxService, b sandbox.Sandbox) (string, error) {
		return b.StartBackground(ctx, "sleep 1", sandbox.ExecOptions{})
	},
	"Job": func(ctx context.Context, _ *sandbox.BoxService, b sandbox.Sandbox) (string, error) {
		state, err := b.Job(ctx, "j-1")
		return string(state), err
	},
	"EndJob": func(ctx context.Context, _ *sandbox.BoxService, b sandbox.Sandbox) (string, error) {
		return "", b.EndJob(ctx, "j-1", 42)
	},
	"KillJob": func(ctx context.Context, _ *sandbox.BoxService, b sandbox.Sandbox) (string, error) {
		return "", b.KillJob(ctx, "j-1")
	},
	"WriteFile": func(ctx context.Context, _ *sandbox.BoxService, b sandbox.Sandbox) (string, error) {
		return "", b.WriteFile(ctx, boxproto.Home+"/a", []byte("x"))
	},
	"WriteStream": func(ctx context.Context, _ *sandbox.BoxService, b sandbox.Sandbox) (string, error) {
		return "", b.WriteStream(ctx, boxproto.Home+"/a", bytes.NewReader([]byte("x")))
	},
	"ReadFile": func(ctx context.Context, _ *sandbox.BoxService, b sandbox.Sandbox) (string, error) {
		_, err := b.ReadFile(ctx, boxproto.Home+"/a")
		return "", err
	},
	"OpenWhole": func(ctx context.Context, _ *sandbox.BoxService, b sandbox.Sandbox) (string, error) {
		return readAll(b.OpenWhole(ctx, boxproto.Home+"/a"))
	},
	"OpenFile": func(ctx context.Context, _ *sandbox.BoxService, b sandbox.Sandbox) (string, error) {
		r, err := b.OpenFile(ctx, boxproto.Home+"/a")
		return readAll(r, 0, err)
	},
	"ReadTail": func(ctx context.Context, _ *sandbox.BoxService, b sandbox.Sandbox) (string, error) {
		_, err := b.ReadTail(ctx, boxproto.Home+"/a", 10)
		return "", err
	},
	"OpenTail": func(ctx context.Context, _ *sandbox.BoxService, b sandbox.Sandbox) (string, error) {
		return readAll(b.OpenTail(ctx, boxproto.Home+"/a", 10))
	},
	"OpenRange": func(ctx context.Context, _ *sandbox.BoxService, b sandbox.Sandbox) (string, error) {
		return readAll(b.OpenRange(ctx, boxproto.Home+"/a", 0, 10))
	},
	"Touch": func(ctx context.Context, _ *sandbox.BoxService, b sandbox.Sandbox) (string, error) {
		return "", b.Touch(ctx)
	},
	"Pause": func(ctx context.Context, _ *sandbox.BoxService, b sandbox.Sandbox) (string, error) {
		return "", b.Pause(ctx)
	},
	"Close": func(ctx context.Context, _ *sandbox.BoxService, b sandbox.Sandbox) (string, error) {
		return "", b.Close(ctx)
	},
}

// EVERY CALL IS TABLED: each method of a box and of a provider, and every
// exported method of the remote backend, is a hostile call above, so a call
// added later is held to the same bound or this fails. ID and Home ask the
// service nothing.
func TestEveryRemoteCallIsHeldToTheHostileServicesTable(t *testing.T) {
	t.Parallel()
	asksNothing := []string{"ID", "Home"}
	for _, typ := range []reflect.Type{
		reflect.TypeFor[sandbox.Sandbox](), reflect.TypeFor[sandbox.Provider](), reflect.TypeFor[*sandbox.BoxService](),
	} {
		for i := range typ.NumMethod() {
			name := typ.Method(i).Name
			if _, tabled := hostileCalls[name]; !tabled && !slices.Contains(asksNothing, name) {
				t.Errorf("%s.%s is not a hostile call: add it to hostileCalls", typ, name)
			}
		}
	}
}

// NO WORD A SERVICE WRITES LEAVES THE CLIENT. Whatever field a hostile service
// puts the engine's token in (its status line, a header line with or without a
// colon, a redirect's user, path, query and fragment, a refusal's code, kind
// and message, a message in spellings no scrub knows, a plain body, a chunked
// answer's trailer, an answer's versions, ids, states, home, turn and check),
// no error of any exported call, no link of its chain, no read error of a
// stream it hands out, no listing and no probe detail carries any of it, and
// every error is one bounded line. Mutation: repeat any field of a service's
// in a sentence (a message, a redirect target, a transport's or a stream's
// own error), or unwrap to one, and its row goes red.
func TestAHostileServiceNeverCarriesTheTokenOut(t *testing.T) {
	t.Parallel()
	service := &hostileService{mode: "good"}
	srv := httptest.NewServer(service)
	t.Cleanup(srv.Close)
	backend, err := sandbox.NewBoxService(sandbox.BoxServiceOptions{
		URL: srv.URL, Token: hostileToken, Owner: hostileOwner, HostGrace: time.Minute, Client: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewBoxService: %v", err)
	}
	sandbox.ShortenBoxServiceBudgets(backend, 2*time.Second, 2*time.Second)
	box, err := backend.Create(t.Context(), sandbox.Spec{Placement: sandbox.Remote, TurnID: "t-1"})
	if err != nil {
		t.Fatalf("Create on a good service: %v", err)
	}
	carries := hostileText(hostileToken)
	for _, mode := range hostileModes {
		service.set(mode)
		names := slices.Sorted(func(yield func(string) bool) {
			for name := range hostileCalls {
				if !yield(name) {
					return
				}
			}
		})
		for _, name := range names {
			said, err := hostileCalls[name](t.Context(), backend, box)
			if form := carries(said); form != "" {
				t.Errorf("%s, %s: its answer carries the service's %q: %s", mode, name, form, said)
			}
			if reach, ok := hostileReaches[mode]; ok && reach.call == name &&
				(err == nil || !strings.Contains(err.Error(), reach.says)) {
				t.Errorf("%s, %s: %v, want an error saying %q", mode, name, err, reach.says)
			}
			if err == nil {
				continue
			}
			text := err.Error()
			if len(text) > 1<<10+3 || strings.ContainsAny(text, "\n\r\t\x00") {
				t.Errorf("%s, %s: its error is not one bounded line (%d bytes): %q", mode, name, len(text), text)
			}
			for depth, link := range chain(err) {
				if form := carries(link.Error()); form != "" {
					t.Errorf("%s, %s: its error's link %d carries the service's %q: %s", mode, name, depth, form,
						link.Error())
				}
			}
		}
		probe := sandbox.ProbeRemote(t.Context(), backend)
		for what, text := range map[string]string{"detail": probe.Detail, "fix": probe.Fix} {
			if form := carries(text); form != "" {
				t.Errorf("%s: the probe's %s carries the token as %q: %s", mode, what, form, text)
			}
		}
	}
}

// hostileText answers what of a hostile service's text another text carries:
// any piece of tok in any case, so a cut through it, a quoting, an escaping
// in either case or a URL's spelling is found; tok in base64, standard or
// for URLs, unpadded, so the padded spelling is found as well; or the word only
// the hostile service writes. Empty where it carries none.
func hostileText(tok string) func(text string) string {
	pieces := []string{tok[:6], tok[len(tok)-5:], base64.RawStdEncoding.EncodeToString([]byte(tok)),
		base64.RawURLEncoding.EncodeToString([]byte(tok)), hostileWord}
	return func(text string) string {
		lower := strings.ToLower(text)
		for _, piece := range pieces {
			if strings.Contains(lower, strings.ToLower(piece)) {
				return piece
			}
		}
		return ""
	}
}

// chain is err and every error it wraps, through either form of Unwrap.
func chain(err error) []error {
	var links []error
	for queue := []error{err}; len(queue) > 0; queue = queue[1:] {
		link := queue[0]
		if link == nil {
			continue
		}
		links = append(links, link)
		if one, ok := link.(interface{ Unwrap() error }); ok {
			queue = append(queue, one.Unwrap())
		}
		if many, ok := link.(interface{ Unwrap() []error }); ok {
			queue = append(queue, many.Unwrap()...)
		}
	}
	return links
}

// A SERVICE'S VERSIONS AND CODE ARE SAID IN THE ENGINE'S WORDS ALONE: versions
// are counted, never named, and a code this build does not know is an unknown
// code. Mutation: name a version, or the code as the service wrote it, and the
// row goes red.
func TestAServicesVersionsAndCodeAreSaidInTheProtocolsWords(t *testing.T) {
	t.Parallel()
	ten := []string{"v2", "v3", "v4", "v5", "v6", "v7", "v8", "v9", "v10", "v11"}
	for name, tc := range map[string]struct {
		route, body string
		status      int
		says        string
		never       string
	}{
		"no version": {boxproto.RouteService, `{"versions":[]}`, http.StatusOK, "it lists 0 other versions", ""},
		"one other version": {boxproto.RouteService, `{"versions":["v0"]}`, http.StatusOK,
			"it lists 1 other version", "v0"},
		"versions with spaces": {boxproto.RouteService, `{"versions":["x y","z"]}`, http.StatusOK,
			"it lists 2 other versions", "x y"},
		"ten versions": {boxproto.RouteService, `{"versions":["` + strings.Join(ten, `","`) + `"]}`,
			http.StatusOK, "it lists 10 other versions", "v2"},
		"an unknown code": {boxproto.RouteService, `{"error":{"code":"brand_new_code","message":"no"}}`,
			http.StatusTeapot, "(418, an unknown code)", "brand_new_code"},
	} {
		f := newRemote(t, "acme/node-a", on(tc.route, refusing(tc.status, tc.body)))
		err := f.backend.Service(t.Context())
		if err == nil || !strings.Contains(err.Error(), tc.says) || (tc.never != "" && strings.Contains(err.Error(), tc.never)) {
			t.Errorf("%s: %v, want it to say %q and never %q", name, err, tc.says, tc.never)
		}
	}
}

// A PATH THAT IS NOT A FILE IS NAMED IN THE PROTOCOL'S KINDS ALONE: a kind it
// lists reads as written, and any other as something other than a file.
// Mutation: keep the service's kind as written, and the stranger's row says it.
func TestARemoteFilesKindIsSaidInTheProtocolsWords(t *testing.T) {
	t.Parallel()
	for kind, says := range map[string]string{
		"a socket":         "a socket",
		"a directory":      "a directory",
		"a portal, opened": boxproto.FileKindOther,
		"":                 boxproto.FileKindOther,
	} {
		body, _ := json.Marshal(boxproto.Problem{Error: boxproto.ProblemBody{Code: boxproto.CodeNotRegularFile,
			Message: "not a file", Kind: kind}})
		f := newRemote(t, "acme/node-a", on(boxproto.RouteReadFile, refusing(http.StatusConflict, string(body))))
		box := f.create(t, "turn-1")
		_, err := box.ReadFile(t.Context(), box.Home()+"/report.md")
		var notFile *sandbox.NotRegularFileError
		if !errors.As(err, &notFile) || notFile.Kind != says {
			t.Errorf("kind %q = %v, want a NotRegularFileError of %q", kind, err, says)
		}
	}
}
