package connection_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/setup/setuptest"
)

// programmed is the desk whose company a program of its own looks at. It finds the
// team, and brings a session no request of the file does.
func programmed(t *testing.T) string {
	t.Helper()
	return desk(t,
		"hosts: [", "program: {protocol: 1}\nhosts: [",
		"    team: {label: Team}\n", "    team: {label: Team, by: program}\n    session: {secret: true, by: program}\n",
		"  check:\n    get: \"{company.url}/api/team\"\n    expires: key.ends_at\n    keeps: {team: team.name}\n", "  check: {by: program}\n",
		`X-Audit-Key: "{company.audit_key}"}}`, `X-Audit-Key: "{company.audit_key}"}}
  session: {headers: {X-Session: "{company.session}"}}`,
	)
}

// program answers the desk's question about the company, and nothing else.
type program func(ctx context.Context, q asktest.Question) (any, error)

// asks has it asked, as the engine has a real one.
func (p program) asks(c *connection.Connection, sender *call.Caller, stored connection.Stored) (*ask.Asker, error) {
	return askerOf(asktest.Program{"company": p}, c, sender, stored)
}

func askerOf(p asktest.Program, c *connection.Connection, sender *call.Caller, stored connection.Stored) (*ask.Asker, error) {
	return ask.New(ask.Options{Definition: c.Module, Connection: c.Name, Program: host.Program{Module: c.Module.Name},
		Runner: p, Sender: sender, Stored: stored,
		Agents: func() ([]string, bool, error) { return nil, true, nil }})
}

// lookWith is a look at the desk that p is asked in.
func lookWith(t *testing.T, settings string, sealed variables, h http.HandlerFunc, p program) *look {
	t.Helper()
	return lookAsking(t, programmed(t), settings, sealed, h, asktest.Program{"company": p})
}

func lookAsking(t *testing.T, definition, settings string, sealed variables, h http.HandlerFunc, p asktest.Program) *look {
	t.Helper()
	l := lookAt(t, definition, settings, sealed, h)
	asker, err := askerOf(p, l.Connection, l.pass.Sender, l.Stored(l.kept.read))
	if err != nil {
		t.Fatal(err)
	}
	l.pass.Asker = asker
	return l
}

const session = "MODULE_DESK__SESSION"

// login asks the desk who the company is, and keeps the session it brings.
func login(ctx context.Context, q asktest.Question) (any, error) {
	r := get(q, "/api/login")
	r.Keeps = map[string]string{"company.session": "session"}
	reply, err := q.Send(ctx, r)
	if err != nil {
		return nil, err
	}
	if reply.Unkept != "" {
		return nil, errors.New(reply.Unkept)
	}
	return map[string]any{"keep": map[string]string{"team": "Acme"}}, nil
}

// TestWhatAProgramFindsIsKept holds that what a program brings is where a later
// request looks for it, and that it is written when it changes and not on every pass.
func TestWhatAProgramFindsIsKept(t *testing.T) {
	l := lookWith(t, ready, variables{"KEY": "sk-1"}, answers(http.StatusOK, `{"session": "s-1"}`), login)
	if got := l.found(t); len(got) > 0 {
		t.Errorf("a company the program is content with leaves %v", got)
	}
	slices.Sort(l.kept.wrote)
	if got := strings.Join(l.kept.wrote, " "); got != session+" "+signer+" "+team {
		t.Errorf("it wrote %s", got)
	}
	if l.kept.values[session] != "s-1" || l.kept.values[team] != "Acme" {
		t.Errorf("it kept %v", l.kept.values)
	}
	was := l.kept.flushed
	l.kept.wrote = nil
	l.found(t)
	if len(l.kept.wrote) > 0 || l.kept.flushed != was {
		t.Errorf("the same again wrote %v, and flushed %d times", l.kept.wrote, l.kept.flushed-was)
	}
}

// TestWhatWasKeptOutlivesAFailedRun holds that a credential the vendor just made is
// used even where its program then fails: it exists, and a second one would be made.
func TestWhatWasKeptOutlivesAFailedRun(t *testing.T) {
	stop := errors.New("it stops here")
	l := lookWith(t, ready, variables{"KEY": "sk-1", signer: "made"}, answers(http.StatusOK, `{"session": "s-1"}`),
		func(ctx context.Context, q asktest.Question) (any, error) {
			if _, err := login(ctx, q); err != nil {
				return nil, err
			}
			return nil, stop
		})
	_, err := l.Converge(t.Context(), l.pass)
	if run, ok := errors.AsType[*host.RunError](err); !ok || run.Reason != host.Failed || run.Why != stop.Error() {
		t.Errorf("the look says %v", err)
	}
	if l.kept.values[session] != "s-1" || l.kept.flushed != 1 {
		t.Errorf("it kept %v, and flushed %d times", l.kept.values, l.kept.flushed)
	}
}

// TestWhatAProgramKeepsHasToReachTheEngine holds that a look fails where what its
// program kept did not get there: the next request would go out without it.
func TestWhatAProgramKeepsHasToReachTheEngine(t *testing.T) {
	l := lookWith(t, ready, variables{"KEY": "sk-1", signer: "made"}, answers(http.StatusOK, `{"session": "s-1"}`), login)
	l.kept.lost = errors.New("nobody was told")
	if _, err := l.Converge(t.Context(), l.pass); !errors.Is(err, l.kept.lost) {
		t.Errorf("the look says %v", err)
	}
}

// TestCheckNowKeepsNothingAProgramFinds holds that a look which only looks leaves the
// company as it is, whatever its program tries.
func TestCheckNowKeepsNothingAProgramFinds(t *testing.T) {
	var asked ask.CompanyQuestion
	l := lookWith(t, ready, variables{"KEY": "sk-1", signer: "made"}, answers(http.StatusOK, `{"session": "s-1"}`),
		func(ctx context.Context, q asktest.Question) (any, error) {
			if err := q.Into(&asked); err != nil {
				return nil, err
			}
			if _, err := login(ctx, q); err == nil {
				t.Error("a request that keeps something was sent")
			}
			return ask.CompanyAnswer{Keep: map[string]string{"team": "Acme"}}, nil
		})
	l.pass.Seal = nil
	l.found(t)
	if !asked.Test {
		t.Error("the program is not told that this only looks")
	}
	if len(l.kept.wrote) > 0 || l.kept.flushed > 0 || l.asked > 0 {
		t.Errorf("it wrote %v, flushed %d times and asked the vendor %d times", l.kept.wrote, l.kept.flushed, l.asked)
	}
}

// TestAProgramIsNotAskedAboutHalfAForm holds that a program never sees a setup a
// person is not done with, which it would take for one that does not work.
func TestAProgramIsNotAskedAboutHalfAForm(t *testing.T) {
	for name, c := range map[string]struct {
		settings string
		want     string
	}{
		"nothing typed yet": {`url: "${DESK}"`, "credential_missing integrations.desk"},
		"a wrong answer":    {ready + `, country: "${KEY}"`, "credential_missing integrations.desk.settings.country"},
	} {
		t.Run(name, func(t *testing.T) {
			l := lookWith(t, c.settings, variables{"KEY": "sk-1"}, fine, func(context.Context, asktest.Question) (any, error) {
				t.Error("the program was asked")
				return nil, nil
			})
			if got := l.found(t); !slices.Equal(got, []string{c.want}) {
				t.Errorf("it found %v, want %s", got, c.want)
			}
		})
	}
}

// TestWhatAProgramFindsIsOnTheCard holds what a person reads of a program's answer.
func TestWhatAProgramFindsIsOnTheCard(t *testing.T) {
	var says ask.CompanyAnswer
	l := lookWith(t, ready, variables{"KEY": "sk-1", signer: "made"}, fine,
		func(context.Context, asktest.Question) (any, error) { return says, nil })
	soon := l.pass.Now.Add(48 * time.Hour)
	for name, c := range map[string]struct {
		says ask.CompanyAnswer
		want integration.Finding
	}{
		"a refusal": {
			ask.CompanyAnswer{Refused: &ask.Refused{Said: "The key is of another account.", Remedy: "Paste a key of this one.", URL: "https://desk.example.com/keys"}},
			integration.Finding{Kind: integration.FindingCredentialRejected, Subject: "integrations.desk", Title: "Setup refused",
				Detail: "The key is of another account", Remedy: "Paste a key of this one", ActionURL: "https://desk.example.com/keys"}},
		"a refusal without a remedy": {
			ask.CompanyAnswer{Refused: &ask.Refused{Said: "The key is of another account"}},
			integration.Finding{Kind: integration.FindingCredentialRejected, Subject: "integrations.desk", Title: "Setup refused",
				Detail: "The key is of another account", Remedy: "Check each answer against Acme Desk"}},
		"a key that ends": {
			ask.CompanyAnswer{Ends: soon},
			integration.Finding{Kind: integration.FindingCredentialExpiring, Subject: "integrations.desk", Title: "Credential expires soon",
				Detail: "What Crewlet signs in to Acme Desk with ends on " + soon.Format(time.DateOnly) + ", and nothing works there from then on",
				Remedy: "Create its replacement and paste it here", ExpiresAt: soon}},
		"something about a setting": {
			ask.CompanyAnswer{Found: []ask.Found{{Kind: integration.FindingGrantShort, Title: "Audit log", Said: "The key can't read it.",
				Remedy: "Add Audit: Read.", URL: "https://desk.example.com/keys", About: "key"}}},
			integration.Finding{Kind: integration.FindingGrantShort, Subject: "integrations.desk.settings.key", Title: "Audit log",
				Detail: "The key can't read it", Remedy: "Add Audit: Read", ActionURL: "https://desk.example.com/keys"}},
		"something about the connection": {
			ask.CompanyAnswer{Found: []ask.Found{{Kind: integration.FindingCoveragePartial, Title: "Old tickets", Said: "Some are hidden."}}},
			integration.Finding{Kind: integration.FindingCoveragePartial, Subject: "integrations.desk", Title: "Old tickets",
				Detail: "Some are hidden", Remedy: "Look at Acme Desk"}},
	} {
		t.Run(name, func(t *testing.T) {
			says = c.says
			found, err := l.Converge(t.Context(), l.pass)
			if err != nil || len(found) != 1 || !same(found[0], c.want) {
				t.Errorf("it found\n %+v, %v\nwant\n %+v", found, err, c.want)
			}
		})
	}
	says = ask.CompanyAnswer{Ends: l.pass.Now.AddDate(2, 0, 0)}
	if got := l.found(t); len(got) > 0 {
		t.Errorf("a key that lasts for years leaves %v", got)
	}
}

// same is whether two findings say the same.
func same(a, b integration.Finding) bool {
	return a.Kind == b.Kind && a.Subject == b.Subject && a.Title == b.Title && a.Detail == b.Detail &&
		a.Remedy == b.Remedy && a.ActionURL == b.ActionURL && a.ExpiresAt.Equal(b.ExpiresAt)
}

// get is a request to the address the company gave.
func get(q asktest.Question, path string) protocol.Request {
	var asked ask.CompanyQuestion
	if err := q.Into(&asked); err != nil {
		panic(err)
	}
	address, _ := asked.Company["url"].(string)
	return protocol.Request{Method: http.MethodGet, URL: address + path, As: "company"}
}

// TestAProgramsTestIsHeldToWhatEveryTestIs holds a form whose Test a program makes to
// what a file's is: a key that works, one that is refused, and a vendor that is not
// there are told apart.
func TestAProgramsTestIsHeldToWhatEveryTestIs(t *testing.T) {
	c := connected(t, programmed(t), "")
	p := program(func(ctx context.Context, q asktest.Question) (any, error) {
		reply, err := q.Send(ctx, get(q, "/api/team"))
		switch {
		case err != nil:
			return nil, err
		case reply.Outcome == "refused":
			return ask.CompanyAnswer{Refused: &ask.Refused{Said: "No such key."}}, nil
		case reply.Outcome != "yes":
			return nil, errors.New("Acme Desk answered " + http.StatusText(reply.Status))
		}
		return ask.CompanyAnswer{Facts: []ask.Fact{{Label: "Team", Value: "Acme"}}}, nil
	})
	setuptest.Run(t, setuptest.Vendor{
		App: "Acme Desk", Requirements: c.Requirements("", nil),
		Probe: func(*httptest.Server) setup.Probe {
			return c.Probe("", variables{}.read, connection.Means{Asker: p.asks})
		},
		Values: func(srv *httptest.Server) map[string]string {
			return map[string]string{"url": srv.URL, "plan": "team", "key": "another"}
		},
		Accept: fine,
		Refuse: answers(http.StatusUnauthorized, `{"error": "No such key."}`),
		Outage: answers(http.StatusInternalServerError, "oops"),
	})
}

// TestAProgramsTestSaysWhatItFound holds what stands beside the Test of a form whose
// program looks at it.
func TestAProgramsTestSaysWhatItFound(t *testing.T) {
	const keys = "https://desk.example.com/keys"
	soon := time.Now().Add(48 * time.Hour)
	for name, c := range map[string]struct {
		says any
		err  error
		want string
	}{
		"all is well": {ask.CompanyAnswer{}, nil, "works: Works. Acme Desk accepts it."},
		"what it read": {ask.CompanyAnswer{Facts: []ask.Fact{{Label: "Team", Value: "Acme."}}, Ends: soon}, nil,
			"works: Works. Acme Desk accepts it. | Team: Acme | Expires: " + soon.UTC().Format(time.DateOnly) +
				" | ! It expires soon. Create its replacement before " + soon.UTC().Format(time.DateOnly) + "."},
		"what is left to do": {ask.CompanyAnswer{Found: []ask.Found{
			{Kind: integration.FindingGrantShort, Title: "Audit log", Said: "The key can't read it", Remedy: "Add Audit: Read"},
			{Kind: integration.FindingCoveragePartial, Title: "Old tickets", Said: "Some are hidden."}}}, nil,
			"partly: Not everything works. | ! The key can't read it. Add Audit: Read. | ! Some are hidden. Look at Acme Desk."},
		"where each is done": {ask.CompanyAnswer{Found: []ask.Found{
			{Kind: integration.FindingGrantShort, Title: "Audit log", Said: "The key can't read it", Remedy: "Add Audit: Read", URL: keys},
			{Kind: integration.FindingCoveragePartial, Title: "Old tickets", Said: "Some are hidden.", URL: "http://desk.example.com/old"}}}, nil,
			"partly: Not everything works. | ! The key can't read it. Add Audit: Read. <" + keys + "> | ! Some are hidden. Look at Acme Desk."},
		"what only warns": {ask.CompanyAnswer{Found: []ask.Found{
			{Kind: integration.FindingCoveragePartial, Title: "Old tickets", Said: "Some are hidden."}}}, nil,
			"works: Works. Acme Desk accepts it. | ! Some are hidden. Look at Acme Desk."},
		"what only warns, and where": {ask.CompanyAnswer{Found: []ask.Found{
			{Kind: integration.FindingCoveragePartial, Title: "Old tickets", Said: "Some are hidden.", URL: keys}}}, nil,
			"works: Works. Acme Desk accepts it. | ! Some are hidden. Look at Acme Desk. <" + keys + ">"},
		"a refusal": {ask.CompanyAnswer{Refused: &ask.Refused{Said: "The key is of another account.", Remedy: "Paste one of this"}}, nil,
			"refused: Acme Desk does not work with this. | ! The key is of another account. Paste one of this."},
		"a refusal without a remedy": {ask.CompanyAnswer{Refused: &ask.Refused{Said: "The key is of another account."}}, nil,
			"refused: Acme Desk does not work with this. | ! The key is of another account. Check each answer against Acme Desk."},
		"a refusal that says where": {ask.CompanyAnswer{Refused: &ask.Refused{Said: "The key is of another account.", Remedy: "Paste one of this", URL: keys}}, nil,
			"refused: Acme Desk does not work with this. | ! The key is of another account. Paste one of this. <" + keys + ">"},
		"a refusal whose address no page would open": {ask.CompanyAnswer{Refused: &ask.Refused{Said: "The key is of another account.", Remedy: "Paste one of this", URL: "javascript:alert(1)"}}, nil,
			"refused: Acme Desk does not work with this. | ! The key is of another account. Paste one of this."},
		"a fault": {nil, errors.New("the desk is closed"),
			"unreachable: The Acme Desk module could not say whether this works. Nothing was saved. Try again. | said: the desk is closed"},
		"an answer that is none": {map[string]any{"well": true}, nil,
			"unreachable: The Acme Desk module could not say whether this works. Nothing was saved. Try again. | said: its answer to \"company\" is not in the shape of one"},
	} {
		t.Run(name, func(t *testing.T) {
			p := program(func(ctx context.Context, q asktest.Question) (any, error) {
				if _, err := q.Send(ctx, get(q, "/api/team")); err != nil {
					return nil, err
				}
				return c.says, c.err
			})
			srv := httptest.NewServer(answers(http.StatusOK, `{}`))
			defer srv.Close()
			verdict, err := connected(t, programmed(t), "").Probe("", variables{}.read, connection.Means{Asker: p.asks})(t.Context(), setup.Check{
				Field: "key", Value: func(field string) string {
					return map[string]string{"url": srv.URL, "plan": "team", "key": "sk-typed"}[field]
				}})
			if err != nil {
				t.Fatal(err)
			}
			setuptest.Said(t, "the test", verdict, "sk-typed")
			got := shown(verdict)
			if rest, ok := strings.CutPrefix(got, c.want); !ok || strings.Contains(rest, "<") {
				t.Errorf("it says\n %s\nwant\n %s", got, c.want)
			}
		})
	}
}

// TestAFormTheVendorWasNotAskedAboutIsNeitherRightNorWrong holds that a test says "Works" only
// where the vendor answered something: a program with nothing to ask yet says that all is well,
// and so may one that got no answer. Mutation: take the program's word for the vendor's.
func TestAFormTheVendorWasNotAskedAboutIsNeitherRightNorWrong(t *testing.T) {
	gone := httptest.NewServer(nil)
	gone.Close()
	head, rest, _ := strings.Cut(moduletest.Robots, "\nagent:\n")
	_, auth, _ := strings.Cut(rest, "\nauth:\n")
	auth, _, _ = strings.Cut(auth, "  agent:\n")
	well := program(func(context.Context, asktest.Question) (any, error) { return ask.CompanyAnswer{}, nil })
	for name, c := range map[string]struct {
		definition, company string
		p                   program
		want                string
	}{
		"nobody is on": {programmed(t), "", well, "unchecked: Nothing to test yet. Crewlet asks Acme Desk once an agent is on."},
		"somebody is on": {programmed(t), "integrations: {desk: {settings: {url: \"https://desk.example.com\", plan: team, key: k}}}\n" +
			"roles: [{name: Bo}, {name: Ada, integrations: {desk: {enabled: true}}}]\n", well,
			"unchecked: Nothing to test here. Crewlet asks Acme Desk for each agent that is on."},
		"it is nobody's": {head + "\nauth:\n" + auth, "", well,
			"unchecked: Nothing to test yet. Crewlet asks Acme Robots once something needs it."},
		"what the program says of it": {programmed(t), "", func(context.Context, asktest.Question) (any, error) {
			return ask.CompanyAnswer{Facts: []ask.Fact{{Label: "Team", Value: "Acme"}}}, nil
		}, "unchecked: Nothing to test yet. Crewlet asks Acme Desk once an agent is on. | Team: Acme"},
		"it was asked in vain": {programmed(t), "", func(ctx context.Context, q asktest.Question) (any, error) {
			_, _ = q.Send(ctx, get(q, "/api/team"))
			return ask.CompanyAnswer{}, nil
		}, "unreachable: Acme Desk could not be reached: the connection was refused or timed out."},
	} {
		t.Run(name, func(t *testing.T) {
			verdict, err := connected(t, c.definition, c.company).Probe("", variables{}.read, connection.Means{Asker: c.p.asks})(t.Context(), setup.Check{
				Field: "key", Value: func(field string) string {
					return map[string]string{"url": gone.URL, "plan": "team", "key": "sk-typed"}[field]
				}})
			if err != nil {
				t.Fatal(err)
			}
			setuptest.Said(t, "the test", verdict, "sk-typed")
			if got := shown(verdict); !strings.HasPrefix(got, c.want) {
				t.Errorf("it says\n %s\nwant\n %s", got, c.want)
			}
		})
	}
}

// A PASS THAT MET A PROGRAM STILL GETTING READY says so, and not that the vendor or the
// module is at fault. Mutation: hand a person the run's own line.
func TestAPassSaysThatTheProgramIsNotReady(t *testing.T) {
	notReady := program(func(context.Context, asktest.Question) (any, error) {
		return nil, &host.RunError{Module: "desk", Reason: host.NotReady, Why: "it is still getting ready", Err: context.DeadlineExceeded}
	})
	l := lookWith(t, ready, variables{"KEY": "k"}, nil, notReady)
	_, err := l.Converge(t.Context(), l.pass)
	if plain, ok := errors.AsType[*integration.Plain](err); !ok || plain.Unreached || plain.Says != "Acme Desk is still getting ready on this server." {
		t.Errorf("the pass says %#v", err)
	}
}

// shut is a way to a vendor that nobody is at.
type shut struct{}

func (shut) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
}

// TestAVendorOutOfReachIsToldInAPersonsWords holds the Test of a form and the pass after its
// save to the same sentence, whether the engine asked or the module's program did, with what
// was said word for word beside it. Mutation: hand a person the program's own line.
func TestAVendorOutOfReachIsToldInAPersonsWords(t *testing.T) {
	const want = "Acme Desk could not be reached: the connection was refused or timed out."
	const raw = "GET https://desk.example.com/api/team: no answer: dial tcp: connection refused"
	gaveUp := program(func(ctx context.Context, q asktest.Question) (any, error) {
		if _, err := q.Send(ctx, get(q, "/api/team")); err != nil {
			return nil, fmt.Errorf("reading the team: %w", err)
		}
		return ask.CompanyAnswer{}, nil
	})
	for name, c := range map[string]struct{ definition, said string }{
		"the engine asks":  {moduletest.Desk, raw},
		"the program asks": {programmed(t), "reading the team: " + raw},
	} {
		t.Run(name, func(t *testing.T) {
			l := lookAt(t, c.definition, ready, variables{"KEY": "k"}, nil)
			sender, err := call.New(call.Options{Definition: l.Module, Connection: l.Name, Stored: l.Stored(l.kept.read),
				HTTP: &http.Client{Transport: shut{}}})
			if err != nil {
				t.Fatal(err)
			}
			l.pass.Sender = sender
			if l.Module.Program != nil {
				if l.pass.Asker, err = gaveUp.asks(l.Connection, sender, l.Stored(l.kept.read)); err != nil {
					t.Fatal(err)
				}
			}
			_, err = l.Converge(t.Context(), l.pass)
			if plain, ok := errors.AsType[*integration.Plain](err); !ok || plain.Says != want || !plain.Unreached || !strings.Contains(plain.Error(), c.said) {
				t.Errorf("the pass says %#v", err)
			}
		})
	}
	gone := httptest.NewServer(nil)
	gone.Close()
	verdict, err := connected(t, programmed(t), "").Probe("", variables{}.read, connection.Means{Asker: gaveUp.asks})(t.Context(), setup.Check{
		Field: "key", Value: func(field string) string {
			return map[string]string{"url": gone.URL, "plan": "team", "key": "sk-typed"}[field]
		}})
	if err != nil || verdict.Outcome != setup.VerifyUnreachable || verdict.Summary != want+setup.NothingSaved || !strings.HasPrefix(verdict.Said, "reading the team: GET "+gone.URL) {
		t.Errorf("the Test says %+v, %v", verdict, err)
	}
	setuptest.Said(t, "the Test", verdict, "sk-typed")
}

// shown is all that a person reads of a verdict.
func shown(verdict setup.Verdict) string {
	got := string(verdict.Outcome) + ": " + verdict.Summary
	for _, f := range verdict.Facts {
		got += " | " + f.Label + ": " + f.Value
	}
	for _, w := range verdict.Warnings {
		got += " | ! " + strings.TrimSpace(w.Title+" "+w.Action)
		if w.ActionURL != "" {
			got += " <" + w.ActionURL + ">"
		}
	}
	if verdict.Said != "" {
		got += " | said: " + verdict.Said
	}
	return got
}

// TestAProgramTestsWhatIsTyped holds that a program is told of the form as it stands
// and not of what is stored, and signs with what is typed.
func TestAProgramTestsWhatIsTyped(t *testing.T) {
	c := connected(t, programmed(t), `integrations:
  desk: {settings: {url: "https://stored.example.com", plan: pro, key: "${STORED}", audit_key: "${STORED}", owner: ada@example.com}}
`)
	var asked ask.CompanyQuestion
	var signed string
	p := program(func(ctx context.Context, q asktest.Question) (any, error) {
		if err := q.Into(&asked); err != nil {
			return nil, err
		}
		_, err := q.Send(ctx, get(q, "/api/team"))
		return ask.CompanyAnswer{}, err
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		signed = r.Header.Get("X-Api-Key")
	}))
	defer srv.Close()
	typed := map[string]string{"url": srv.URL, "plan": "team", "key": "sk-typed"}
	if _, err := c.Probe("", variables{"STORED": "sk-stored"}.read, connection.Means{Asker: p.asks})(t.Context(), setup.Check{
		Field: "key", Value: func(field string) string { return typed[field] },
	}); err != nil {
		t.Fatal(err)
	}
	if signed != "sk-typed" {
		t.Errorf("it signs with %q", signed)
	}
	if asked.Company["url"] != srv.URL || asked.Company["plan"] != "team" || asked.Company["key"] != true || !asked.Test {
		t.Errorf("the program is told %v, test %v", asked.Company, asked.Test)
	}
}

// TestAProgramsFormHasOneTest holds which settings a program's look is made with: all
// of them but one that only proves a delivery.
func TestAProgramsFormHasOneTest(t *testing.T) {
	hooked := strings.NewReplacer("    signing_secret: {secret: true, make: token}\n", "", "{company.signing_secret}", "{company.hook}",
		"    audit_key: {", "    hook: {kind: secret, label: Webhook secret}\n    audit_key: {").Replace(programmed(t))
	var tested, with []string
	for _, r := range connected(t, hooked, "").Requirements("", nil) {
		if r.Checkable {
			tested, with = append(tested, r.Field), append(with, r.CheckWith...)
		}
	}
	if !slices.Equal(tested, []string{"key"}) || !slices.Equal(with, []string{"url", "plan"}) {
		t.Errorf("the Test is beside %v, and needs %v", tested, with)
	}
}

// Without its program a check can't be made, and the look says so rather than that all is well.
func TestALookWithoutItsProgramFails(t *testing.T) {
	l := lookAt(t, programmed(t), ready, variables{"KEY": "sk-1", signer: "made"}, fine)
	if _, err := l.Converge(t.Context(), l.pass); err == nil || !strings.Contains(err.Error(), "nothing to ask the module's program with") {
		t.Errorf("it says %v", err)
	}
}
