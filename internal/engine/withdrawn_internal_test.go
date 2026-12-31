package engine

import (
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// vendorSays is one answer of a vendor's: its status, a header, and its body, cut
// off on its way where cut says so.
type vendorSays struct {
	status int
	header [2]string
	body   string
	cut    bool
}

func (a vendorSays) write(w http.ResponseWriter) {
	kind := "application/json"
	if strings.HasPrefix(a.body, "<") {
		kind = "text/html"
	}
	w.Header().Set("Content-Type", kind)
	if a.header[0] != "" {
		w.Header().Set(a.header[0], a.header[1])
	}
	if a.cut {
		w.Header().Set("Content-Length", strconv.Itoa(len(a.body)+64))
	}
	w.WriteHeader(a.status)
	_, _ = io.WriteString(w, a.body)
}

// vendorHere is a transport that hands every request to a handler of this process,
// so its caller's clock may be a bubble's. A body shorter than its length ends as a
// connection cut off does.
type vendorHere struct{ http.Handler }

func (h vendorHere) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	res := rec.Result()
	res.Request = req
	if n, err := strconv.Atoi(res.Header.Get("Content-Length")); err == nil && n > rec.Body.Len() {
		res.Body = io.NopCloser(io.MultiReader(rec.Body, cutOff{}))
	}
	return res, nil
}

type cutOff struct{}

func (cutOff) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// turnedVendor is a vendor that issues, but for the endpoint a case turns: it
// answers there as the case has it.
type turnedVendor struct {
	at   string
	says vendorSays
	good func(w http.ResponseWriter, r *http.Request, issued int)
	// where names r's endpoint, "" for one the vendor does not have.
	where  func(r *http.Request) string
	issued atomic.Int64 // a launch and the poll ask for several at once
}

func (v *turnedVendor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch at := v.where(r); at {
	case "":
		http.NotFound(w, r)
	case v.at:
		v.says.write(w)
	default:
		v.good(w, r, int(v.issued.Add(1)))
	}
}

// vendorCase is one answer at one endpoint: whether it is the vendor's clear no, and
// whether the story told of it promises that a wait clears it.
type vendorCase struct {
	name, at   string
	says       vendorSays
	no, passes bool
}

// noVendorsWord is the answers that are no vendor's word, at each of endpoints.
func noVendorsWord(endpoints ...string) []vendorCase {
	var out []vendorCase
	for _, at := range endpoints {
		out = append(out,
			vendorCase{name: "cut off", at: at, says: vendorSays{status: 200, body: `{"token": "cut`, cut: true}, passes: true},
			vendorCase{name: "a server's fault", at: at, says: vendorSays{status: 503, body: `{"message": "later"}`}, passes: true},
			vendorCase{name: "a gateway's", at: at, says: vendorSays{status: 502, body: "<html><title>Bad Gateway</title></html>"},
				passes: true},
			vendorCase{name: "a page", at: at, says: vendorSays{status: 200, body: "<html><title>Sign in</title></html>"}, passes: true},
			vendorCase{name: "nothing", at: at, says: vendorSays{status: 200}, passes: true},
			vendorCase{name: "too many requests", at: at, says: vendorSays{status: 429, body: `{"message": "slow down"}`}, passes: true},
			vendorCase{name: "a proxy's refusal", at: at, says: vendorSays{status: 403, body: "<html><title>Forbidden</title></html>"}},
			vendorCase{name: "a proxy's missing page", at: at,
				says: vendorSays{status: 404, body: "<html><title>404 Not Found</title></html>"}},
		)
	}
	return out
}

// issuerAnswers is, for an issuer of the build's, its vendor stood in for, what
// that answers, and an engine on it whose builder is issued from it. What it issues
// has less life than a launch asks for, so each read asks the vendor again.
type issuerAnswers struct {
	bubble bool // its client waits between attempts, so a case runs on a bubble's clock

	// holds is how long every read is served what was issued last, or the vendor's
	// last no: a case lets it go by before it reads. For an issuer in a bubble alone.
	holds time.Duration

	vendor func() *turnedVendor
	engine func(t *testing.T, v http.Handler) (*Engine, *Company)
	cases  []vendorCase
}

// run runs an issuer's test, in a bubble where its client waits. wait lets go by what
// the issuer holds: outside a bubble there is nothing to wait for.
func (a issuerAnswers) run(t *testing.T, test func(t *testing.T, wait func())) {
	if !a.bubble {
		test(t, func() {})
		return
	}
	synctest.Test(t, func(t *testing.T) { test(t, func() { time.Sleep(a.holds) }) })
}

func answersOfEveryIssuer() map[integration.Kind]issuerAnswers {
	return map[integration.Kind]issuerAnswers{deskName: deskAnswers()}
}

// ONLY A VENDOR'S CLEAR NO TAKES A CREDENTIAL AWAY AS A BOX STARTS, held for every
// issuer of the build at every call it makes to issue one: an answer cut off, not
// readable or not the vendor's, a server's fault, a throttle in each form it takes,
// and a refusal of anything but the seat leave the job the one issued before. Each
// vendor's real refusals of a seat take it, or a seat that lost its access would
// keep it. A connection whose own secret does not resolve is no vendor's word either.
//
// Mutations, each red: judge by the story told (refusal) again; drop any row of a
// vendor's list, or its status, or its code; take a limit's message for a refusal;
// read a throttle by its status alone; hand on what the SDK makes of an empty answer.
func TestOnlyAVendorsClearNoTakesACredentialAway(t *testing.T) {
	t.Parallel()
	answers := answersOfEveryIssuer()
	for _, issuer := range (&Engine{}).seatIssuers(nil) {
		if _, ok := answers[issuer.kind()]; !ok {
			t.Errorf("%s issues credentials and no case here says what its vendor's no is", issuer.kind())
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(answers)) {
		a := answers[kind]
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			a.run(t, func(t *testing.T, wait func()) {
				v := a.vendor()
				e, c := a.engine(t, v)
				seat := c.Org.AgentSeatByHandle("builder")
				var variable string
				for _, issuer := range e.seatIssuers(c) {
					if issuer.kind() == kind {
						variable = issuer.variable(c, "builder")
					}
				}
				seat.Sandbox = &org.RoleSandbox{Env: map[string]string{"HELD": "${" + variable + "}"}}
				agent := launchable(t, c, seat)
				for _, tc := range a.cases {
					name := tc.at + ": " + tc.name
					v.at = ""
					wait()
					first := givenNow(t, e, c, seat, agent)
					if first.Renew == nil || first.Env["HELD"] == "" {
						t.Fatalf("%s: the premise: the box is given a credential it can read again, not %v", name, first.Env)
					}
					v.at, v.says = tc.at, tc.says
					wait()
					want := first.Env["HELD"]
					if tc.no {
						want = ""
					}
					if got := first.Renew(t.Context()).Env["HELD"]; got != want {
						t.Errorf("%s: the job is given %q, want %q", name, got, want)
					}
					_, tokens := e.seatResolver(t.Context(), c, seat, runTokenLife)
					if _, issued := tokens.link(variable).Lookup(variable); issued {
						t.Fatalf("%s: the premise: the vendor issues nothing", name)
					}
					if said, passes := tokens.link(variable).refusal(); passes != tc.passes {
						t.Errorf("%s: told as %q, a wait clears it: %v, want %v", name, said, passes, tc.passes)
					}
				}
				v.at = ""
				wait()
				first := givenNow(t, e, c, seat, agent)
				e.environ = config.MapSource{}
				wait()
				if got, want := first.Renew(t.Context()).Env["HELD"], first.Env["HELD"]; got != want || want == "" {
					t.Errorf("with the connection's own secret not read, the job is given %q, want %q", got, want)
				}
			})
		})
	}
}

// issuedTo is what the build's issuer of kind gives c's builder in, and an executor
// that names it: variable, in its environment and in a setup step's file.
func issuedTo(t *testing.T, e *Engine, c *Company, kind integration.Kind) (seat *org.Role, variable string) {
	t.Helper()
	seat = c.Org.AgentSeatByHandle("builder")
	for _, issuer := range e.seatIssuers(c) {
		if issuer.kind() == kind {
			variable = issuer.variable(c, "builder")
		}
	}
	seat.Sandbox = &org.RoleSandbox{Env: map[string]string{"HELD": "${" + variable + "}"},
		Setup: []org.SandboxSetupStep{{Name: "tool", Files: map[string]string{stepsFile: "${" + variable + "}"}}}}
	return seat, variable
}

const stepsFile = ".tool/token"

// filesWith is each of files that holds what is issued as variable.
func filesWith(files []issuedFile, variable string) []string {
	var out []string
	for _, f := range files {
		if slices.Contains(f.names, variable) {
			out = append(out, f.paths...)
		}
	}
	slices.Sort(out)
	return out
}

// A CREDENTIAL ITS VENDOR TOOK AWAY IS IN NO FILE OF THE JOB THAT STARTS THEN, NOR PUT
// BACK BY THE JOB'S POLL, which asks for less life than the token issued before has
// left: held for every issuer, at every clear no it knows, for its integration's own
// file and a setup step's. On any other answer the poll goes on with that token.
//
// Mutations, each red: have an issuer keep what it holds on a no, each of the three; or
// drop it on every error.
func TestThePollPutsNoWithdrawnCredentialBack(t *testing.T) {
	t.Parallel()
	answers := answersOfEveryIssuer()
	for _, kind := range slices.Sorted(maps.Keys(answers)) {
		a := answers[kind]
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			a.run(t, func(t *testing.T, wait func()) {
				v := a.vendor()
				e, c := a.engine(t, v)
				seat, variable := issuedTo(t, e, c, kind)
				agent := launchable(t, c, seat)
				files := filesWith(e.issuedFiles(c, seat, boxSetup(nil, seat.Sandbox)), variable)
				if len(files) < 2 || !slices.Contains(files, stepsFile) {
					t.Fatalf("the premise: the credential has a file of its integration's and a step's, not %q", files)
				}
				poll := func(box *sandbox.FakeSandbox) {
					e.refreshTokenFiles(t.Context(), nil, sandbox.PendingRun{TurnID: "turn-1", LaunchID: "job-2",
						AgentHandle: "builder"}, box, takesEveryToken)
				}
				for _, tc := range a.cases {
					name := tc.at + ": " + tc.name
					v.at = ""
					wait()
					first := givenNow(t, e, c, seat, agent)
					token := first.Env["HELD"]
					if first.Renew == nil || token == "" {
						t.Fatalf("%s: the premise: the box is given a credential, not %v", name, first.Env)
					}
					v.at, v.says = tc.at, tc.says
					wait()
					given := first.Renew(t.Context())
					box, want := sandbox.NewFakeSandbox("box-1"), token
					if tc.no {
						want = ""
					}
					for _, p := range files {
						if given.IssuedFiles[p] == tc.no {
							t.Errorf("%s: %s may keep its token: %v", name, p, given.IssuedFiles[p])
						}
						box.Put(p, want) // as the launch leaves it
						if !tc.no {
							box.Put(p, "an-older-token")
						}
					}
					poll(box)
					for _, p := range files {
						if got, _ := box.ReadFile(t.Context(), p); string(got) != want {
							t.Errorf("%s: the poll leaves %q in %s, want %q", name, got, p, want)
						}
					}
				}
			})
		})
	}
}

// WHAT IS SWITCHED OFF KEEPS NO FILE of the credential it had: an agent's own part off
// leaves the setup step's file, which its company still names. A poll writes none.
//
// Mutation: tell a step's file kept while its agent is off.
func TestASwitchedOffIntegrationKeepsNoTokensFile(t *testing.T) {
	t.Parallel()
	a := answersOfEveryIssuer()[deskName]
	e, c := a.engine(t, a.vendor())
	seat, variable := issuedTo(t, e, c, deskName)
	agent := launchable(t, c, seat)
	files := filesWith(e.issuedFiles(c, seat, boxSetup(nil, seat.Sandbox)), variable)
	given := givenNow(t, e, c, seat, agent)
	for _, p := range files {
		if !given.IssuedFiles[p] {
			t.Fatalf("the premise: the box may keep the token in %q, not %v", files, given.IssuedFiles)
		}
	}
	off := false
	parts := c.Config.Roles[1].Integrations.Connections
	part := parts[deskName]
	part.Enabled = &off
	parts[deskName] = part
	given = givenNow(t, e, c, seat, agent)
	box := sandbox.NewFakeSandbox("box-1")
	for _, p := range files {
		if given.IssuedFiles[p] {
			t.Errorf("the box may keep what %s holds", p)
		}
		box.Put(p, "")
	}
	e.refreshTokenFiles(t.Context(), nil, sandbox.PendingRun{TurnID: "turn-1", LaunchID: "job-2", AgentHandle: "builder"},
		box, takesEveryToken)
	for _, p := range files {
		if got, _ := box.ReadFile(t.Context(), p); len(got) != 0 {
			t.Errorf("the poll writes %q into %s", got, p)
		}
	}
}
