package engine

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/googlecloud"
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

func githubSays(status int, message string) vendorSays {
	return vendorSays{status: status, body: `{"message": "` + message + `", "documentation_url": "https://docs.github.com/rest"}`}
}

func rolesAnywhereSays(status int, code string) vendorSays {
	return vendorSays{status: status, header: [2]string{"X-Amzn-Errortype", code}, body: `{"message": "refused"}`}
}

func stsSays(status int, code string) vendorSays {
	return vendorSays{status: status, body: `<ErrorResponse><Error><Type>Sender</Type><Code>` + code +
		`</Code><Message>refused</Message></Error></ErrorResponse>`}
}

// stsGives is a session in which STS left keyID or expires out where it is "".
func stsGives(keyID, expires string) vendorSays {
	part := func(name, value string) string {
		if value == "" {
			return ""
		}
		return "<" + name + ">" + value + "</" + name + ">"
	}
	return vendorSays{status: 200, body: "<AssumeRoleResponse><AssumeRoleResult><Credentials>" + part("AccessKeyId", keyID) +
		"<SecretAccessKey>x</SecretAccessKey><SessionToken>t</SessionToken>" + part("Expiration", expires) +
		"</Credentials></AssumeRoleResult></AssumeRoleResponse>"}
}

func googleSays(status int, code, message string, reasons ...string) vendorSays {
	details := []any{}
	for _, r := range reasons {
		details = append(details, map[string]string{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": r})
	}
	body, _ := json.Marshal(map[string]any{"error": map[string]any{
		"code": status, "status": code, "message": message, "details": details}})
	return vendorSays{status: status, body: string(body)}
}

func federationSays(code string) vendorSays {
	return vendorSays{status: 400, body: `{"error": "` + code + `", "error_description": "refused"}`}
}

// issuerAnswers is, for an issuer of the build's, its vendor stood in for, what
// that answers, and an engine on it whose builder is issued from it. What it issues
// has less life than a launch asks for, so each read asks the vendor again.
type issuerAnswers struct {
	bubble bool // its client waits between attempts, so a case runs on a bubble's clock

	// holds is how long every read is served what was issued last, or the vendor's
	// last no: a case lets it go by before it reads. For an issuer in a bubble alone.
	holds time.Duration
	// oneAtATime is an issuer whose reads wait for one another, so none overtakes.
	oneAtATime bool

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
	in := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }
	return map[integration.Kind]issuerAnswers{
		deskName: deskAnswers(),
		integration.KindGitHub: {
			vendor: func() *turnedVendor {
				return &turnedVendor{
					where: func(r *http.Request) string {
						if strings.HasSuffix(r.URL.Path, "/access_tokens") {
							return "token"
						}
						return ""
					},
					good: func(w http.ResponseWriter, _ *http.Request, n int) {
						vendorSays{status: 201, body: fmt.Sprintf(`{"token": "ghs_made_up_%d", "expires_at": %q}`, n,
							in(45*time.Minute))}.write(w)
					}}
			},
			engine: func(t *testing.T, v http.Handler) (*Engine, *Company) {
				srv := httptest.NewServer(v)
				t.Cleanup(srv.Close)
				c := appCompany(t, srv.URL, true)
				return appEngine(t, c), c
			},
			cases: slices.Concat(noVendorsWord("token"), []vendorCase{
				{name: "its primary limit", at: "token", passes: true, says: vendorSays{status: 403,
					header: [2]string{"X-RateLimit-Remaining", "0"}, body: `{"message": "API rate limit exceeded"}`}},
				{name: "a secondary limit with its wait", at: "token", passes: true, says: vendorSays{status: 403,
					header: [2]string{"Retry-After", "60"}, body: `{"message": "You have exceeded a secondary rate limit."}`}},
				{name: "a secondary limit with none", at: "token", passes: true, says: githubSays(403,
					"You have exceeded a secondary rate limit. Please wait a few minutes before you try again.")},
				{name: "a clock it finds wrong", at: "token", says: githubSays(401, "'Expiration time' claim ('exp') is too far in the future")},
				{name: "an address it does not let in", at: "token", says: githubSays(403,
					"the organization has an IP allow list enabled, and your IP address is not permitted to access this resource.")},
				{name: "a request it does not take", at: "token", says: githubSays(422, "Validation failed, or the endpoint has been spammed.")},
				{name: "a no cut off", at: "token", says: vendorSays{status: 403, cut: true, body: `{"message": "This installation has been susp`}},
				{name: "suspended", at: "token", no: true, says: githubSays(403, "This installation has been suspended")},
				{name: "its key taken away", at: "token", no: true, says: githubSays(401, "A JSON web token could not be decoded")},
				{name: "uninstalled", at: "token", no: true, says: githubSays(404, "Not Found")},
				{name: "the app deleted", at: "token", no: true, says: githubSays(404, "Integration not found")},
				{name: "a permission taken away", at: "token", no: true, says: githubSays(422,
					"The permissions requested are not granted to this installation.")},
				{name: "a repository taken away", at: "token", no: true, says: githubSays(422,
					"There is at least one repository that does not exist or is not accessible to the parent installation.")},
			}),
		},
		integration.KindAWS: {
			bubble: true,
			vendor: func() *turnedVendor {
				return &turnedVendor{
					where: func(r *http.Request) string {
						if r.URL.Path == "/sessions" {
							return "broker"
						}
						return "role"
					},
					good: func(w http.ResponseWriter, r *http.Request, n int) {
						if r.URL.Path == "/sessions" {
							vendorSays{status: 201, body: `{"credentialSet": [{"credentials": {"accessKeyId": "ASIABROKER", ` +
								`"secretAccessKey": "s", "sessionToken": "broker", "expiration": "` + in(time.Hour) + `"}}]}`}.write(w)
							return
						}
						_, _ = fmt.Fprintf(w, `<AssumeRoleResponse><AssumeRoleResult><Credentials><AccessKeyId>ASIASEAT%d</AccessKeyId>`+
							`<SecretAccessKey>x</SecretAccessKey><SessionToken>t</SessionToken><Expiration>%s</Expiration>`+
							`</Credentials></AssumeRoleResult></AssumeRoleResponse>`, n, in(9*time.Minute))
					}}
			},
			engine: func(t *testing.T, v http.Handler) (*Engine, *Company) {
				return awsEngine(t, &http.Client{Transport: vendorHere{v}})
			},
			cases: slices.Concat(noVendorsWord("broker", "role"), []vendorCase{
				{name: "a throttle", at: "broker", passes: true, says: rolesAnywhereSays(400, "ThrottlingException")},
				{name: "a throttle", at: "role", passes: true, says: stsSays(400, "ThrottlingException")},
				{name: "a throttle by its old name", at: "role", passes: true, says: stsSays(400, "Throttling")},
				{name: "a request it does not take", at: "broker", says: rolesAnywhereSays(400, "ValidationException")},
				{name: "a request it finds too old", at: "role", says: stsSays(400, "RequestExpired")},
				{name: "a Region switched off", at: "role", says: stsSays(403, "RegionDisabledException")},
				{name: "an empty set", at: "broker", passes: true, says: vendorSays{status: 201, body: `{"credentialSet": [{}]}`}},
				{name: "a session of no expiry", at: "role", passes: true, says: stsGives("ASIASEAT", "")},
				{name: "a session of no key ID", at: "role", passes: true, says: stsGives("", "2099-01-01T00:00:00Z")},
				{name: "the certificate refused", at: "broker", no: true, says: rolesAnywhereSays(403, "AccessDeniedException")},
				{name: "the profile gone", at: "broker", no: true, says: rolesAnywhereSays(404, "ResourceNotFoundException")},
				// TOLD AS SETTLING, the words STS has for a role it does not know yet.
				{name: "the role refused", at: "role", no: true, passes: true, says: stsSays(403, "AccessDenied")},
			}),
		},
		integration.KindGoogleCloud: {
			vendor: func() *turnedVendor {
				return &turnedVendor{
					where: func(r *http.Request) string {
						switch {
						case r.URL.Path == "/v1/token":
							return "federation"
						case strings.Contains(r.URL.Path, gcpProvisioner):
							return "provisioner"
						}
						return "account"
					},
					good: func(w http.ResponseWriter, r *http.Request, n int) {
						says := vendorSays{status: 200, body: `{"access_token": "ya29.federated", "expires_in": 3600}`}
						if r.URL.Path != "/v1/token" {
							life := 45 * time.Minute
							if strings.Contains(r.URL.Path, gcpProvisioner) {
								life = time.Minute // so each read signs in again
							}
							says.body = fmt.Sprintf(`{"accessToken": "ya29.made-up-%d", "expireTime": %q}`, n, in(life))
						}
						says.write(w)
					}}
			},
			engine: func(t *testing.T, v http.Handler) (*Engine, *Company) {
				c := googleCloudCompany(t)
				return googleCloudEngine(t, c, &seatGoogle{client: &http.Client{Transport: vendorHere{v}}},
					time.Now().Add(-time.Hour)), c
			},
			cases: slices.Concat(noVendorsWord("federation", "provisioner", "account"), []vendorCase{
				{name: "a sign-in it could not check", at: "federation", says: federationSays("invalid_grant")},
				{name: "a token it does not know", at: "account", says: googleSays(401, "UNAUTHENTICATED", "invalid credentials")},
				{name: "an API switched off", at: "account", says: googleSays(403, "PERMISSION_DENIED", "has not been used", "SERVICE_DISABLED")},
				{name: "a request it does not take", at: "account", says: googleSays(400, "INVALID_ARGUMENT", "invalid scope")},
				{name: "its quota", at: "account", passes: true, says: googleSays(429, "RESOURCE_EXHAUSTED", "Quota exceeded")},
				{name: "the provider gone", at: "federation", no: true, says: federationSays("invalid_target")},
				{name: "the provider refusing", at: "federation", no: true, says: federationSays("unauthorized_client")},
				{name: "the provisioner refused", at: "provisioner", no: true, says: googleSays(403, "PERMISSION_DENIED", "denied")},
				{name: "the grant taken away", at: "account", no: true,
					says: googleSays(403, "PERMISSION_DENIED", "denied", "IAM_PERMISSION_DENIED")},
				{name: "the account gone", at: "account", no: true, says: googleSays(404, "NOT_FOUND", "Not found; Gaia id not found")},
				{name: "the account disabled", at: "account", no: true, says: googleSays(400, "FAILED_PRECONDITION", "The service account is disabled.")},
			}),
		},
	}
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

// overtakenVendor issues, and is asked for a credential twice at once: its yes to the
// first is on its way until it has said no to the second.
type overtakenVendor struct {
	*turnedVendor
	asked, said chan struct{}

	mu    sync.Mutex
	calls int
}

func (v *overtakenVendor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.where(r) == v.at {
		if v.calls++; v.calls > 1 {
			v.says.write(w)
			return
		}
		v.mu.Unlock()
		close(v.asked)
		<-v.said
		v.mu.Lock()
	}
	v.issued++
	v.good(w, r, v.issued)
}

// A TOKEN ISSUED BEFORE ITS VENDOR'S NO DOES NOT COME BACK AFTER IT, where two asked at
// once and the yes arrives last: neither its reader nor a later one is handed it.
//
// Mutation, red for each issuer: hold what it is answered whatever was said meanwhile.
func TestATokenOvertakenByANoIsHandedToNobody(t *testing.T) {
	t.Parallel()
	answers := answersOfEveryIssuer()
	last := map[integration.Kind]string{integration.KindGitHub: "token", integration.KindAWS: "role",
		integration.KindGoogleCloud: "account"}
	for _, kind := range slices.Sorted(maps.Keys(answers)) {
		a := answers[kind]
		if a.oneAtATime {
			continue
		}
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			a.run(t, func(t *testing.T, _ func()) {
				v := &overtakenVendor{turnedVendor: a.vendor(), asked: make(chan struct{}), said: make(chan struct{})}
				i := slices.IndexFunc(a.cases, func(tc vendorCase) bool { return tc.no && tc.at == last[kind] })
				v.at, v.says = a.cases[i].at, a.cases[i].says
				e, c := a.engine(t, v)
				seat, variable := issuedTo(t, e, c, kind)
				read := func(life time.Duration) string {
					_, tokens := e.seatResolver(t.Context(), c, seat, life)
					token, _ := tokens.link(variable).Lookup(variable)
					return token
				}
				first := make(chan string, 1)
				go func() { first <- read(runTokenLife) }()
				<-v.asked
				if got := read(runTokenLife); got != "" {
					t.Errorf("the premise: the second is told no, not handed %q", got)
				}
				close(v.said)
				if got := <-first; got != "" {
					t.Errorf("the first is handed %q, issued before the no", got)
				}
				if got := read(refreshTokenLife); got != "" {
					t.Errorf("a later reader is handed %q, issued before the no", got)
				}
			})
		})
	}
}

// WHAT IS SWITCHED OFF KEEPS NO FILE of the credential it had, whichever is off: the
// agent's own part leaves the setup step's file, which its company still names, and the
// integration none. A poll writes neither.
//
// Mutation: tell a step's file kept while its agent is off.
func TestASwitchedOffIntegrationKeepsNoTokensFile(t *testing.T) {
	t.Parallel()
	a := answersOfEveryIssuer()[integration.KindGitHub]
	v := a.vendor()
	e, c := a.engine(t, v)
	seat, variable := issuedTo(t, e, c, integration.KindGitHub)
	agent := launchable(t, c, seat)
	files := filesWith(e.issuedFiles(c, seat, boxSetup(nil, seat.Sandbox)), variable)
	if given := givenNow(t, e, c, seat, agent); len(given.IssuedFiles) != len(files) || !given.IssuedFiles[stepsFile] {
		t.Fatalf("the premise: the box may keep the token in %q, not %v", files, given.IssuedFiles)
	}
	for name, off := range map[string]func(){
		"the agent":       func() { seat.GitHub.Enabled = false },
		"the integration": func() { c.Config.Integrations.GitHub.Enabled = false },
	} {
		seat.GitHub.Enabled, c.Config.Integrations.GitHub.Enabled = true, true
		off()
		given := givenNow(t, e, c, seat, agent)
		box := sandbox.NewFakeSandbox("box-1")
		for _, p := range files {
			if given.IssuedFiles[p] {
				t.Errorf("%s off: the box may keep what %s holds", name, p)
			}
			box.Put(p, "")
		}
		e.refreshTokenFiles(t.Context(), nil, sandbox.PendingRun{TurnID: "turn-1", LaunchID: "job-2", AgentHandle: "builder"},
			box, takesEveryToken)
		for _, p := range files {
			if got, _ := box.ReadFile(t.Context(), p); len(got) != 0 {
				t.Errorf("%s off: the poll writes %q into %s", name, got, p)
			}
		}
	}
}

// A REFUSAL WHILE GOOGLE IS STILL APPLYING THE GRANT IS NO CLEAR NO: it can refuse a
// token it issued a moment ago, which every reader goes on with.
//
// Mutations, each red: ask Google's list alone; drop the token held on it.
func TestARefusalOfAGrantStillSettlingKeepsTheToken(t *testing.T) {
	t.Parallel()
	a := answersOfEveryIssuer()[integration.KindGoogleCloud]
	c := googleCloudCompany(t)
	for made, no := range map[time.Duration]bool{0: false, googlecloud.GrantSettle + time.Minute: true} {
		v := a.vendor()
		e := googleCloudEngine(t, c, &seatGoogle{client: &http.Client{Transport: vendorHere{v}}}, time.Now().Add(-made))
		read := func(life time.Duration) (*seatToken, string) {
			_, tokens := e.seatResolver(t.Context(), c, c.Org.AgentSeatByHandle("builder"), life)
			token, _ := tokens.Lookup(tokens.name)
			return tokens, token
		}
		if _, token := read(runTokenLife); token == "" {
			t.Fatal("the premise: Google issues a token")
		}
		v.at, v.says = "account", googleSays(403, "PERMISSION_DENIED", "denied", "IAM_PERMISSION_DENIED")
		tokens, _ := read(runTokenLife)
		if got := tokens.withdrawn(); got != no {
			t.Errorf("refused %s after the grant: withdrawn = %v, want %v", made, got, no)
		}
		if _, token := read(refreshTokenLife); (token == "") != no {
			t.Errorf("refused %s after the grant, the poll is handed %q, want one: %v", made, token, !no)
		}
	}
}
