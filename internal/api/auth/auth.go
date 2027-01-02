// Package auth is where a request acquires an identity.
//
// EVERY REQUEST LEAVES THE MIDDLEWARE CARRYING ONE, and that is the property
// the rest of the API is built on. A credential that matched resolves to a
// principal; one that did not is [iam.Anonymous]; a node that could not tell is
// [iam.Unknown]. Downstream nothing asks "is there a token" — it asks what the
// principal may do, with a grant, through [iam.From] or the [Caller] shape that
// has no second value to drop.
//
// # What is guarded is everything, and the list is of what is not
//
// It used to be the other way round: a list of prefixes that always needed a
// token, with everything else following `allow_anonymous_read`, which defaulted
// to open and could not be closed durably because it was an `omitempty` bool
// whose safe value was its zero. Under it /events and /ws/stream served full
// LLM transcripts — prompts, tool arguments — to anyone who could reach the
// port. There is no such posture now:
// [Unguarded] is the whole of the exemption, every other route needs a
// credential whatever its method, and a script that only reads what the
// company is doing holds a service account's machine token carrying no
// permission at all — the overview is every resolved principal's (ADR-0033).
//
// That is also why there is no longer a list of ALWAYS-guarded prefixes. With
// every route guarded, a list saying which ones especially are would have no
// caller and no meaning, and each of those surfaces now states its own
// authority where it is enforced: a grant on the route, and internal/authz
// deciding whether THIS caller may do THAT.
//
// # Where a principal comes from
//
// One resolver, [Guard.Resolve], over THREE credential shapes: a Tier A token
// the configuration names (resolve.go), a machine token the identity directory
// minted — a person's own access token or a service account's (tokens.go) —
// and a session cookie (sessions.go). The first two arrive as a bearer and are
// told apart by the value's shape; the third arrives as a cookie and yields to
// any bearer presented beside it.
//
// A credential's own end — a machine token's expiry, a session's absolute and
// idle deadlines, an assistant grant's — was stamped by whichever node minted
// it, so each arm judges it on the fleet's time at the earliest and hands it on
// as a [fleettime.Deadline] with that clock ([Lifetime]): no node whose clock
// runs ahead ends one early (ADR-0203). A proof of identity goes the other way:
// a session's proof instant, and a Tier A or machine token's proof taken now,
// is a [fleettime.Proved], and the principal's step-up ceiling is its
// [fleettime.Lapse] for this node's window, so no node honours it late.
//
// # And one derived credential that never crosses a socket
//
// The Dashboard Assistant's grant (assist.go, ADR-0050) is a bearer too, told
// apart by its shape, but it is no fourth way in: it is DERIVED from a person's
// session, names that session rather than carrying any authority, and is
// re-composed through [Lineages] from the identity rows on every request. It is
// accepted only on a request [Dispatcher] built in process, so presented over
// the wire it is refused on every path, and it never reaches the credential
// surface, the sockets, the MCP surfaces, telemetry, webhooks or the
// assistant's own routes.
// The guard is mounted UNCONDITIONALLY: mounting it only when Tier A carries
// tokens would be two independent conditions deciding one security property,
// coinciding only because every real caller happens to supply both. Tier A
// supplies the POSTURE — which credentials exist and whether this node serves
// admin to those who hold it — never the existence of a check.
//
// # A bearer is compared as it arrives, and its value is what protects it
//
// No curve stands in front of the comparison. A bearer names nobody until it is
// compared, so the only key a curve there could have is the SOURCE, and a
// refusal decided on an address is one anybody sharing it holds shut for
// everybody else — every pipeline and the break-glass token at an office, a
// VPN's egress, or the whole internet behind a proxy this deployment does not
// trust. What makes guessing hopeless is the value — crypto/rand bytes, a
// keyring HMAC, a Tier A value config refuses short — and what a guess costs is
// a count on the audit trail's failure row. bearers.go carries the argument,
// including the curve that was tried and what it cost.
//
// # A git client is answered in git's own terms, as a person
//
// git is the third person transport beside the dashboard's act route and the
// operator's MCP (ADR-0085): a person's own token, presented by their git
// client, pushes as that person where it is bound to their seat and fetches
// only where it is bound to nobody, and neither /git/ nor /gitlet/ is ever on the
// public listener. Which requests under /git/ are fetches and which pushes is
// [GitAccess]'s answer and nobody else's; on a person's git route, and on no
// other, the token may arrive as a Basic credential's password
// ([Guard.Credential]); and every refusal the guard writes on a git route is
// in the one form git prints ([GitText]): the 401 is the challenge git answers
// with its credential helper ([GitChallenge]), and a resolved credential's 403
// and a node's identity 503 are the same sentences the API's envelope carries,
// in one line.
//
// A BOX is git's other client, and Gitlet's third edge a coding box
// reaches beside /mcp/ and /otlp/: /box/git/ ([BoxGitPrefix]), public and
// exempt from the guard like them, admitted by the box's own token — an
// executor's or a check's, a Basic password this guard never reads — and
// classified by the same [GitAccess]. A check's box reads its commit by object
// id under /box/gitlet/ ([BoxGitletPrefix]), public and exempt on the same terms.
// Neither transport takes the other's credential: a person's token is no box
// token, and a box's token is no person's.
//
// # And two gates beside it
//
// [CSRF] refuses a state change a cross-site page could have caused, and
// [CORS] decides who may read an answer. They are separate because they answer
// different questions: same-origin policy stops an attacker's page READING a
// response, which on a write is the part they do not need.
//
// # And a request may say who it is for
//
// A browser's tabs share one cookie and each draws one person's screen, so a
// request can name the principal it is made for ([httpjson.ReaderHeader]), and the
// guard then serves it only to that principal — `409 reader_changed` for
// anybody else, before any handler runs. It refuses; it never admits.
package auth

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleetlink"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/nodejoin"
	"github.com/crewlet/crewlet/internal/nodeprogram"
)

var log = logging.Get("api.auth")

// unguardedExact and unguardedPrefixes are the routes served without a bearer:
// they authenticate by other means (probes; /webhooks/ provider signatures;
// /otlp/, /mcp/ and /box/ run tokens, reached from INSIDE a sandbox where the
// API's own token must never go, internal/runtoken; git sends a Basic password
// no other way, [BoxGitPrefix]) or a client needs them to obtain a token: the
// dashboard shell, and NINE under /auth/: the posture read, sign-in and the
// issuer's start (throttle or origin check judge them), the invite and reset
// links, the issuer's callback and factor (each its own credential), its key
// set (public keys), and the SIGN-OUT OF THIS SESSION, which clears the cookie
// where the estate is unreadable; and the issuer's notices, public
// ([publicExact]). NOT A /auth/ PREFIX, which would put the credential surface
// behind no credential; exact /health, or /health-admin is exempt.
var unguardedExact = map[string]struct{}{
	"/": {}, PathDashboard: {}, PathDashboardSlash: {}, "/favicon.ico": {}, "/health": {}, "/ready": {},
	PathAuthConfig: {}, PathAuthLogin: {}, PathAuthLogout: {},
	PathAuthOIDCStart: {}, PathAuthOIDCCallback: {}, PathAuthOIDCFactor: {}, PathAuthOIDCKeys: {},
	// Another node of the company, which proves on the link that it has the keys.
	fleetlink.Path: {},
	// The script that a new server runs, which has no token of the company's. It holds no secret.
	nodeprogram.ScriptPath: {},
}

// unguardedPrefixes is DERIVED from [publicPrefixes] rather than listed beside
// it, so a route can never be public without also being exempt — see
// [publicPrefixes]. The rest are exempt and NOT public: the dashboard's
// /static/ is the shell of the admin surface, served where that surface is, and
// the invitation and reset links are BROWSER routes a person follows to the
// dashboard, which the public listener never serves. So is an artifact's link
// ([artifacts.LinkPrefix], ADR-0200), which decides nothing and opens the
// artifact's page, whose own reads are guarded, and a trip's pages, which
// judge for themselves ([TripPrefix]). So is what a server asks that joins the
// fleet, which signs it with the code that somebody gave it ([nodejoin.AskPath]).
var unguardedPrefixes = slices.Concat(publicPrefixes, []string{
	"/static/", AuthInvitePrefix, AuthResetPrefix, OperatePrefix, artifacts.LinkPrefix, TripPrefix, nodejoin.AskPath,
})

// OperatePrefix is the operate surface: the routes whatever runs this engine
// (an orchestrator, a Kubernetes operator) calls with the operate grant, which
// this guard never resolves and the surface alone admits (internal/api's
// operate.go). Exempt so no other credential reaches it; never public.
const OperatePrefix = "/operate/"

// TripPrefix is where a person's trip to an app leaves from and lands, with the
// name of a module's connection after it (internal/api/trips).
// Exempt so that whoever comes back from the app without being signed in is told
// so on a page, which acts for nobody but the person its state names; never
// public, since the session it needs is the dashboard's own host's.
const TripPrefix = "/trips/"

// TripLanding is where an app sends a person back to from any trip of a connection's.
func TripLanding(connection string) string { return TripPrefix + connection }

// TripStart is the page a trip of a connection's leaves from.
func TripStart(connection string) string { return TripLanding(connection) + "/go" }

// publicPrefixes are the routes OUTSIDE PARTIES call: a vendor delivering a
// webhook or returning a browser from its app flow, and a sandbox box, each
// authenticating by its own credential (a provider signature, a run token).
//
// ONE LIST DECIDES THREE THINGS: what the public listener (Tier A api.public)
// serves and api.port refuses, what the guard exempts, and what the cross-site
// check does not judge ([CSRF.Middleware]; a server sends no `Origin`). Sign-in
// routes are NOT here: they are browser routes on the admin listener only.
// UNEXPORTED, read outside through [PublicPrefixes]' copy: [unguardedPrefixes]
// is derived once at init, so an appendable slice would move the partition
// without the exemptions, with nothing failing.
var publicPrefixes = []string{WebhookPrefix, OTLPPrefix, mcpbridge.PathPrefix, BoxGitPrefix, BoxGitletPrefix}

// publicExact are the exact routes outside parties call, beside
// [publicPrefixes] and deciding the same three things: what the issuer a
// node configures sends it server to server (ADR-0185). Exact, so nothing
// else under /auth/ is public.
var publicExact = []string{PathAuthOIDCEvents, PathAuthOIDCLogout}

// PublicPrefixes is a copy of the prefixes of the routes outside parties call.
// See [publicPrefixes].
func PublicPrefixes() []string { return slices.Clone(publicPrefixes) }

// Public reports whether a path is one of the routes outside parties call. See
// [publicPrefixes].
func Public(path string) bool {
	if slices.Contains(publicExact, path) {
		return true
	}
	for _, prefix := range publicPrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// The sign-in routes served without a credential, named HERE rather than in
// the surface that serves them.
//
// THE EXEMPTION AND THE REGISTRATION MUST BE ONE SPELLING, and this is the
// package that owns the exemption — internal/api/authapi registers on these
// constants, so a route it moved without moving the exemption would not
// compile rather than quietly landing behind a credential nobody can obtain.
// The dependency runs that way round because authapi already imports this
// package for the guard, and the reverse would be a cycle.
const (
	// PathAuthConfig is the posture read: the password floor and whether a
	// second factor is required. No user list and no count of people — see
	// authapi.
	PathAuthConfig = "/auth/config"

	// PathAuthLogin is the sign-in itself.
	PathAuthLogin = "/auth/login"

	// PathAuthLogout ends THIS session. It clears the cookie whatever this
	// node can read, which is why it is here rather than behind the guard.
	PathAuthLogout = "/auth/logout"

	// PathAuthOIDCStart begins a sign-in, or an invitation's redemption,
	// through the issuer a node configures (ADR-0185): it sets the flight
	// cookie and names where to send the browser.
	PathAuthOIDCStart = "/auth/oidc/start"

	// PathAuthOIDCCallback is where the issuer returns the browser, the one
	// redirect URI a company's client holds. The flight cookie and the ID
	// token are its credential.
	PathAuthOIDCCallback = config.OIDCCallbackPath

	// PathAuthOIDCFactor completes an issuer's sign-in with the engine's own
	// second factor where the company asks it; the sealed factor flight is
	// its credential.
	PathAuthOIDCFactor = "/auth/oidc/factor"

	// PathAuthOIDCKeys is the key set an invitation's request to the issuer
	// is signed under, the client's `jwks_uri` (ADR-0208): on the admin
	// listener, the client's own host, and never public.
	PathAuthOIDCKeys = "/auth/oidc/jwks"

	// PathAuthOIDCEvents is where the issuer pushes a security event (RFC
	// 8935): PUBLIC, called server to server, its signed token the
	// credential ([publicExact]).
	PathAuthOIDCEvents = "/auth/oidc/events"

	// PathAuthOIDCLogout is where the issuer posts a back-channel logout
	// token: public as [PathAuthOIDCEvents] is.
	PathAuthOIDCLogout = "/auth/oidc/logout"

	// AuthInvitePrefix is the invitation pair, and a PREFIX because the
	// id is a path segment. Holding the link is the credential — its
	// secret, which travels beside the id in a header, a body or a form
	// and never in a path.
	AuthInvitePrefix = "/auth/invite/"

	// AuthResetPrefix is the password reset pair — the link's view and its
	// spend — exempt for the invitation's reason: holding the link is the
	// credential, its secret in a header or a body and never in a path.
	AuthResetPrefix = "/auth/reset/"

	// PathDashboard is the dashboard's shell: the page every screen is a
	// fragment route of, and so the page a link a person follows points
	// at — an invitation's is `PathDashboard + "#/invite/<id>.<secret>"`.
	// Exempt for the shell's reason above, and named here because the
	// exemption, the mount and every link to it must be one spelling.
	PathDashboard = "/dashboard"
	// PathDashboardSlash is the shell's address as people type it and tools
	// append to it. It serves nothing of its own: it redirects to
	// [PathDashboard], and is exempt as that is, since a redirect to a page
	// that asks for a credential cannot itself require one.
	PathDashboardSlash = PathDashboard + "/"

	// PathAuthPrefix is the whole sign-in surface.
	//
	// NOT AN EXEMPTION — most of what it covers is guarded, and the list
	// above is the whole of what is not. It names the surface whose
	// subject is a person's own CREDENTIAL, which is what
	// [ActsAsThemselves] is about.
	PathAuthPrefix = "/auth/"
)

// The three GUARDED routes an enrolment-only session may reach — see
// [EnrolmentAdmits] — named here for the exemption list's reason: the refusal
// and the registration are one spelling, so a route authapi moved without
// moving this would not compile rather than quietly lock a new person out of
// the one route that lets them in.
const (
	// PathAuthSession is who the caller is — and, for an enrolment-only
	// session, that it is one.
	PathAuthSession = "/auth/session"

	// PathAuthTOTP enrols a second factor: the one gesture an
	// enrolment-only session exists to make.
	PathAuthTOTP = "/auth/totp"

	// PathAuthStepUp re-confirms the password on a session, which an
	// enrolment-only session needs when enrolling asks for a proof fresher
	// than the one it was opened with.
	PathAuthStepUp = "/auth/step-up"
)

// WebhookPrefix and OTLPPrefix are the two exempt edges a second rule also
// reads. Named here, beside the exemption, for the reason [SocketPath] is: the
// API's drain gate refuses the first and serves the second, and a prefix it
// spelled for itself could stop matching the one this guard exempts without
// either rule looking wrong on its own.
const (
	WebhookPrefix = "/webhooks/"
	OTLPPrefix    = "/otlp/"
)

// readMethods are the methods that change nothing and start nothing.
var readMethods = map[string]struct{}{
	http.MethodGet: {}, http.MethodHead: {}, http.MethodOptions: {},
}

// IsRead reports whether a method is a read: GET, HEAD or OPTIONS.
//
// THE GUARD NO LONGER BRANCHES ON IT — every guarded route needs a credential
// whatever the method — and it stays exported because a read is a read to more
// than the guard: the DRAIN gate goes on serving reads while it refuses
// everything that would start work, and the authorization layer above still
// classifies a route by verb. A second list of which methods those are would
// be a second answer to one question.
func IsRead(method string) bool {
	_, ok := readMethods[strings.ToUpper(method)]
	return ok
}

// loopbackHosts are bind addresses no other machine can reach.
//
// WHAT READS THIS IS NARROWER THAN IT WAS. It used to decide whether an open
// read posture on this bind deserved a warning; that posture is gone. What is
// left is the development principal, which is refused outright off loopback —
// and note that `api.auth.accept_insecure`'s own rule deliberately judges the
// EXTERNAL URL instead, because a hardened node binds loopback behind its
// proxy and a bind check would permit the insecure posture in exactly the
// deployment that must refuse it.
var loopbackHosts = map[string]struct{}{
	"127.0.0.1": {}, "::1": {}, "localhost": {}, "localhost6": {},
}

// BindIsLoopback reports whether api.host binds an address only this machine
// can reach.
func BindIsLoopback(host string) bool {
	h := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	_, ok := loopbackHosts[h]
	return ok
}

// Unguarded reports whether a path is served without a bearer token.
//
// A single trailing slash is normalised away before the exact set is consulted,
// because the guard runs BEFORE routing: the mux would redirect /health/ to
// /health, but only if the request survives long enough to be routed. Without
// this, a load balancer configured to probe /health/ gets a 401 in the closed
// posture and takes the node out of rotation — an outage caused by a slash.
//
// Only the exact set is normalised, and only by one slash. The /config guard
// reads the raw path (/config/ starts with /config either way) and the prefix
// exemptions already end in a slash, so nothing here can widen what is exempt
// beyond the trailing-slash spelling of a path that was exempt already.
func Unguarded(path string) bool {
	if _, ok := unguardedExact[path]; ok || slices.Contains(publicExact, path) {
		return true
	}
	for _, prefix := range unguardedPrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	if len(path) > 1 && strings.HasSuffix(path, "/") {
		_, ok := unguardedExact[path[:len(path)-1]]
		return ok
	}
	return false
}

// Guard holds the loaded posture and answers every auth question about it.
//
// EVERY GUARDED ROUTE NEEDS A CREDENTIAL, reads included. There is no longer a
// posture in which a GET serves without one: `allow_anonymous_read` defaulted
// to open over a read surface carrying LLM transcripts and the whole event
// stream, and it was a bool whose safe value was its zero and which was
// `omitempty`, so closing it did not survive an export round trip. A
// deliberately public reader is a service account's machine token carrying no
// permission at all, which reads the overview every resolved principal reads
// and nothing else (ADR-0033) — never a Tier A entry, whose `grants` config
// requires non-empty. What is still served without a credential is
// [Unguarded], and only that.
type Guard struct {
	// tokens maps operator id to that token's whole Tier A entry — its
	// value and the grants it may use. Empty is a real posture: no candidate can
	// match, so every guarded route is refused outright. Config refuses
	// it once the API is served, which is where a `crewlet validate` on
	// a laptop catches it.
	//
	// THE WHOLE ENTRY RATHER THAN THE VALUE, because what a surface
	// needs is a PRINCIPAL rather than an id: a credential's blast
	// radius is stated where it is pinned, and the guard is the last
	// frame that holds both the request and the entry it matched.
	tokens tierATokens

	// admin is this node's own `api.auth.admin`, applied to every principal
	// at the moment it is resolved ([iam.AdminPosture.Effective]): admin
	// served or clamped away, every app kept either way. See
	// [Guard.principalFor].
	admin iam.AdminPosture

	// proof is how long a proof of identity authorises a step-up gesture,
	// read per request. See [proofWindow] and [Guard.WithSignIn].
	proof proofWindow

	// fleet is the fleet's time a credential presented here proves itself
	// on ([fleettime.Clock.Proved]): a Tier A token, the development
	// principal. The engine's FleetTime() held to [fleettime.WindowClockErr], as
	// every route judges the window on.
	fleet fleettime.Clock

	// bindings is where a Tier A token's seat binding is read and
	// resolved. See [SeatBindings] and resolve.go.
	//
	// THE COMPANY'S HALF OF A PRINCIPAL, handed in rather than read here,
	// because it comes from the identity estate and the chart while this
	// package resolves a CREDENTIAL. Carrying it is what makes a LEAD
	// relation reachable for a token at all: without the seat handle every
	// authority rule asking "do you lead this" falls through to the admin
	// grant, and a founder is indistinguishable from a CI pipeline in every
	// audit row.
	bindings SeatBindings

	// dev is the development principal an unauthenticated request resolves
	// to, or nil. Installed by [Guard.WithDevPrincipal], refused at
	// construction on anything but a loopback bind of an unreleased
	// binary — see devprincipal.go.
	dev *DevPrincipal

	// clients resolves a caller's own address through the CIDR blocks
	// whose forwarded headers this deployment believes. See client.go.
	clients *Clients

	// sessions turns a browser's cookie into the person holding it, or
	// nil on a node that mints none. See sessions.go.
	sessions *Sessions

	// machine turns a machine token — a personal access token or a service
	// account's — into its owner, or nil where nothing installed the arm
	// (a suite). See tokens.go.
	machine *Tokens

	// audit is where a refused credential is counted. See audit.go.
	audit Audit

	// delegations is the assistant arm: the grants this guard accepts, or
	// nil, which refuses every one. Installed by [Guard.BindDelegations];
	// see assist.go.
	delegations *Delegations
}

// BindSeats installs the seams that let a bound credential act as its seat, and
// returns the guard for chaining.
//
// CALLED ONCE, AT WIRING TIME, before this guard serves anything: the seams
// are read on every request and a guard whose seam moved under a request in
// flight would attribute one write two ways.
func (g *Guard) BindSeats(bindings SeatBindings) *Guard {
	g.bindings = bindings
	return g
}

// New builds the guard from Tier A.
//
// It does not fail. Every posture that would leave this surface unreachable —
// no credential once a port is set, no admin posture, no external address, no
// keyring — and the reserved token id are refused by config validation, which
// is where a `crewlet validate` on a laptop can catch them rather than a
// process discovering them at bind time.
//
// fleet is the engine's FleetTime(), which a credential presented here proves
// itself on, held to [fleettime.WindowClockErr]; a zero one panics on the first such
// proof, naming fleettime.New.
func New(b *config.Bootstrap, fleet fleettime.Clock) *Guard {
	fleet = fleet.WithinAtMost(fleettime.WindowClockErr)
	if b == nil {
		// No Tier A at all: nobody has said who may act, so nothing
		// authenticates and every guarded route is refused. That is
		// the honest reading, and it is the same answer as a config
		// listing no tokens.
		//
		// AND NO ADMIN POSTURE, whose zero confers nothing rather than
		// everything — see [iam.AdminPosture.Effective] for why that
		// direction is the only safe one.
		return &Guard{fleet: fleet, proof: windowOf(config.DefaultSignInPolicy)}
	}
	auth := b.API.Auth
	tokens := tokensOf(b)
	if len(tokens) > 0 {
		log.Info("api_auth_tokens_loaded", "count", len(tokens),
			"admin", auth.Admin)
	}
	return &Guard{
		tokens: tokens, admin: auth.Admin,
		// THE NODE WITH NO COMPANY'S READING until [Guard.WithSignIn] hands
		// it the company's: the engine's defaults within this node's limits.
		proof: windowOf(func() config.SignInPolicy { return auth.SignInPolicy(nil) }),
		fleet: fleet, clients: NewClients(b),
	}
}

// WithSignIn reads the step-up window from policy, the company's sign-in policy
// as this node holds it, on every request; called once, at wiring time.
func (g *Guard) WithSignIn(policy func() config.SignInPolicy) *Guard {
	if policy != nil {
		g.proof = windowOf(policy)
	}
	return g
}

// Mux is what a surface mounts routes on.
//
// DEFINED HERE, in the package that owns the exemption list, because the two
// packages that need it both already import this one and the alternative is a
// cycle. It is narrower than [http.ServeMux] — which satisfies it — for one
// reason: the standard mux reports NOTHING about what was registered on it, so
// a gate holding the exemption list against the registration could not read
// one half of what it is about, and the failure when those two drift is a
// credential surface behind no credential.
type Mux interface {
	HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
}

// Client is the address a per-source rule keys on, resolved through this
// deployment's trusted proxies. See client.go.
//
// ON THE GUARD rather than a free function, because the trusted blocks are
// Tier A's and every caller that needs a client address is already holding a
// guard — a second parse somewhere else is a second answer to "is this peer
// the proxy", and the two would drift the day somebody edited one.
func (g *Guard) Client(r *http.Request) string { return g.clients.Of(r) }

// Tokens reports how many credentials are loaded, for the same startup line.
func (g *Guard) Tokens() int { return len(g.tokens) }

// TokenIDs names the Tier A credentials this guard accepts, sorted — their
// LABELS and never their values, for `GET /iam/node-tokens`.
//
// READ OFF THE GUARD rather than off Tier A, because the guard is what decides
// which bearer authenticates on this node: an answer built from a document the
// guard was not built from would name credentials that authenticate nobody
// here. Per node because Tier A is — two nodes mid-rollout may accept
// different tokens, and each answers for its own.
func (g *Guard) TokenIDs() []string {
	return slices.Sorted(maps.Keys(g.tokens))
}

// entry is the Tier A token a candidate matches, compared in constant time —
// THE TOKEN COMPARISON, IN ONE PLACE: every bearer the guard resolves — the
// Authorization header's, on every route, the socket's included
// ([Guard.Credential]) — is decided here.
//
// EVERY TOKEN IS COMPARED, and the loop does not stop at the first match: an
// early exit makes the time taken depend on WHICH id matched, which is exactly
// the leak the constant-time compare exists to close.
func (g *Guard) entry(candidate string) (config.APIToken, bool) {
	// AN EMPTY CANDIDATE NEVER MATCHES, and the check is not redundant with
	// the compare below: config refuses an empty token value, but Bootstrap
	// is an exported struct an embedder can build directly, and a token
	// configured as "" would otherwise match a request that presented no
	// credential at all. A total bypass, from one unset environment
	// variable.
	if candidate == "" {
		return config.APIToken{}, false
	}
	// A BEARER IN THE ASSISTANT GRANT'S SHAPE is a grant, never a Tier A
	// token, which config refuses that shape for; a digest must not let it in.
	grant := strings.HasPrefix(candidate, iam.AssistBearerPrefix)
	var matched config.APIToken
	for _, held := range g.tokens {
		if held.Admits(candidate) && !grant {
			matched = held
		}
	}
	return matched, matched.ID != ""
}

// SocketPath is the dashboard's live socket. It is named here, beside the
// guard that admits it, so the mux that mounts it, the handler that serves it
// and the rules that single it out (the enrolment refusal among them) cannot
// spell it differently.
const SocketPath = "/ws/stream"

// Credential returns the bearer a request presented, or "". It is THE ONE PLACE
// a bearer is read: the Authorization header, the socket included, and NO
// query-string credential (a URL lands in proxy logs and browser history).
// ON A PERSON'S GIT ROUTE ONLY (under [GitPrefix]), the password of a Basic
// credential, its user name ignored, since git can present a token no other
// way; Basic is accepted nowhere else, because a browser caches it and replays
// it to every route of the origin. The bearer header wins when both are present.
//
// NOT ON A BOX'S ([BoxGitPrefix], [BoxGitletPrefix]), though [GitAccess] calls
// them git: its Basic password is a RUN'S or CHECK'S token, which Gitlet's box
// admission verifies; reading it here would mark the request anonymous on an
// unguarded route ([Guard.Middleware]).
func (g *Guard) Credential(r *http.Request) string {
	header := r.Header.Get("Authorization")
	const scheme = "bearer "
	if len(header) >= len(scheme) && strings.EqualFold(header[:len(scheme)], scheme) {
		return strings.TrimSpace(header[len(scheme):])
	}
	if strings.HasPrefix(r.URL.Path, GitPrefix) {
		if _, password, ok := r.BasicAuth(); ok {
			return password
		}
	}
	return ""
}

// AttributionOf is who a write on this request is ATTRIBUTED to, and it is
// total: a request nobody resolved answers [iam.AnonymousActor] rather than an
// empty name.
//
// It is [iam.ActorFor]'s whole answer (name, kind and credential), since a
// credential name alone (`pat:<id>`) stops resolving once the token lapses.
// Handlers call it AFTER [Caller] has asked whether somebody is there, so its
// total answer covers only a handler no one wired through the guard: an empty
// `created_by` would read as a write nobody made, and `anonymous` is a name
// config refuses to every real credential.
func AttributionOf(ctx context.Context) iam.Actor {
	principal, how := iam.From(ctx)
	if how != iam.Resolved {
		return iam.Actor{Name: iam.AnonymousActor, Kind: iam.ActorOperator}
	}
	return iam.ActorFor(principal)
}

// markNoStore marks every answer to a request under [PathAuthPrefix] or
// [OperatePrefix] `Cache-Control: no-store`. Those surfaces answer what no
// cache may hold (a second-factor seed, recovery codes shown once, who somebody
// is, every sign-in `Set-Cookie`, a company's members), refusals included:
// otherwise a browser keeps it on disk and a shared proxy for everybody behind
// it, and "shown once" stops being true.
//
// It is set here, by path, as the one frame every request under /auth passes
// through before anything beneath can write, so the guard's own refusals, the
// origin check's `403`, the mux's `404`/`405` and any later route are covered.
// `no-store`, not `private` (the browser still caches) or `no-cache` (only
// forces revalidation).
func markNoStore(w http.ResponseWriter, path string) {
	if strings.HasPrefix(path, PathAuthPrefix) || strings.HasPrefix(path, OperatePrefix) {
		w.Header().Set("Cache-Control", "no-store")
	}
}

// Middleware wraps a handler with the guard.
//
// A WebSocket upgrade passes through here like any request, so whatever decides
// a handshake must be something THIS frame reads: the session cookie, an
// Authorization bearer ([Guard.Credential], which reads none off a URL), and,
// since a browser sets no header on a WebSocket, the tab's reader in
// [ReaderParam]. Anything left to the stream handler alone is never seen: under
// a closed posture this answers 401 before the handler runs.
//
// EVERY ANSWER UNDER /auth LEAVES HERE `no-store` ([markNoStore]), set before
// anything is resolved, so this guard's refusals, the origin check's and every
// route's own all carry it.
func (g *Guard) Middleware(next http.Handler) http.Handler {
	return g.bindClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		markNoStore(w, path)
		// THE REQUEST'S OWN CONTEXT, which carries its id, is what this
		// guard's lines are logged through, never the resolved one below.
		ctx := r.Context()

		// AN ASSISTANT GRANT IS JUDGED BEFORE THE EXEMPTION LIST: refused
		// over the wire on every path, and refused on the surfaces it
		// never reaches, some of which are exempt and would otherwise
		// serve it as nobody (assist.go).
		if IsAssistBearer(g.Credential(r)) && g.assistEdge(w, r) {
			return
		}

		// EVERY REQUEST LEAVES HERE CARRYING AN ANSWER, which is what
		// stops [iam.From] reading a handler nobody wired through this
		// as [iam.Unknown] — silence is not anonymity, and that
		// distinction is only worth anything if the resolver actually
		// runs everywhere. An unguarded route's answer is
		// [Guard.resolveUnguarded]'s, which never compares a bearer.
		if Unguarded(path) {
			next.ServeHTTP(w, g.resolveUnguarded(w, r))
			return
		}
		r, refusal := g.Resolve(w, r)
		// THE RESOLVED REQUEST'S CONTEXT IS THIS HANDLER'S OWN, carrying
		// the answer: Resolve returns r.WithContext of a context derived
		// from r.Context(). contextcheck follows a request only when it is
		// the handler's parameter, never one a call returned, so it reads
		// both uses below as new contexts.
		//nolint:contextcheck // derived from r.Context(); see the paragraph above
		principal, how := iam.From(r.Context())
		if how == iam.Resolved && readerMoved(r, principal) {
			// MADE FOR SOMEBODY ELSE (see [readerMoved]) and decided
			// before the refusals below, because a tab that is somebody
			// else's is the first thing to put right: whatever this
			// credential's own refusal is, it is whoever the tab is handed
			// to who meets it. Logged at info, as a resolved refusal is: a
			// browser that changed hands is an ordinary afternoon.
			log.InfoContext(ctx, "api_auth_reader_moved", "route", path,
				logging.Remote(ClientOf(r)))
			refuseMovedReader(w)
			return
		}
		if refusal != nil && refusal.Applies(r) {
			// RESOLVED AND STILL REFUSED, on a route the refusal does
			// not leave them — see [Refusal.Applies]. Logged at info
			// rather than warn: a seat removed under somebody who is
			// still signed in is an ordinary consequence of an
			// offboarding, and a person who has not enrolled their
			// second factor yet is an ordinary first day.
			log.InfoContext(ctx, "api_auth_refused_resolved",
				"route", path, "code", refusal.Code,
				"detail", refusal.Detail, logging.Remote(ClientOf(r)))
			if GitAccess(r) != GitNone {
				// A GIT CLIENT PRINTS ONLY TEXT: the JSON envelope
				// reaches a person at a terminal as a bare "returned
				// error: 403", which says neither that their seat is
				// gone nor what to do. The detail is the one sentence
				// the refusal carries, and it is one line.
				GitText(w, refusal.Status, refusal.Detail)
				return
			}
			refusal.Write(w)
			return
		}
		if how == iam.Unknown {
			// 503 AND NEVER 401 ON A NODE THAT CANNOT TELL. A
			// browser reads 401 as "sign in again" and discards the
			// cookie, so one stalled applier answering 401 signs
			// everybody on this node out and stampedes the identity
			// provider — which is the failure internal/iam/session's
			// whole three-valued shape exists to prevent, arriving
			// at the one frame that could still undo it.
			//nolint:contextcheck // r is the resolved request; see Resolve above
			log.Log(r.Context(), logging.UnreadLevel(r.Context()), "api_auth_unavailable",
				"route", path, logging.Remote(ClientOf(r)))
			if GitAccess(r) != GitNone {
				// In git's form, and still saying when to come back:
				// git does not retry on its own, so the sentence is
				// what tells a person a retry will do.
				gitIdentityUnavailable(w)
				return
			}
			UnavailableIdentity(w, iam.Reason(r.Context())) //nolint:contextcheck // as above
			return
		}
		if how != iam.Resolved {
			git := GitAccess(r)
			// A LOG LINE, AND DELIBERATELY NOT AN EVENT. Whoever can
			// reach this listener authors the rate of these, with no
			// credential and no identity — so no per-attempt event
			// type may carry one into the node estate, which is the
			// admission rule internal/events states and walks. A
			// durable record of failed authentication is a COALESCED
			// count, per source per minute, paced by the engine's own
			// loop rather than by the caller.
			//
			// COUNTED HERE AND ONLY HERE: this is the one arm where a
			// refused credential decided something. See audit.go.
			switch {
			case g.refused(r):
				log.WarnContext(ctx, "api_auth_failed",
					"route", path,
					"reason", "credential_refused",
					// The candidate value is NEVER logged: a rejected
					// token is still a credential, and a log is a place
					// it would outlive the request.
					// THE RESOLVED CLIENT, not the peer. Behind a
					// proxy every line would otherwise name the
					// proxy, which is the one address that tells an
					// operator nothing about who is guessing.
					logging.Remote(ClientOf(r)))
			case git == GitFetch, git == GitPush:
				// A GIT CLIENT'S FIRST REQUEST PRESENTS NOTHING BY DESIGN:
				// git asks its credential helper only once a 401 carrying
				// a challenge arrives, so every clone and push begins
				// here. Logged as the challenge it is answered with, at
				// debug, so an operator reading a Gitlet node's log tells
				// the protocol's first step from a browser signed out.
				log.DebugContext(ctx, "api_auth_challenge", "route", path,
					logging.Remote(ClientOf(r)))
			default:
				// NOTHING PRESENTED IS NOBODY, NOT A FAILURE: a signed-out
				// tab, an invitation's page and a probe all ask without
				// a credential, and a WARN for each was a thousand lines
				// an hour from one browser, burying the ones that are
				// somebody's credential turned away.
				log.DebugContext(ctx, "api_auth_anonymous", "route", path,
					logging.Remote(ClientOf(r)))
			}
			// THE SAME REFUSAL ENVELOPE EVERY OTHER SURFACE
			// ANSWERS WITH. This was a hand-written JSON literal
			// and a hand-set header pair — the shape that drifts,
			// because nothing about it says which vocabulary the
			// code belongs to or where the sentence beside it
			// comes from. A caller refused here and refused by a
			// route reads one body.
			switch git {
			case GitDownload:
				// A download is never challenged: a browser would prompt.
				DownloadUnauthorized(w)
				return
			case GitFetch, GitPush:
				// EXCEPT A GIT CLIENT, which is CHALLENGED: it asks its
				// credential helper for a token only after a 401 carrying
				// one, and prints nothing of a JSON body. The protocol's
				// first request carries no credential by design, which is
				// why nothing presented is logged at debug above.
				GitChallenge(w)
				return
			}
			httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeInvalidToken)
			return
		}
		actor := iam.ActorFor(principal)
		log.DebugContext(ctx, "api_auth_ok", "actor", actor.Name, "operator_id",
			actor.OperatorID, "route", path)
		r = g.decideLate(r)
		//nolint:contextcheck // the resolved request's; see where Resolve is called
		entry, tierA := TierA(r.Context())
		if !tierA {
			next.ServeHTTP(w, r)
			return
		}
		// A TIER A TOKEN'S OVERREACH IS LOGGED AT THE REQUEST, and only
		// here, once the route has said no. See audit.go for why its use
		// is no row at all, and why the resolution itself — which an open
		// socket runs again on an identity event — records nothing.
		recorded := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(recorded, r)
		if refusalStatus(recorded.status) {
			g.overreached(r, entry, recorded.status)
		}
	}))
}

// bindClient puts the caller's address, resolved through the trusted proxies,
// on every request the guard sees, for the lines it and those past it write ([ClientOf]).
func (g *Guard) bindClient(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientKey{}, g.Client(r))))
	})
}

// resolveUnguarded answers who a request to an [Unguarded] route is — without
// comparing a presented bearer. A cookie is resolved as on a guarded route (the
// sign-out records who signed out) and an UNKNOWN answer is handed through. A
// BEARER is never looked at: nothing unguarded acts on its principal, and
// comparing one was a timing oracle (a matching Tier A value reads the identity
// directory, a wrong one returns after a map compare) on routes whose refusals
// the audit failure count excludes. The request is anonymous.
//
// THE REFUSAL [Guard.Resolve] RETURNS IS NOT ANSWERED, ON PURPOSE: it is only a
// credential whose SEAT is gone or an enrol-only session, and the unguarded
// routes are how somebody signs in or out; refusing there leaves them a live
// cookie with no way on or off. A page that acts for them asks [RefusalOf].
func (g *Guard) resolveUnguarded(w http.ResponseWriter, r *http.Request) *http.Request {
	if g.Credential(r) != "" {
		return r.WithContext(iam.WithAnonymous(r.Context()))
	}
	resolved, refusal := g.Resolve(w, r)
	if refusal != nil {
		return WithRefusal(resolved, refusal)
	}
	return resolved
}

// refusalKey carries what the guard would have refused an [Unguarded] request with.
type refusalKey struct{}

// WithRefusal is r with what the guard has against the credential on it.
func WithRefusal(r *http.Request, refusal *Refusal) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), refusalKey{}, refusal))
}

// RefusalOf is what the guard would have answered r with, which is on an [Unguarded]
// route and whose credential it resolved: nil where it had nothing against it.
func RefusalOf(r *http.Request) *Refusal {
	refusal, _ := r.Context().Value(refusalKey{}).(*Refusal)
	return refusal
}

// clientKey carries the caller's address the guard resolved.
type clientKey struct{}

// ClientOf is r's caller as the guard resolved it, once, through the trusted
// proxies: the address every line naming the client logs (logging.Remote). The
// peer's host where no guard ran, which is a wiring bug.
func ClientOf(r *http.Request) string {
	if client, ok := r.Context().Value(clientKey{}).(string); ok {
		return client
	}
	return hostOf(r.RemoteAddr)
}
