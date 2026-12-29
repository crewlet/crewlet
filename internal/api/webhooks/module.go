package webhooks

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/whsec"
)

// Modules is what the route of the company's modules asks about a connection.
// The zero value is a company with none, and every address is then a 404.
//
// An agent is its handle, empty for what is the company's.
type Modules struct {
	// Definition is the module a connection of this company is made with.
	Definition func(connection string) (*module.Definition, bool)

	// Place is the value of one place (`company.signing_secret`), false for
	// one that has none. An error is a store that could not say, which is
	// never read as "there is no secret".
	Place func(ctx context.Context, connection, agent, place string) (string, bool, error)

	// Keep seals the secret a vendor brought in a handshake, only while none
	// is held, and reports whether it did. An agent nobody has is false.
	Keep func(ctx context.Context, connection, agent, name, value string) (bool, error)

	// Address is the address the vendor was given.
	Address func(connection, agent string) string
}

// webhook is the connection's webhook, and false where nothing is delivered
// to this address: no such connection, a module with no webhook, or one that has
// no address of that kind.
func (m Modules) webhook(connection, agent string) (*module.Webhook, bool) {
	if m.Definition == nil {
		return nil, false
	}
	d, ok := m.Definition(connection)
	if !ok || !d.Webhook.Has(module.AddressOf(agent)) {
		return nil, false
	}
	return d.Webhook, true
}

// moduleDecoy is a secret of the kind p needs, for a delivery to an agent that
// has none, for the reason [decoy] is there. One that could not do the
// check would be refused sooner than a wrong signature, and so be told apart.
func moduleDecoy(p module.Proof) string {
	if p.Kind == module.ProofStandard {
		return standardDecoy()
	}
	return decoy()
}

// decoy is the key a delivery to a seat with no secret of its own is checked
// against, so the refusal costs what a wrong signature on a real seat costs.
//
// RANDOM PER PROCESS, and never a constant in the source, although the answer
// it produces is discarded either way: this repository is public, and a
// published key that a refactor one day stopped discarding would be a key
// anybody could sign an accepted delivery with.
//
//nolint:gochecknoglobals // a value computed once, not state
var decoy = sync.OnceValue(rand.Text)

//nolint:gochecknoglobals // a value computed once, not state
var standardDecoy = sync.OnceValue(func() string {
	s, err := whsec.Mint()
	if err != nil {
		return "" // Mint fails only without randomness, and every check then refuses.
	}
	return s
})

// module is the one route of every module, for the company's address and for
// one agent's. It names no app: the module's file says what an app does its own
// way.
//
// A delivery is decoded before it is proven only where the file has a handshake
// that is answered unsigned, and nothing of it is kept or shown unless it is
// proven.
func (r *Receiver) module(w http.ResponseWriter, req *http.Request) {
	connection, agent := req.PathValue("connection"), req.PathValue("agent")
	raw, ok := r.body(w, req)
	if !ok {
		return
	}
	// Before the connection is looked for: a node with no revision knows no
	// connection, and a 404 would have the vendor drop what it should retry.
	if !r.serving(w, connection, "module") {
		return
	}
	hook, ok := r.modules.webhook(connection, agent)
	if !ok {
		httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeNotFound,
			map[string]string{"detail": "no connection of this company takes deliveries at this address"})
		return
	}
	d := deliver.Delivery{
		Body: raw, Header: req.Header, Query: req.URL.Query(),
		Address: r.modules.Address(connection, agent),
	}

	// A GET ONLY EVER TRIES THE ADDRESS. It has no body, so what it carries
	// is in its query, and it is no event whatever that says.
	get := req.Method != http.MethodPost
	var doc module.Doc
	read := func() bool {
		if get {
			doc = d.Bare(hook.Proof)
			return true
		}
		var err error
		if doc, err = d.Doc(hook.Proof); err != nil {
			httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidBody, map[string]string{"detail": err.Error()})
			return false
		}
		return true
	}

	unsigned := deliver.TriesUnsigned(hook)
	if unsigned {
		if !read() {
			return
		}
		if answered := r.handshake(w, req, hook, doc, false); answered {
			return
		}
	}
	v, ok := r.prove(w, req, hook, d)
	if !ok {
		return
	}
	if !unsigned && !read() {
		return
	}
	if answered := r.handshake(w, req, hook, doc, true); answered {
		return
	}
	if get {
		httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeNotFound,
			map[string]string{"detail": "a GET is answered only where it tries the address"})
		return
	}

	key := deliver.ID(hook, doc)
	if key == "" {
		key = bodyKey(raw)
	}
	body, _ := doc.Body.(map[string]any) // nil for a list, which travels as its bytes
	public := d.Public(hook.Proof)
	r.accept(w, req, v, delivery{
		source:  connection,
		label:   "webhook:" + connection,
		summary: moduleSummary(hook, doc),
		body:    body,
		raw:     raw,
		handle:  agent,
		key:     key,
		headers: safeHeaders(public.Header),
		query:   firstOfEach(public.Query),
		// Its vendor is asked to send it again for days ([module.Missed]).
		remember: hook.Missed != nil,
		givesUp:  hook.GivesUp != nil,
	})
}

// prove is the gate the whole package rests on, by a module's file, with three
// answers: 503 with nothing to check against or something that cannot check, 401
// for a delivery that is not proven.
//
//nolint:unparam // a verified has one value; that a caller holds one is what it says
func (r *Receiver) prove(w http.ResponseWriter, req *http.Request, hook *module.Webhook, d deliver.Delivery) (verified, bool) {
	ctx := req.Context()
	connection, agent := req.PathValue("connection"), req.PathValue("agent")
	secret, held, err := r.modules.Place(ctx, connection, agent, hook.Proof.Secret[module.AddressOf(agent)])
	if err != nil {
		log.ErrorContext(ctx, "webhook_secret_unread", "source", connection, "handle", agent, "error", err,
			"detail", "the secret this delivery is checked with could not be read; answering 503 so the sender retries")
		httpjson.Unavailable(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(BrokerRetryAfter))
		return verified{}, false
	}
	if !held || secret == "" {
		if agent == "" {
			noSecret(w, connection)
			return verified{}, false
		}
		// AN AGENT WITH NO SECRET HERE IS ANSWERED AS A WRONG SIGNATURE, and
		// after the same work: any other answer would be a roster of whom this
		// company has connected.
		_ = deliver.Verify(hook.Proof, d, moduleDecoy(hook.Proof), r.now())
		log.WarnContext(ctx, "module_webhook_unknown_agent", "source", connection, "handle", agent,
			"detail", "no agent by this handle has a secret for this connection; refused as an invalid signature")
		httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeInvalidSignature)
		return verified{}, false
	}
	switch err := deliver.Verify(hook.Proof, d, secret, r.now()); {
	case err == nil:
		return verified{}, true
	case errors.Is(err, deliver.ErrUnusableSecret):
		log.ErrorContext(ctx, "webhook_secret_unusable", "source", connection, "handle", agent, "error", err,
			"detail", "answering 503 so the sender retries until a secret that can check a delivery is set")
		unusableSecret(w)
	default:
		log.WarnContext(ctx, "webhook_signature_invalid", "source", connection, "handle", agent, "reason", err)
		httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeInvalidSignature)
	}
	return verified{}, false
}

// handshake answers a delivery that only tries the address, and reports
// whether it wrote an answer.
//
// A SECRET IT BRINGS IS SEALED BEFORE IT IS ANSWERED: the vendor signs with it
// from the moment it hears back, and an answer sent first could be followed by
// a seal that fails. One that another request sealed in between is not
// answered here, and the delivery has to be proven.
func (r *Receiver) handshake(w http.ResponseWriter, req *http.Request, hook *module.Webhook, doc module.Doc, proven bool) bool {
	ctx := req.Context()
	connection, agent := req.PathValue("connection"), req.PathValue("agent")
	unavailable := func(err error) bool {
		log.ErrorContext(ctx, "webhook_handshake_unsealed", "source", connection, "handle", agent, "error", err,
			"detail", "the secret the vendor brought could not be sealed; answering 503 so it tries again")
		httpjson.Unavailable(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(BrokerRetryAfter))
		return true
	}
	scope := "company."
	if agent != "" {
		scope = "agent."
	}
	var unread error
	reply, ok := deliver.Handshake(hook, doc, proven, func(name string) bool {
		_, held, err := r.modules.Place(ctx, connection, agent, scope+name)
		unread = errors.Join(unread, err)
		// What cannot be read may be held, and is never replaced.
		return held || err != nil
	})
	switch {
	case !ok && unread != nil:
		return unavailable(unread)
	case !ok:
		return false
	}
	if reply.Keep != "" {
		kept, err := r.modules.Keep(ctx, connection, agent, reply.Keep, reply.Value)
		if err != nil {
			return unavailable(err)
		}
		if !kept {
			return false
		}
	}
	log.InfoContext(ctx, "webhook_handshake_answered", "source", connection, "handle", agent,
		"proven", proven, "kept", reply.Keep)
	switch {
	case reply.Header != "":
		w.Header().Set(reply.Header, reply.Value)
		w.WriteHeader(http.StatusOK)
		return true
	case reply.Text:
		// AS TEXT AND NOTHING ELSE. It is whatever the request said, sent
		// back from this company's own host: read as a page, a link with a
		// script in it would run there.
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, reply.Value) // Nobody is left to tell.
		return true
	}
	accepted(w, map[string]string{reply.Key: reply.Value})
	return true
}

// firstOfEach is a query with one value a name, as a module's file reads one.
// Names keep their case, which a query's differ by.
func firstOfEach(q url.Values) map[string]string {
	out := make(map[string]string, len(q))
	for name := range q {
		out[name] = q.Get(name)
	}
	return out
}

// maxSummaryTitle keeps a delivery's line to a line. A title is a stranger's
// words, and a whole paragraph of them would push the feed away.
const maxSummaryTitle = 120

// moduleSummary is the delivery's line in the feed: what happened in the
// module's words, and the thing's own title.
func moduleSummary(hook *module.Webhook, doc module.Doc) string {
	reading, ok := deliver.Read(hook, doc)
	if !ok {
		return "None of the events this module reads"
	}
	title := strings.Join(strings.Fields(reading.Title), " ")
	if utf8.RuneCountInString(title) > maxSummaryTitle {
		title = string([]rune(title)[:maxSummaryTitle-1]) + "…"
	}
	if title == "" {
		return reading.Event.Did
	}
	return reading.Event.Did + ": " + title
}
