package sandbox_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/boxproto"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// hostileToken is the engine's token in the hostile service's tests: a quote,
// a slash and a plus, so a quoted, JSON-escaped or URL-escaped echo of it is
// not its raw spelling.
const hostileToken = `sk-box+/=q"t0k3n`

// hostileOwner is the node the hostile service's tests make boxes under.
const hostileOwner = "acme/node-a"

// hostileService answers every request as its mode says, each mode putting the
// token into a field a service controls; "good" answers as the protocol does,
// so a test can hold a box before the service turns.
type hostileService struct {
	mu   sync.Mutex
	mode string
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
			jt + `}]}`
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(boxproto.HeaderFileSize, tok)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
	case "redirect":
		w.Header().Set("Location", "https://user:"+tok+"@"+strings.NewReplacer(`"`, "", "/", "", "+", "",
			"=", "").Replace(tok)+".example.com/"+tok+"?t="+tok+"#"+tok)
		w.WriteHeader(http.StatusFound)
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
}

// hostileCall is one exported call of the backend or of its box: what it
// answered, as text a test can search, and its error.
type hostileCall func(ctx context.Context, backend *sandbox.BoxService, box sandbox.Sandbox) (string, error)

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
		_, err := s.Create(ctx, sandbox.Spec{Placement: sandbox.Remote, TurnID: "t-2"})
		return "", err
	},
	"Connect": func(ctx context.Context, s *sandbox.BoxService, _ sandbox.Sandbox) (string, error) {
		_, err := s.Connect(ctx, "b-1")
		return "", err
	},
	"Attach": func(ctx context.Context, s *sandbox.BoxService, _ sandbox.Sandbox) (string, error) {
		_, err := s.Attach(ctx, "b-1")
		return "", err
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

// NO WORD A SERVICE CHOOSES CARRIES THE TOKEN OUT. Whatever field a hostile
// service puts the engine's token in (its status line, a header line with or
// without a colon, a redirect's user, host, path and query, a refusal's code,
// kind and message, a plain body, an answer's versions, ids, states, home,
// turn and check), no error, listing or probe detail of any exported call
// carries it, in any spelling, and every error is one bounded line.
// Mutation: return any call's error unbounded, or echo a service's field
// into a sentence, and its row goes red.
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
	forms := tokenSpellings(hostileToken)
	carries := func(text string) string {
		for _, form := range forms {
			if strings.Contains(text, form) {
				return form
			}
		}
		return ""
	}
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
				t.Errorf("%s, %s: its answer carries the token as %q: %s", mode, name, form, said)
			}
			if err == nil {
				continue
			}
			text := err.Error()
			if form := carries(text); form != "" {
				t.Errorf("%s, %s: its error carries the token as %q: %s", mode, name, form, text)
			}
			if len(text) > 1<<10+3 || strings.ContainsAny(text, "\n\r\t\x00") {
				t.Errorf("%s, %s: its error is not one bounded line (%d bytes): %q", mode, name, len(text), text)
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

// tokenSpellings are the ways a text may spell tok: as it is, quoted by Go,
// escaped as JSON, and escaped into a URL.
func tokenSpellings(tok string) []string {
	quoted := strconv.Quote(tok)
	escaped, _ := json.Marshal(tok)
	return []string{tok, quoted[1 : len(quoted)-1], string(escaped[1 : len(escaped)-1]),
		strings.ReplaceAll(strings.ReplaceAll(tok, "/", "%2F"), "+", "%2B")}
}

// A SERVICE'S VERSIONS AND CODE ARE NAMED FROM THE PROTOCOL'S WORDS ALONE: no
// version, only unnameable ones, more than eight, and a code this build does
// not know each read as this build can say them.
func TestAServicesVersionsAndCodeAreSaidInTheProtocolsWords(t *testing.T) {
	t.Parallel()
	nine := []string{"v2", "v3", "v4", "v5", "v6", "v7", "v8", "v9", "v10", "v11"}
	for name, tc := range map[string]struct {
		route, body string
		status      int
		says        string
		never       string
	}{
		"no version": {boxproto.RouteService, `{"versions":[]}`, http.StatusOK, "speaks no version", ""},
		"only unnameable versions": {boxproto.RouteService, `{"versions":["x y","z"]}`, http.StatusOK,
			"speaks 2 versions this build cannot name", "x y"},
		"more than eight versions": {boxproto.RouteService, `{"versions":["` + strings.Join(nine, `","`) + `"]}`,
			http.StatusOK, "v2, v3, v4, v5, v6, v7, v8, v9 and 2 more this build cannot name", "v10"},
		"an unknown code": {boxproto.RouteService, `{"error":{"code":"brand_new_code","message":"no"}}`,
			http.StatusTeapot, "an unknown code", "brand_new_code"},
	} {
		f := newRemote(t, "acme/node-a", on(tc.route, refusing(tc.status, tc.body)))
		err := f.backend.Service(t.Context())
		if err == nil || !strings.Contains(err.Error(), tc.says) || (tc.never != "" && strings.Contains(err.Error(), tc.never)) {
			t.Errorf("%s: %v, want it to say %q and never %q", name, err, tc.says, tc.never)
		}
	}
}
