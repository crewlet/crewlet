package webhooks

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"sync"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/pagepolicy"
	"github.com/crewlet/crewlet/internal/mcp/oauth"
)

// THE OAUTH SIGN-IN'S TWO PUBLIC ADDRESSES, under /webhooks/ because that
// partition is reached without an operator credential (internal/api/auth's
// public prefixes): the vendor's callback, for an MCP server's and an
// integration's grant alike (the state says which; companies registered the
// path at their vendors), and the client metadata document.
//
// `GET /webhooks/mcp-oauth` is unauthenticated. Exchanging a code and sealing
// a grant is decided by the state alone, signed under the fleet keyring and
// spent once (internal/engine's oauthgrant.go). Every query value is bounded
// first, nothing the vendor sent is shown, and the page is a template with no
// script under its own Content-Security-Policy.

// OAuthSignIns finishes the sign-ins the engine started and publishes its
// client metadata document.
type OAuthSignIns interface {
	// CompleteSignIn finishes the sign-in landing's state names, answering
	// what it signed in to; a refusal is a [*SignInRefusal].
	CompleteSignIn(ctx context.Context, landing Landing) (Landed, error)
	// ClientMetadata is the engine's client metadata document, false where
	// the engine has no public address to publish one at.
	ClientMetadata() (oauth.Metadata, bool)
}

// Landing is what a vendor sent a person's browser back with.
type Landing struct {
	State, Code, Issuer string
	// Error and Description are the vendor's refusal (RFC 6749, 4.1.2.1).
	Error, Description string
}

// Landed is what a finished sign-in signed in to: an MCP server, or an
// integration's consent grant, by name, and Title as a person calls it.
type Landed struct {
	Name, Title string
	Integration bool
}

// SignInRefusal is why a sign-in could not be finished, in words a person
// acts on, and the status the page answers with. It never carries the code, a
// token or the verifier.
type SignInRefusal struct {
	Status         int
	Reason, Remedy string
	// At is the connection whose settings the remedy is about, "" where it is
	// the sign-in that is made again.
	At string
}

func (r *SignInRefusal) Error() string { return "webhooks: " + r.Reason + ". " + r.Remedy }

// The bounds of a landing's query, past which it is no landing this engine
// sent anybody to. REASONED: a state the engine signs is a server name, a uuid
// and a signature, a few hundred bytes; an authorization code is opaque and
// some vendors make it a signed token of a few kilobytes; an issuer is an
// address; an error code is one short word and its description a sentence.
const (
	maxMCPState       = 1 << 10
	maxMCPCode        = 8 << 10
	maxMCPIssuer      = 1 << 10
	maxMCPError       = 64
	maxMCPDescription = 1 << 10
)

// mcpOAuthPage is the page a person lands on after consenting at a vendor, and
// its Content-Security-Policy: its one inline style, by hash, and no script at
// all. html/template, so every value it renders is escaped for where it lands,
// and none is anything the query carried.
//
// BUILT AT THE FIRST REQUEST THAT RENDERS IT, never at package init:
// every push's proc-receive hook is this binary, and runs every package's
// init. Built at init it was this package's largest cost there, and its
// least steady: the policy matches the rendered page against patterns whose
// matchers come from a pool the race detector empties at random, so the same
// build allocated 59 KB, 96 KB or 133 KB here from one start to the next.
var mcpOAuthPage = sync.OnceValues(func() (*template.Template, string) {
	page := template.Must(template.New("mcp-oauth").Funcs(template.FuncMap{"sentence": httpjson.Sentence}).Parse(mcpOAuthTemplate))
	return page, pagepolicy.MustForTemplate(page, mcpOAuthView{})
})

// mcpOAuthTemplate is the page's text.
const mcpOAuthTemplate = `<!doctype html>
<html>
  <head>
    <meta charset="utf-8">
    <title>Crewlet: sign-in</title>
    <style>
      body { font-family: system-ui, sans-serif; max-width: 40rem;
             margin: 4rem auto; padding: 0 1rem; line-height: 1.5; }
      .muted { opacity: .7; font-size: .9rem; }
    </style>
  </head>
  <body>
    {{if .Integration}}<h1>Signed in to {{.Integration}}</h1>
      <p>Crewlet keeps the sign-in for the company and renews it on every
      node. The integration reads with it in a moment.</p>
      {{if .To}}<p><a href="{{.To}}">Back to {{.Integration}}</a></p>{{end}}
    {{else if .Server}}<h1>Signed in to {{.Server}}</h1>
      <p>Crewlet keeps the sign-in for the company and starts the server on
      every node. Its tools reach the agents granted it in a moment.</p>
      <p class="muted">You can close this tab and go back to Settings, MCP &amp; tools.</p>
    {{else}}<h1>Sign-in not finished</h1>
      <p>{{sentence .Reason}}</p>
      <p>{{sentence .Remedy}}</p>
      {{if .To}}<p><a href="{{.To}}">Open its page in Crewlet</a></p>{{end}}
    {{end}}
  </body>
</html>
`

type mcpOAuthView struct {
	// Server is the MCP server signed in to, and Integration the integration
	// kind, from the signed state; both "" for a sign-in that was not
	// finished, which Reason and Remedy explain.
	Server, Integration string
	Reason, Remedy      string
	// To is the page of the dashboard that the person goes back to: the
	// integration's, or where the remedy is done. "" where that is none's.
	To string
}

// integrationPage is a connection's own page of the dashboard, with the form
// that edit names open, and "" where nobody said where a person opens it: this
// page may be on the public listener, which serves no dashboard.
func (r *Receiver) integrationPage(connection, edit string) string {
	if r.dashboard == "" {
		return ""
	}
	at := r.dashboard + auth.PathDashboard + "#/company/integrations/" + url.PathEscape(connection)
	if edit != "" {
		at += "?edit=" + edit
	}
	return at
}

// mcpOAuthLanding serves GET /webhooks/mcp-oauth.
func (r *Receiver) mcpOAuthLanding(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	landing := Landing{State: q.Get("state"), Code: q.Get("code"), Issuer: q.Get("iss"),
		Error: q.Get("error"), Description: q.Get("error_description")}
	view := mcpOAuthView{}
	status := http.StatusOK
	switch {
	case len(landing.State) > maxMCPState || len(landing.Code) > maxMCPCode ||
		len(landing.Issuer) > maxMCPIssuer || len(landing.Error) > maxMCPError ||
		len(landing.Description) > maxMCPDescription:
		status = http.StatusBadRequest
		view.Reason = "this address is not one a sign-in returns to"
		view.Remedy = "Start the sign-in again from its page in Settings"
	case landing.State == "":
		status = http.StatusBadRequest
		view.Reason = "the vendor sent no sign-in state with this page"
		view.Remedy = "Start the sign-in from its page in Settings"
	case r.oauthSignIns == nil:
		// NOT IMPLEMENTED HERE, rather than unavailable: this node does not
		// finish sign-ins at all, and waiting would not change that.
		status = http.StatusNotImplemented
		view.Reason = "this engine does not finish sign-ins"
		view.Remedy = "Start the sign-in again from an engine serving the dashboard"
	default:
		landed, err := r.oauthSignIns.CompleteSignIn(req.Context(), landing)
		server := landed.Name
		var refused *SignInRefusal
		switch {
		case err == nil && landed.Integration:
			view.Integration, view.To = cmp.Or(landed.Title, server), r.integrationPage(server, "")
			log.InfoContext(req.Context(), "integration_sign_in_landed", "grant", server)
		case err == nil:
			view.Server = server
			log.InfoContext(req.Context(), "mcp_sign_in_landed", "server", server)
		case errors.As(err, &refused):
			status, view.Reason, view.Remedy = refused.Status, refused.Reason, refused.Remedy
			switch {
			case refused.At != "":
				view.To = r.integrationPage(refused.At, "settings")
			case landed.Integration:
				view.To = r.integrationPage(server, "signin")
			}
			log.WarnContext(req.Context(), "mcp_sign_in_refused", "server", server, "error", err.Error())
		default:
			status = http.StatusInternalServerError
			view.Reason = "the sign-in could not be finished"
			view.Remedy = "Start it again from its page in Settings"
			log.WarnContext(req.Context(), "mcp_sign_in_refused", "server", server, "error", err.Error())
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// NOT CACHED: a page a code arrived on should not outlive the visit in
	// a browser's cache.
	w.Header().Set("Cache-Control", "no-store")
	// NO REFERRER, so the next page the person opens is not told the
	// address the code and the state arrived in.
	w.Header().Set("Referrer-Policy", "no-referrer")
	page, policy := mcpOAuthPage()
	pagepolicy.Set(w.Header(), policy)
	w.WriteHeader(status)
	if err := page.Execute(w, view); err != nil {
		log.WarnContext(req.Context(), "mcp_oauth_page_failed", "error", err)
	}
}

// mcpClientMetadata serves GET /webhooks/mcp-oauth/client-metadata.json: the
// engine's client metadata document, which an authorization server that reads
// one fetches from the client id a cimd sign-in sends. Public by design: it
// names the engine's callback and nothing else.
func (r *Receiver) mcpClientMetadata(w http.ResponseWriter, _ *http.Request) {
	var doc oauth.Metadata
	ok := r.oauthSignIns != nil
	if ok {
		doc, ok = r.oauthSignIns.ClientMetadata()
	}
	if !ok {
		httpjson.FailWithFields(w, http.StatusNotFound, httpjson.CodeNotFound, httpjson.Detail{
			"detail": "this engine publishes no client metadata document: it has no public address " +
				"(api.external_url) to name a callback at"})
		return
	}
	body, err := json.Marshal(doc)
	if err != nil {
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	// AN HOUR: the document changes only when the engine's address does,
	// which is a restart, and a vendor that fetches it on every sign-in is
	// spared the round trip.
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(body)
}
