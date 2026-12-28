package call

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/module"
)

// serving is a bench of the desk with servers of its own, one for each way that
// there is to sign in to it. It takes pairs of a text in their lines and what to write
// for it.
func serving(t *testing.T, replace ...string) (*bench, func(name, agent string) (Server, error)) {
	t.Helper()
	b := newBench(t)
	d, err := module.Parse([]byte(strings.Replace(desk, "auth:\n", strings.NewReplacer(replace...).Replace(`  servers:
    issued: {url: https://api.desk.example/mcp}
    query: {url: "https://api.desk.example/mcp?v=1", as: asked}
    ours: {url: "{company.url}/mcp", as: company}
    signed: {url: https://api.desk.example/mcp, as: signed}
auth:
`), 1)))
	if err != nil {
		t.Fatal(err)
	}
	b.Caller, err = New(Options{Definition: d, Connection: "desk", Stored: b.stored.get, HTTP: httpxtest.InProcess(t, b.vendor)})
	if err != nil {
		t.Fatal(err)
	}
	b.now, b.pause = b.clock.Now, b.clock.Wait
	return b, func(name, agent string) (Server, error) {
		i := slices.IndexFunc(d.Agent.Servers, func(s module.Server) bool { return s.Name == name })
		return b.Server(t.Context(), &d.Agent.Servers[i], agent)
	}
}

// post sends one message to s, as an MCP client does.
func post(t *testing.T, s Server) (status int, body string, err error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.Address(), bytes.NewReader([]byte(`{"id":1}`)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Mcp-Session-Id", "s-1")
	resp, err := s.RoundTrip(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	all, err := io.ReadAll(resp.Body)
	if req.Header.Get("Authorization") != "" {
		t.Error("the credential was put on the client's own request")
	}
	return resp.StatusCode, string(all), err
}

// EACH REQUEST TO A SERVER IS SIGNED AS THE DEFINITION SAYS, with the message
// and its headers as the client wrote them.
func TestAServersRequestsAreSignedAsTheDefinitionSays(t *testing.T) {
	b, server := serving(t)
	for name, want := range map[string]struct{ url, header, value string }{
		"issued": {"https://api.desk.example/mcp", "Authorization", "Bearer access-1"},
		"query":  {"https://api.desk.example/mcp?api_key=key-of-the-company&v=1", "", ""},
		"ours":   {"https://desk.internal:8443/base/mcp", "X-Api-Key", "key-of-the-company"},
	} {
		s, err := server(name, "ada")
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := post(t, s); err != nil {
			t.Fatal(err)
		}
		all := b.vendor.requests()
		got := all[len(all)-1]
		if got.url != want.url || got.body != `{"id":1}` || got.header.Get("Mcp-Session-Id") != "s-1" ||
			want.header != "" && !strings.HasPrefix(got.header.Get(want.header), strings.TrimSuffix(want.value, "1")) {
			t.Errorf("%s sends %+v, want %+v", name, got, want)
		}
	}
}

// A SERVER THAT A VENDOR RUNS FOR SOME CONNECTIONS ALONE is out of reach for the others,
// whose credential it has no business with. One address is one, however it is written.
func TestAServerIsForTheConnectionsThatItIsSaidToBeFor(t *testing.T) {
	b, server := serving(t, "issued: {url: https://api.desk.example/mcp}",
		"issued: {url: https://api.desk.example/mcp, only: {company.url: [https://DESK.example/, https://eu.desk.example]}}")
	for address, reaches := range map[string]bool{
		"https://desk.example": true, "https://desk.example/": true, "https://Desk.Example": true, "https://eu.desk.example": true,
		"http://desk.example": false, "https://desk.example/base": false, "https://desk.internal:8443/base/": false,
	} {
		b.stored.set("company.url", address)
		s, err := server("issued", "ada")
		if reaches && (err != nil || s.Address() != "https://api.desk.example/mcp") || !reaches && !errors.Is(err, ErrNotServed) {
			t.Errorf("a desk at %s has %q, %v", address, s.address, err)
		}
	}
	b.stored.set("company.url", nil)
	if _, err := server("issued", "ada"); !errors.Is(err, ErrNotServed) {
		t.Errorf("a desk that has no address yet: %v", err)
	}
	down := errors.New("the store did not answer")
	b.Caller.stored = func(context.Context, string, string) (any, bool, error) { return nil, false, down }
	if _, err := server("issued", "ada"); !errors.Is(err, down) || errors.Is(err, ErrNotServed) {
		t.Errorf("and one whose address could not be read: %v", err)
	}
}

// A CREDENTIAL THE ENGINE FETCHED IS RENEWED ONCE when the server refuses it,
// and one a person pasted is not sent twice.
func TestARefusedServerCredentialIsFetchedOnceMore(t *testing.T) {
	b, server := serving(t)
	b.vendor.answer = issuer("")
	s, err := server("issued", "ada")
	if err != nil {
		t.Fatal(err)
	}
	if status, _, err := post(t, s); err != nil || status != http.StatusOK {
		t.Fatalf("the first message: %d, %v", status, err)
	}
	// Another reader's fetch takes the last credential away.
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://api.desk.example/oauth/token", http.NoBody)
	if resp, err := b.public.Do(req); err != nil {
		t.Fatal(err)
	} else {
		_ = resp.Body.Close()
	}
	if status, _, err := post(t, s); err != nil || status != http.StatusOK || b.vendor.to("/oauth/token") != 3 {
		t.Errorf("a credential taken away: %d, %v, fetched %d times", status, err, b.vendor.to("/oauth/token"))
	}

	b.vendor.answer = func(w http.ResponseWriter, _ seen, _ int) { w.WriteHeader(http.StatusUnauthorized) }
	if s, err = server("ours", "ada"); err != nil {
		t.Fatal(err)
	}
	before := len(b.vendor.requests())
	if status, _, err := post(t, s); err != nil || status != http.StatusUnauthorized || len(b.vendor.requests()) != before+1 {
		t.Errorf("a pasted key that is refused: %d, %v, sent %d times", status, err, len(b.vendor.requests())-before)
	}
}

// NOTHING IS SIGNED FOR ANOTHER HOST, or for the same one without TLS, though
// the client asks for it.
func TestAServersCredentialGoesToItsOwnHostAlone(t *testing.T) {
	b, server := serving(t)
	s, err := server("query", "ada")
	if err != nil {
		t.Fatal(err)
	}
	for _, elsewhere := range []string{"https://elsewhere.example/mcp", "http://api.desk.example/mcp", "https://api.desk.example:8443/mcp"} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, elsewhere, strings.NewReader("{}"))
		if resp, err := s.RoundTrip(req); err == nil {
			_ = resp.Body.Close()
			t.Errorf("a request to %s was sent", elsewhere)
		}
	}
	if got := b.vendor.requests(); len(got) != 0 {
		t.Errorf("the vendor got %+v", got)
	}
}

// WHAT A SERVER SAYS OF THE CREDENTIAL IT WAS SENT IS TAKEN OUT, event by event:
// a stream is read as it comes, not once it ends.
func TestAServersAnswerHoldsNoCredential(t *testing.T) {
	b, server := serving(t)
	read := make(chan struct{})
	b.vendor.answer = func(w http.ResponseWriter, r seen, _ int) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"you\": %q}\n\n", r.header.Get("X-Api-Key"))
		w.(http.Flusher).Flush()
		<-read
		fmt.Fprint(w, "data: last")
	}
	s, err := server("ours", "ada")
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, s.Address(), http.NoBody)
	resp, err := s.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	first := make([]byte, 256)
	n, err := resp.Body.Read(first)
	if got := string(first[:n]); err != nil || got != "data: {\"you\": \"[withheld]\"}\n" {
		t.Errorf("the first event reads %q, %v", got, err)
	}
	close(read)
	if rest, err := io.ReadAll(resp.Body); err != nil || string(rest) != "\ndata: last" {
		t.Errorf("the rest reads %q, %v", rest, err)
	}
}

// TWO WAYS TO A SERVER ARE EQUAL WHILE THEY SIGN IN AS THE SAME: another agent,
// or something stored anew, is another session, and nothing is asked to know.
func TestAServerIsAnotherOnceItsCredentialIs(t *testing.T) {
	b, server := serving(t)
	at := func(name, agent string) Server {
		t.Helper()
		s, err := server(name, agent)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	first := at("issued", "ada")
	if first != at("issued", "ada") {
		t.Error("the same agent's way to the same server is another one")
	}
	if first == at("issued", "bob") {
		t.Error("two agents have one way to a server")
	}
	b.stored.set("agent.refresh", "refresh-replaced")
	if first == at("issued", "ada") {
		t.Error("a key replaced, which the credential is asked for with, left the way as it was")
	}
	company := at("ours", "ada")
	b.stored.set("company.url", "https://desk.internal:8443/moved")
	if company == at("ours", "ada") {
		t.Error("a server that moved is reached the way it was")
	}
	if n := len(b.vendor.requests()); n != 0 {
		t.Errorf("knowing that took %d requests", n)
	}
}

// AN AGENT FOR WHOM SOMETHING IS MISSING HAS NO SERVER, and what is missing is
// said; what a person may leave out is not.
func TestAServerWaitsForWhatItSignsInWith(t *testing.T) {
	b, server := serving(t)
	for name, place := range map[string]string{"issued": "agent.refresh", "ours": "company.url", "query": "company.key"} {
		had, _, _ := b.stored.get(t.Context(), "", place)
		b.stored.set(place, nil)
		_, err := server(name, "ada")
		if missing, ok := errors.AsType[*module.Missing](err); !ok || missing.Place != place {
			t.Errorf("%s without {%s}: %v", name, place, err)
		}
		b.stored.set(place, had)
		if _, err := server(name, "ada"); err != nil {
			t.Errorf("%s with all it needs: %v", name, err)
		}
	}
}

// WHAT EVERY CALL IS ABOUT GOES IN EACH MESSAGE THAT ASKS SOMETHING, and what a client says
// there itself stays. It is there before the whole is signed.
func TestAServersMetaIsInEachMessage(t *testing.T) {
	b, server := serving(t, "    signed: {url: https://api.desk.example/mcp, as: signed}", `    signed: {url: https://api.desk.example/mcp, as: signed, meta: {REGION: "eu for {agent.handle}", TEAM: "{company.org}"}}`,
		`mcp?v=1", as: asked}`, `mcp?v=1", as: asked, meta: {TEAM: "{company.org}"}}`)
	s, err := server("signed", "ada")
	if err != nil {
		t.Fatal(err)
	}
	for sent, want := range map[string]string{
		`{"id":12345678901234567890,"method":"tools/list"}`:               `{"id":12345678901234567890,"method":"tools/list","params":{"_meta":{"REGION":"eu for ada"}}}`,
		`{"method":"a","params":{"b":"<c>","_meta":{"progressToken":1}}}`: `{"method":"a","params":{"_meta":{"REGION":"eu for ada","progressToken":1},"b":"<c>"}}`,
		`{"method":"a","params":{"_meta":{"REGION":"us","TEAM":1}}}`:      `{"method":"a","params":{"_meta":{"REGION":"us","TEAM":1}}}`,
		`[{"method":"a"}, {"id":1,"result":{}}]`:                          `[{"method":"a","params":{"_meta":{"REGION":"eu for ada"}}},{"id":1,"result":{}}]`,
		`{"id":1, "result":{}}`:                                           `{"id":1, "result":{}}`, `{"method":"a","params":[1]}`: `{"method":"a","params":[1]}`,
		`not JSON`: `not JSON`, ``: ``,
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.Address(), strings.NewReader(sent))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := s.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if got := b.last(t).body; got != want {
			t.Errorf("%s went out as %s, want %s", sent, got, want)
		}
	}
	before, err := server("query", "ada") // whose request says nothing else of the company
	if err != nil {
		t.Fatal(err)
	}
	b.stored.set("company.org", "acme")
	if after, err := server("query", "ada"); err != nil || after == before {
		t.Errorf("another meta is the same way there: %v", err)
	}
	again, err := server("signed", "ada")
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, again.Address(), strings.NewReader(`{"method":"a"}`))
	if resp, err := again.RoundTrip(req); err == nil {
		_ = resp.Body.Close()
	}
	if got, want := b.last(t).body, `{"method":"a","params":{"_meta":{"REGION":"eu for ada","TEAM":"acme"}}}`; got != want {
		t.Errorf("once the company has one it goes out as %s, want %s", got, want)
	}
}
