// Package runtoken is the signed, self-describing credential a per-run
// endpoint carries: in its own URL path, or, at Gitlet's /box/git/,
// as git's Basic password.
//
// # Why a token in the path at all
//
// Three edges of this engine are reachable by something running INSIDE a
// sandbox: the OTLP receiver a harness exports telemetry to, the MCP bridge it
// calls the seat's tools through, and Gitlet, which a coding box fetches and
// pushes its run's repositories at (internal/gitlet/host's BoxTokens, under
// /box/git/). None can be given the API's own token — that credential reads
// the whole company, and handing it to a box running generated code is the
// failure the sandbox exists to prevent. So what
// authenticates a request there is a credential that is worth nothing outside
// one run and ends with it, and it rides in the path because the first two
// clients are a vendor's OTLP exporter and a vendor's MCP client: neither
// takes an arbitrary header the engine chooses. git takes none either, and
// presents a credential only as a Basic password its credential helper
// answers, which is where the box's rides.
//
// # Signed and self-describing, not a key into a map
//
// Minting and verifying happen on DIFFERENT NODES of a fleet: the node running
// the seat mints when it starts a run, and the node the box reaches verifies
// when it calls back, which for telemetry is whichever node the box can see.
// An in-memory store makes those the same process by assumption, and a fleet
// then refuses every request that reached any other node, from every run,
// visible only as retry noise inside a sandbox nobody is watching. Expiry
// rides in the token too, so nothing is reaped and a restart does not
// invalidate a live run's endpoint.
//
// # Every domain's tokens expire but the tool bridge's
//
// ONE DOMAIN MINTS A TOKEN WITH NO EXPIRY OF ITS OWN ([Options.Lifelong],
// [Signer.MintLifelong]): the tool bridge's (internal/api/mcpbridge's
// KeyDomain). There every request is answered only by the node holding the
// run's seat, against the job's live opening, which the run's end closes, a
// capped run's at the collection after its cap; a job id is never minted
// again; and the box holds the one endpoint its launch wrote into its
// harness's configuration, which nothing renews. An expiry there could only
// refuse a run still working, and each node would read it on its own clock,
// which may run ahead of the holder's. Every other domain's endpoint relies on
// its expiry, to end a token or as a backstop, so a token with none is refused
// there both ways ([ErrLifelong]).
//
// # The token names the key that signed it
//
// Every key in the fleet's keyring derives its own signing key, and the token
// carries a TAG naming which one it was signed under, exactly as the secret
// store's envelope carries the id of the key that sealed it. A verifier looks
// the tag up; a tag it does not hold is refused, never quietly retried against
// the active key.
//
// That is what makes a keyring rotation survivable. Derived from the whole
// keyring instead — which is what this did — every process that had loaded a
// different key SET derived a different key, so the moment an operator added
// k2 the nodes that had restarted refused every token minted by the nodes that
// had not, in both directions, for the length of the rollout. Worse, it
// invalidated tokens MID-RUN: a detached executor's box would keep exporting
// telemetry and calling tools against a credential the fleet no longer
// recognised, with nothing in the config looking wrong. Tagged, the runbook is
// add a key, restart, flip active, restart, drop the old key once the longest
// token lifetime has passed, and nothing in flight ever dies.
//
// The tag is a digest of (domain, key id) rather than the id itself, so the
// grammar constrains nothing an operator may name and a token in a proxy log
// discloses no key ids.
//
// # The version is what redaction keys on
//
// Every token opens with the literal `crewlet_rt1`, which internal/redact
// knows as it knows a GitHub token by its `ghp_`: a token is
// `crewlet_rt1.<tag>.<subject>.<expiry>.<signature>`, and what a box hands
// back — its report, its transcript, its question, its live output — is
// redacted of every text of that shape. By its SHAPE, because no node that
// collects a run holds the tokens its launch minted: the run's row carries
// none, so there is no value to redact by, and a harness that prints its
// environment or its MCP configuration prints its run's telemetry and bridge
// tokens. A bare `v2`, which this was, is a word prose holds, so no rule could
// key on it without redacting prose.
//
// The literal is spelled in both packages, since redact imports nothing of
// the engine; runtoken's TestAMintedTokenIsRedacted holds the two to one
// spelling, and a token's shape to the rule: the tag's [tagLen] characters,
// the HMAC-SHA256's 43 in unpadded base64url, and a subject that holds no dot
// (its separator; a subject that did would make a token [Signer.Validate]
// refuses), no `[`, no `\` and none of the space, tab, line feed, form feed
// and carriage return the rule reads as `\s` ([subjectEnds]), which a
// token's place in a URL path rules out — every issuer's subject is a trace
// id, a nonce and a run id, or base64url. And it runs to [redact.MaxReach]
// bytes at most, as far as the rule reads one. [Signer.Mint] refuses any other subject, so no token is
// minted that a box could print unredacted; the test holds both directions,
// byte by byte and at the bound.
//
// # One implementation, because it was two
//
// This was written once for the OTLP receiver and would have been written a
// second time for the MCP bridge. The two copies would have had to agree about
// the version prefix, the separator, the base64 alphabet, the constant-time
// compare and the clock — five decisions, none of them locally obvious, in two
// files that nothing compares. The same rule the webhook-secret format follows
// (internal/whsec): a grammar that more than one caller must agree on has one
// definition.
//
// Each endpoint signs under a DOMAIN mixed into the key derivation, so a
// token minted for one endpoint (OTLP, the tool bridge, Gitlet's box git, an
// artifact view ticket) never validates at another. A keyring that cannot
// sign for the fleet is refused ([ErrNoKeyring]), never given a per-process
// key: that key validated only on the node that minted it, and no node lacks
// a keyring any more.
//
// The per-key derivation is that rule's too beyond tokens: [DeriveKey] and
// [KeyTag] also yield an embedded fleet's broker credentials — each route's
// password, each leaf link's and operator's nkey — under domains of their own
// (internal/queue/jetstream, ADR-0094), so one rotation runbook moves the
// tokens, the sessions and the broker together, with no step for any one of
// them.
package runtoken

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/redact"
)

// version prefixes every token, so a future format can be told from this one
// rather than failing as a bad signature — and so that a token is known by its
// shape wherever it is printed. See the package doc's "The version is what
// redaction keys on".
const version = "crewlet_rt1"

// minTTL floors a mint. A token that expired before it was handed over is a
// run that fails on its first call for a reason nothing in the config
// explains.
const minTTL = time.Second

// tagLen is how much of the (domain, key id) digest names the key.
//
// Eight base64 characters is 48 bits over a keyring an operator writes by
// hand — a handful of entries, all of them chosen — so a collision is not a
// risk being managed, it is arithmetic. It is short because it rides in a URL
// path beside the subject and the signature.
const tagLen = 8

// ErrNoKeyring reports a keyring that cannot sign for the fleet: empty, or
// with an active id that names none of its keys.
//
// IT USED TO TAKE A PER-PROCESS RANDOM KEY INSTEAD, which works for one process
// and nothing else: a fleet mints on one node and verifies on another, so every
// token a box presented to any node but the one that minted it was refused as
// forged, with nothing in the configuration looking wrong. That fallback was
// the posture of a node with no keyring, and there is no such node any more —
// Tier A refuses a file without one, and the engine refuses to start — so a
// Material that reaches here unusable is a caller's mistake, refused by name
// rather than papered over with a key nobody else holds.
var ErrNoKeyring = errors.New("runtoken: no keyring to sign per-run tokens under")

// KeyMaterial is one keyring entry: an id every node agrees on, and the
// material behind it.
//
// THE MATERIAL IS RESOLVED before it reaches here: Tier A expands its whole
// document from the environment before decoding it (never from the secret
// store, whose own key this is). So two nodes that spell one key differently
// — a `${K}` on one, the literal on the other — derive the same key, because
// they read the same bytes; it used to say the references arrived verbatim,
// which would have split every token across exactly that fleet.
type KeyMaterial struct {
	ID       string
	Material string
}

// Material is the fleet's keyring as a token issuer sees it.
type Material struct {
	// ActiveID names the key new tokens are signed under. A Material whose
	// ActiveID names no entry cannot sign, the same as an empty one — Tier A
	// refuses that combination before a node reaches here, and [New]
	// refuses it too.
	ActiveID string

	// Keys is every key a token may have been signed under, including the
	// active one. A key stays here for as long as a token signed under it
	// could still be presented.
	Keys []KeyMaterial
}

// Source is the fleet's keyring as it stands, which an issuer reads at each use
// ([keyring.Source]).
type Source = keyring.Source[Material]

// Ring implements [Source]: a Material is one that never changes.
func (m Material) Ring() (Material, uint64) { return m, 0 }

// Usable reports whether this material can sign for the fleet: whether its
// active id names one of its keys.
func (m Material) Usable() bool {
	for _, key := range m.Keys {
		if key.ID == m.ActiveID {
			return true
		}
	}
	return false
}

// Signer mints and validates tokens.
//
// SAFE FOR CONCURRENT USE: a token is a function of the keyring as it stands,
// the subject and the clock.
type Signer struct {
	keys      *keyring.Derived[Material, DomainKeys]
	clock     fleettime.Clock
	allowance time.Duration
	lifelong  bool
}

// Options configure [New].
type Options struct {
	// Domain separates one endpoint's tokens from another's. Without it a
	// token minted for the telemetry receiver would validate at the tool
	// bridge: both are HMACs over the same fleet keyring, and the subject
	// is just a string. It is the same reason a signing key is never
	// reused across protocols.
	Domain string

	// Material is the fleet's keyring. One that cannot sign for the fleet
	// is refused ([ErrNoKeyring]).
	Material Source

	// Clock is the fleet's time tokens are minted and judged by: an expiry
	// is a [fleettime.Deadline], so a token another node minted is never
	// refused early (ADR-0203). Required, the engine's FleetTime(): fleet
	// time is never worse than the raw clock, which it is until measured, so
	// a domain one node mints and judges takes it too. WALL CLOCK, NOT
	// MONOTONIC: the expiry travels between processes.
	Clock fleettime.Clock

	// Allowance is how long past its expiry a token is still taken, on the
	// judging node's fleet time: zero for a token whose lifetime is a
	// bound, twice objstore.AssumedClockSkew for one whose lifetime is a
	// backstop something else bounds (ADR-0203). Never negative.
	Allowance time.Duration

	// Lifelong lets this domain's tokens carry no expiry of their own
	// ([Signer.MintLifelong]): the tool bridge's alone (package doc, "Every
	// domain's tokens expire but the tool bridge's"). A signer without it
	// refuses to mint one ([ErrLifelong]) and to validate one.
	Lifelong bool
}

// New builds a signer, or refuses a keyring that cannot sign for the fleet.
func New(opts Options) (*Signer, error) {
	keys, err := keyring.Derive(opts.Material, func(ring Material) (DomainKeys, error) {
		return signingKeys(opts.Domain, ring)
	})
	if err != nil {
		return nil, err
	}
	if opts.Allowance < 0 {
		return nil, fmt.Errorf("runtoken: a %s signer's allowance is %v; a token is "+
			"never refused before its own expiry", opts.Domain, opts.Allowance)
	}
	if opts.Clock.IsZero() {
		return nil, fmt.Errorf("runtoken: a %s signer's Options.Clock is unset; pass the engine's FleetTime()",
			opts.Domain)
	}
	return &Signer{keys: keys, clock: opts.Clock, allowance: opts.Allowance, lifelong: opts.Lifelong}, nil
}

// signingKeys is ring's keys in domain, or the refusal of a ring that cannot
// sign for the fleet.
func signingKeys(domain string, ring Material) (DomainKeys, error) {
	if !ring.Usable() {
		if len(ring.Keys) == 0 {
			return DomainKeys{}, fmt.Errorf("%w: secrets.keys is empty, and a %s token "+
				"signed under a key of this process's own would be refused by "+
				"every other node — run `crewlet secrets keygen`", ErrNoKeyring, domain)
		}
		return DomainKeys{}, fmt.Errorf("%w: secrets.active_key_id %q names none of "+
			"secrets.keys, so a %s token has no key to be signed under",
			ErrNoKeyring, ring.ActiveID, domain)
	}
	return KeysIn(domain, ring), nil
}

// ErrSubject reports a subject [Signer.Mint] refuses: one internal/redact
// would not know a token over by its shape.
var ErrSubject = errors.New("runtoken: a token over this subject would not be redacted")

// ErrLifelong reports a token with no expiry asked of, or shown to, a signer
// whose domain did not declare its tokens may carry none ([Options.Lifelong]).
var ErrLifelong = errors.New("runtoken: this domain's tokens expire")

// lifelong is the expiry a token with none carries: an instant no token of an
// expiring domain names, since every one is minted at least [minTTL] past a
// clock that reads past the epoch, and digits, as internal/redact reads one.
const lifelong = "0"

// Mint returns a token scoped to one subject, valid for ttl, signed under the
// keyring's active key and naming it, or refuses a subject its token could
// not carry ([ErrSubject]).
//
// The SUBJECT is what the endpoint needs to know about the caller and nothing
// more (a trace id, a run id); it travels in a URL, so it grants nothing alone.
// AND IT IS ONE REDACTION KNOWS A TOKEN BY ([redactable]), or it is refused: a
// byte of [subjectEnds] or more than [redact.MaxReach] bytes makes a token
// internal/redact does not know by shape (the package doc's "The version is
// what redaction keys on"), persisted as printed. An error, never a panic: a
// subject can carry what a person named.
func (s *Signer) Mint(subject string, ttl time.Duration) (string, error) {
	return s.MintUntil(subject, s.clock.DeadlineIn(max(ttl, minTTL)))
}

// MintUntil is [Signer.Mint] for a token whose expiry is a deadline the
// caller holds, which it has judged live: a ticket's claims' own, past its
// grace. The zero Deadline, a token nobody bounded, is refused.
func (s *Signer) MintUntil(subject string, expires fleettime.Deadline) (string, error) {
	if expires.IsZero() {
		return "", errors.New("runtoken: a token's expiry is unset, and one read as 'never' " +
			"is a token nobody bounded")
	}
	return s.mint(subject, strconv.FormatInt(expires.Shown().Unix(), 10))
}

// MintLifelong is [Signer.Mint] for a token with no expiry of its own, which
// only a signer of a [Options.Lifelong] domain mints ([ErrLifelong]).
func (s *Signer) MintLifelong(subject string) (string, error) {
	if !s.lifelong {
		return "", ErrLifelong
	}
	return s.mint(subject, lifelong)
}

// mint signs subject and expiry under the active key, or refuses a subject
// its token could not carry ([ErrSubject]).
func (s *Signer) mint(subject, expiry string) (string, error) {
	if err := redactable(subject); err != nil {
		return "", err
	}
	keys := s.keys.Get()
	payload := version + "." + keys.Active + "." + subject + "." + expiry
	return payload + "." + s.sign(keys.ByTag[keys.Active], payload), nil
}

// subjectEnds are the bytes internal/redact reads no run token's subject
// across: the dot that ends it, `[`, which opens a marker, `\`, which opens
// an escaped line break, and what RE2 reads as `\s`, a space, a tab, a line
// feed, a form feed and a carriage return. No more: a vertical tab or a space
// past ASCII is a subject's to it, and refused here, a token it redacts would
// go unminted.
const subjectEnds = ".[\\ \t\n\f\r"

// redactable refuses a subject a token over which internal/redact would not
// know by its shape ([Signer.Mint]): one holding a byte of [subjectEnds], or
// longer than [redact.MaxReach].
func redactable(subject string) error {
	if len(subject) > redact.MaxReach {
		return fmt.Errorf("%w: it is %d bytes, past the %d internal/redact reads a token's subject to",
			ErrSubject, len(subject), redact.MaxReach)
	}
	if i := strings.IndexAny(subject, subjectEnds); i >= 0 {
		return fmt.Errorf("%w: it holds %q at byte %d, where internal/redact ends a token's subject",
			ErrSubject, subject[i:i+1], i)
	}
	return nil
}

// Validate returns the token's subject, or empty for one that is forged,
// malformed, expired, signed under a key this node does not hold, or with no
// expiry in a domain whose tokens expire ([Options.Lifelong]).
//
// A FOUR-WAY ANSWER COLLAPSED TO ONE ON PURPOSE. The caller's only move for
// any of them is to refuse the request, and telling a caller which of its
// tokens was wrong tells an attacker the same. In particular an unknown tag
// is refused rather than retried against the active key: a token signed under
// a key that has been dropped is exactly as invalid as a forged one, and a
// fallback would make the drop do nothing.
func (s *Signer) Validate(token string) string {
	subject, _ := s.verify(token)
	return subject
}

// verify is the subject of a token and the key it was signed under, or neither
// for one that [Signer.Validate] refuses.
func (s *Signer) verify(token string) (subject string, key []byte) {
	parts := strings.Split(token, ".")
	if len(parts) != 5 || parts[0] != version {
		return "", nil
	}
	key, held := s.keys.Get().ByTag[parts[1]]
	if !held {
		return "", nil
	}
	payload := strings.Join(parts[:4], ".")
	// CONSTANT TIME. A byte-by-byte compare leaks the signature one byte
	// at a time to anyone who can time the endpoint, and these endpoints
	// are deliberately reachable without other credentials.
	if !hmac.Equal([]byte(parts[4]), []byte(s.sign(key, payload))) {
		return "", nil
	}
	if parts[3] == lifelong {
		if !s.lifelong {
			return "", nil
		}
		return parts[2], key
	}
	expires, ok := expiryOf(parts[3])
	if !ok || expires.Plus(s.allowance).Passed(s.clock) {
		return "", nil
	}
	return parts[2], key
}

// DeriveFor is a key for label under the key that signed token, or nil for a
// token this signer does not hold valid: the same on every node and for as long
// as the token verifies, whichever key is active by then.
func (s *Signer) DeriveFor(token, label string) []byte {
	subject, key := s.verify(token)
	if subject == "" {
		return nil
	}
	mac := hmac.New(sha256.New, key)
	// No token's payload begins so ([version]), so no signature is such a key.
	mac.Write([]byte("derive|" + label))
	return mac.Sum(nil)
}

// expiryOf is the deadline a token's expiry field encodes, in Unix seconds.
//
//fleettime:decode
func expiryOf(field string) (fleettime.Deadline, bool) {
	seconds, err := strconv.ParseInt(field, 10, 64)
	if err != nil {
		return fleettime.Deadline{}, false
	}
	return fleettime.StoredDeadline(time.Unix(seconds, 0)), true
}

func (s *Signer) sign(key []byte, payload string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(payload))
	// URL-SAFE and unpadded, because the token is a path segment: standard
	// base64's `+` and `/` would need escaping, and a `=` in a path is
	// legal but normalised differently by enough proxies to matter.
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// KeyTag names one key inside one domain, in a form a URL path or a cookie
// value can carry.
//
// EXPORTED FOR THE OTHER CONSUMERS. internal/iam/session mints a bearer of its
// own shape under its own domain, and it must tag the key the same way — a
// second derivation of "which key signed this" would be this package's own
// one-implementation rule broken by the package that states it. The embedded
// broker is the third (internal/queue/jetstream's FleetAuthFrom): a route
// presents its key's tag as its username, so a refusal can name the key a
// peer presented without the peer learning any configured id.
func KeyTag(domain, id string) string {
	sum := sha256.Sum256([]byte("tag|" + domain + "|" + id))
	return base64.RawURLEncoding.EncodeToString(sum[:])[:tagLen]
}

// DeriveKey is one key's signing key for one domain.
//
// The id is bound in beside the material so that two keyring entries that
// somehow carried the same material still sign differently, and so that a key
// moved to another id is a different key rather than the same one wearing a
// new name.
func DeriveKey(domain, id, material string) []byte {
	sum := sha256.Sum256([]byte("key|" + domain + "|" + id + "|" + material))
	return sum[:]
}

// DomainKeys are a ring's keys in one domain: each under the tag that names it
// in what it signed ([KeyTag]), and the tag of the active one, empty where the
// ring's active id names none of its keys.
type DomainKeys struct {
	Active string
	ByTag  map[string][]byte
}

// KeysIn derives every key of ring in domain.
func KeysIn(domain string, ring Material) DomainKeys {
	out := DomainKeys{ByTag: make(map[string][]byte, len(ring.Keys))}
	for _, key := range ring.Keys {
		tag := KeyTag(domain, key.ID)
		out.ByTag[tag] = DeriveKey(domain, key.ID, key.Material)
		if key.ID == ring.ActiveID {
			out.Active = tag
		}
	}
	return out
}

// OneKey is a keyring with a single key, which is what a single-node
// deployment has and what a test wants: every token is signed under it and
// tagged with it, so the rotation arms are exercised by keyrings that actually
// carry two.
func OneKey(id, material string) Material {
	return Material{ActiveID: id, Keys: []KeyMaterial{{ID: id, Material: material}}}
}
