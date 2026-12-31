// Package webhooks is the API's inbound edge: the endpoints external systems
// POST to, and the provider credential each one is authenticated by.
//
// THESE ROUTES ARE EXEMPT FROM THE API'S BEARER TOKEN, which is why a delivery's
// provider credential is verified BEFORE it is recorded, broadcast or
// republished. That ordering is the whole security property: an unverified
// delivery that reached the queue would wake any seat it named, and one written
// first would fan a stranger's words out to every connected dashboard. The check
// is structural: accept takes a [verified], and only [Receiver.prove] mints one.
//
// NO APP HAS A ROUTE OF ITS OWN: a delivery arrives at its connection's address,
// and the module that the connection is made with says how it is proven and read
// (module.go).
//
// A CONNECTION WITH NOTHING TO VERIFY WITH ANSWERS 503, NEVER 200 AND NEVER 4xx.
// A 4xx tells the sender its request was malformed and should be discarded — and
// the request is fine; what is missing is on this side. 503 with Retry-After is
// the honest answer: nothing crashed, this node cannot serve this delivery yet,
// and the delivery waits at the provider until somebody sets the secret. A
// signature that does not MATCH is the other case entirely and stays 401.
//
// The MCP sign-in callback and the engine's client metadata document live here
// too; mcp_oauth.go says what the callback trusts.
package webhooks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/redeliver"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/tracing"
)

var log = logging.Get("api.webhooks")

// The Retry-After values, each the cadence of the thing the sender is actually
// waiting on — which is why there is more than one. A node with no active
// company revision asks for the control plane's reconcile poll, through
// [httpjson.NoActiveRevision], the one writer every surface answers that
// condition with.
const (
	// NoSecretRetryAfter is what a route with no secret asks for.
	// Deliberately much longer: the unconfigured case resolves itself on
	// the next poll, this one waits on a human editing config, and a
	// sender hammering every poll in the meantime buys nothing.
	NoSecretRetryAfter = 5 * time.Minute

	// BrokerRetryAfter is what a VERIFIED delivery the broker would not
	// take asks for: the broker's own minimum election timeout, the hint
	// every state-log surface gives for a broker it cannot reach
	// ([statelog.ElectionRetryHint]). A publish the broker refused is
	// waiting on the client's reconnection or on an election, and a hint
	// shorter than the election sends the retry back before anything can
	// have changed. It borrowed the no-revision hint before, whose reason is
	// a config poll that has nothing to do with a broker.
	BrokerRetryAfter = statelog.ElectionRetryHint
)

// verified is proof that a delivery authenticated.
//
// Only [Receiver.prove] mints one and [Receiver.accept] requires one, so a
// handler cannot reach the event store or the queue without having checked a
// provider credential first. The compiler holds an ordering that would
// otherwise be a convention.
//
// IT CARRIES WHERE THE DELIVERY IS FILED: the connection and the agent whose
// secret checked it. A [delivery] names neither, so one can't be filed under
// another connection, or for another agent, than it was proven for.
type verified struct {
	// source is the connection whose secret checked it.
	source string

	// handle is the agent whose own secret did, empty for the company's.
	handle string
}

// label is the event type the dashboard files a delivery under.
func (v verified) label() string { return "webhook:" + v.source }

// Options wire the receiver.
//
// Publisher, Claims, Configured and SettingsAt are REQUIRED, and [New] refuses a
// missing one by name. The API mounts this beside
// an engine that supplies every one, so a nil is a wiring mistake, and a
// receiver that quietly did less around it (refusing every delivery, recording
// none, deduplicating nothing, reading as configured) would hide the mistake
// until a duplicate turn or an empty feed gave it away.
type Options struct {
	// Publisher republishes an accepted delivery for the transports — the
	// wake — and publishes its record, [types.InboundDelivery], which the
	// node's publish listener files as the delivery's row and every node's
	// live projection hears. A record that fails to publish is logged and
	// does not fail the delivery.
	Publisher queue.Publisher

	// OAuthSignIns finishes a sign-in of the company's OAuth grants (an
	// MCP server's, an integration's) and publishes the engine's client
	// metadata document (mcp_oauth.go). Nil answers the callback 501 and the
	// document 404.
	OAuthSignIns OAuthSignIns

	// Dashboard is where a person reaches this deployment (api.external_url),
	// which the page they land on after a sign-in links back to. Without it
	// that page has no link.
	Dashboard string

	// Claims is the FLEET-WIDE dedupe.
	//
	// It is coordination state rather than store state because a
	// third-party app retrying a delivery reaches whichever ingress node
	// the load balancer picks: a claim only one node could see suppressed
	// nothing, and the same push woke the same seat twice. A registry that
	// cannot answer fails open; see [Receiver.claim].
	Claims coord.Claims

	// Deliveries is the fleet's long memory of the deliveries it took of a
	// vendor that is asked to send one again, by the vendor's id
	// ([redeliver.DeliveryKey]): a redelivery keeps its id for days, far past
	// a claim. Nil keeps the claim alone (ADR-0193).
	Deliveries DeliveryMemory

	// Configured reports whether a company revision is active here. An
	// unconfigured node cannot have the secrets a delivery is verified
	// with, so it answers 503 and the provider retries.
	Configured func() bool

	// SettingsAt is when the settings this node runs were activated, zero
	// where no activation named them. Every accepted delivery carries it
	// (types.RawWebhook.SettingsAt).
	SettingsAt func() time.Time

	// Now is injectable so a test can pin the replay windows.
	Now func() time.Time

	// Modules answers for the company's modules, whose deliveries arrive at
	// `/webhooks/{connection}`. The zero value is a company with none; one
	// that has a Definition has the rest, or [New] refuses it.
	Modules Modules
}

// Receiver serves the inbound edge.
type Receiver struct {
	publisher  queue.Publisher
	claims     coord.Claims
	configured func() bool
	settingsAt func() time.Time
	now        func() time.Time
	modules    Modules

	oauthSignIns OAuthSignIns
	dashboard    string

	// memory is [Options.Deliveries]; noted is when this process last
	// remembered that each address took one ([Receiver.noteAddress]).
	memory  DeliveryMemory
	notedMu sync.Mutex
	noted   map[string]time.Time
}

// New assembles the receiver, or refuses a missing required dependency by
// name. See [Options].
func New(opts Options) (*Receiver, error) {
	var missing []string
	for _, field := range []struct {
		name   string
		absent bool
	}{
		{"Publisher", opts.Publisher == nil},
		{"Claims", opts.Claims == nil},
		{"Configured", opts.Configured == nil},
		{"SettingsAt", opts.SettingsAt == nil},
		{"Modules.Place", opts.Modules.Definition != nil && opts.Modules.Place == nil},
		{"Modules.Keep", opts.Modules.Definition != nil && opts.Modules.Keep == nil},
		{"Modules.Address", opts.Modules.Definition != nil && opts.Modules.Address == nil},
	} {
		if field.absent {
			missing = append(missing, "Options."+field.name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("webhooks: %s required: the receiver is mounted "+
			"beside the engine, which supplies every one of them",
			strings.Join(missing, ", "))
	}
	r := &Receiver{
		publisher: opts.Publisher,

		oauthSignIns: opts.OAuthSignIns,
		dashboard:    opts.Dashboard,
		claims:       opts.Claims,
		memory:       opts.Deliveries,
		noted:        map[string]time.Time{},
		configured:   opts.Configured,
		settingsAt:   opts.SettingsAt,
		now:          opts.Now,
		modules:      opts.Modules,
	}
	if r.now == nil {
		r.now = func() time.Time { return time.Now().UTC() }
	}
	return r, nil
}

// Routes registers every inbound endpoint on the API's mux.
//
// Registered on the caller's mux rather than served from an inner one, so the
// auth middleware that exempts /webhooks/ wraps these exactly as it wraps
// everything else — a nested handler would put the exemption and the routes in
// two places that have to agree.
func (r *Receiver) Routes(mux httpjson.Router) {
	// The built-in addresses, on the caller's mux and by themselves, for a
	// request at one of their names that none of them takes.
	builtIn, names := http.NewServeMux(), map[string]bool{}
	handle := func(pattern string, h http.HandlerFunc) {
		mux.HandleFunc(pattern, h)
		builtIn.HandleFunc(pattern, h)
		names[strings.Split(pattern, "/")[2]] = true
	}
	handle("GET /webhooks/mcp-oauth", r.mcpOAuthLanding)
	handle("GET /webhooks/mcp-oauth/client-metadata.json", r.mcpClientMetadata)
	// THE COMPANY'S MODULES, at every name nothing above has. The mux takes the
	// more exact pattern, but a POST at a built-in's GET address would still
	// land here: it is answered by the built-ins alone, a 405, so a connection
	// of that name gets nothing through either method.
	own := httpjson.Mux(builtIn)
	module := func(w http.ResponseWriter, req *http.Request) {
		if names[req.PathValue("connection")] {
			own.ServeHTTP(w, req)
			return
		}
		r.module(w, req)
	}
	mux.HandleFunc("POST /webhooks/{connection}", module)
	mux.HandleFunc("POST /webhooks/{connection}/{agent}", module)
	mux.HandleFunc("GET /webhooks/{connection}", module)
	mux.HandleFunc("GET /webhooks/{connection}/{agent}", module)
}

// --- the shared pipeline ---------------------------------------------------

// serving answers 503 when no company revision is active here.
//
// FIRST, before the signature check, and deliberately so. A node with no
// revision has no secrets either, so verifying first would answer every
// delivery with the no-secret 503 and its five-minute Retry-After — telling a
// sender to wait out a human edit when what it is actually waiting for is a
// reconcile poll fifteen seconds away. Nothing is persisted by answering here,
// so the verify-before-persistence rule is untouched.
func (r *Receiver) serving(w http.ResponseWriter, source, event string) bool {
	if r.configured() {
		return true
	}
	log.Warn("webhook_rejected_unconfigured", "source", source, "event", event,
		"detail", "no company revision is active on this node, so the delivery "+
			"cannot be routed; answering 503 so the sender retries rather than discards it")
	httpjson.NoActiveRevision(w, httpjson.Detail{
		"detail": "a node that missed an activation takes the active revision " +
			"on its next reconcile poll, and the sender's retry lands once it " +
			"has; a deployment that never imported one needs " +
			"`crewlet config import`",
	})
	return false
}

// delivery is one accepted webhook, in the one shape every record of it comes
// from — the queue envelope, the stored row and the live push. Building three
// shapes from three readings of the payload is how a feed row ends up
// describing a different event from the one that woke the agent.
//
// Whose it is stands in what proved it ([verified]), and [filed] is the two.
type delivery struct {
	summary string

	// raw is what the provider SENT, one JSON value to its last byte ([deliver.Delivery.Doc]).
	raw []byte

	// key is the provider's own delivery id, empty when it sends none.
	key string

	// remember is a vendor that redelivers under key for days, so a taken
	// delivery is remembered past its claim ([Options.Deliveries]).
	remember bool

	// givesUp is an app that stops sending once its deliveries fail for long
	// enough, so when this address last took one is remembered
	// ([Receiver.noteAddress]).
	givesUp bool

	// headers are the request's, credential-bearing ones redacted.
	headers map[string]string

	// query is what the address carried beyond the path, without the value
	// that proves the delivery. Only a module's file reads one.
	query map[string]string
}

// filed is a delivery under the connection and the agent it was proven for,
// which only [Receiver.accept] puts together.
type filed struct {
	verified
	delivery
}

// accept claims, republishes, records and answers one verified delivery.
//
// THE ORDER IS THE POINT. The claim comes first, so two concurrent retries
// cannot both wake the seat. The republish comes next, the only step that has
// to happen: a delivery on the queue is worked even if this process dies next.
// The store row and live push come last, best effort: observability must not
// swallow a wake.
//
// A failed republish RELEASES the claim and answers 503, so the retry finds the
// delivery unclaimed. Recording first would leave a feed row for a webhook the
// agent never heard about, and a retry refused by the claim.
func (r *Receiver) accept(w http.ResponseWriter, req *http.Request, v verified, taken delivery) {
	d := filed{v, taken}
	ctx := req.Context()
	if r.remembered(ctx, d) {
		duplicate(w, d)
		return
	}
	if !r.claim(ctx, d) {
		// A CLAIM IS NOT A RECORD: one nobody remembers yet is in flight, or
		// its node stopped before it published, so the vendor is asked to
		// try again rather than told the delivery was taken.
		if r.remembers(d) && !r.remembered(ctx, d) {
			log.InfoContext(req.Context(), "webhook_delivery_in_flight", "source", d.source, "key", d.key)
			httpjson.UnavailableWith(w, httpjson.CodeUnavailable,
				httpjson.RetrySeconds(coord.ClaimTTL), httpjson.Detail{
					"detail": "another request is handling this delivery",
				})
			return
		}
		duplicate(w, d)
		return
	}

	// THE TRACE A WEBHOOK STARTS, and the root of almost every trace this
	// engine produces: a delivery arrives, wakes a seat, and everything the
	// turn does hangs beneath it.
	//
	// A span rather than a bare minted id, so the arrival itself has a
	// duration and a name at the collector rather than being an id that
	// appears from nowhere. No third-party app Crewlet serves sends W3C traceparent
	// today, but the propagator is installed and an inbound one is honoured
	// if it ever is — which costs nothing and is what makes a delivery
	// forwarded through an operator's own gateway join their trace.
	ctx, span := tracing.Start(
		otel.GetTextMapPropagator().Extract(ctx, propagation.HeaderCarrier(req.Header)),
		"api.webhooks", "webhook.receive",
		attribute.String("crewlet.source", d.source),
		attribute.String("crewlet.seat", d.handle))
	defer span.End()

	trace := tracing.TraceOf(ctx)
	ev := events.New(types.RawWebhook{
		Headers:    d.headers,
		Query:      d.query,
		BodyRaw:    d.raw,
		Handle:     d.handle,
		SettingsAt: r.settingsAt(),
	}, trace)
	ev.Source = d.source

	if err := r.publisher.Publish(ctx, topics.NotificationsInbound, ev); err != nil {
		r.release(ctx, d)
		// TWO FAILURES, AND ONLY ONE OF THEM IS WORTH RETRYING. A broker
		// that is down comes back, so the provider should try again; a
		// delivery that does not fit on the wire will not fit on the
		// next attempt either, and answering it as an outage asks the
		// provider to repeat a request that cannot ever succeed —
		// claiming and releasing on every pass, forever, with nothing in
		// the loop reporting a size.
		//
		// The size is logged because it is the only place it appears: the
		// body passed the reader's own cap, and what made it too big
		// happened during encoding.
		if errors.Is(err, queue.ErrTooLarge) {
			log.WarnContext(req.Context(), "webhook_event_too_large", "source", d.source,
				"body_bytes", len(d.raw), "error", err,
				"detail", "the delivery was verified and is too large to publish; "+
					"refused permanently so the provider does not retry it")
			httpjson.FailWith(w, http.StatusRequestEntityTooLarge, httpjson.CodeBodyTooLarge,
				map[string]string{"detail": "too large to queue"})
			return
		}
		log.ErrorContext(req.Context(), "webhook_publish_failed", "source", d.source,
			"error", err, "detail", "the delivery was verified and could not be "+
				"queued; releasing its claim so the provider's retry is not refused")
		httpjson.UnavailableWith(w, httpjson.CodeUnavailable,
			httpjson.RetrySeconds(BrokerRetryAfter), httpjson.Detail{
				"detail": "the delivery was verified and could not be queued",
			})
		return
	}

	r.remember(ctx, d)
	r.noteAddress(ctx, d)
	log.InfoContext(req.Context(), "webhook_received", "source", d.source,
		"event", d.label(), "handle", d.handle)
	r.record(ctx, d)
	accepted(w, map[string]string{"status": "ok"})
}

// duplicate answers a delivery the fleet already took.
func duplicate(w http.ResponseWriter, d filed) {
	log.Debug("webhook_delivery_duplicate", "source", d.source, "key", d.key)
	accepted(w, map[string]string{"status": "duplicate"})
}

// claim reports whether this caller may handle the delivery.
//
// FAILS OPEN in both directions: a delivery with no key, or a store that
// cannot be reached, yields true. A duplicate is recoverable noise (the
// completion ledger collapses the turn), while a delivery dropped because the
// store blinked is a message nobody ever answers.
func (r *Receiver) claim(ctx context.Context, d filed) bool {
	if d.key == "" {
		return true
	}
	// THE CLAIM CARRIES ITS OWN DEADLINE, [coord.ClaimTTL], under the
	// bucket's ceiling: see [coord.Claims].
	won, err := r.claims.Claim(ctx, claimKey(d), coord.ClaimTTL)
	if err != nil {
		log.WarnContext(ctx, "delivery_dedupe_unavailable", "source", d.source, "error", err,
			"detail", "handling the delivery, which may duplicate one a peer took")
		return true
	}
	return won
}

func (r *Receiver) release(ctx context.Context, d filed) {
	if d.key == "" {
		return
	}
	// context.WithoutCancel: the request context is already being torn
	// down on this path, and a release that skipped because the client
	// hung up would leave the claim standing for the whole TTL — which is
	// precisely the delivery this is trying to save.
	if err := r.claims.Release(context.WithoutCancel(ctx), claimKey(d)); err != nil {
		log.WarnContext(ctx, "delivery_release_failed", "source", d.source, "key", d.key, "error", err,
			"detail", "the provider's retry of this delivery will be refused until the claim expires")
	}
}

// claimKey is the fleet-wide identity of one delivery.
//
// The SOURCE is in it, so two third-party apps that happen to mint the same delivery
// id do not suppress each other — a UUID from one and a sequence number from
// another collide far more easily than either third-party app's own ids do. And so
// is the agent whose own address it came to ([redeliver.DeliveryKey]).
func claimKey(d filed) string {
	return redeliver.DeliveryKey(d.source, d.handle, d.key)
}

// record publishes the delivery's record, best effort: it runs after the wake
// is safely queued, and cannot fail the delivery.
//
// PUBLISHED, NOT APPENDED, though this node holds the store it would land in
// (the API runs only on a node with `data`): a published record is filed by
// internal/observe under its label, with the provider's bytes, one rule for
// what a delivery row is. Publishing is also what puts the delivery on EVERY
// node's live projection rather than only on the one that took it, which a
// direct ingest into this node's stream could not.
func (r *Receiver) record(ctx context.Context, d filed) {
	// WithoutCancel: the wake is already queued, so the record is owed
	// whatever the client does next. A caller that hangs up the instant it
	// is answered would otherwise cancel the publish and leave the delivery
	// invisible in the feed — work happening with no record of why.
	ctx = context.WithoutCancel(ctx)
	row := deliveryRecord(d)
	publish := func() error {
		ev := events.New(row, tracing.TraceOf(ctx))
		ev.Source = d.source
		return r.publisher.Publish(ctx, topics.Event(ev.Type), ev)
	}
	err := publish()
	if errors.Is(err, queue.ErrTooLarge) {
		// THE ROW STILL SAYS THAT IT CAME. A row's payload is JSON, which writes `<`, `>`
		// and `&` in six bytes each, so one whose wake fits may not fit here.
		log.WarnContext(ctx, "webhook_payload_unrecorded", "source", d.source,
			"event", d.label(), "body_bytes", len(d.raw), "error", err,
			"detail", "the delivery was queued and will wake its seat; its row in the "+
				"event log stands without the payload, which is too large for one")
		row.Body = nil
		row.Text += fmt.Sprintf(" (its payload of %s is left out, too large for a row of the event log)",
			textcut.Size(len(d.raw)))
		err = publish()
	}
	if err != nil {
		log.WarnContext(ctx, "webhook_delivery_unrecorded", "source", d.source,
			"event", d.label(), "error", err,
			"detail", "the delivery was queued and will wake its seat; only its "+
				"row on the integrations screen and in the event log is missing")
	}
}

// deliveryRecord is one delivery's record.
//
// WHO IT WAS FOR is a tag on the row, since a listing returns the row and not
// the payload. `recipient` is a tag the event store resolves to a seat's agent
// id and indexes as a PARTY, so `events?agent=<handle>` returns what reached
// that seat from outside. The HANDLE travels; the store maps it to the id.
//
// THE BODY is the provider's exact bytes.
func deliveryRecord(d filed) types.InboundDelivery {
	return types.InboundDelivery{
		Label: d.label(), Text: d.summary,
		Recipient: d.handle,
		// The PROVIDER'S own delivery id, which is what an operator has
		// in front of them in the provider's console when they come here
		// asking what this engine did with it. Empty for the providers
		// that send none — a body hash is this edge's dedupe key, not
		// the provider's identity for anything.
		DeliveryKey: providerKey(d.delivery),
		Body:        d.raw,
	}
}

// bodyKeyPrefix marks a dedupe key this edge derived from a body's bytes.
const bodyKeyPrefix = "body:"

// providerKey is the provider's own id for a delivery, or "" when it sent none.
//
// NOT the dedupe key whenever that is a hash of the body ([bodyKey]), which this
// edge claims for a provider that sends no id: tagged as the provider's own, it
// would draw under "Provider id" on the deliveries panel, beside a dash that
// exists precisely to say "this provider sent no delivery id".
func providerKey(d delivery) string {
	if strings.HasPrefix(d.key, bodyKeyPrefix) {
		return ""
	}
	return d.key
}

// --- request plumbing ------------------------------------------------------

// sensitiveHeader reports a header, by its lower-case name, whose value is
// redacted before a delivery's headers travel: they are persisted to the event
// store and rendered on the dashboard, so a SECRET there is readable by everyone
// who can read an event and impossible to un-write.
//
// BY THE NAME'S LAST WORD, no list of the vendors' own: a sender that can send a
// shared token verbatim does so whether or not its route checks it.
//
// SIGNATURE headers are deliberately NOT redacted: a signature is an HMAC
// OUTPUT, not a key, and it is the evidence an operator needs to tell "the
// provider did not sign this" from "signed it with the wrong key".
func sensitiveHeader(name string) bool {
	switch name {
	case "authorization", "cookie", "proxy-authorization":
		return true
	}
	return strings.HasSuffix(name, "-token") || strings.HasSuffix(name, "-secret")
}

// safeHeaders flattens the request's headers, lowercased, with the
// credential-bearing ones redacted.
func safeHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for key, values := range h {
		name := strings.ToLower(key)
		if sensitiveHeader(name) {
			out[name] = "REDACTED"
			continue
		}
		// Joined rather than first-wins: a repeated header is unusual and
		// dropping half of it silently would make the delivery a
		// transport re-verifies differ from the one that arrived.
		out[name] = strings.Join(values, ", ")
	}
	return out
}

// body reads and bounds the request body, answering the refusal itself.
func (r *Receiver) body(w http.ResponseWriter, req *http.Request) ([]byte, bool) {
	raw, err := readBody(w, req)
	if err == nil {
		return raw, true
	}
	if errors.Is(err, errBodyTooLarge) {
		log.WarnContext(req.Context(), "webhook_body_too_large", "path", req.URL.Path, "limit", MaxBodyBytes)
		httpjson.Fail(w, http.StatusRequestEntityTooLarge, httpjson.CodeBodyTooLarge)
		return nil, false
	}
	// A read that failed part way is a client that hung up or a socket
	// that broke. There is nothing to verify and nobody left to tell, but
	// the status still has to be written or the handler returns 200.
	//
	// The vocabulary's code rather than a phrase: this answered
	// `"unreadable body"` and `"invalid JSON"` below, two codes with spaces
	// in them that no client could have found in the vocabulary it
	// branches on, and with no sentence for a person.
	log.WarnContext(req.Context(), "webhook_body_unreadable", "path", req.URL.Path, "error", err)
	httpjson.Fail(w, http.StatusBadRequest, httpjson.CodeUnreadableBody)
	return nil, false
}

// accepted answers 200 with body: a delivery taken, deduplicated or knowingly
// ignored, or a module's handshake answered. It is the only answer this package
// writes by hand, and it takes no status because a refusal is never written
// through it — every one goes through [httpjson.Fail] or
// [httpjson.Unavailable], so it is the engine's one envelope and a 503 always
// says when to come back.
func accepted(w http.ResponseWriter, body any) {
	httpjson.Write(w, http.StatusOK, body)
}

// unusableSecret answers a route whose configured secret cannot do the check
// it is for — a shared token too weak to be the authentication, a signing key
// in a form the provider never signs with. The caller has already logged which.
//
// ITS OWN CODE, not the absent-secret one. The status is the same because the
// truth is the same — this route cannot check a delivery — but the two are
// different misconfigurations with different fixes, and a person reading the
// body should not have to guess which they hit: told no secret is set, an
// operator goes looking for a value they can already see.
func unusableSecret(w http.ResponseWriter) {
	httpjson.Unavailable(w, httpjson.CodeUnusableWebhookSecret,
		httpjson.RetrySeconds(NoSecretRetryAfter))
}

// noSecret is the answer when a route has no secret to verify against.
func noSecret(w http.ResponseWriter, source string) {
	log.Error("webhook_no_secret_configured", "source", source,
		"detail", "this route verifies a provider credential and has none to check "+
			"against, so it cannot accept deliveries; answering 503 so the sender "+
			"retries rather than discards them. Set the integration's secret to clear it")
	httpjson.Unavailable(w, httpjson.CodeNoWebhookSecret,
		httpjson.RetrySeconds(NoSecretRetryAfter))
}

// bodyKey is the delivery identity of a third-party app that sends none.
//
// Payloads are byte-identical across retries and differ for distinct events, so
// byte identity IS delivery identity.
//
// A hash of the WHOLE body, not derived coordinates: every field left out of a
// coordinate set lets two DIFFERENT events collapse into one, a message nobody
// answers. The hash's failure is the safe one (a re-serialized redelivery is
// not collapsed) and it needs no knowledge of the provider.
func bodyKey(raw []byte) string {
	// Prefixed so a hash is never mistaken for the provider's own id —
	// see [providerKey].
	if len(raw) == 0 {
		// NOT a key. An empty body is the same for every delivery, and
		// keying on it would claim the first one and refuse every other
		// delivery from that third-party app for the whole TTL.
		return ""
	}
	sum := sha256.Sum256(raw)
	return bodyKeyPrefix + hex.EncodeToString(sum[:])
}
