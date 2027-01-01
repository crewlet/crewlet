package engine

import (
	"errors"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// BoxURL is one engine address a box dials back to the engine, as this node
// reads it from its environment.
type BoxURL struct {
	// Variable is the environment variable that holds it.
	Variable string
	// URL is the value as [sandbox.ParseBoxURL] reads it: "" when the
	// variable is unset, or set and refused.
	URL string
	// Refused is why a value that is set is unusable, naming the variable and
	// never the value. Nil otherwise.
	Refused error
}

// BoxURLs are the engine addresses a box dials back to the engine, as the
// environment names them. Where it names none, a box dials the fleet's own
// ([FleetBoxURL]), but for the telemetry, which is then not sent.
type BoxURLs struct {
	// Receiver is the in-box telemetry receiver's base
	// ([sandbox.OtelReceiverURLVar]).
	Receiver BoxURL
	// Bridge is the tool bridge's base, through which a box's executor reaches
	// its seat's tools ([mcpbridge.BaseURLVar]).
	Bridge BoxURL
	// Git is Gitlet's base a coding box clones and pushes through
	// ([sandbox.BoxGitURLVar]): a Gitlet node's public listener and /box/git,
	// or a balancer over every Gitlet node's — any Gitlet node admits a box, by
	// its run's row (ADR-0093).
	Git BoxURL
}

// FleetBoxURL is the fleet's own address as a box may dial it: where its box
// routes are served ([config.API.WebhookBase]), which every node's file can name.
// "" where that is a loopback address, which no other machine reaches, nor a
// container on Linux, or one a box is never handed ([sandbox.ParseBoxURL]).
func FleetBoxURL(api config.API) string {
	base, err := sandbox.ParseBoxURL(api.WebhookBaseKey(), api.WebhookBase())
	if err != nil || httpx.LoopbackURL(base) {
		return ""
	}
	return base
}

// ReadBoxURLs reads every engine address a box dials back to the engine from
// getenv, each through [sandbox.ParseBoxURL], and Gitlet's has to end in the
// route that Gitlet serves a box under, or no clone would reach a repository.
//
// ONE READING FOR TWO READERS: [New] refuses its boot on any refusal here
// ([BoxURLs.Refusal]) before opening anything, and `crewlet llm doctor`, which
// a deploy script gates on, reports the same refusals whatever cell (`run_in`)
// each provider runs in, since a node that refuses to boot runs no seat. A URL
// a later change gives boxes is then one neither reader can leave out.
func ReadBoxURLs(getenv func(string) string) BoxURLs {
	read := func(variable string) BoxURL {
		url, err := sandbox.ParseBoxURL(variable, getenv(variable))
		return BoxURL{Variable: variable, URL: url, Refused: err}
	}
	urls := BoxURLs{
		Receiver: read(sandbox.OtelReceiverURLVar),
		Bridge:   read(mcpbridge.BaseURLVar),
		Git:      read(sandbox.BoxGitURLVar),
	}
	if git := &urls.Git; git.URL != "" && checkCodeBase(git.URL) == "" {
		route := strings.TrimSuffix(auth.BoxGitPrefix, "/")
		git.URL, git.Refused = "", fmt.Errorf("%s does not end in %s, the route that Gitlet serves a box under, so no "+
			"clone would reach a repository; write it as https://host[:port]%s", git.Variable, route, route)
	}
	return urls
}

// All is every box URL, in the order [New] reads them.
func (u BoxURLs) All() []BoxURL { return []BoxURL{u.Receiver, u.Bridge, u.Git} }

// Refusal joins every refusal among them, in [BoxURLs.All]'s order; nil when
// the boot takes every one.
func (u BoxURLs) Refusal() error {
	var refused []error
	for _, url := range u.All() {
		if url.Refused != nil {
			refused = append(refused, url.Refused)
		}
	}
	return errors.Join(refused...)
}
