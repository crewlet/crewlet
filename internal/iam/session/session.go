// Package session mints and validates the signed cookie a browser holds, and
// resolves it to the person and the seat behind it.
//
// # What a bearer is, and what it is not
//
// It is SIGNATURE-STATELESS AND ROW-STATEFUL, and neither half works alone. A
// purely stateless cookie cannot be revoked before it expires, so off-boarding
// somebody would be impossible. A purely stateful one — an opaque id into a
// table — costs a database read for every forged cookie an attacker sends and
// has nothing at all to say until the row it names has been applied on the
// node the request reached. Signed plus row-backed gets both: the signature,
// the deadlines and the person's revocation epoch are checked with no I/O, and
// the row supplies revocation and the "sign me out everywhere" listing from
// THIS NODE'S OWN replicated copy, with no network hop on the request path.
//
// # There is no validation cache, anywhere
//
// Not an omission — there is nothing to cache. The lookup is a local read of a
// replicated row and a map lookup on the running organisation, and the store is
// never on a network path from the request. A cache here would add a second
// idea of who is signed in, with its own staleness, in front of a read that is
// already local — and the thing it would be caching is exactly the thing a
// revocation has to invalidate within an applier's lag.
//
// # 503 AND NEVER 401 ON A NODE THAT IS BEHIND
//
// The rule that shapes both tables in this package. A browser reads 401 as
// "sign in again" and discards the cookie, so one stalled applier answering
// 401 would log every person on that node out and send them all back to the
// sign-in form at once. A node that cannot tell whether a
// session is valid says so — 503 — and a node that KNOWS it is not says 401.
// The grace exists only for the arm a lagging node can honestly serve, reads
// of a session it has not yet seen, and it ends at [statelog.StallGrace],
// which is the same sixty seconds the alarm table already calls a stall: a
// node serving stale identity is by definition a node already alarmed.
//
// # An expiry is decided first and announced to nobody
//
// A deadline needs no row, so an expired cookie is refused even by a node that
// cannot read its estate. Nothing records the expiry: announcing each one once
// would take a remembered set the size of every session a node had noticed, and
// a second read to tell it from an ending a record had already announced. A
// write on a node below the bearer's start position waits for it, up to
// auth.SessionCatchUp, instead of answering 503: a sign-in answers before any
// node applies its session, so the next request owes that wait.
//
// # The keyring is required, and a per-process key is refused
//
// A key of this process's own would be catastrophic here: every ingress node
// would derive a different key and reject every peer's cookies, so a browser
// would be signed in on whichever node its request happened to reach. So [New]
// REFUSES a keyring that cannot sign for the fleet, by name, rather than
// minting cookies nobody else can read — as [runtoken.New] does for a per-run
// token, which once took a per-process key and no longer does. The engine
// doesn't start without the fleet's keys, so what reaches here unusable is a
// caller's mistake rather than a posture.
//
// What it does share with [runtoken] is the KEY TAG: a bearer names the key
// that signed it, a verifier looks that tag up, and a tag it does not hold is
// refused rather than retried against the active key. That is what lets the
// fleet take a new key into use while people are signed in: what an older one
// signed goes on until everybody is signed out, which ends it ([Options.Known]).
package session

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/words"
)

// Version prefixes every bearer, so a later format is told from this one
// rather than failing as a bad signature.
const Version = "v4"

// SigningDomain separates a session bearer from every other thing this fleet's
// keyring signs.
//
// WITHOUT IT a cookie would validate at the telemetry receiver and a per-run
// token would validate here: all of them are HMACs over the same keyring, and
// a subject is just a string. It is the same reason a signing key is never
// reused across protocols, and [runtoken.KeyTag] binds it into the tag as well
// as into the key, so a tag minted for one domain does not even resolve in
// another.
const SigningDomain = "crewlet/iam/session/v2"

// Limits are what a session is held to on the request that decides it: the
// company's sign-in policy, held within this node's limits, read per request
// so a change applies without a restart (ADR-0152).
type Limits struct {
	// Lifetime is the longest a session lives from its sign-in.
	Lifetime time.Duration
	// Idle is how long a session lives unused.
	Idle time.Duration
}

// ReissueAfter is how stale a cookie may be before a request gets a fresh one.
//
// FIVE MINUTES, or a tenth of a shorter idle limit ([reissueAfter]): a session
// may end that much early, and a page making twenty requests re-issues once.
// A re-issue writes nothing; the deadline is in the signature.
//
// EVERY RE-ISSUE MOVES THE COOKIE'S BYTES, so nothing keys a cache on them:
// what a browser keeps is keyed on who it was answered for, and a re-issue
// ([Issue]) leaves it alone.
const ReissueAfter = 5 * time.Minute

// reissueAfter is how stale a cookie whose idle window is idle may be before
// it is re-issued, so a short idle limit loses at most a tenth of itself.
func reissueAfter(idle time.Duration) time.Duration { return min(ReissueAfter, idle/10) }

// CookieBaseName is the bearer's name without the `__Host-` prefix.
const CookieBaseName = "crewlet_session"

// HostCookieName is the name a bearer takes on an https deployment.
//
// THE `__Host-` PREFIX IS WHAT MAKES THE COOKIE UNFORGEABLE BY A SIBLING: a
// browser refuses to set one unless it is Secure, path `/` and carries no
// Domain attribute, so `evil.example.com` cannot write a session cookie that
// `crewlet.example.com` would then read. It is also why the name has to change
// on a plain-http deployment rather than the prefix simply being ignored — a
// browser rejects the Set-Cookie outright, and the sign-in would appear to
// succeed and then not stick.
const HostCookieName = "__Host-" + CookieBaseName

// CookieName is what the bearer is set under for a deployment reachable at
// externalURL.
//
// THE SCHEME DECIDES, from the CONFIGURED url rather than the request: behind
// a TLS-terminating proxy the engine reads no `r.TLS`, so the request would
// make every deployment look like plain http and drop the prefix where needed.
//
// ANYTHING THAT IS NOT PLAIN http TAKES THE PREFIX, an unparseable or empty
// value included. The failures are not symmetric: a prefixed cookie on a
// loopback http deployment visibly fails to stick during setup, while an
// unprefixed one on public https works and silently accepts one a sibling
// subdomain wrote.
func CookieName(externalURL string) string {
	if HostPrefixed(externalURL) {
		return HostCookieName
	}
	return CookieBaseName
}

// HostPrefixed reports whether a deployment reachable at externalURL names its
// cookies with the `__Host-` prefix — everything but plain http, for
// [CookieName]'s reasons — which is also whether they must be Secure.
func HostPrefixed(externalURL string) bool {
	parsed, err := url.Parse(strings.TrimSpace(externalURL))
	return err != nil || parsed.Scheme != "http"
}

// Issue hands a browser the bearer's cookie: a sign-in by any way in, a
// re-issue that moves the idle deadline ([Validation.Reissue]), and the session
// a step-up, an enrolment or a password change opens in place of the one
// presented.
//
// IT LEAVES THE BROWSER'S CACHE ALONE. What a browser keeps is keyed on who it
// was answered for (internal/api/httpjson's Immutable varies on the bearer and
// the dashboard's reader), never on the cookie, whose bytes move at every
// re-issue ([ReissueAfter]). Emptying the cache here held the response while
// the browser scanned its whole cache for this origin (crbug.com/40233601).
func Issue(w http.ResponseWriter, externalURL, bearer string, expires fleettime.Deadline) {
	http.SetCookie(w, bearerCookie(externalURL, bearer, expires.Shown()))
}

// End ends the session in a browser under every name a bearer can be held
// under, and does nothing else: a session the guard refused, a gesture that
// found its person removed, a password changed elsewhere.
//
// NO Clear-Site-Data, because the guard calls this on any route a refused
// cookie reaches: the dashboard's document, each of its scripts, /health and
// the socket's handshake. Chrome holds every such response until it has
// emptied this origin's HTTP cache, and a tab presenting an expired cookie
// never finished loading.
func End(w http.ResponseWriter, externalURL string) {
	for _, deleted := range deletions(externalURL) {
		http.SetCookie(w, deleted)
	}
}

// SignOut is [End] for a person's own sign-out of this browser, which also
// empties the browser's HTTP cache for this origin.
//
// ONLY HERE, because an answer kept from a request naming no reader (a tab
// opening an API route itself, with no Authorization header) is keyed for
// whoever uses the browser next. Sign-out is the one gesture where the person
// asks the browser to stop holding their access.
//
// A BROWSER HONOURS IT ONLY IN A SECURE CONTEXT (https, or loopback) and only
// where implemented: Chrome from 65, Safari from 17, Firefox from 63 to 93 and
// from 138. Elsewhere a kept answer stays until evicted, so one may be kept
// only where it is the same for every caller (internal/api/queries' Immutable).
func SignOut(w http.ResponseWriter, externalURL string) {
	w.Header().Set(clearSiteData, clearCache)
	End(w, externalURL)
}

// clearSiteData and clearCache are how [SignOut] empties a browser's HTTP
// cache: `"cache"` alone, the one store holding what a node answered. Never
// `"cookies"`, which reaches every other host under the registrable domain,
// and never `"storage"` or `"*"`, which take what the dashboard keeps in the
// browser's own storage, none of it an answer a node sent.
const (
	clearSiteData = "Clear-Site-Data"
	clearCache    = `"cache"`
)

// bearerCookie is the bearer as a browser must be given it.
//
// ONE PLACE THAT DECIDES THE ATTRIBUTES, five, each load-bearing: `HttpOnly`
// keeps it from page scripts, `Secure`, `Path=/` and NO `Domain` are what the
// `__Host-` prefix requires (`Path=/` also covers the whole API), and
// `SameSite=Lax` stops a cross-site form posting as somebody. They drift
// SILENTLY at call sites, so it is UNEXPORTED: a cookie is set only through
// [Issue], [End] and [SignOut].
//
// THE EXPIRY IS THE ABSOLUTE DEADLINE, never the idle one: dropping the cookie
// at the idle deadline would sign somebody out just as a re-issue was about to
// move it, and no expiry keeps re-presenting a dead cookie for ever.
func bearerCookie(externalURL, value string, expires time.Time) *http.Cookie {
	return &http.Cookie{
		Name:     CookieName(externalURL),
		Value:    value,
		Path:     "/",
		Expires:  expires.UTC(),
		HttpOnly: true,
		Secure:   CookieName(externalURL) == HostCookieName,
		SameSite: http.SameSiteLaxMode,
	}
}

// deletion is the cookie that ends a session in the browser.
//
// THE SAME ATTRIBUTES AS [bearerCookie], which is why it is here rather than
// at the sign-out route: a browser matches a deletion on name, path and
// domain, so one that differs in any of them leaves the original in place and
// the person signed in — visibly signed out, still holding a live bearer.
func deletion(externalURL string) *http.Cookie {
	out := bearerCookie(externalURL, "", time.Unix(0, 0))
	out.MaxAge = -1
	return out
}

// CookieNames are the two names a browser can be holding a bearer under, the
// prefixed one first.
//
// BOTH, AND IN ONE PLACE. The scheme of `api.external_url` decides which name
// a node ISSUES, but a browser keeps whatever it was issued: a deployment that
// corrected its URL from http to https has every signed-in browser still
// holding the bare name. Everything that ENDS a bearer therefore reaches both
// ([Held] and [End]) while only the issued name AUTHENTICATES, which is
// [Presented]'s rule.
var CookieNames = []string{HostCookieName, CookieBaseName}

// Presented is the bearer a request carries under the name a deployment
// reachable at externalURL issues — [CookieName] — or empty.
//
// ONE NAME, READ AS ISSUED, because the prefix is the whole of what keeps a
// sibling host's cookie out: a browser sets `__Host-crewlet_session` only from
// this exact host, while any host under the same registrable domain can write
// `crewlet_session`. Read under either name, a sibling that planted ITS OWN
// valid session under the bare name signed a visitor in as that session's
// person, every change landing in an account the sibling's author can read:
// the fixation the prefix closes. So a move to https signs each browser in
// again once, and [Held] lets sign-out still end what the old name held.
func Presented(r *http.Request, externalURL string) string {
	if c, err := r.Cookie(CookieName(externalURL)); err == nil {
		return c.Value
	}
	return ""
}

// Held is every bearer a request carries under either name, the one a
// deployment reachable at externalURL issues first.
//
// FOR ENDING AND NEVER FOR AUTHENTICATING: a sign-out closes each one that
// verifies and is still live, so a browser holding the name an http deployment
// issued before it moved to https — a name [Presented] no longer reads — has
// that session closed rather than merely its cookie forgotten. Reaching a
// planted cookie here ends its planter's own session, which is theirs to lose.
func Held(r *http.Request, externalURL string) []string {
	issued := CookieName(externalURL)
	var out []string
	if c, err := r.Cookie(issued); err == nil && c.Value != "" {
		out = append(out, c.Value)
	}
	for _, name := range CookieNames {
		if name == issued {
			continue
		}
		if c, err := r.Cookie(name); err == nil && c.Value != "" {
			out = append(out, c.Value)
		}
	}
	return out
}

// deletions are the cookies that end a session in a browser under EVERY name
// one can be held under — [deletion] for the name this deployment issues, and
// a deletion for the other.
//
// A DELETION MATCHES ON NAME, PATH AND DOMAIN, never on the security flags,
// so the second only has to agree with [bearerCookie] on those three — which
// it does, carrying Path `/` and no Domain. It is Secure exactly when its name
// requires it: a `__Host-` Set-Cookie without Secure is refused outright, so
// the prefixed deletion always carries it (and a plain-http deployment,
// which can hold no prefixed cookie, merely has it ignored), while the bare
// deletion is plain, which a secure page may set and an insecure one must.
func deletions(externalURL string) []*http.Cookie {
	issued := deletion(externalURL)
	out := []*http.Cookie{issued}
	for _, name := range CookieNames {
		if name == issued.Name {
			continue
		}
		out = append(out, &http.Cookie{
			Name: name, Value: "", Path: "/", Expires: time.Unix(0, 0).UTC(),
			MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode,
			Secure: name == HostCookieName,
		})
	}
	return out
}

// ErrNoKeyring reports a ring that cannot sign for the fleet.
//
// ITS OWN SENTINEL: the honest thing is to refuse rather than to mint cookies
// each node rejects on the next request that lands somewhere else. The fleet's
// keys always have an active one, so a caller treats it as the fault it is.
var ErrNoKeyring = errors.New("session: no fleet keyring")

// Options configure [New].
type Options struct {
	// Material is the fleet's keys whose bearers count. A ring that cannot sign for
	// the fleet is REFUSED — see the package doc.
	Material runtoken.Source

	// Known is every key that this node has, those too that count no more since
	// everybody was signed out: what one of these signed is a session that is over
	// ([RowEnded]) and no forgery. Nil is none but Material's.
	Known runtoken.Source

	// Clock is the fleet's time, required: the engine's FleetTime(). Every instant a
	// bearer carries was written on another node, so it is stamped at the
	// latest the fleet's time can be and judged at the earliest: an idle
	// deadline is never read as passed early, and honoured late by the two
	// nodes' measured errors alone, each held to [fleettime.WindowClockErr]
	// (ADR-0203). WALL CLOCK, NOT MONOTONIC: a monotonic reading's epoch is
	// per-boot.
	Clock fleettime.Clock

	// Limits are the company's lifetime and idle limits as this node holds
	// them, read on every mint, re-issue and validation. Nil is the engine's
	// defaults, what a node with no company and no limits enforces.
	Limits func() Limits
}

// Signer mints and validates bearers.
//
// SAFE FOR CONCURRENT USE: a bearer is a function of the keyring as it stands,
// the session's own facts and the clock. There is nothing here to invalidate,
// which is the same sentence as "there is no validation cache".
type Signer struct {
	keys   *keyring.Derived[runtoken.Material, runtoken.DomainKeys]
	known  *keyring.Derived[runtoken.Material, runtoken.DomainKeys]
	clock  fleettime.Clock
	limits func() Limits
}

// New builds a signer, or refuses the deployment.
func New(opts Options) (*Signer, error) {
	keys, err := keyring.Derive(opts.Material, func(ring runtoken.Material) (runtoken.DomainKeys, error) {
		if !ring.Usable() {
			return runtoken.DomainKeys{}, fmt.Errorf("%w: no usable key for session cookies: %w",
				ErrNoKeyring, errNoActiveKey(ring))
		}
		return runtoken.KeysIn(SigningDomain, ring), nil
	})
	if err != nil {
		return nil, err
	}
	if opts.Known == nil {
		opts.Known = opts.Material
	}
	known, err := keyring.Derive(opts.Known, func(ring runtoken.Material) (runtoken.DomainKeys, error) {
		return runtoken.KeysIn(SigningDomain, ring), nil
	})
	if err != nil {
		return nil, err
	}
	if opts.Clock.IsZero() {
		return nil, errors.New("session: Options.Clock is unset; pass the engine's FleetTime()")
	}
	// Every deadline a bearer carries is a session's end: its clock is held to
	// the identity windows' measure (ADR-0203).
	s := &Signer{keys: keys, known: known, clock: opts.Clock.WithinAtMost(fleettime.WindowClockErr), limits: opts.Limits}
	if s.limits == nil {
		s.limits = func() Limits {
			p := config.DefaultSignInPolicy()
			return Limits{Lifetime: p.SessionLifetime, Idle: p.IdleTimeout}
		}
	}
	return s, nil
}

// errNoActiveKey says which half of the ring is missing: every key, or the one
// that its active id names.
func errNoActiveKey(m runtoken.Material) error {
	if len(m.Keys) == 0 {
		return errors.New("the keyring is empty")
	}
	held := make([]string, 0, len(m.Keys))
	for _, key := range m.Keys {
		held = append(held, key.ID)
	}
	return fmt.Errorf("the active key is %q and the ring holds %s",
		m.ActiveID, words.And(held))
}
