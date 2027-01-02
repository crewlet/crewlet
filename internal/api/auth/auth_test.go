package auth_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// guard builds a guard over a Tier A shaped by the mutator.
func guard(t *testing.T, mutate func(*config.APIAuth)) *auth.Guard {
	t.Helper()
	b := config.DefaultBootstrap()
	if mutate != nil {
		mutate(&b.API.Auth)
	}
	return auth.New(&b, fleettime.New(nil, nil))
}

func withTokens(tokens ...config.APIToken) func(*config.APIAuth) {
	return func(a *config.APIAuth) { a.Tokens = tokens }
}

// serve runs one request through the guard and returns the response and the
// credential a write the handler made would be attributed through.
func serve(t *testing.T, g *auth.Guard, method, path, header string) (*http.Response, string) {
	t.Helper()
	var seen string
	handler := g.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if principal, how := iam.From(r.Context()); how == iam.Resolved {
			seen = auth.AttributionOf(r.Context()).OperatorID
			if seen != iam.ActorFor(principal).OperatorID {
				t.Errorf("the attribution a write takes (%q) is not the "+
					"principal's own (%q)", seen, iam.ActorFor(principal).OperatorID)
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(method, path, nil)
	if header != "" {
		req.Header.Set("Authorization", header)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Result(), seen
}

// --- what the guard covers ---------------------------------------------- //

// EVERY GUARDED ROUTE NEEDS A CREDENTIAL, READS INCLUDED, and the method no
// longer enters into it.
//
// This asserted the opposite until `allow_anonymous_read` was deleted: a GET
// of /events served without one, by default, and /events and
// /agents/{id}/sessions carry full LLM transcripts — prompts, tool arguments,
// command output.
func TestEveryGuardedRouteNeedsACredentialWhateverTheMethod(t *testing.T) {
	t.Parallel()
	// THROUGH THE MIDDLEWARE, because the method is what this case is
	// about and [auth.Unguarded] does not take one: asked of the predicate,
	// the loop below would be one tautology repeated seven times. The
	// middleware is where a verb could still be branched on, so it is the
	// only place the claim can be held.
	g := guard(t, withTokens(config.APIToken{ID: "founder", Token: "secret"}))

	for _, method := range []string{
		"GET", "HEAD", "OPTIONS", "POST", "PUT", "PATCH", "DELETE",
	} {
		for _, path := range []string{"/events", "/agents", "/agents/x/sessions"} {
			res, _ := serve(t, g, method, path, "")
			if res.StatusCode != http.StatusUnauthorized {
				t.Errorf("%s %s answered %d without a credential, want 401",
					method, path, res.StatusCode)
			}
		}
	}
	// The counterfactual: the credential IS served, or the case above would
	// pass on a guard that refused everything.
	if res, _ := serve(t, g, http.MethodGet, "/events", "Bearer secret"); res.StatusCode != http.StatusOK {
		t.Errorf("a valid credential answered %d", res.StatusCode)
	}
}

// THE SURFACES THAT CARRY THE COMPANY ITSELF ARE GUARDED, reads included, and
// so is everything beneath each of them.
//
// None of these may land on [auth.Unguarded]'s exemption list, the one edit
// that would open them; each READ is as sensitive as a write:
//
//   - /config: the company document, org chart and ${VAR} names.
//   - /secrets: even the listing says which credentials a company holds.
//   - /setup: which credentials are NOT configured.
//   - /operator: moves work, writes the knowledge base; deliberately not under
//     /mcp/, exempt wholesale for the sandbox bridge.
//   - /worklet, /doclet/pages: a write with nobody behind it has no author.
func TestTheCompanysOwnSurfacesAreGuardedEvenForReads(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{
		"/config", "/secrets", "/setup", "/operator", "/worklet", "/doclet/pages",
	} {
		for _, path := range []string{
			prefix, prefix + "/", prefix + "/anything",
			prefix + "/deep/er?reveal=true",
		} {
			if auth.Unguarded(path) {
				t.Errorf("%s is exempt from the guard", path)
			}
		}
	}
}

// THE CONTROL FOR THE RULE ABOVE. If every path were guarded the assertion
// would pass for the wrong reason, so the exemptions have to still exempt —
// and they are the only thing that does.
func TestOnlyTheDeclaredExemptionsAreUnguarded(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/health", "/ready", "/", "/webhooks/slack", "/fleet/link", "/fleet/join/000g40r4",
		"/fleet/join/000g40r4/programs/abc", "/join.sh"} {
		if !auth.Unguarded(path) {
			t.Errorf("%s is declared exempt and was guarded anyway", path)
		}
	}
	for _, path := range []string{"/events", "/fleet", "/fleet/link/all", "/fleet/nodes", "/fleet/join", "/fleet/joins",
		"/fleet/joins/000g40r4"} {
		if auth.Unguarded(path) {
			t.Errorf("%s is not exempt and was served without a credential", path)
		}
	}
}

// THE SIGN-OUT OF THIS SESSION IS EXEMPT, AND NO OTHER SIGN-OUT IS.
//
// A sign-out clears the cookie whatever the node can read; guarded, a node that
// could not read its identity estate would answer 503 and nobody could sign out
// there. The one ending THIS session verifies every bearer itself, so needs no
// guard. Signing out everywhere and ending a named session act on a caller the
// guard resolved; exempting them, or a /auth/logout/ prefix, would be a
// credential surface behind no credential.
//
// Mutation: drop the sign-out from the exact set and its row is guarded;
// exempt a prefix and the last two rows are served without a credential.
func TestOnlyThisSessionsSignOutIsUnguarded(t *testing.T) {
	t.Parallel()
	for path, exempt := range map[string]bool{
		auth.PathAuthLogout: true,
		"/auth/logout/all":  false,
		"/auth/logout/018f3a9c-0000-7000-8000-0000000000bb": false,
	} {
		if auth.Unguarded(path) != exempt {
			t.Errorf("%s: unguarded = %v, want %v", path, !exempt, exempt)
		}
	}
}

func TestTheProbesAndTheShellAreNeverGuarded(t *testing.T) {
	t.Parallel()
	// An orchestrator has no token, and a liveness check that 401s is a
	// liveness check that fails. The page that prompts for a token cannot
	// itself require one.
	for _, path := range []string{
		"/", "/health", "/ready", "/dashboard", "/favicon.ico",
		"/health/", "/ready/", "/dashboard/",
		"/static/dashboard/app.js", "/webhooks/slack", "/otlp/tok/v1/traces",
		// The MCP bridge: a harness inside a sandbox holds no API
		// token, and giving it one would hand a box the credential that
		// reads the whole company. Its per-run signed token IS the check.
		"/mcp/tok",
		// A trip's two pages: whoever is back from the app without a session
		// is told so on one of them.
		"/trips/desk", "/trips/desk/go",
	} {
		if !auth.Unguarded(path) {
			t.Errorf("%s was guarded", path)
		}
	}
}

// AN ARTIFACT'S LINK IS SERVED WITHOUT A CREDENTIAL, AND THE ARTIFACTS API IS
// NOT (ADR-0200). The two differ by one letter, so a prefix written as
// `/artifact` would exempt the whole JSON surface. Mutation: exempt
// `/artifact` without its slash, and every API row is served to nobody.
func TestAnArtifactsLinkIsUnguardedAndTheArtifactsAPIIsNot(t *testing.T) {
	t.Parallel()
	const id = "0b9d2a52-6d1c-4f0e-9a51-2a7f3c1d9e32"
	for path, exempt := range map[string]bool{
		"/artifact/1edtmamd3m5xg3kd1ssy7x1sw8": true,
		"/artifact/" + id:                      true,
		"/artifacts":                           false,
		"/artifacts/" + id:                     false,
		"/artifacts/" + id + "/frames":         false,
		"/artifactsx/" + id:                    false,
	} {
		if auth.Unguarded(path) != exempt {
			t.Errorf("%s: unguarded = %v, want %v", path, !exempt, exempt)
		}
	}
}

func TestASiblingOfAProbeIsGuarded(t *testing.T) {
	t.Parallel()
	// The exact/prefix split is the point. As prefixes, /health and /ready
	// would silently have exempted any future route merely starting with
	// those letters, on the day it was added.
	for _, path := range []string{"/health-admin", "/readyz-reset", "/healthz", "/dashboards"} {
		if auth.Unguarded(path) {
			t.Errorf("%s was exempted as if it were a probe", path)
		}
	}
}

func TestOnlyOneTrailingSlashIsNormalised(t *testing.T) {
	t.Parallel()
	// A load balancer probing /health/ must not be 401'd — the guard runs
	// before routing, so the mux's own redirect never happens. But the
	// normalisation must not widen anything beyond that one spelling.
	if !auth.Unguarded("/health/") {
		t.Error("/health/ was guarded, so a probe with a trailing slash 401s")
	}
	for _, path := range []string{"/health//", "/health/sub", "//health"} {
		if auth.Unguarded(path) {
			t.Errorf("%s was exempted by the trailing-slash normalisation", path)
		}
	}
	// The root is one character and must not be normalised into "".
	if !auth.Unguarded("/") {
		t.Error("/ was guarded")
	}
}

// --- the token comparison ------------------------------------------------ //

func TestAValidTokenAuthenticatesAsItsOperator(t *testing.T) {
	t.Parallel()
	g := guard(t, withTokens(
		config.APIToken{ID: "founder", Token: "secret-a"},
		config.APIToken{ID: "ci", Token: "secret-b"},
	))
	// THROUGH THE MIDDLEWARE, which is the only path a bearer takes: each
	// token resolves to its own login, and never to its neighbour's.
	for id, token := range map[string]string{"founder": "secret-a", "ci": "secret-b"} {
		res, seen := serve(t, g, "POST", "/agents", "Bearer "+token)
		if res.StatusCode != http.StatusOK || seen != iam.TokenLogin(id) {
			t.Errorf("token for %q resolved to %q (%d)", id, seen, res.StatusCode)
		}
	}
}

func TestAWrongOrMissingTokenAuthenticatesAsNobody(t *testing.T) {
	t.Parallel()
	g := guard(t, withTokens(config.APIToken{ID: "founder", Token: "secret"}))
	for _, candidate := range []string{"", "wrong", "secre", "secrett", "SECRET"} {
		res, seen := serve(t, g, "POST", "/agents", "Bearer "+candidate)
		if res.StatusCode != http.StatusUnauthorized || seen != "" {
			t.Errorf("%q authenticated as %q (%d)", candidate, seen, res.StatusCode)
		}
	}
}

func TestTheBearerSchemeIsCaseInsensitiveAndTrimmed(t *testing.T) {
	t.Parallel()
	// Clients spell it every way, and a scheme comparison that was
	// case-sensitive would reject a conforming client for its
	// capitalisation.
	g := guard(t, withTokens(config.APIToken{ID: "founder", Token: "secret"}))
	for _, header := range []string{"Bearer secret", "bearer secret", "BEARER secret", "Bearer   secret  "} {
		res, seen := serve(t, g, "POST", "/agents", header)
		if res.StatusCode != http.StatusOK {
			t.Errorf("%q: status = %d", header, res.StatusCode)
		}
		if seen != "token:founder" {
			t.Errorf("%q: operator = %q", header, seen)
		}
	}
}

func TestANonBearerHeaderIsRefused(t *testing.T) {
	t.Parallel()
	g := guard(t, withTokens(config.APIToken{ID: "founder", Token: "secret"}))
	for _, header := range []string{"secret", "Basic c2VjcmV0", "Bearer", "bearertoken"} {
		res, _ := serve(t, g, "POST", "/agents", header)
		if res.StatusCode != http.StatusUnauthorized {
			t.Errorf("%q: status = %d, want 401", header, res.StatusCode)
		}
	}
}

// --- the postures -------------------------------------------------------- //

func TestNoTokensRefusesEveryGuardedRoute(t *testing.T) {
	t.Parallel()
	// NO LONGER A POSTURE ANYBODY SHOULD BE IN, which config refuses once
	// the API is served — but the guard must not fail, so what it does
	// here is still worth pinning: no candidate can match, so everything
	// but the exemptions answers 401. It used to serve every read.
	g := guard(t, nil)

	for _, tc := range []struct{ method, path string }{
		{"GET", "/events"}, {"POST", "/agents"},
		{"GET", "/config"}, {"POST", "/config/revisions"},
	} {
		res, _ := serve(t, g, tc.method, tc.path, "Bearer anything")
		if res.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s = %d, want 401: no token can match", tc.method, tc.path, res.StatusCode)
		}
	}
	// The exemptions still serve, or the assertion above would pass on a
	// guard that refused literally everything.
	if res, _ := serve(t, g, "GET", "/health", ""); res.StatusCode != http.StatusOK {
		t.Errorf("the liveness probe = %d, want it served", res.StatusCode)
	}
}

func TestNoBootstrapAtAllStillGuardsWrites(t *testing.T) {
	t.Parallel()
	// Tier A supplies the POSTURE, never the existence of a check. The
	// hole is a middleware mounted only when Tier A is present while the
	// /config write surface is gated on a store being configured — two
	// independent conditions deciding one security property.
	g := auth.New(nil, fleettime.New(nil, nil))
	res, _ := serve(t, g, "POST", "/agents", "Bearer anything")
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401 with no Tier A at all", res.StatusCode)
	}
	if res, _ := serve(t, g, "GET", "/events", ""); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("reads = %d, want 401: with no Tier A nobody has said who "+
			"may act, and the read surface carries every LLM transcript this "+
			"company has produced", res.StatusCode)
	}
}

func TestARefusalSaysSoInJSONAndNothingElse(t *testing.T) {
	t.Parallel()
	g := guard(t, withTokens(config.APIToken{ID: "founder", Token: "secret"}))
	res, seen := serve(t, g, "POST", "/agents", "Bearer wrong")

	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d", res.StatusCode)
	}
	if got := res.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("content type = %q", got)
	}
	if seen != "" {
		t.Error("the handler ran despite the refusal")
	}
}

func TestAnUnguardedRouteReachesTheHandlerWithNoOperator(t *testing.T) {
	t.Parallel()
	g := guard(t, withTokens(config.APIToken{ID: "founder", Token: "secret"}))
	res, seen := serve(t, g, "GET", "/health", "")
	if res.StatusCode != http.StatusOK {
		t.Errorf("status = %d", res.StatusCode)
	}
	if seen != "" {
		t.Errorf("operator = %q, want none attached on an unguarded route", seen)
	}
}

func TestABearerIsResolvedOnlyWhereTheGuardJudgesIt(t *testing.T) {
	t.Parallel()
	// A GUARDED ROUTE RESOLVES THE BEARER IT RELIES ON, and an unguarded
	// one never compares it. It used to be resolved everywhere, so that an
	// exempt route could be told who presented one — and none reads that:
	// what it bought was a directory read for a matching Tier A value on
	// /health, /static and the webhooks, answering a right guess slower
	// than a wrong one at line rate, on routes whose refusals nothing
	// counts. See [auth.Guard]'s resolveUnguarded.
	g := guard(t, withTokens(config.APIToken{ID: "founder", Token: "secret"}))

	if _, seen := serve(t, g, "GET", "/events", "Bearer secret"); seen != "token:founder" {
		t.Errorf("operator = %q on a guarded read, want token:founder", seen)
	}
	if _, seen := serve(t, g, "GET", "/health", "Bearer secret"); seen != "" {
		t.Errorf("operator = %q on an exempt route, want none: the bearer "+
			"was compared where nothing judges it", seen)
	}
}

func TestNobodyIsReportedAsAbsentRatherThanAsAnEmptyName(t *testing.T) {
	t.Parallel()
	// A FAILED RESOLUTION IS A FINDING, never a principal with an empty
	// name: attached as one, a caller asking "is somebody there" — which
	// is the whole point of the resolution — is told yes.
	g := guard(t, withTokens(config.APIToken{ID: "founder", Token: "secret"}))

	var present bool
	handler := g.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, how := iam.From(r.Context())
		present = how == iam.Resolved
	}))
	req := httptest.NewRequest("GET", "/events", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if present {
		t.Error("a rejected credential was attached as an operator")
	}
}

func TestAWrongTokenIsNotAttributedOnAnUnguardedRoute(t *testing.T) {
	t.Parallel()
	// The counterfactual, and the half that matters: resolving the
	// credential everywhere must not mean accepting it everywhere. A
	// route that does not require a token still serves — that is what
	// unguarded means — but the caller is nobody.
	g := guard(t, withTokens(config.APIToken{ID: "founder", Token: "secret"}))
	res, seen := serve(t, g, "GET", "/health", "Bearer wrong")

	if res.StatusCode != http.StatusOK {
		t.Errorf("status = %d: a bad token closed an unguarded route", res.StatusCode)
	}
	if seen != "" {
		t.Errorf("operator = %q, want nobody", seen)
	}
}

// --- the bind posture ---------------------------------------------------- //

func TestLoopbackBindsAreRecognised(t *testing.T) {
	t.Parallel()
	// Anonymous reads on one of these are a laptop; on anything else they
	// are a decision somebody may not have made deliberately.
	for _, host := range []string{"127.0.0.1", "::1", "[::1]", "localhost", "LOCALHOST", " localhost "} {
		if !auth.BindIsLoopback(host) {
			t.Errorf("%q was not recognised as loopback", host)
		}
	}
	for _, host := range []string{"0.0.0.0", "", "10.0.0.1", "example.com", "localhost.evil.com"} {
		if auth.BindIsLoopback(host) {
			t.Errorf("%q was treated as loopback", host)
		}
	}
}

func TestTheGuardReportsItsOwnPosture(t *testing.T) {
	t.Parallel()
	// The startup line has to be able to state what was loaded, which is
	// the difference between an operator knowing their posture and
	// assuming it. One number now rather than three: there is no read
	// posture and no disabled posture left to state.
	g := guard(t, withTokens(config.APIToken{ID: "founder", Token: "secret"}))
	if g.Tokens() != 1 {
		t.Errorf("posture = tokens %d, want 1", g.Tokens())
	}
	if auth.New(nil, fleettime.New(nil, nil)).Tokens() != 0 {
		t.Error("a guard built from no Tier A reported credentials it does not hold")
	}
}

// A BARE CONTEXT IS UNKNOWN, not anonymous: a handler nobody wired through the
// guard looks exactly like one whose resolver found nobody, and reading either
// as the other is how a surface decides it is safe to serve because nothing
// told it otherwise.
func TestABareContextIsUnknownRatherThanAnonymous(t *testing.T) {
	t.Parallel()
	if _, how := iam.From(t.Context()); how != iam.Unknown {
		t.Errorf("a bare context resolved as %q, want unknown", how)
	}
}

// A WRITE NOBODY RESOLVED IS ATTRIBUTED TO `anonymous`, of the operator kind
// and through no credential — never to an empty name, which reads as a write
// nobody made, and never to a guess. Mutation: answer the zero Actor for the
// unresolved arms and the empty author is what a revision records.
func TestAWriteNobodyResolvedIsAttributedToAnonymous(t *testing.T) {
	t.Parallel()
	want := iam.Actor{Name: iam.AnonymousActor, Kind: iam.ActorOperator}
	for name, ctx := range map[string]context.Context{
		"a context no resolver touched": t.Context(),
		"a resolver that found nobody":  iam.WithAnonymous(t.Context()),
		"a resolver that could not say": iam.WithUnresolved(t.Context(),
			errors.New("the identity estate is behind")),
	} {
		if got := auth.AttributionOf(ctx); got != want {
			t.Errorf("%s: attributed to %+v, want %+v", name, got, want)
		}
	}
}

func TestAnEmptyConfiguredTokenIsNotABypass(t *testing.T) {
	t.Parallel()
	// Config refuses an empty token value, but Bootstrap is an exported
	// struct an embedder can build directly — and a token that resolved to
	// "" because its environment variable was unset would otherwise match
	// a request presenting no credential at all.
	b := config.DefaultBootstrap()
	b.API.Auth.Tokens = []config.APIToken{{ID: "founder", Token: ""}}
	g := auth.New(&b, fleettime.New(nil, nil))

	res, seen := serve(t, g, "POST", "/config/revisions", "")
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", res.StatusCode)
	}
	if seen != "" {
		t.Errorf("operator = %q", seen)
	}
	// And the counterfactual: the empty value is still refused when it is
	// presented explicitly.
	if res, _ := serve(t, g, "POST", "/agents", "Bearer "); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("an explicit empty bearer = %d, want 401", res.StatusCode)
	}
}

// THE GUARD DOES NOT FAIL, SO CONFIG HAS TO, and this is where the two meet:
// every posture that would leave this surface unreachable is refused by
// `crewlet validate` on a laptop rather than by a process at bind time.
//
// The list moved wholesale when `allow_anonymous_read` went. It used to hold
// one shape — no tokens with reads closed — because with reads open a
// credential-less deployment was a working read-only one. There is no read
// posture now, so a served API with no credential is unreachable full stop,
// and three more facts became load-bearing at the same time: whether this node
// serves admin, the address the cookie's flags come from, and the keyring that
// signs it.
func TestConfigRefusesEveryPostureThisSurfaceCannotBeReachedUnder(t *testing.T) {
	t.Parallel()
	complete := func() config.Bootstrap {
		b := config.DefaultBootstrap()
		// A STREAM THAT SURVIVES A RESTART, which every node needs
		// whatever it serves; its directory is never opened here.
		b.Stream.StoreDir = "/var/lib/crewlet/stream"
		b.API.Port = 8000
		b.API.ExternalURL = "http://localhost:8000"
		b.API.Auth.Admin = iam.AdminServe
		b.API.Auth.Tokens = []config.APIToken{{
			ID: "founder", Token: strings.Repeat("k", 32),
			Grants: []iam.Grant{iam.GrantAdmin},
		}}
		b.Secrets = config.Secrets{
			ActiveKeyID: "k1",
			Keys: []config.SecretKey{{
				ID: "k1", Material: base64.StdEncoding.EncodeToString(make([]byte, 32)),
			}},
		}
		return b
	}
	// THE CONTROL FIRST. Without it every case below could be passing on
	// some unrelated refusal, which is how a suite ends up asserting that
	// validation fails rather than that it fails for this reason.
	control := complete()
	if err := control.Validate(); err != nil {
		t.Fatalf("the complete posture does not validate, so every case below "+
			"may be failing on something else: %v", err)
	}
	// EACH REFUSAL IS ASSERTED BY WHERE IT IS AND WHAT KIND OF MISTAKE IT IS
	// ([config.Problems]), the half a client branches on, rather than by its
	// wording, which is copy and changes on its own schedule.
	for _, tc := range []struct {
		name string
		make func(*config.Bootstrap)
		path string
		kind string
	}{
		{"no credential at all", func(b *config.Bootstrap) {
			b.API.Auth.Tokens = nil
		}, "api.auth.tokens", "missing"},
		{"no word on whether this node serves admin", func(b *config.Bootstrap) {
			b.API.Auth.Admin = ""
		}, "api.auth.admin", "missing"},
		{"no address a browser reaches this on", func(b *config.Bootstrap) {
			b.API.ExternalURL = ""
		}, "api.external_url", "missing"},
		{"no keyring to sign a session with", func(b *config.Bootstrap) {
			b.Secrets = config.Secrets{}
		}, "secrets.keys", "missing"},
		{"a credential short enough to guess", func(b *config.Bootstrap) {
			b.API.Auth.Tokens[0].Token = "short"
		}, "api.auth.tokens[0].token", "unknown_value"},
		{"a credential whose blast radius nobody stated", func(b *config.Bootstrap) {
			b.API.Auth.Tokens[0].Grants = nil
		}, "api.auth.tokens[0].grants", "missing"},
	} {
		b := complete()
		tc.make(&b)
		err := b.Validate()
		if err == nil {
			t.Errorf("%s: validated", tc.name)
			continue
		}
		problems := config.Problems(err)
		if len(problems) != 1 || problems[0].Path != tc.path ||
			problems[0].Kind != tc.kind || problems[0].Message == "" {
			t.Errorf("%s: refused with %+v, want one %s problem at %s saying why",
				tc.name, problems, tc.kind, tc.path)
		}
	}
}

// THE COUNTERFACTUAL. A node that serves no HTTP at all needs none of the
// API's own rules — each is gated on this node SERVING the API (`api.port` set
// and the ingress role among `node.roles`), and a worker node that had to
// declare an admin posture, an address and a token for a surface it does not bind
// would be three settings of ceremony for nothing. The keyring is not one of
// them: every node needs it, because every node runs state logs whose records
// are signed under it, so this node carries one and nothing else.
func TestANodeServingNoApiNeedsNoneOfIt(t *testing.T) {
	t.Parallel()
	b := config.DefaultBootstrap()
	b.Stream.StoreDir = "/var/lib/crewlet/stream"
	b.Secrets = config.Secrets{
		ActiveKeyID: "k1",
		Keys: []config.SecretKey{{
			ID: "k1", Material: base64.StdEncoding.EncodeToString(make([]byte, 32)),
		}},
	}
	if b.API.Port != 0 {
		t.Fatal("the default binds a port, so this case is not the one it names")
	}
	if err := b.Validate(); err != nil {
		t.Errorf("a node serving no API was refused: %v", err)
	}
}

// --- no credential in a URL ----------------------------------------------- //

// NO ROUTE TAKES A CREDENTIAL FROM ITS URL, THE SOCKET INCLUDED.
//
// The socket used to read `?token=` because a browser cannot set a header on
// a WebSocket constructor, and it was the one route that paid the price of a
// credential in a URL — every proxy's access log and the browser's history.
// The dashboard's handshake carries its session cookie now, and a script sets
// the header, so a valid token in the query of ANY route, this one first,
// authenticates nobody.
func TestNoRouteTakesACredentialFromItsURL(t *testing.T) {
	t.Parallel()
	g := guard(t, func(a *config.APIAuth) {
		a.Tokens = []config.APIToken{{ID: "founder", Token: "secret"}}
	})

	for _, path := range []string{
		auth.SocketPath + "?token=secret",
		"/events?token=secret",
		"/config?token=secret",
	} {
		res, seen := serve(t, g, http.MethodGet, path, "")
		if res.StatusCode != http.StatusUnauthorized || seen != "" {
			t.Errorf("%s = %d as %q, want 401 as nobody", path, res.StatusCode, seen)
		}
	}
	// THE CONTROL: the same token in the header opens the socket, so the
	// refusal above is about where it was presented and not about the token.
	res, seen := serve(t, g, http.MethodGet, auth.SocketPath, "Bearer secret")
	if res.StatusCode != http.StatusOK || seen != "token:founder" {
		t.Errorf("the token in the header on the socket path = %d as %q, want 200 as founder",
			res.StatusCode, seen)
	}
}

// THE GUARD REFUSES IN THE ENVELOPE EVERY OTHER SURFACE ANSWERS WITH.
//
// It used to write the body by hand — a Content-Type, a WriteHeader and a JSON
// literal, three lines that say nothing about which vocabulary the code comes
// from or where the sentence beside it lives. A caller refused HERE, before any
// route runs, and a caller refused BY a route must read one shape, because the
// dashboard's token gate branches on both: a stale credential is refused at
// this middleware and the screen that offers to forget it renders the same
// `message` it would for any other refusal.
func TestTheGuardsRefusalIsTheSharedEnvelope(t *testing.T) {
	t.Parallel()
	g := guard(t, withTokens(config.APIToken{ID: "founder", Token: "secret"}))
	res, _ := serve(t, g, "POST", "/config", "Bearer stale-from-last-deployment")

	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", res.StatusCode)
	}
	if got := res.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if got := res.Header.Get("X-Content-Type-Options"); got != "" {
		t.Errorf("X-Content-Type-Options = %q: nosniff beside a JSON body is the "+
			"one pairing that stops a strict client parsing it", got)
	}
	var body map[string]any
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("the refusal is not JSON: %v", err)
	}
	if body["error"] != string(httpjson.CodeInvalidToken) {
		t.Errorf("error = %v, want %q", body["error"], httpjson.CodeInvalidToken)
	}
	if body["message"] != httpjson.CodeInvalidToken.Message() {
		t.Errorf("message = %v, want the code's own sentence — this is what a "+
			"person is shown when their token stops working", body["message"])
	}
}

// THE LABELS THE GUARD ACCEPTS, in order and never their values — what
// `GET /iam/node-tokens` lists for this node — and none for a Tier A that
// declares no token, so a listing read off the guard never names a credential
// that authenticates nobody here.
func TestTokenIDsAreTheLabelsTheGuardAccepts(t *testing.T) {
	t.Parallel()
	g := guard(t, withTokens(config.APIToken{ID: "ops", Token: "t-ops"},
		config.APIToken{ID: "ci", Token: "t-ci"}))
	got := g.TokenIDs()
	if strings.Join(got, ",") != "ci,ops" {
		t.Errorf("TokenIDs = %v, want the labels in order", got)
	}
	for _, id := range got {
		if strings.HasPrefix(id, "t-") {
			t.Errorf("TokenIDs carries a token VALUE %q", id)
		}
	}
	if got := guard(t, withTokens()).TokenIDs(); len(got) != 0 {
		t.Errorf("a guard with no Tier A token lists %v, want none", got)
	}
}

// A TIER A TOKEN CARRIES WHAT THIS NODE'S ADMIN POSTURE LETS IT CARRY,
// decided on every request it presents.
//
// `api.auth.admin` is a decision-time bound: nothing is written when it
// changes, so it can only act where the bearer is composed. Where admin is
// served, a token listing it carries admin and every app; where refused, the
// same token keeps every app and loses admin. A token listing apps alone is the
// same on both, and a posture this build cannot name confers nothing.
//
// Mutation: compose the bearer from its own list, or under a fixed posture,
// and this fails.
func TestATierATokenCarriesWhatTheNodesAdminPostureAllows(t *testing.T) {
	t.Parallel()
	// EVERY APP THIS BUILD DECLARES, read from the declaration rather than
	// spelled: an app added to internal/iam is one more an admin confers.
	every, apps := iam.AllGrants, iam.Apps
	for _, tc := range []struct {
		posture iam.AdminPosture
		listed  []iam.Grant
		want    []iam.Grant
	}{
		{iam.AdminServe, []iam.Grant{iam.GrantAdmin}, every},
		{iam.AdminRefuse, []iam.Grant{iam.GrantAdmin}, apps},
		{iam.AdminServe, []iam.Grant{iam.GrantWorklet}, []iam.Grant{iam.GrantWorklet}},
		{iam.AdminRefuse, []iam.Grant{iam.GrantWorklet}, []iam.Grant{iam.GrantWorklet}},
		{"sometimes", []iam.Grant{iam.GrantAdmin}, []iam.Grant{}},
	} {
		g := guard(t, func(a *config.APIAuth) {
			a.Admin = tc.posture
			a.Tokens = []config.APIToken{{ID: "founder", Token: "secret-a",
				Grants: tc.listed}}
		})
		var got []iam.Grant
		handler := g.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if p, how := iam.From(r.Context()); how == iam.Resolved {
				got = slices.Sorted(slices.Values(p.Grants))
			}
			w.WriteHeader(http.StatusOK)
		}))
		req := httptest.NewRequest(http.MethodGet, "/agents", nil)
		req.Header.Set("Authorization", "Bearer secret-a")
		handler.ServeHTTP(httptest.NewRecorder(), req)
		want := slices.Sorted(slices.Values(tc.want))
		if !slices.Equal(got, want) {
			t.Errorf("api.auth.admin %q, a token listing %v carries %v, want %v",
				tc.posture, tc.listed, got, want)
		}
	}
}
