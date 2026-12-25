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
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/googlecloud"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/org"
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
	issued int
}

func (v *turnedVendor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch at := v.where(r); at {
	case "":
		http.NotFound(w, r)
	case v.at:
		v.says.write(w)
	default:
		v.issued++
		v.good(w, r, v.issued)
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
	vendor func() *turnedVendor
	engine func(t *testing.T, v *turnedVendor) (*Engine, *Company)
	cases  []vendorCase
}

func answersOfEveryIssuer() map[integration.Kind]issuerAnswers {
	in := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }
	return map[integration.Kind]issuerAnswers{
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
			engine: func(t *testing.T, v *turnedVendor) (*Engine, *Company) {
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
			engine: func(t *testing.T, v *turnedVendor) (*Engine, *Company) {
				return awsEngine(t, &http.Client{Transport: vendorHere{v}})
			},
			cases: slices.Concat(noVendorsWord("broker", "role"), []vendorCase{
				{name: "a throttle", at: "broker", passes: true, says: rolesAnywhereSays(400, "ThrottlingException")},
				{name: "a throttle", at: "role", passes: true, says: stsSays(400, "ThrottlingException")},
				{name: "a throttle by its old name", at: "role", passes: true, says: stsSays(400, "Throttling")},
				{name: "a request it does not take", at: "broker", says: rolesAnywhereSays(400, "ValidationException")},
				{name: "a request it finds too old", at: "role", says: stsSays(400, "RequestExpired")},
				{name: "a Region switched off", at: "role", says: stsSays(403, "RegionDisabledException")},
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
			engine: func(t *testing.T, v *turnedVendor) (*Engine, *Company) {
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
	for _, issuer := range (&Engine{}).seatIssuers() {
		if _, ok := answers[issuer.kind()]; !ok {
			t.Errorf("%s issues credentials and no case here says what its vendor's no is", issuer.kind())
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(answers)) {
		a := answers[kind]
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			run := func(t *testing.T) {
				v := a.vendor()
				e, c := a.engine(t, v)
				seat := c.Org.AgentSeatByHandle("builder")
				var variable string
				for _, issuer := range e.seatIssuers() {
					if issuer.kind() == kind {
						variable = issuer.variable(c, "builder")
					}
				}
				seat.Sandbox = &org.RoleSandbox{Env: map[string]string{"HELD": "${" + variable + "}"}}
				agent := launchable(t, c, seat)
				for _, tc := range a.cases {
					name := tc.at + ": " + tc.name
					v.at = ""
					first := givenNow(t, e, c, seat, agent)
					if first.Renew == nil || first.Env["HELD"] == "" {
						t.Fatalf("%s: the premise: the box is given a credential it can read again, not %v", name, first.Env)
					}
					v.at, v.says = tc.at, tc.says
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
				first := givenNow(t, e, c, seat, agent)
				e.environ = config.MapSource{}
				if got, want := first.Renew(t.Context()).Env["HELD"], first.Env["HELD"]; got != want || want == "" {
					t.Errorf("with the connection's own secret not read, the job is given %q, want %q", got, want)
				}
			}
			if a.bubble {
				synctest.Test(t, run)
				return
			}
			run(t)
		})
	}
}

// A REFUSAL WHILE GOOGLE IS STILL APPLYING THE GRANT IS NO CLEAR NO: it can refuse a
// token it issued a moment ago.
//
// Mutation: ask Google's list alone.
func TestARefusalOfAGrantStillSettlingKeepsTheToken(t *testing.T) {
	t.Parallel()
	a := answersOfEveryIssuer()[integration.KindGoogleCloud]
	v := a.vendor()
	v.at, v.says = "account", googleSays(403, "PERMISSION_DENIED", "denied", "IAM_PERMISSION_DENIED")
	c := googleCloudCompany(t)
	for made, no := range map[time.Duration]bool{0: false, googlecloud.GrantSettle + time.Minute: true} {
		e := googleCloudEngine(t, c, &seatGoogle{client: &http.Client{Transport: vendorHere{v}}}, time.Now().Add(-made))
		_, tokens := e.seatResolver(t.Context(), c, c.Org.AgentSeatByHandle("builder"), runTokenLife)
		tokens.Lookup(tokens.name)
		if got := tokens.withdrawn(); got != no {
			t.Errorf("refused %s after the grant: withdrawn = %v, want %v", made, got, no)
		}
	}
}
