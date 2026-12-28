package webhooks

import (
	"net/http"
	"strings"
)

// The endpoints. Each is the same five steps — read, answer readiness,
// AUTHENTICATE, parse, accept — differing in credential and event name. Written
// out, not table-driven: what varies is the part worth reading.
//
// # Nothing unverified is decoded
//
// The raw body is buffered before the gate (the signature is over it), bounded
// by MaxBodyBytes. Parsing first would hand an unauthenticated caller a JSON
// unmarshal and a map several times the size of what they sent.
//
// Forge parses first and must: it reads `eventType` for readiness.

func (r *Receiver) jira(w http.ResponseWriter, req *http.Request) {
	raw, ok := r.body(w, req)
	if !ok {
		return
	}
	if !r.serving(w, "jira", "") {
		return
	}
	v, ok := r.authenticate(w, "jira", r.secrets().Jira,
		req.Header.Get("X-Hub-Signature"), raw, signed(verifyAtlassian))
	if !ok {
		return
	}
	body, ok := parseBody(w, raw)
	if !ok {
		return
	}
	event := orElse(str(body, "webhookEvent"), "unknown")
	r.accept(w, req, v, delivery{
		source:  "jira",
		label:   "webhook:" + event,
		summary: jiraSummary(body),
		body:    body,
		raw:     raw,
		// Jira sends a stable per-delivery identifier on both
		// deployments, and it is the same across its own retries — which
		// is what makes it a dedupe key rather than a request id. A
		// Cloud event relayed through Forge carries none, and that route
		// answers for its own deliveries.
		key:     orElse(req.Header.Get("X-Atlassian-Webhook-Identifier"), bodyKey(raw)),
		headers: safeHeaders(req.Header),
	})
}

func (r *Receiver) confluence(w http.ResponseWriter, req *http.Request) {
	raw, ok := r.body(w, req)
	if !ok {
		return
	}
	if !r.serving(w, "confluence", "") {
		return
	}
	// THE DATA CENTER ROUTE, which signs. Cloud arrives on
	// [Receiver.confluenceCloud] below, or through the Forge relay; a
	// Cloud delivery posted here carries no signature and is refused,
	// which is correct rather than a gap.
	v, ok := r.authenticate(w, "confluence", r.secrets().Confluence,
		req.Header.Get("X-Hub-Signature"), raw, signed(verifyAtlassian))
	if !ok {
		return
	}
	body, ok := parseBody(w, raw)
	if !ok {
		return
	}
	event := orElse(firstOf(body, "event", "webhookEvent", "eventType"), "unknown")
	r.accept(w, req, v, delivery{
		source:  "confluence",
		label:   "webhook:" + event,
		summary: confluenceSummary(body),
		body:    body,
		raw:     raw,
		// THE SAME HEADER ITS JIRA TWIN USES. Data Center sends a stable
		// per-delivery identifier that does not change across its own
		// retries; an instance that sends none falls back to the payload,
		// which is what stays identical across a retry either way.
		key:     orElse(req.Header.Get("X-Atlassian-Webhook-Identifier"), bodyKey(raw)),
		headers: safeHeaders(req.Header),
	})
}

// confluenceCloud is the route Confluence CLOUD delivers to, the second whose
// credential is not a signature: a token in the query, compared constant-time.
// A shared route with the HMAC one would have two secrets and no way to say
// which a 503 was about.
//
// A Cloud payload names no event, so one hook is registered per event with it
// in the path, and the route stamps it onto the body under the key the parser
// reads: no Cloud branch in the parser.
//
// The query string is NEVER LOGGED: the token rides in the URL, so log lines
// and event rows are built from the path and the body, never the whole URL.
func (r *Receiver) confluenceCloud(w http.ResponseWriter, req *http.Request) {
	raw, ok := r.body(w, req)
	if !ok {
		return
	}
	event := strings.TrimSpace(req.PathValue("event"))
	if !r.serving(w, "confluence", event) {
		return
	}
	// THE TOKEN ARRIVES HOWEVER THE SENDER CAN CARRY IT. The undocumented
	// admin hook can only put it in the URL, so the query is read. A
	// Confluence Automation "Send web request" rule, which IS documented
	// and supported, can set a header, so that header is read too. One route, one credential, two senders; the header wins
	// when both are present so a rule that set it is never judged by a
	// stale query.
	token := req.Header.Get("X-Crewlet-Token")
	if token == "" {
		token = req.URL.Query().Get("token")
	}
	v, ok := r.authenticate(w, "confluence", r.secrets().ConfluenceToken,
		token, raw, sharedToken)
	if !ok {
		return
	}
	body, ok := parseBody(w, raw)
	if !ok {
		return
	}
	// STAMPED, never trusted from the body: a Cloud payload has no event
	// field, and a Data Center one posted here by mistake would otherwise
	// name its own. The registered path is the only thing that knows.
	body["event"] = event
	r.accept(w, req, v, delivery{
		source:  "confluence",
		label:   "webhook:" + event,
		summary: confluenceSummary(body),
		body:    body,
		raw:     raw,
		// Cloud sends no per-delivery identifier. The payload carries the
		// content id, its version and a timestamp, and the raw body is
		// what stays identical across a retry, so it is claimed on that
		// as the Data Center fallback already is.
		key:     bodyKey(raw),
		headers: safeHeaders(req.Header),
	})
}
