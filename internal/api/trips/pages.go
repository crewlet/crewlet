package trips

import (
	"context"
	_ "embed"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/pagepolicy"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/seataccess"
)

const (
	// landWithin bounds what is done once somebody is back, which goes on without them: the
	// program's question (ask.TripBack, a minute), sealing what it brings, and undoing it.
	landWithin = 2 * time.Minute

	// maxQuery bounds what an app adds to the address: a program is asked with all of it.
	maxQuery = 16 << 10
)

// pageHTML is what a person sees where the browser doesn't go on by itself.
//
//go:embed page.html
var pageHTML string

// view is what it shows.
type view struct {
	Title string
	Says  []string // each a sentence, which the page finishes

	// To is where its button leads, and Form what is sent there, by name: nil for an address
	// that is only opened. Beside opens it in a tab of its own, as this page is needed again.
	To, Button string
	Form       map[string]string
	Beside     bool
}

type page struct {
	*template.Template
	policy string
}

// tripPage is built at the first request that renders it: every process this binary starts
// runs every package's init, and one of them is Gitlet's hook, run once for every push.
var tripPage = sync.OnceValue(func() page {
	t := template.Must(template.New("trip").Funcs(template.FuncMap{"sentence": httpjson.Sentence}).Parse(pageHTML))
	return page{Template: t, policy: pagepolicy.MustForTemplate(t, view{}, view{Form: map[string]string{"": ""}})}
})

// show answers r with v, whose button sends nothing.
func show(w http.ResponseWriter, r *http.Request, status int, v view) {
	render(w, r, status, tripPage().policy, v)
}

func render(w http.ResponseWriter, r *http.Request, status int, policy string, v view) {
	pagepolicy.Set(w.Header(), policy)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := tripPage().Execute(w, v); err != nil {
		log.WarnContext(r.Context(), "trip_page_failed", "error", err.Error())
	}
}

// leave sends r's browser to address, which nobody keeps.
func leave(w http.ResponseWriter, r *http.Request, address string) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, address, http.StatusSeeOther)
}

// traveller is somebody on a trip, with a state that is good unless it was used.
type traveller struct {
	state

	person iam.Principal
	leg    Leg
}

// Go sends somebody on to the app: GET /trips/{connection}/go. It uses nothing up, so whoever
// comes back from there without having done it can leave again.
func (p *Pages) Go(w http.ResponseWriter, r *http.Request) {
	t, ok := p.admit(w, r)
	if !ok {
		return
	}
	title := "Crewlet can't send you to " + t.leg.App + " now"
	way, err := t.leg.SetOut(r.Context(), r.URL.Query().Get("state"))
	if err != nil {
		p.failed(w, r, t, title, err)
		return
	}
	if way.Form == nil {
		leave(w, r, way.URL)
		return
	}
	policy := ""
	to, err := url.Parse(way.URL)
	if err == nil {
		policy, err = pagepolicy.SendingTo(tripPage().policy, to)
	}
	if err != nil {
		// WITHOUT WHAT IS WRONG WITH IT, which quotes the address and the state in it.
		p.failed(w, r, t, title, errors.New(t.leg.App+" says to send a form to an address that no page may send one to"))
		return
	}
	render(w, r, http.StatusOK, policy, view{
		Title: "On to " + t.leg.App, To: way.URL, Button: t.leg.Button, Form: way.Form,
		// A BROWSER GOES NO FURTHER where the app sends them to sign in at another host, since
		// the policy names one address.
		Says: []string{t.leg.App + " opens by itself. If nothing happens, sign in there in another tab, then press the button."},
	})
}

// Land takes somebody back from the app: GET /trips/{connection}.
func (p *Pages) Land(w http.ResponseWriter, r *http.Request) {
	if !r.URL.Query().Has("state") {
		p.nothing(w, r)
		return
	}
	t, ok := p.admit(w, r)
	if !ok {
		return
	}
	if len(r.URL.RawQuery) > maxQuery {
		p.again(w, r, "its address is too long")
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), landWithin)
	defer cancel()
	good, err := p.use(ctx, t.state)
	if err != nil {
		wait(w, r, err)
		return
	}
	if !good {
		p.again(w, r, "it was used before")
		return
	}
	then, err := t.leg.CameBack(ctx, r.URL.Query(), auth.AttributionOf(ctx), t.Session)
	if err != nil {
		p.failed(w, r, t, t.leg.App+" is not set up for "+t.leg.Agent, err)
		return
	}
	log.InfoContext(ctx, "trip_landed", "connection", t.Connection, "agent", t.Agent, "trip", t.Name, "then", then,
		"by", auth.AttributionOf(ctx).Name)
	to := p.row(t.Trip)
	if then != "" {
		next, err := p.Start(ctx, Trip{Connection: t.Connection, Agent: t.Agent, Name: then}, t.person)
		if err == nil {
			to = next
		} else {
			// THE AGENT'S ROW HAS THE NEXT ONE'S BUTTON in a moment, so nothing is lost.
			log.WarnContext(ctx, "trip_not_followed", "connection", t.Connection, "agent", t.Agent, "trip", then,
				"error", err.Error())
		}
	}
	leave(w, r, to)
}

// admit is who asks for r and the trip they are on, where they may go on with it. It answers
// everybody else itself, and uses nothing up.
func (p *Pages) admit(w http.ResponseWriter, r *http.Request) (traveller, bool) {
	var t traveller
	person, how := iam.From(r.Context())
	refusal := auth.RefusalOf(r)
	signIn := view{
		Title: "Sign in to Crewlet first", Beside: true, To: p.dashboard(""), Button: "Open Crewlet",
		Says: []string{"Sign in as whoever pressed the button there. Then reload this page."},
	}
	switch {
	case how == iam.Unknown:
		wait(w, r, iam.Reason(r.Context()))
		return t, false
	case refusal != nil:
		signIn.Says = []string{refusal.Detail, "Then reload this page."}
		show(w, r, refusal.Status, signIn)
		return t, false
	case how != iam.Resolved || !iam.ValidSessionName(person.Via):
		show(w, r, http.StatusUnauthorized, signIn)
		return t, false
	}
	t.person = person

	var err error
	if t.state, err = p.open(r.URL.Query().Get("state"), r.PathValue("connection"), person.ID); err != nil {
		p.again(w, r, err.Error())
		return t, false
	}
	// OF THE SESSION THAT THEY SET OUT IN, which needn't be this one: they may be back in
	// another browser of theirs.
	stands, err := p.Stands(r.Context(), t.Session)
	switch {
	case err != nil:
		wait(w, r, err)
		return t, false
	case !stands:
		p.again(w, r, "the session that it was made in has ended")
		return t, false
	}
	for _, asked := range []authz.Action{authz.ActionSetupConnect, authz.ActionSecretWrite} {
		d := p.Guard(r, authz.Policy{Action: asked})
		if d.Unknown() {
			wait(w, r, d.Err)
			return t, false
		}
		// A PROOF THAT HAS LAPSED SINCE IS GOOD ENOUGH: the state was made for somebody who
		// had just given one, and an app that they made meanwhile can't be made to wait.
		if !d.Allowed && d.Reason != authz.ReasonStepUp {
			log.WarnContext(r.Context(), "trip_refused", "connection", t.Connection, "agent", t.Agent, "trip", t.Name,
				"why", d.Reason, "by", auth.AttributionOf(r.Context()).Name)
			show(w, r, http.StatusForbidden, view{
				Title: "You may not connect agents any more",
				Says:  []string{"Somebody who administers Crewlet can go on from the agent's row.", deleteIt},
			})
			return t, false
		}
	}
	t.leg, err = p.Leg(r.Context(), t.Trip)
	if _, over := seataccess.RefusalOf(err); over {
		p.failed(w, r, t, "Nobody can go on with this", err, deleteIt)
		return t, false
	}
	if err != nil {
		wait(w, r, err)
		return t, false
	}
	return t, true
}

// deleteIt is said wherever somebody may have made an app that Crewlet heard nothing of.
const deleteIt = "If you just made an app there and the agent's row doesn't show it in a minute, delete it there."

// nothing answers whoever comes back without any state, which is no mistake of theirs. Anybody
// may read it, so it doesn't say whether there is such a connection.
func (p *Pages) nothing(w http.ResponseWriter, r *http.Request) {
	show(w, r, http.StatusOK, view{
		Title: "You are back from the app",
		Says: []string{
			"There is nothing to take over on this page.",
			`If an agent's row in Crewlet still waits for you, press "Done, check again" on it.`,
		},
		Button: "Open Crewlet", To: p.agents(r.PathValue("connection")),
	})
}

// again answers whoever brings a state that is no good. ONE ANSWER, whatever is wrong with it:
// which it was is for the log.
func (p *Pages) again(w http.ResponseWriter, r *http.Request, why string) {
	log.WarnContext(r.Context(), "trip_refused", "why", why, "by", auth.AttributionOf(r.Context()).Name)
	show(w, r, http.StatusBadRequest, view{
		Title: "Begin again in Crewlet",
		Says: []string{
			"This page works once, within ten minutes, and only for whoever pressed the button in Crewlet and is still signed in there.",
			"If the agent's row there still has the button, press it again.",
			deleteIt,
		},
		Button: "Open Crewlet", To: p.dashboard("/company/integrations"),
	})
}

// wait answers a request that this node can't judge now. Nothing is used up.
func wait(w http.ResponseWriter, r *http.Request, why error) {
	log.WarnContext(r.Context(), "trip_undecided", "error", why.Error())
	w.Header().Set("Retry-After", strconv.Itoa(authz.RetryUndecidedSeconds))
	show(w, r, http.StatusServiceUnavailable, view{
		Title: "Crewlet can't go on right now", Says: []string{"Reload this page in a moment."},
	})
}

// failed says why nothing came of t, and then more.
func (p *Pages) failed(w http.ResponseWriter, r *http.Request, t traveller, title string, err error, more ...string) {
	log.WarnContext(r.Context(), "trip_failed", "connection", t.Connection, "agent", t.Agent, "trip", t.Name,
		"by", auth.AttributionOf(r.Context()).Name, "error", err.Error())
	status, v := http.StatusInternalServerError, view{Title: title, Button: "Back to Crewlet", To: p.row(t.Trip)}
	if refusal, refused := seataccess.RefusalOf(err); refused {
		status, v.Says = http.StatusConflict, []string{refusal.Said, refusal.Remedy}
		if refusal.ActionURL != "" {
			v.Button, v.To = "Open "+t.leg.App, refusal.ActionURL
		}
	} else {
		v.Says = []string{err.Error(), "Press the button on the agent's row again.", deleteIt}
	}
	v.Says = append(v.Says, more...)
	show(w, r, status, v)
}

// dashboard is the page at path of the dashboard, which begins with a slash.
func (p *Pages) dashboard(path string) string {
	if path != "" {
		path = "#" + path
	}
	return p.Base + auth.PathDashboard + path
}

// agents is where the agents stand on the page of the connection, whether or not there is one.
func (p *Pages) agents(connection string) string {
	return p.dashboard("/company/integrations/" + url.PathEscape(connection) + "?tab=agents")
}

// row is the agent's there.
func (p *Pages) row(t Trip) string {
	return p.agents(t.Connection) + "&seat=" + url.QueryEscape(t.Agent)
}
