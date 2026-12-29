package call

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module"
)

const tickets = "https://api.desk.example/v1/tickets"

// pass sends r as a program's, which may change something and hold any answer
// unless r says otherwise.
func (b *bench) pass(t *testing.T, r Passed) (*Answer, error) {
	t.Helper()
	if r.Writing == nil {
		r.Writing = func() error { return nil }
	}
	return b.Pass(t.Context(), r)
}

// TestAProgramsRequestIsSignedAndOtherwiseItsOwn holds what a vendor gets of a
// request the program wrote: what it wrote, what its auth adds, and nothing else.
func TestAProgramsRequestIsSignedAndOtherwiseItsOwn(t *testing.T) {
	jsonBody := http.Header{"Content-Type": {"application/json"}}
	for name, c := range map[string]struct {
		send   Passed
		url    string
		body   string
		header map[string]string
	}{
		"nobody's": {Passed{Method: "GET", URL: tickets + "?a=1&a=2", As: module.Nobody},
			tickets + "?a=1&a=2", "", map[string]string{"X-Api-Key": "", "Authorization": ""}},
		"by headers": {Passed{Method: "POST", URL: tickets, As: "company", Header: http.Header{"X-Own": {"a"}}, Body: []byte("\x00as it is")},
			tickets, "\x00as it is", map[string]string{"X-Api-Key": "key-of-the-company", "X-Own": "a", "Content-Type": "", "Accept": ""}},
		"with an agent's own": {Passed{Method: "GET", URL: tickets, As: "agent", Agent: "ada"},
			tickets, "", map[string]string{"Authorization": "Bearer access-1"}},
		"by a query": {Passed{Method: "GET", URL: tickets + "?a=1", As: "asked"},
			tickets + "?a=1&api_key=key-of-the-company", "", nil},
		"by a query of its own": {Passed{Method: "GET", URL: tickets, As: "asked"},
			tickets + "?api_key=key-of-the-company", "", nil},
		"in a JSON body": {Passed{Method: "POST", URL: tickets, As: "told", Header: jsonBody, Body: []byte(`{"id": 12345678901234567890, "text": "a <&> b"}`)},
			tickets, `{"id":12345678901234567890,"text":"a <&> b","token":"key-of-the-company"}`, map[string]string{"Content-Type": "application/json"}},
		"as the only member": {Passed{Method: "POST", URL: tickets, As: "told"},
			tickets, `{"token":"key-of-the-company"}`, nil},
		"in a form": {Passed{Method: "POST", URL: tickets, As: "trade", Agent: "ada", Body: []byte("a=1&a=2")},
			tickets, "a=1&a=2&refresh_token=refresh-of-an-agent", map[string]string{"Authorization": "Basic a2V5LW9mLXRoZS1jb21wYW55Og=="}},
		"to the company's own": {Passed{Method: "GET", URL: "https://desk.internal:8443/api/me", As: "company"},
			"https://desk.internal:8443/api/me", "", map[string]string{"X-Api-Key": "key-of-the-company"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			answer, err := b.pass(t, c.send)
			if err != nil {
				t.Fatal(err)
			}
			if answer.Status != http.StatusOK || answer.Outcome != module.Yes || !strings.Contains(answer.Body, "12345678901234567890") {
				t.Errorf("the answer is %+v", answer)
			}
			all := b.vendor.requests()
			got := all[len(all)-1]
			if got.method != c.send.Method || got.url != c.url || got.body != c.body {
				t.Errorf("the vendor got %s %s with %q\nand should get %s %s with %q", got.method, got.url, got.body, c.send.Method, c.url, c.body)
			}
			if got.header.Get("User-Agent") != userAgent {
				t.Errorf("it goes out as %q", got.header.Get("User-Agent"))
			}
			for name, want := range c.header {
				if got.header.Get(name) != want {
					t.Errorf("%s is %q, want %q", name, got.header.Get(name), want)
				}
			}
		})
	}
}

// TestWhatAProgramMayNotSendStaysHere holds each request the engine refuses to
// send, and that whoever wrote the program is told why.
func TestWhatAProgramMayNotSendStaysHere(t *testing.T) {
	for name, c := range map[string]struct {
		send Passed
		want string
	}{
		"as nobody known":        {Passed{Method: "GET", URL: tickets, As: "admin"}, `goes out as "admin", and may go out as "agent", "asked"`},
		"as nobody named":        {Passed{Method: "GET", URL: tickets}, `goes out as "", and may go out as`},
		"for no agent":           {Passed{Method: "GET", URL: tickets, As: "agent"}, "names no agent"},
		"a header of the engine": {Passed{Method: "GET", URL: tickets, As: "company", Header: http.Header{"Host": {"other.example"}}}, `"Host" is a header the engine writes itself`},
		"no header's name":       {Passed{Method: "GET", URL: tickets, As: "company", Header: http.Header{"a b": {"x"}}}, `"a b" is no name for a header`},
		"a header of two lines":  {Passed{Method: "GET", URL: tickets, As: "company", Header: http.Header{"X-Note": {"a\r\nX-Other: b"}}}, "X-Note holds a line break"},
		"the auth's header":      {Passed{Method: "GET", URL: tickets, As: "company", Header: http.Header{"X-Api-Key": {"own"}}}, `writes "X-Api-Key" itself, which "company" adds`},
		"basic's header":         {Passed{Method: "GET", URL: tickets, As: "basic", Header: http.Header{"Authorization": {"own"}}}, `writes "Authorization" itself`},
		"the auth's query":       {Passed{Method: "GET", URL: tickets + "?api_key=own", As: "asked"}, `writes "api_key" itself`},
		"the auth's member":      {Passed{Method: "POST", URL: tickets, As: "told", Body: []byte(`{"token":null}`)}, `writes "token" itself`},
		"the auth's field":       {Passed{Method: "POST", URL: tickets, As: "trade", Agent: "ada", Body: []byte("refresh_token=")}, `writes "refresh_token" itself`},
		"no object to add to":    {Passed{Method: "POST", URL: tickets, As: "told", Body: []byte(`["a"]`)}, "adds to a JSON object, and its body is none"},
		"more after the object":  {Passed{Method: "POST", URL: tickets, As: "told", Body: []byte(`{} {}`)}, "adds to a JSON object, and its body is none"},
		"no form to add to":      {Passed{Method: "POST", URL: tickets, As: "trade", Agent: "ada", Body: []byte("a=%zz")}, "adds to a form, and its body is none"},
		"no body to add to":      {Passed{Method: "GET", URL: tickets, As: "told"}, "adds to a body, and a GET has none"},
		"no address":             {Passed{Method: "GET", URL: "https://a b/", As: "company"}, "the address is none"},
		"a path alone":           {Passed{Method: "GET", URL: "/v1/tickets", As: "company"}, "must be a host, a path and a query"},
		"an address with a user": {Passed{Method: "GET", URL: "https://a:b@api.desk.example/", As: "company"}, "must be a host, a path and a query"},
		"an address with a mark": {Passed{Method: "GET", URL: tickets + "#a", As: "company"}, "must be a host, a path and a query"},
		"another host":           {Passed{Method: "GET", URL: "https://elsewhere.example/", As: module.Nobody}, "may not send anything to https://elsewhere.example"},
		"without TLS":            {Passed{Method: "GET", URL: "http://api.desk.example/", As: "company"}, "may not send anything to http://api.desk.example"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			answer, err := b.pass(t, c.send)
			no, ok := errors.AsType[*Unsent](err)
			if !ok || answer != nil || !strings.Contains(no.Why, c.want) {
				t.Errorf("it says %v, %v; want %q", answer, err, c.want)
			}
			if got := b.vendor.requests(); len(got) != 0 {
				t.Errorf("the vendor got %+v", got)
			}
		})
	}
	b := newBench(t)
	b.stored.set("company.key", nil)
	_, err := b.pass(t, Passed{Method: "GET", URL: tickets, As: "company"})
	if missing, ok := errors.AsType[*module.Missing](err); !ok || missing.Place != "company.key" || len(b.vendor.requests()) != 0 {
		t.Errorf("a request without its key says %v", err)
	}
}

// TestAProgramHearsWhateverTheVendorSaid holds that a no is an answer for the
// program too, with the sense the definition makes of it, once the engine has tried
// what is safe to try.
func TestAProgramHearsWhateverTheVendorSaid(t *testing.T) {
	for name, c := range map[string]struct {
		method string
		status int
		header http.Header
		want   module.Outcome
		tries  int
	}{
		"no key":              {"GET", 401, nil, module.Refused, 1},
		"not allowed":         {"GET", 403, nil, module.Forbidden, 1},
		"not there":           {"GET", 404, nil, module.Gone, 1},
		"a mistake":           {"POST", 400, nil, module.Wrong, 1},
		"a failure of a read": {"GET", 500, nil, module.Down, 1 + len(pauses)},
		"one of a write":      {"POST", 500, nil, module.Down, 1},
		"busy, by its header": {"POST", 403, http.Header{"X-Left": {"0"}}, module.Busy, 4},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.vendor.answer = func(w http.ResponseWriter, _ seen, n int) {
				for name, all := range c.header {
					w.Header()[name] = all
				}
				w.WriteHeader(c.status)
				fmt.Fprintf(w, `{"error":{"message":"no"},"try":%d}`, n)
			}
			answer, err := b.pass(t, Passed{Method: c.method, URL: tickets, As: "company"})
			if err != nil {
				t.Fatal(err)
			}
			tries := len(b.vendor.requests())
			if answer.Status != c.status || answer.Outcome != c.want || answer.Body != fmt.Sprintf(`{"error":{"message":"no"},"try":%d}`, tries) {
				t.Errorf("the program hears %+v after %d tries", answer, tries)
			}
			if tries != c.tries {
				t.Errorf("it was sent %d times, want %d", tries, c.tries)
			}
		})
	}
}

// TestAProgramsWriteIsAskedAboutFirst holds that nothing which may change something
// leaves before its caller has allowed it.
func TestAProgramsWriteIsAskedAboutFirst(t *testing.T) {
	b := newBench(t)
	asked, no := 0, errors.New("this only looks")
	writing := func() error { asked++; return no }
	if _, err := b.pass(t, Passed{Method: "POST", URL: tickets, As: "company", Writing: writing}); !errors.Is(err, no) || asked != 1 {
		t.Errorf("a write says %v, after %d questions", err, asked)
	}
	if got := b.vendor.requests(); len(got) != 0 {
		t.Errorf("the vendor got %+v", got)
	}
	if _, err := b.pass(t, Passed{Method: "GET", URL: tickets, As: "company", Writing: writing}); err != nil || asked != 1 {
		t.Errorf("a read says %v, after %d questions", err, asked)
	}
}

// TestAProgramNeverReadsTheKeyOfItsRequest holds that a vendor which repeats what it
// got hands the program none of it.
func TestAProgramNeverReadsTheKeyOfItsRequest(t *testing.T) {
	b := newBench(t)
	b.vendor.answer = func(w http.ResponseWriter, r seen, _ int) {
		w.Header().Set("X-Echo", r.header.Get("X-Api-Key"))
		w.WriteHeader(http.StatusTeapot)
		fmt.Fprintf(w, "you sent %s", r.header.Get("X-Api-Key"))
	}
	answer, err := b.pass(t, Passed{Method: "GET", URL: tickets, As: "company"})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Body != "you sent [withheld]" || answer.Header.Get("X-Echo") != "[withheld]" {
		t.Errorf("the program reads %q and %q", answer.Body, answer.Header)
	}
}

// TestAnAnswerIsReadForAsLongAsThereIsRoom holds that the caller decides how much of
// an answer is held, and is told that the request went out all the same.
func TestAnAnswerIsReadForAsLongAsThereIsRoom(t *testing.T) {
	full := errors.New("there is no more room")
	for method, unsure := range map[string]bool{"GET": false, "POST": true} {
		b := newBench(t)
		b.vendor.answer = func(w http.ResponseWriter, _ seen, _ int) { fmt.Fprint(w, strings.Repeat("a", 100_000)) }
		most := 0
		_, err := b.pass(t, Passed{Method: method, URL: tickets, As: "company", Room: func(bytes int) error {
			if most = max(most, bytes); bytes > 50_000 {
				return full
			}
			return nil
		}})
		failed := failure(t, err)
		if !errors.Is(err, full) || failed.Unsure != unsure || failed.Outcome != module.Wrong || most > 100_000 {
			t.Errorf("%s: it says %v, after %d bytes", method, err, most)
		}
		if got := failed.Error(); !strings.HasPrefix(got, method+" "+tickets+": 200: there is no more room") {
			t.Errorf("%s: it reads %q", method, got)
		}
		if tries := len(b.vendor.requests()); tries != 1 {
			t.Errorf("%s: it was sent %d times, and is as long each time", method, tries)
		}
	}
}

// WHAT A PROGRAM PLANNED IS SHOWN AS IT IS SENT, but for what signs it, and to show it
// sends nothing. A body nobody can read is told by its digest, which is another for every
// other body.
func TestAPlannedRequestIsShownAsItIsSent(t *testing.T) {
	jsonBody := http.Header{"Content-Type": {"application/json"}}
	for name, c := range map[string]struct {
		send Passed
		own  bool
	}{
		"by headers":     {Passed{Method: "POST", URL: tickets + "?a=1&a=2", As: "company", Header: http.Header{"X-Own": {"a"}}, Body: []byte("a <&> b")}, false},
		"as an agent":    {Passed{Method: "DELETE", URL: tickets, As: "agent", Agent: "ada"}, true},
		"in a JSON body": {Passed{Method: "POST", URL: tickets, As: "told", Header: jsonBody, Body: []byte(`{"id":1}`)}, false},
	} {
		b := newBench(t)
		shown, err := b.Show(t.Context(), c.send)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := b.vendor.requests(); len(got) != 0 {
			t.Errorf("to show %s sent %+v", name, got)
		}
		if shown.Method != c.send.Method || shown.Address != c.send.URL || shown.Body != string(c.send.Body) || shown.As != c.send.As || shown.Own != c.own ||
			len(shown.Header) != len(c.send.Header) {
			t.Errorf("%s is shown as %+v", name, shown)
		}
		answer, err := b.Make(t.Context(), c.send)
		if err != nil || answer.Status != http.StatusOK || answer.Doc.Body == nil {
			t.Fatalf("%s: %+v, %v", name, answer, err)
		}
		all := b.vendor.requests()
		if sent := all[len(all)-1]; sent.method != shown.Method || sent.url != shown.Address {
			t.Errorf("%s is shown as %s %s, and sent as %s %s", name, shown.Method, shown.Address, sent.method, sent.url)
		}
	}
	b := newBench(t)
	bytes := func(body string) string {
		shown, err := b.Show(t.Context(), Passed{Method: "POST", URL: tickets, As: "company", Body: []byte(body)})
		if err != nil {
			t.Fatal(err)
		}
		return shown.Body
	}
	if a := bytes("\xff\x00"); !strings.Contains(a, "2 bytes that are no text") || a == bytes("\xff\x01") {
		t.Errorf("a body that is no text is shown as %q", a)
	}
	for name, r := range map[string]Passed{
		"to another host":     {Method: "POST", URL: "https://elsewhere.example/", As: "company"},
		"with no such auth":   {Method: "POST", URL: tickets, As: "admin"},
		"a body it can't add": {Method: "POST", URL: tickets, As: "told", Body: []byte(`["a"]`)},
	} {
		if shown, err := b.Show(t.Context(), r); err == nil {
			t.Errorf("a request %s, which is never sent, is shown as %+v", name, shown)
		}
	}
}

// A NO TO WHAT WAS PLANNED IS THE ENGINE'S TO READ, as it is with a request of the file's:
// nobody passes for done, and one that may have been done says so.
func TestANoToAPlannedRequestIsAnError(t *testing.T) {
	for status, want := range map[int]struct {
		outcome module.Outcome
		unsure  bool
	}{400: {module.Wrong, false}, 401: {module.Refused, false}, 404: {module.Gone, false}, 500: {module.Down, true}} {
		b := newBench(t)
		b.vendor.answer = func(w http.ResponseWriter, _ seen, _ int) { w.WriteHeader(status) }
		answer, err := b.Make(t.Context(), Passed{Method: "POST", URL: tickets, As: "company"})
		no, ok := errors.AsType[*Error](err)
		if !ok || answer != nil || no.Outcome != want.outcome || no.Unsure != want.unsure || no.Status != status {
			t.Errorf("a %d comes to %+v, %v", status, answer, err)
		}
		if n := len(b.vendor.requests()); n != 1 {
			t.Errorf("a %d was asked for %d times", status, n)
		}
	}
}

// WHAT A PLAN WRITES IS A WRITE, though the file lists its like under program.reads: a picture
// that a plan uploads may be there after a 503, and would be published twice.
//
// Mutation: go by the definition's word for a planned request too.
func TestAPlannedRequestIsSentOnceWhateverTheFileReads(t *testing.T) {
	upload := Passed{Method: "POST", URL: bucket + "/a/search", As: "bucket"}
	down := func(w http.ResponseWriter, _ seen, _ int) { w.WriteHeader(http.StatusServiceUnavailable) }
	b := signing(t)
	b.vendor.answer = down
	if _, err := b.Make(t.Context(), upload); !failure(t, err).Unsure || len(b.vendor.requests()) != 1 {
		t.Errorf("it went out %d times and says %v, and may have been done the first time", len(b.vendor.requests()), err)
	}

	b = signing(t)
	b.goSilent(t)
	if _, err := b.Make(t.Context(), upload); !failure(t, err).Unsure || len(b.clock.waits) != 0 {
		t.Errorf("without an answer it says %v after the waits %v, and may have been done", err, b.clock.waits)
	}

	b = signing(t)
	b.vendor.answer = down
	if _, err := b.pass(t, upload); err != nil || len(b.vendor.requests()) != 3 {
		t.Errorf("the program's own such request, which reads, went out %d times: %v", len(b.vendor.requests()), err)
	}
}

// TestAnAddressIsLoggedAsItsAskerSays holds that what stands in an address and is as good
// as a password is neither in the node's log nor in the words of a request that failed or
// was held back here, whoever signs it, while the vendor gets all of it.
func TestAnAddressIsLoggedAsItsAskerSays(t *testing.T) {
	var logs strings.Builder
	logging.Configure(slog.LevelDebug, logging.FormatJSON, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	b := newBench(t)
	b.vendor.answer = func(w http.ResponseWriter, _ seen, _ int) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	}
	const whole = tickets + "/the-code?again=the-code"
	quiet := func(address string) string { return strings.ReplaceAll(address, "the-code", "[withheld]") }
	for i, as := range []string{module.Nobody, "company"} {
		for _, what := range []string{"sent", "held back, since the vendor asked to wait"} {
			_, err := b.Make(t.Context(), Passed{Method: "POST", URL: whole, As: as, Quiet: quiet})
			if got := failure(t, err).Address; got != tickets+"/[withheld]" {
				t.Errorf("as %s, %s: it is told as %s", as, what, got)
			}
			if got := b.vendor.requests(); len(got) != i+1 || got[i].url != whole {
				t.Errorf("as %s, %s: the vendor got %+v", as, what, got)
			}
		}
	}
	if got := logs.String(); strings.Contains(got, "the-code") || strings.Count(got, tickets+"/[withheld]") != 2 {
		t.Errorf("the log has\n%s", got)
	}
}
