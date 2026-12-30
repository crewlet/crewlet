package api

import (
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/advisor/modelpass"
	"github.com/crewlet/crewlet/internal/authz"
)

// NamedRoute is one named read route — its method and pattern, and the
// registry question behind it — for the case that holds every question to the
// one path it is answered on.
type NamedRoute struct{ Method, Pattern, What string }

// NamedRoutes is [namedRoutes], in its order.
func NamedRoutes() []NamedRoute {
	out := make([]NamedRoute, len(namedRoutes))
	for i, r := range namedRoutes {
		out[i] = NamedRoute{Method: r.method, Pattern: r.pattern, What: r.what}
	}
	return out
}

// ServicesOf is [servicesOf], for the case that holds what a reader is told of email to both ways in
// which it can stand.
var ServicesOf = servicesOf

// NodeSettings, SettingsUnchanged and NodeSettingsChanged are [nodeSettings], [settingsUnchanged] and
// [nodeSettingsChanged], for the case that holds the dashboard's declarations to them.
type (
	NodeSettings        = nodeSettings
	SettingsUnchanged   = settingsUnchanged
	NodeSettingsChanged = nodeSettingsChanged
)

// GitRefusal is [gitRefusal], for the case that holds a git route's refusal to
// git's own form: on every path the app serves, the guard in front of the
// router answers first whatever the router could refuse.
var GitRefusal = gitRefusal

// NativeAbsent is [nativeAbsent] (why a native half is not here, by the node's
// posture) for the external suite, which holds both transports to one answer
// about it without an engine to put in each posture.
var NativeAbsent = nativeAbsent

// Routes is every pattern the app mounted, in mount order, for the listener
// cases to walk whole. See [routeTable].
func (a *App) Routes() []string { return slices.Clone(a.routes) }

// HandlerOf is what pattern was mounted with, nil for a pattern never mounted.
func (a *App) HandlerOf(pattern string) http.Handler { return a.handlers[pattern] }

// Policies is every guarded route's policy, keyed by its pattern. See
// [routeTable].
func (a *App) Policies() map[string]authz.Policy { return maps.Clone(a.policies) }

// OverviewRoutes are the reads served from the stream service, by pattern.
func (a *App) OverviewRoutes() []string {
	var out []string
	for _, route := range a.overviewRoutes() {
		out = append(out, route.pattern)
	}
	return out
}

// NamedReadRoutes are the named read routes' patterns, each with the
// question it answers.
func NamedReadRoutes() map[string]string {
	out := map[string]string{}
	for _, route := range namedRoutes {
		out[route.method+" "+route.pattern] = route.what
	}
	return out
}

// ThroughDrainGate is next behind this app's drain gate and nothing else, so a
// case can hold a git request where the gate counts it, in a handler of its own
// rather than in Gitlet, which the app mounts behind it.
func (a *App) ThroughDrainGate(next http.Handler) http.Handler { return a.drainGate(next) }

// SetGitExchangeGap scales [gitExchangeGap] on one app, so the drain's wait
// for an exchange's next request is a case's to measure in milliseconds.
func SetGitExchangeGap(a *App, gap time.Duration) { a.gitGap = gap }

// AdvisorLook is the look this app's Advisor makes, over the sources and the
// routes the app wired it to.
func AdvisorLook(a *App) *modelpass.LookService {
	return a.advisorDuty.Look.(*modelpass.LookService)
}
