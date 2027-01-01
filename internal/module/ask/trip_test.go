package ask

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

const (
	console   = "https://console.robots.example.com"
	tripState = "the_state-of-a-trip.0123456789"
	tripCode  = "4/the-code-of+an-approval"
)

// visits is a bench of the robots whom a person makes and approves.
func visits(t *testing.T) *bench {
	t.Helper()
	return visitsOf(t, moduletest.Visits())
}

// visitsOf is [visits] with another definition.
func visitsOf(t *testing.T, file string) *bench {
	t.Helper()
	b := benchOf(t, []byte(file))
	b.Addresses = func(agent string) Addresses {
		return Addresses{Back: "https://crewlet.example.com/trips/meter_eu", Webhook: "https://crewlet.example.com/webhooks/meter_eu/" + agent}
	}
	return b
}

// setOut asks where ada's trip to be approved leads.
func (b *bench) setOut(t *testing.T, do func(context.Context, asktest.Question) (any, error)) (*TripAnswer, error) {
	t.Helper()
	b.program[string(DoTrip)] = do
	return b.Trip(t.Context(), "approve", ada(), tripState)
}

// back asks what came of ada's trip to be made.
func (b *bench) back(t *testing.T, keep Keeper, do func(context.Context, asktest.Question) (any, error)) (*TripBackAnswer, error) {
	t.Helper()
	b.program[string(DoTripBack)] = do
	query := url.Values{"state": {tripState}, "code": {tripCode}, "setup_action": {"install"}, "scope": {"a", "b"}}
	return b.TripBack(t.Context(), "create", ada(), query, nil, keep)
}

// TestATripIsAskedForWithItsWayBack holds the questions of a trip as a program gets them,
// and that a change is told the same two addresses, since what it makes at the vendor has
// to name them.
func TestATripIsAskedForWithItsWayBack(t *testing.T) {
	const base = `"now":"2026-12-27T05:00:00Z","module":{"name":"robots","version":"1.0.0"},"connection":"meter_eu","company":{},
		"back":"https://crewlet.example.com/trips/meter_eu","webhook":"https://crewlet.example.com/webhooks/meter_eu/ada"`
	const isAda = `{"handle":"ada","name":"Ada","short":"ada-fdee43","settings":{"token":true},"on":true,"level":"build","scope":["p1"],
		"grants":[{"permission":"logs","scope":["p1"]}],"account":{"id":"r-1","name":"ada-bot","also":["7"]},
		"credential":{"id":"t-1"},"applied":{"level":"view"}}`
	b := visits(t)
	var asked json.RawMessage
	if _, err := b.setOut(t, says(`{"open":"`+console+`/approve?state=`+tripState+`"}`, &asked)); err != nil {
		t.Fatal(err)
	}
	same(t, "a trip's question", asked, `{"do":"trip","until":"2026-12-27T05:00:30Z",`+base+`,"trip":"approve","agent":`+isAda+`,"state":"`+tripState+`"}`)
	if _, err := b.back(t, new(vault).keep, says(`{}`, &asked)); err != nil {
		t.Fatal(err)
	}
	// WITHOUT THE STATE, which is the engine's to judge, and without what is there twice.
	same(t, "the question once they are back", asked, `{"do":"trip_back","until":"2026-12-27T05:01:00Z",`+base+`,"trip":"create","agent":`+isAda+`,
		"query":{"code":"`+tripCode+`","setup_action":"install"}}`)
	b.program[string(DoChange)] = says(`{}`, &asked)
	if _, err := b.Change(t.Context(), ChangeQuestion{Change: "create", Steps: 2, Agent: ada()}, new(vault).keep); err != nil {
		t.Fatal(err)
	}
	same(t, "a change's question", asked, `{"do":"change","until":"2026-12-27T05:01:00Z",`+base+`,"change":"create","step":0,"steps":2,"agent":`+isAda+`}`)
}

// TestATripLeadsWhereItsDefinitionSays holds that nobody is sent, with their session at
// the vendor, to a page the company never agreed to, nor on a way without a return, and
// that what is said of such an answer has no state in it.
func TestATripLeadsWhereItsDefinitionSays(t *testing.T) {
	sends := func(url, fields string) string { return `{"send":{"url":"` + url + `","form":{` + fields + `}}}` }
	many := `"state":"` + tripState + `"`
	for i := range maxFormFields {
		many += fmt.Sprintf(`,"f%d":""`, i)
	}
	const one, noPage, none = "must say one of open, send and refused", "leads to no address of a page", ", which is none of the definition's hosts and no page's"
	const noWay, noForm = "leaves out the state, without which nobody comes back", "must have 1 to 32 fields in its form, of 64 KB at most"
	for name, c := range map[string]struct{ said, why string }{
		"nothing": {`{}`, one},
		"two ways": {`{"open":"` + console + `?state=` + tripState + `","send":{"url":"` + console + `/apps/new?state=` + tripState +
			`","form":{"manifest":"{}"}}}`, one},
		"a way and a no":          {`{"open":"` + console + `?state=` + tripState + `","refused":{"said":"No."}}`, one},
		"another's page":          {`{"open":"https://evil.example/?state=` + tripState + `"}`, "leads to https://evil.example" + none},
		"another's form":          {sends("https://evil.example/", `"state":"`+tripState+`"`), "leads to https://evil.example" + none},
		"a name that looks alike": {`{"open":"https://console.robots.example.com.evil.example/?state=` + tripState + `"}`, "leads to https://console.robots.example.com.evil.example" + none},
		"a name before another":   {`{"open":"` + console + `@evil.example/?state=` + tripState + `"}`, noPage},
		"a name and a password":   {`{"open":"https://me:secret@console.robots.example.com/?state=` + tripState + `"}`, noPage},
		"no TLS":                  {`{"open":"http://console.robots.example.com/?state=` + tripState + `"}`, "leads to http://console.robots.example.com" + none},
		"a script":                {`{"open":"javascript:alert('` + tripState + `')"}`, noPage},
		"a path":                  {`{"open":"/apps?state=` + tripState + `"}`, noPage},
		"an endless address":      {`{"open":"` + console + `?state=` + tripState + `&a=` + strings.Repeat("a", maxTripAddress) + `"}`, noPage},
		"no way back":             {`{"open":"` + console + `/approve"}`, noWay},
		"a form without the way":  {sends(console+"/apps/new", `"manifest":"{}"`), noWay},
		"a form with nothing":     {sends(console+"/apps/new?state="+tripState, ``), noForm},
		"a form to a part":        {sends(console+"/apps/new?state="+tripState+"#a", `"manifest":"{}"`), noPage},
		"a field without a name":  {sends(console+"/apps/new?state="+tripState, `"":"{}"`), "has a field without a name in its form"},
		"too many fields":         {sends(console+"/apps/new", many), noForm},
		"too long a form":         {sends(console+"/apps/new?state="+tripState, `"manifest":"`+strings.Repeat("a", maxForm)+`"`), noForm},
		"a no without a word":     {`{"refused":{"said":""}}`, "refuses without a word about why"},
	} {
		_, err := visits(t).setOut(t, says(c.said, nil))
		if run := failed(t, err); run.Reason != host.Broke || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s says %v, want that it %s", name, err, c.why)
		}
		if strings.Contains(err.Error(), tripState) {
			t.Errorf("%s says the state: %v", name, err)
		}
	}
	for name, c := range map[string]struct{ said, open, send string }{
		"a page":                       {`{"open":"` + console + `/approve?state=` + tripState + `"}`, console + "/approve?state=" + tripState, ""},
		"a host it sends requests to":  {`{"open":"` + robots + `/oauth?state=` + tripState + `#/apps"}`, robots + "/oauth?state=" + tripState + "#/apps", ""},
		"a path as it was read here":   {`{"open":"` + console + `/an app?state=` + tripState + `"}`, console + "/an%20app?state=" + tripState, ""},
		"a form whose address has it":  {sends(console+"/apps/new?state="+tripState, `"manifest":"{}"`), "", console + "/apps/new?state=" + tripState},
		"a form with it among another": {sends(console+"/apps/new", `"manifest":"{\"back\":\"https://a.example?state=`+tripState+`\"}"`), "", console + "/apps/new"},
	} {
		got, err := visits(t).setOut(t, says(c.said, nil))
		if err != nil {
			t.Errorf("%s says %v", name, err)
			continue
		}
		send := ""
		if got.Send != nil {
			send = got.Send.URL
		}
		if got.Open != c.open || send != c.send {
			t.Errorf("%s leads to %q and %q", name, got.Open, send)
		}
	}
	got, err := visits(t).setOut(t, says(`{"refused":{"said":"Crewlet\nmay make no more robots."}}`, nil))
	if err != nil || got.Refused == nil || got.Refused.Said != "Crewlet may make no more robots." {
		t.Errorf("a refusal is %+v, %v", got, err)
	}
}

// TestATripLeadsWhereAnAnswerSays holds that a host is what the company's answer makes of it, or
// the default of a question that nobody answered.
func TestATripLeadsWhereAnAnswerSays(t *testing.T) {
	file := strings.NewReplacer("hosts: [api.robots.example.com]", `hosts: ["{company.region.site}.robots.example.com"]`,
		`"https://console.robots.example.com/robots"`, `"{company.console}/robots"`, "  settings:\n    key:", `  settings:
    console: {kind: url, label: Console, default: "https://console.robots.example.com"}
    region:
      kind: choice
      label: Region
      default: us
      options:
        - {value: eu, label: Europe, with: {site: eu-1}}
        - {value: us, label: United States, with: {site: us-1}}
    key:`).Replace(moduletest.Visits())
	for _, c := range []struct {
		region, leads string
		there         bool
	}{
		{"eu", "https://eu-1.robots.example.com", true}, {"eu", "https://us-1.robots.example.com", false},
		{"", "https://us-1.robots.example.com", true}, {"", "https://eu-1.robots.example.com", false},
		{"", console, true},
	} {
		b := benchOf(t, []byte(file))
		b.Addresses = func(string) Addresses { return Addresses{Back: "https://crewlet.example.com/trips/meter_eu"} }
		b.stored["company.region"] = c.region
		_, err := b.setOut(t, says(`{"open":"`+c.leads+`/approve?state=`+tripState+`"}`, nil))
		if (err == nil) != c.there || err != nil && !strings.Contains(err.Error(), "leads to "+c.leads+", which is none of the definition's hosts") {
			t.Errorf("with the region %q a trip to %s says %v", c.region, c.leads, err)
		}
	}
}

// TestATripOnlyLooks holds that somebody who only presses a button has changed nothing at
// the vendor yet.
func TestATripOnlyLooks(t *testing.T) {
	b := visits(t)
	_, err := b.setOut(t, func(ctx context.Context, q asktest.Question) (any, error) {
		_, err := q.Post(ctx, robots+"/robots", "company", nil, nil)
		return nil, cmp.Or(err, errors.New("it was let through"))
	})
	if run := failed(t, err); !strings.Contains(run.Why, `"trip" only looks`) || b.requests() != "" {
		t.Errorf("it says %v, and the vendor got %q", err, b.requests())
	}
	_, err = b.setOut(t, func(ctx context.Context, q asktest.Question) (any, error) {
		_, err := q.Calls.Send(ctx, protocol.Request{Method: "GET", URL: robots + "/me", As: "agent", Keeps: map[string]string{"agent.token": "token"}})
		return nil, cmp.Or(err, errors.New("it was let through"))
	})
	if run := failed(t, err); !strings.Contains(run.Why, `"trip" keeps nothing`) || b.requests() != "" {
		t.Errorf("it says %v, and the vendor got %q", err, b.requests())
	}
}

// TestWhatATripBringsIsSealedBeforeTheProgramReadsOn holds that a credential the vendor
// shows once is the engine's by the time the program has the answer, that the program
// asks as the agent with it from then on, and hears of one that could not be kept.
func TestWhatATripBringsIsSealedBeforeTheProgramReadsOn(t *testing.T) {
	b, sealed := visits(t), &vault{}
	b.answer = func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"token":"the-token-of-the-approval","app":"r-1"}`)
	}
	exchange := func(want string) func(context.Context, asktest.Question) (any, error) {
		return func(ctx context.Context, q asktest.Question) (any, error) {
			var asked TripBackQuestion
			if err := q.Into(&asked); err != nil {
				return nil, err
			}
			reply, err := q.Post(ctx, robots+"/approvals/"+url.PathEscape(asked.Query["code"]), "nobody", nil, map[string]string{"agent.token": "token"})
			if err != nil {
				return nil, err
			}
			if reply.Unkept != want || reply.Body != `{"token":"[withheld]","app":"r-1"}` {
				t.Errorf("the program hears %+v", reply)
			}
			if want == "" && !maps.Equal(sealed.what, map[string]string{"ada/token": "the-token-of-the-approval"}) {
				t.Errorf("by then the engine kept %v", sealed.what)
			}
			_, err = q.Get(ctx, robots+"/me", "agent")
			return TripBackAnswer{}, err
		}
	}
	if _, err := b.back(t, sealed.keep, exchange("")); err != nil {
		t.Fatal(err)
	}
	if got := b.requests(); got != "POST "+robots+"/approvals/"+url.PathEscape(tripCode)+"\nGET "+robots+"/me Bearer the-token-of-the-approval" {
		t.Errorf("the vendor got\n%s", got)
	}
	sealed.fail = errors.New("the store is away")
	if _, err := b.back(t, sealed.keep, exchange("the engine could not seal agent.token")); err != nil {
		t.Fatal(err)
	}
}

// TestWhoeverSetOutIsAskedAboutOnTimeOfTheirOwn holds that each answer is asked about once,
// before anything in it is sealed, and that a question that has to wait for its own answer
// takes none of the sealing's time and needs none of the program's, or what the vendor shows
// once would be lost to it. The program is told what isn't kept, and doesn't read it.
//
// Mutations: ask within the sealing's time, or within what is left of the program's; ask for
// each value; seal it all the same; hand the program what isn't kept.
func TestWhoeverSetOutIsAskedAboutOnTimeOfTheirOwn(t *testing.T) {
	const kept = "secret: true, by: program}\n"
	if strings.Count(moduletest.Visits(), kept) != 1 {
		t.Fatal("the premise: an agent's token is kept in one place")
	}
	file := strings.Replace(moduletest.Visits(), kept, kept+"    app: {label: App, by: program}\n", 1)
	for name, tc := range map[string]struct {
		over          error
		takes         time.Duration // the vendor, for each answer
		asked, sealed int
		slow          bool
	}{
		"they are still signed in": {asked: 2, sealed: 4},
		"their session has ended":  {over: errors.New("their session has ended"), asked: 2},
		// The second is asked about as the run ends, [tripBackWithin] after it began.
		"the program's time ends meanwhile": {takes: 20 * time.Second, asked: 2, sealed: 4, slow: true},
	} {
		synctest.Test(t, func(t *testing.T) {
			b, sealed := visitsOf(t, file), &vault{}
			b.answer = func(w http.ResponseWriter, _ *http.Request) {
				time.Sleep(tc.takes)
				fmt.Fprint(w, `{"token":"the-token-of-the-approval","app":"r-1"}`)
			}
			b.program[string(DoTripBack)] = func(ctx context.Context, q asktest.Question) (any, error) {
				for range 2 {
					reply, err := q.Post(ctx, robots+"/approvals/1", "nobody", nil, map[string]string{"agent.token": "token", "agent.app": "app"})
					if err != nil {
						return nil, err
					}
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					if strings.Contains(reply.Body, "the-token") || (reply.Unkept == "") != (tc.over == nil) {
						t.Errorf("%s: the program hears %+v", name, reply)
					}
				}
				return TripBackAnswer{}, nil
			}
			asked := 0
			_, err := b.TripBack(t.Context(), "create", ada(), nil, func(ctx context.Context) error {
				asked++
				if tc.over == nil && len(sealed.what) != 2*(asked-1) {
					t.Errorf("%s: as answer %d is asked about, %v is sealed", name, asked, sealed.what)
				}
				select {
				case <-time.After(sealing + time.Second):
				case <-ctx.Done():
					t.Errorf("%s: answer %d is asked about for less than it takes", name, asked)
				}
				return tc.over
			}, func(ctx context.Context, agent, value, is string) error {
				if end, bounded := ctx.Deadline(); !bounded || time.Until(end) != sealing {
					t.Errorf("%s: %s has %s to be sealed in, want %s", name, value, time.Until(end), sealing)
				}
				return sealed.keep(ctx, agent, fmt.Sprint(value, asked), is)
			})
			if (err != nil) != tc.slow {
				t.Errorf("%s: the trip ends in %v", name, err)
			}
			if asked != tc.asked || len(sealed.what) != tc.sealed {
				t.Errorf("%s: they are asked about %d times, want %d, and %v is sealed, want %d values", name, asked, tc.asked, sealed.what, tc.sealed)
			}
		})
	}
}

// TestATripIsLoggedWithoutItsStateOrItsCode holds that nobody who reads the node's log,
// at any level, can take a trip's place: neither the state nor what the vendor sent back
// is in it, whoever wrote the line.
func TestATripIsLoggedWithoutItsStateOrItsCode(t *testing.T) {
	var logs strings.Builder
	logging.Configure(slog.LevelDebug, logging.FormatJSON, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	b := visits(t)
	b.answer = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}
	tells := func(secret string) func(context.Context, asktest.Question) (any, error) {
		return func(ctx context.Context, q asktest.Question) (any, error) {
			q.Calls.Log(ctx, slog.LevelInfo, "it has "+secret)
			if _, err := q.Get(ctx, robots+"/approvals/"+url.PathEscape(secret), "nobody"); err != nil {
				t.Error(err)
			}
			return nil, &host.RunError{Module: "robots", Reason: host.Crashed, Why: "it broke at " + secret, Said: "panic: " + secret}
		}
	}
	for secret, err := range map[string]error{
		tripState: second(b.setOut(t, tells(tripState))),
		tripCode:  second(b.back(t, new(vault).keep, tells(tripCode))),
	} {
		if run := failed(t, err); strings.Contains(err.Error(), secret) || !strings.Contains(run.Why, "it broke at [withheld]") {
			t.Errorf("the run says %v", err)
		}
	}
	if got := logs.String(); strings.Contains(got, tripState) || strings.Contains(got, "the-code-of") ||
		strings.Count(got, `"module_program_said"`) != 2 || strings.Count(got, `"a module's request"`) != 2 || strings.Count(got, `"module_program_failed_why"`) != 2 {
		t.Errorf("the log has\n%s", got)
	}
	_, err := b.setOut(t, says(`{"open":7}`, nil))
	failed(t, err)
	_, err = b.back(t, new(vault).keep, says(`{"then":"`+tripCode+`"}`, nil))
	if run := failed(t, err); strings.Contains(run.Why, tripCode) {
		t.Errorf("an answer that is none is told as %v", err)
	}
}

// TestATripLeadsOnDownTheFileAlone holds that no answer sends somebody in a circle.
func TestATripLeadsOnDownTheFileAlone(t *testing.T) {
	got, err := visits(t).back(t, new(vault).keep, says(`{"then":"approve"}`, nil))
	if err != nil || got.Then != "approve" {
		t.Errorf("after the first trip comes %+v, %v", got, err)
	}
	b := visits(t)
	b.program[string(DoTripBack)] = says(`{"then":"create"}`, nil)
	if _, err := b.TripBack(t.Context(), "approve", ada(), nil, nil, new(vault).keep); failed(t, err).Reason != host.Broke {
		t.Errorf("the first after the second is %v", err)
	}
	for name, said := range map[string]string{
		"the same again":      `{"then":"create"}`,
		"one there is not":    `{"then":"leave"}`,
		"on and refused":      `{"then":"approve","refused":{"said":"No."}}`,
		"a no without a word": `{"refused":{"said":" "}}`,
		"another member":      `{"done":true}`,
	} {
		if _, err := visits(t).back(t, new(vault).keep, says(said, nil)); failed(t, err).Reason != host.Broke {
			t.Errorf("%s is %v", name, err)
		}
	}
	refused, err := visits(t).back(t, new(vault).keep, says(`{"refused":{"said":"It was approved for another agent.","remedy":"Do it again","url":"`+console+`/a"}}`, nil))
	if err != nil || *refused.Refused != (Refused{Said: "It was approved for another agent.", Remedy: "Do it again", URL: console + "/a"}) {
		t.Errorf("a refusal is %+v, %v", refused, err)
	}
}

// TestAStepWaitsForATripOfTheFiles holds that a step names a trip whose button there is,
// and not a place of its own beside it.
func TestAStepWaitsForATripOfTheFiles(t *testing.T) {
	b := visits(t)
	b.program[string(DoChange)] = says(`{"waits":{"for":"Somebody has to\napprove it","trip":"approve"}}`, nil)
	got, err := b.Change(t.Context(), ChangeQuestion{Change: "create", Steps: 1, Agent: bob()}, new(vault).keep)
	if err != nil || *got.Waits != (Waits{For: "Somebody has to approve it", Trip: "approve"}) {
		t.Errorf("the step answers %+v, %v", got, err)
	}
	for name, said := range map[string]string{
		"one there is not":      `{"waits":{"for":"a","trip":"leave"}}`,
		"one and an address":    `{"waits":{"for":"a","trip":"approve","url":"` + console + `"}}`,
		"one and no word of it": `{"waits":{"for":"","trip":"approve"}}`,
	} {
		b.program[string(DoChange)] = says(said, nil)
		if _, err := b.Change(t.Context(), ChangeQuestion{Change: "create", Steps: 1, Agent: bob()}, new(vault).keep); failed(t, err).Reason != host.Broke {
			t.Errorf("%s is %v", name, err)
		}
	}
	b = benchOf(t, []byte(moduletest.Robots))
	b.program[string(DoChange)] = says(`{"waits":{"for":"a","trip":"approve"}}`, nil)
	if _, err := b.Change(t.Context(), ChangeQuestion{Change: "create", Steps: 1, Agent: bob()}, new(vault).keep); failed(t, err).Reason != host.Broke {
		t.Errorf("a trip of a module that has none is %v", err)
	}
}
