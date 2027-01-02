// Package httpjson is how every JSON surface in this engine answers.
//
// It exists because there were four byte-identical copies of the same response
// writer and three of the same body reader, and they had already drifted where
// it shows: one 413 said `body_too_large`, another `value_too_large`, and a
// third answered `payload too large` as plain text. A client cannot branch on
// a vocabulary that depends on which route it hit.
//
// The other half is subtler and was wrong at five call sites. [net/http.Error]
// sets `Content-Type: text/plain` and `X-Content-Type-Options: nosniff`, so
// handing it a JSON literal produces the one combination guaranteed to stop a
// strict client parsing it — the body says it is JSON, the headers swear it is
// not, and the sniffing that would otherwise paper over it is explicitly
// disabled. Every error here goes out as real JSON with the right type.
//
// # The refusal envelope
//
// Every refusal, from every surface, is ONE object with THREE parts:
//
//   - `error` — a [Code] from the table below. The machine-readable half:
//     clients branch on it, and only on it.
//   - `message` — ONE SENTENCE A PERSON READS. The dashboard renders it
//     verbatim, so each one is product copy rather than a log line, and it
//     belongs to the CODE rather than to the call site: the same refusal reads
//     the same wherever it came from, and a route with more to say says it in
//     the detail rather than rewording the sentence. A code covering refusals
//     with different remedies chooses among its sentences by the facts its
//     detail carries — never by who wrote it — which is how `unauthorized`
//     says the authority table's own reason ([messageFor]). Its per-reason
//     sentences hold EXACTLY the reasons `authz.RefusalFields` answers under
//     that code (a completeness test derives the set from the mapping): a
//     step-up, a machine token refused and an artifact not shared have codes
//     of their own, and a row for one was a sentence no refusal could reach.
//   - the [Detail] — the machine-readable facts about THIS refusal, as typed
//     JSON: `{"missing_grant": "secrets.reveal"}`, `{"retry_after_ms": 4000}`,
//     `{"relation": "leads", "subject": "sarah-chen"}`. Its `detail` and
//     `hint` texts are the two a person reads, and [Envelope] writes each as
//     a sentence ([Sentence]), so a handler hands over a Go error's text as
//     it is.
//
// `error` and `message` are RESERVED KEYS and always win, so a client that
// branches on the code can never find it displaced by a route's own field of
// the same name. Everything else in the object is the detail, written BESIDE
// them rather than nested under a `detail` key: one object with two reserved
// words has exactly one place any given fact lives, where a nested container
// offers two and leaves every client to look in both.
//
// # A 503 says when, or that waiting will not help
//
// A 503 is written by [Unavailable] or [UnavailableWith] and by nothing else,
// because those are the only writers that set the `Retry-After` and the
// envelope together: a dozen 503s written through [FailWith] told a client to
// come back and never said when. Zero seconds writes NO header, and that is a
// setting rather than an omission — a node missing its keyring has none after
// any wait, and the header's absence is how a client learns not to hammer it.
// `internal/api`'s source walk holds the settings surfaces to this,
// to hand-built bodies, and to codes minted outside the table.
//
// A 503 about a WRITE THAT MAY HAVE LANDED is [UnknownOutcome]'s, which says
// so as a field (`outcome: "unknown"`) beside the operation id, because a
// client has to tell it from a refusal that wrote nothing without reading a
// sentence — and the same walk refuses an `unvouched` spelled anywhere else.
// A route whose writes carry no operation id sends NO key (an empty `op_id`
// would be sent back; the config surface names the stored revision and the
// node holding it instead), and an unvouched one sets no `Retry-After`.
//
// A state-log refusal takes its seconds from `statelog.RetryAfter` through
// [RetrySeconds] (rounded UP) on every surface, and zero where waiting cannot
// clear it (an evicted node, a record this node cannot decode, a full log):
// two surfaces had each turned those into `Retry-After: 2`, and a client
// polled a node that would answer nothing until somebody readmitted it.
//
// # A 429 says how long
//
// A 429 is written by [Throttled] or [ThrottledWith] and nothing else. The wait
// goes out as a `Retry-After` rounded UP and never below a second: an answer
// with no header made a client retry at once into the same refusal, and a
// person read a lockout where there was a wait of seconds. A walk over
// `internal/api` refuses the status or the code spelled anywhere else.
//
// # A stale version is answered by where the request stated it
//
// A version named in an `If-Match` header and false is `412` (RFC 9110
// 13.1.1), `version_moved` or `revision_advanced`. A version stated in a body
// or a tool argument is the domain's `409`. `configapi.RacedError.Status` holds
// the rule for the config surface, and
// `TestEveryIfMatchReaderIsAReviewedPrecondition` holds every reader of the
// header under `internal/api` to it.
//
// # A strict body is read one way
//
// [DeclaresJSON] (the media type a cross-site form cannot send without a
// preflight) and [DecodeStrict] (one value, no undeclared field, nothing after
// it) are how the act route and the assistant's routes both read a body.
//
// # An answer that never changes
//
// [Immutable] is for an answer whose BYTES what the request named determine:
// whole object ids and arguments, never what the read stamps (a copy's
// position, a memo, an index's coverage, a page cut to the room it leaves).
// `queries.Immutable` states it. The entity tag is STRONG and of the encoded
// bytes, never a name for the request, so another build's other field is a new
// tag and a `304` never confirms a body the caller was not sent. `If-None-Match`
// is PARSED (a list, `*`, weak comparison), not split on commas, which an
// entity tag may hold. `Vary` is `Authorization, X-Crewlet-Reader` ([ReaderHeader],
// here because the guard and this both read it) and NEVER `Cookie`: a served
// session's cookie is re-issued every five minutes, so a key holding it missed
// every kept answer. Nor is the key kept apart by `Clear-Site-Data` on sign-in
// change: the guard's use of it made Chrome scan its whole cache.
//
// # Every answer says it is the engine's
//
// [EngineHeader] is set once around everything a socket serves
// (`api.servedOn`), because a body cannot say whose answer it is: a proxy can
// answer JSON with an `error` field. The dashboard requires it before reading
// an answer as the engine's (`dashboard/src/contract/engine.ts`).
//
// # And the answers no handler writes
//
// The router's own 404 and 405, which [Mux] turns into this envelope, so that
// EVERY refusal the engine writes carries a code — which is what lets a client
// tell the node's own answer from a proxy's page in front of it.
//
// # Escaped at the one writer, read by decoders
//
// [Write] marshals with encoding/json's default, which spells `<`, `>` and `&`
// as `\u003c`, `\u003e` and `\u0026`, and that is decided rather than left.
// The escaping protects nothing here: every listener answers with `nosniff`
// and a `default-src 'none'` policy (internal/api/pagepolicy), and no answer is
// ever embedded in a page. Nor does it cost anything, because every reader of
// the wire DECODES it, and a decoder reads `\u003c` as `<`. What it buys is
// that the wire is spelled ONE way: encoding/json re-escapes whatever a value
// embeds — a MarshalJSON's output, a json.RawMessage, a stored event payload —
// so escaping at this one writer spells every answer alike, whatever produced
// each part of it. Switched off here alone, the wire would be spelled however
// each producer chose; the only uniform alternative is every encoder in the
// tree writing unescaped, which no gate can hold for a json.Marshal whose bytes
// are embedded somewhere later.
//
// So a reader that shows an answer as TEXT decodes it first and writes it
// again for its own reader — the dashboard does, and a command's `-json`
// prints through internal/plainjson (cmd/crewlet/jsonout.go) — and never
// shows the bytes as they came. The live socket's frames
// (internal/api/stream.EncodeFrame) are written the same way, for the same
// reason, and a test beside each writer holds it.
package httpjson

import (
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"encoding/json"

	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/iam"
)

// Code is the machine-readable `error` value a failed request carries.
//
// A NAMED TYPE over a closed set, so a route cannot invent another spelling of
// "too large". Clients branch on these; the sentence a person reads is
// [Code.Message], and the reason an operator needs belongs in the log.
type Code string

// The codes every JSON surface answers with, snake_case as the dashboard and the
// websocket protocol read them.
//
// THE TABLE IS [codes], and these constants name its keys: [Code.Valid] is
// membership in it, so a code cannot join without the sentence a person is shown.
const (
	// CodeEncodeFailed is the one this package produces itself: the handler's
	// body would not marshal.
	CodeEncodeFailed Code = "encode_failed"

	// CodeBodyTooLarge is the single spelling of a 413.
	CodeBodyTooLarge Code = "body_too_large"

	// CodeUnreadableBody is a body that could not be read to the end: a client
	// that hung up mid-request, not one that sent too much.
	CodeUnreadableBody Code = "unreadable_body"

	// CodeInvalidBody is a body that was read but is not what the route accepts:
	// its shape, or a value the route or its domain refused, which the detail names.
	CodeInvalidBody Code = "invalid_body"

	// CodeInvalidQuery is a query parameter the route does not take or a value it
	// does not accept. Not invalid_body, because the body may be good and a client
	// told otherwise changes the one thing that was right.
	CodeInvalidQuery Code = "invalid_query"
	// CodeNonCanonicalPath is a request path with a `.`, `..` or empty segment.
	// Refused rather than redirected: a path that reads one way to a person and
	// matches another at the router is what an authority gate must not agree with
	// (internal/authz's CanonicalPath).
	CodeNonCanonicalPath Code = "non_canonical_path"

	// CodeInternalError is the deliberately opaque answer to a failure the caller
	// can do nothing about. The detail goes to the log.
	CodeInternalError Code = "internal_error"

	// CodeDraining is a request that would start work on a node that has begun to
	// drain. Nothing was done; it belongs on another node, or this one once restarted.
	CodeDraining Code = "draining"

	// CodeStarting is a request that reached a node still starting: its listener
	// answers, the route's surface is not up. Nothing was done; ask this node
	// again after the Retry-After, or a peer. Not `draining`, whose remedy is the
	// opposite: a starting node is about to serve, a draining one is going away.
	CodeStarting Code = "starting"

	// CodeEngineFailed is a request that reached a node whose engine can't run: what
	// stands in for it answers until another is started, which the Retry-After says.
	CodeEngineFailed Code = "engine_failed"

	// CodeEngineStopped is a request that reached a node that somebody stopped: what stands
	// in for its engine answers until somebody has it started.
	CodeEngineStopped Code = "engine_stopped"

	// CodeNoRoute is a path nothing on this node serves: an unregistered route, a
	// surface this build or configuration does not mount, an asset not in the
	// build. Answered by [Mux] for the mux's own 404.
	//
	// NOT `not_found`, which existing routes answer for a record they do not hold
	// and which `crewlet secrets get` reads as "secret absent": a node with no
	// /secrets surface would have been read as an empty store.
	CodeNoRoute Code = "no_route"

	// CodeMethodNotAllowed is a path this node serves under another method.
	// Answered by [Mux] for the mux's own 405, with an `Allow` header.
	CodeMethodNotAllowed Code = "method_not_allowed"

	// CodeInvalidToken is a credential that is missing, or present and not one
	// this engine accepts (a Tier A token, session or machine token). ONE code for
	// both, because telling them apart tells an unauthenticated caller which half
	// of the guess was right; one spelling for the request guard, the socket
	// handshake and a per-run token's endpoint (the OTLP receiver, the MCP bridge).
	CodeInvalidToken Code = "invalid_token"
)

// The query-answer set: the codes the `/ws/stream` socket answers a question
// with, and its REST twin.
//
// HERE rather than in the socket's package so the two surfaces cannot call one
// refusal two things. The socket names these values in its own constants and a
// walk holds the two together (internal/api/stream).
const (
	// CodeUnknownQuery is a question this build does not serve at all. Waiting
	// never changes it, which separates it from CodeUnavailable.
	CodeUnknownQuery Code = "unknown_query"

	// CodeUnauthorized is a request from a caller this node KNOWS, refused because
	// their credential lacks the permission needed (admin, the request's app, or
	// for a personal record the relation). DISTINCT from CodeInvalidToken, which
	// refuses a caller nobody could identify: there the remedy is a credential,
	// here authority, and a reader told the wrong one replaces a working
	// credential. A 403 over HTTP; where the authority table decided, the detail
	// names the rule's `reason` and the `grants` that would have admitted the caller.
	CodeUnauthorized Code = "unauthorized"

	// CodeQueryFailed is a question this node understood and could not answer. The
	// reason reaches the log, never the caller: it can carry a database path.
	CodeQueryFailed Code = "query_failed"

	// CodeNotFound is a question about a record this node does not hold. DISTINCT
	// FROM CodeQueryFailed: "no such item" is a dead link, "the query failed" a retry.
	CodeNotFound Code = "not_found"

	// CodeBadParams is a question this node REFUSED: a parameter missing,
	// malformed or outside the accepted set. The caller's fault, so it never
	// succeeds on resend, unlike CodeQueryFailed.
	CodeBadParams Code = "bad_params"

	// CodeUnavailable is a question this node cannot answer HERE: a projection
	// catching up, an unreachable coordination store, or a state-log refusal,
	// including ones no wait clears (a full log, an undecodable record). The
	// Retry-After says whether waiting helps ([Unavailable]); its absence says it
	// will not. Never to be flattened into an empty result: "this company has no
	// work" is an answer a person acts on.
	CodeUnavailable Code = "unavailable"

	// CodeModuleNotReady is a question for an installed module's program that has not begun
	// on this node: the program is still being compiled, which each node does once, or others
	// have what the node keeps for programs. The Retry-After is there, since waiting is all it
	// takes. DISTINCT FROM CodeUnavailable, for a form that asks again by itself and says so.
	CodeModuleNotReady Code = "module_not_ready"

	// CodeIdentityUnavailable is a request this node could not decide WHO made,
	// because the identity estate could not be read.
	//
	// DISTINCT FROM CodeInvalidToken, THE WHOLE POINT: that one refuses the CALLER
	// (checked, not accepted), so the response is a different credential. This
	// refuses the NODE: the credential may be perfect and nothing here could tell.
	// As a 401 it would send everybody to reset a working password for the length
	// of the outage: internal/coord's three-valued rule applied to authentication.
	CodeIdentityUnavailable Code = "identity_unavailable"
	// CodeSeatHoldersUnavailable is a /config write that removes a human seat (or
	// replaces an unsealed revision, which asks about every seat it does not keep)
	// while this node could not read the identity directory to learn who holds
	// them: nothing was written. Not [CodeIdentityUnavailable], whose sentence is
	// about the CALLER, who was resolved. 503, under the identity estate's hint.
	CodeSeatHoldersUnavailable Code = "seat_holders_unavailable"

	// CodeCSRFOrigin is a state-changing request a cross-site page could have
	// caused: an `Origin` this deployment is not reached at, or a
	// cookie-authenticated request with none; or a cookie-authenticated stream
	// that records its reader and names none.
	//
	// ITS OWN CODE, not a 403 sharing the authorization one: a missing grant is
	// asking for more than one holds, while this may be exactly what its holder
	// may do and did not ask for.
	CodeCSRFOrigin Code = "csrf_origin"
)

// The setup-pass set: refusals from a third-party app's provisioning pass
// (`POST /setup/integrations/{kind}/provision` and its `check` twin), declared
// here so a code nobody sees from here is not reinvented by the next route.
const (
	// CodePassInFlight is a second pass asked for while one runs (the fleet lease
	// refuses it: a fact about the company, not this node).
	CodePassInFlight Code = "pass_in_flight"

	// CodeNotProvisionable is an integration this build runs no provisioning pass for.
	CodeNotProvisionable Code = "not_provisionable"

	// CodeNoExternalURL is a gesture that must hand somebody this deployment's own
	// address (a webhook registration, an invitation link) on a node with none:
	// refused rather than registering nothing or minting a dead link.
	//
	// ITS MESSAGE NAMES NEITHER GESTURE, since both answer with it (each says what
	// it needed in `detail`); it names the Tier A setting, since the loader refuses
	// the company document's key.
	CodeNoExternalURL Code = "no_external_url"

	// CodeRequirementsOutstanding is a pass asked of a half-configured integration:
	// a pass writes at the app, so it is refused with the missing fields.
	CodeRequirementsOutstanding Code = "requirements_outstanding"

	// CodeRunNotFound is a pass run this node does not hold: runs are remembered by
	// the executing node, for the last few passes only.
	CodeRunNotFound Code = "run_not_found"

	// CodeVendorRefused is a sign-in at a third-party app that did not go ahead, there
	// or before it got there; `detail` says why and what to change.
	CodeVendorRefused Code = "vendor_refused"

	// CodeVendorUnreached is a pass the third-party app gave no answer to, so it
	// refused nothing.
	CodeVendorUnreached Code = "vendor_unreached"

	// CodePassFailed is a pass that ended on a fault which is no word of the
	// third-party app's: a module's program that failed, or this engine's own.
	CodePassFailed Code = "pass_failed"

	// CodeNotConnected is an integration route asked of one not connected or switched off.
	CodeNotConnected Code = "not_connected"

	// CodeServerUnreachable is a server the engine could not reach or that
	// presented no host key it can pin.
	CodeServerUnreachable Code = "server_unreachable"

	// The rest of `/setup`'s refusals. `bad_body` is [CodeInvalidBody] and
	// `no_public_url` is [CodeNoExternalURL].

	// CodeUnknownKind is an integration this build does not know.
	CodeUnknownKind Code = "unknown_kind"
	// CodeSeatRequired is a person's create or invitation that named no seat, or an
	// edit clearing it: a person holds a human seat as long as they exist (ADR-0032).
	CodeSeatRequired Code = "seat_required"
	// CodeNoSuchSeat is a seat the company does not hold.
	CodeNoSuchSeat Code = "no_such_seat"
	// CodeSeatNotGranted is an agent seat an MCP server is not given, named for a
	// gesture on its instance of it: nothing runs the server as that seat.
	CodeSeatNotGranted Code = "seat_not_granted"
	// CodeLiteralInConfig is a credential carried as a literal where a ${VAR}
	// pointer belongs, which the setup surface will not write over.
	CodeLiteralInConfig Code = "literal_in_config"
	// CodeInvalidInput is a value the integration or its vendor refused.
	CodeInvalidInput Code = "invalid_input"
	// CodeSurfaceBusy is a write refused because something else is writing at this
	// surface. The one TRANSIENT refusal on `/setup`: a 503 with a Retry-After.
	CodeSurfaceBusy Code = "surface_busy"

	// CodeNoSeatAccess is an integration with no per-agent access to set: one this
	// build manages no per-agent account on.
	CodeNoSeatAccess Code = "no_seat_access"
	// CodeAccessNotOffered is an agent's access the vendor does not offer on that
	// integration; the detail names the lane, the value and what is offered.
	CodeAccessNotOffered Code = "access_not_offered"
	// CodeSeatStillOn is an account removal asked while the agent is still on there.
	CodeSeatStillOn Code = "seat_still_on"
)

// The configuration set: `/config`'s refusals, and those `/setup` shares with it
// because a connection is written onto the same document.
const (
	// CodeNoActiveRevision is a request that needs an active company
	// configuration on a node that has none yet.
	CodeNoActiveRevision Code = "no_active_revision"

	// CodeRevisionAdvanced is a conditional write that lost: another write was
	// activated after its base. 412 where the request named the base in If-Match,
	// 409 where it named none (`configapi.RevisionStatus`).
	CodeRevisionAdvanced Code = "revision_advanced"

	// CodeAlreadyConfigured is a create-only write (If-None-Match: *) that
	// found a configuration where it expected none.
	CodeAlreadyConfigured Code = "already_configured"

	// CodeUnreadableRevision is a revision sealed under a key this
	// deployment no longer holds.
	CodeUnreadableRevision Code = "unreadable_revision"

	// CodeUnsealedRevision is a revision stored WITHOUT a seal, which a node
	// reads nowhere. Not [CodeUnreadableRevision]: that remedy is a key to put
	// back, this one depends on which revision it is, which the hint names.
	CodeUnsealedRevision Code = "unsealed_revision"

	// CodeUnreadableFleetRevision is the fleet's revision, met through its
	// pointer, sealed under a key this node's keyring was never given. Not
	// [CodeUnreadableRevision], which tells the reader to put back a key the
	// deployment lost: here the deployment holds it and this node does not.
	CodeUnreadableFleetRevision Code = "unreadable_fleet_revision"

	// CodeUnsealedFleetRevision is the fleet's revision arriving on its pointer
	// without a seal. Every node seals what it activates, so it came from outside
	// the fleet and no node reads it.
	CodeUnsealedFleetRevision Code = "unsealed_fleet_revision"

	// CodeUnknownSealRevision is a revision SEALED in a form this build does not
	// read, most likely by a newer build: this node's own copy or the fleet's.
	// ONE code for both, the remedy being one: run the build that sealed it. Not
	// [CodeUnsealedRevision], because a whole document replaces an unsealed
	// revision while a replacement here would discard a document somebody sealed;
	// not [CodeUnreadableRevision], whose message names a key to put back, when no
	// key opens a form this build does not parse.
	CodeUnknownSealRevision Code = "unknown_seal_revision"

	// CodeInvalidRevisionID is a revision route with no revision named.
	CodeInvalidRevisionID Code = "invalid_revision_id"

	// CodeAgainstNotFound is a diff whose BASE is not held here. Not
	// [CodeNotFound], which names the target: a client must know which id to correct.
	CodeAgainstNotFound Code = "against_not_found"

	// CodeUnsupportedPatchMediaType is a PATCH in a format `/config` does
	// not serve. The detail carries the Accept-Patch it does.
	CodeUnsupportedPatchMediaType Code = "unsupported_patch_media_type"

	// CodeNoSuchEntity is an entity route naming something the active
	// document does not hold.
	CodeNoSuchEntity Code = "no_such_entity"

	// CodeIdentityMismatch is an entity write whose body renames what its
	// path names.
	CodeIdentityMismatch Code = "identity_mismatch"

	// CodeEntityExists is a create-only entity write (If-None-Match: *)
	// naming an id the active document already holds.
	CodeEntityExists Code = "entity_exists"

	// CodeNotCreatable is a create-only entity write to a collection whose
	// members have a place the path cannot name — a seat, a unit.
	CodeNotCreatable Code = "not_creatable"

	// CodeNotRemovable is a removal of an entity every company keeps:
	// default-fleet.
	CodeNotRemovable Code = "not_removable"

	// CodeSeatHeld is a write that would take a human seat out of the company
	// while something holds it: a person or service account the identity directory
	// binds to it, or an open invitation. The refusal names each such seat and the
	// ONE thing holding it, whose kind decides the remedy.
	CodeSeatHeld Code = "seat_held"

	// CodeConflictingPreconditions is a write carrying both `If-None-Match` and
	// `If-Match`: at an entity's address they describe two resources, on /config
	// opposite things of one company.
	CodeConflictingPreconditions Code = "conflicting_preconditions"

	// CodeValidationError is a write whose resulting document is invalid.
	CodeValidationError Code = "validation_error"

	// CodeInvalidPatch is a patch that could not be applied to the document.
	CodeInvalidPatch Code = "invalid_patch"

	// CodeSummaryRequired is a configuration write carrying no audit
	// summary.
	CodeSummaryRequired Code = "summary_required"

	// CodeSummaryTooLong is a configuration write whose audit summary is past
	// what the activation pointer carries (coord's MaxSummaryBytes, measured
	// as the pointer encodes it). 400, and never cut: it is the writer's
	// words. The detail gives `summary_bytes` and `max_summary_bytes`.
	CodeSummaryTooLong Code = "summary_too_long"

	// CodeOriginTooLong is a configuration write whose origin (the writer's
	// name, credential and source) leaves the activation pointer past what it
	// carries (coord's MaxPointerBytes) beside a summary that fits. 400: the
	// same write through a credential with a shorter name lands. The detail
	// gives `pointer_bytes` and `max_pointer_bytes`.
	CodeOriginTooLong Code = "origin_too_long"

	// CodeConfigManaged is a change to a MANAGED company document
	// (`api.auth.company_writers`, ADR-0030) through a credential that is not one
	// of its writers. 403: no retry with them changes it. The detail names the
	// writers (`managed_by`) and what to do instead.
	CodeConfigManaged Code = "config_managed"
)

// The credential set: `/secrets`' refusals. There is no "no keyring" code:
// every node holds one, and the surface refuses to be built without it.
const (
	// CodeInvalidName is a name a credential cannot be stored under.
	CodeInvalidName Code = "invalid_name"

	// CodeFleetKeyShut is a rekey asked of a node whose file opens none of what
	// the fleet's key in use is sealed under. 409: another node can take it, and
	// this one once its file has the key that the detail names.
	CodeFleetKeyShut Code = "fleet_key_shut"

	// CodeReservedName is a name in the ENGINE's own namespace (a person's key, a
	// blind-index key), which no `/secrets` caller may address. The detail names
	// the gesture that does.
	CodeReservedName Code = "reserved_name"

	// CodeWriteOnly is a reveal of a value stored write-only, which no route
	// answers. 403, its `names` listed.
	CodeWriteOnly Code = "write_only"
)

// THE IDENTITY CODES, and why there are so few of them.
//
// A sign-in surface is where SAYING LESS IS THE FEATURE: every arm of a failed
// sign-in (no such login, wrong password, wrong second factor, suspended,
// removed) is one code, because a caller who could tell them apart has a roster
// and a way to test it. The specific ones below disclose nothing a stranger did
// not know, or leave a person stuck without the detail.
const (
	// CodeSignInRefused is EVERY failed sign-in, whatever went wrong, on a node
	// that can check every password ([CodeIdentityUnavailable] is every one's on
	// a node that can't).
	//
	// ONE CODE FOR ALL, paired with the cost defence in internal/iam/credential
	// (every arm spends one argon2id derivation, a miss against a dummy
	// verifier): equal work with a distinguishing code, or one code with unequal
	// work, each leaks. Neither half works alone.
	CodeSignInRefused Code = "sign_in_refused"

	// CodeThrottled is an attempt the throttle's curve says must wait longer than
	// it will hold a request open for: a 429 carrying the time left in
	// `Retry-After`, [Throttled] its one writer.
	//
	// THE ONE SPECIFIC REFUSAL ON A SIGN-IN SURFACE, safe because the curve a
	// stranger reaches is keyed on the SOURCE and what was TYPED, never on what it
	// resolved to: a name nobody holds is throttled as a real one, whereas a
	// resolved login would be an oracle. The one curve keyed on the resolved
	// person, a second factor's, is reached only past the password, so it tells
	// nothing the password did not; its sentence cannot say "from here", since it
	// counts every address.
	CodeThrottled Code = "throttled"

	// CodeSecondFactorRequired is a first factor that checked out where a second
	// is still needed.
	//
	// SPECIFIC BECAUSE THE PERSON IS ALREADY AUTHENTICATED by the first factor, so
	// it discloses nothing to a stranger, and without it a client cannot tell
	// "your password is wrong" from "now type your code".
	//
	// A SIGN-IN'S 401, AND ALSO THE ENROLMENT'S 403: a session that may only enrol
	// a second factor, whose person has since come to hold one, has proved only
	// the first factor and may not enrol over the second; the remedy is the same.
	CodeSecondFactorRequired Code = "second_factor_required"

	// CodeStepUpRequired is a session that is valid and has not proved
	// identity recently enough for what it just asked to do.
	CodeStepUpRequired Code = "step_up_required"

	// CodeTokenRefused is a request that presented a machine token on a
	// verb that needs a person present.
	//
	// ITS OWN CODE rather than `unauthorized`: that sentence says the credential
	// lacks a grant and to ask the deployment's owner, which is false here (no
	// grant on a token admits it); with a sentence of its own as `detail` the
	// envelope's two sentences contradicted each other.
	CodeTokenRefused Code = "token_refused"

	// CodeSecondFactorEnrolmentRequired is a session opened on a password alone
	// where the deployment requires a second factor its person does not hold: it
	// may enrol one (`POST /auth/totp`), read who it is, re-confirm its password
	// and sign out; every other route answers this, 403.
	//
	// ITS OWN CODE, not `step_up_required`: no fresher proof of the same kind
	// changes the answer, enrolling does, and a client reading it as a step-up
	// would ask for the password in a loop.
	CodeSecondFactorEnrolmentRequired Code = "second_factor_enrolment_required"

	// CodeSessionRevoked is a bearer this node KNOWS is over: signed out, revoked
	// or expired.
	//
	// DISTINCT FROM [CodeInvalidToken]: this one means discard the cookie and sign
	// in again, that one that the credential was never valid here. Folded
	// together a browser would discard a cookie on every malformed Authorization
	// header it sent.
	CodeSessionRevoked Code = "session_revoked"

	// CodeInviteSpent is an invitation that is redeemed, withdrawn or expired.
	// SPECIFIC because the link's holder must know to ask for another, and holding
	// the link is already evidence it was issued to them.
	CodeInviteSpent Code = "invite_spent"

	// CodeResetSpent is a password reset link that opens nothing: an id that is no
	// link, a wrong secret, one spent, revoked or expired, or a person the reset no
	// longer reaches. ONE CODE FOR ALL, for [CodeInviteSpent]'s reason (told apart
	// they would say which ids exist); the remedy is the same: ask for a new one.
	CodeResetSpent Code = "reset_spent"

	// CodeTooManyDevices is notifications turned on in one browser more than a
	// person is told in (pushdevice.MaxDevices). 409: removing one makes room.
	CodeTooManyDevices Code = "too_many_devices"

	// CodeSeatUnavailable is somebody whose session validated and whose SEAT the
	// org chart no longer holds.
	//
	// A 403 AND NEVER A 401, so not [CodeSessionRevoked]: the bearer is live and
	// signing in again changes nothing, so a browser told to discard its cookie
	// would loop through sign-in for ever. The detail NAMES the seat, which the
	// person locked out and whoever removed it both need.
	//
	// The wire value is internal/iam/session's `CodeNoSeat`, held equal by a test
	// in internal/api/auth, since this package imports no engine machinery beyond
	// the vocabularies its sentences name.
	CodeSeatUnavailable Code = "seat_unavailable"

	// CodeReaderChanged is a request that names the principal it was made FOR (a
	// dashboard tab's reader, in [ReaderHeader]) while its credential resolves to
	// somebody else: the browser's session changed hands under the tab.
	//
	// A 409 AND NEVER A 401 OR A 403: nothing is wrong with the credential or what
	// it may do, and the remedy is the CLIENT's (hand the tab to whoever the
	// session is now). Answered before any handler runs, so nothing was done, and a
	// retry under the same operation key names no operation of the new principal's.
	CodeReaderChanged Code = "reader_changed"

	// CodeForbidden is a write the DOMAIN forbade this caller on a rule of its
	// own, beside the authority table's (an agent re-ordering a colleague's queue,
	// editing somebody's remark, writing into a reserved container). It is the tool
	// refusal class of the same name (internal/mcp's RefusalForbidden); its detail
	// is the domain's sentence, which names who may.
	//
	// NOT [CodeUnauthorized], the AUTHORITY TABLE's refusal, remedied by a grant or
	// a relation; this one by asking whoever its sentence names.
	CodeForbidden Code = "forbidden"

	// CodeStale is a write that lost to somebody else's: a version that moved
	// since it was read, a title somebody took, a race lost too many times. The one
	// refusal whose remedy is "read it again".
	CodeStale Code = "stale"

	// THE TOOL REFUSAL CLASSES, beside [CodeNotFound], [CodeForbidden] and
	// [CodeUnavailable], also classes and declared above. internal/mcp's Refusal is
	// what a first-party tool states about a call that did not do what it was
	// asked, and internal/api/operator's ONE refusal mapping answers each with the
	// class's own spelling as the code, on the act route, the operator's MCP surface
	// and the human write surface alike, so a screen branches on the class rather
	// than on a sentence written for a model.

	// CodeInvalid is an argument the tool refused, which a refusal worded for a
	// person names in its detail: the only class whose fix is to send something
	// different.
	CodeInvalid Code = "invalid"
	// CodeStaleVersion is an object that changed after the caller read it, the
	// version stated as a tool argument or body field. 409. As an If-Match header
	// it is [CodeVersionMoved].
	CodeStaleVersion Code = "stale_version"
	// CodeConflict is a write that lost its race against other writers or another
	// gesture holding the object (clears on its own), or the object refusing it by
	// its state (archived, trashed, contents at cap) until somebody changes it,
	// which a person-worded refusal names in its detail. Either way the request
	// was not wrong and reading the object again is the move.
	CodeConflict Code = "conflict"
	// CodeExists is a create of something that already exists.
	CodeExists Code = "exists"
	// CodeAlreadyAnswered is an answer to a question that has one.
	CodeAlreadyAnswered Code = "already_answered"
	// CodeReassignmentBudget is an item handed on as often as it may be —
	// the class that must not invite another attempt.
	CodeReassignmentBudget Code = "reassignment_budget"
	// CodeInboxFull is a person's inbox list at its ceiling.
	CodeInboxFull Code = "inbox_full"
	// CodeNotesFull is a note to a running turn that already holds as many
	// notes as may wait unread; it clears once the turn reads them.
	CodeNotesFull Code = "notes_full"
	// CodeNotesSpent is a message from a person to a running turn or a meet that
	// has taken as many as one takes: the class that must not invite another
	// attempt.
	CodeNotesSpent Code = "notes_spent"
	// CodeNotRunning is a run, turn or meet that is not running, or not
	// waiting for what the call supplies.
	CodeNotRunning Code = "not_running"
	// CodeNoBrowser is a run with no browser to show: none, withheld by its
	// launch, or below the live view's floor; 409, its detail saying which.
	CodeNoBrowser Code = "no_browser"
	// CodeBrowserHeld is a take of a seat's browser another tenure holds,
	// 409, its detail naming the holder's seat, since when, and whether it is
	// the caller under another credential or take.
	CodeBrowserHeld Code = "browser_held"
	// CodeControlNotHeld is a gesture under a hold of a seat's browser the
	// caller no longer has (a renewal, a hand-back, a batch of input, or a
	// take asked again once the hold marked answered for it ended), 409, its
	// detail naming how the tenure ended.
	CodeControlNotHeld Code = "control_not_held"
	// CodeControlUnavailable is a take of a ready browser that cannot hold
	// its agent off, 409: its detail's `why` is `holder` for a holder that
	// serves no control, `box` for a box that plays no hold; or a person's
	// input to a box that plays none, `why` `box` with `play` `batch`.
	CodeControlUnavailable Code = "control_unavailable"
	// CodeControlArming is a person's input to a browser whose box has not
	// yet held its agent off, 409: it is played once the box holds.
	CodeControlArming Code = "control_arming"
	// CodeOutOfOrder is a person's input whose number the box gave up, 409,
	// none of it played: it came past a batch the box never got, or after
	// its number was given up. Its detail's `expected` is the next number
	// the box takes, past every one it gave up, the next to send.
	CodeOutOfOrder Code = "out_of_order"
	// CodeBudgetExhausted is a call that would spend tokens refused because
	// a window of the company's budget has no room left; nothing was spent.
	CodeBudgetExhausted Code = "budget_exhausted"
	// CodeCompanyHeld is new work refused because whatever runs the company
	// holds it (ADR-0205); 409, its detail naming the hold's reason. Lifting
	// the hold, never a retry, clears it.
	CodeCompanyHeld Code = "company_held"
	// CodeNotReady is a change that does not yet meet its target's merge gate:
	// nothing merged or queued; its readiness names each unmet precondition and who
	// it waits on, and its owner hears ready_to_merge once met. 409: its people,
	// not a retry, clear it.
	//
	// NO DETAIL NAMES THE PRECONDITIONS: the tool's sentence does, for a model, and
	// nobody has worded it for a person, so a person's surface answers this code's
	// own sentence alone (ADR-0060), sending them to the change.
	CodeNotReady Code = "not_ready"
	// CodeStoreFull is content the object store had no room for: nothing was
	// stored, and an operator must make room first. 507, never a 503: waiting
	// alone does not clear it, so no Retry-After.
	CodeStoreFull Code = "store_full"

	// THE ACT ROUTE'S OWN (`POST /operator/act/{tool}`, the dashboard's write
	// transport), about the request rather than the tool.

	// CodeUnknownTool is a tool this company's operator catalogue does not serve. 404.
	CodeUnknownTool Code = "unknown_tool"
	// CodeReadOnlyTool is a proven-read tool sent to a transport that only writes. 400.
	CodeReadOnlyTool Code = "read_only_tool"
	// CodeUnsupportedMediaType is a body not declared the type its route
	// takes: an act's not `application/json`, which keeps a cross-site form
	// (no preflight) from reaching a write, and a browser frame's not
	// `image/jpeg`. 415.
	CodeUnsupportedMediaType Code = "unsupported_media_type"

	// THE DEPLOYMENT'S OWN CONTROLS: a backup and the retention gestures. The
	// wire values are those `crewlet backup` and `crewlet retention` already
	// branch on.

	// CodeNoDestination is a backup asked for with no directory to write: an
	// empty one, or none of a node that runs no schedule to put it beside.
	CodeNoDestination Code = "no_destination"
	// CodeBackupFailed is a backup that did not finish: 400 when the caller's
	// destination is the problem (the detail names it), else 500 with the reason in
	// the log alone.
	CodeBackupFailed Code = "backup_failed"
	// CodeBackupNoRoom is a backup a disk had no room for: refused before it
	// began, or stopped part-way with what it wrote removed. 507, naming how
	// much was free and, where it is known, how much the backup needs.
	CodeBackupNoRoom Code = "backup_no_room"
	// CodeObjectsUnreachable is a backup whose copy named objects the object store
	// did not answer for. 503 with a Retry-After: it clears when the store answers.
	// The objects are the log's, never the body's.
	CodeObjectsUnreachable Code = "objects_unreachable"
	// CodeObjectsMoved is a backup that ran on as the company's files began to move
	// to another object store. 503 with a Retry-After: the next one copies each file
	// by itself.
	CodeObjectsMoved Code = "objects_moved"
	// CodeBackupRunning is a backup asked for while another runs here. 409.
	CodeBackupRunning Code = "backup_running"
	// CodeLimitReached is a write refused at a limit whatever runs the engine
	// set (the operate surface's limits); `limit` names which. 409.
	CodeLimitReached Code = "limit_reached"
	// CodeFeatureWithheld is a use of a feature whatever runs the engine
	// withholds from the company (ADR-0209); 409, its detail naming the
	// `feature` and, where one is set, the `plan_page` to ask for it on.
	CodeFeatureWithheld Code = "feature_withheld"
	// CodeBackupLimit is an operate backup refused because its directory holds
	// as many as Tier A's operate.backup_limit allows. 409.
	CodeBackupLimit Code = "backup_limit"
	// CodeRecordUnreadable is a backup refused because a log it replays holds a
	// record a newer build wrote. 409: a node running that build takes the backup.
	CodeRecordUnreadable Code = "record_unreadable"
	// CodeRecordUnverified is a backup refused because a log it replays holds a
	// record signed under a key this node does not hold, which may name a file the
	// backup would not carry. 409: a node holding the key takes the backup.
	CodeRecordUnverified Code = "record_unverified"
	// CodeLogRecreated is a backup refused because this node's copy is keyed to an
	// earlier instance of a log since recreated. 409.
	CodeLogRecreated Code = "log_recreated"
	// CodeLogGap is a backup refused because a log a restore would replay no longer
	// holds every record the store copy needs. 503 with a Retry-After: the next take
	// stands past them.
	CodeLogGap Code = "log_gap"
	// CodeLogGapUnknown is a backup refused because nobody can tell whether the usage
	// log lost a record the store copy needs or only holds newer ones: the trim's row on
	// it is missing or damaged. 503 with a Retry-After, as [CodeLogGap].
	CodeLogGapUnknown Code = "log_gap_unknown"
	// CodePositionRequired is a backup acknowledgement naming no stream or
	// sequence: it moves the floor the trim deletes against, so no default.
	CodePositionRequired Code = "position_required"
	// CodeTakenAtRequired is a backup acknowledgement without the RFC 3339 instant
	// its copy was taken: the backup-age alarm and the trim age the copy by it.
	CodeTakenAtRequired Code = "taken_at_required"
	// CodeTakenAtInFuture is an acknowledgement whose copy was taken later than the
	// node's clock; recorded, it would read as younger than any copy could be.
	CodeTakenAtInFuture Code = "taken_at_in_future"
	// CodeUnknownStream is a retention or capacity gesture naming a stream this node
	// lacks. 404 rather than 503: nothing about it is transient.
	CodeUnknownStream Code = "unknown_stream"
	// CodeAckFailed is a backup acknowledgement that was not recorded.
	CodeAckFailed Code = "ack_failed"
	// CodeConfirmRequired is a destructive gesture whose confirmation did not
	// repeat what it acts on.
	CodeConfirmRequired Code = "confirm_required"
	// CodeOpIDInvalid is a write sent under an operation id this engine would not
	// have minted ([statelog.CheckCallerOpID]): no mint instant, bytes the broker
	// would carry as a different id, or (where a route derives what it creates from
	// the id) more than the bare uuid7. 400, nothing judged or written: an id with
	// no instant reads as older than every loss the ledger has had, so the write
	// was answered `unknown` unpublished on every retry.
	//
	// ONE CODE WHEREVER THE ID ARRIVED (the node gate's `?op_id=`, every surface's
	// `Idempotency-Key`); a header refusal also carries `field`.
	CodeOpIDInvalid Code = "op_id_invalid"
	// CodeInvalidGate is an eviction or readmission naming a node id no node could
	// run under. 400, nothing judged or written.
	CodeInvalidGate Code = "invalid_gate"
	// CodeEvictionRefused is an eviction of a node that still runs or comes back.
	// 409, nothing written; `detail`, `hint` and `actions` say what to do.
	CodeEvictionRefused Code = "eviction_refused"
	// CodeEvictionUnjudged is an eviction this node could not judge because it could
	// not read which nodes are live or away. 503 (this node's condition) carrying
	// `actions`, one of which forces it.
	CodeEvictionUnjudged Code = "eviction_unjudged"
	// CodeReadmissionUnjudged is a readmission this node could not judge because a
	// read it is decided on failed. 503: this node's condition; the body names the
	// log being read.
	CodeReadmissionUnjudged Code = "readmission_unjudged"
	// CodeReadmissionRefused is a readmission of a node below a trim floor it would
	// be counted against. 409, carrying the numbers.
	CodeReadmissionRefused Code = "readmission_refused"
	// CodeGateFailed is an eviction or readmission that was not recorded.
	CodeGateFailed Code = "gate_failed"
	// CodeStreamRequired is a capacity or reanchor question naming no stream.
	CodeStreamRequired Code = "stream_required"
	// CodeStreamUnreadable is a reanchor question about a log whose broker did not
	// answer the live read. 503 with a Retry-After: the name was right. Apart from
	// [CodeUnknownStream] so an operator does not hunt a typo.
	CodeStreamUnreadable Code = "stream_unreadable"
	// CodeReanchorRefused is a reanchor the stream refused, or one that stopped
	// where the detail says what is known and what to do.
	CodeReanchorRefused Code = "reanchor_refused"
	// CodeReanchorFailed is a reanchor that stopped on a fault nothing in the
	// transition told: 500, the detail saying how to learn where it stands.
	CodeReanchorFailed Code = "reanchor_failed"

	// THE FLEET BROKER'S MEMBERSHIP: removing a voter the metadata group still
	// counts. Each refusal sends an operator somewhere of its own and carries
	// `detail` and `hint`; the dashboard's Nodes screen branches on them.

	// CodeVoterInvalid is a removal naming a voter by a spelling no peer id has. 400.
	CodeVoterInvalid Code = "voter_invalid"
	// CodeMemberLive is a removal of a member whose node holds a live presence lease
	// as a member, or does not say what its broker is. 409: a running member taken out
	// stores and answers nothing until its next start, so stop it first or force this.
	CodeMemberLive Code = "member_live"
	// CodeVoterNeeded is a removal of a running member without which those left could
	// decide nothing. 409, forced or not: start or remove those that are down first.
	CodeVoterNeeded Code = "voter_needed"
	// CodeRemovalOutcomeUnknown is a removal whose carrying member may have
	// proposed it and gave no answer that settles it: silent, unbelievable, or
	// its own view of the group lost. 504: it may have been committed, so read
	// the group first.
	CodeRemovalOutcomeUnknown Code = "outcome_unknown"
	// CodeExternalBroker is a removal asked of a node dialling an external cluster,
	// whose membership is its own operator's. 409.
	CodeExternalBroker Code = "external_broker"
	// CodeLinkNotTaken is a node that came to this one's broker over its API
	// (internal/fleetlink), which dials an external cluster itself. 409.
	CodeLinkNotTaken Code = "link_not_taken"
	// CodeLinkOtherKeys is a request for such a link that shows no pass made from one of this node's keys. 401.
	CodeLinkOtherKeys Code = "link_other_keys"
	// CodeLinkNoWebSocket is one that arrives as a plain request, past something that passes no WebSocket on. 426.
	CodeLinkNoWebSocket Code = "link_no_websocket"
	// CodeNotAMember is a removal of a voter the group does not count. 404.
	CodeNotAMember Code = "not_a_member"
	// CodeMembershipChanging is a removal asked while another group change is in
	// flight. 409.
	CodeMembershipChanging Code = "membership_changing"
	// CodeNoLeader is a removal asked of a group with no leader. 503, Retry-After
	// of one election.
	CodeNoLeader Code = "no_leader"
	// CodeNoBrokerMember is a removal no live member could carry (it goes through a
	// member's system account). 503, Retry-After of one election.
	CodeNoBrokerMember Code = "no_member"
	// CodeBrokerRemoveFailed is a removal that failed otherwise. 500: read the group
	// before asking again, since it may have been committed although the answer was
	// lost.
	CodeBrokerRemoveFailed Code = "broker_remove_failed"

	// A SERVER THAT JOINS WITH A CODE (/fleet/joins, and /fleet/join, which the server asks itself). Each refusal carries `detail` and
	// `hint`.

	// CodeJoinUnknown is a code that nobody made, or whose join is over. 404.
	CodeJoinUnknown Code = "join_unknown"
	// CodeJoinCodeUsed is a code that another machine asked with. 409.
	CodeJoinCodeUsed Code = "join_code_used"
	// CodeJoinNotWaiting is an approval where no machine waits for one. 409.
	CodeJoinNotWaiting Code = "join_not_waiting"
	// CodeInvalidNodeID is an approval under an id that no node can have. 400.
	CodeInvalidNodeID Code = "invalid_node_id"
	// CodeJoinNodeTaken is one under an id that another node has, had or is about to have. 409.
	CodeJoinNodeTaken Code = "join_node_taken"
	// CodeJoinKeysInVault is a code asked for where the company's keys are in Vault. 409.
	CodeJoinKeysInVault Code = "join_keys_in_vault"
	// CodeJoinNoSettings is one asked for where no settings can be written that another server starts with. 409.
	CodeJoinNoSettings Code = "join_no_settings"
	// CodeJoinTooMany is one more than may be under way at once. 409.
	CodeJoinTooMany Code = "join_too_many"
	// CodeJoinFailed is a request about a join that failed otherwise. 500.
	CodeJoinFailed Code = "join_failed"

	// THE COMPANY'S DATA KEPT ON THREE SERVERS IN PLACE OF ONE (POST and DELETE /fleet/growth). Each refusal carries `detail` and `hint`.

	// CodeFleetGrowthRefused is a growth that something speaks against. 409, each in `whys`.
	CodeFleetGrowthRefused Code = "fleet_growth_refused"
	// CodeFleetGrowthUnderWay is a growth onto other servers than the one that is under way. 409.
	CodeFleetGrowthUnderWay Code = "fleet_growth_under_way"
	// CodeFleetGrowthUnknown is a growth to call off where none is under way. 404.
	CodeFleetGrowthUnknown Code = "fleet_growth_unknown"

	// A NODE TOLD TO RESTART, TO DRAIN, TO STOP OR TO START (/fleet/restart, /fleet/drain,
	// /fleet/stop, /fleet/start). Each refusal carries `detail` and `hint`; the four
	// `crewlet fleet` commands read them.

	// CodeNodeOrderInvalid is an order naming no node id, or a mode no node runs in. 400.
	CodeNodeOrderInvalid Code = "node_order_invalid"
	// CodeNodeUnknown is the removal of a node that the fleet never had. 404.
	CodeNodeUnknown Code = "node_unknown"
	// CodeNodeNotRemoved is a node to have back that nobody removed. 404.
	CodeNodeNotRemoved Code = "node_not_removed"
	// CodeNodeRemoved is a start or a restart of a node that somebody removed. 409: have it back first.
	CodeNodeRemoved Code = "node_removed"
	// CodeNodeNotRunning is an order for a node no process answers for. 404.
	CodeNodeNotRunning Code = "node_not_running"
	// CodeNodeStarting is an order for a node that hasn't started yet. 409.
	CodeNodeStarting Code = "node_starting"
	// CodeNodeRestarting is a drain or a start of a node that is restarting. 409.
	CodeNodeRestarting Code = "node_restarting"
	// CodeNodeRunning is a start of a node whose engine runs. 409: nothing was done.
	CodeNodeRunning Code = "node_running"
	// CodeNodeDrained is a start of a node that was told to drain. 409: its engine runs, and
	// only a restart has it take work again.
	CodeNodeDrained Code = "node_drained"
	// CodeNodeStopping is an order for a node that is on its way down, by what runs it or
	// since somebody stopped it. 409.
	CodeNodeStopping Code = "node_stopping"
	// CodeNodeStopped is a drain of a node that was stopped. 409: it takes no work as it is.
	CodeNodeStopped Code = "node_stopped"
	// CodeNodeKeptRunning is a stop of a node that what runs it would start again at once
	// (`crewlet engine` under systemd or Kubernetes). 409: only that can leave it down.
	CodeNodeKeptRunning Code = "node_kept_running"
	// CodeNodeRestarted is an order for a node that restarted while it was asked, so
	// that the process it was for is gone. 409: nothing was done, and asking again is
	// the caller's to decide.
	CodeNodeRestarted Code = "node_restarted"
	// CodeNodesAway is an order refused because another node takes no work now, one
	// going at a time. 409: do what the hint says ends that, or force the node to go.
	CodeNodesAway Code = "nodes_away"
	// CodeNodeNeeded is a restart, a stop or a removal refused because the fleet's broker would lose
	// its majority with the node, or messages that another copy lacks, and a stop or a removal
	// because no other node has a role the company needs. 409: put right what the detail names, or
	// force the node to go where the body's `actions` offer that.
	CodeNodeNeeded Code = "node_needed"
	// CodeNodeLastCopies is a restart, or a change of a node's settings, refused because its broker no longer
	// writes some of its copies and those may be the last whole ones: a start can cut them down to what the
	// others hold. 409: do what the hint says, which names force behind the copying of the node's store.
	CodeNodeLastCopies Code = "node_last_copies"
	// CodeNodeWouldNotStart is a restart refused because the node wouldn't come back: the
	// release its next start is from says what it would fail at. 409: put that right, or
	// force it.
	CodeNodeWouldNotStart Code = "node_would_not_start"
	// CodeNodeUndecided is an order nobody could judge: who else is away, what the broker
	// needs, or whether the node would start again couldn't be told. 503, Retry-After of
	// one election.
	CodeNodeUndecided Code = "node_undecided"
	// CodeNodeNotAsked is an order that never reached its node, or that it didn't take.
	// 503, Retry-After of one election.
	CodeNodeNotAsked Code = "node_not_asked"
	// CodeNodeUnanswered is an order the node gave no answer to. 504: it may be doing
	// it, so read GET /fleet first.
	CodeNodeUnanswered Code = "node_unanswered"
	// CodeNodeOrderFailed is an order that failed otherwise. 500.
	CodeNodeOrderFailed Code = "node_order_failed"

	// A NODE'S OWN SETTINGS FILE: reading it (GET /fleet/settings/{node}) is refused as an order is, and
	// the answer's `refusal` says why nothing in the file is changed, with `detail` and `hint`. A change
	// of it (PATCH) is refused for that, 409 or for an undecided one 503, as a restart is, or for what it asks.

	// CodeNodeSettingsFailed is a node's settings that couldn't be read or changed otherwise. 500.
	CodeNodeSettingsFailed Code = "node_settings_failed"
	// CodeNodeSettingsManaged is a file that another tool writes (`node.managed_by`).
	CodeNodeSettingsManaged Code = "node_settings_managed"
	// CodeNodeSettingsUnreadable is a file that can't be read as it is now.
	CodeNodeSettingsUnreadable Code = "node_settings_unreadable"
	// CodeNodeSettingsUnwritable is a file the node's process can't put another in the place of.
	CodeNodeSettingsUnwritable Code = "node_settings_unwritable"
	// CodeNodeSettingsShared is a file that other nodes of the machine read too.
	CodeNodeSettingsShared Code = "node_settings_shared"
	// CodeNodeSettingsChanging is a file whose last change isn't settled.
	CodeNodeSettingsChanging Code = "node_settings_changing"
	// CodeNodeSettingsEdited is a file that was edited since the node started, and so was never tried.
	CodeNodeSettingsEdited Code = "node_settings_edited"
	// CodeNodeSettingsUndecided is a file of which it couldn't be told whether it can be changed.
	CodeNodeSettingsUndecided Code = "node_settings_undecided"
	// CodeNodeSettingsByHand is a change that only a person can make in the file, the way that is written.
	CodeNodeSettingsByHand Code = "node_settings_by_hand"
	// CodeNodeSettingsProcedure is a change of a setting that takes more than a new value and a restart. 409.
	CodeNodeSettingsProcedure Code = "node_settings_procedure"
	// CodeNodeSettingsNothingToKeep is a node that waits for nobody to have it keep a change. 409.
	CodeNodeSettingsNothingToKeep Code = "node_settings_nothing_to_keep"
	// CodeNodeSettingsFleet is a change for one node of what the whole fleet has one value of. 409.
	CodeNodeSettingsFleet Code = "node_settings_fleet"

	// WHAT THE WHOLE FLEET HAS ONE VALUE OF (PATCH /fleet/settings), refused with `detail` and `hint`.

	// CodeFleetSettingsNode is a change for the whole fleet of what each node has one of its own of. 409.
	CodeFleetSettingsNode Code = "fleet_settings_node"
	// CodeFleetSettingsNeeded is a change that takes what a node that runs goes by: `nodes` says which. 409.
	CodeFleetSettingsNeeded Code = "fleet_settings_needed"
	// CodeFleetSettingsFailed is a change that failed otherwise. 500.
	CodeFleetSettingsFailed Code = "fleet_settings_failed"

	// CodeObjectStoreNotLeft is an object store to give up that the company's files aren't on their way out of. 409.
	CodeObjectStoreNotLeft Code = "object_store_not_left"

	// CodeNodeUnread is a node that couldn't read what it was asked of itself, as its log. 503.
	CodeNodeUnread Code = "node_unread"

	// THE WAKE FEEDS' DEAD LETTERS: an operator's discard of one entry under
	// /feeds/dead-letters. Refusals carry `detail` and `hint` (`crewlet feeds
	// discard` reads them); an unlistable feed is `unavailable`, never read as empty.

	// CodeDeadLetterInvalid is a discard naming its entry by something that is no
	// dead letter's id (the broker's sequence, a whole number above zero). 400.
	CodeDeadLetterInvalid Code = "dead_letter_invalid"
	// CodeNoDeadLetter is a discard of an id no wake feed's dead letters hold: never
	// one, taken first by a replay, expiry or another discard, or a subscription's
	// poison under another `dlq.` subject. 404.
	CodeNoDeadLetter Code = "no_dead_letter"
	// CodeDeadLetterDiscardFailed is a discard whose drop failed for a reason
	// waiting does not clear. 500: list the dead letters before asking again, since
	// the drop may have landed although the answer was lost.
	CodeDeadLetterDiscardFailed Code = "dead_letter_discard_failed"

	// A PROJECT'S FILE BYTES: download, upload and removal under
	// /worklet/files/{project}/{path}. The listing is a question.

	// CodeNoProject is a file route naming a project there is none of. 404.
	CodeNoProject Code = "no_project"
	// CodeNoFile is a file route naming a path the project keeps no file at. 404.
	CodeNoFile Code = "no_file"
	// CodeBadPath is a file path a project keeps no file under (empty or dot
	// segment, too long). 400.
	CodeBadPath Code = "bad_path"
	// CodeBadIfMatch is an If-Match header that is not a version as its ETag carries
	// it (a project file's, or an artifact's head `"<n>"`), or as a work item or a page
	// says it. 400; 428 where the write requires one and none was sent (an artifact's
	// publish, the company's charter).
	CodeBadIfMatch Code = "bad_if_match"
	// CodeVersionMoved is a write whose If-Match names a version the thing has moved
	// past: a project file, a work item or page whose tool version the header
	// stated, an artifact past the publish's base, or the company's charter changed
	// since an editor read it. 412. An artifact's carries the live head and its
	// entry's text to merge onto, the charter's the charter as it stands (`current`).
	CodeVersionMoved Code = "version_moved"
	// CodeUploadExpired is an upload whose bytes cannot be recorded any more: stored
	// and older than a write may name its object after (409), or an artifact upload
	// whose window closed unfinished (410). Sending the bytes again lands.
	CodeUploadExpired Code = "upload_expired"
	// CodeContentCorrupt is a file whose object the store answered with content that
	// is not what the file records. 500: a retry reads the same bytes, so no 503.
	CodeContentCorrupt Code = "content_corrupt"
	// CodeContentUnavailable is a file whose content the object store did not
	// answer for. 503 with a Retry-After.
	CodeContentUnavailable Code = "content_unavailable"

	// THE WEBHOOK EDGE. A delivery's sender is a vendor reading only the status and
	// Retry-After, so what these buy is the OPERATOR: vendor delivery logs, a proxy's
	// access log and the engine's own show the body. A node with no active revision
	// is [CodeNoActiveRevision], a verified delivery the broker would not take
	// [CodeUnavailable], as elsewhere.

	// CodeInvalidSignature is a delivery whose credential did not verify (an HMAC
	// signature, a shared token), or one to a per-seat route naming a seat with
	// no app here: the same answer, since a code of its own would be a roster of
	// which handles have one. 401. The log says which check failed; the body
	// never does, as somebody probing would read it.
	CodeInvalidSignature Code = "invalid_signature"
	// CodeNoWebhookSecret is a route with no secret to verify against. 503 with a
	// Retry-After sized to a person editing the configuration, so the sender holds
	// the delivery.
	CodeNoWebhookSecret Code = "no_webhook_secret"
	// CodeUnusableWebhookSecret is a route whose configured secret cannot do its
	// check: a shared token too short to be a signing-less provider's whole
	// authentication, or a signing key in a form its vendor never signs with. The
	// same 503 as an absent secret, under its own code because an operator told no
	// secret is set hunts for one they can see.
	CodeUnusableWebhookSecret Code = "unusable_webhook_secret"
)

// THE ARTIFACTS SURFACE'S OWN (`/artifacts`): the refusals of an upload, a publish
// and the pipeline between them. A publish on a moved head is [CodeVersionMoved],
// an upload past its window [CodeUploadExpired], a role below the verb
// `unauthorized` naming the role, a value the domain refuses `invalid`.
const (
	// CodeArtifactTrashed is a write to, or an open of, an artifact in the trash.
	// 409: its owner restores it first.
	CodeArtifactTrashed Code = "artifact_trashed"
	// CodeArtifactPurging is a restore of an artifact whose purge has begun: its
	// data may already be gone. 409: the purge finishes on its retry, an
	// administrator's purge or the trash reaper's next pass.
	CodeArtifactPurging Code = "artifact_purging"
	// CodeQuotaExceeded is a write past a limit on what is kept: the company's
	// storage (artifact bytes, or a datastore's footprint), or a cap on what one
	// datastore holds (collections, documents, a collection's rows, one
	// participant's rows). 409, the code of the tools' `quota_exceeded` class: no
	// request size changes it. ITS SENTENCE STANDS ALONE, as what is beside it
	// differs by route: artifacts answer the limit, usage and Tier A key to raise;
	// a datastore the applier's reason as detail; the act route the tool's words,
	// else none (ADR-0060).
	CodeQuotaExceeded Code = "quota_exceeded"
	// CodeCarriedObjectGone is a publish carrying files the artifact no longer
	// holds the bytes of. 409, the detail naming the paths to upload again.
	CodeCarriedObjectGone Code = "carried_object_gone"
	// CodeUploadMismatch is a file whose stored bytes are not those its upload
	// declared. 422: upload that path again in a new upload.
	CodeUploadMismatch Code = "upload_mismatch"
	// CodeUploadMissing is a publish naming files whose bytes have not arrived.
	// 409: transfer them, then publish again.
	CodeUploadMissing Code = "upload_missing"
	// CodeUploadsOutstanding is an upload the reservation budget refuses. 429, the
	// detail naming whose budget, the figure and when the earliest hold lapses.
	CodeUploadsOutstanding Code = "uploads_outstanding"
	// CodeUploadNotFound is an upload this caller never began, or whose record is
	// gone; another caller's answers exactly this. 404.
	CodeUploadNotFound Code = "upload_not_found"
	// CodeUploadConsumed is an upload a publish has used or is using, or a file
	// already transferred. 409; [KeyReason] [ReasonKeyReused] where another
	// publish under the same Idempotency-Key used it.
	CodeUploadConsumed Code = "upload_consumed"
	// CodeStillRunning is a publish whose record an earlier attempt of it, or a
	// publish claiming its upload, holds while it runs: not yet answered, never
	// refused. 409 with a Retry-After ([StillRunning]): the same request again,
	// unchanged, once that one has answered.
	CodeStillRunning Code = "still_running"
	// CodeMediaTypeRefused is a file whose type an artifact may not publish. 415,
	// the detail naming the path.
	CodeMediaTypeRefused Code = "media_type_refused"
	// CodeCapabilityUnknown is a publish declaring a capability this build does not
	// serve. 422.
	CodeCapabilityUnknown Code = "capability_unknown"
	// CodeContractUnknown is a publish pinning a runtime contract this build does
	// not serve. 422.
	CodeContractUnknown Code = "contract_unknown"
	// CodeCredentialRefused is agent-published content carrying a credential's
	// shape. 422: never redacted, which would ship a broken page.
	CodeCredentialRefused Code = "credential_refused"
	// CodeContentRefused is a file whose bytes are not what its type promises
	// (non-UTF-8 text, binary not beginning as its type's does). 422.
	CodeContentRefused Code = "content_refused"
	// CodeEditRefused is an edit that could not be applied exactly once. 422, the
	// detail naming the edit and how often its text matched.
	CodeEditRefused Code = "edit_refused"
	// CodePolicyRefused is a page the publish policy refuses (a script or
	// stylesheet from a disallowed host, an unpinned version, a form posting off
	// the page). 422, the detail listing every finding.
	CodePolicyRefused Code = "policy_refused"
	// CodeSourceTaken is a create naming a source address another artifact of the
	// same owner holds. 409.
	CodeSourceTaken Code = "source_taken"
	// CodeLabelTaken is a label another version of the artifact holds; another
	// label avoids it. 409.
	CodeLabelTaken Code = "label_taken"
	// CodeLabelsFull is a label for a version of an artifact whose every kept label
	// is in use: its state, which removing a label changes and no other label does.
	// 409.
	CodeLabelsFull Code = "labels_full"
	// CodeBrandContrast is an adoption of a brand whose body text does not contrast
	// enough with its light ground to be read. 422, the detail's `contrast` naming
	// the pair, its two colours, the ratio and the floor.
	CodeBrandContrast Code = "brand_contrast"
	// CodeArtifactOriginUnset is a frame asked of a deployment serving no artifact
	// origin (`api.artifacts.external_url` unset). 409: an operator sets one.
	CodeArtifactOriginUnset Code = "artifact_origin_unset"
	// CodeArtifactNotFramed is a frame asked for an artifact the dashboard renders
	// itself (a doc, a native sheet), which runs no author code and is never opened
	// on the artifact origin. 409.
	CodeArtifactNotFramed Code = "artifact_not_framed"
	// CodeArtifactRuntimeMissing is a page published or opened on an engine whose
	// binary does not hold the page's runtime: it was built without one, or is older
	// than the engine that published the page. 409: the detail says which, and what
	// an operator does.
	CodeArtifactRuntimeMissing Code = "artifact_runtime_missing"

	// CodeFolderNotFound is a folder a write names (a parent, a destination) that
	// does not exist, was removed, or the caller cannot see: one answer for all
	// three, so a folder's existence is never disclosed to somebody it is not shown
	// to. 404.
	CodeFolderNotFound Code = "folder_not_found"
	// CodeFolderNameTaken is a folder name its place already holds, compared
	// case-insensitively. 409, the detail naming it.
	CodeFolderNameTaken Code = "folder_name_taken"
	// CodeFolderCycle is a folder moved into itself or a folder inside it. 422.
	CodeFolderCycle Code = "folder_cycle"
	// CodeFolderDepth is a create or move that would place a folder deeper than
	// folders go. 422: a shallower destination lands.
	CodeFolderDepth Code = "folder_depth"
	// CodeFolderLimit is a create or move past the folders the company or one
	// folder holds. 409.
	CodeFolderLimit Code = "folder_limit"
	// CodeFolderWidens is a folder move into a tree whose audience reaches somebody
	// the folder's present one does not: the folder and every folder beneath it
	// become visible to them by name, while the artifacts in them keep their own
	// access. 409 until the request confirms it (`confirm_widen`).
	CodeFolderWidens Code = "folder_widens"
	// CodeFolderAmbiguous is a folder path naming more than one folder the caller
	// can see. 422, the detail listing each by id, which lands.
	CodeFolderAmbiguous Code = "folder_ambiguous"
)

// THE ARTIFACT DATASTORE'S OWN (`/artifacts/{id}/data`): the verdicts its applier
// writes that no other surface names, and the write budget a node keeps per
// principal and per store. A lost guarded write is `stale_version`, a refusing
// rule `forbidden`, a failed value `invalid`.
const (
	// CodeDataGone is a datastore whose artifact was purged, so nothing is written
	// to it. 410. A trashed artifact is [CodeArtifactTrashed]: restored, not gone.
	CodeDataGone Code = "data_gone"
	// CodeNotUndoable is an undo of a write the history cannot undo. 409; the
	// detail says why.
	CodeNotUndoable Code = "not_undoable"
	// CodeMigrationTooLarge is a schema change that would rewrite more documents
	// than one change may. 422.
	CodeMigrationTooLarge Code = "migration_too_large"
	// CodeWriteBudget is a datastore write this node's cost-weighted budget
	// refused for now. 429 with a Retry-After; never a lockout.
	CodeWriteBudget Code = "write_budget"
	// CodeReadBudget is a dashboard dataset read this node's cost-weighted budget
	// for live sources refused for now (adr/0043). 429 with a Retry-After; never a
	// lockout.
	CodeReadBudget Code = "read_budget"
	// CodeCheckBudget is a page check (`POST /artifacts/checks`) refused by this
	// node's budget: checks are asked while a person writes, so a client sending
	// one per keystroke is held to a few a second. 429 with a Retry-After; never a
	// lockout.
	CodeCheckBudget Code = "check_budget"
	// CodeStepCheckBudget is a plan step's check asked again before its gap
	// has passed (`POST /assistant/cards/{id}/plan/check`), each one a call at
	// the vendor. 429 with a Retry-After.
	CodeStepCheckBudget Code = "step_check_budget"
	// CodeRateLimited is a comment on an artifact refused by this node's comment
	// budget, the writer's own on the artifact or the artifact's. 429 with a
	// Retry-After; never a lockout.
	CodeRateLimited Code = "rate_limited"
	// CodeTooFast is a post of a box's browser relay, or a person's input to
	// the browser, past its job's or its node's rate (internal/browser/screen,
	// internal/browser/control). 429 with the refusing limit's own wait as
	// its Retry-After; never a lockout.
	CodeTooFast Code = "too_fast"

	// --- the Dashboard Assistant ---

	// CodeAssistantProtocolMismatch is a request naming an assistant
	// protocol_version this node does not speak. 409: the dashboard is older or
	// newer than the engine; reloading fixes it.
	CodeAssistantProtocolMismatch Code = "assistant_protocol_mismatch"
	// CodeAssistantNotAvailable is the assistant refused to this caller here, its
	// detail `reason` the viewer's (disabled, no_model, not_a_person,
	// no_permission). 403.
	CodeAssistantNotAvailable Code = "assistant_not_available"
	// CodeAssistantTurnRunning is a question asked in a conversation whose turn is
	// still running: one at a time. 409.
	CodeAssistantTurnRunning Code = "assistant_turn_running"
	// CodeAssistantBusy is a person past their running turns or turn rate. 429
	// with a Retry-After.
	CodeAssistantBusy Code = "assistant_busy"
	// CodeAssistantUnavailable is an assistant this node cannot run now for a
	// reason of its own: no model chain it can build, shutting down, or the turn's
	// runner on an unreachable node. 503 with no Retry-After, since no wait it
	// knows clears any. A condition of the node is answered as one instead
	// (unavailable, in a person's words under its own hint).
	CodeAssistantUnavailable Code = "assistant_unavailable"
	// CodeDictationUnavailable is dictation this node cannot serve: switched
	// off, a build with no recognizer, or a model or recognizer that would
	// not start. 503 before /ws/dictation's upgrade, its `reason` the
	// recognizer's (internal/speech.Reason); the socket's `error` frame after.
	CodeDictationUnavailable Code = "dictation_unavailable"
	// CodeAssistantModelNotReady is a question refused before its first round
	// because every model in the assistant's chain is known unusable now: its
	// detail `reason` is the error code a turn would have failed with
	// (model_signed_out, model_busy, model_unavailable), with the `detail` and
	// `hint` a person reads. 503, Retry-After only for a spent plan whose reset is
	// known: a signed-out model needs somebody to act, not a wait.
	CodeAssistantModelNotReady Code = "assistant_model_not_ready"
	// CodeAssistantFileRefused is a file the assistant does not keep: not one of
	// the attachable image types (whatever its name or declared type says), or
	// empty. 415, its `detail` naming the types kept.
	CodeAssistantFileRefused Code = "assistant_file_refused"
	// CodeAssistantFileLimit is an attachment uploaded into a conversation already
	// at its limit. 409.
	CodeAssistantFileLimit Code = "assistant_file_limit"
	// CodeProposalAlreadyDecided is an approval or decline of a proposal somebody,
	// or another tab, already decided; its detail `state` is its state now. 409.
	CodeProposalAlreadyDecided Code = "proposal_already_decided"
	// CodeProposalExpired is an approval past the proposal's lifetime. 410.
	CodeProposalExpired Code = "proposal_expired"
	// CodeProposalDigestMismatch is an approval whose digest is not the
	// proposal's, so nothing was sent. 409.
	CodeProposalDigestMismatch Code = "proposal_digest_mismatch"
	// CodeProposalStale is an approval of a change whose object moved since it was
	// proposed. 409; the assistant may propose it again.
	CodeProposalStale Code = "proposal_stale"
	// CodeActionAlreadyClaimed is a page action another tab already claimed. 409.
	CodeActionAlreadyClaimed Code = "action_already_claimed"
	// CodeActionNotDue is a browser call reported unanswered while a tab may
	// still claim it. 409; the report is sent again once its window closes.
	CodeActionNotDue Code = "action_not_due"

	// --- the model routes (internal/api/llmapi) --- //

	// CodeCredentialRejected is a candidate credential that did not sign the model
	// in when tested (the vendor refused it, or the harness did not use it):
	// nothing stored, the model keeps its current credential. 422, at the value.
	// Not `credential_refused`, an artifact's content carrying a credential's shape.
	CodeCredentialRejected Code = "credential_rejected"
	// CodeCredentialUntested is a candidate credential the vendor did not answer
	// the test of (a timeout, a server error): nothing stored. 502.
	CodeCredentialUntested Code = "credential_untested"
	// CodeValueTestFailed is an MCP server's value whose test failed, so nothing
	// was stored. 422, with the `stage` and `class` it stopped at.
	CodeValueTestFailed Code = "value_test_failed"
	// CodeAlreadyExists is a create-only credential write (`If-None-Match: *`)
	// naming a secret already stored, its `names` listed. 412.
	CodeAlreadyExists Code = "already_exists"
	// CodeNotSittingOut is a probe of a model no live node sits out. 409.
	CodeNotSittingOut Code = "not_sitting_out"
	// CodeSignInInProgress is a device sign-in started while another for the same
	// model runs, which the answer carries. 409.
	CodeSignInInProgress Code = "sign_in_in_progress"
	// CodeCheckInProgress is a check of a model asked while a different check of it
	// runs (of a draft, or with the other smoke setting), which the answer
	// carries. 409; one asking what the running check asks is handed it instead.
	CodeCheckInProgress Code = "check_in_progress"
	// CodeNoDeviceSignIn is a device sign-in for a model whose harness has none, or
	// whose sign-in reads no login. 422.
	CodeNoDeviceSignIn Code = "no_device_sign_in"
	// CodeDeviceSignInUnavailable is a device sign-in whose harness printed no code
	// in time, its first line beside it. 502.
	CodeDeviceSignInUnavailable Code = "device_sign_in_unavailable"
	// CodeModuleUnusable is a module looked up or handed over that can't be
	// installed: its registry has none or didn't answer, or the package is no
	// module this engine reads. The detail says which. 422.
	CodeModuleUnusable Code = "module_unusable"
	// CodeKnowledgeClosed is a page for a knowledge base that takes none from a folder: there
	// is none, it is Doclet, or its connection isn't finished. The detail says which. 409.
	CodeKnowledgeClosed Code = "knowledge_closed"
	// CodeKnowledgeFailed is a step of an import that the app of the knowledge base, or its
	// module, did not do. The detail has its words. 502, and 409 where the page itself stands
	// in the way.
	CodeKnowledgeFailed Code = "knowledge_failed"
	// CodeNoHostLogin is a host login check of a model that signs in with no
	// harness login. 422.
	CodeNoHostLogin Code = "no_host_login"
	// CodeUnknownProvider is a model catalogue question about a provider the
	// catalogue lists nothing under. 422.
	CodeUnknownProvider Code = "unknown_provider"
)

// GITLET'S OWN (`/gitlet/`): why a node serves none of Gitlet now, and the
// refusals of its reads and its cache's verify that no other surface answers. A
// repository nobody declared, a company hosting no code and a copy this node does
// not hold are each `not_found` with a `reason` beside it, which a client tells
// apart without reading the sentence.
//
// THE FOUR UNSERVED CODES ARE FOUR, never `unavailable` with a reason, because a
// client acts on each differently: an apply in flight clears by waiting and
// carries a Retry-After; the other three clear only when somebody acts (another
// node serves meanwhile), so they carry none.
const (
	// CodeApplying is a node applying the configuration the fleet activated, which
	// answers once that apply ends. 503 with a Retry-After. It says nothing of what
	// the configuration holds: the apply may not have decoded the revision yet.
	CodeApplying Code = "applying"
	// CodeConfigApplyFailed is a node whose apply of a configuration that hosts
	// code failed. 503, no Retry-After, since waiting clears nothing; `GET /fleet`
	// and the node's log say why.
	CodeConfigApplyFailed Code = "config_apply_failed"
	// CodeCodeUnknown is a node whose apply failed before it could read the
	// configuration, so it cannot say whether the company hosts code. Not
	// config_apply_failed, which states the configuration hosts code, which this
	// node never read. 503, no Retry-After.
	CodeCodeUnknown Code = "code_unknown"
	// CodeNativeBackendNeedsRestart is a node whose native runtime was running
	// before the configuration turned Gitlet on, and which serves it once restarted.
	// 503, no Retry-After: only a restart clears it; another node serves meanwhile.
	CodeNativeBackendNeedsRestart Code = "native_backend_needs_restart"
	// CodeVerifyRunning is a verify of a repository on a node already checking it
	// with the other repair setting. 409, the running one carried beside it; one
	// asking with the same setting is handed the running check.
	CodeVerifyRunning Code = "verify_running"
	// CodeNothingDamaged is a repair of the damaged copies where every Gitlet
	// server answered and none knows of one. 409, so nobody reads it as a repair
	// made.
	CodeNothingDamaged Code = "nothing_damaged"
	// CodeNotPermitted is a code read the asker's grant on the repository does not
	// cover (ADR-0088): the word a refused push prints, so one refusal has one
	// spelling everywhere. 403, the detail naming who asked, the repository and
	// what would admit them.
	CodeNotPermitted Code = "not_permitted"
)

// codes is THE TABLE: every code this engine answers with, each with the one
// sentence a person is shown for it.
//
// ONE MAP RATHER THAN A SET AND A SWITCH: admitting a code IS writing its copy,
// and two lists to keep in step rot where nothing renders them in a test.
//
// Every value is PRODUCT COPY: a sentence a person reads on a screen, saying what
// happened and what to do. The dashboard renders it verbatim (see
// docs/reference/dashboard-design.md), so a log line here is shown to an operator
// in a toast.
var codes = map[Code]string{
	CodeEncodeFailed: "Something went wrong while building this answer. " +
		"The engine's log has the reason.",
	CodeBodyTooLarge: "The request body is larger than this endpoint accepts. " +
		"Send a smaller document, or split the change across more than one request.",
	CodeUnreadableBody: "The request body did not arrive in full. Send it again.",
	CodeInvalidBody:    "The request body isn't valid, so nothing changed.",
	CodeInvalidQuery:   "A query parameter is not one this endpoint takes, or not a value it accepts.",
	CodeNonCanonicalPath: "The request path has a dot segment or an empty " +
		"segment in it. Send the path it resolves to instead.",
	CodeInternalError: "Something went wrong inside the engine. The reason is " +
		"in this node's log.",
	CodeDraining: "This node is draining and takes no new work. Try another " +
		"node, or this one once it has restarted.",
	CodeStarting: "This node is still starting and is not serving yet. " +
		"Try again in a moment.",
	CodeEngineFailed: "This node's engine can't run. It is started again by itself.",
	CodeEngineStopped: "This node was stopped. Try another node, or this one once " +
		"somebody has started it.",
	CodeNoRoute: "Nothing here at that path. Check the address, or whether " +
		"this node runs it.",
	CodeMethodNotAllowed: "That path does not take this method. The Allow " +
		"header names the ones it does.",
	CodeInvalidToken: "Sign in, or send a valid token.",

	CodeUnknownQuery: "This node does not serve that query.",
	// ABOUT THE ACCESS, NOT A TOKEN: a person signed in with a session and
	// refused one permission must not be told to find a token.
	//
	// THE SENTENCE FOR A REFUSAL WITH NO `reason` beside it, and it NAMES EVERY
	// PERMISSION (ADR-0033), read off [iam.AllGrants], so a person knows what to
	// ask an admin for. A refusal carrying the deciding rule's reason gets that
	// rule's own sentence ([unauthorizedMessage]), since most such rules no
	// permission would change.
	CodeUnauthorized: lacksSentence(grantWords(grantNames(iam.AllGrants))),
	CodeQueryFailed: "That query could not be answered. The reason is in " +
		"this node's log.",
	CodeNotFound:  "There is no such record here.",
	CodeBadParams: "That query was asked with a parameter this endpoint does not accept.",
	CodeUnavailable: "Can't answer right now. Try again in a moment, or ask " +
		"another node.",
	CodeCSRFOrigin: "This request came from another site, so it was blocked. " +
		"Nothing changed.",
	CodeIdentityUnavailable: "Can't check who you are right now. Try again " +
		"in a moment.",
	CodeSeatHoldersUnavailable: "Can't check who holds the seats this change " +
		"removes right now, so nothing was written. Try again in a moment.",

	CodePassInFlight: "A setup pass for this integration is already running. " +
		"Wait for it to finish rather than starting a second one.",
	CodeNotProvisionable: "This integration is not set up from here. Connect " +
		"it at the third-party app itself, or with the crewlet command line.",
	CodeNoExternalURL: "No external address is set. Set `api.external_url` " +
		"in this node's config file and restart.",
	CodeRequirementsOutstanding: "This integration is still missing values it " +
		"needs. Fill them in before running a pass.",
	CodeRunNotFound: "That setup run is not held here. A run is remembered by " +
		"the node that executed it, and only for the last few passes.",
	CodeVendorRefused: "The sign-in did not go ahead. Put right what stopped " +
		"it, then start it again.",
	CodeVendorUnreached: "The third-party app gave no answer. Try again in a moment.",
	CodePassFailed: "This pass could not be finished. Try again, or wait for " +
		"the next one: Crewlet makes it by itself.",

	// The copy is as uniform as the code: "no such user" for one arm would be the
	// oracle the single code closes.
	CodeSignInRefused: "Those sign-in details were not accepted. Check them " +
		"and try again.",
	CodeThrottled: "Too many failed attempts. Wait a moment, then try again.",
	CodeSecondFactorRequired: "Enter the code from your authenticator app, or " +
		"one of your recovery codes.",
	CodeStepUpRequired: "Confirm it's you to do this, then try again.",
	CodeTokenRefused:   "Access tokens can't do this. Sign in and try again.",
	CodeSecondFactorEnrolmentRequired: "This company requires two-step " +
		"verification. Set up an authenticator app to continue.",
	CodeSessionRevoked: "This session has ended. Sign in again.",
	CodeSeatUnavailable: "Your seat is no longer in the org chart. Ask an " +
		"admin to move you to another seat.",
	CodeReaderChanged: "Someone else is signed in on this browser now, so " +
		"nothing changed. Reload the page to continue as them.",

	CodeInviteSpent: "This invitation is no longer valid. Ask whoever sent it " +
		"for a new one.",
	CodeTooManyDevices: "You already get notifications in as many browsers as one " +
		"person can. Remove one you no longer use, then turn them on here.",
	CodeResetSpent: "This password reset link is no longer valid. Ask an " +
		"admin for a new one.",

	// Each of these two stands alone: a refusal nobody worded for a person carries
	// no detail, so this sentence is all they read (ADR-0060).
	CodeForbidden: "That change is not yours to make here, and nothing was " +
		"written. Ask whoever owns it.",
	CodeStale: "Somebody changed this after you read it, so nothing was " +
		"written. Read it again and decide from what it says now.",
	CodeNotConnected: "This integration is not connected, or it is switched off. " +
		"Connect it first, then try again.",
	CodeServerUnreachable: "The server could not be reached, or it presented no key " +
		"Crewlet can pin. Check its address and port, and that it accepts the engine's address.",
	CodeInvalid: "That change was refused, and nothing was written. Check " +
		"what was entered, then try again.",
	CodeStaleVersion: "Somebody changed this after you read it, so nothing was " +
		"written. Read it again and decide from what it says now.",
	// Stands alone too: the dashboard draws it for every conflict nobody has
	// worded for a person, so it says how to find out which rather than pointing
	// at a detail it does not carry.
	CodeConflict: "This collided with another change, or with the state the " +
		"object is in now, and nothing was written. Read it again to see " +
		"which, and what has to change before the same request lands.",
	CodeExists:          "That already exists, so nothing was created.",
	CodeAlreadyAnswered: "Somebody has already answered it.",
	CodeReassignmentBudget: "It has been handed between seats as often as it " +
		"may be. A person has to pick it up now.",
	CodeInboxFull: "The inbox holds as many marks as it may. Mark everything " +
		"up to here read first.",
	CodeNotesFull: "The turn already holds as many notes as it may before it " +
		"reads them, so nothing was sent. Send it again once the turn has read " +
		"them, at its next step.",
	CodeNotesSpent: "The turn or meet has taken as many messages from people as " +
		"one takes, so nothing was sent, and sending it again changes nothing. " +
		"Put the rest on the work item.",
	CodeNotRunning:         "It is not running any more, or not waiting for this.",
	CodeNoBrowser:          "This run has no browser to show. The detail says why.",
	CodeBrowserHeld:        "Somebody else is controlling this browser.",
	CodeControlNotHeld:     "You no longer control this browser.",
	CodeControlUnavailable: "This browser cannot be taken: its box cannot hold the agent off it.",
	CodeControlArming: "The agent's current browser action has not finished yet. Send it again once you " +
		"are controlling the browser.",
	CodeOutOfOrder: "This input reached the browser out of order, so none of it was applied. Carry on " +
		"from what the browser shows.",
	CodeBudgetExhausted: "The token budget for this window is spent, so " +
		"nothing was spent on this. Raise it, or wait for the window to turn " +
		"over.",
	CodeCompanyHeld: "This company is on hold, so no new work starts. Work " +
		"already running finishes. It starts again once the hold is lifted.",
	// Stands alone, as CodeConflict's does: nobody has worded a merge gate's
	// refusal for a person, so it says where the wait is read (the change's
	// readiness, on its page and in code_get_change).
	CodeNotReady: "The change does not meet its branch's merge rules yet, so " +
		"nothing was merged. Read the change to see what it still waits on " +
		"and who clears each; its owner hears once it is ready.",
	CodeStoreFull: "The company's file store has no room left, so nothing was " +
		"stored. An operator has to make room for it; sending it again changes " +
		"nothing until then.",
	CodeUnknownTool: "This engine does not support that change. It may be " +
		"running a different version. Reload the page.",
	CodeReadOnlyTool: "That is a read, and this route only makes changes. Ask " +
		"the question through its own route.",
	CodeUnsupportedMediaType: "The body is not declared as the type this " +
		"endpoint takes. Send it again, declared as that type.",

	CodeNoDestination: "Name the directory to write the backup into, as an " +
		"absolute path on the engine's host.",
	CodeBackupFailed: "The backup did not finish, and no manifest was written, " +
		"so nothing in that directory counts as a backup. If the detail names " +
		"the destination, choose another; otherwise the reason is in this " +
		"node's log.",
	CodeBackupNoRoom: "A disk has no room for this backup, so nothing of it " +
		"was kept. The hint says which disk and how much it needs; make room " +
		"there, then take the backup again.",
	CodeObjectsUnreachable: "The backup did not finish because the object " +
		"store did not answer for some of the company's files, so nothing in " +
		"that directory counts as a backup. The hint says where to look; take " +
		"the backup again once the store answers.",
	CodeObjectsMoved: "The backup did not finish because the company's files " +
		"began to move to another object store while it was taken, so nothing in " +
		"that directory counts as a backup. Take it again: the next one copies " +
		"each file by itself.",
	CodeBackupRunning: "A backup is already running on this node. Take this " +
		"one once it finishes.",
	CodeLimitReached: "This would go past a limit set for this company. Make room " +
		"within it first.",
	CodeFeatureWithheld: "This feature is not part of this company's plan, so " +
		"nothing was done. Whoever runs this engine decides which features it has.",
	CodeBackupLimit: "The directory operate backups are written under already " +
		"holds as many as it may. Move one away or remove it, then take this one.",
	CodeRecordUnreadable: "The backup was refused because a log it replays " +
		"holds a record a newer build wrote, which this node's build cannot " +
		"read. Take the backup from a node running that build, or from this " +
		"one once it is upgraded.",
	CodeRecordUnverified: "The backup was refused because a log it replays " +
		"holds a record signed under a key this node does not hold. Take the " +
		"backup from another node. This one's warning `fleet_key_shut` names the " +
		"key that its `secrets.keys` needs.",
	CodeLogRecreated: "The backup was refused because this node's copy is " +
		"keyed to an earlier instance of a log that has since been recreated. " +
		"Take it once this node has re-keyed to the live log, or from a node " +
		"that has.",
	CodeLogGap: "The backup did not finish because a log no longer holds " +
		"every record its copy needs, so nothing in that directory counts as " +
		"a backup. Take it again: the next copy stands past them.",
	CodeLogGapUnknown: "The backup did not finish because nothing says whether " +
		"the usage log lost records its copy needs or only holds newer ones, so " +
		"nothing in that directory counts as a backup. Take it again.",
	CodePositionRequired: "Name the stream and the sequence your copy reaches. " +
		"An acknowledgement moves what the trim may delete, so neither has a " +
		"default.",
	CodeTakenAtRequired: "Say when your copy was taken, as an RFC 3339 instant " +
		"such as 2026-11-17T03:00:00Z. The backup's age is measured from it, so " +
		"it has no default.",
	CodeTakenAtInFuture: "The instant you gave is later than this node's clock. " +
		"Give when the copy was taken by this node's clock; the detail says what " +
		"time it reads.",
	CodeUnknownStream: "This node has no stream by that name. Check it against " +
		"the retention status.",
	CodeAckFailed: "The acknowledgement was not recorded, so what the trim may " +
		"delete has not moved. The reason is in this node's log.",
	CodeConfirmRequired: "This change needs a confirmation that repeats what it " +
		"acts on. The detail says what to repeat.",
	CodeOpIDInvalid: "That operation id was refused, so nothing was judged or " +
		"written: the detail says what is wrong with it and what to send instead.",
	CodeInvalidGate: "That is not a node id any node can run under, so " +
		"nothing was judged or written. The detail says what a node id may hold.",
	CodeEvictionRefused: "That node still runs or comes back, so it was " +
		"not evicted and nothing was written. The hint says what to do.",
	CodeEvictionUnjudged: "This node could not tell whether that node still " +
		"runs or comes back, so nothing was written. The hint says how to go on.",
	CodeReadmissionUnjudged: "This node could not read what a readmission is " +
		"decided on, so nothing was written. The hint says how to go on.",
	CodeReadmissionRefused: "That node can't be counted again yet, so nothing was " +
		"written. The detail says why.",
	CodeGateFailed: "The eviction or readmission was not judged, so nothing was " +
		"written. The reason is in this node's log; try again with the same `op_id`.",
	CodeStreamRequired: "Name the stream this is about.",
	CodeStreamUnreadable: "This node could not read that stream just now, so " +
		"nothing was decided. Ask again in a moment.",
	CodeReanchorRefused: "The reanchor was refused or stopped. The detail says " +
		"why, what was committed and what to do.",
	CodeReanchorFailed: "The reanchor stopped on an error, and this node's log " +
		"says which. Read where the reanchor stands before running it again.",

	CodeVoterInvalid: "That names no voter a removal could reach, so nothing " +
		"changed. Name it by the peer id the broker listing shows.",
	CodeMemberLive: "That member is still running, so it was not removed. The " +
		"hint says what to do first.",
	CodeVoterNeeded: "The broker's other servers can't do without that one yet, so " +
		"nothing changed. The hint says what to do first.",
	CodeRemovalOutcomeUnknown: "The member carrying the removal may have " +
		"proposed it and gave no answer that settles it, so it may or may not " +
		"have been made. Read the broker listing before asking again.",
	CodeExternalBroker: "This fleet dials an external broker cluster, whose " +
		"membership is changed with that cluster's own tools.",
	CodeLinkNotTaken: "This company's nodes share a NATS server of its own, so none " +
		"of them takes another's link. Name that server in the new node's file, as " +
		"stream.url with stream.type nats.",
	CodeLinkOtherKeys: "Only another of this company's nodes is linked here, and " +
		"whoever asked shows none of its keys. Give that node's file the " +
		"secrets.keys that this one's has.",
	CodeLinkNoWebSocket: "The request for a link arrived as a plain one. Whatever " +
		"stands in front of this node has to pass a WebSocket on, as it does for " +
		"the dashboard's live view.",
	CodeNotAMember: "The broker's metadata group counts no such voter, so there " +
		"was nothing to remove.",
	CodeMembershipChanging: "Another change to the broker's membership is in " +
		"flight. Ask again once it has been committed.",
	CodeNoLeader: "The broker's metadata group has no leader, so it can change " +
		"nothing about itself. The hint says how to bring it back.",
	CodeNoBrokerMember: "No live broker member could carry the removal. Start " +
		"one, or ask again once one answers.",
	CodeBrokerRemoveFailed: "The removal failed. Read the broker listing before " +
		"asking again: it may have been made although its answer was lost.",

	CodeJoinUnknown: "No server can join with that code: nobody made it, or it is over.",
	CodeJoinCodeUsed: "Another machine asked with that code already, and each is good for " +
		"one.",
	CodeJoinNotWaiting: "No machine waits to be let in with that code, so nothing was " +
		"decided.",
	CodeInvalidNodeID: "No node can have that id, so nobody was let in.",
	CodeJoinNodeTaken: "Another node has that id, had it, or was let in under it, so " +
		"nobody was let in.",
	CodeJoinKeysInVault: "This company's keys are kept in Vault, so no server can be given " +
		"them with a code.",
	CodeJoinNoSettings: "No settings can be written here that another server would start " +
		"with, so no code was made. The detail says why.",
	CodeJoinTooMany:         "As many servers are joining as may at once, so no code was made.",
	CodeFleetGrowthRefused:  "The company's data can't be kept on these servers yet.",
	CodeFleetGrowthUnderWay: "The company's data is moving onto other servers already.",
	CodeFleetGrowthUnknown:  "The company's data isn't moving onto more servers.",
	CodeJoinFailed: "The request failed, and this node's log says why. Read the fleet's " +
		"joins before asking again.",

	CodeNodeOrderInvalid: "That order names no node, or a mode no node runs in, " +
		"so nothing was asked of anything. The detail says which.",
	CodeNodeUnknown: "The fleet has no node of that id, and knows of none that it had, so " +
		"nothing was removed.",
	CodeNodeNotRemoved: "Nobody removed that node, so there is nothing to have back.",
	CodeNodeRemoved: "Somebody removed that node from the fleet, so it stays down until " +
		"somebody has it back.",
	CodeNodeNotRunning: "No process answers for that node, so there was nothing " +
		"to tell. Read who is live from the fleet view.",
	CodeNodeStarting: "That node hasn't finished starting, so it takes no order " +
		"yet. Ask again once it has, or once this start has failed.",
	CodeNodeRestarting: "That node is already restarting, so it was told nothing " +
		"else. Wait until it is back.",
	CodeNodeRunning: "That node's engine runs already, so nothing was done.",
	CodeNodeDrained: "That node was told to drain, so it takes no work until it is " +
		"restarted. Its engine runs, so there was nothing to start.",
	CodeNodeStopping: "That node is stopping, so it takes no order now.",
	CodeNodeStopped: "That node is stopped, so there was nothing to drain. Start " +
		"it to have it take work again.",
	CodeNodeKeptRunning: "What runs that node starts it again whenever it ends, so it " +
		"wasn't stopped. The hint says where to stop it.",
	CodeNodeRestarted: "That node restarted while it was asked, so nothing was " +
		"done. Read the fleet view, and ask again if you still want it.",
	CodeNodesAway: "Another node takes no work now, and nodes go one at a time. " +
		"The detail says which, and the hint what ends that.",
	CodeNodeNeeded: "The rest of the fleet can't do without that node now, so nothing " +
		"was done. The detail says what for.",
	CodeNodeLastCopies: "That node may hold the last whole copies of some streams, and its " +
		"next start can cut them, so it was not restarted. The hint says what to do first.",
	CodeNodeWouldNotStart: "That node wouldn't start again, so it was not restarted. " +
		"The detail says what to put right.",
	CodeNodeUndecided: "Couldn't read whether that node can go now, so nothing " +
		"was done. Ask again in a moment.",
	CodeNodeNotAsked: "That node wasn't reached, or didn't take what it was asked, " +
		"so nothing was done. Ask again in a moment.",
	CodeNodeUnanswered: "That node gave no answer. If it was told to do something, " +
		"it may be doing it: read the fleet view before asking again.",
	CodeNodeOrderFailed: "The order failed, and this node's log says why. Read " +
		"the fleet view before asking again.",
	CodeNodeSettingsFailed: "That node's settings couldn't be read or changed. The detail says why.",
	CodeNodeSettingsManaged: "Another tool writes that node's settings file, so " +
		"nothing in it is changed from here.",
	CodeNodeSettingsUnreadable: "That node's settings file can't be read as it is now, " +
		"so nothing in it is changed from here.",
	CodeNodeSettingsUnwritable: "That node can't replace its settings file, so nothing in " +
		"it is changed from here. The detail says why.",
	CodeNodeSettingsShared: "Another node reads that node's settings file too, so nothing " +
		"in it is changed for one of them.",
	CodeNodeSettingsChanging: "The last change of that node's settings isn't settled yet, " +
		"so nothing more in them is changed until it is.",
	CodeNodeSettingsEdited: "Somebody edited that node's settings file since the node " +
		"started, so nothing in it is changed until the node has started with it.",
	CodeNodeSettingsUndecided: "Couldn't tell whether that node's settings file can be " +
		"changed, so nothing in it is.",
	CodeNodeSettingsByHand: "This change can't be made in that node's settings file from " +
		"here, so nothing was changed. The detail says why.",
	CodeNodeSettingsProcedure: "This change takes more than a new value and a restart, so " +
		"nothing was changed. The detail says where its steps are.",
	CodeNodeSettingsNothingToKeep: "That node isn't waiting to be told to keep a change of " +
		"its settings.",
	CodeNodeSettingsFleet: "The whole fleet has one value of that, so it isn't changed on " +
		"one node. Nothing was changed.",
	CodeFleetSettingsNode: "Each node has its own value of that, so it isn't changed for " +
		"the whole fleet. Nothing was changed.",
	CodeFleetSettingsNeeded: "A node that runs relies on what this would take away, so " +
		"nothing was changed. The detail says which.",
	CodeFleetSettingsFailed: "The change failed, and this node's log says why. Read the " +
		"fleet's settings before asking again.",
	CodeObjectStoreNotLeft: "The company's files aren't on their way out of that store, so it " +
		"wasn't given up.",

	CodeNodeUnread: "That node couldn't read what it was asked of itself. The detail says why.",

	CodeDeadLetterInvalid: "That is not a dead letter's id, so nothing was " +
		"discarded. Name the entry by the id the dead-letter listing shows.",
	CodeNoDeadLetter: "No wake feed holds a dead letter by that id, so nothing " +
		"was discarded.",
	CodeDeadLetterDiscardFailed: "The dead letter was not discarded. List the " +
		"dead letters before asking again: it may be gone although the answer " +
		"was lost.",

	CodeNoProject: "There is no project by that key.",
	CodeNoFile:    "That project keeps no file at that path.",
	CodeBadPath: "That is not a path a project keeps a file under. The detail " +
		"says what is wrong with it.",
	CodeBadIfMatch: "If-Match must carry the version you read, as its ETag does.",
	CodeVersionMoved: "This changed after you read it, so nothing was " +
		"written. Read it again and decide again.",
	CodeUploadExpired: "The upload took too long to be recorded, so nothing " +
		"was written. Send the files again.",
	CodeContentCorrupt: "The object store holds content for this file that is " +
		"not what the file records, so it was not sent. The reason is in this " +
		"node's log.",
	CodeContentUnavailable: "The file exists and its content could not be read " +
		"just now. Ask again in a moment.",

	CodeInvalidSignature: "This delivery's signature or token did not match " +
		"what this route checks, so it was not accepted. Make the secret at the " +
		"sender match the one this deployment holds for the integration.",
	CodeNoWebhookSecret: "This route has no secret configured to check a " +
		"delivery against, so it accepts none until one is set. The sender is " +
		"asked to retry, so nothing is lost in the meantime.",
	CodeUnusableWebhookSecret: "The secret configured for this route cannot " +
		"do the check it is for, so the route accepts nothing until it is " +
		"replaced. The engine's log says why; the sender is asked to retry " +
		"meanwhile.",

	CodeUnknownKind: "This build does not know that integration.",
	CodeSeatRequired: "Name the seat this is for. The detail says why one is " +
		"needed.",
	CodeNoSuchSeat: "The company has no seat by that name.",
	CodeSeatNotGranted: "That agent is not given this server, so nothing runs it as them. " +
		"Choose an agent that has it, or give this one the server first.",
	CodeLiteralInConfig: "This credential is written inline in the " +
		"configuration, so it wasn't overwritten. Move it to a secret first. " +
		"The detail names the field.",
	CodeInvalidInput: "One of the values was not accepted, and nothing was " +
		"saved. The detail names the value and what it may be.",
	CodeModuleNotReady: "This integration is still getting ready on this server. Try again in a moment.",
	CodeSurfaceBusy: "Something else is writing to this integration right now. " +
		"Try again in a moment; nothing was changed.",
	CodeNoSeatAccess: "This integration has no access to set per agent. The " +
		"detail names the integrations that do.",
	CodeAccessNotOffered: "That access is not one the vendor offers on this " +
		"integration, so nothing was saved. The detail names what it offers.",
	CodeSeatStillOn: "Turn the agent off on this integration before removing " +
		"its account. Nothing was removed.",

	CodeNoActiveRevision: "No company is active on this node yet. Import one " +
		"first. The detail says how.",
	CodeRevisionAdvanced: "Somebody else's change to the configuration was " +
		"activated first, so this one was not. Read the configuration again and " +
		"make the change on top of it.",
	CodeAlreadyConfigured: "This write was only to land where no configuration " +
		"exists, and one does. Read it and edit that instead.",
	CodeUnreadableRevision: "That revision is sealed under a key this node " +
		"doesn't hold, so it cannot be read. The hint says what fixes it.",
	CodeUnsealedRevision: "That revision is stored without a seal, which a " +
		"build older than the mandatory keyring wrote, and a node reads only " +
		"sealed revisions because the seal is what authenticates one. The hint " +
		"says what brings its document back.",
	CodeUnreadableFleetRevision: "This node doesn't hold the key the fleet " +
		"sealed its revision under, so it can't read it. The hint says what " +
		"fixes it.",
	CodeUnsealedFleetRevision: "The fleet's revision arrived without a seal, " +
		"so this node won't read it. The hint says what to do.",
	CodeUnknownSealRevision: "That revision is sealed in a form this build of " +
		"Crewlet doesn't read, most likely by a newer build, so this node can't " +
		"read or replace it. The hint says what fixes it.",
	CodeInvalidRevisionID: "Name the revision this is about.",
	CodeAgainstNotFound:   "The revision to compare against is not held here.",
	CodeUnsupportedPatchMediaType: "This endpoint takes a JSON Merge Patch: an " +
		"object shaped like the document. The detail lists the formats it " +
		"accepts.",
	CodeNoSuchEntity: "The active configuration holds nothing by that name.",
	CodeIdentityMismatch: "The body renames what the path names, and this " +
		"route does not rename. Send it back under the name it already has.",
	CodeEntityExists: "Something by that name is already in the " +
		"configuration, so nothing was added. Pick another name, or edit " +
		"the one that is there.",
	CodeNotCreatable: "A seat or a unit has a place in the company that this " +
		"address cannot name, so it is not added here. Add it through the " +
		"whole configuration, or the unit it belongs in.",
	CodeNotRemovable: "Every company keeps this, so it can't be deleted. " +
		"Change it instead.",
	CodeSeatHeld: "This change removes a seat someone holds or is invited " +
		"to. Move or remove them, or cancel the invitation, first. The " +
		"detail says who.",
	CodeConflictingPreconditions: "A create (If-None-Match: *) and an edit " +
		"(If-Match) were both asked for. Send one of them.",
	CodeValidationError: "The configuration this change would produce is not " +
		"valid, so nothing was stored. The detail names what to fix.",
	CodeInvalidPatch: "The change could not be applied to the configuration, " +
		"so nothing was stored. The detail says why.",
	CodeSummaryRequired: "This change needs a one-line summary for the " +
		"configuration's history. Send it in the X-Summary header.",
	CodeSummaryTooLong: "This change's summary is longer than the " +
		"configuration's history keeps. Send a shorter one in the X-Summary header.",
	CodeOriginTooLong: "The name this change was made under is longer than the " +
		"configuration's history keeps. Make it through a credential with a shorter name.",
	CodeConfigManaged: "Managed by another system. Change it there. The " +
		"detail names its token.",

	CodeInvalidName: "That is not a name a credential can be stored under. The " +
		"detail says what a name may be.",
	CodeFleetKeyShut: "This server can't open the encryption key in use, so it " +
		"can't renew it. The detail names the key that its settings file needs.",
	CodeReservedName: "That name is reserved for the engine. The detail " +
		"names the command that can change it.",
	CodeWriteOnly: "That value is write-only: the engine uses it, and it is " +
		"never shown again. Store a new value to replace it.",

	CodeArtifactTrashed: "This artifact is in the trash. Its owner can " +
		"restore it, then try again.",
	CodeArtifactPurging: "This artifact is being deleted for good, so it " +
		"cannot be restored. The deletion finishes on its own.",
	CodeQuotaExceeded: "This would pass a limit on how much can be kept here, " +
		"so nothing was saved. Remove what is no longer needed, or ask whoever " +
		"sets the limit to raise it.",
	CodeCarriedObjectGone: "Some files this version keeps are no longer stored, " +
		"so nothing was published. Upload the files the detail names again.",
	CodeUploadMismatch: "A file that arrived is not the one the upload " +
		"declared, so it was not used. Upload the file the detail names again.",
	CodeUploadMissing: "Some files have not arrived yet, so nothing was " +
		"published. Send the files the detail names, then publish again.",
	CodeUploadsOutstanding: "Too many uploads are still unfinished. Finish or " +
		"abandon them, or wait for the time the detail names.",
	CodeUploadNotFound: "There is no such upload. Begin a new one.",
	CodeUploadConsumed: "That upload or file has already been used. Begin a " +
		"new upload for any change.",
	CodeStillRunning: "An earlier attempt of this request, or another using the " +
		"same upload, is still running. Send this request again, unchanged, " +
		"after the wait Retry-After gives.",
	CodeMediaTypeRefused: "An artifact can't publish a file of that type. The " +
		"detail names the file.",
	CodeCapabilityUnknown: "This engine doesn't offer a capability the page " +
		"declares. The detail names it.",
	CodeContractUnknown: "This engine doesn't serve the runtime version the " +
		"page asks for. The detail names it.",
	CodeCredentialRefused: "The content carries what looks like a credential, " +
		"so nothing was published. Remove it and publish again.",
	CodeContentRefused: "A file's content is not what its type says it is, so " +
		"nothing was published. The detail names the file.",
	CodeEditRefused: "An edit could not be applied exactly once, so nothing " +
		"was published. The detail names the edit and what to change.",
	CodePolicyRefused: "The version breaks the artifact policy, so nothing was " +
		"published. The detail lists every problem to fix.",
	CodeSourceTaken: "Another of your artifacts already uses that source " +
		"address. Publish to that artifact, or choose another address.",
	CodeBrandContrast: "The brand's text colour does not stand out enough from its " +
		"light background to be read, so it was not adopted. Darken the text or " +
		"lighten the background, then adopt it again.",
	CodeLabelTaken: "Another version already has that label. Choose " +
		"another one.",
	CodeLabelsFull: "Every label this artifact keeps is in use. Remove one " +
		"from a version that no longer needs it, then try again.",
	CodeArtifactOriginUnset: "This engine has no address to open pages on, so " +
		"this artifact can't be viewed yet. An operator sets " +
		"`api.artifacts.external_url`.",
	CodeArtifactNotFramed: "This artifact is shown here directly rather than " +
		"opened as a page.",
	CodeArtifactRuntimeMissing: "This engine doesn't have what this page runs " +
		"on. The detail says why, and what an operator does about it.",
	CodeFolderNotFound: "There is no such folder, or it is not one you can see.",
	CodeFolderNameTaken: "A folder there already has that name. Choose another " +
		"name, or rename the one the detail names.",
	CodeFolderCycle: "A folder can't move into itself or a folder inside it.",
	CodeFolderDepth: "That would place a folder deeper than folders go. Choose a place higher up.",
	CodeFolderLimit: "There are already as many folders there as there may be. Remove some first.",
	CodeFolderWidens: "Moving this folder there makes it, and the folders in it, visible by " +
		"name to more people. The artifacts in them keep their own access. Confirm the move " +
		"to go ahead.",
	CodeFolderAmbiguous: "That path names more than one folder you can see. Choose one " +
		"of the folders the detail lists, by its id.",
	CodeDataGone: "This artifact's data is gone: the artifact was deleted, so " +
		"nothing was written.",
	CodeNotUndoable: "That change can't be undone. The detail says why.",
	CodeMigrationTooLarge: "This schema change rewrites too many rows at once, so " +
		"nothing changed. Change fewer columns at a time.",
	CodeWriteBudget: "Too many changes to this data at once. Wait the moment " +
		"Retry-After names, then send it again.",
	CodeReadBudget: "This dashboard asked for its live data too often. Wait the " +
		"moment Retry-After names, then refresh it.",
	CodeCheckBudget: "Too many checks at once. Wait the moment Retry-After names, " +
		"then check the page again.",
	CodeStepCheckBudget: "This step was checked a moment ago. Wait the moment " +
		"Retry-After names, then check it again.",
	CodeRateLimited: "Too many comments on this artifact at once. Wait the moment " +
		"Retry-After names, then send it again.",
	CodeTooFast: "This is arriving faster than it can be taken. Wait the moment " +
		"Retry-After names, then send it again.",

	CodeApplying: "This node is applying the configuration the fleet " +
		"activated. Try again in a moment, or ask another node.",
	CodeConfigApplyFailed: "This node could not apply the configuration the " +
		"fleet activated. Ask another node; the fleet view and this node's log " +
		"say why.",
	CodeCodeUnknown: "This node could not read the configuration the fleet " +
		"activated, so it can't say whether this company hosts code. Ask " +
		"another node.",
	CodeNativeBackendNeedsRestart: "This node was already running when the " +
		"configuration turned Gitlet on, and serves it once restarted. Ask " +
		"another node, or restart this one.",
	CodeVerifyRunning: "A check of this repository with the other repair " +
		"setting is already running on this node. Wait for it to end, then " +
		"ask again.",
	CodeNothingDamaged: "No Gitlet server knows of a damaged copy of a repository, " +
		"so there was nothing to repair.",
	CodeNotPermitted: "Your access to this repository doesn't cover that. The " +
		"detail says what you hold and what would admit you.",
	// --- the Dashboard Assistant ---
	CodeAssistantProtocolMismatch: "This dashboard speaks another version of the " +
		"Ask Crewlet's protocol than this engine. Reload the page.",
	CodeAssistantNotAvailable: "Ask Crewlet is not available to you here.",
	CodeAssistantTurnRunning: "Ask Crewlet is still working on this conversation. " +
		"Wait for it to finish, or stop it, then ask again.",
	CodeAssistantBusy: "You have sent Ask Crewlet too much at once. Wait the moment " +
		"Retry-After names, then ask again.",
	CodeAssistantUnavailable:   "Ask Crewlet can't answer here, and waiting won't change that.",
	CodeAssistantModelNotReady: "Ask Crewlet's model cannot answer right now.",
	CodeDictationUnavailable:   "Dictation isn't available here right now.",
	CodeAssistantFileRefused: "This file cannot be attached. Attach a PNG, JPEG, WebP " +
		"or GIF image.",
	CodeAssistantFileLimit: "This conversation holds as many attachments as it can. " +
		"Start a new conversation to attach more.",
	CodeProposalAlreadyDecided: "This change was already decided, so nothing more was done.",
	CodeProposalExpired: "This proposed change expired before it was approved. " +
		"Ask Crewlet to propose it again.",
	CodeProposalDigestMismatch: "This approval does not match the change that was " +
		"proposed, so nothing was sent. Reload the conversation and review it again.",
	CodeProposalStale: "What this change would edit has moved since it was proposed, so " +
		"nothing was sent. Ask Crewlet to propose it again.",
	CodeActionAlreadyClaimed: "Another tab is already applying this change.",
	CodeActionNotDue:         "Another tab may still take this browser step.",
	CodeCredentialRejected: "This credential did not sign the model in, so nothing was " +
		"stored.",
	CodeCredentialUntested: "The vendor did not answer the test, so nothing was stored. " +
		"Try again.",
	CodeValueTestFailed: "The server did not work with this value, so nothing was stored. " +
		"The detail names where the test stopped and why.",
	CodeAlreadyExists: "A secret with that name is already stored, so nothing was " +
		"written. Choose another name, or rotate that one.",
	CodeNotSittingOut: "This model isn't sitting out on any node. Nothing to retry; " +
		"test it instead.",
	CodeSignInInProgress: "A sign-in for this model is already in progress. Finish or " +
		"cancel that one first.",
	CodeCheckInProgress: "A check of this model is already running. Wait for it to end, " +
		"then check again.",
	CodeNoDeviceSignIn:          "This model can't sign in with a device code.",
	CodeDeviceSignInUnavailable: "The harness didn't print a sign-in code in time. Try again.",
	CodeModuleUnusable:          "This module can't be installed. The detail says why.",
	CodeKnowledgeClosed:         "Nothing can be published to this company's knowledge base. The detail says why.",
	CodeKnowledgeFailed:         "The company's knowledge base didn't do this. The detail says why.",
	CodeNoHostLogin:             "This model signs in without a harness login, so there is none to check.",
	CodeUnknownProvider:         "The model catalogue lists no provider by that name.",
}

// Codes is every code in the vocabulary, sorted, for the walks that hold the
// table against what reads it (this package's copy review, and the gates holding
// a client's copy of the vocabulary against the engine's).
func Codes() []Code { return slices.Sorted(maps.Keys(codes)) }

// Valid reports whether c is in the vocabulary: whether the table carries a
// sentence for it.
func (c Code) Valid() bool {
	_, ok := codes[c]
	return ok
}

// Message is the sentence a person is shown for c, or "" for a code the table
// does not carry, for a refusal that says nothing more about itself. One that
// does may be shown a sentence chosen by what it says ([Envelope]):
// `unauthorized` follows the deciding rule's reason.
//
// A code with no sentence still ANSWERS: `error` is what a client branches on,
// and refusing over missing copy would turn a refusal into a failure.
// [FailWithFields] logs it, where the next author of a route spelling its own
// code finds out.
func (c Code) Message() string { return codes[c] }

// browserHeldMessage is what browser_held says of a holder who is the caller,
// under another take: from another tab or session of theirs.
func browserHeldMessage(d Detail) string {
	if you, _ := d["you"].(bool); you {
		return "You already control this browser, from another tab or session."
	}
	return ""
}

// controlUnavailableMessage is what control_unavailable says of a box that
// can hold its agent off on a seat whose holder serves no control, and of a
// box that plays no input to a person's input.
func controlUnavailableMessage(d Detail) string {
	switch {
	case d["why"] == "holder":
		return "This browser cannot be taken while the node holding its agent serves no control: try again " +
			"once its seat moves to one that does."
	case d["play"] == "batch":
		return "This browser cannot take your input: its box cannot play it. Hand it back to the agent."
	}
	return ""
}

// Detail is the machine-readable half of a refusal: the facts about THIS refusal
// a client branches on, beside the `error` code and the `message`.
//
// VALUES, NOT TEXT: `{"retry_after_ms": 4000}` is a number a client can wait on;
// "4000" it must parse and "retry in about four seconds" it can only show. Lists
// of located problems, a derived hierarchy or a revision id keep their shape.
//
// The keys are the route's own vocabulary; `error` and `message` always win.
type Detail map[string]any

// The two keys the envelope reserves, named so "always wins" holds: every writer
// must mean the same key.
const (
	keyError   = "error"
	keyMessage = "message"
)

// ErrTooLarge is what a body over a route's cap surfaces as: a sentinel rather
// than a *http.MaxBytesError, so callers need not know net/http's detail and
// [Refuse] tells the two failures apart without a second type assertion.
var ErrTooLarge = errors.New("httpjson: body over the limit")

// Write answers with status and body as JSON. The status goes BEFORE the body:
// once any body byte is written a later WriteHeader is a silent no-op that leaves
// the route answering 200 for a failure.
func Write(w http.ResponseWriter, status int, body any) {
	raw, err := json.Marshal(body)
	if err != nil {
		encodeFailed(w, err)
		return
	}
	writeEncoded(w, status, raw)
}

// writeEncoded answers status with raw, a body already encoded as JSON: the one
// place the content type is set, for [Write] and [Immutable]. Its length too,
// so a client has the whole answer once it is flushed, while its handler still
// publishes the call's audit (operator.AnswerFirst).
func writeEncoded(w http.ResponseWriter, status int, raw []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// encodeFailed answers a handler's body that would not marshal with this
// package's own refusal, written by hand (Marshal just failed) and quoted through
// strconv so the envelope stays valid JSON whatever punctuation [codes] carries.
func encodeFailed(w http.ResponseWriter, err error) {
	slog.Error("http_encode_failed", "error", err)
	writeEncoded(w, http.StatusInternalServerError, []byte(`{"`+keyError+`":`+
		strconv.Quote(string(CodeEncodeFailed))+`,"`+keyMessage+`":`+
		strconv.Quote(CodeEncodeFailed.Message())+`}`))
}

// Fail answers with status and the refusal envelope for code, carrying no detail.
func Fail(w http.ResponseWriter, status int, code Code) {
	FailWithFields(w, status, code, nil)
}

// FailWith is [Fail] with a detail whose every value is text. It widens the map
// rather than being a second writer, so the reserved keys and sentence hold for
// both forms.
func FailWith(w http.ResponseWriter, status int, code Code, detail map[string]string) {
	fields := make(Detail, len(detail))
	for k, v := range detail {
		fields[k] = v
	}
	FailWithFields(w, status, code, fields)
}

// FailWithFields is THE refusal writer, under every Fail, so `error` and
// `message` are always present and always win. The caller's map is not written to.
func FailWithFields(w http.ResponseWriter, status int, code Code, detail Detail) {
	Write(w, status, Envelope(code, detail))
}

// Envelope is the refusal body [FailWithFields] writes, as a value: the detail
// with `error` and `message` over it, the message chosen by what the detail says
// where the code's sentence depends on it ([messageFor]).
//
// EXPORTED FOR A RENDERING THAT IS ALSO A FIXTURE (the node gate's refusals, whose
// bodies a golden file pins and the dashboard's suite reads), so the recorded
// bytes are the bytes the route sends. The caller's map is not written to.
func Envelope(code Code, detail Detail) map[string]any {
	body := make(map[string]any, len(detail)+2)
	maps.Copy(body, detail)
	for _, key := range proseKeys {
		if text, ok := body[key].(string); ok {
			body[key] = Sentence(text)
		}
	}
	body[keyError] = string(code)
	if message := messageFor(code, detail); message != "" {
		body[keyMessage] = message
	} else {
		// Not a failure of this request (the code still answers it): logged under
		// a greppable name for whoever adds the missing entry.
		slog.Debug("http_refusal_without_message", "code", string(code))
	}
	return body
}

// The detail keys a person reads on their own line: `detail` says what happened,
// `hint` what to do. The dashboard and CLI print each as a sentence.
const (
	keyDetail = "detail"
	keyHint   = "hint"
)

// proseKeys are the detail keys [Envelope] writes as sentences.
var proseKeys = [...]string{keyDetail, keyHint}

// Sentence is text as a person reads it: first letter capitalised, a full stop
// after it.
//
// ONE PLACE, AT THE BOUNDARY: a Go error stays lowercase with no full stop
// because errors wrap, but the OUTERMOST text in `detail` or `hint` is never
// wrapped again. [Envelope] calls this on both keys, so a handler passes
// err.Error() as it is.
//
// AN IDENTIFIER KEEPS ITS SPELLING: only a plain lowercase word is capitalised,
// not a field name, flag, path, address, quoted value or Go package prefix
// ([goPackages]). Text already ending in `.`, `?` or `!` keeps it, so a second
// call changes nothing.
func Sentence(text string) string {
	s := strings.TrimSpace(text)
	if s == "" {
		return s
	}
	if first, size := utf8.DecodeRuneInString(s); unicode.IsLower(first) && plainWord(s) {
		s = string(unicode.ToUpper(first)) + s[size:]
	}
	if !strings.ContainsRune(".!?", rune(s[len(s)-1])) {
		s += "."
	}
	return s
}

// plainWord reports whether s opens with a word of letters alone (an apostrophe
// within and a clause mark after allowed), which separates prose from an
// identifier. A package name plus a colon is a Go error's prefix, an identifier.
func plainWord(s string) bool {
	word, _, _ := strings.Cut(s, " ")
	if name, prefixed := strings.CutSuffix(word, ":"); prefixed && slices.Contains(goPackages, name) {
		return false
	}
	word = strings.TrimRight(word, ",:;")
	if word == "" {
		return false
	}
	for _, r := range word {
		if !unicode.IsLetter(r) && r != '\'' {
			return false
		}
	}
	return true
}

// BodyReadTimeout bounds how long a client may take to deliver its body: a size
// cap does not stop 25 bytes a minute, which would hold a handler and connection
// slot against a surface an unauthenticated caller reaches. NOT the server's
// ReadTimeout (unset): that covers the exchange from the first header byte, so
// one big enough for a module's archive on a slow link bounds nothing on a small
// one. A deadline taken HERE starts when the handler asks for the body.
//
// THIRTY SECONDS: that archive has at most 32 MiB (pack.MaxArchive), about 9 Mbit/s
// sustained, and a webhook 4.5, far above the trickle cut off.
// ReadHeaderTimeout (10 s) and IdleTimeout (60 s) bound the other phases.
const BodyReadTimeout = 30 * time.Second

// ReadBody reads at most max bytes of a request body, within [BodyReadTimeout].
//
// It reads the WHOLE body even when the request will be refused: a server that
// answers without draining leaves unread bytes in the socket and the client sees
// a connection reset instead of its status, which for a 401 means "retry
// forever" rather than "your signature is wrong".
//
// Over the cap it returns [ErrTooLarge]; anything else is the read's own error,
// a blown deadline included (a body that never arrived and one cut off are the
// same to a caller).
func ReadBody(w http.ResponseWriter, r *http.Request, max int64) ([]byte, error) {
	// http.ErrNotSupported is IGNORED: a ResponseWriter that cannot carry a
	// deadline is a recorder or wrapper, never a real connection, and failing
	// there would break every handler under httptest.
	if err := http.NewResponseController(w).
		SetReadDeadline(time.Now().Add(BodyReadTimeout)); err != nil &&
		!errors.Is(err, http.ErrNotSupported) {
		return nil, err
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, max))
	if err == nil {
		return raw, nil
	}
	var overflow *http.MaxBytesError
	if errors.As(err, &overflow) {
		return nil, ErrTooLarge
	}
	return nil, err
}

// Refuse answers a [ReadBody] failure with the status it deserves: 413 for a
// body over the cap, its own answer for one that brings it ([Answering]), 400 for one
// that could not be read.
func Refuse(w http.ResponseWriter, err error) {
	switch {
	case Answered(w, err):
	case errors.Is(err, ErrTooLarge):
		Fail(w, http.StatusRequestEntityTooLarge, CodeBodyTooLarge)
	default:
		Fail(w, http.StatusBadRequest, CodeUnreadableBody)
	}
}

// Answering is a body's failure that brings the answer of its request: whoever sent it
// was signed out while it was coming in (internal/api/auth).
type Answering interface {
	error
	Answer(w http.ResponseWriter)
}

// Answered writes the answer err brings ([Answering]), and reports whether it brings
// one. For a surface that reads a body without [ReadBody].
func Answered(w http.ResponseWriter, err error) bool {
	var own Answering
	if !errors.As(err, &own) {
		return false
	}
	own.Answer(w)
	return true
}

// EngineHeader is the header every answer the engine's API writes carries, with
// the value [EngineHeaderValue], set once around everything a socket serves
// (`api.servedOn`): routes, refusals, the mux's own 404 and 405, the
// canonical-path refusal and the boot surface's `503 starting`.
//
// IT SAYS WHOSE ANSWER AN ANSWER IS: a proxy's 504, a gateway's 403 or a cache's
// 413 says nothing of what the engine did, and the error envelope cannot tell
// them apart since anything in front can answer JSON with an `error` field. The
// dashboard requires it (dashboard/src/contract/engine.ts, held to these two
// values by `TestTheDashboardKnowsTheEnginesOwnAnswers`).
const EngineHeader = "X-Crewlet-Engine"

// EngineHeaderValue is [EngineHeader]'s one value.
const EngineHeaderValue = "1"

// ReaderHeader names the principal a request is made FOR: the id a dashboard tab
// recorded as who it is read by, sent beside the session cookie. The guard
// refuses a request whose credential resolves to anybody else
// (internal/api/auth's readerMoved), and [Immutable] keys a kept answer on it.
// Here because both read it and this package cannot import the guard. Spelled
// `READER_HEADER` in dashboard/src/contract/identity.ts.
const ReaderHeader = "X-Crewlet-Reader"

// RequestIDHeader is the header a request's id travels in, both ways: every
// listener reads a caller's (or proxy's) and answers one back ([RequestIDs]),
// so a reported answer can be found in the engine's log by its `request_id`.
// Here so the middleware and the CORS policy that lets a browser read it name
// one header.
const RequestIDHeader = "X-Request-Id"

// Marked reports whether an answer's headers carry the engine's mark
// ([EngineHeader]): the test a client applies before reading an answer as the
// engine's, whatever its body says.
func Marked(h http.Header) bool { return h.Get(EngineHeader) == EngineHeaderValue }

// NoActiveRevisionRetry is the Retry-After a `503 no_active_revision` carries:
// the control plane's reconcile poll, since a node without a company takes the
// active revision on its next one, so a client told to come back sooner only
// spends requests on a node that cannot have converged.
//
// THE POLL ITSELF, not a copy of its value: a retune would have left every
// surface telling clients the old cadence.
const NoActiveRevisionRetry = configplane.ReconcileInterval

// NoActiveRevision writes `503 no_active_revision`: a request for something only
// a company can have (a delivery to route, Worklet or Doclet) on a node that has
// not been handed one.
//
// ONE WRITER FOR THE CODE AND ITS HINT, used by the webhook edge, the human write
// surface, the operator's MCP surface and the read surface's native questions, so
// a node with no company answers all alike. The detail says what brings the company.
func NoActiveRevision(w http.ResponseWriter, detail Detail) {
	UnavailableWith(w, CodeNoActiveRevision, RetrySeconds(NoActiveRevisionRetry),
		detail)
}

// NativeHalvesNotUp is the detail every surface over Worklet, Doclet and Chatlet
// answers beside `no_active_revision`: the human write surface, the operator's
// act and MCP surfaces, and the work, page, chat and search questions on both
// transports.
//
// ONE SENTENCE, for [NoActiveRevision]'s reason, NAMING ALL THREE HALVES since
// each is the answer for every one (naming two told a Chatlet verb about halves
// it never asked for, and nothing about its own), IN A PERSON'S WORDS, not the
// engine's bring-up vocabulary.
const NativeHalvesNotUp = "this node isn't running a company yet, so " +
	"Worklet, Doclet and Chatlet aren't up here. The ones the company uses " +
	"start as soon as it's set up, with no restart"

// GitletNeedsRestart is the detail a question about Gitlet is answered with beside
// [CodeNativeBackendNeedsRestart], on both transports.
//
// IN A PERSON'S WORDS, as [NativeHalvesNotUp]: what happened, what brings it (the
// restart) and what serves meanwhile (another node), with no "native runtime",
// which is how the engine describes itself.
const GitletNeedsRestart = "this node was already running when the company turned Gitlet " +
	"on, and it starts Gitlet when it restarts: restart this node, or ask another one"

// ServiceOff is the detail a question about Worklet, Doclet or Chatlet, named by half, is
// answered with where the company does not use it, on both transports: that it is off, and
// that nothing in it is lost.
func ServiceOff(half string) string {
	return half + " is off in this company. Anything in it is kept, and opens again once the " +
		"company turns " + half + " on"
}

// Unavailable writes a 503 carrying a Retry-After, the pair a client needs to
// tell "come back" from "do not come back".
//
// ONE WRITER, because header and envelope must agree: a 503 with no Retry-After
// reads as a node down for good, and one on a non-retryable refusal teaches
// clients to hammer it. Seconds, as the header carries them. The body is
// [FailWithFields]'s. ZERO MEANS NOT RETRYABLE and writes no header: missing
// configuration will not appear after any wait.
func Unavailable(w http.ResponseWriter, code Code, retryAfterSeconds int) {
	UnavailableWith(w, code, retryAfterSeconds, nil)
}

// RetrySeconds is a hint as the whole seconds a `Retry-After` carries: ROUNDED
// UP, so 1.2s is never sent as "come back in one" before the node could be
// there, and zero (not retryable) stays zero, which [Unavailable] writes as no
// header.
//
// ONE CONVERSION for every surface with a duration hint: per-site conversion let
// two round differently (a 1.4s drain estimate went out as 1).
func RetrySeconds(hint time.Duration) int {
	if hint <= 0 {
		return 0
	}
	return int((hint + time.Second - 1) / time.Second)
}

// Throttled writes `429 throttled` carrying the wait left as a Retry-After.
//
// ONE WRITER, for [Unavailable]'s reason: a 429 with no Retry-After makes a
// client retry at once into the same refusal, and a person at a form reads a
// lockout where there is a wait of seconds. ROUNDED UP and never below a second:
// 0.2s sent as 0 sends a client back before the curve could admit it, and zero
// reads as "do not retry", which no curve means.
func Throttled(w http.ResponseWriter, retryAfter time.Duration) {
	ThrottledWith(w, CodeThrottled, retryAfter, nil)
}

// ThrottledWith is [Throttled] for a limit of a surface's own, under its own code
// with a detail (the artifact datastore's write budget). THE SAME ONE WRITER of
// a 429 underneath, so every 429 carries the Retry-After.
func ThrottledWith(w http.ResponseWriter, code Code, retryAfter time.Duration, detail Detail) {
	setRetryAfter(w, retryAfter)
	FailWithFields(w, http.StatusTooManyRequests, code, detail)
}

// StillRunning writes `409 still_running`, carrying the wait before the same
// request is sent again as a Retry-After. ONE WRITER, for [Throttled]'s
// reason: with no wait a client resends at once into the same answer.
func StillRunning(w http.ResponseWriter, retryAfter time.Duration, detail Detail) {
	setRetryAfter(w, retryAfter)
	FailWithFields(w, http.StatusConflict, CodeStillRunning, detail)
}

// setRetryAfter is a wait as the Retry-After a client waits before it asks
// again: ROUNDED UP and never below a second, since zero reads as "do not
// retry", which no wait means.
func setRetryAfter(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(max(RetrySeconds(wait), 1)))
}

// UnavailableWith is [Unavailable] carrying a detail (what could not be read, the
// operation id a retry must reuse, the setting to change).
//
// THE ONLY OTHER WAY a 503 is written, so a route with something to say beside
// the code cannot reach for [FailWithFields] and drop the header.
//
// THE MESSAGE FOLLOWS THE HINT: a code whose sentence invites a wait reads its
// [waitless] sentence under no Retry-After, header and sentence being one answer
// to "should I come back".
func UnavailableWith(w http.ResponseWriter, code Code, retryAfterSeconds int, detail Detail) {
	if retryAfterSeconds > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds))
		FailWithFields(w, http.StatusServiceUnavailable, code, detail)
		return
	}
	body := Envelope(code, detail)
	if said, ok := waitless[code]; ok && detail[keyOutcome] != OutcomeUnknown {
		body[keyMessage] = said
	}
	Write(w, http.StatusServiceUnavailable, body)
}

// waitless are the sentences of codes a caller writes under a derived hint, as
// each reads when it is zero: what happened and that waiting does not change it;
// the detail says what does.
//
// NOT FOR A WRITE WHOSE OUTCOME NOBODY KNOWS ([UnknownOutcome]): it may have
// landed, so "this can't be done" would be false; it keeps the code's own
// sentence, sending the caller to retry the same operation or ask another node.
var waitless = map[Code]string{
	CodeUnavailable: "This can't be done here, and waiting won't change that.",
	CodeIdentityUnavailable: "Can't check who you are here, and waiting won't " +
		"change that.",
	CodeSeatHoldersUnavailable: "Can't check here who holds the seats this " +
		"change removes, so nothing was written. Waiting won't change that.",
}

// OutcomeUnknown is the `outcome` a write nobody on this node can account for
// answers with: the state log's word for its third outcome
// (statelog.OutcomeUnknown), spelled here because this package imports no engine
// machinery beyond the vocabularies its sentences name; a test holds the two equal.
const OutcomeUnknown = "unknown"

// The keys an unknown outcome reserves: they always win over a route's own
// detail, as `error` and `message` do.
const (
	keyOutcome   = "outcome"
	keyOpID      = "op_id"
	keyUnvouched = "unvouched"
)

// UnknownOutcome writes the 503 of a WRITE whose outcome this node cannot
// establish: `outcome: "unknown"` and the `op_id` a retry must send back, and
// `unvouched: true` where this node's operation ledger cannot vouch for it.
//
// A route with no operation id passes none and the key is left out (an empty
// op_id would be sent back; the config surface's detail names the stored
// revision and the node holding it). Not [UnavailableWith] plus a map: a write
// that MAY HAVE LANDED is retried under the same operation, a REFUSED one wrote
// nothing, and per-surface writers drifted (`/iam` said it only in prose). The
// three keys win over a detail. An unvouched unknown was not published, so it
// carries NO Retry-After: clients would poll the one node that cannot answer.
func UnknownOutcome(w http.ResponseWriter, retryAfterSeconds int, opID string,
	unvouched bool, detail Detail) {

	body := make(Detail, len(detail)+3)
	maps.Copy(body, detail)
	body[keyOutcome] = OutcomeUnknown
	delete(body, keyOpID)
	if opID != "" {
		body[keyOpID] = opID
	}
	delete(body, keyUnvouched)
	if unvouched {
		body[keyUnvouched] = true
		retryAfterSeconds = 0
	}
	UnavailableWith(w, CodeUnavailable, retryAfterSeconds, body)
}
