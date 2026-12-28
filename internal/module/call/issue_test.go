package call

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// cloud is a made-up one whose credential takes three steps, each signed with what
// the last one brought: a passport, a broker's two values and a session's three.
const cloud = `
format: 1
name: cloud
version: 1.0.0
title: Acme Cloud
summary: A cloud nobody runs.
category: cloud
hosts: [sign.cloud.example, api.cloud.example]
agent:
  settings:
    key: {kind: secret, label: Key}
  keeps:
    passport:
      secret: true
      issued: {post: https://sign.cloud.example/passport, as: own, value: passport, expires: ends}
    broker:
      secret: true
      issued: {post: https://sign.cloud.example/broker, as: passport, parts: {id: id, secret: secret}, expires: ends}
    session:
      secret: true
      issued:
        post: https://sign.cloud.example/session
        as: broker
        parts: {id: key.id, secret: key.secret, token: key.token}
        expires: key.ends
auth:
  own: {headers: {X-Key: "{agent.key}"}}
  passport: {headers: {Authorization: "Bearer {agent.passport}"}}
  broker: {headers: {X-Id: "{agent.broker.id}", X-Secret: "{agent.broker.secret}"}}
  agent: {headers: {X-Id: "{agent.session.id}", X-Secret: "{agent.session.secret}", X-Token: "{agent.session.token}"}}
answers:
  gone: {status: 400, when: {code: NoSuchAccount}}
  says: message
tools:
  read: {about: Read the things there are., get: https://api.cloud.example/v1/things}
`

// signs is the cloud at the other end. Each step gives what it is asked for to
// who comes with the LAST that the step before gave, and to nobody else.
type signs struct {
	mu    sync.Mutex
	given map[string]int
	lives map[string]time.Duration

	// turned is a step that answers with says and gives nothing.
	turned string
	says   func(http.ResponseWriter)
}

func (s *signs) last(step, part string) string {
	return fmt.Sprintf("%s-%s-%d", step, part, s.given[step])
}

func (s *signs) answer(w http.ResponseWriter, r seen, _ int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	step := r.url[strings.LastIndex(r.url, "/")+1:]
	if step == s.turned {
		s.says(w)
		return
	}
	comes := func(with string) bool {
		return r.header.Get("X-Id") == s.last(with, "id") && r.header.Get("X-Secret") == s.last(with, "secret")
	}
	switch {
	case step == "passport" && strings.HasPrefix(r.header.Get("X-Key"), "key-"),
		step == "broker" && r.header.Get("Authorization") == "Bearer "+s.last("passport", "all"),
		step == "session" && comes("broker"):
	case step == "things" && comes("session") && r.header.Get("X-Token") == s.last("session", "token"):
		fmt.Fprint(w, `{}`)
		return
	default:
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	s.given[step]++
	ends := s.lives[step].Seconds()
	switch step {
	case "passport":
		fmt.Fprintf(w, `{"passport": %q, "ends": %v}`, s.last(step, "all"), ends)
	case "broker":
		fmt.Fprintf(w, `{"id": %q, "secret": %q, "ends": %v}`, s.last(step, "id"), s.last(step, "secret"), ends)
	case "session":
		fmt.Fprintf(w, `{"key": {"id": %q, "secret": %q, "token": %q, "ends": %v}}`,
			s.last(step, "id"), s.last(step, "secret"), s.last(step, "token"), ends)
	}
}

// inCloud is a bench whose agent signs in to the cloud, where a session lasts an hour
// and what leads to one half of that.
func inCloud(t *testing.T) (*bench, *signs) {
	t.Helper()
	b := benchOf(t, cloud, map[string]any{"agent.key": "key-of-an-agent"})
	s := &signs{given: map[string]int{}, lives: map[string]time.Duration{
		"passport": 30 * time.Minute, "broker": 30 * time.Minute, "session": time.Hour}}
	b.vendor.answer = s.answer
	return b, s
}

// asked is the steps the vendor was asked for since the last time, in order.
func (b *bench) asked(before *int) string {
	all := b.vendor.requests()
	var steps []string
	for _, r := range all[*before:] {
		steps = append(steps, r.url[strings.LastIndex(r.url, "/")+1:])
	}
	*before = len(all)
	return strings.Join(steps, " ")
}

func half(whole time.Duration) time.Duration { return whole / 2 }

// TestACredentialIsFetchedWithAnother holds that each step is signed with the last
// one's, that a step is made again when its own credential has ended and not before,
// and that a key replaced begins at the first.
func TestACredentialIsFetchedWithAnother(t *testing.T) {
	b, _ := inCloud(t)
	seen := 0
	for _, c := range []struct {
		after time.Duration
		key   string
		asks  string
	}{
		{0, "", "passport broker session things"},
		{time.Minute, "", "things"},
		{40 * time.Minute, "", "things"}, // the passport and the broker's ended long ago
		{20 * time.Minute, "", "passport broker session things"},
		{5 * time.Minute, "key-replaced", "passport broker session things"},
	} {
		_ = b.clock.Wait(t.Context(), c.after)
		if c.key != "" {
			b.stored.set("agent.key", c.key)
		}
		if _, err := b.tool(t, "read", "ada", nil); err != nil {
			t.Fatalf("%s later: %v", c.after, err)
		}
		if got := b.asked(&seen); got != c.asks {
			t.Errorf("%s later the vendor was asked for %q, want %q", c.after, got, c.asks)
		}
	}
}

// TestOnePartIsNeverSentBesideAnothers holds that all a request says of a credential
// comes from one fetch, though every look at the clock finds the one held ended.
func TestOnePartIsNeverSentBesideAnothers(t *testing.T) {
	b, _ := inCloud(t)
	b.now = func() time.Time {
		_ = b.clock.Wait(t.Context(), 2*time.Hour)
		return b.clock.Now()
	}
	if _, err := b.tool(t, "read", "ada", nil); err != nil {
		t.Errorf("a vendor that takes its last credential alone said %v", err)
	}
}

// TestABoxIsGivenWhatRequestsGoOutWith holds that a node has one credential of a kind
// for everybody: what is issued is what requests use, one issued for longer is what
// they use from then on, and what the vendor gives is answered however soon it ends.
func TestABoxIsGivenWhatRequestsGoOutWith(t *testing.T) {
	b, s := inCloud(t)
	seen := 0
	read := func() {
		t.Helper()
		if _, err := b.tool(t, "read", "ada", nil); err != nil {
			t.Fatal(err)
		}
	}
	issue := func() Credential {
		t.Helper()
		got, err := b.Issue(t.Context(), "ada", "session", half)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	token := func(c Credential) string {
		i, _, _ := b.def.Issued("agent.session")
		v, _ := i.Part(c.Text, "token")
		return v
	}

	read()
	b.asked(&seen)
	first := issue()
	//fixedwait:stated the test's clock, by which the credential was asked for and the vendor gave it an hour
	if got := b.asked(&seen); got != "" || token(first) != "session-token-1" || first.Ends.Sub(first.From) != time.Hour {
		t.Errorf("beside the credential held the vendor was asked for %q, and gave %+v", got, first)
	}
	_ = b.clock.Wait(t.Context(), 40*time.Minute)
	second := issue()
	if got := b.asked(&seen); got != "passport broker session" || token(second) != "session-token-2" {
		t.Errorf("for more life than is left the vendor was asked for %q, and gave %+v", got, second)
	}
	read()
	if got := b.asked(&seen); got != "things" {
		t.Errorf("a request after that asked for %q: it goes out with the one just issued", got)
	}

	s.lives["session"] = 4 * time.Minute
	_ = b.clock.Wait(t.Context(), 40*time.Minute)
	//fixedwait:stated the test's clock, by which the vendor gave it four minutes
	if short := issue(); token(short) != "session-token-3" || short.Ends.Sub(b.clock.Now()) != 4*time.Minute {
		t.Errorf("a vendor that gives four minutes gave %+v", short)
	}
	b.asked(&seen)
	if again := issue(); token(again) != "session-token-3" || b.asked(&seen) != "" {
		t.Errorf("one that ends soon was not held for the next who asked: %+v", again)
	}

	for _, name := range []string{"key", "nothing"} {
		if got, err := b.Issue(t.Context(), "ada", name, half); err == nil {
			t.Errorf("%s was issued as %+v", name, got)
		}
	}
}

// says is an answer of that status, called JSON unless it begins as a page does.
func says(status int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(body, "<") {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		}
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}
}

// TestOnlyAClearNoTakesACredentialAway holds, at each of a credential's steps, that
// the vendor's no ends the credential held before its time, that anything else leaves
// it to whoever it still serves, and which failures may pass by themselves.
func TestOnlyAClearNoTakesACredentialAway(t *testing.T) {
	const page = "<html><title>Forbidden</title></html>"
	for name, c := range map[string]struct {
		says          func(http.ResponseWriter)
		takes, passes bool
	}{
		"refused":                    {says(401, `{"message": "no"}`), true, false},
		"forbidden":                  {says(403, `{"message": "suspended"}`), true, false},
		"not there":                  {says(404, `{"message": "no such app"}`), true, false},
		"not there, in its own way":  {says(400, `{"code": "NoSuchAccount"}`), true, false},
		"a request it does not take": {says(400, `{"code": "Malformed"}`), false, false},
		"too many":                   {says(429, `{"message": "slow down"}`), false, true},
		"its own fault":              {says(503, `{"message": "later"}`), false, true},
		"a gateway's page":           {says(502, page), false, true},
		"a proxy's page":             {says(403, page), false, false},
		"a page called JSON":         {says(404, "\n<!DOCTYPE HTML><p>gone"), false, false},
		"a sign-in page":             {says(200, page), false, true},
		"nothing":                    {says(200, ""), false, true},
		"a part of it":               {says(200, `{"id": "a", "key": {"id": "a"}}`), false, true},
	} {
		for _, step := range []string{"passport", "broker", "session"} {
			t.Run(name+" at "+step, func(t *testing.T) {
				b, s := inCloud(t)
				if _, err := b.tool(t, "read", "ada", nil); err != nil {
					t.Fatal(err)
				}
				_ = b.clock.Wait(t.Context(), 40*time.Minute)
				s.turned, s.says = step, c.says
				_, err := b.Issue(t.Context(), "ada", "session", half)
				if err == nil {
					t.Fatal("the premise: the vendor issues nothing")
				}
				if TakesAway(err) != c.takes || Passes(err) != c.passes {
					t.Errorf("%v: takes away %t, want %t; passes %t, want %t", err, TakesAway(err), c.takes, Passes(err), c.passes)
				}
				if no := Unissued(err); (no != nil) != c.takes {
					t.Errorf("%v reads as %+v", err, no)
				}
				if _, err := b.tool(t, "read", "ada", nil); (err != nil) != c.takes {
					t.Errorf("a request that the credential held still serves said %v", err)
				}
			})
		}
	}
}

// TestACredentialThatIsNotIssuedReadsAsOneThatIsNotTaken holds what whoever wrote a request
// reads where the vendor says no to its credential: the vendor's words under the one status
// that says so, whatever the vendor's own was, and none that go on for ever.
func TestACredentialThatIsNotIssuedReadsAsOneThatIsNotTaken(t *testing.T) {
	for name, c := range map[string]struct {
		status     int
		body, want string
	}{
		"suspended":   {403, `{"message": "suspended"}`, `{"message": "suspended"}`},
		"no such app": {404, `{"message": "no such app"}`, `{"message": "no such app"}`},
		"endless":     {403, `{"message": "` + strings.Repeat("a", maxNo) + `"}`, ""},
	} {
		b, s := inCloud(t)
		s.turned, s.says = "broker", says(c.status, c.body)
		_, err := b.tool(t, "read", "ada", nil)
		no := Unissued(err)
		if no == nil || no.Status != http.StatusUnauthorized || no.Outcome != module.Refused || no.Body != c.want {
			t.Errorf("%s: %v reads as %+v", name, err, no)
		} else if kind := no.Header.Get("Content-Type"); (kind == "application/json") != (c.want != "") {
			t.Errorf("%s: it is called %q", name, kind)
		}
	}
	if no := Unissued(errors.New("a broken line")); no != nil {
		t.Errorf("any other failure reads as %+v", no)
	}
}

// TestANoIsAskedAboutLessAndLess holds how often a vendor that says no is asked again
// by those who go on asking, that a yes begins the count anew, and so does a while in
// which nobody asked.
func TestANoIsAskedAboutLessAndLess(t *testing.T) {
	b, s := inCloud(t)
	seen := 0
	asks := func(after time.Duration) int {
		_ = b.clock.Wait(t.Context(), after)
		_, _ = b.Issue(t.Context(), "ada", "session", half)
		return strings.Count(b.asked(&seen), "session")
	}
	no := func(waits ...time.Duration) {
		t.Helper()
		if n := asks(0); n != 1 {
			t.Fatalf("the first asked %d times", n)
		}
		for _, wait := range waits {
			if early, then := asks(wait-time.Second), asks(time.Second); early != 0 || then != 1 {
				t.Errorf("within %s of a no the vendor was asked %d times, and then %d", wait, early, then)
			}
		}
	}
	s.turned, s.says = "session", says(403, `{"message": "suspended"}`)
	no(10*time.Second, 20*time.Second, 40*time.Second, time.Minute, time.Minute)

	s.turned = ""
	if n := asks(time.Minute); n != 1 {
		t.Fatalf("once the vendor gives one it was asked %d times", n)
	}
	s.turned = "session"
	_ = b.clock.Wait(t.Context(), 40*time.Minute) // it is held still, and too short for who asks
	no(10*time.Second, 20*time.Second)
	_ = b.clock.Wait(t.Context(), 40*time.Second+refusedMost)
	no(10 * time.Second)
}

// TestANoThatIsNotOneYetTakesNothingAway holds what a clear no is while the vendor still
// applies a change of the agent, at each of a credential's steps: something waiting
// clears, which leaves the credential held to whoever it serves. Once the change is done
// it is a no. Where nobody can say which it is, nothing is taken away either.
func TestANoThatIsNotOneYetTakesNothingAway(t *testing.T) {
	for _, step := range []string{"passport", "broker", "session"} {
		t.Run(step, func(t *testing.T) {
			b, s := inCloud(t)
			settling, unread := true, error(nil)
			judged := 0
			b.notYet = func(_ context.Context, agent string) (bool, error) {
				if judged++; agent != "ada" {
					t.Errorf("it was asked of %q", agent)
				}
				return settling, unread
			}
			read := func() error {
				_, err := b.tool(t, "read", "ada", nil)
				return err
			}
			if err := read(); err != nil {
				t.Fatal(err)
			}
			_ = b.clock.Wait(t.Context(), 30*time.Minute)
			issue := func(after time.Duration) error {
				t.Helper()
				_ = b.clock.Wait(t.Context(), after)
				_, err := b.Issue(t.Context(), "ada", "session", half)
				if err == nil {
					t.Fatal("the premise: the vendor issues nothing")
				}
				return err
			}

			s.turned, s.says = step, says(503, `{}`)
			if err := issue(0); Early(err) || judged != 0 {
				t.Errorf("a vendor that failed said %v, and the agent was looked at %d times for it", err, judged)
			}
			s.says = says(403, `{"message": "denied"}`)
			if err := issue(time.Minute); !Early(err) || TakesAway(err) || !Passes(err) || !strings.Contains(err.Error(), "denied (the agent may not be set up there yet)") {
				t.Errorf("while a change settles it said %v: early %t, takes away %t, passes %t", err, Early(err), TakesAway(err), Passes(err))
			}
			unread = errors.New("the store is silent")
			if err := issue(time.Minute); Early(err) || TakesAway(err) || !Passes(err) || !strings.Contains(err.Error(), "the store is silent") {
				t.Errorf("with nobody to say it said %v: early %t, takes away %t, passes %t", err, Early(err), TakesAway(err), Passes(err))
			}
			if err := read(); err != nil {
				t.Errorf("a request the credential held serves said %v", err)
			}
			settling, unread = false, nil
			if err := issue(time.Minute); Early(err) || !TakesAway(err) {
				t.Errorf("once the change is done it said %v: early %t, takes away %t", err, Early(err), TakesAway(err))
			}
			if err := read(); err == nil {
				t.Error("a credential taken away still serves")
			}
		})
	}
}

// TestAVendorThatFailsIsLeftTime holds that a box that goes on asking a vendor that fails
// asks it less and less, that a request asks at once all the same, and that what an asker
// did not wait for is remembered for nobody.
func TestAVendorThatFailsIsLeftTime(t *testing.T) {
	b, s := inCloud(t)
	seen := 0
	asks := func(ask func() error) int {
		if err := ask(); err == nil {
			t.Fatal("the premise: the vendor issues nothing")
		}
		return strings.Count(b.asked(&seen), "session")
	}
	box := func() error { _, err := b.Issue(t.Context(), "ada", "session", half); return err }
	request := func() error { _, err := b.tool(t, "read", "ada", nil); return err }

	s.turned, s.says = "session", says(503, `{"message": "later"}`)
	if n := asks(box); n != 1 {
		t.Fatalf("the first asked %d times", n)
	}
	for _, wait := range []time.Duration{10 * time.Second, 20 * time.Second} {
		_ = b.clock.Wait(t.Context(), wait-time.Second)
		if n := asks(box); n != 0 {
			t.Errorf("within %s of a failure a box asked again", wait)
		}
		_ = b.clock.Wait(t.Context(), time.Second)
		if n := asks(box); n != 1 {
			t.Errorf("%s after a failure a box asked %d times", wait, n)
		}
	}
	if n := asks(request); n != 1 {
		t.Errorf("a request asked %d times: the vendor may be there again", n)
	}

	_ = b.clock.Wait(t.Context(), time.Hour)
	gone, leave := context.WithCancel(t.Context())
	s.says = func(w http.ResponseWriter) { leave(); says(503, `{}`)(w) }
	if n := asks(func() error { _, err := b.Issue(gone, "ada", "session", half); return err }); n != 1 {
		t.Fatalf("the premise: who left had asked, %d times", n)
	}
	if n := asks(box); n != 1 {
		t.Errorf("after one that left, the next asked %d times", n)
	}
}

// TestWhatARunBroughtCountsForAFetch holds that a program that just had a key made
// signs in with that one, though what is stored is still the last.
func TestWhatARunBroughtCountsForAFetch(t *testing.T) {
	b, _ := inCloud(t)
	if _, err := b.tool(t, "read", "ada", nil); err != nil {
		t.Fatal(err)
	}
	seen := len(b.vendor.requests())
	brought := func(place string) (string, bool) { return "key-just-made", place == "agent.key" }
	if _, err := b.pass(t, Passed{Method: "GET", URL: "https://api.cloud.example/v1/things", As: "agent", Agent: "ada", Brought: brought}); err != nil {
		t.Fatal(err)
	}
	if got := b.vendor.requests()[seen]; got.header.Get("X-Key") != "key-just-made" {
		t.Errorf("with a key just made the first request was %s with the key %q", got.url, got.header.Get("X-Key"))
	}
}

// TestTheOutcomesAFetchIsJudgedBy holds that a failure on this side is nobody's no,
// and nothing a wait clears.
func TestTheOutcomesAFetchIsJudgedBy(t *testing.T) {
	b, _ := inCloud(t)
	b.stored.set("agent.key", nil)
	_, err := b.Issue(t.Context(), "ada", "session", half)
	if err == nil || TakesAway(err) || Passes(err) || !strings.Contains(err.Error(), "{agent.key}") {
		t.Errorf("without a key it said %v: takes away %t, passes %t", err, TakesAway(err), Passes(err))
	}
	if n := len(b.vendor.requests()); n != 0 {
		t.Errorf("the vendor was asked %d times without a key", n)
	}
	if err := (&Error{Outcome: module.Wrong}); TakesAway(err) || Passes(err) {
		t.Error("a request the vendor does not take is no clear no, and no wait clears it")
	}
}

// A TOKEN FOR NO PERMISSION IS NEVER ASKED FOR: a vendor reads a request that names none
// as one for all there are.
func TestATokenForNoPermissionIsNotAskedFor(t *testing.T) {
	t.Parallel()
	b := benchOf(t, strings.Replace(moduletest.Hub, "    always: {metadata: read}\n", "", 1), map[string]any{
		"agent.key": "app-key", "agent.permissions": map[string]any{}, "agent.scope.repo": []any{"web"}})
	b.vendor.answer = func(w http.ResponseWriter, _ seen, _ int) {
		fmt.Fprint(w, `{"token": "tok", "ends": "2099-01-01T00:00:00Z"}`)
	}
	_, err := b.tool(t, "read_file", "ada", map[string]any{"path": "a"})
	if missing, ok := errors.AsType[*module.Missing](err); !ok || missing.Place != "agent.permissions" || len(b.vendor.requests()) != 0 {
		t.Errorf("with no permission it said %v, after %d requests", err, len(b.vendor.requests()))
	}
	b.stored.set("agent.permissions", map[string]any{"contents": "read"})
	if _, err := b.tool(t, "read_file", "ada", map[string]any{"path": "a"}); err != nil {
		t.Errorf("with one: %v", err)
	}
}
